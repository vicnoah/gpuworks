# Qwen3-TTS-12Hz-1.7B-Base

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-base-1-7b-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm-omni0.30.0-r4`. Deployment parallelism was `TP=1`.

Weights came from `Qwen/Qwen3-TTS-12Hz-1.7B-Base` on ModelScope. The recorded weight revision was `dfb4a462f62f`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Speech synthesis (short English sentences)
Input characters `116`, Reference audio duration (s) `9.267`.
Observed output audio duration 8.08–8.80 s.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 1.583 s | 0.629 req/s | 1.585 s | 1.652 s | 7.950 s |
| 4 | 8 | 2.134 s | 1.823 req/s | 2.150 s | 2.235 s | 4.388 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.
