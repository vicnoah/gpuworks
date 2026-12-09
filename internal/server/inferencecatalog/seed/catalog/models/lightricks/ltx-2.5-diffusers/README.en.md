# LTX-2.5

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · H20-3e × 2 (140.4 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm-omni0.30.0-r4`, runtime image ID `sha256:1228e9bd87fee116a6151708b7f464e9a366050a40e130362a6a89d93478ef52`. Deployment parallelism was `TP=2`.

Weights came from `Lightricks/LTX-2.5-Diffusers` on ModelScope. The recorded weight revision was `19e41671be83`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Video generation (including polling and artifact retrieval)
Frames per second `24`, Frames `17`.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 3 | 27.283 s | 0.036 req/s | 27.583 s | 28.220 s | 82.753 s |

In the measurement, concurrency 1 submitted 3 and kept 3. No requests failed or were excluded at these points. Warm-up ran separately. P50 summarizes the small samples shown in the table.
