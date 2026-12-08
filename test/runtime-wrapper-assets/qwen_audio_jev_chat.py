"""Playground Chat wrapper for the Qwen-Audio-Jev adapter.

Turns an OpenAI chat request (text plus 1-2 audio attachments) into one Jev
decision and renders the answer as Markdown. The model emits probabilities, not
text, so the reply is a formatted table rather than generated prose.
"""

from __future__ import annotations

import json
import re
import time
import uuid
from typing import Any

from qwen_audio_jev_request import (
    DATA_URL_RE,
    RequestError,
    decode_audio_data_url,
    decode_base64,
    normalize_criteria,
    validate_audio_roles,
)


DEFAULT_SCORE_LEVELS = ["Very poor (1)", "Poor (2)", "Fair (3)", "Good (4)", "Excellent (5)"]
DEFAULT_SCORE_VALUES = [1, 2, 3, 4, 5]
SAME_SPEAKER_CRITERIA = {
    "true": "The two recordings contain the same speaker.",
    "false": "The two recordings contain different speakers.",
}

NO_AUDIO_GUIDE = (
    "### 请先上传 1–2 段 WAV 音频 · Upload 1–2 WAV audio clips first\n\n"
    "**Qwen-Audio-3.1-Jev** 是专用音频决策模型，单次前向直接输出概率分布，不生成自由文本。"
    "点击输入框左下角的音频图标上传音频后，支持三类决策任务：\n\n"
    "*Qwen-Audio-3.1-Jev is an audio decision model: one forward pass returns a probability "
    "distribution instead of generated text. Upload audio with the audio icon at the bottom "
    "left of the input box, then ask one of three kinds of question:*\n\n"
    "1. **Choice**：上传 1 段音频，例如 `这段音频里的乐器属于贝斯、吉他、键盘、长笛、弦乐，还是人声？`"
    " / *e.g. `Is the instrument in this clip a bass, guitar, or keyboard?`*\n"
    "2. **Noul**：上传 1–2 段音频，例如 `这两段录音来自同一位说话人吗？`"
    " / *e.g. `Are these two recordings spoken by the same person?`*\n"
    "3. **Score**：上传 1 段音频，例如 `如果 1 分是很差、5 分是很好，这段语音的整体听感质量打几分？`"
    " / *e.g. `Rate the overall speech quality of this clip from 1 to 5.`*\n"
)

STRUCTURED_LINE_RE = re.compile(
    r"^(任务|类型|task|type|问题|question|选项|候选|类别|criteria|options|等级|评分|量表|levels"
    r"|分值|score_values|角色|audio_roles)\s*[:：]\s*(.+)$",
    re.I,
)
STRUCTURED_KEYS = {
    "task": ("任务", "类型", "task", "type"),
    "question": ("问题", "question"),
    "options": ("选项", "候选", "类别", "criteria", "options"),
    "levels": ("等级", "评分", "量表", "levels"),
    "score_values": ("分值", "score_values"),
    "audio_roles": ("角色", "audio_roles"),
}
TASK_ALIASES = {
    "choice": ("choice", "多选", "分类", "选择"),
    "noul": ("noul", "判断", "是非"),
    "score": ("score", "评分", "打分"),
}


def default_roles(num_audios: int) -> list[str]:
    return ["reference", "comparison"] if num_audios == 2 else ["input"] * num_audios


def _split_options(raw: str) -> list[str]:
    parts = [p.strip().strip("\"'`「」“”") for p in re.split(r"[,，、;；/|]+", raw) if p.strip()]
    return list(dict.fromkeys([p for p in parts if p]))


def _choice(question: str, options: list[str], roles: list[str]) -> dict[str, Any]:
    return {
        "task": "choice",
        "question_id": "choice",
        "question": question,
        "criteria": normalize_criteria("choice", options),
        "audio_roles": roles,
    }


def _noul(question: str, criteria: Any, roles: list[str]) -> dict[str, Any]:
    return {
        "task": "noul",
        "question_id": "noul",
        "question": question,
        "criteria": normalize_criteria("noul", criteria),
        "audio_roles": roles,
    }


