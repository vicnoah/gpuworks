# fake-engine

Static test engine shared by L1 fake drivers and optional L3 Docker tests. It
validates that the mounted model contains `config.json`, records argv at
`fake-engine-argv.json` in the standard temporary directory (`/tmp` by default), and serves the health/OpenAI/sleep endpoints.
Its protocol fixture covers chat and text completions (sync and SSE), embeddings, rerank, audio
transcription and speech, image generation and edits, the asynchronous video
create/poll/content/cancel lifecycle, the realtime transcription WebSocket, and vLLM's root `/tokenize` and
`/detokenize` (prompt or chat messages; a byte-level tokenizer, with vLLM's
reply keys, defaults and error bodies). Invalid methods, encodings, and required
fields return OpenAI-shaped errors so upper-layer tests cannot pass against an
unconditionally successful stub.

Build locally with `make fake-engine`; build an optional image with
`make fake-engine-image`. It is test infrastructure and must not be used as a
production inference image.

The default image is `FROM scratch` and has no shell. Tests that need one in
the engine container (to write a log marker or open a terminal) use
`make fake-engine-shell-image`, which builds `Dockerfile.shell` as
`gpuworks/fake-engine:test-sh`: the same engine on busybox
(`GPUWORKS_L3_SHELL_BASE_IMAGE`, default `busybox:1.36`), saved to
`fake-engine-sh.tar`. It is a separate file, so building the default
`Dockerfile` never needs the busybox base image.

Set `FAKE_ENGINE_STARTUP_DELAY`, `FAKE_ENGINE_CRASH_ON_START`,
`FAKE_ENGINE_HEALTH_503`, or `FAKE_ENGINE_OOM_EXIT` to exercise the matching
reconcile/error paths. `--dialect vllm|sglang` is accepted for both CLI
families; all arguments are recorded for assertions.

Two debug switches force an error status on a running instance.
`POST /debug/status-override?code=N` makes chat and text completions answer N.
`POST /debug/health-override?code=N` makes `/health` answer N, which must be
from 400 to 599. In both, `code=0` clears the switch and `GET` reads it back;
a cleared health switch leaves `/health` as the engine started, so still 503
under `FAKE_ENGINE_HEALTH_503=1`. The agent retires an awake engine whose
`/health` has failed for 3 minutes in a row, so the health switch lets a test
make an instance need recovery without killing the process.

## Generation fixture contract

Both `POST /v1/chat/completions` and `POST /v1/completions` honor `stream`.
Streaming chat uses `choices[].delta`; streaming text completions use
`choices[].text`. Both send an SSE stop event followed by `[DONE]` and stop
waiting when the request is canceled. Missing messages/prompt, malformed JSON,
and invalid stream-option types return structured errors.

`FAKE_ENGINE_RESPONSE_TEXT` configures the response body. For streaming replies,
the configured text is repeated `FAKE_ENGINE_STREAM_CHUNKS` times (default 1).
`FAKE_ENGINE_REASONING_TEXT` optionally adds chat `reasoning_content` before the
body, in both synchronous and streaming replies. It is absent by default and
is never added to text completions. `FAKE_ENGINE_TTFT_DELAY` and
`FAKE_ENGINE_TPOT_DELAY` accept Go durations for first-response and between-chunk
waits. These controls exercise parsers and timing paths; chunks are not tokens.

Nonstream replies contain configured synthetic usage. Streams emit a final
empty-choices usage event only with `stream_options.include_usage: true`;
omitted or false does not emit usage. Supplying non-null `stream_options` with
`stream: false` is rejected, so clients must omit that field for synchronous
requests. `FAKE_ENGINE_PROMPT_TOKENS`, `FAKE_ENGINE_COMPLETION_TOKENS`, and
`FAKE_ENGINE_CACHED_TOKENS` set synthetic totals (defaults 16, 8, and 0).
`continuous_usage_stats` is accepted and type-checked for the console's default
request, but this fixture only reports final totals: it does not simulate
intermediate cumulative usage or reasoning-token accounting. No token count is
inferred from character or chunk counts.

## Multimodal input and realtime

Chat messages may carry content-part arrays, parsed as vLLM's
`chat_utils.py` parses them: a typed part takes its payload from the type's
field (`text`, `image_url.url`, `audio_url.url`, `video_url.url`,
`input_audio` with base64 `data` and a `format`, and the other types vLLM
knows); an untyped part is typed by the media field it carries; a text part
without text is skipped. A part without a type or media field, an unknown
type, a data URL that is not base64 or does not decode, a `file:` URL (no
`--allowed-local-media-path`) or another scheme is refused with a 400
`invalid_request_error`. Remote URLs are never fetched. The fixture plays a
model that accepts every modality; refusing a modality a model was not
declared with is the gateway's check. The answer is the configured text.

