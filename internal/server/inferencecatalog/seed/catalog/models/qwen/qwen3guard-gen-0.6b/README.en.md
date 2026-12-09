# Qwen3Guard-Gen-0.6B

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-tiny-0-6b-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4`, runtime image ID `sha256:cc8079ab991e3bb69602efcbb7c716b4ead4956d7f70c2c089f929aa59f8a73f`. Deployment parallelism was `TP=1`.

Weights came from `Qwen/Qwen3Guard-Gen-0.6B` on ModelScope. The recorded weight revision was `9812ecb552e9`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

TTFT p50 rises sharply at concurrency 4. The run used one warm-up, and the recorded timings cannot distinguish queue wait from first-batch processing.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 790–812 | 128 | 41.82 ms | Unobservable | 354.78 token/s | 53.54 ms | 0.360 s | 0.366 s | 1.804 s |
| 4 | 8 | 798–813 | 128 | 3970.44 ms | Unobservable | 115.52 token/s | 7871.05 ms | 4.423 s | 8.347 s | 8.864 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.
TPOT is unobservable where streaming chunks do not expose reliable per-token arrival intervals. Throughput still uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

TTFT p50 at concurrency 4 was 94.95× the concurrency-1 value. Overall throughput fell by 67.4%. The data does not isolate queueing, first-batch processing, or generation time.
