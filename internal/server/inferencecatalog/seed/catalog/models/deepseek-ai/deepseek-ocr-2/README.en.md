# DeepSeek-OCR-2

## GPUWorks benchmark results

### 910B (A2) · BF16 (`bf16-sglang-ascend-0b42c731`) · 910B4 × 1 (32.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `sglang` (image version label `0.5.18`), image `gpuworks/gpuworks-runner:cann9.0-910b-sglang0.5.18-r2`, runtime image ID `sha256:33ddfa68fb06df4676e208dba917cde5f568c64e4baffd197175105c3781bb4f`. Deployment parallelism was `TP=1`. Profile launch options include `--attention-backend ascend`, `--dtype bfloat16`.

Weights came from `deepseek-ai/DeepSeek-OCR-2` on Hugging Face. The recorded weight revision was `aaa02f381194`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

TTFT p50 rises sharply at concurrency 4. The run used one warm-up, and the recorded timings cannot distinguish queue wait from first-batch processing.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 467–480 | 128 | 74.05 ms | 5.835 ms | 155.16 token/s | 87.60 ms | 0.824 s | 0.850 s | 4.125 s |
| 4 | 8 | 470–479 | 128 | 1517.79 ms | 6.612 ms | 216.10 token/s | 2937.31 ms | 2.365 s | 3.788 s | 4.739 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

TTFT p50 at concurrency 4 was 20.50× the concurrency-1 value. The data does not isolate queueing, first-batch processing, or generation time.

### 910B (A2) · BF16 (`bf16-sglang-ascend-0b42c731`) · 910B4 × 1 (32.0 GiB per device) · Image OCR

Measurement recorded on 2026-12-07 (UTC+8). Engine `sglang` (image version label `0.5.18`), image `gpuworks/gpuworks-runner:cann9.0-910b-sglang0.5.18-r2`, runtime image ID `sha256:33ddfa68fb06df4676e208dba917cde5f568c64e4baffd197175105c3781bb4f`. Deployment parallelism was `TP=1`. Profile launch options include `--attention-backend ascend`, `--dtype bfloat16`.

Weights came from `deepseek-ai/DeepSeek-OCR-2` on Hugging Face. The recorded weight revision was `aaa02f381194`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 267 | 16 | 280.83 ms | 4.963 ms | 43.60 token/s | 283.14 ms | 0.365 s | 0.367 s | 1.835 s |
| 4 | 8 | 267 | 16 | 2152.38 ms | 5.623 ms | 28.26 token/s | 3456.78 ms | 2.258 s | 3.557 s | 4.530 s |

Each request contained a distinct synthetic 384 × 192 receipt. Every output was checked for the number printed in the image.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 omitted `ignore_eos`, finish reasons stop × 5. concurrency 4 omitted `ignore_eos`, finish reasons stop × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

TTFT p50 at concurrency 4 was 7.66× the concurrency-1 value. Overall throughput fell by 35.2%. The data does not isolate queueing, first-batch processing, or generation time.
