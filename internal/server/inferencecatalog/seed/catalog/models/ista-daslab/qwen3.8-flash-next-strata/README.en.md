# Qwen3.8-Flash-Next 125B (Strata tiered inference)

[Strata](https://github.com/Niko1221/Strata) keeps the MoE experts tiered across VRAM, RAM and SSD, so a single NVIDIA card with 12 GiB or more runs the 125B Qwen3.8-Flash-Next. This catalog provides four ISTA-DASLab GSQ-RCO GGUF quantizations. Every assigned card needs at least 12 GiB of VRAM, and the host needs the RAM and disk space of the selected quantization (see the table below).

**The CPU must support AVX2.** The CPU computes the experts that do not fit in VRAM; Strata's prebuilt engine is compiled for AVX2 and switches to 512-bit kernels at run time where AVX-512 is present. On an older CPU without AVX2 the engine can exit with an illegal instruction; `grep -c avx2 /proc/cpuinfo` shows whether a node's CPU has it.

## Built-in profiles

Open **Inference Templates → Qwen3.8-Flash-Next 125B (Strata)** and select **Turing+ · <quantization> · Strata 0.2 (parallel)** matching the weights: one each for IQ2_XS, Q2_0, IQ3_XXS and IQ3_S.

The four profiles use `quay.io/gpuworks/gpuworks-runner:cuda13.0-strata0.2.24-r3` (also published on Huawei SWR and Docker Hub, manifest digest `sha256:5a26bb8f567360f19e6aaa292996e9f8a4c2520f9a54dd8ad814864dd86c87f6`). It is the official Strata image `ghcr.io/niko1221/strata:0.2.24-cuda13` plus one GPUWorks entrypoint layer; Strata itself is unchanged. The entrypoint turns the platform's model path, address, port and assigned GPUs into Strata `setup.py` arguments, writes the run config, and starts the server in the foreground with `strata serve`.

- The four profiles keep the IDs of the earlier r5 profiles and move to Strata 0.2 in place. Existing deployments keep the snapshot they were created with; new or recreated deployments use the new image.
- The **Strata gw6 (legacy image)** profile stays for existing deployments, with its ID, image and queue-timing asset unchanged.

## Default arguments and automatic fitting

The template spells out every adjustable option with its value, so the launch-command preview on the deployment page shows them:

| Argument | Template value | Notes |
|---|---|---|
| `--context` | From the assigned cards: 32768 when the smallest card has < 14 GiB, 65536 below 20 GiB, otherwise 131072 | Strata's own default. The limit is 262144 (training length); 384K / 512K use yarn extrapolation and are experimental |
| `--kv` | `int8` | KV precision above 8K context; `q4_0` halves the KV memory at slightly lower quality |
| `--vision` | `yes` | Image input; the encoder runs on the GPU from 24 GiB, on the CPU below. `no` turns it off |
| `--parallel` | From the assigned cards, see below | Requests decoded together (batch slots), 1 to 8 |

Automatic `--parallel`:

| Assigned cards | Value | Why |
|---|---|---|
| One card under 40 GiB (RTX 3090 / 4090 24 GB, RTX 5090 32 GB, ...) | 1 | Slots turn off the DFlash2 drafter, which costs more than they bring on these cards (measurements below) |
| One card with 40 GiB or more (RTX 4090 48 GB mod, RTX 6000 Ada, L40S, ...) | Strata setup's recommendation rule, usually 4 | The expert cache has room for the slots |
| A layer split (two or more cards, each ≥ 20 GiB) | The same rule, usually 4 | A layer split runs no DFlash2 anyway, so slots are a net gain |

The rule is Strata setup's own (upstream #465): the expert cache (each card's memory less 5 GiB, summed over the cards) must still hold half of the experts beside the slots, and the slots may take at most a fifth of it, up to 4.

To change any of these, add the same option to the deployment's **Custom arguments**, for example `--parallel 4` or `--context 65536`. The entrypoint and Strata setup keep the last occurrence, so your value wins. `--parallel` is not recomputed when you change `--context` or `--kv`.

## Parallel slots versus the drafter

Strata 0.2's `--parallel N` decodes N requests together in one window, reading the shared weights and experts once for all of them. It costs two things:

1. **The single-request drafter**: with one slot Strata drafts with the DFlash2 drafter, which makes a single request much faster; with several slots DFlash2 does not run. Upstream also offers the MTP draft layer with `--batch-mtp`, which drafts in every slot (not on by default in the template).
2. **Expert cache**: each slot takes VRAM from the expert cache, about 0.8 GB at a 128K context with int8 KV.

Measured 2026-12-04 on Vast.ai hosts, 256 output tokens per streaming request, aggregate = all output tokens / wall time, tok/s:

| Card | Quantization | Setting | 1 request | 2 at once | 4 at once |
|---|---|---|---:|---:|---:|
| RTX 3090 24 GB | Q2_0 | `--parallel 1` (DFlash2) | 75 | 82 | — |
| RTX 3090 24 GB | Q2_0 | `--parallel 2` | 53 | 81 | 72 |
| RTX 5090 32 GB | IQ2_XS | `--parallel 1` (DFlash2) | 225 | 259 | 239 |
| RTX 5090 32 GB | IQ2_XS | `--parallel 4` | 152 | 220 | 292 |

