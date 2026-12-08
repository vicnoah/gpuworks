# TML Inkling-2-Mini (Strata)

Thinking Machines' [Inkling-2-Mini](https://huggingface.co/thinkingmachines/Inkling-2-Mini) (a 26.4B multimodal MoE with about 3.4B active per token, Apache-2.0), run in [Strata](https://github.com/Niko1221/Strata)'s native `.strata` format on its dedicated `strata-inkling` engine. The weights come from [strata-engine/Inkling-2-Mini-Strata](https://huggingface.co/strata-engine/Inkling-2-Mini-Strata) at the pinned commit `5623ceb47d7a01db827460ce1c23e7818a75661b` (the one Strata 0.2.24 pins).

**The CPU must support AVX2.** The CPU computes the experts that do not fit in VRAM; Strata's prebuilt engine is compiled for AVX2 and switches to 512-bit kernels at run time where AVX-512 is present. On an older CPU without AVX2 the engine can exit with an illegal instruction; `grep -c avx2 /proc/cpuinfo` shows whether a node's CPU has it.

## Built-in profiles

**Inference Templates → TML Inkling-2-Mini (Strata)** offers three profiles, all on `quay.io/gpuworks/gpuworks-runner:cuda13.0-strata0.2.24-r3` (the official Strata image plus the GPUWorks entrypoint, also on Huawei SWR and Docker Hub):

| Profile | File size | Cards |
|---|---:|---|
| SQ-15 · 14.3 GB | 14.3 GB | Whole model in VRAM from 20 GiB; VRAM + RAM hybrid on 12–16 GiB |
| SQ-10 · 10.5 GB | 10.5 GB | Whole model in VRAM from 12 GiB |
| SQ-20 · 19.4 GB | 19.4 GB | Whole model in VRAM from 24 GiB (the lossless native SF4+MX8 build) |

The platform downloads a repository, not one file, so all three profiles download the whole repository, 64.8 GB (the three sizes, the older SQ-20, both Vision shards and the tokenizer files), and setup picks the one named by `--model=`. When the weights are already on a node, **register an existing directory on the node** with only the files you need (for example SQ-15, `Inkling-2-Mini-Vision-v2.strata` and the tokenizer files, about 15 GB).

Every card needs at least 8 GiB of VRAM.

## Default arguments and automatic fitting

| Argument | Template value | Notes |
|---|---|---|
| `--vision` | `yes` | Image input; the Vision shard comes with the weights. Pictures are read on the GPU from 24 GiB, on the CPU below |
| `--parallel` | 1 when the smallest card has < 20 GiB, 4 from 20 to 30 GiB, 8 from 30 GiB | Requests decoded together; the Inkling engine supports 1 to 64 |
| Context | Not set; Strata setup's recommendation (32768 measured on 24 and 32 GB cards) | Add `--context N` to the custom arguments; the model supports up to 1M |

The Inkling engine keeps a slot's fixed state small (about 164 MiB at a 64K context, measured upstream), and from 20 GiB the whole model stays in VRAM, so slots hardly change single-request speed. To change it, add `--parallel N` to the custom arguments (the last occurrence wins).

## Measurements

2026-12-04 on Vast.ai hosts, SQ-15, 32K context, image input on, 256 output tokens per streaming request, aggregate = all output tokens / wall time (tok/s):

| Card | Setting | 1 request | 4 at once | 8 at once | Max TTFT at 4 |
|---|---|---:|---:|---:|---:|
| RTX 3090 24 GB | `--parallel 1` | 67 | 67 | — | 11.8 s |
| RTX 3090 24 GB | `--parallel 4` (template value) | 67 | 153 | 136 | 0.9 s |
| RTX 5090 32 GB | `--parallel 8` (template value) | 160 | 372 | 563 | 0.25 s |

- On the 3090, four slots leave single-request speed unchanged and give 2.3 times the total at four requests; requests beyond the slots wait (up to 10 s to first token at eight requests on the 3090).
- These runs had no DFlash 2 drafter (see below), so all figures are without speculative decoding.

## Drafter and offline nodes

- The DFlash 2 drafter (`dflash2.safetensors`, 0.55 GB) is not in the weight repository, so the model runs without a drafter; setup says so in the log. To use it, put the file in the node's weight directory next to the `.strata` file.
- The engine is the version the image was built with; a start does not update it online.
- The first start prepares the tokenizer files in the container's writable layer, which takes seconds.

## Metrics

The same as Qwen3.8-Flash-Next (Strata): `/metrics` answers Prometheus text under vLLM's metric names, and the template reads running and waiting requests, token counts, prefix cache and the time-to-first-token / inter-token / end-to-end histograms with the built-in vLLM mapping. With several slots the replies of concurrent requests carry no `timings`, so those requests have no per-request prefill / decode split.

## Known limits

- Only SQ-15 was measured; SQ-10 / SQ-20 use the same engine and entrypoint and were not measured separately.
- The GSQ-RCO IQ3_S and Unsloth GGUF builds of Inkling have no profiles.
