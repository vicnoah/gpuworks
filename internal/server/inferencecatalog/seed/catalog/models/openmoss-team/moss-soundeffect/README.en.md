# MOSS-SoundEffect

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · H20-3e × 1 (140.4 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm-omni0.30.0-r4`, runtime image ID `sha256:1228e9bd87fee116a6151708b7f464e9a366050a40e130362a6a89d93478ef52`. Deployment parallelism was `TP=1`. Profile launch options include `--gpu-memory-utilization 0.75`, `--enforce-eager`.

Weights came from `OpenMOSS-Team/MOSS-SoundEffect` on Hugging Face. The recorded weight revision was `1cc77ff2357c`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Speech synthesis (short English sentences)
Input characters `75`.
Observed output audio duration 10.08–10.16 s.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 3.226 s | 0.307 req/s | 3.255 s | 3.360 s | 16.279 s |
| 4 | 8 | 3.898 s | 0.920 req/s | 4.046 s | 4.805 s | 8.695 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.
