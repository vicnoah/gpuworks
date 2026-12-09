# BAAI/bge-m3 PPU alias

## GPUWorks benchmark results

### PPU · BF16 (`bf16-vllm-ppu-5617a9f6-alias`) · PPU-ZW810E × 1 (96.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.23.0`), image `gpuworks/gpuworks-runner:hggc13.0-vllm0.23.0-r2`, runtime image ID `sha256:50452109e67a5d12439d52fab90083d9d9c0c867f6239d8d4601070ac84fd7c7`. Deployment parallelism was `TP=1`. Profile launch options include `--tensor-parallel-size 1`, `--max-model-len 512`, `--gpu-memory-utilization 0.90`, `--enforce-eager`.

Weights came from `BAAI/bge-m3` on ModelScope. The recorded weight revision was `a46a13810c9d`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Texts/request | Dimensions | Request latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 8 | 1024 | 0.055 s | 126.86 texts/s | 0.060 s | 0.080 s | 0.315 s |
| 4 | 8 | 8 | 1024 | 0.100 s | 292.38 texts/s | 0.097 s | 0.121 s | 0.219 s |

Each input combined 128 sampled English words with a fixed instruction. Every request returned vectors for all eight inputs.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.