def _parse_json_prompt(text: str, num_audios: int) -> dict[str, Any] | None:
    candidate = text
    fence = re.search(r"```(?:json)?\s*(\{.*?\})\s*```", text, re.S)
    if fence:
        candidate = fence.group(1)
    if not (candidate.startswith("{") and candidate.endswith("}")):
        return None
    try:
        obj = json.loads(candidate)
    except json.JSONDecodeError:
        return None
    if not isinstance(obj, dict) or not (obj.get("task") or obj.get("type")):
        return None
    task = str(obj.get("task") or obj.get("type")).strip().lower()
    question = str(obj.get("question") or obj.get("instructions") or "").strip()
    if not question:
        raise RequestError("JSON prompt must include 'question' or 'instructions'")
    spec: dict[str, Any] = {
        "task": task,
        "question_id": str(obj.get("question_id") or "q1"),
        "question": question,
        "criteria": normalize_criteria(task, obj.get("criteria")),
        "audio_roles": obj.get("audio_roles") or default_roles(num_audios),
    }
    if "score_values" in obj:
        spec["score_values"] = obj["score_values"]
    return spec


def _parse_numbers(raw: str) -> list[float]:
    try:
        return [float(x) for x in re.split(r"[,，、\s]+", raw.strip().strip("[]")) if x.strip()]
    except ValueError as exc:
        raise RequestError(f"分值 / score_values must be numbers separated by commas: {raw!r}") from exc


def _parse_structured_prompt(lines: list[str], fallback: str, num_audios: int) -> dict[str, Any] | None:
    kv: dict[str, str] = {}
    free_lines: list[str] = []
    for line in lines:
        m = STRUCTURED_LINE_RE.match(line)
        if not m:
            free_lines.append(line)
            continue
        key = m.group(1).lower()
        name = next(n for n, aliases in STRUCTURED_KEYS.items() if key in aliases)
        kv[name] = m.group(2).strip().lower() if name == "task" else m.group(2).strip()
    if not kv:
        return None

    roles = default_roles(num_audios)
    if kv.get("audio_roles"):
        parsed = [r.strip() for r in re.split(r"[,，、/|\s]+", kv["audio_roles"]) if r.strip()]
        roles = validate_audio_roles(parsed, num_audios, "角色 / audio_roles")
    question = kv.get("question") or " ".join(free_lines) or fallback
    task = kv.get("task") or (
        "score" if ("levels" in kv or "score_values" in kv) else "choice" if "options" in kv else "noul"
    )
    if not any(task in aliases for aliases in TASK_ALIASES.values()):
        raise RequestError(
            f"未知的任务类型 / unknown task {task!r}: 可选 choice（选择）、noul（判断）、score（评分）"
        )

    if task in TASK_ALIASES["choice"]:
        options = _split_options(kv.get("options", ""))
        if len(options) < 2:
            raise RequestError(
                "Choice 任务至少需要 2 个候选项（用逗号、顿号或斜杠分隔）/ "
                "Choice needs at least 2 options separated by commas or slashes"
            )
        return _choice(question, options, roles)
    if task in TASK_ALIASES["score"]:
        levels = _split_options(kv["levels"]) if kv.get("levels") else list(DEFAULT_SCORE_LEVELS)
        spec: dict[str, Any] = {
            "task": "score",
            "question_id": "score",
            "question": question,
            "criteria": normalize_criteria("score", levels),
            "audio_roles": roles,
        }
        if kv.get("score_values"):
            spec["score_values"] = _parse_numbers(kv["score_values"])
        elif len(levels) == len(DEFAULT_SCORE_VALUES):
            spec["score_values"] = list(DEFAULT_SCORE_VALUES)
        return spec
    return _noul(question, None, roles)


