# Qwen-Audio-3.1-Jev-Tiny

Qwen-Audio-3.1-Jev-Tiny is a compact audio decision model from the Qwen Audio team, combining a ~160M audio encoder, a `Qwen3.5-0.8B` backbone, and three dedicated decision heads (`choice`, `noul`, `score`). It removes the autoregressive language-modeling head and returns calibrated candidate distributions, proposition probabilities, or ordered scores in a single forward pass over 1–2 audio clips.

## Question types

| Type | criteria | Answer |
|---|---|---|
| `choice` | Ordered object of option name → description (2–64 options) | `choice` top option and `probabilities` |
| `noul` | Optional; defaults to true/false proposition evaluation | `noul` probability that the proposition holds (0–1) |
| `score` | Ordered list of level descriptions (2–10 levels) | `score` expected level, `probabilities`, and optional `mapped_score` |

## Calling it

- **Playground Chat** (`POST /v1/chat/completions`): attach 1–2 WAV clips via `input_audio` and ask a Choice, Noul, or Score question in natural language or JSON.
- **System One API** (`POST /v1/systemone`): send 1–2 `data:audio/wav;base64,...` entries in `audios` alongside typed `questions` to receive raw JSON probabilities.

```bash
curl "$GPUWORKS_URL/v1/systemone" -H "Authorization: Bearer $GPUWORKS_API_KEY" -H "Content-Type: application/json" -d '{
  "model": "<service name>",
  "state": "",
  "audios": ["data:audio/wav;base64,<BASE64_WAV>"],
  "questions": {
    "instrument": {
      "type": "choice",
      "instructions": "What instrument is playing in audio_0?",
      "criteria": {"bass": "Bass guitar", "guitar": "Acoustic or electric guitar", "vocal": "Human singing"}
    }
  }
}'
```

## Request and answer fields

Beyond the System One protocol, `/v1/systemone` uses these fields for audio and score mapping:

| Field | Where | Meaning |
|---|---|---|
| `state` | request | Required by the protocol; may be an empty string. The runtime does not pass it to the model: the only state the model sees is each clip's id (`audio_0`, `audio_1`) and role. The Playground System One page sends uploaded clips via top-level `audios` (WAV only, up to 2 clips, at most 20 MiB per clip; duration is bounded by context `max_length`, returning `context_length_exceeded` when too long); without top-level `audios`, clips are also read from a JSON `state.audios` |
| `audios` | request | 1–2 `data:audio/wav;base64,...` entries; a single string is accepted for one clip |
| `audio_roles` | request, optional | One role per clip, as many as `audios`, and only the roles the model was trained with: `input`, `reference`, `comparison`; other values return 400. Defaults to `input` for one clip and `reference`, `comparison` for two when omitted or left unmodified in Playground, unlike the upstream SDK, which defaults to `input` for both |
| `questions.<id>.score_values` | request, optional, `score` only | One finite number per level, as many as `criteria`, strictly increasing in level order |
| `mapped_score` | answer, only with `score_values` | `sum(probabilities[i] * score_values[i])` |
| `score_mapping` | answer, only with `score_values` | The `values` used and the formula |

- At most 16 questions per request; each question is one forward pass.
- Audio must be PCM (8/16/24/32-bit) or IEEE-float (32/64-bit) WAV at 8–192 kHz; other formats return 400 `unsupported_audio`. Other rates are resampled to 16 kHz; above 16 kHz, a low-pass filter (cutoff about 7.76 kHz) first removes content above 8 kHz.
- `criteria` are validated as in the upstream SDK: choice descriptions must be nonempty strings or `null`, and the noul `true` and `false` descriptions must be nonempty strings.
- Playground Chat reads audio from `input_audio` (base64) or `audio_url` (data URLs only; remote URLs are not fetched). More than 2 clips return 400; a message without audio returns usage instructions and does not run the model.

## Notes

- Weight size is ~1.88 GB (BF16); requires a single NVIDIA Ampere+ GPU (CC >= 8.0) with at least 6 GiB memory.
- Model code ships with the weights (`configuration_jev.py`, `audio_jev.py`, `modeling_jev.py`); the runtime verifies each file against the SHA-256 pinned in the template before executing it.
- License: CC BY-NC-SA 4.0 (non-commercial).
- Upstream repository: <https://github.com/QwenAudio/Qwen-Audio-Jev>

## GPUWorks benchmark results

### NVIDIA Ampere and newer · BF16 (`bf16-callable-nvidia`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `callable` (framework version unlabelled by the image), image `gpuworks/gpuworks-runner:cuda12.8-systemone1.0-r1`, runtime image ID `sha256:c62cf4f2687100144e0bcf0d57c026441351c7094fdba6b443b5d5803228da7f`. Deployment parallelism was `TP=1`.

Weights came from `FunAudioLLM/Qwen-Audio-3.1-Jev-Tiny` on ModelScope. The recorded weight revision was `8d7102d37fed`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Decisions (one yes/no question per request)
Audio duration (s) `9.267`.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 0.266 s | 0.348 req/s | 2.871 s | 13.181 s | 14.371 s |
| 4 | 8 | 25.966 s | 0.153 req/s | 21.924 s | 35.214 s | 52.434 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Concurrency-1 throughput used the full 14.371 s wall-time window. 2/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 13.181 s. A rate estimated from p50 latency does not describe the full window.

End-to-end p50 at concurrency 4 was 97.73× the concurrency-1 value. Overall throughput fell by 56.1%. The data does not isolate queueing, first-batch processing, or generation time.
