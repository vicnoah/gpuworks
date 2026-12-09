# Laya Typed Decisions

Laya Typed Decisions 是 Convai Innovations 发布的 **System One 决策模型**（“开源版 Jev”）的微调检查点，编码器是 ModernBERT-large（4.21 亿参数），在 typed decisions 任务（发票处理、安全事件、客服、agent 观测）上微调。它不生成文本：给一段共享的 `state`（文本或 JSON）和一组带类型的问题，一次前向就给出每个问题的概率。

## 三种问题

| 类型 | criteria | 回答 |
|---|---|---|
| `noul` | 可省略；可用 `false` / `true` 描述两种取值 | `noul` 为“是”的概率 |
| `choice` | 选项名 → 描述的对象，或选项名列表（最多 100 个） | `choice` 选中项，`probabilities` 各项概率，`confidence` |
| `score` | 有序等级描述列表（最多 32 级，值依次为 0、1、2…） | `score` 概率加权的期望等级，`probabilities`，`legend` 等级说明 |

每次请求 1–64 个问题，所有问题的选项合计不超过 512 个，状态不超过 50000 个字符。只读英文。状态最长 1024 token，超出部分**被截断**而不是拒绝。
只收文本，带 `images` 的请求会被拒绝。

## 调用

部署后通过网关的 `POST /v1/systemone` 调用（TypeSafe System One 线格式），试验场的「决策」页可以直接构造问题看概率：

```bash
curl "$GPUWORKS_URL/v1/systemone" -H "Authorization: Bearer $GPUWORKS_API_KEY" -H "Content-Type: application/json" -d '{
  "model": "<服务名>",
  "state": "Customer: I was charged twice for the same order, please refund the extra payment.",
  "questions": {
    "team": {"type": "choice", "instructions": "Which team should handle this?", "criteria": {"billing": "Payments and refunds", "delivery": "Shipping"}},
    "urgency": {"type": "score", "instructions": "How urgent is it?", "criteria": ["Low", "Medium", "High"]},
    "refund_requested": {"type": "noul", "instructions": "Does the customer ask for a refund?"}
  }
}'
```

回复只带 System One 契约里的字段（`model`、`answers`、`usage`）。`usage.input_tokens` 是输入 token 数，`usage.output_tokens` 恒为 0。

## 适合做什么

英文的发票字段判断、安全事件分级、客服分诊与 agent 行为检查；模型卡给出的 typed-decisions 得分 0.766，基础检查点零样本只有 0.36 左右。模型卡写明的限制：选项超过 20 个时准确率明显下降；`noul` 有时跟着 `false:` / `true:` 的描述文字走而不看状态，
需要稳定的是非判断时可以改用两个选项的 `choice`；出厂概率偏自信，要按阈值放行时建议先用自己的数据重新校准。

## 说明

- 推理代码是镜像里的 `laya` 包（0.4.31）；权重目录只读，tokenizer 配置在容器内的副本上修补。
- 权重约 0.85 GB。
- 许可：Apache-2.0。
- 模型主页：<https://huggingface.co/convaiinnovations/laya-typed-decisions>

## GPUWorks 实测性能

### NVIDIA Turing 及更新 · FP16（`fp16-callable-nvidia`） · GeForce RTX 2080 Ti × 1（22.0 GiB/卡）

测量记录日期 2026-12-07（UTC+8）。引擎 `callable`（镜像未公开标注框架版本），镜像 `gpuworks/gpuworks-runner:cuda12.8-systemone1.0-r1`，运行时镜像 ID `sha256:c62cf4f2687100144e0bcf0d57c026441351c7094fdba6b443b5d5803228da7f`。部署并行度为 `TP=1`。

权重来自 ModelScope 的 `convaiinnovations/laya-typed-decisions`。记录的权重版本为 `99d56fb09deb`。请求经 GPUWorks 网关发送。正式测量前先预热一次。

决策（每次 1 个二选一问题）

| 客户端并发 | 有效请求 | 端到端延迟 P50 | 整体吞吐 | 端到端延迟均值 | 端到端延迟最大值 | 整组墙钟时间 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 0.066 秒 | 14.854 请求/秒 | 0.067 秒 | 0.080 秒 | 0.337 秒 |
| 4 | 8 | 0.620 秒 | 6.122 请求/秒 | 0.628 秒 | 1.177 秒 | 1.307 秒 |

正式测量中并发 1 发起 5 个，有效 5 个，并发 4 发起 8 个，有效 8 个。各组失败及排除均为 0，预热请求单独执行。并发 1 先于并发 4 运行；并发 4 复用了并发 1 完成后的运行状态，未单独预热。P50 基于表中的少量样本。

端到端延迟 P50 从并发 1 到并发 4 是原来的 9.35 倍。整组吞吐降低 58.8%。这组记录无法分解排队、首批处理和生成各自的耗时。
