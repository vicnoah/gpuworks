# PaddleOCR-VL-1.6

## GPUWorks benchmark results

### K100 / BW · BF16 (`bf16-vllm-hygon-d464cf67`) · K100_AI × 1 (64.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.18.1`), image `gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r2`, runtime image ID `sha256:0bb4137a1419328ea2c822ff2c7dab0b41f6a720742347f59bdd70e156e028e1`. Deployment parallelism was `TP=1`. Profile launch options include `--dtype bfloat16`.

Weights came from `PaddlePaddle/PaddleOCR-VL-1.6` on ModelScope. The recorded weight revision was `9164b4090ec1`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 582–609 | 128 | 54.30 ms | 3.570 ms | 245.85 token/s | 76.97 ms | 0.520 s | 0.529 s | 2.603 s |
| 4 | 8 | 569–604 | 128 | 81.43 ms | 4.154 ms | 828.09 token/s | 96.14 ms | 0.615 s | 0.625 s | 1.237 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

### K100 / BW · BF16 (`bf16-vllm-hygon-d464cf67`) · K100_AI × 1 (64.0 GiB per device) · Image OCR

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.18.1`), image `gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r2`, runtime image ID `sha256:0bb4137a1419328ea2c822ff2c7dab0b41f6a720742347f59bdd70e156e028e1`. Deployment parallelism was `TP=1`. Profile launch options include `--dtype bfloat16`.

Weights came from `PaddlePaddle/PaddleOCR-VL-1.6` on ModelScope. The recorded weight revision was `9164b4090ec1`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 166 | 18 | 157.75 ms | 3.364 ms | 79.18 token/s | 175.46 ms | 0.226 s | 0.236 s | 1.137 s |
| 4 | 8 | 166 | 18 | 496.35 ms | 3.600 ms | 125.74 token/s | 530.19 ms | 0.567 s | 0.598 s | 1.145 s |

Each request contained a distinct synthetic 384 × 192 receipt. Every output was checked for the number printed in the image.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 omitted `ignore_eos`, finish reasons stop × 5. concurrency 4 omitted `ignore_eos`, finish reasons stop × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.
