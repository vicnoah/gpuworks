# Jina Reranker m0

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.31.0`), image `gpuworks/gpuworks-runner:cuda12.9-vllm0.31.0-r2`, runtime image ID `sha256:e836b804e1db938f5437d842a443bcd62c4d9df89fbe1d4118a1a3ab4c07a697`. Deployment parallelism was `TP=1`. Profile launch options include `--enforce-eager`.

Weights came from `jinaai/jina-reranker-m0` on ModelScope. The recorded weight revision was `9b9f4fc0c6e6`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Reranking (one query and eight candidates per request)

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 0.068 s | 13.654 req/s | 0.073 s | 0.091 s | 0.366 s |
| 4 | 8 | 0.103 s | 38.061 req/s | 0.102 s | 0.104 s | 0.210 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.
