# Step-5-Preview

StepFun's Step 5 Preview, released with open weights on 2026-10-15: a sparse MoE with about 604B total parameters and 27B active per token; 92 layers mixing sliding-window and sparse full attention; a 1M-token context; text and image input; three MTP (multi-token prediction) layers. Licensed under the StepFun Model License 1.0.

This template serves the official NVFP4 weights, [stepfun-ai/Step-5-Preview-NVFP4](https://huggingface.co/stepfun-ai/Step-5-Preview-NVFP4) (also on ModelScope under the same name, 394.2 GB), on the vLLM 0.34.0 release in `gpuworks/gpuworks-runner:cuda13.0-vllm0.34.0-r1`. The upstream `vllm/vllm-openai:step-5-preview` image is not needed.

## Recipes

| Recipe | Hardware | Notes |
| --- | --- | --- |
| `nvfp4-vllm-nvidia-blackwell-tp4` | B200 / B300 × 4 (one node) | The upstream vLLM recipe's NVFP4 TP4: tensor parallel 4, 320K context, up to 64 concurrent sequences, prefix caching, MTP with 3 draft tokens, the `step5` reasoning and tool-call parsers |

- Weights take about 93.9 GiB per card. On B300 the rest of the memory gives a KV cache of about 6.02 million tokens across the four cards, room for about 18 full 320K-token requests at once.
- B200 is sized from its memory only (about 57 GiB of KV cache per card, about 2.5 million tokens) and **has not been verified on hardware**.
- Upstream also lists TEP4 / DEP4 (expert parallelism with DeepGEMM MegaMoE). Measured on 4 × B300, it was slower than TP4 from 1 to 16 concurrent streams and only about 4% faster at 64 random-token streams, so the template does not include it.

## Measured performance (4 × B300, NVFP4, TP4)

2026-12-01, 4 × NVIDIA B300 SXM6 rented on Vast (275 GB per card, driver 620.70.10), runveil container runtime. Load came from the platform's Evaluations, sent from the node straight to the instance; every request succeeded.

Real multi-turn conversations (OASST1, natural stop, about 160–240 input and 900 output tokens on average):

| Concurrency | Output throughput | TTFT P50 | TPOT P50 | Per-user speed |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 237 tok/s | 59 ms | 4.0 ms | about 250 tok/s |
| 16 | 1,738 tok/s | 61 ms | 7.8 ms | about 128 tok/s |
| 64 | 4,423 tok/s | 96 ms | 12.4 ms | about 81 tok/s |

Random tokens, about 4.2K input (fixed-length load):

| Concurrency | Output throughput | Total throughput (with input) | TTFT P50 | TPOT P50 |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 201 tok/s | 1,746 tok/s | 175 ms | 4.0 ms |
| 4 | 501 tok/s | 4,017 tok/s | 184 ms | 6.2 ms |
| 16 | 1,284 tok/s | 10,683 tok/s | 201 ms | 10.7 ms |
| 64 | 2,272 tok/s | 18,687 tok/s | 348 ms | 24.4 ms |

Long input, one stream, 256 output tokens:

| Input | TTFT P50 | TPOT P50 |
| ---: | ---: | ---: |
| 33.5K | 1.17 s | 4.5 ms |
| 134K | 4.67 s | 4.2 ms |
| 307K | 11.6 s | 5.0 ms |

- MTP accepts fewer drafts on random tokens than on real text, so at 64 streams the conversation load produces about twice the output throughput of the random load. Over the two runs the engine counted a draft acceptance rate of 39.9%, 2.2 tokens per step on average.
- The random load asked for a fixed 1024 output tokens (`ignore_eos`); the evaluation counted 547–598 output tokens on average, and the throughput above is computed from what it counted.
- Cold start: with the weights and image already on the node, about 13 minutes from container start to ready, mostly torch.compile and CUDA graph capture (under runveil). Loading the weights takes about 51 seconds.

## Prerequisites

- Four B200 or B300 cards in one node, with a driver that supports CUDA 13 (≥ 580).
- Disk: 394 GB of weights plus about 10 GB of image and its unpacked container; keep at least 500 GB free.
- Images are sent as OpenAI `image_url` parts (a URL or a data URL).
- Recommended sampling: `temperature=1.0`, `top_p=0.95`, `top_k=0`. Reasoning comes back separately in `reasoning_content`.
