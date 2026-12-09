# qwen3-embedding-0.6b

## GPUWorks benchmark results

### 910B (A2) · INT8 GPTQ (`int4-sglang-ascend-1f199710`) · 910B4 × 1 (32.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `sglang` (image version label `0.5.18`), image `gpuworks/gpuworks-runner:cann9.0-910b-sglang0.5.18-r2`, runtime image ID `sha256:33ddfa68fb06df4676e208dba917cde5f568c64e4baffd197175105c3781bb4f`. Deployment parallelism was `TP=1`. Profile launch options include `--attention-backend ascend`, `--quantization gptq`, `--dtype bfloat16`.

Weights came from `AXERA-TECH/Qwen3-Embedding-0.6B-GPTQ-Int8` on Hugging Face. The recorded weight revision was `4c972fca3731`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Texts/request | Dimensions | Request latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 8 | 1024 | 3.034 s | 1.43 texts/s | 5.594 s | 13.621 s | 27.986 s |
| 4 | 8 | 8 | 1024 | 6.487 s | 4.05 texts/s | 7.093 s | 9.327 s | 15.803 s |

Each input combined 420 sampled English words with a fixed instruction. Every request returned vectors for all eight inputs.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Concurrency-1 throughput used the full 27.986 s wall-time window. 2/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 13.621 s. A rate estimated from p50 latency does not describe the full window.
