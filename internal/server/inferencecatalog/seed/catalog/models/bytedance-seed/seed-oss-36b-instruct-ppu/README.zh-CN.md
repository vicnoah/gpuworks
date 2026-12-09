# ByteDance-Seed/Seed-OSS-36B-Instruct PPU alias

## GPUWorks 实测性能

### PPU · BF16（`bf16-vllm-ppu-497f1dca-alias`） · PPU-ZW810E × 1（96.0 GiB/卡）

测量记录日期 2026-12-07（UTC+8）。引擎 `vllm`（镜像版本标注 `0.23.0`），镜像 `gpuworks/gpuworks-runner:hggc13.0-vllm0.23.0-r2`，运行时镜像 ID `sha256:50452109e67a5d12439d52fab90083d9d9c0c867f6239d8d4601070ac84fd7c7`。部署并行度为 `TP=1`。档位关键参数包括 `--tensor-parallel-size 1`、`--pipeline-parallel-size 1`、`--max-model-len 512`、`--max-num-seqs 1`、`--gpu-memory-utilization 0.88`、`--enforce-eager`。

权重来自 Hugging Face 的 `ByteDance-Seed/Seed-OSS-36B-Instruct`。记录的权重版本为 `497f1dca95eb`。请求经 GPUWorks 网关发送。正式测量前先预热一次。

模板设置 `--max-num-seqs 1`。超出该上限的客户端请求会排队，TTFT 包含等待时间。

| 客户端并发 | 有效请求 | 输入 token/请求 | 输出 token/请求 | TTFT P50 | TPOT P50 | 端到端输出吞吐 | TTFT 最大值 | 端到端延迟均值 | 端到端延迟最大值 | 整组墙钟时间 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 188–191 | 128 | 176.58 毫秒 | 35.204 毫秒 | 25.70 token/s | 1898.18 毫秒 | 4.980 秒 | 6.348 秒 | 24.900 秒 |
| 4 | 8 | 186–193 | 128 | 13930.28 毫秒 | 35.151 毫秒 | 27.80 token/s | 13953.62 毫秒 | 14.960 秒 | 18.414 秒 | 36.831 秒 |

使用随机定长文本和流式输出，输出上限为 128 token。吞吐使用整批端到端时间。

正式测量中并发 1 发起 5 个，有效 5 个，并发 4 发起 8 个，有效 8 个。各组失败及排除均为 0，预热请求单独执行。并发 1 先于并发 4 运行；并发 4 复用了并发 1 完成后的运行状态，未单独预热。P50 基于表中的少量样本。

输入和输出 token 均来自服务端 `usage`，输出预算为每请求 128 token。TTFT 从发起请求算到第一个含推理内容或正文的流式片段。并发 1 `ignore_eos=true`，结束原因 length × 5。并发 4 `ignore_eos=true`，结束原因 length × 8。

TPOT 按请求计算为（最后一个含输出的流式事件时间 − 第一个含输出的流式事件时间）÷（服务端 usage 中的 completion_tokens − 1），表中 TPOT P50 是可观测单请求 TPOT 的中位数。输出少于 2 个 completion_tokens 或首末输出事件之间没有正时间间隔的样本不计入 TPOT。并发 1 的 5 个和并发 4 的 8 个样本均可计算，TPOT 排除数分别为 0/5 和 0/8。

TTFT P50 从并发 1 到并发 4 是原来的 78.89 倍。这组记录无法分解排队、首批处理和生成各自的耗时。
