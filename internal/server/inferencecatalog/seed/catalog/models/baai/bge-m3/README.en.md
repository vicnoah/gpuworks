# bge-m3

## GPUWorks benchmark results

### K100 / BW · BF16 (`bf16-vllm-hygon-a2d17323`) · K100_AI × 1 (64.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.18.1`), image `gpuworks/gpuworks-runner:dtk26.04-vllm0.18.1-r2`, runtime image ID `sha256:0bb4137a1419328ea2c822ff2c7dab0b41f6a720742347f59bdd70e156e028e1`. Deployment parallelism was `TP=1`. Profile launch options include `--dtype bfloat16`.

Weights came from `BAAI/bge-m3` on ModelScope. The recorded weight revision was `a46a13810c9d`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Texts/request | Dimensions | Request latency p50 | End-to-end throughput | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 8 | 1024 | 0.200 s | 29.78 texts/s | 0.259 s | 0.526 s | 1.343 s |
| 4 | 8 | 8 | 1024 | 0.555 s | 48.41 texts/s | 0.530 s | 0.660 s | 1.322 s |

Each input combined 128 sampled English words with a fixed instruction. Every request returned vectors for all eight inputs.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Concurrency-1 throughput used the full 1.343 s wall-time window. 1/5 samples exceeded 1.5 times the median by at least a 50 ms difference from the median. The maximum was 0.526 s. A rate estimated from p50 latency does not describe the full window.
