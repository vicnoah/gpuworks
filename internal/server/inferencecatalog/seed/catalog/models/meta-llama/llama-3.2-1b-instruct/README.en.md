# Llama-3.2-1B-Instruct

## GPUWorks benchmark results

### 910B (A2) · BF16 (`bf16-sglang-ascend-e98c5654`) · 910B4 × 1 (32.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `sglang` (image version label `0.5.18`), image `gpuworks/gpuworks-runner:cann9.0-910b-sglang0.5.18-r2`, runtime image ID `sha256:33ddfa68fb06df4676e208dba917cde5f568c64e4baffd197175105c3781bb4f`. Deployment parallelism was `TP=1`. Profile launch options include `--dtype bfloat16`.

Weights came from `LLM-Research/Llama-3.2-1B-Instruct` on ModelScope. The recorded weight revision was `d3e551343d4d`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

TTFT p50 rises sharply at concurrency 4. The run used one warm-up, and the recorded timings cannot distinguish queue wait from first-batch processing.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 526–539 | 128 | 58.23 ms | 6.547 ms | 92.70 token/s | 80.76 ms | 1.380 s | 3.314 s | 6.904 s |
| 4 | 8 | 531–551 | 128 | 1347.67 ms | 6.958 ms | 229.06 token/s | 2628.88 ms | 2.232 s | 3.480 s | 4.470 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

Concurrency-1 throughput used the full 6.904 s wall-time window. 1/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 3.314 s. A rate estimated from p50 latency does not describe the full window.

TTFT p50 at concurrency 4 was 23.15× the concurrency-1 value. The data does not isolate queueing, first-batch processing, or generation time.
