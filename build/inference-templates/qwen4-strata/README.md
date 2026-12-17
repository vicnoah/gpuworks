# Qwen4-35B-A3B Compact with Strata

Import `compact.yaml` in GPUWorks **Inference templates** for text chat on a
single Linux/amd64 node with one NVIDIA card (compute capability ≥8.6,
at least 20 GiB). The Qwen4 CUDA 13 engine requires NVIDIA driver ≥580.65.
GPUWorks supplies the bind address for the selected runtime through `${API_HOST}`.
The agent uses the runtime's network path to reach the service.

## Model and weights

Both releases derive from `Qwen/Qwen4-35B-A3B`. This template and all the
performance figures below use the **Compact** quantization from
`strata-engine/Qwen4-35B-A3B-Strata` at Hugging Face revision
`e41f3637798568c4e0f7844bf14c217bbbe0f69e`. The image tag's `0.2.28`
identifies the Strata software release.

| | Strata Compact (this template) | Official Qwen FP8 |
| --- | --- | --- |
| Weight encoding | Mixed precision averaging 2.13 bits per expert weight. Q4 applies to the separate PLE lookup table. | Block FP8 (128 × 128) for the tensors selected by the Qwen quantization config, with selected modules kept at higher precision. |
| Weight files on disk | Compact main pack, Q4 PLE and MTP draft pack total 21.78 GiB for text inference. | 33 safetensors shards total 56.03 GiB in `Qwen/Qwen4-35B-A3B-FP8` at ModelScope revision `4b9b611fcf2de6533970ecb8f950b719648b5053`. |
| Serving path | Mount the prepared directory below and select this Strata profile. | Mount the official checkpoint and select a GPUWorks Qwen4 FP8 profile for the target hardware. |

For evaluation, the template pins the base Qwen tokenizer at revision
`c06f0c19d9411aba77f8d5948f69ae825c7161cb`. Its root `tiktoken.model`
has the same SHA-256 as the Compact release's `tokenizer/tiktoken.model`.
Serving reads the tokenizer files from the registered model directory.

These sizes exclude tokenizer and configuration files. Strata reports that
Compact and the BF16 reference selected the same next token at 89.3% of
5,760 positions across 36 prompts. A matched Compact/FP8 quality or speed
comparison would require running both checkpoints on the same workload.
[Strata model card](https://huggingface.co/strata-engine/Qwen4-35B-A3B-Strata/blob/e41f3637798568c4e0f7844bf14c217bbbe0f69e/README.md) · [Qwen FP8 configuration](https://huggingface.co/Qwen/Qwen4-35B-A3B-FP8/blob/7e689cc8aa1658cac9c3186dacd502852f312385/config.json)

## Deploy

1. Prepare a directory containing the seven files below. Keep the upstream
   filenames. [Model files at the tested revision](https://huggingface.co/strata-engine/Qwen4-35B-A3B-Strata/tree/e41f3637798568c4e0f7844bf14c217bbbe0f69e).
2. In **Models**, register that directory as a local model with source ID
   `strata-engine/qwen4-35b-a3b-compact`. If the scanner lists Compact and
   PLE as separate models, select the parent directory and use force
   registration. The engine needs both files in the same model mount.
3. In **Images → Add Custom Image**, set **Image Reference** to the full SWR
   reference below. Set **Inference Engine** to `callable`, **Framework** to
   `cuda`, **Framework Version** to `13.0` and **Host Architecture** to
   `amd64`. The form defaults to `multi`, which also admits arm64 nodes.
   For an offline node, follow the [node archive import steps](../../strata-runner/QWEN4.md#load-the-offline-archive-on-a-node).
4. Once the SWR version is present on the target node, select
   **compact-strata-nvidia** from the imported template, start one instance
   and use **Playground** for streaming chat. Online nodes can also pull
   the registered SWR image at deployment. The model directory is mounted
   read-only. Strata writes its setup state under `/data`.

```text
Qwen4-35B-A3B-Compact.strata
Qwen4-35B-A3B-PLE-Q4.gguf
Qwen4-35B-A3B-MTP.strata
tokenizer/tokenizer.json
tokenizer/tokenizer_config.json
tokenizer/chat_template.jinja
tokenizer/generation_config.json
```

```text
swr.cn-southwest-2.myhuaweicloud.com/gpuworks/gpuworks-runner:cuda13.0-strata0.2.28-r1
```

The callable adapter selects `--family qwen4-35b-a3b --model=Compact --vision no --ple q4`.
GPUWorks supplies the model mount, service port and served name.

## Single-user performance

The template lets Strata size the context and slot count and use the bundled
MTP draft pack. On an RTX 3080 with 20 GiB these defaults resolved to a
131,072-token context, INT8 KV, six slots and draft depth two. GPUWorks reserves
18,000 MiB per card. The observed six-slot peak was 16,191 MiB. The on-disk
weight total includes the PLE table and would overestimate GPU memory.

| Serving path | Slots | Median decode | Median time to first content |
| --- | ---: | ---: | ---: |
| GPUWorks Playground API via runveil | auto (6) | 89.17 tok/s | 156 ms |
| GPUWorks Playground API via runveil | 1 | 85.02 tok/s | 167 ms |
| Strata directly on the host | auto (6) | 124.86 tok/s | 140 ms |

Each row used one RTX 3080, PCIe 3.0 x8, driver 580.178.04, one warm-up and
seven serial requests with 42–47 input tokens, 384 output tokens, temperature
zero and thinking disabled. Decode speed counts tokens after the first over the
time between the first and last nonempty content. Six slots kept the higher
Playground median. The measurements cover short text and single-user latency.
Long inputs, concurrent users and image input were outside this test.

The tested OCI manifest was
`sha256:307f76e07bb3b26b4d71705f1aece75c77d5d68d401bc81f0d3684e69f358e20`.
The release inputs, layer layout and rebuild command are in the [Qwen4 image recipe](../../strata-runner/QWEN4.md).