def _parse_natural_prompt(text: str, num_audios: int) -> dict[str, Any]:
    roles = default_roles(num_audios)
    lower = text.lower()
    if re.search(
        r"(1\s*[-~到至]\s*5|打几分|几分|打分|评分|听感|音质|语音质量|清晰度|流畅度|发音准确|mos\b|rate\s+the|score\s+the|quality)",
        lower,
    ):
        return {
            "task": "score",
            "question_id": "score",
            "question": text,
            "criteria": list(DEFAULT_SCORE_LEVELS),
            "score_values": list(DEFAULT_SCORE_VALUES),
            "audio_roles": roles,
        }

    m_zh = re.search(
        r"(?:属于|是|为|选出|分辨)\s*([^？?。\n]{2,120}?)(?:[,，]?\s*还是\s*|\s*或者\s*)([^？?。\n]{1,40})",
        text,
    )
    if m_zh:
        options = _split_options(m_zh.group(1))
        right = re.sub(r"[？?。！!]+$", "", m_zh.group(2)).strip()
        if right:
            options.append(right)
        options = list(dict.fromkeys([x for x in options if x]))
        if 2 <= len(options) <= 64:
            return _choice(text, options, roles)

    m_bracket = re.search(r"\[([^\]]{3,300})\]", text)
    if m_bracket:
        options = _split_options(m_bracket.group(1))
        if 2 <= len(options) <= 64:
            return _choice(text, options, roles)

    m_en = re.search(
        r"(?:between|among|is (?:this|it|the sound)|which of)\s+([^?.\n]{3,160}?),?\s+or\s+([^?.\n]{1,40})",
        text,
        re.I,
    )
    if m_en:
        options = _split_options(m_en.group(1)) + [re.sub(r"[?.!]+$", "", m_en.group(2)).strip()]
        options = list(dict.fromkeys([x for x in options if x]))
        if 2 <= len(options) <= 64:
            return _choice(text, options, roles)

    same_speaker = num_audios == 2 and re.search(r"(同一|相同|一个人|same speaker|same person)", lower)
    return _noul(text, SAME_SPEAKER_CRITERIA if same_speaker else None, roles)


def parse_chat_prompt(text: str, num_audios: int) -> dict[str, Any]:
    """Parse a JSON, structured-line, or natural-language prompt into one Jev decision spec."""
    stripped = (text or "").strip()
    if not stripped:
        if num_audios == 2:
            return {
                "task": "noul",
                "question_id": "same_speaker",
                "question": "Are audio_0 and audio_1 spoken by the same person?",
                "criteria": dict(SAME_SPEAKER_CRITERIA),
                "audio_roles": default_roles(2),
            }
        return {
            "task": "choice",
            "question_id": "sound_type",
            "question": "What is the main sound category in audio_0?",
            "criteria": {
                # These strings enter the model prompt; keep them as validated on hardware.
                "speech": "人声说话",
                "music": "音乐",
                "animal": "动物声音",
                "noise": "环境或机械噪声",
            },
            "audio_roles": default_roles(num_audios),
        }
    spec = _parse_json_prompt(stripped, num_audios)
    if spec is not None:
        return spec
    lines = [line.strip() for line in stripped.splitlines() if line.strip()]
    spec = _parse_structured_prompt(lines, stripped, num_audios)
    if spec is not None:
        return spec
    return _parse_natural_prompt(stripped, num_audios)


def _bar(prob: float, width: int = 16) -> str:
    filled = int(round(max(0.0, min(1.0, prob)) * width))
    return "█" * filled + "░" * (width - filled)


def _row(cells: list[str], bold: bool) -> str:
    return "| " + " | ".join(f"**{c}**" if bold and c else c for c in cells) + " |"


