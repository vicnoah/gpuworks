# Voxtral-Mini-4B-Realtime-2602

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4`, runtime image ID `sha256:cc8079ab991e3bb69602efcbb7c716b4ead4956d7f70c2c089f929aa59f8a73f`. Deployment parallelism was `TP=1`.

Weights came from `mistralai/Voxtral-Mini-4B-Realtime-2602` on ModelScope. The recorded weight revision was `141644289778`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Realtime transcription (16-kHz mono PCM16 over WebSocket)
Audio duration (s) `9.270`.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 2.903 s | 0.343 req/s | 2.906 s | 2.960 s | 14.566 s |
| 4 | 8 | 5.157 s | 0.772 req/s | 5.156 s | 5.894 s | 10.361 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.
