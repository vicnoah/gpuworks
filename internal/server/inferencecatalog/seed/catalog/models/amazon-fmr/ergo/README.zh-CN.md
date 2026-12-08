# Amazon Ergo

Amazon 2026-12-01 开放权重的 Ergo：面向软件工程与智能体工作流的稀疏 MoE，总参数约 1.1T，每个 token 激活约 55B；256 个路由专家每 token 选 8 个，另有 1 个共享专家；64 层，每 4 层一层全局注意力，其余是 512 token 的滑动窗口注意力（GQA，8 个 KV 头）；上下文 1M token，最长输出 128K；只支持文本输入，默认先思考再回答。许可证为 Amazon Ergo Open-Weights License。

本模板使用官方的 MXFP4 权重 [Amazon-FMR/Ergo](https://huggingface.co/Amazon-FMR/Ergo)（ModelScope 同名仓库，626.1 GB；路由专家 MXFP4，其余 BF16），配合 DSpark 草稿模型 [Amazon-FMR/Ergo-dspark](https://huggingface.co/Amazon-FMR/Ergo-dspark)（6.5 GB）做投机解码。vLLM 正式版还不支持 Ergo，镜像用上游随模型发布的 `vllm/vllm-openai:amazon-fmr-ergo`。

## 配方

| 配方 | 硬件 | 说明 |
| --- | --- | --- |
| `mxfp4-vllm-nvidia-h200-tp8` | H200 × 8（单机） | 默认档位。上游 8×H200 配方的参数（专家并行横跨 8 卡、Marlin MXFP4 内核、BF16 KV cache、DSpark 8 个草稿 token、`ergo` 推理与工具调用解析器），跑在一个张量并行 8 的引擎上；1M 上下文，最多 64 个并发序列，前缀缓存 |
| `mxfp4-vllm-nvidia-h200-dp2-tp4` | H200 × 8（单机） | 上游 vLLM 配方的 8×H200 预设原样：两个数据并行副本、各张量并行 4，每个副本最多 32 个并发序列，其余同上 |

- 两个档位怎么选：TP8 的长输入 prefill 快约 20%，16 路以内的输出也更快，KV cache 多 37%；DP2 × TP4 在 64 路短对话时输出吞吐高约 19%。
- TP8 每卡权重约 76.2 GiB，剩余显存给 KV cache 后共约 401 万 token，可同时容纳 3.8 个 1M 满长请求。DP2 × TP4 每卡权重约 82.4 GiB，每个副本约 146 万 token（1.4 个 1M 请求），两个副本合计约 293 万 token。
- 上游 DP2 × TP4 用两个端口各起一个副本，前面放 vllm-router；模板改用 vLLM 自带的数据并行负载均衡，对外只有一个端口。
- MXFP8（1.17 TB）和 BF16 权重放不进 8 × H200；SGLang 目前只支持 Blackwell 上的 MXFP4/MXFP8，没有收录。

## 实测性能（8 × H200，MXFP4）

2026-12-02，Vast 租用的 8 × NVIDIA H200（每卡 141 GB，驱动 595.91.07），容器运行时为 runveil。用平台「评测」从节点本机直连实例发压，全部请求成功。

长输入，单路，输出 256 token（评测按 32K / 128K / 200K 生成随机 token，按 Ergo 的 tokenizer 实际长约 11%）：

| 输入 | TP8 TTFT P50 | TP8 prefill 速度 | DP2 × TP4 TTFT P50 | TP8 TPOT P50 |
| ---: | ---: | ---: | ---: | ---: |
| 36.4K | 3.70 s | 约 9,800 tok/s | 4.25 s | 8.1 ms |
| 145K | 15.5 s | 约 9,400 tok/s | 18.5 s | 8.1 ms |
| 227K | 25.4 s | 约 8,960 tok/s | 31.0 s | 8.3 ms |

两路 227K 同时进来时，两个档位都是两个 prefill 互相等待：TP8 的 TTFT P50 / P99 为 25.7 s / 50.8 s，DP2 × TP4 为 43.8 s / 46.3 s（专家并行横跨两个副本，两个副本的 MoE 层同步执行）。

真实多轮对话（OASST1，自然结束，平均输入约 70–210 token、输出约 870 token），输出吞吐：

| 并发 | TP8 | TP8 TTFT P50 | TP8 TPOT P50 | DP2 × TP4 | DP2 × TP4 TPOT P50 |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 141 tok/s | 56 ms | 7.1 ms | 127 tok/s | 7.2 ms |
| 16 | 839 tok/s | 163 ms | 16.5 ms | 787 tok/s | 17.3 ms |
| 64 | 1,462 tok/s | 362 ms | 37.4 ms | 1,735 tok/s | 31.1 ms |

随机 token 输入约 4.6K（固定长度负载），TP8：

| 并发 | 输出吞吐 | 总吞吐（含输入） | TTFT P50 | TPOT P50 |
| ---: | ---: | ---: | ---: | ---: |
| 1 | 128 tok/s | 1,647 tok/s | 490 ms | 6.5 ms |
| 4 | 273 tok/s | 3,035 tok/s | 528 ms | 12.7 ms |
| 16 | 479 tok/s | 4,736 tok/s | 589 ms | 29.0 ms |
| 64 | 680 tok/s | 7,069 tok/s | 1,421 ms | 85.5 ms |

- DSpark 草稿接受率：DP2 × TP4 三轮评测合计 24.1%，每步平均出 2.93 个 token。随机 token 的接受率低于真实文本，高并发时 8 个草稿 token 的验证开销更明显。
- 随机负载配置了固定输出 1024 token（`ignore_eos`），评测统计的实际输出均值为 390–520 token，表中吞吐按实际输出计。
- 冷启动：权重和镜像都在本地时，从启动容器到就绪约 19 分钟，大部分是 torch.compile、FlashInfer 内核即时编译和 CUDA graph 捕获（runveil 下）。权重载入约 25 秒。

## 部署前提

- 8 张 H200 在同一节点上；驱动需支持镜像的 CUDA 版本（实测 595.91.07）。
- 磁盘：权重 626 GB、草稿 6.5 GB，加上镜像约 10 GB 及容器解包，建议预留 800 GB 以上。
- 推荐采样参数取自 `generation_config.json`：`temperature=1.0`、`top_p=0.99`。思考内容在 `reasoning_content` 中单独返回；请求里带 `chat_template_kwargs: {"enable_thinking": false}` 时不思考、直接回答。
