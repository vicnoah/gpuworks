# gte-qwen2-1.5b-instruct

## GPUWorks benchmark results

### 910B (A2) · BF16 (`bf16-sglang-ascend-4ec9e7bd`) · 910B4 × 1 (32.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `sglang` (image version label `0.5.18`), image `gpuworks/gpuworks-runner:cann9.0-910b-sglang0.5.18-r2`, runtime image ID `sha256:33ddfa68fb06df4676e208dba917cde5f568c64e4baffd197175105c3781bb4f`. Deployment parallelism was `TP=1`. Profile launch options include `--attention-backend ascend`, `--dtype bfloat16`.

Weights came from `iic/gte-Qwen2-1.5B-instruct` on ModelScope. The recorded weight revision was `750efbb35b65`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Texts/request | Dimensions | Request latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 8 | 1536 | 0.147 s | 3.44 texts/s | 2.322 s | 5.608 s | 11.640 s |
| 4 | 8 | 8 | 1536 | 3.116 s | 7.11 texts/s | 4.126 s | 5.878 s | 8.999 s |

Each input combined 128 sampled English words with a fixed instruction. Every request returned vectors for all eight inputs.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Concurrency-1 throughput used the full 11.640 s wall-time window. 2/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 5.608 s. A rate estimated from p50 latency does not describe the full window.

End-to-end p50 at concurrency 4 was 21.25× the concurrency-1 value. The data does not isolate queueing, first-batch processing, or generation time.
