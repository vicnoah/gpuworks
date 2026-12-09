# minicpm-v-2_6

## GPUWorks benchmark results

### 910B (A2) · BF16 (`bf16-sglang-ascend-ab4e20aa`) · 910B4 × 1 (32.0 GiB per device) · Image OCR

Measurement recorded on 2026-12-08 (UTC+8). Engine `sglang` (image version label `0.5.18`), image `gpuworks/gpuworks-runner:cann9.0-910b-sglang0.5.18-r2`, runtime image ID `sha256:33ddfa68fb06df4676e208dba917cde5f568c64e4baffd197175105c3781bb4f`. Deployment parallelism was `TP=1`. Profile launch options include `--attention-backend ascend`.

Weights came from `OpenBMB/MiniCPM-V-2_6` on ModelScope. The recorded weight revision was `9b7bcc077654`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 101 | 31 | 169.95 ms | 21.621 ms | 21.38 token/s | 181.06 ms | 1.448 s | 3.881 s | 7.249 s |
| 4 | 8 | 101 | 31 | 1823.69 ms | 23.212 ms | 47.67 token/s | 3284.57 ms | 2.591 s | 4.014 s | 5.202 s |

Each request contained a distinct synthetic 384 × 192 receipt. Every output was checked for the number printed in the image.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 omitted `ignore_eos`, finish reasons stop × 5. concurrency 4 omitted `ignore_eos`, finish reasons stop × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

Concurrency-1 throughput used the full 7.249 s wall-time window. 1/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 3.881 s. A rate estimated from p50 latency does not describe the full window.

TTFT p50 at concurrency 4 was 10.73× the concurrency-1 value. The data does not isolate queueing, first-batch processing, or generation time.

A few slow decoding requests affected the concurrency-1 throughput in this window. Steady-state single-request throughput requires a separate measurement.
