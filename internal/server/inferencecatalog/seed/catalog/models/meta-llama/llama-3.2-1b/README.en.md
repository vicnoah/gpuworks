# Llama-3.2-1B

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4`, runtime image ID `sha256:cc8079ab991e3bb69602efcbb7c716b4ead4956d7f70c2c089f929aa59f8a73f`. Deployment parallelism was `TP=1`.

Weights came from `meta-llama/Llama-3.2-1B` on Hugging Face. The recorded weight revision was `4e20de362430`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Text completion (128-token output cap)

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 0.506 s | 2.261 req/s | 0.442 s | 0.523 s | 2.212 s |
| 4 | 8 | 2.165 s | 1.730 req/s | 2.239 s | 4.068 s | 4.624 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

End-to-end p50 at concurrency 4 was 4.28× the concurrency-1 value. Overall throughput fell by 23.5%. The data does not isolate queueing, first-batch processing, or generation time.
