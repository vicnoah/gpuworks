# Step-5-Preview

阶跃星辰 2026-10-15 开放权重的 Step 5 Preview：稀疏 MoE，总参数约 604B，每个 token 激活 27B；92 层，滑动窗口与稀疏全注意力混合；上下文 1M token；支持文本和图像输入；带 3 层 MTP（多 token 预测）。许可证为 StepFun Model License 1.0。

本模板使用官方的 NVFP4 权重 [stepfun-ai/Step-5-Preview-NVFP4](https://huggingface.co/stepfun-ai/Step-5-Preview-NVFP4)（ModelScope 同名仓库，394.2 GB），由 vLLM 0.34.0 正式版运行，镜像为 `gpuworks/gpuworks-runner:cuda13.0-vllm0.34.0-r1`。不需要上游的 `vllm/vllm-openai:step-5-preview` 专用镜像。

## 配方

| 配方 | 硬件 | 说明 |
| --- | --- | --- |
| `nvfp4-vllm-nvidia-blackwell-tp4` | B200 / B300 × 4（单机） | 上游 vLLM 配方的 NVFP4 TP4：张量并行 4，320K 上下文，每卡最多 64 个并发序列，开启前缀缓存与 MTP（3 个草稿 token），`step5` 推理与工具调用解析器 |

- 每卡权重约 93.9 GiB。B300 上剩余显存给 KV cache 后，4 卡共约 602 万 token，可同时容纳约 18 个 320K 的满长请求。
- B200 只按显存推算（每卡约 57 GiB KV cache，约 250 万 token），**尚未在真机上验证**。
- 上游另有 TEP4 / DEP4（专家并行 + DeepGEMM MegaMoE）。我们在 4 × B300 上实测，它在单路到 16 路并发时都比 TP4 慢，只在 64 路随机 token 负载时快约 4%，所以没有放进模板。

## 实测性能（4 × B300，NVFP4，TP4）

2026-12-01，Vast 租用的 4 × NVIDIA B300 SXM6（每卡 275 GB，驱动 620.70.10），容器运行时为 runveil。用平台「评测」从节点本机直连实例发压，全部请求成功。

真实多轮对话（OASST1，自然结束，平均输入约 160–240 token、输出约 900 token）：

| 并发 | 输出吞吐 | TTFT P50 | TPOT P50 | 单用户速度 |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 237 tok/s | 59 ms | 4.0 ms | 约 250 tok/s |
| 16 | 1,738 tok/s | 61 ms | 7.8 ms | 约 128 tok/s |
| 64 | 4,423 tok/s | 96 ms | 12.4 ms | 约 81 tok/s |

随机 token 输入约 4.2K（固定长度负载）：

| 并发 | 输出吞吐 | 总吞吐（含输入） | TTFT P50 | TPOT P50 |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 201 tok/s | 1,746 tok/s | 175 ms | 4.0 ms |
| 4 | 501 tok/s | 4,017 tok/s | 184 ms | 6.2 ms |
| 16 | 1,284 tok/s | 10,683 tok/s | 201 ms | 10.7 ms |
| 64 | 2,272 tok/s | 18,687 tok/s | 348 ms | 24.4 ms |

长输入，单路，输出 256 token：

| 输入 | TTFT P50 | TPOT P50 |
| ---: | ---: | ---: |
| 33.5K | 1.17 s | 4.5 ms |
| 134K | 4.67 s | 4.2 ms |
| 307K | 11.6 s | 5.0 ms |

- 随机 token 负载的 MTP 接受率低于真实文本，所以同为 64 路，对话负载的输出吞吐约是随机负载的 2 倍。两轮评测合计，引擎统计的草稿接受率为 39.9%，平均每步出 2.2 个 token。
- 随机负载配置了固定输出 1024 token（`ignore_eos`），评测统计的实际输出均值为 547–598 token，表中吞吐按实际输出计。
- 冷启动：权重和镜像都在本地时，从启动容器到就绪约 13 分钟，大部分是 torch.compile 和 CUDA graph 捕获（runveil 下）。权重载入约 51 秒。

## 部署前提

- 4 张 B200 或 B300 在同一节点上；驱动需支持 CUDA 13（≥ 580）。
- 磁盘：权重 394 GB，加上镜像约 10 GB 及容器解包，建议预留 500 GB 以上。
- 图像输入走 OpenAI 的 `image_url`（URL 或 data URL）。
- 推荐采样参数：`temperature=1.0`、`top_p=0.95`、`top_k=0`。思考内容在 `reasoning_content` 中单独返回。