`POST /v1/images/edits` follows the captured vLLM-Omni schema: multipart,
`prompt` required, the source as `image`/`image[]` files or `url`/`url[]`
fields; the answer is an `ImageGenerationResponse`.

`GET /v1/realtime` speaks vLLM's realtime transcription protocol: the server
opens with `session.created`; `session.update` names the model at the top
level; `input_audio_buffer.append` carries base64 PCM16; a commit starts a
transcription, each chunk appended while it runs is answered with one
`transcription.delta` (the next word of the configured text), and a commit
with `final: true` ends it with `transcription.done` (`text` and the
configured usage). Refusals are `{"type":"error","error":...,"code":...}`
events (`invalid_event`, `model_not_found`, `model_not_validated`,
`invalid_audio`, `unknown_event`, `invalid_json`). Two choices follow what the
product serves rather than pristine upstream: a final commit with nothing
running transcribes the buffered audio (the catalog's Voxtral patch), and a
valid `session.update` is acknowledged with `session.updated`, which the
console's realtime log shows.

Like every `/v1` route except `/v1/models`, chat, image edits and the
realtime upgrade wait while the engine sleeps and are served after
`/wake_up`.

## Multi-node launch

A launch with `--nnodes` above 1 is one rank of a group, read as the engine
reads it: vLLM's multiprocessing backend (`--distributed-executor-backend mp`,
`--nnodes`/`-n`, `--node-rank`/`-r`, `--headless`, `--master-addr` default
`127.0.0.1`, `--master-port` default 29501) or SGLang's (`--nnodes`,
`--node-rank`, `--dist-init-addr`/`--nccl-init-addr host:port`). The dialect
is `--dialect`, else SGLang for the `sglang` alias or a `launch_server` argv,
else vLLM. What the engine refuses is refused with its words and status, in
its order: a non-integer value (argparse, exit 2); for vLLM a
`--api-server-count` with `--headless`, a world size (`dp × pp × tp`) the node
count does not divide, a rank outside the group, then a backend other than mp;
for SGLang its abbreviation `--pp` (ambiguous, exit 2), vLLM's flags (exit 2),
a `tp × pp` the node count does not divide and data parallelism across nodes.
Shapes the platform never launches are refused as unmodelled rather than
imitated: vLLM data parallelism across nodes, a vLLM rank above 0 without
`--headless`, a headless rank 0, SGLang without `--dist-init-addr`.

The ranks meet over TCP before anything serves. Rank 0 listens on the
rendezvous port (vLLM's master port, SGLang's dist-init port) on every
address; the others dial it until it answers. Rank 0 checks that every join
agrees on dialect, node count and world size, refuses a rank twice or one too
many, and serves the OpenAI API only once the group is complete. A vLLM
`--headless` worker serves no HTTP; a SGLang rank above 0 serves only SGLang's
dummy health server on `--host:--port` (`/health`, `/health_generate`, `/ping`;
`--port 0` is the OS's choice; `/metrics` only with `--enable-metrics`).

Once formed, the ranks beat to each other. A rank whose process died closes
its connections, and every other rank exits 1 at once naming the rank it lost,
as vLLM's API server exits when its engine core dies; a cut between nodes that
leaves the connections open ends the group on both sides after
`FAKE_ENGINE_DIST_LOSS_TIMEOUT` of silence (default 30s; the real collective
watchdog waits minutes). A group that does not form ends after
`FAKE_ENGINE_DIST_JOIN_TIMEOUT` (default 10m, torch's rendezvous timeout). The
rendezvous protocol is the fixture's own (JSON lines), not torch.distributed's.

## Sleep and weight validity

Level-1 sleep preserves weights. Level-2 sleep invalidates them: after a plain
wake, chat and text completions deliberately return a recognizable synthetic
corrupt body until `collective_rpc` reloads the weights. Correct staged wake
(`weights`, `reload_weights`, then `kv_cache`) restores the configured answer.
The corrupt body is a fixture signal, not a prediction of real model output;
its configured usage remains synthetic. This keeps missed-reload regressions
observable through actual inference responses rather than only call counts.

## Public images

The same small image is published to both registries for optional network
smoke tests:

- [Docker Hub: `wangweinoo1/fake-engine`](https://hub.docker.com/repository/docker/wangweinoo1/fake-engine)
- [Quay: `zstackai/fake-engine`](https://quay.io/repository/zstackai/fake-engine)

Use the immutable multi-architecture digest recorded in
[IMAGES.md](IMAGES.md) when a test or release job pulls from a registry. The
ordinary L3 tests build/load the image locally and therefore remain hermetic.

Source changes require a new image build. The recorded public images predate
the text-completion streaming and reasoning additions; they are not updated by
building locally. See the publication record before relying on a remote tag.
