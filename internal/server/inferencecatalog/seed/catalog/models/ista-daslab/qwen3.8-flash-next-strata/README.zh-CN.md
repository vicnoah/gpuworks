# Qwen3.8-Flash-Next 125B（Strata 分层推理）

[Strata](https://github.com/Niko1221/Strata) 把 MoE 专家放在显存、内存和 SSD 之间分层调度，单张 12 GiB 以上的 NVIDIA 卡就能跑 125B 的 Qwen3.8-Flash-Next。本目录提供四种 ISTA-DASLab GSQ-RCO GGUF 量化。每张分配的卡至少需要 12 GiB 显存，宿主机内存和磁盘要满足所选量化的需求（见下表）。

**CPU 需要支持 AVX2。** 显存放不下的专家由 CPU 计算，Strata 预编译的引擎按 AVX2 编译，运行时有 AVX-512 会改用 512 位内核。不支持 AVX2 的老 CPU 上引擎可能以 illegal instruction 退出；可以用 `grep -c avx2 /proc/cpuinfo` 确认节点 CPU 是否支持。

## 内置规格

打开「推理模板 → Qwen3.8-Flash-Next 125B（Strata）」，选择与权重对应的「Turing 及以上 · <量化> · Strata 0.2（并发）」：IQ2_XS、Q2_0、IQ3_XXS、IQ3_S 各一个。

四个规格使用 `quay.io/gpuworks/gpuworks-runner:cuda13.0-strata0.2.24-r3`（同一镜像也发布在华为 SWR 与 Docker Hub，manifest 摘要 `sha256:5a26bb8f567360f19e6aaa292996e9f8a4c2520f9a54dd8ad814864dd86c87f6`）。它是 Strata 官方镜像 `ghcr.io/niko1221/strata:0.2.24-cuda13` 加一层 GPUWorks 入口适配，Strata 本身没有改动。入口把平台给出的模型路径、地址、端口和分配到的 GPU 转成 Strata 的 `setup.py` 参数，生成运行配置后用 `strata serve` 在前台启动服务。

- 这四个规格的 ID 与之前的 r5 规格相同，原地升级到 Strata 0.2。已有部署保存的是创建时的快照，不受影响；新建或重建部署才使用新镜像。
- 「Strata gw6（旧镜像）」规格保留给已有部署，ID、镜像和排队计时资产都不变。

## 默认参数与按卡自动适配

模板的启动参数把可调的选项和它的取值都写出来，在部署页的启动命令预览里能直接看到：

| 参数 | 模板取值 | 说明 |
|---|---|---|
| `--context` | 按分到的卡自动：最小的卡 < 14 GiB 为 32768，< 20 GiB 为 65536，其余 131072 | 与 Strata 自己的默认值一致。上限 262144（训练长度），384K / 512K 为 yarn 外推，实验性质 |
| `--kv` | `int8` | 8K 以上上下文的 KV 精度；`q4_0` 的 KV 显存减半，质量略降 |
| `--vision` | `yes` | 图像输入；24 GiB 起编码器放在 GPU 上，以下放在 CPU。`no` 关闭 |
| `--parallel` | 按分到的卡自动，见下 | 同时解码的请求数（batch slot），1～8 |

`--parallel` 的自动取值：

| 分到的卡 | 取值 | 原因 |
|---|---|---|
| 单卡，显存 < 40 GiB（RTX 3090 / 4090 24 GB、RTX 5090 32 GB 等） | 1 | 多 slot 会关掉 DFlash2 草稿模型，在这类卡上得不偿失（见下面的实测） |
| 单卡，显存 ≥ 40 GiB（RTX 4090 48 GB 改版、RTX 6000 Ada、L40S 等） | 按 Strata setup 的推荐规则，通常为 4 | 专家缓存放得下 slot |
| 多卡分层（2 张及以上，每张 ≥ 20 GiB） | 按同一规则，通常为 4 | 多卡分层本来就不跑 DFlash2，slot 是净收益 |

推荐规则沿用 Strata setup 的写法（上游 #465）：专家缓存（每张卡的显存减 5 GiB，多卡相加）在放下 slot 后仍能装下一半专家，且 slot 占用不超过五分之一，最多 4 个。

要改任何一项，在部署表单的「自定义参数」里追加同名参数，例如 `--parallel 4` 或 `--context 65536`。入口和 Strata setup 都以最后出现的为准，所以这里写的值覆盖模板取值。改了 `--context` 或 `--kv` 之后，`--parallel` 不会自动重算，需要自己判断。

## 并发与草稿模型的取舍

Strata 0.2 的 `--parallel N` 让 N 个请求在同一个解码窗口里一起解码，共享的权重和专家只读一次。代价有两项：

1. **单请求的草稿模型**：只有一个 slot 时，Strata 用 DFlash2 草稿模型做投机解码，单路速度高得多；有多个 slot 时 DFlash2 不运行。上游还提供 MTP 草稿层配合 `--batch-mtp`，在每个 slot 上做投机解码（模板没有默认开启）。
2. **专家缓存**：每个 slot 要从专家缓存里分走显存，128K 上下文、int8 KV 时约 0.8 GB。

实测（2026-12-04，Vast.ai 云主机，256 个输出 token，流式请求，总吞吐 = 全部输出 token / 墙钟时间，单位 tok/s）：

| 卡 | 量化 | 配置 | 1 路 | 2 路 | 4 路 |
|---|---|---|---:|---:|---:|
| RTX 3090 24 GB | Q2_0 | `--parallel 1`（DFlash2） | 75 | 82 | — |
| RTX 3090 24 GB | Q2_0 | `--parallel 2` | 53 | 81 | 72 |
| RTX 5090 32 GB | IQ2_XS | `--parallel 1`（DFlash2） | 225 | 259 | 239 |
| RTX 5090 32 GB | IQ2_XS | `--parallel 4` | 152 | 220 | 292 |

- 24 GB 卡上 2 个 slot 让单路慢了约 30%，2 路总吞吐也没有提升，所以单卡默认 1 个。
- 32 GB 卡上 4 个 slot 在 4 路并发时总吞吐高约 22%，单路慢约 32%。经常有 4 个以上用户同时请求时，在自定义参数里加 `--parallel 4`。
- 1 路的首 token 时间都在 1 秒以内。超出 slot 数的请求在 Strata 内排队，排队时间计入首 token 时间。

48 GB 卡（2026-12-04，Vast.ai RTX 6000 Ada 48 GB，经平台部署，平台「评测」从节点本机发压，输入约 180、输出 256 token，单位同上）：

| 配置 | 1 路 | 2 路 | 4 路 | 8 路 | 4 路首 token P99 |
|---|---:|---:|---:|---:|---:|
| `--parallel 1`（DFlash2） | 147 | 148 | 139 | 145 | 6.5 s |
| `--parallel 4`（模板默认） | 141 | 139 | 195 | 192 | 1.6 s |

48 GB 卡的专家缓存放得下 slot，关掉 DFlash2 只让单路慢约 4%，4 路并发时总吞吐高 40%、首 token 从 6.5 秒降到 1.6 秒，所以 40 GiB 以上默认 4 个。

## 监控指标

Strata 0.2 的 `/metrics` 在抓取方请求 `text/plain` 时返回 Prometheus 文本，指标沿用 vLLM 的名字，模板按 vLLM 的内置映射读取：运行中与排队的请求数（含 slot）、输入与输出 token、前缀缓存查询与命中、MTP 草稿与接受数、抢占数，以及首 token、token 间隔和端到端耗时的直方图。

- `gpu_cache_usage_percent` 在 Strata 上是运行中请求占上下文的比例，不是 KV 池使用率。
- 回复末尾的 `timings.prompt_ms` / `timings.predicted_ms` 映射为逐请求的 Prefill / Decode 耗时。多 slot 时并发请求的回复不带 `timings`，这部分请求没有逐请求拆分，网关口径的首 token 和 TPOT 照常记录。
- Strata 0.2 不再在回复里给出排队耗时（旧镜像的排队计时补丁只适用于 0.1.38），排队情况看 `requests_waiting`。
- 需要 0.2.x 之后版本的 agent：旧 agent 抓取时不带 `Accept` 头，会拿到 JSON，引擎指标为空（不影响部署和网关指标）。

## 权重格式与量化规格

| 量化 | 权重字节数（两个分片） | 上游 setup 的内存建议 |
|---|---:|---:|
| IQ2_XS | 68,026,093,024 | 48 GB |
| Q2_0 | 66,423,878,624 | 48 GB |
| IQ3_XXS | 75,839,998,528 | 60 GB |
| IQ3_S | 83,617,662,656 | 62 GB |

字节数取自[固定权重 revision](https://huggingface.co/ISTA-DASLab/Qwen3.8-Flash-Next-GSQ-RCO-GGUF/tree/ed59f92082b1e93c0e96d60a8b11aab089b52f09)的文件大小之和，Hugging Face 与 ModelScope 两个来源的分片大小和 SHA-256 一致。内存数字是 Strata setup 的建议，不是 GPUWorks 的准入条件。宿主机内存目前不参与准入，低内存节点可能通过显存检查后在 setup 阶段失败，请按[已知问题 T109](https://github.com/flitai-io/gpuworks/blob/master/known-issues.md#t109-strata-的宿主机内存不参与准入)选择内存足够的节点。

每个规格用 `--model=<量化>` 告诉 setup 准备哪一种量化。等号不能省略：入口把 `--model 路径` 当作平台的模型挂载，只有等号形式会交给 setup。请选择与权重对应的规格，不要脱离权重单独改这个参数。

**当前镜像不支持原版 BF16/FP8 safetensors。** 原版权重请用推理模板里独立的「Qwen3.8-Flash-Next」条目（vLLM/SGLang）。

## 首次启动与离线节点

- 首次启动时，setup 会从 Hugging Face 的固定 revision 下载图像编码器的投影文件（约 0.9 GB）和 DFlash2 草稿模型（约 1.2 GB），文件放在容器的可写层里，重建容器后要重新下载。节点连不上 Hugging Face 时，图像输入和草稿模型不可用：在自定义参数里加 `--vision no`，服务以无草稿模型的方式运行。
- 引擎版本固定为镜像自带的版本。入口把 setup 的更新源指向一个空目录，启动时不会联网升级引擎；在自定义参数里写 `--feed <地址>` 可以改回上游的更新源。
- 首次启动还会在可写层里准备约 1.5 GB 的 pack，建立专家索引，比之后的启动慢一些。

## 用几张卡

Strata 使用平台分配给这次部署的卡：自动放置时用一张，在部署表单里选了几张就用几张，Strata 把各层分到这些卡上。卡越多，显存里能放的专家越多。

模板里看不到卡号，这是有意的：agent 启动容器时把分到的卡写进 `CUDA_VISIBLE_DEVICES`，入口据此给 Strata 传 `--gpu N` 或 `--gpus A,B`。卡号取决于节点的容器运行时，只有 agent 知道，所以不做成模板变量。不要在自定义参数里写 `--gpu` / `--gpus`，入口会忽略它们。

## 已知边界

- 宿主机内存不参与准入（T109）。
- 未实测 MTP 草稿层配合 `--batch-mtp` 的效果。
