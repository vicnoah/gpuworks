# stable-diffusion-3.5-medium

## GPUWorks 实测性能

### Ampere 及以上 · BF16（`bf16-default-vllm-nvidia-general`） · GeForce RTX 3090 × 3（24.0 GiB/卡）

测量记录日期 2026-12-08（UTC+8）。引擎 `vllm`（镜像版本标注 `0.30.0`），镜像 `gpuworks/gpuworks-runner:cuda13.0-vllm-omni0.30.0-r4`，运行时镜像 ID `sha256:1228e9bd87fee116a6151708b7f464e9a366050a40e130362a6a89d93478ef52`。部署并行度为 `TP=3`。

权重来自 ModelScope 的 `stabilityai/stable-diffusion-3.5-medium`。记录的权重版本为 `fe81289a07ee`。请求经 GPUWorks 网关发送。正式测量前先预热一次。

文生图（每次 1 张图片）
请求分辨率 `1024x1024`。
实测输出分辨率 `1024x1024`。

| 客户端并发 | 有效请求 | 端到端延迟 P50 | 整体吞吐 | 端到端延迟均值 | 端到端延迟最大值 | 整组墙钟时间 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 3 | 6.588 秒 | 0.152 请求/秒 | 6.593 秒 | 6.626 秒 | 19.781 秒 |

正式测量中并发 1 发起 3 个，有效 3 个。各组失败及排除均为 0，预热请求单独执行。P50 基于表中的少量样本。
