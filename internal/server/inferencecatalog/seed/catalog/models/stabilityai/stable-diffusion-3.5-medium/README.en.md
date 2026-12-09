# stable-diffusion-3.5-medium

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-default-vllm-nvidia-general`) · GeForce RTX 3090 × 3 (24.0 GiB per device)

Measurement recorded on 2026-12-08 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm-omni0.30.0-r4`, runtime image ID `sha256:1228e9bd87fee116a6151708b7f464e9a366050a40e130362a6a89d93478ef52`. Deployment parallelism was `TP=3`.

Weights came from `stabilityai/stable-diffusion-3.5-medium` on ModelScope. The recorded weight revision was `fe81289a07ee`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Text-to-image (one image per request)
Requested resolution `1024x1024`.
Observed output resolution `1024x1024`.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 3 | 6.588 s | 0.152 req/s | 6.593 s | 6.626 s | 19.781 s |

In the measurement, concurrency 1 submitted 3 and kept 3. No requests failed or were excluded at these points. Warm-up ran separately. P50 summarizes the small samples shown in the table.
