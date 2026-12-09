# Qwen3 0.6b

## GPUWorks benchmark results

### 910B (A2) · INT8 W8A16 (`int8-vllm-ascend-edd19286`) · 910B4 × 1 (32.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.26.0`), image `gpuworks/gpuworks-runner:cann9.1-910b-vllm0.26.0rc1-r2`, runtime image ID `sha256:666d1c1e229550cba649123edbd5a8407e33ef7a2ea24f12c60ae3d3353a78ea`. Deployment parallelism was `TP=1`. Profile launch options include `--dtype bfloat16`, `--quantization ascend`.

Weights came from `vllm-ascend/Qwen3-0.6B-W8A16` on ModelScope. The recorded weight revision was `982e3e077fed`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 509–523 | 128 | 84.59 ms | 9.012 ms | 103.78 token/s | 103.09 ms | 1.233 s | 1.255 s | 6.167 s |
| 4 | 8 | 503–534 | 128 | 132.20 ms | 9.176 ms | 392.99 token/s | 134.91 ms | 1.301 s | 1.306 s | 2.606 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.
