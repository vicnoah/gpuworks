# Qwen3.5-397B

## GPUWorks benchmark results

### Ada+ · FP8 (`fp8-sglang-nvidia-general`) · H20-3e × 8 (140.4 GiB per device)

Measurement recorded on 2026-12-08 (UTC+8). Engine `sglang` (image version label `0.5.21`), image `gpuworks/gpuworks-runner:cuda13.0-sglang0.5.21-r2`, runtime image ID `sha256:055618727df3f9baf4ecdb1240e73e2ee4085f318b606f8c93a8eb9a79a6c24c`. Deployment parallelism was `TP=8`. Profile launch options include `--reasoning-parser qwen3`.

Weights came from `Qwen/Qwen3.5-397B-A17B-FP8` on Hugging Face. The recorded weight revision was `ea5b4f81096f`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 510–530 | 128 | 81.63 ms | 7.298 ms | 125.99 token/s | 108.07 ms | 1.015 s | 1.032 s | 5.080 s |
| 4 | 8 | 508–531 | 128 | 349.37 ms | 9.108 ms | 327.63 token/s | 519.40 ms | 1.560 s | 1.814 s | 3.125 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.
