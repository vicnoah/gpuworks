# jina embeddings v5 text small clustering

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4`, runtime image ID `sha256:cc8079ab991e3bb69602efcbb7c716b4ead4956d7f70c2c089f929aa59f8a73f`. Deployment parallelism was `TP=1`.

Weights came from `jinaai/jina-embeddings-v5-text-small-clustering` on ModelScope. The recorded weight revision was `c5d44078ac59`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Texts/request | Dimensions | Request latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 8 | 1024 | 0.068 s | 5.59 texts/s | 1.423 s | 6.873 s | 7.152 s |
| 4 | 8 | 8 | 1024 | 2.426 s | 13.10 texts/s | 2.428 s | 4.787 s | 4.886 s |

Each input combined 128 sampled English words with a fixed instruction. Every request returned vectors for all eight inputs.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Concurrency-1 throughput used the full 7.152 s wall-time window. 1/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 6.873 s. A rate estimated from p50 latency does not describe the full window.

End-to-end p50 at concurrency 4 was 35.76× the concurrency-1 value. The data does not isolate queueing, first-batch processing, or generation time.
