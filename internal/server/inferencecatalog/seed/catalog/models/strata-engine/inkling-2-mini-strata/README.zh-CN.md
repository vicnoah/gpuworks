# TML Inkling-2-Mini（Strata）

Thinking Machines 的 [Inkling-2-Mini](https://huggingface.co/thinkingmachines/Inkling-2-Mini)（26.4B 总参数、每 token 约 3.4B 激活的多模态 MoE，Apache-2.0），用 [Strata](https://github.com/Niko1221/Strata) 的原生 `.strata` 格式和它专用的 `strata-inkling` 引擎运行。权重来自 [strata-engine/Inkling-2-Mini-Strata](https://huggingface.co/strata-engine/Inkling-2-Mini-Strata) 的固定提交 `5623ceb47d7a01db827460ce1c23e7818a75661b`（Strata 0.2.24 钉的同一版本）。

**CPU 需要支持 AVX2。** 显存放不下的专家由 CPU 计算，Strata 预编译的引擎按 AVX2 编译，运行时有 AVX-512 会改用 512 位内核。不支持 AVX2 的老 CPU 上引擎可能以 illegal instruction 退出；可以用 `grep -c avx2 /proc/cpuinfo` 确认节点 CPU 是否支持。

## 内置规格

「推理模板 → TML Inkling-2-Mini（Strata）」提供三个规格，镜像都是 `quay.io/gpuworks/gpuworks-runner:cuda13.0-strata0.2.24-r3`（官方 Strata 镜像加 GPUWorks 入口，同一镜像也在华为 SWR 与 Docker Hub）：

| 规格 | 文件大小 | 适合的卡 |
|---|---:|---|
| SQ-15 · 14.3 GB | 14.3 GB | 20 GiB 以上整模型放在显存；12～16 GiB 走显存加内存的混合模式 |
| SQ-10 · 10.5 GB | 10.5 GB | 12 GiB 起整模型放在显存 |
| SQ-20 · 19.4 GB | 19.4 GB | 24 GiB 起整模型放在显存（无损的原生 SF4+MX8 版） |

平台按仓库下载权重，不能只下其中一个文件，所以三个规格的权重是同一个仓库的全部文件，共 64.8 GB（含三种大小、旧版 SQ-20、两个 Vision 分片和分词器文件），setup 按 `--model=` 取所需的那个。节点上已有权重时，可以用「登记节点上已有目录」只放需要的文件（例如 SQ-15 加 `Inkling-2-Mini-Vision-v2.strata` 和分词器文件，约 15 GB）。

每张卡至少需要 8 GiB 显存。

## 默认参数与按卡自动适配

| 参数 | 模板取值 | 说明 |
|---|---|---|
| `--vision` | `yes` | 图像输入，Vision 分片随权重一起下载。24 GiB 起在 GPU 上读图，以下在 CPU 上 |
| `--parallel` | 最小的卡 < 20 GiB 为 1，20～30 GiB 为 4，30 GiB 起为 8 | 同时解码的请求数，Inkling 引擎支持 1～64 |
| 上下文 | 不写，Strata setup 推荐（实测 24/32 GB 卡上为 32768） | 自定义参数里写 `--context N` 修改，模型最长支持 1M |

Inkling 引擎每个 slot 的固定状态很小（上游实测 64K 上下文约 164 MiB），20 GiB 以上的卡上整个模型放在显存里，加 slot 基本不影响单路速度。要改，在自定义参数里追加 `--parallel N`（以最后出现的为准）。

## 实测

2026-12-04，Vast.ai 云主机，SQ-15，32K 上下文，图像输入开启，每个流式请求输出 256 个 token，总吞吐 = 全部输出 token / 墙钟时间（tok/s）：

| 卡 | 配置 | 1 路 | 4 路 | 8 路 | 4 路首 token 最大 |
|---|---|---:|---:|---:|---:|
| RTX 3090 24 GB | `--parallel 1` | 67 | 67 | — | 11.8 s |
| RTX 3090 24 GB | `--parallel 4`（模板取值） | 67 | 153 | 136 | 0.9 s |
| RTX 5090 32 GB | `--parallel 8`（模板取值） | 160 | 372 | 563 | 0.25 s |

- 3090 上 4 个 slot 时单路速度不变，4 路总吞吐是 1 个 slot 时的 2.3 倍；超出 slot 数的请求排队（3090 上 8 路时首 token 最长 10 s）。
- 这次没有 DFlash 2 草稿模型（见下），数字都是不做投机解码的速度。

## 草稿模型与离线节点

- DFlash 2 草稿模型（`dflash2.safetensors`，0.55 GB）不在权重仓库里，模型在没有草稿模型的情况下运行；setup 会在日志里说明。要用它，把文件放在节点的权重目录里，与 `.strata` 文件放在一起。
- 引擎版本固定为镜像自带的版本，启动时不联网升级。
- 首次启动在容器的可写层里准备分词器等文件，几秒钟完成。

## 监控指标

与 Qwen3.8-Flash-Next（Strata）相同：`/metrics` 以 vLLM 的指标名返回 Prometheus 文本，模板按 vLLM 的内置映射读取运行中与排队的请求数、token 计数、前缀缓存和首 token / token 间隔 / 端到端直方图。多 slot 时并发请求的回复不带 `timings`，这部分请求没有逐请求的 Prefill / Decode 拆分。

## 已知边界

- 只验证了 SQ-15；SQ-10 / SQ-20 与它同一引擎、同一入口，未单独实测。
- GSQ-RCO IQ3_S 与 Unsloth GGUF 两种 Inkling 构建没有提供规格。
