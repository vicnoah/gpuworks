# Qwen-Audio-3.1-Jev-Tiny

Qwen-Audio-3.1-Jev-Tiny 是千问音频团队开源的轻量级音频决策模型，由约 160M 参数的音频编码器、`Qwen3.5-0.8B` 语言主干与三类专用决策头（Choice / Noul / Score）组成。模型移除了自回归文本输出头，在一次前向计算中结合 1–2 段音频与结构化问题，直接输出候选项概率分布、命题成立概率或有序等级评分。

## 三种音频决策任务

| 类型 | criteria | 回答 |
|---|---|---|
| `choice` | 选项名 → 描述的有序对象（2–64 项） | `choice` 选中项与 `probabilities` 各项概率 |
| `noul` | 可省略；默认判断命题真/假 | `noul` 命题成立概率（0–1） |
| `score` | 有序等级描述列表（2–10 档） | `score` 期望等级、`probabilities` 与可选 `mapped_score` |

## 调用方式

- **试验场对话**（`POST /v1/chat/completions`）：在「试验场 → 对话」中上传 1–2 段 WAV 音频并输入自然语言问题（如乐器分类、说话人一致性判断或 1–5 分听感评分），直接返回单次前向决策结果与概率条形分布。
- **标准决策接口**（`POST /v1/systemone`）：遵循 System One 协议，通过 `audios` 传入 1–2 个 `data:audio/wav;base64,...` 音频与 `questions` 对象，直接返回 JSON 概率结果。

```bash
curl "$GPUWORKS_URL/v1/systemone" -H "Authorization: Bearer $GPUWORKS_API_KEY" -H "Content-Type: application/json" -d '{
  "model": "<服务名>",
  "state": "",
  "audios": ["data:audio/wav;base64,<BASE64_WAV>"],
  "questions": {
    "instrument": {
      "type": "choice",
      "instructions": "What instrument is playing in audio_0?",
      "criteria": {"bass": "Bass guitar", "guitar": "Acoustic or electric guitar", "vocal": "Human singing"}
    }
  }
}'
```

## 请求与回答字段

`/v1/systemone` 在 System One 协议之外，用下列字段传音频和评分映射：

| 字段 | 位置 | 说明 |
|---|---|---|
| `state` | 请求 | 协议必填，可为空字符串。运行时不把它传给模型，模型看到的状态只有各段音频的编号（`audio_0`、`audio_1`）与角色。试验场「System One」页面上传音频后直接通过顶层 `audios` 发送（仅接受 WAV、最多 2 段、单段不超过 20 MiB，可用时长受上下文长度 `max_length` 限制，过长会返回 `context_length_exceeded`）；若手工构造请求未传顶层 `audios`，也可从 JSON 格式的 `state.audios` 读音频 |
| `audios` | 请求 | 1–2 个 `data:audio/wav;base64,...`，只有 1 段时也可传单个字符串 |
| `audio_roles` | 请求，可选 | 每段音频一个角色，数量与 `audios` 一致，只能取模型训练时用过的 `input`、`reference`、`comparison`，其他值返回 400。省略或未手动修改时 1 段默认为 `input`，2 段默认为 `reference`、`comparison`；上游 SDK 省略时 2 段都是 `input`，两者不同 |
| `questions.<id>.score_values` | 请求，可选，仅 `score` | 每个等级一个有限数值，数量与 `criteria` 一致，按等级顺序严格递增 |
| `mapped_score` | 回答，仅当传了 `score_values` | `sum(probabilities[i] * score_values[i])` |
| `score_mapping` | 回答，仅当传了 `score_values` | 本次使用的 `values` 与计算公式 |

- 每个请求最多 16 个问题，每个问题单独做一次前向计算。
- 音频只接受 PCM（8/16/24/32 位）和 IEEE float（32/64 位）WAV，采样率 8–192 kHz，其他格式返回 400 `unsupported_audio`。其他采样率重采样到 16 kHz，高于 16 kHz 时先低通滤波（截止约 7.76 kHz）去掉 8 kHz 以上的成分。
- `criteria` 的校验与上游 SDK 一致：choice 的说明须为非空字符串或 `null`，noul 的 `true`、`false` 说明须为非空字符串。
- 试验场对话从 `input_audio`（base64）或 `audio_url`（只接受 data URL，不拉取远程地址）读音频，超过 2 段返回 400；未上传音频时返回使用说明，不运行模型。

## 说明

- BF16 权重体积约 1.88 GB，单卡显存需求至少 6 GiB，需 NVIDIA Ampere 及以上架构（CC >= 8.0）以获得原生 BF16 支持。
- 模型代码随权重仓库分发，运行时按模板钉住的 SHA-256 校验后加载。
- 权重许可：CC BY-NC-SA 4.0（含非商业使用限制）。
- 开源仓库：<https://github.com/QwenAudio/Qwen-Audio-Jev>

## GPUWorks 实测性能

### NVIDIA Ampere 及更新 · BF16（`bf16-callable-nvidia`） · GeForce RTX 3090 × 1（24.0 GiB/卡）

测量记录日期 2026-12-07（UTC+8）。引擎 `callable`（镜像未公开标注框架版本），镜像 `gpuworks/gpuworks-runner:cuda12.8-systemone1.0-r1`，运行时镜像 ID `sha256:c62cf4f2687100144e0bcf0d57c026441351c7094fdba6b443b5d5803228da7f`。部署并行度为 `TP=1`。

权重来自 ModelScope 的 `FunAudioLLM/Qwen-Audio-3.1-Jev-Tiny`。记录的权重版本为 `8d7102d37fed`。请求经 GPUWorks 网关发送。正式测量前先预热一次。

决策（每次 1 个二选一问题）
音频时长（秒） `9.267`。

| 客户端并发 | 有效请求 | 端到端延迟 P50 | 整体吞吐 | 端到端延迟均值 | 端到端延迟最大值 | 整组墙钟时间 |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 5 | 0.266 秒 | 0.348 请求/秒 | 2.871 秒 | 13.181 秒 | 14.371 秒 |
| 4 | 8 | 25.966 秒 | 0.153 请求/秒 | 21.924 秒 | 35.214 秒 | 52.434 秒 |

正式测量中并发 1 发起 5 个，有效 5 个，并发 4 发起 8 个，有效 8 个。各组失败及排除均为 0，预热请求单独执行。并发 1 先于并发 4 运行；并发 4 复用了并发 1 完成后的运行状态，未单独预热。P50 基于表中的少量样本。

并发 1 的整体吞吐按整组 14.371 秒墙钟时间计算。2/5 个样本端到端延迟超过中位数的 1.5 倍且至少多 50 毫秒，最长为 13.181 秒。按 P50 反推的速率无法反映整组耗时。

端到端延迟 P50 从并发 1 到并发 4 是原来的 97.73 倍。整组吞吐降低 56.1%。这组记录无法分解排队、首批处理和生成各自的耗时。
