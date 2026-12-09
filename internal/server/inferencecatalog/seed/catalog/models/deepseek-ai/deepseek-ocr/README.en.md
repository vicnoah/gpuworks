# DeepSeek-OCR

## GPUWorks benchmark results

### 910B (A2) · BF16 (`bf16-vllm-ascend-6baa496b`) · 910B4 × 1 (32.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.26.0`), image `gpuworks/gpuworks-runner:cann9.1-910b-vllm0.26.0rc1-r2`, runtime image ID `sha256:666d1c1e229550cba649123edbd5a8407e33ef7a2ea24f12c60ae3d3353a78ea`. Deployment parallelism was `TP=1`. Profile launch options include `--dtype bfloat16`.

Weights came from `deepseek-ai/DeepSeek-OCR` on Hugging Face. The recorded weight revision was `9f30c71f441d`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 468–479 | 128 | 73.28 ms | 6.403 ms | 143.67 token/s | 96.44 ms | 0.890 s | 0.912 s | 4.455 s |
| 4 | 8 | 470–480 | 128 | 125.68 ms | 6.949 ms | 502.72 token/s | 133.88 ms | 1.014 s | 1.048 s | 2.037 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

### 910B (A2) · BF16 (`bf16-vllm-ascend-6baa496b`) · 910B4 × 1 (32.0 GiB per device) · Image OCR

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.26.0`), image `gpuworks/gpuworks-runner:cann9.1-910b-vllm0.26.0rc1-r2`, runtime image ID `sha256:666d1c1e229550cba649123edbd5a8407e33ef7a2ea24f12c60ae3d3353a78ea`. Deployment parallelism was `TP=1`. Profile launch options include `--dtype bfloat16`.

Weights came from `deepseek-ai/DeepSeek-OCR` on Hugging Face. The recorded weight revision was `9f30c71f441d`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 287 | 15 | 175.41 ms | 5.180 ms | 58.04 token/s | 188.79 ms | 0.257 s | 0.268 s | 1.292 s |
| 4 | 8 | 287 | 15 | 377.99 ms | 5.895 ms | 121.69 token/s | 426.06 ms | 0.488 s | 0.521 s | 0.986 s |

Each request contained a distinct synthetic 384 × 192 receipt. Every output was checked for the number printed in the image.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 omitted `ignore_eos`, finish reasons stop × 5. concurrency 4 omitted `ignore_eos`, finish reasons stop × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.
