# wan2.1-t2v-1.3b-diffusers

## GPUWorks benchmark results

### 910B (A2) · BF16 (`bf16-sglang-ascend-6f557629`) · 910B4 × 1 (32.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `sglang` (image version label `0.5.18`), image `gpuworks/gpuworks-runner:cann9.0-910b-sglang0.5.18-r2`, runtime image ID `sha256:33ddfa68fb06df4676e208dba917cde5f568c64e4baffd197175105c3781bb4f`. Deployment parallelism was `TP=1`.

Weights came from `Wan-AI/Wan2.1-T2V-1.3B-Diffusers` on ModelScope. The recorded weight revision was `9c0c3b1a54ef`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

Video generation (including polling and artifact retrieval)
Requested video duration (s) `4`.

| Client concurrency | Valid requests | End-to-end latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 3 | 378.569 s | 0.003 req/s | 378.231 s | 378.595 s | 1134.694 s |

In the measurement, concurrency 1 submitted 3 and kept 3. No requests failed or were excluded at these points. Warm-up ran separately. P50 summarizes the small samples shown in the table.
