# Tencent Hy4-Flash (Strata)

Tencent's [Hy4-Flash](https://huggingface.co/tencent/Hy4-flash) (a 220B MoE with about 12B active per token with an Engram lookup table, Tencent Hy license), run in [Strata](https://github.com/Niko1221/Strata)'s native `.strata` format on its dedicated `strata-hy4` engine: the experts live mostly in host RAM, the card caches the active ones, and the 67.6 GB Engram lookup table streams from the SSD. A card with 8 GB of VRAM runs it.

**The CPU must support AVX2.** The CPU computes the experts that do not fit in VRAM; Strata's prebuilt engine is compiled for AVX2 and switches to 512-bit kernels at run time where AVX-512 is present. On an older CPU without AVX2 the engine can exit with an illegal instruction; `grep -c avx2 /proc/cpuinfo` shows whether a node's CPU has it.

The weights come from [strata-engine/Hy4-Flash-Strata](https://huggingface.co/strata-engine/Hy4-Flash-Strata) at the pinned commit `995bac227ab7e0d221772be641e2b5954a9fac06`; the ModelScope repository of the same name is a byte-identical copy (its files match the SHA-256 values Strata 0.2.24 pins).

## Built-in profiles

| Profile | Model file | Host RAM | Notes |
| --- | ---: | ---: | --- |
| SQ-64 · 62 GB | 62.0 GB | 64 GB and up | The flagship and the smallest |
| SQ-96 · 90 GB | 89.6 GB | 96 GB and up | Closer to the full model |
| SQ-128 · 114 GB | 113.7 GB | 128 GB and up | The closest to the full model |

Every profile also needs the Engram lookup table (67.6 GB, on the SSD); the repository also holds a picture reader (0.9 GB) that the current engine does not use. Host RAM is not part of admission (known issue T109), so pick a node with enough memory from the table. Every card needs at least 8 GiB of VRAM.

The image is the same as for Qwen3.8-Flash-Next (Strata): `quay.io/gpuworks/gpuworks-runner:cuda13.0-strata0.2.24-r3`.

## Downloading the weights

The platform downloads a repository, and the template declares the whole one (three sizes, the Engram table and the picture reader, 334 GB); setup then picks the size named by `--model=`. To use one size only, download the three files you need on the node and **register an existing directory on the node**, for example SQ-64:

```bash
hf download strata-engine/Hy4-Flash-Strata --revision 995bac227ab7e0d221772be641e2b5954a9fac06 \
  --include Hy4-Flash-SQ-64.strata --include Hy4-Flash-Engram-Q8.strata --include Hy4-Flash-Vision.strata \
  --include README.md --local-dir /opt/gpuworks/models/hy4-flash-strata
```

That is about 131 GB.

The tokenizer and chat template come out of the `.strata` pack itself (setup runs `strata-hy4 --export-tokenizer` on the first start); nothing else is downloaded.

## Arguments

| Argument | Template value | Notes |
| --- | --- | --- |
| `--vision` | `no` | The Hy4 engine in the image (0.1.67) does not read pictures yet; the template turns image input off explicitly and declares text only |
| Context | Not set; Strata's default is 128K | Add `--context N` to the custom arguments; the model supports up to 1M |

The Hy4 engine serves one request at a time and does not take `--parallel`; requests that arrive together wait in Strata's queue.

## Host RAM and expert placement

Strata spreads the experts over three tiers: the ones the card cannot hold live in host RAM and the CPU computes them; the ones the RAM tier cannot hold stay on the SSD and are read on every use (O_DIRECT, past the page cache), which cuts the speed to about a third.

Strata's setup sizes the RAM tier from an estimate of how many experts the card holds, and the engine places fewer on the card than that, so the remainder lands on the SSD. The image's adapter therefore raises Hy4-Flash's RAM tier after setup to the memory the container may still use (less a reserve of 8 GiB or a tenth, at most the size of the model pack). It only ever raises setup's value and leaves setup's SSD-only modes alone. Custom arguments override it:

| Argument | Meaning |
| --- | --- |
| `--ram-experts-gb auto` | The default: sized to the node's memory |
| `--ram-experts-gb setup` | setup's planned value |
| `--ram-experts-gb N` | A RAM tier of N GiB |

More RAM is faster: once host RAM holds the pack less the experts on the card, no expert is read from the SSD.

## Measurements

2026-12-04 on a Vast.ai RTX 4090 48 GB (Threadripper PRO 7975WX, 376 GB RAM, NVMe), SQ-64, deployed through the platform, one request, 512 output tokens:

| RAM tier | Expert placement | Decode tok/s | Time to first token |
| --- | --- | ---: | ---: |
| setup's 15.73 GB | 35.4 GB VRAM, 16.9 GB RAM, 12.6 GB SSD | 13–19 | 0.4–0.5 s |
| Sized by the adapter (57 GiB) | 35.1 GB VRAM, 33.0 GB RAM, 0 SSD | 49–53 | 0.2–0.36 s |

Text chat works (thinking and answer split). The platform's evaluation (load from the node itself, about 150 random input tokens, 256 output tokens): about 50 tok/s per user for a single request, about 21 ms per output token, 1.9 s P99 to the first token. The engine serves one request at a time, so two or four requests at once get the same total (about 36 tok/s including the time to first token) while the later ones wait.

Evaluations count tokens with the template's declared tokenizer, Tencent's own file (ModelScope `Tencent-Hunyuan/Hy4-flash` at a pinned commit), byte-identical to the one Strata exports from the pack.

## Metrics

The same as the other Strata templates: `/metrics` answers Prometheus text under vLLM's metric names, and the template reads it with the built-in vLLM mapping.
