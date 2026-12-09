# Unlimited-SVG

Baidu's open image-to-SVG model (MIT), built on DeepSeek-OCR: it rebuilds an image as editable SVG code.
The language model is MoE, 3.3B parameters in total and about 0.5B active per token; the BF16 weights are about 6.7 GB.
Recipe source: the vLLM usage on the [model card](https://huggingface.co/baidu/Unlimited-SVG) (the card uses 0.33.0, this template 0.34.0; the two process DeepSeek-OCR images the same way).

## Usage

- Send one user message with one image and the text `<image> SVG:`. The model is trained on that prompt only; a natural-language description does not do better.
  A request takes one image (`--limit-mm-per-prompt`), so start a new conversation for each image instead of sending a second one in the same conversation.
- The output is a single `<svg …>…</svg>`, often tens of thousands of tokens. Playground previews such a reply as SVG and can download it;
  it says so when `max_tokens` cuts the reply off, and a cut-off SVG is incomplete.
- Use `temperature` 0 (the default) for icons, charts, diagrams and CAD; 0.5–0.8 suits photos and natural scenes.
- Send images of any size: the server scales the long side to 2048 and pads with grey to a 2048 × 2048 square, as the model card's client does;
  the engine composites transparent backgrounds onto white.

Server-side default sampling (`--override-generation-config`): `temperature` 0, `top_p` 1, `repetition_penalty` 1,
`max_tokens` 30000; values a request gives explicitly win.

## Recipe notes

The model reads one 2048 × 2048 view without tiling. vLLM's DeepSeek-OCR support keeps the sizes in module constants
(1024 base, 640 tiles, tiling on) that its model code copies at import for image token counts, memory profiling and
encoder CUDA graphs, so `--mm-processor-kwargs` cannot change them all; without tiling it also stretches the image to a
square, changing its aspect ratio. The template's `pre_start_script` edits vLLM's processor file inside the container
before the engine starts: `BASE_SIZE` and `IMAGE_SIZE` become 2048, `CROP_MODE` False, and the stretch becomes a scale
with grey (127) padding. When the file does not read as expected the start fails, instead of quietly running at 1024 or
on a stretched image. The change stays in this instance's container and does not affect DeepSeek-OCR on the same image.

Covers NVIDIA Ampere and newer on amd64 only (the vLLM 0.34.0 runner image is amd64 only).

## Measured (RTX 3090 Ti 24 GB, 2026-12-01)

A Vast container node on the runveil runtime, vLLM 0.34.0. The pre-start script made all four edits in the container, and an
image counts as 1057 tokens at 2048; start to ready took about a minute with the weights and image already local. The KV cache
holds about 245K tokens, about 7.5 concurrent requests at 32K context. A 1200 × 600 transparent PNG chart came back as a
complete SVG (251 tokens) with the right aspect ratio and a white background; six concurrent requests all completed, 1832
tokens in 4–6 s. Shapes can be slightly off (a circle drawn as two arcs that do not quite meet): that is the model's own precision.

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · H20-3e × 1 (140.4 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.34.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm0.34.0-r1`, runtime image ID `sha256:b37a869440764e7fe978c02ca0fc3664ccd310dedb8ff004d9386cd04c696201`. Deployment parallelism was `TP=1`. Profile launch options include `--max-model-len 32768`.

Weights came from `baidu/Unlimited-SVG` on ModelScope. The recorded weight revision was `63d5c6bb0960`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 461–474 | 128 | 38.68 ms | 1.493 ms | 546.39 token/s | 43.76 ms | 0.234 s | 0.246 s | 1.171 s |
| 4 | 8 | 466–475 | 128 | 458.40 ms | 2.862 ms | 623.42 token/s | 784.84 ms | 0.813 s | 1.147 s | 1.643 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

TTFT p50 at concurrency 4 was 11.85× the concurrency-1 value. The data does not isolate queueing, first-batch processing, or generation time.
