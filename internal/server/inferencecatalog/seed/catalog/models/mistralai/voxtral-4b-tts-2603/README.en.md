# Voxtral-4B-TTS-2603

## GPUWorks benchmark results

### PPU · BF16 (`bf16-vllm-ppu-b81be46c`) · PPU-ZW810E × 1 (96.0 GiB per device)

Measurement recorded on 2026-12-08 (UTC+8). Engine `vllm` (image version label `0.23.0`), image `gpuworks/gpuworks-runner:hggc13.0-vllm0.23.0-r2`, runtime image ID `sha256:50452109e67a5d12439d52fab90083d9d9c0c867f6239d8d4601070ac84fd7c7`. Deployment parallelism was `TP=1`.

Weights came from `mistralai/Voxtral-4B-TTS-2603` on ModelScope. The recorded weight revision was `4aaafdccdf8f`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Speech synthesis (short English sentences)
Input characters `116`, Voice `casual_female`.
Observed output audio duration 6.40–8.48 s.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 1.145 s | 0.879 req/s | 1.137 s | 1.177 s | 5.691 s |
| 4 | 8 | 7.893 s | 0.505 req/s | 7.116 s | 11.352 s | 15.827 s |

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

End-to-end p50 at concurrency 4 was 6.89× the concurrency-1 value. Overall throughput fell by 42.5%. The data does not isolate queueing, first-batch processing, or generation time.
