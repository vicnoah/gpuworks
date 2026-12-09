# Unlimited-OCR

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-sglang-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device) · Image OCR

Measurement recorded on 2026-12-07 (UTC+8). Engine `sglang` (image version label `0.5.21`), image `gpuworks/gpuworks-runner:cuda13.0-sglang0.5.21-r2`, runtime image ID `sha256:055618727df3f9baf4ecdb1240e73e2ee4085f318b606f8c93a8eb9a79a6c24c`. Deployment parallelism was `TP=1`. Profile launch options include `--attention-backend fa3`, `--disable-radix-cache`.

Weights came from `baidu/Unlimited-OCR` on Hugging Face. The recorded weight revision was `07dea832e22a`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 277 | 60 | 157.57 ms | 2.277 ms | 196.34 token/s | 187.20 ms | 0.305 s | 0.328 s | 1.528 s |
| 4 | 8 | 277 | 60 | 1103.77 ms | 2.698 ms | 186.69 token/s | 1727.98 ms | 1.279 s | 1.907 s | 2.571 s |

Each request contained a distinct synthetic 384 × 192 receipt. Every output was checked for the number printed in the image.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 omitted `ignore_eos`, finish reasons stop × 5. concurrency 4 omitted `ignore_eos`, finish reasons stop × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

TTFT p50 at concurrency 4 was 7.00× the concurrency-1 value. Overall throughput fell by 4.9%. The data does not isolate queueing, first-batch processing, or generation time.
