# MOSS-TTS-Realtime

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm-omni0.30.0-r4`, runtime image ID `sha256:1228e9bd87fee116a6151708b7f464e9a366050a40e130362a6a89d93478ef52`. Deployment parallelism was `TP=1`.

Weights came from `openmoss/MOSS-TTS-Realtime` on ModelScope. The recorded weight revision was `5928e072811e`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Speech synthesis (short English sentences)
Input characters `116`, Reference audio duration (s) `9.267`.
Observed output audio duration 7.76–8.96 s.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 8.733 s | 0.116 req/s | 8.597 s | 8.963 s | 43.010 s |
| 4 | 8 | 31.043 s | 0.125 req/s | 31.067 s | 32.924 s | 63.968 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.
