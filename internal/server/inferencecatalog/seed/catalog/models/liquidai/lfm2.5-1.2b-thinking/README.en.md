# LFM2.5 1.2B Thinking

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4`, runtime image ID `sha256:cc8079ab991e3bb69602efcbb7c716b4ead4956d7f70c2c089f929aa59f8a73f`. Deployment parallelism was `TP=1`. Profile launch options include `--reasoning-parser qwen3`.

Weights came from `LiquidAI/LFM2.5-1.2B-Thinking` on ModelScope. The recorded weight revision was `b960e22a3515`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

TTFT p50 rises sharply at concurrency 4. The run used one warm-up, and the recorded timings cannot distinguish queue wait from first-batch processing.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 528–541 | 128 | 63.07 ms | 3.424 ms | 130.92 token/s | 1395.79 ms | 0.977 s | 1.830 s | 4.888 s |
| 4 | 8 | 516–548 | 128 | 2722.90 ms | 3.969 ms | 158.21 token/s | 3328.80 ms | 3.233 s | 3.839 s | 6.472 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

Concurrency-1 throughput used the full 4.888 s wall-time window. 2/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 1.830 s. A rate estimated from p50 latency does not describe the full window.

TTFT p50 at concurrency 4 was 43.18× the concurrency-1 value. The data does not isolate queueing, first-batch processing, or generation time.

A few slow decoding requests affected the concurrency-1 throughput in this window. Steady-state single-request throughput requires a separate measurement.
