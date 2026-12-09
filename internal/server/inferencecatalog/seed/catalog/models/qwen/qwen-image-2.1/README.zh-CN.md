# Qwen-Image-2.1

## GPUWorks 实测性能

### ZW810E · 仅 hggc13.0-sglang0.5.13-r3 · 启动时安装 Diffusers 补丁（`bf16-sglang-diffusers-ppu-zw810e`） · PPU-ZW810E × 1（96.0 GiB/卡）

测量记录日期 2026-12-07（UTC+8）。引擎 `callable`（镜像版本标注 `0.5.13`），镜像 `swr.cn-southwest-2.myhuaweicloud.com/gpuworks/gpuworks-runner:hggc13.0-sglang0.5.13-r3`，运行时镜像 ID `sha256:e784122122928e38ae747911079d225cf7ab31b978e20685984ffc74c9e86aa0`。部署并行度为 `TP=1`。

权重来自 ModelScope 的 `Qwen/Qwen-Image-2.1`。记录的权重版本为 `45ee13449c69`。请求经 GPUWorks 网关发送。正式测量前先预热一次。

图像编辑（384 × 384 输入图，每次 1 张）
实测输出分辨率 `1024x1024`。

| 客户端并发 | 有效请求 | 端到端延迟 P50 | 整体吞吐 | 端到端延迟均值 | 端到端延迟最大值 | 整组墙钟时间 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 3 | 49.138 秒 | 0.020 请求/秒 | 49.466 秒 | 50.950 秒 | 148.424 秒 |

正式测量中并发 1 发起 3 个，有效 3 个。各组失败及排除均为 0，预热请求单独执行。P50 基于表中的少量样本。
