# affect_of_removing_misalligned_examples-quant_removed

## GPUWorks benchmark results

### PPU · BF16 (`bf16-vllm-ppu-64d65baa`) · PPU-ZW810E × 1 (96.0 GiB per device)

Measurement recorded on 2026-12-07 (UTC+8). Engine `vllm` (image version label `0.23.0`), image `gpuworks/gpuworks-runner:hggc13.0-vllm0.23.0-r2`, runtime image ID `sha256:50452109e67a5d12439d52fab90083d9d9c0c867f6239d8d4601070ac84fd7c7`. Deployment parallelism was `TP=1`. Profile launch options include `--tensor-parallel-size 1`, `--pipeline-parallel-size 1`, `--max-model-len 4096`, `--max-num-seqs 8`, `--gpu-memory-utilization 0.88`.

Weights came from `DarianNLP/affect_of_removing_misalligned_examples-quant_removed` on Hugging Face. The recorded weight revision was `64d65baa2803`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 533–549 | 128 | 53.92 ms | 4.430 ms | 169.25 token/s | 83.62 ms | 0.756 s | 1.299 s | 3.781 s |
| 4 | 8 | 531–551 | 128 | 133.44 ms | 5.121 ms | 646.10 token/s | 149.62 ms | 0.788 s | 0.797 s | 1.585 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.
