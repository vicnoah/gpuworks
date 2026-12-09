# Qwen2.5-VL-72B-Instruct-AWQ PPU alias

## GPUWorks benchmark results

### PPU · INT4 AWQ (`awq-vllm-ppu-c8b87d4b`) · PPU-ZW810E × 1 (96.0 GiB per device)

Measurement recorded on 2026-12-08 (UTC+8). Engine `vllm` (image version label `0.23.0`), image `gpuworks/gpuworks-runner:hggc13.0-vllm0.23.0-r2`, runtime image ID `sha256:50452109e67a5d12439d52fab90083d9d9c0c867f6239d8d4601070ac84fd7c7`. Deployment parallelism was `TP=1`. Profile launch options include `--tensor-parallel-size 1`, `--max-model-len 128000`, `--max-num-seqs 1`, `--gpu-memory-utilization 0.88`, `--quantization awq`, `--dtype float16`.

Weights came from `Qwen/Qwen2.5-VL-72B-Instruct-AWQ` on ModelScope. The recorded weight revision was `69b62150c994`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

The template sets `--max-num-seqs 1`. Client requests above that limit queue, and TTFT includes the wait.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 520–534 | 128 | 1057.21 ms | 253.765 ms | 3.85 token/s | 1169.63 ms | 33.240 s | 33.377 s | 166.202 s |
| 4 | 8 | 520–540 | 128 | 99983.65 ms | 253.725 ms | 3.87 token/s | 100298.10 ms | 107.580 s | 132.539 s | 264.767 s |

The test used randomized fixed-length text and streaming responses with a 128-token output cap. Output throughput uses the full batch elapsed time.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 `ignore_eos=true`, finish reasons length × 5. concurrency 4 `ignore_eos=true`, finish reasons length × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

TTFT p50 at concurrency 4 was 94.57× the concurrency-1 value. The data does not isolate queueing, first-batch processing, or generation time.

### PPU · INT4 AWQ (`awq-vllm-ppu-c8b87d4b`) · PPU-ZW810E × 1 (96.0 GiB per device) · Image OCR

Measurement recorded on 2026-12-08 (UTC+8). Engine `vllm` (image version label `0.23.0`), image `gpuworks/gpuworks-runner:hggc13.0-vllm0.23.0-r2`, runtime image ID `sha256:50452109e67a5d12439d52fab90083d9d9c0c867f6239d8d4601070ac84fd7c7`. Deployment parallelism was `TP=1`. Profile launch options include `--tensor-parallel-size 1`, `--max-model-len 128000`, `--max-num-seqs 1`, `--gpu-memory-utilization 0.88`, `--quantization awq`, `--dtype float16`.

Weights came from `Qwen/Qwen2.5-VL-72B-Instruct-AWQ` on ModelScope. The recorded weight revision was `69b62150c994`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

The template sets `--max-num-seqs 1`. Client requests above that limit queue, and TTFT includes the wait.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 131 | 18 | 751.06 ms | 238.373 ms | 3.51 token/s | 1028.06 ms | 5.115 s | 5.340 s | 25.631 s |
| 4 | 8 | 131 | 18 | 15953.02 ms | 238.445 ms | 3.55 token/s | 15983.59 ms | 16.464 s | 20.283 s | 40.534 s |

Each request contained a distinct synthetic 384 × 192 receipt. Every output was checked for the number printed in the image.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 omitted `ignore_eos`, finish reasons stop × 5. concurrency 4 omitted `ignore_eos`, finish reasons stop × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.

TTFT p50 at concurrency 4 was 21.24× the concurrency-1 value. The data does not isolate queueing, first-batch processing, or generation time.
