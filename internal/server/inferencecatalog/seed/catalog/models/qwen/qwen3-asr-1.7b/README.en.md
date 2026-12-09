# Qwen3-ASR-1.7B

## GPUWorks benchmark results

### 910B (A2) · BF16 (`bf16-sglang-ascend-1225fe73`) · 910B4 × 1 (32.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `sglang` (image version label `0.5.18`), image `gpuworks/gpuworks-runner:cann9.0-910b-sglang0.5.18-r2`, runtime image ID `sha256:33ddfa68fb06df4676e208dba917cde5f568c64e4baffd197175105c3781bb4f`. Deployment parallelism was `TP=1`. Profile launch options include `--dtype bfloat16`.

Weights came from `Qwen/Qwen3-ASR-1.7B` on ModelScope. The recorded weight revision was `a04930dbe541`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Transcription (mono WAV with synthetic speech)
Audio duration (s) `9.267`.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 0.512 s | 0.789 req/s | 1.267 s | 3.304 s | 6.341 s |
| 4 | 8 | 3.572 s | 1.105 req/s | 3.577 s | 6.438 s | 7.239 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Concurrency-1 throughput used the full 6.341 s wall-time window. 2/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 3.304 s. A rate estimated from p50 latency does not describe the full window.
