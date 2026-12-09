# Qwen-Audio-3.1-Jev

Qwen-Audio-3.1-Jev is an open-weight audio decision model from the Qwen Audio team, combining a ~636M audio encoder, a `Qwen3.5-35B-A3B` MoE backbone (~3B active parameters per token), and three dedicated decision heads (`choice`, `noul`, `score`). It removes the autoregressive language-modeling head and returns calibrated candidate distributions, proposition probabilities, or ordered scores in a single forward pass over 1–2 audio clips.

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
  "audios": ["data:audio/wav;base64,<REF_WAV>", "data:audio/wav;base64,<CMP_WAV>"],
  "questions": {
    "same_speaker": {
      "type": "noul",
      "instructions": "Are audio_0 and audio_1 spoken by the same speaker?"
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

- Weight size is ~69.7 GB (~64.9 GiB, BF16); requires a single NVIDIA Ampere+ GPU (CC >= 8.0) with at least 80 GiB memory (e.g. A100 80G, H100, H20, H20-3e).
- Model code ships with the weights (`configuration_jev.py`, `audio_jev.py`, `modeling_jev.py`); the runtime verifies each file against the SHA-256 pinned in the template before executing it.
- License: CC BY-NC-SA 4.0 (non-commercial).
- Upstream repository: <https://github.com/QwenAudio/Qwen-Audio-Jev>

## GPUWorks benchmark results

### NVIDIA Ampere and newer · 80 GiB+ · BF16 (`bf16-callable-nvidia`) · H20-3e × 1 (140.4 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `callable` (framework version unlabelled by the image), image `gpuworks/gpuworks-runner:cuda12.8-systemone1.0-r1`, runtime image ID `sha256:c62cf4f2687100144e0bcf0d57c026441351c7094fdba6b443b5d5803228da7f`. Deployment parallelism was `TP=1`.

Weights came from `FunAudioLLM/Qwen-Audio-3.1-Jev` on ModelScope. The recorded weight revision was `ce1b82a1d3a3`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Decisions (one yes/no question per request)
Audio duration (s) `9.267`.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 0.303 s | 3.275 req/s | 0.301 s | 0.307 s | 1.527 s |
| 4 | 8 | 0.954 s | 3.853 req/s | 0.859 s | 1.090 s | 2.076 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.
