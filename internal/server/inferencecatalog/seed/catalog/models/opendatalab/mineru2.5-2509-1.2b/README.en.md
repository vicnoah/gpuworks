# MinerU remote vision model

This template deploys a document vision model with an OpenAI-compatible chat
completions endpoint. A separately running MinerU client parses PDFs and keeps
the inputs, Markdown, JSON and image outputs on its own machine. GPUWorks
manages the model, GPU resources, runtime status and instance logs.

Choose the NVIDIA recipe. Once ready, copy its **served model name** and create
an **inference service token**. The recipe uses FP16 and mounts the required
MinerU logits processor from an offline template asset. Ordinary chat is not
a substitute for PDF parsing validation.

Install these versions in a Python 3.12 client environment and set the GPUWorks root URL:

```bash
pip install 'mineru==2.7.6' 'mineru-vl-utils==0.2.8'
export MINERU_VL_MODEL_NAME='<served-model-name>'
export MINERU_VL_API_KEY='<gw-inference-token>'
mineru -p ./example.pdf -o ./output \
  -b vlm-http-client -u 'https://<gpuworks-host>'
```

Do not substitute a worker's engine port or a platform management token for
the gateway configuration above. MinerU 4.x has a different CLI. GPUWorks does
not accept PDFs or manage parsing tasks and output files.

Model source: [OpenDataLab MinerU2.5-2509-1.2B](https://huggingface.co/opendatalab/MinerU2.5-2509-1.2B).

## GPUWorks benchmark results

### NVIDIA Turing+ · MinerU remote vision inference (`fp16-vllm-nvidia`) · GeForce RTX 2080 Ti × 1 (22.0 GiB per device) · Image OCR

Measurement recorded on 2026-12-08 (UTC+8). Engine `vllm` (image version label `0.31.0`), image `gpuworks/gpuworks-runner:cuda12.9-vllm0.31.0-r2`, runtime image ID `sha256:e836b804e1db938f5437d842a443bcd62c4d9df89fbe1d4118a1a3ab4c07a697`. Deployment parallelism was `TP=1`. Profile launch options include `--dtype half`, `--max-model-len 16384`.

Weights came from `opendatalab/MinerU2.5-2509-1.2B` on Hugging Face. The recorded weight revision was `1aa090b41282`. Requests went through the GPUWorks gateway. One warm-up request preceded measurement.

| Client concurrency | Valid requests | Input tokens/request | Output tokens/request | TTFT p50 | TPOT p50 | End-to-end output throughput | TTFT max | Mean end-to-end latency | Max end-to-end latency | Batch wall time |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 122 | 18 | 89.14 ms | 2.671 ms | 129.59 token/s | 98.67 ms | 0.138 s | 0.150 s | 0.695 s |
| 4 | 8 | 122 | 18 | 145.05 ms | 2.466 ms | 356.35 token/s | 152.38 ms | 0.196 s | 0.213 s | 0.404 s |

Each request contained a distinct synthetic 384 × 192 receipt. Every output was checked for the number printed in the image.

In the measurement, concurrency 1 submitted 5 and kept 5, concurrency 4 submitted 8 and kept 8. No requests failed or were excluded at these points. Warm-up ran separately. C1 ran first; C4 reused the runtime state left by C1 and had no separate warm-up. P50 summarizes the small samples shown in the table.

Input and output token counts are from server `usage`, with an output budget of 128 tokens per request. TTFT measures request submission to the first stream event containing reasoning or answer content. concurrency 1 omitted `ignore_eos`, finish reasons stop × 5. concurrency 4 omitted `ignore_eos`, finish reasons stop × 8.

TPOT is calculated per request as (last output-bearing stream event time - first output-bearing stream event time) / (server-reported completion_tokens - 1). The table reports the median of observable per-request TPOT values. Samples with fewer than 2 completion tokens or no positive interval between the first and last output-bearing events are excluded from TPOT. None were excluded at these points: 0/5 at concurrency 1 and 0/8 at concurrency 4.