def format_chat_markdown(
    spec: dict[str, Any],
    answer: dict[str, Any],
    durations: list[float],
    latency_ms: float,
    input_tokens: int,
) -> str:
    task = spec["task"]
    dur = " / ".join(f"audio_{i}: {d:.2f}s" for i, d in enumerate(durations))
    meta = f"- **输入音频 Audio**：{dur} ｜ **前向耗时 Forward**：`{latency_ms:.1f} ms` ｜ **输入 Token**：`{input_tokens}`"
    lines: list[str] = []

    if task == "choice":
        winner = answer["choice"]
        probs = answer["probabilities"]
        lines += [
            "### 音频决策结果 · Choice",
            "",
            f"- **结论 Decision**：`{winner}`（{probs.get(winner, 0.0) * 100:.2f}%）",
            meta,
            "",
            "| 候选项 Option | 分布 Distribution | 概率 Probability |",
            "| :--- | :--- | ---: |",
        ]
        for opt, p in sorted(probs.items(), key=lambda kv: kv[1], reverse=True):
            lines.append(_row([opt, f"`{_bar(p)}`", f"{p * 100:.2f}%"], opt == winner))
    elif task == "noul":
        p_true = float(answer["noul"])
        verdict = "成立 True" if p_true >= 0.5 else "不成立 False"
        lines += [
            "### 音频决策结果 · Noul",
            "",
            f"- **结论 Decision**：**{verdict}**（P(true) = {p_true * 100:.2f}%）",
            meta,
            "",
            "| 判断项 Outcome | 分布 Distribution | 概率 Probability |",
            "| :--- | :--- | ---: |",
        ]
        for label, p in (("命题成立 True", p_true), ("命题不成立 False", 1.0 - p_true)):
            lines.append(_row([label, f"`{_bar(p)}`", f"{p * 100:.2f}%"], p >= 0.5))
    else:
        raw_score = float(answer["score"])
        mapped = answer.get("mapped_score")
        values = list((answer.get("score_mapping") or {}).get("values", {}).values())
        if mapped is not None and values:
            score_text = f"**{mapped:.2f}**（{min(values):g}–{max(values):g}；期望等级 expected level `{raw_score:.2f}`）"
        else:
            score_text = f"**{raw_score:.2f}**（期望等级 expected level，0–{len(answer.get('legend', {})) - 1}）"
        lines += [
            "### 音频决策结果 · Score",
            "",
            f"- **评分 Score**：{score_text}",
            meta,
            "",
            "| 等级 Level | 说明 Label | 分布 Distribution | 概率 Probability |",
            "| :---: | :--- | :--- | ---: |",
        ]
        probs = answer.get("probabilities", {})
        peak = max(probs, key=lambda k: probs[k]) if probs else ""
        for k, label in answer.get("legend", {}).items():
            p = float(probs.get(k, 0.0))
            lines.append(_row([k, label, f"`{_bar(p)}`", f"{p * 100:.2f}%"], k == peak))
    return "\n".join(lines)


def build_chat_body(model_name: str, content: str, usage: dict[str, int], stream: bool) -> dict[str, Any]:
    """Return an OpenAI chat.completion (sync) or chat.completion.chunk (stream) body.

    Returning a chunk body when stream=True lets unmodified gpuworks_serve.py
    emit a valid OpenAI SSE frame with choices[0].delta.content.
    """
    base = {
        "id": f"chatcmpl-{uuid.uuid4().hex[:12]}",
        "created": int(time.time()),
        "model": model_name,
        "usage": usage,
    }
    if stream:
        return {
            **base,
            "object": "chat.completion.chunk",
            "choices": [{"index": 0, "delta": {"role": "assistant", "content": content}, "finish_reason": "stop"}],
        }
    return {
        **base,
        "object": "chat.completion",
        "choices": [{"index": 0, "message": {"role": "assistant", "content": content}, "finish_reason": "stop"}],
    }


def _parse_user_message(msg: dict[str, Any]) -> tuple[str, list[bytes]]:
    content = msg.get("content")
    texts: list[str] = []
    audios: list[bytes] = []
    if isinstance(content, str):
        texts.append(content)
    elif isinstance(content, list):
        for part in content:
            if not isinstance(part, dict):
                continue
            ptype = part.get("type")
            if ptype == "text" and isinstance(part.get("text"), str):
                texts.append(part["text"])
            elif ptype in ("input_audio", "audio_url") and not isinstance(part.get(ptype), dict):
                raise RequestError(f"{ptype} must be an object")
            elif ptype == "input_audio":
                data = part["input_audio"].get("data")
                audios.append(decode_base64(data, f"input_audio[{len(audios)}].data"))
            elif ptype == "audio_url":
                url = part["audio_url"].get("url")
                if isinstance(url, str) and not DATA_URL_RE.match(url.strip()):
                    raise RequestError("audio_url must be a base64 data:audio/... URL; remote URLs are not fetched")
                audios.append(decode_audio_data_url(url, f"audio_url[{len(audios)}].url"))
    return "\n".join(texts).strip(), audios


def extract_chat_audios_and_text(messages: list[Any]) -> tuple[str, list[bytes]]:
    """Return the latest user text and audio; reuse the most recent earlier audio when the turn has none."""
    user_messages = [m for m in messages if isinstance(m, dict) and m.get("role") == "user"]
    if not user_messages:
        raise RequestError("messages must contain at least one user message")
    text, audios = _parse_user_message(user_messages[-1])
    if not audios:
        for prev in reversed(user_messages[:-1]):
            _, prev_audios = _parse_user_message(prev)
            if prev_audios:
                return text, prev_audios
    return text, audios
