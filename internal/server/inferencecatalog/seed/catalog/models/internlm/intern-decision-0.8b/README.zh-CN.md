# Intern-Decision-0.8B

Intern-Decision 是 InternLM 发布的 **System One 决策模型**（“开源版 Jev”），基于 Qwen3.5-0.8B 微调。它不生成文本：
给一段共享的 `state`（文本或 JSON，可附最多 8 张图）和一组带类型的问题，一次前向就给出每个问题的校准概率。

## 三种问题

| 类型 | criteria | 回答 |
|---|---|---|
| `noul` | 可省略；可用 `yes` / `no` 描述两种取值 | `noul` 为“是”的概率 |
| `choice` | 选项名 → 描述的有序对象（最多 62 个） | `choice` 选中项，`probabilities` 各项概率 |
| `score` | 有序等级描述列表（值依次为 0、1、2…） | `score` 概率加权的期望等级，`legend` 等级说明 |

每次请求 1–16 个问题，输入（含图片 token）不超过 8192 token，超出直接拒绝，不截断。每个回答还带 `confidence`（最大候选概率）与 `decision`（概率最大的取值）。

## 调用

部署后通过网关的 `POST /v1/systemone` 调用（TypeSafe System One 线格式），试验场的「决策」页可以直接构造问题看概率：

```bash
curl "$GPUWORKS_URL/v1/systemone" -H "Authorization: Bearer $GPUWORKS_API_KEY" -H "Content-Type: application/json" -d '{
  "model": "<服务名>",
  "state": "客户说被重复扣了两次款，要求退回多扣的钱。",
  "questions": {
    "team": {"type": "choice", "instructions": "该由哪个团队处理？", "criteria": {"billing": "支付与退款", "delivery": "物流配送"}},
    "urgency": {"type": "score", "instructions": "紧急程度", "criteria": ["低", "中", "高"]},
    "refund_requested": {"type": "noul", "instructions": "客户是否要求退款？"}
  }
}'
```

图片放在 `images` 数组里，写成 `data:image/png;base64,...`（也接受 jpeg、webp），单张不超过 4 MiB。
回复的 `usage.input_tokens` 是输入 token 数；`usage.output_tokens` 是回答的问题数，不是生成的 token。

## 适合做什么

请求路由与分诊、批量打标签、对 agent 的工具调用或回答做放行检查、工作流里的分支判断。它不做多步推理，也不解释原因；
数字比较和双重否定容易出错，`choice` 问题建议留一个“其他”选项。

## 说明

- 概率经过温度校准（0.8B 的温度见权重仓库的 `inference.py`），校准只改概率、不改最可能的选项。
- 推理代码随权重仓库（`inference.py`），平台只运行模板钉住 SHA-256 的那一份。
- 许可：Apache-2.0，并保留 Qwen 的许可（`LICENSE-QWEN`）。
- 模型主页：<https://huggingface.co/internlm/Intern-Decision-0.8B>

## GPUWorks 实测性能

### NVIDIA Turing 及更新 · BF16（`bf16-callable-nvidia`） · GeForce RTX 2080 Ti × 1（22.0 GiB/卡）

测量记录日期 2026-12-07（UTC+8）。引擎 `callable`（镜像未公开标注框架版本），镜像 `gpuworks/gpuworks-runner:cuda12.8-systemone1.0-r1`，运行时镜像 ID `sha256:c62cf4f2687100144e0bcf0d57c026441351c7094fdba6b443b5d5803228da7f`。部署并行度为 `TP=1`。

权重来自 ModelScope 的 `Shanghai_AI_Laboratory/Intern-Decision-0.8B`。记录的权重版本为 `e4eed1a98e64`。请求经 GPUWorks 网关发送。正式测量前先预热一次。

决策（每次 1 个二选一问题）

| 客户端并发 | 有效请求 | 端到端延迟 P50 | 整体吞吐 | 端到端延迟均值 | 端到端延迟最大值 | 整组墙钟时间 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 0.199 秒 | 4.851 请求/秒 | 0.206 秒 | 0.224 秒 | 1.031 秒 |
| 4 | 8 | 1.487 秒 | 2.510 请求/秒 | 1.448 秒 | 2.466 秒 | 3.187 秒 |

正式测量中并发 1 发起 5 个，有效 5 个，并发 4 发起 8 个，有效 8 个。各组失败及排除均为 0，预热请求单独执行。并发 1 先于并发 4 运行；并发 4 复用了并发 1 完成后的运行状态，未单独预热。P50 基于表中的少量样本。

端到端延迟 P50 从并发 1 到并发 4 是原来的 7.46 倍。整组吞吐降低 48.3%。这组记录无法分解排队、首批处理和生成各自的耗时。
