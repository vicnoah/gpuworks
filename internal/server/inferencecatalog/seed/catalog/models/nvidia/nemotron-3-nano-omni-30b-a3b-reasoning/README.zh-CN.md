# Nemotron-3-Nano-Omni-30B-A3B-Reasoning

## GPUWorks 实测性能

### Hopper 及以上 · FP8（`fp8-vllm-nvidia-general`） · H20-3e × 1（140.4 GiB/卡）

测量记录日期 2026-12-07（UTC+8）。引擎 `vllm`（镜像版本标注 `0.30.0`），镜像 `gpuworks/gpuworks-runner:cuda13.0-vllm0.30.0-r4`，运行时镜像 ID `sha256:cc8079ab991e3bb69602efcbb7c716b4ead4956d7f70c2c089f929aa59f8a73f`。部署并行度为 `TP=1`。档位关键参数包括 `--reasoning-parser nemotron_v3`。

权重来自 Hugging Face 的 `nvidia/Nemotron-3-Nano-Omni-30B-A3B-Reasoning-FP8`。记录的权重版本为 `0acd4b1c237e`。请求经 GPUWorks 网关发送。正式测量前先预热一次。

| 客户端并发 | 有效请求 | 输入 token/请求 | 输出 token/请求 | TTFT P50 | TPOT P50 | 端到端输出吞吐 | TTFT 最大值 | 端到端延迟均值 | 端到端延迟最大值 | 整组墙钟时间 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 508–520 | 128 | 75.20 毫秒 | 2.789 毫秒 | 298.13 token/s | 79.21 毫秒 | 0.429 秒 | 0.443 秒 | 2.147 秒 |
| 4 | 8 | 510–522 | 128 | 272.95 毫秒 | 3.703 毫秒 | 680.14 token/s | 400.66 毫秒 | 0.749 秒 | 0.886 秒 | 1.506 秒 |

使用随机定长文本和流式输出，输出上限为 128 token。吞吐使用整批端到端时间。

正式测量中并发 1 发起 5 个，有效 5 个，并发 4 发起 8 个，有效 8 个。各组失败及排除均为 0，预热请求单独执行。并发 1 先于并发 4 运行；并发 4 复用了并发 1 完成后的运行状态，未单独预热。P50 基于表中的少量样本。

输入和输出 token 均来自服务端 `usage`，输出预算为每请求 128 token。TTFT 从发起请求算到第一个含推理内容或正文的流式片段。并发 1 `ignore_eos=true`，结束原因 length × 5。并发 4 `ignore_eos=true`，结束原因 length × 8。

TPOT 按请求计算为（最后一个含输出的流式事件时间 − 第一个含输出的流式事件时间）÷（服务端 usage 中的 completion_tokens − 1），表中 TPOT P50 是可观测单请求 TPOT 的中位数。输出少于 2 个 completion_tokens 或首末输出事件之间没有正时间间隔的样本不计入 TPOT。并发 1 的 5 个和并发 4 的 8 个样本均可计算，TPOT 排除数分别为 0/5 和 0/8。
