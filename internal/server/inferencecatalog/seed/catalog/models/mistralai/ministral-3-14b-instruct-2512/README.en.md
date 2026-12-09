# Ministral-3-14B-Instruct-2512

## GPUWorks benchmark results

### Hopper+ · FP8 (`fp8-default-vllm-nvidia-general`) · H20-3e × 1 (140.4 GiB per device)

Measurement recorded on 2026-12-08 (UTC+8). Engine `vllm` (image version label `0.31.0`), image `gpuworks/gpuworks-runner:cuda12.9-vllm0.31.0-r2`, runtime image ID `sha256:e836b804e1db938f5437d842a443bcd62c4d9df89fbe1d4118a1a3ab4c07a697`. Deployment parallelism was `TP=1`.

Weights came from `mistralai/Ministral-3-14B-Instruct-2512` on Hugging Face. The recorded weight revision was `29439f81c2be`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 495–512 | 128 | 277.78 ms | 5.609 ms | 127.59 token/s | 304.61 ms | 1.002 s | 1.026 s | 5.016 s |
| 4 | 8 | 492–510 | 128 | 680.52 ms | 5.876 ms | 329.58 token/s | 899.95 ms | 1.466 s | 1.755 s | 3.107 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.
