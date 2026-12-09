# Higgs Audio V3 TTS

## GPUWorks benchmark results

### Ampere+ · BF16 (`bf16-vllm-nvidia-general`) · GeForce RTX 3090 × 1 (24.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.30.0`), image `gpuworks/gpuworks-runner:cuda13.0-vllm-omni0.30.0-r4`. Deployment parallelism was `TP=1`.

Weights came from `bosonai/higgs-tts-3-4b` on ModelScope. The recorded weight revision was `337c2e754886`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Speech synthesis (short English sentences)
Input characters `116`.
Observed output audio duration 6.60–8.24 s.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 6.702 s | 0.149 req/s | 6.726 s | 6.844 s | 33.632 s |
| 4 | 8 | 12.805 s | 0.298 req/s | 12.108 s | 16.287 s | 26.805 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

### PPU · BF16 (`bf16-vllm-ppu-7556c17e`) · PPU-ZW810E × 1 (96.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.23.0`), image `gpuworks/gpuworks-runner:hggc13.0-vllm0.23.0-r2`, runtime image ID `sha256:50452109e67a5d12439d52fab90083d9d9c0c867f6239d8d4601070ac84fd7c7`. Deployment parallelism was `TP=1`.

Weights came from `bosonai/higgs-tts-3-4b` on Hugging Face. The recorded weight revision was `7556c17e0520`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Speech synthesis (short English sentences)
Input characters `116`.
Observed output audio duration 6.56–18.32 s.

One of the eight concurrency-4 samples returned 18.32 s of audio (879,404 bytes); the other seven ranged from 6.56 to 7.88 s. The raw record preserves only audio size, duration and end-to-end latency, not the audio payload or stop metadata, so it cannot establish whether the long sample was repeated speech, normal longer synthesis, or an abnormal stop.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 2.905 s | 0.340 req/s | 2.939 s | 3.162 s | 14.699 s |
| 4 | 8 | 3.222 s | 0.744 req/s | 3.801 s | 7.503 s | 10.758 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.
