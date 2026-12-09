# Jina Embeddings v5 Text Small

## GPUWorks benchmark results

### 910B (A2) · BF16 (`bf16-vllm-ascend-d5dadb85`) · 910B4 × 1 (32.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.26.0`), image `gpuworks/gpuworks-runner:cann9.1-910b-vllm0.26.0rc1-r2`, runtime image ID `sha256:666d1c1e229550cba649123edbd5a8407e33ef7a2ea24f12c60ae3d3353a78ea`. Deployment parallelism was `TP=1`. Profile launch options include `--dtype bfloat16`.

Weights came from `jinaai/jina-embeddings-v5-text-small` on ModelScope. The recorded weight revision was `b615e0e4b00a`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Texts/request | Dimensions | Request latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 8 | 1024 | 0.142 s | 53.68 texts/s | 0.141 s | 0.151 s | 0.745 s |
| 4 | 8 | 8 | 1024 | 0.163 s | 164.28 texts/s | 0.167 s | 0.199 s | 0.390 s |

Each input combined 128 sampled English words with a fixed instruction. Every request returned vectors for all eight inputs.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.
