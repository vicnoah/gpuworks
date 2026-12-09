# Laya

Laya is a **System One decision model** (an open-weight Jev) from Convai Innovations: a ModernBERT-large encoder (421M parameters) with a decision head trained from scratch. This is the English checkpoint at the repository root, for routing, triage and guardrail decisions over English text. It does not generate text: given a shared `state` (text or JSON) and a set of typed questions, one forward pass returns probabilities for every question.

## Question types

| Type | criteria | Answer |
|---|---|---|
| `noul` | Optional; may describe the two values with `false` / `true` | `noul`, the probability of yes |
| `choice` | An object of option name → description, or a list of option names (up to 100) | `choice`, the selected option, `probabilities` and `confidence` |
| `score` | An ordered list of level descriptions (up to 32; values 0, 1, 2, …) | `score`, the probability-weighted expected level, `probabilities` and `legend` |

Each request takes 1–64 questions with at most 512 options across them, and a state of at most 50,000 characters. Reads English only; deploy Laya Multilingual for other languages. A state longer than 512 tokens is **truncated**, not refused.
Text only: a request with `images` is refused.

## Calling it

Once deployed, call it through the gateway's `POST /v1/systemone` (TypeSafe's System One wire format); the Playground's Decision page builds questions and shows the probabilities:

```bash
curl "$GPUWORKS_URL/v1/systemone" -H "Authorization: Bearer $GPUWORKS_API_KEY" -H "Content-Type: application/json" -d '{
  "model": "<service name>",
  "state": "Customer: I was charged twice for the same order, please refund the extra payment.",
  "questions": {
    "team": {"type": "choice", "instructions": "Which team should handle this?", "criteria": {"billing": "Payments and refunds", "delivery": "Shipping"}},
    "urgency": {"type": "score", "instructions": "How urgent is it?", "criteria": ["Low", "Medium", "High"]},
    "refund_requested": {"type": "noul", "instructions": "Does the customer ask for a refund?"}
  }
}'
```

The response carries only the System One contract's fields (`model`, `answers`, `usage`). `usage.input_tokens` counts input tokens; `usage.output_tokens` is always 0.

## What it is good for

English ticket routing, moderation and guardrails, intent detection, urgency scoring. Limits stated on the model card: accuracy drops noticeably past 20 options; `noul` can follow its `false:` / `true:` descriptions rather than the state,
so use a two-option `choice` when a yes/no answer must be stable; probabilities ship over-confident, so recalibrate on your own data before gating on a threshold.

## Notes

- The inference code is the image's `laya` package (0.4.31); the weights directory stays read-only and the tokenizer config is patched on a copy inside the container.
- The repository root also carries the multilingual and typed-decisions checkpoints, so the download is about 2.4 GB; only the root checkpoint runs.
- License: Apache-2.0.
- Model page: <https://huggingface.co/convaiinnovations/laya>

## GPUWorks benchmark results

### NVIDIA Turing and newer · FP16 (`fp16-callable-nvidia`) · GeForce RTX 2080 Ti × 1 (22.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `callable` (framework version unlabelled by the image), image `gpuworks/gpuworks-runner:cuda12.8-systemone1.0-r1`, runtime image ID `sha256:c62cf4f2687100144e0bcf0d57c026441351c7094fdba6b443b5d5803228da7f`. Deployment parallelism was `TP=1`.

Weights came from `convaiinnovations/laya` on ModelScope. The recorded weight revision was `062105b24939`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Decisions (one yes/no question per request)

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 0.059 s | 15.373 req/s | 0.064 s | 0.087 s | 0.325 s |
| 4 | 8 | 1.096 s | 3.596 req/s | 1.088 s | 2.091 s | 2.225 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

End-to-end p50 at concurrency 4 was 18.55× the concurrency-1 value. Overall throughput fell by 76.6%. The data does not isolate queueing, first-batch processing, or generation time.
