# Nemotron 3 Embed 1B BF16

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4`, runtime image ID `sha256:cc8079ab991e3bb69602efcbb7c716b4ead4956d7f70c2c089f929aa59f8a73f`. Deployment parallelism was `TP=1`.

Weights came from `nvidia/Nemotron-3-Embed-1B-BF16` on Hugging Face. The recorded weight revision was `c0c9fea93ea4`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Texts/request | Dimensions | Request latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 8 | 2048 | 0.169 s | 13.43 texts/s | 0.584 s | 2.240 s | 2.978 s |
| 4 | 8 | 8 | 2048 | 8.350 s | 3.81 texts/s | 8.339 s | 16.468 s | 16.787 s |

Each input combined 128 sampled English words with a fixed instruction. Every request returned vectors for all eight inputs.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Concurrency-1 throughput used the full 2.978 s wall-time window. 1/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 2.240 s. A rate estimated from p50 latency does not describe the full window.

End-to-end p50 at concurrency 4 was 49.55× the concurrency-1 value. Overall throughput fell by 71.6%. The data does not isolate queueing, first-batch processing, or generation time.
