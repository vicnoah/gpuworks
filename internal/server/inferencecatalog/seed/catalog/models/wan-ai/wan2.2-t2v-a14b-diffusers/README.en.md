# Wan2.2

## GPUWorks benchmark results

### PPU · BF16 · 2 GPUs (`bf16-vllm-ppu-5be7df96`) · PPU-ZW810E × 2 (96.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.23.0`), image `gpuworks/gpuworks-runner:hggc13.0-vllm0.23.0-r2`, runtime image ID `sha256:50452109e67a5d12439d52fab90083d9d9c0c867f6239d8d4601070ac84fd7c7`. Deployment parallelism was `TP=2`.

Weights came from `Wan-AI/Wan2.2-T2V-A14B-Diffusers` on ModelScope. The recorded weight revision was `30fe580f5453`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Video generation (including polling and artifact retrieval)
Requested resolution `640x360`, Frames per second `8`, Frames `9`.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 3 | 22.176 s | 0.024 req/s | 41.184 s | 79.723 s | 123.554 s |

In the measurement, concurrency 1 submitted 3 and kept 3. No requests failed or were excluded at these points. Warm-up ran separately. P50 summarizes the small samples shown in the table.

Concurrency-1 throughput used the full 123.554 s wall-time window. 1/3 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 79.723 s. A rate estimated from p50 latency does not describe the full window.
