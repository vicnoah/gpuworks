# Llama-3.2-3B-Instruct

## GPUWorks benchmark results

### Ampere+ · INT8 W8A8 (`int8-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4`. Deployment parallelism was `TP=1`.

Weights came from `RedHatAI/Llama-3.2-3B-Instruct-quantized.w8a8` on ModelScope. The recorded weight revision was `ae11133c042f`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 524–551 | 128 | 49.92 ms | 6.141 ms | 80.11 token/s | 66.24 ms | 1.597 s | 4.640 s | 7.989 s |
| 4 | 8 | 526–546 | 128 | 98.58 ms | 6.719 ms | 531.20 token/s | 120.67 ms | 0.959 s | 0.965 s | 1.928 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

Concurrency-1 throughput used the full 7.989 s wall-time window. 1/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 4.640 s. A rate estimated from p50 latency does not describe the full window.

A few slow decoding requests affected the concurrency-1 throughput in this window. Steady-state single-request throughput requires a separate measurement.