- On a 24 GB card two slots made a single request about 30% slower and did not raise the two-request total, so a single card defaults to one slot.
- On a 32 GB card four slots gave about 22% more in total at four concurrent requests and about 32% less for a single request. If four or more users often send requests at the same time, add `--parallel 4` to the custom arguments.
- Time to first token for a single request stayed under one second. Requests beyond the slots wait in Strata's queue, and the wait counts toward their time to first token.

A 48 GB card (2026-12-04, a Vast.ai RTX 6000 Ada 48 GB, deployed through the platform, load from the platform's evaluation on the node itself, about 180 input and 256 output tokens, same units):

| Setting | 1 request | 2 at once | 4 at once | 8 at once | Max TTFT at 4 |
|---|---:|---:|---:|---:|---:|
| `--parallel 1` (DFlash2) | 147 | 148 | 139 | 145 | 6.5 s |
| `--parallel 4` (template value) | 141 | 139 | 195 | 192 | 1.6 s |

A 48 GB card's expert cache has room for the slots: turning DFlash2 off costs a single request about 4%, while four concurrent requests get 40% more in total and their time to first token drops from 6.5 to 1.6 s. That is why cards of 40 GiB and more default to four slots.

## Metrics

Strata 0.2's `/metrics` answers Prometheus text under vLLM's metric names when the scraper asks for `text/plain`, and the template reads it with the built-in vLLM mapping: running and waiting requests (slots included), prompt and generated tokens, prefix-cache queries and hits, MTP drafts offered and accepted, preemptions, and the time-to-first-token, inter-token and end-to-end histograms.

- `gpu_cache_usage_percent` is the running request's share of the context on Strata, not a KV pool's usage.
- `timings.prompt_ms` / `timings.predicted_ms` at the end of a reply map to per-request prefill / decode times. With several slots the replies of concurrent requests carry no `timings`, so those requests have no per-request split; the gateway's time to first token and TPOT are recorded as usual.
- Strata 0.2 no longer reports a queue time in the reply (the legacy image's queue-timing patch applies to 0.1.38 only); `requests_waiting` shows the queue.
- An agent from before this change scrapes without an `Accept` header and gets JSON, so the engine metrics are empty (deployments and gateway metrics are not affected).

## Weight formats and quantizations

| Quantization | Weight bytes (two shards) | Upstream setup RAM recommendation |
|---|---:|---:|
| IQ2_XS | 68,026,093,024 | 48 GB |
| Q2_0 | 66,423,878,624 | 48 GB |
| IQ3_XXS | 75,839,998,528 | 60 GB |
| IQ3_S | 83,617,662,656 | 62 GB |

Sizes are the sums of the files at the [pinned weight revision](https://huggingface.co/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF/tree/ed59f92082b1e93c0e96d60a8b11aab089b52f09); the Hugging Face and ModelScope sources have matching shard sizes and SHA-256 values. The RAM figures are Strata setup's recommendations, not GPUWorks admission conditions. Host RAM is not checked during admission, so a low-memory node can pass the VRAM check and fail during setup; see [known issue T109](https://github.com/flitai-io/gpuworks/blob/master/known-issues.md#t109-strata-的宿主机内存不参与准入) for choosing nodes with enough memory.

Each profile tells setup which quantization to prepare with `--model=<quantization>`. The equals sign matters: the entrypoint takes `--model PATH` as the platform's model mount, and only the equals form reaches setup. Select the profile matching the weights instead of changing this argument on its own.

**This image does not support the original BF16/FP8 safetensors.** For the original weights, use the separate **Qwen3.8-Flash-Next** template entry (vLLM/SGLang).

## First start and offline nodes

- On the first start setup downloads the image encoder's projector (about 0.9 GB) and the DFlash2 drafter (about 1.2 GB) from pinned Hugging Face revisions into the container's writable layer; a recreated container downloads them again. On a node that cannot reach Hugging Face, image input and the drafter are unavailable: add `--vision no` to the custom arguments, and the server runs without a drafter.
- The engine is the version the image was built with. The entrypoint points setup's update feed at an empty folder, so a start never fetches a newer engine; `--feed <url>` in the custom arguments restores the upstream feed.
- The first start also prepares a pack of about 1.5 GB in the writable layer and builds the expert index, so it is slower than later starts.

## How many cards

Strata uses the cards the platform assigns to the deployment: one with automatic placement, or as many as you select in the deployment form; Strata splits the layers across them. More cards hold more experts in VRAM.

The template shows no card numbers on purpose: the agent writes the assigned cards into `CUDA_VISIBLE_DEVICES` when it starts the container, and the entrypoint passes them to Strata as `--gpu N` or `--gpus A,B`. The numbers depend on the node's container runtime, which only the agent knows, so they are not a template variable. Do not write `--gpu` / `--gpus` in the custom arguments; the entrypoint ignores them.

## Known limits

- Host RAM is not part of admission (T109).
- The MTP draft layer with `--batch-mtp` was not measured.
