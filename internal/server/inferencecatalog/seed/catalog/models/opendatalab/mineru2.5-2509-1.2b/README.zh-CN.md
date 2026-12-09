# MinerU 远程视觉模型

此模板部署文档视觉模型，提供 OpenAI 兼容的 chat completions 服务。
PDF 解析由另外运行的 MinerU 客户端完成，输入文件及 Markdown、JSON、图片结果
保留在客户端机器上。GPUWorks 管理模型、GPU 资源、运行状态与实例日志。

选择 NVIDIA 配方，部署就绪后复制**对外服务名**，并创建**推理服务令牌**。
本配方使用 FP16；模板会离线挂载 MinerU 所需的 logits processor。
普通聊天测试不能替代 PDF 解析验证。

在客户端使用 Python 3.12 安装固定版本，然后填写 GPUWorks 根地址：

```bash
pip install 'mineru==2.7.6' 'mineru-vl-utils==0.2.8'
export MINERU_VL_MODEL_NAME='<served-model-name>'
export MINERU_VL_API_KEY='<gw-inference-token>'
mineru -p ./example.pdf -o ./output \
  -b vlm-http-client -u 'https://<gpuworks-host>'
```

不要把计算节点的引擎端口或平台管理令牌填入上面的网关配置。
MinerU 4.x 的 CLI 与本示例不同。平台不接收 PDF，也不管理解析任务或输出文件。

模型来源：[OpenDataLab MinerU2.5-2509-1.2B](https://huggingface.co/opendatalab/MinerU2.5-2509-1.2B)。

## GPUWorks 实测性能

### NVIDIA Turing 及以上 · MinerU 远程视觉推理（`fp16-vllm-nvidia`） · GeForce RTX 2080 Ti × 1（22.0 GiB/卡） · 图像识别

测量记录日期 2026-12-08（UTC+8）。引擎 `vllm`（镜像版本标注 `0.31.0`），镜像 `gpuworks/gpuworks-runner:cuda12.9-vllm0.31.0-r2`，运行时镜像 ID `sha256:e836b804e1db938f5437d842a443bcd62c4d9df89fbe1d4118a1a3ab4c07a697`。部署并行度为 `TP=1`。档位关键参数包括 `--dtype half`、`--max-model-len 16384`。

权重来自 Hugging Face 的 `opendatalab/MinerU2.5-2509-1.2B`。记录的权重版本为 `1aa090b41282`。请求经 GPUWorks 网关发送。正式测量前先预热一次。

| 客户端并发 | 有效请求 | 输入 token/请求 | 输出 token/请求 | TTFT P50 | TPOT P50 | 端到端输出吞吐 | TTFT 最大值 | 端到端延迟均值 | 端到端延迟最大值 | 整组墙钟时间 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 122 | 18 | 89.14 毫秒 | 2.671 毫秒 | 129.59 token/s | 98.67 毫秒 | 0.138 秒 | 0.150 秒 | 0.695 秒 |
| 4 | 8 | 122 | 18 | 145.05 毫秒 | 2.466 毫秒 | 356.35 token/s | 152.38 毫秒 | 0.196 秒 | 0.213 秒 | 0.404 秒 |

每个请求带一张不同的 384 × 192 合成单据图。每条输出均核对了图中的编号。

正式测量中并发 1 发起 5 个，有效 5 个，并发 4 发起 8 个，有效 8 个。各组失败及排除均为 0，预热请求单独执行。并发 1 先于并发 4 运行；并发 4 复用了并发 1 完成后的运行状态，未单独预热。P50 基于表中的少量样本。

输入和输出 token 均来自服务端 `usage`，输出预算为每请求 128 token。TTFT 从发起请求算到第一个含推理内容或正文的流式片段。并发 1 未发送 `ignore_eos`，结束原因 stop × 5。并发 4 未发送 `ignore_eos`，结束原因 stop × 8。

TPOT 按请求计算为（最后一个含输出的流式事件时间 − 第一个含输出的流式事件时间）÷（服务端 usage 中的 completion_tokens − 1），表中 TPOT P50 是可观测单请求 TPOT 的中位数。输出少于 2 个 completion_tokens 或首末输出事件之间没有正时间间隔的样本不计入 TPOT。并发 1 的 5 个和并发 4 的 8 个样本均可计算，TPOT 排除数分别为 0/5 和 0/8。
