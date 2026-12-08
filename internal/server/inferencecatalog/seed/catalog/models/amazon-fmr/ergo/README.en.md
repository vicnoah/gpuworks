# Amazon Ergo

Amazon's Ergo, released with open weights on 2026-12-01: a sparse MoE for software engineering and agentic work with about 1.1T total parameters and about 55B active per token; 256 routed experts with 8 chosen per token plus one shared expert; 64 layers, one global-attention layer in every four and 512-token sliding-window attention in the rest (GQA, 8 KV heads); a 1M-token context and up to 128K output tokens; text input only, reasoning before it answers by default. Licensed under the Amazon Ergo Open-Weights License.

This template serves the official MXFP4 weights, [Amazon-FMR/Ergo](https://huggingface.co/Amazon-FMR/Ergo) (also on ModelScope under the same name, 626.1 GB; routed experts in MXFP4, the rest in BF16), with the DSpark draft model [Amazon-FMR/Ergo-dspark](https://huggingface.co/Amazon-FMR/Ergo-dspark) (6.5 GB) for speculative decoding. No vLLM release supports Ergo yet, so the image is the upstream `vllm/vllm-openai:amazon-fmr-ergo` published with the model.

## Recipes

| Recipe | Hardware | Notes |
| --- | --- | --- |
| `mxfp4-vllm-nvidia-h200-tp8` | H200 × 8 (one node) | The default. The upstream 8×H200 recipe's flags (expert parallelism over all eight cards, Marlin MXFP4 kernels, BF16 KV cache, DSpark with 8 draft tokens, the `ergo` reasoning and tool-call parsers) on one tensor-parallel-8 engine; 1M context, up to 64 concurrent sequences, prefix caching |
| `mxfp4-vllm-nvidia-h200-dp2-tp4` | H200 × 8 (one node) | The upstream vLLM recipe's 8×H200 preset as published: two data-parallel replicas of tensor parallel 4, up to 32 concurrent sequences per replica, otherwise the same |

- Choosing between them: TP8 prefills long prompts about 20% faster, produces more output up to 16 streams and has 37% more KV cache; DP2 × TP4 produces about 19% more output at 64 short-conversation streams.
- TP8 holds about 76.2 GiB of weights per card; the rest of the memory gives a KV cache of about 4.01 million tokens, room for 3.8 full 1M-token requests at once. DP2 × TP4 holds about 82.4 GiB per card and about 1.46 million tokens per replica (1.4 requests of 1M), 2.93 million across both.
- Upstream runs the two DP2 × TP4 replicas on two ports behind vllm-router; the template uses vLLM's own data-parallel load balancing behind a single port.
- The MXFP8 (1.17 TB) and BF16 weights do not fit in 8 × H200; SGLang supports MXFP4/MXFP8 on Blackwell only and is not included.

## Measured performance (8 × H200, MXFP4)

2026-12-02, 8 × NVIDIA H200 rented on Vast (141 GB per card, driver 595.91.07), runveil container runtime. Load came from the platform's Evaluations, sent from the node straight to the instance; every request succeeded.

Long input, one stream, 256 output tokens (the evaluation generated 32K / 128K / 200K random tokens, which come out about 11% longer in Ergo's tokenizer):

| Input | TP8 TTFT P50 | TP8 prefill speed | DP2 × TP4 TTFT P50 | TP8 TPOT P50 |
| ---: | ---: | ---: | ---: | ---: |
| 36.4K | 3.70 s | about 9,800 tok/s | 4.25 s | 8.1 ms |
| 145K | 15.5 s | about 9,400 tok/s | 18.5 s | 8.1 ms |
| 227K | 25.4 s | about 8,960 tok/s | 31.0 s | 8.3 ms |

With two 227K-token prompts arriving together, both recipes make the two prefills wait on each other: TTFT P50 / P99 is 25.7 s / 50.8 s on TP8 and 43.8 s / 46.3 s on DP2 × TP4 (expert parallelism spans both replicas, whose MoE layers step together).

Real multi-turn conversations (OASST1, natural stop, about 70–210 input and 870 output tokens on average), output throughput:

| Concurrency | TP8 | TP8 TTFT P50 | TP8 TPOT P50 | DP2 × TP4 | DP2 × TP4 TPOT P50 |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 141 tok/s | 56 ms | 7.1 ms | 127 tok/s | 7.2 ms |
| 16 | 839 tok/s | 163 ms | 16.5 ms | 787 tok/s | 17.3 ms |
| 64 | 1,462 tok/s | 362 ms | 37.4 ms | 1,735 tok/s | 31.1 ms |

Random tokens, about 4.6K input (fixed-length load), TP8:

| Concurrency | Output throughput | Total throughput (with input) | TTFT P50 | TPOT P50 |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 128 tok/s | 1,647 tok/s | 490 ms | 6.5 ms |
| 4 | 273 tok/s | 3,035 tok/s | 528 ms | 12.7 ms |
| 16 | 479 tok/s | 4,736 tok/s | 589 ms | 29.0 ms |
| 64 | 680 tok/s | 7,069 tok/s | 1,421 ms | 85.5 ms |

- DSpark acceptance: over three evaluations on DP2 × TP4 the engine counted 24.1% of drafts accepted, 2.93 tokens per step on average. Random tokens accept fewer drafts than real text, and verifying 8 draft tokens costs more at high concurrency.
- The random load asked for a fixed 1024 output tokens (`ignore_eos`); the evaluation counted 390–520 output tokens on average, and the throughput above is computed from what it counted.
- Cold start: with the weights and image already on the node, about 19 minutes from container start to ready, mostly torch.compile, FlashInfer just-in-time kernel builds and CUDA graph capture (under runveil). Loading the weights takes about 25 seconds.

## Prerequisites

- Eight H200 cards in one node, with a driver that supports the image's CUDA version (measured on 595.91.07).
- Disk: 626 GB of weights and 6.5 GB of draft, plus about 10 GB of image and its unpacked container; keep at least 800 GB free.
- Recommended sampling, from `generation_config.json`: `temperature=1.0`, `top_p=0.99`. Reasoning comes back separately in `reasoning_content`; with `chat_template_kwargs: {"enable_thinking": false}` in the request the model answers without reasoning.
