"""GPUWorks callable adapter for Qwen-Audio-3.1-Jev and Qwen-Audio-3.1-Jev-Tiny.

Exposes two operations on one resident GPU model:
- `systemone.decide` (/v1/systemone): System One decision protocol with 1-2
  base64 WAV data URLs in `audios`.
- `openai.chat` (/v1/chat/completions): Playground Chat wrapper accepting 1-2
  uploaded WAV attachments (`input_audio` / `audio_url`) plus a natural-language,
  structured-line, or JSON Choice/Noul/Score question (qwen_audio_jev_chat.py).

Request validation and WAV decoding live in qwen_audio_jev_request.py.
"""

from __future__ import annotations

import hashlib
import importlib.util
import json
import math
import re
import sys
import threading
import time
import types
from pathlib import Path
from typing import Any

from qwen_audio_jev_chat import (
    NO_AUDIO_GUIDE,
    build_chat_body,
    extract_chat_audios_and_text,
    format_chat_markdown,
    parse_chat_prompt,
)
from qwen_audio_jev_request import (
    MAX_AUDIOS,
    SAMPLE_RATE,
    RequestError,
    decode_audio_bytes,
    decode_audio_data_url,
    normalize_criteria,
    validate_audio_roles,
    validate_score_values,
)


MODEL_PROTO_NAME = "qwen-audio-jev"
SYSTEM_PROMPT = "You are an audio decision model. Base each answer on the supplied audio."
DECISION_TOKEN = "<decide>"
N_FFT = 400
HOP_LENGTH = 160
# Every question is one full forward pass under the model lock.
MAX_QUESTIONS = 16

CHECKPOINT_MODULES = ("configuration_jev", "audio_jev", "modeling_jev")


def compact_json(value: Any) -> str:
    return json.dumps(value, ensure_ascii=False, separators=(",", ":"), allow_nan=False)


def verify_checkpoint_module_hashes(model_dir: Path, expected_hashes: Any) -> dict[str, bytes]:
    """Verify SHA-256 of checkpoint Python modules before importing any of them."""
    if not isinstance(expected_hashes, dict):
        raise ValueError("adapter config module_sha256 must map checkpoint Python files to 64-hex SHA-256 digests")
    sources: dict[str, bytes] = {}
    for mod in CHECKPOINT_MODULES:
        filename = f"{mod}.py"
        expected = str(expected_hashes.get(filename, "")).strip().lower()
        if not re.fullmatch(r"[0-9a-f]{64}", expected):
            raise ValueError(f"adapter config module_sha256[{filename!r}] must be a 64-hex SHA-256 digest")
        path = model_dir / filename
        if not path.is_file():
            raise FileNotFoundError(f"Checkpoint is missing {filename} at {path}")
        raw = path.read_bytes()
        actual = hashlib.sha256(raw).hexdigest()
        if actual != expected:
            raise RuntimeError(
                f"{filename} has SHA-256 {actual}, the template pins {expected}; refusing to run it"
            )
        sources[mod] = raw
    return sources


def load_jev_modules(model_dir: Path, expected_hashes: Any):
    """Import configuration_jev, audio_jev, modeling_jev from the checkpoint after SHA-256 verification."""
    sources = verify_checkpoint_module_hashes(model_dir, expected_hashes)
    pkg_name = "_gpuworks_qwen_audio_jev_ckpt"
    if pkg_name not in sys.modules:
        pkg = types.ModuleType(pkg_name)
        pkg.__path__ = [str(model_dir)]
        sys.modules[pkg_name] = pkg
    loaded = {}
    for mod in CHECKPOINT_MODULES:
        full = f"{pkg_name}.{mod}"
        if full in sys.modules:
            loaded[mod] = sys.modules[full]
            continue
        path = model_dir / f"{mod}.py"
        spec = importlib.util.spec_from_file_location(full, str(path))
        if spec is None or spec.loader is None:
            raise RuntimeError(f"Could not create module spec for {path}")
        module = importlib.util.module_from_spec(spec)
        sys.modules[full] = module
        code = compile(sources[mod], str(path), "exec")
        exec(code, module.__dict__)
        loaded[mod] = module
    return loaded["configuration_jev"].JevConfig, loaded["modeling_jev"].JevForAudioDecision


class QwenAudioJevAdapter:
    def __init__(self, model: str, config: dict[str, Any]):
        import numpy as np
        import torch
        from transformers import AutoTokenizer

        self.model_dir = Path(model).expanduser().resolve()
        self.device = torch.device(config.get("device", "cuda:0" if torch.cuda.is_available() else "cpu"))
        dtype_name = str(config.get("dtype", "bfloat16"))
        self.dtype = getattr(torch, dtype_name)
        self.max_length = int(config.get("max_length", 4096))
        self.lock = threading.Lock()

        cfg_json = json.loads((self.model_dir / "config.json").read_text(encoding="utf-8"))
        self.variant = "qwen-audio-3.1-jev-tiny" if cfg_json.get("variant") == "tiny" else "qwen-audio-3.1-jev"
        audio_cfg = cfg_json.get("audio_config") or {}
        tiny = cfg_json.get("variant") == "tiny"
        self.audio_downsample = 4 * int(audio_cfg.get("adaptor_downsample_rate", 4 if tiny else 2))
        self.window_size = int(audio_cfg.get("window_size", 6000))

        mel_path = self.model_dir / "mel_filters.npz"
        if not mel_path.is_file():
            raise FileNotFoundError(f"Checkpoint missing mel_filters.npz: {mel_path}")
        mel_npz = np.load(str(mel_path))
        self.mel_filters = torch.from_numpy(mel_npz["mel_128"]).to(dtype=torch.float32)
        self.hann_window = torch.hann_window(N_FFT, dtype=torch.float32)

        self.tokenizer = AutoTokenizer.from_pretrained(str(self.model_dir), local_files_only=True)
        encoded = self.tokenizer(DECISION_TOKEN, add_special_tokens=False)["input_ids"]
        marker = self.tokenizer.get_vocab().get(DECISION_TOKEN)
        if marker is None or encoded != [marker] or marker == self.tokenizer.unk_token_id:
            raise ValueError(f"Tokenizer does not encode {DECISION_TOKEN} as a single trained token")
        self.decision_token_id = int(marker)

        _cfg_cls, model_cls = load_jev_modules(self.model_dir, config.get("module_sha256"))
        t0 = time.monotonic()
        print(f"qwen-audio-jev: loading {self.variant} from {self.model_dir} onto {self.device} ({dtype_name})...", flush=True)
        loaded_model = model_cls.from_pretrained(
            str(self.model_dir),
            dtype=self.dtype,
            local_files_only=True,
            attn_implementation="sdpa",
        )
        loaded_model = loaded_model.to(device=self.device, dtype=self.dtype)
        loaded_model.eval().requires_grad_(False)
        self.model = loaded_model
        print(f"qwen-audio-jev: loaded in {time.monotonic() - t0:.2f}s", flush=True)

        warmup_wave = torch.zeros(SAMPLE_RATE, dtype=torch.float32)
        self._run_single_decision(
            task="noul",
            question_id="warmup",
            question="Is anyone speaking in audio_0?",
            criteria=normalize_criteria("noul", None),
            waveforms=[warmup_wave],
            audio_roles=["input"],
        )
        print("qwen-audio-jev: warmup complete, ready to serve", flush=True)

    def _log_mel_spectrogram(self, waveform: Any) -> Any:
        import torch

        audio = waveform.to(dtype=torch.float32).unsqueeze(0)
        stft = torch.stft(audio, N_FFT, HOP_LENGTH, window=self.hann_window, return_complex=True)
        magnitudes = stft[..., :-1].abs() ** 2
        mel_spec = self.mel_filters @ magnitudes
        log_spec = torch.clamp(mel_spec, min=1e-10).log10()
        log_spec = torch.maximum(log_spec, log_spec.view(1, -1).max(dim=-1)[0][:, None, None] - 8.0)
        log_spec = (log_spec + 4.0) / 4.0
        return log_spec[0].transpose(0, 1).contiguous()

    def _audio_token_count(self, frames: int) -> int:
        rate = self.audio_downsample
        windows, tail = divmod(frames, self.window_size)
        return windows * ((self.window_size + rate - 1) // rate) + (tail + rate - 1) // rate

    def _run_single_decision(
        self,
        *,
        task: str,
        question_id: str,
        question: str,
        criteria: Any,
        waveforms: list[Any],
        audio_roles: list[str],
        score_values: list[float] | None = None,
    ) -> tuple[dict[str, Any], int, float]:
        import torch

        # The checkpoint was trained with the audio roles as its whole state;
        # a request's free-form `state` is not forwarded (see the model README).
        state = [{"id": f"audio_{i}", "role": audio_roles[i]} for i in range(len(waveforms))]
        question_data = {"type": task, "instructions": question, "criteria": criteria}
        req_obj = {"state": {"audio": state}, "model": MODEL_PROTO_NAME, "questions": {question_id: question_data}}
        req_text = compact_json(req_obj)
        if DECISION_TOKEN in req_text:
            raise RequestError("Question or criteria must not contain reserved decision token")

        system_content = SYSTEM_PROMPT + "\n\n" + req_text
        encode = self.tokenizer.encode
        input_ids = encode(f"<|im_start|>system\n{system_content}<|im_end|>\n")
        input_ids.extend(encode("<|im_start|>user\n"))

        speech: list[Any] = []
        starts: list[int] = []
        counts: list[int] = []
        with torch.no_grad():
            for wave in waveforms:
                input_ids.extend(encode("<|audio_start|>"))
                feats = self._log_mel_spectrogram(wave)
                if not torch.isfinite(feats).all():
                    raise RequestError("Audio produced non-finite mel features")
                frames = min(int(wave.numel() // HOP_LENGTH), int(feats.shape[0]))
                feats = feats[:frames]
                count = self._audio_token_count(frames)
                starts.append(len(input_ids))
                counts.append(count)
                input_ids.extend([0] * count)
                speech.append(feats)
                input_ids.extend(encode("<|audio_end|>"))
            input_ids.extend(encode(DECISION_TOKEN))

        if len(input_ids) > self.max_length:
            raise RequestError(
                f"Input sequence length {len(input_ids)} exceeds max_length {self.max_length}",
                "context_length_exceeded",
            )
        if input_ids[-1] != self.decision_token_id:
            raise RuntimeError("Failed to place decision token at sequence tail")

        ids_tensor = torch.tensor([input_ids], dtype=torch.long, device=self.device)
        decision_pos = len(input_ids) - 1

        with self.lock:
            if self.device.type == "cuda":
                torch.cuda.synchronize(self.device)
            t0 = time.perf_counter()
            with torch.inference_mode():
                output = self.model(
                    input_ids=ids_tensor,
                    speech=speech,
                    feature_beg=starts,
                    fake_token_len=counts,
                    decision_position=decision_pos,
                )
            if self.device.type == "cuda":
                torch.cuda.synchronize(self.device)
            latency_ms = (time.perf_counter() - t0) * 1000.0

        if task == "noul":
            prob = float(output.noul_logits[0].float().sigmoid().item())
            return noul_answer(prob), len(input_ids), latency_ms
        if task == "choice":
            probs = output.choice_logits[0, : len(criteria)].float().softmax(-1).tolist()
            return choice_answer(list(criteria.keys()), probs), len(input_ids), latency_ms
        probs = output.score_logits[0, : len(criteria)].float().softmax(-1).tolist()
        return score_answer(list(criteria), probs, score_values), len(input_ids), latency_ms

    def _decode_waveforms(self, raws: list[bytes]) -> tuple[list[Any], list[float]]:
        if not 1 <= len(raws) <= MAX_AUDIOS:
            raise RequestError(f"Qwen-Audio-Jev accepts 1 or {MAX_AUDIOS} audio clips per request, got {len(raws)}")
        import torch

        decoded = [decode_audio_bytes(raw) for raw in raws]
        return [torch.from_numpy(wave) for wave, _ in decoded], [duration for _, duration in decoded]

    def _handle_systemone(self, payload: dict[str, Any]) -> dict[str, Any]:
        questions = payload.get("questions")
        if not isinstance(questions, dict) or not questions:
            raise RequestError("questions must be a non-empty object")
        if len(questions) > MAX_QUESTIONS:
            raise RequestError(f"too many questions ({len(questions)} > {MAX_QUESTIONS})")
        raw_audios = payload.get("audios")
        if raw_audios is None and isinstance(payload.get("state"), dict):
            # The Playground decision form sends only state and questions: a
            # JSON state carries the clips there. The rest of state is not used.
            raw_audios = payload["state"].get("audios")
        if isinstance(raw_audios, str):
            raw_audios = [raw_audios]
        if not isinstance(raw_audios, list) or not 1 <= len(raw_audios) <= MAX_AUDIOS:
            raise RequestError(f"Provide 1 or {MAX_AUDIOS} base64 data:audio/wav URLs in 'audios' (or 'state.audios')")

        # Validate every question before any audio is decoded or the model runs.
        plan = []
        for qid, q in questions.items():
            if not isinstance(q, dict):
                raise RequestError(f"questions.{qid} must be an object")
            task = str(q.get("type") or "").strip().lower()
            question = str(q.get("instructions") or "").strip()
            if not question:
                raise RequestError(f"questions.{qid}.instructions is required")
            criteria = normalize_criteria(task, q.get("criteria"))
            score_values = validate_score_values(
                q.get("score_values"), criteria if task == "score" else None, f"questions.{qid}.score_values"
            )
            plan.append((str(qid), task, question, criteria, score_values))
        audio_roles = validate_audio_roles(payload.get("audio_roles"), len(raw_audios), "audio_roles")
        waveforms, _ = self._decode_waveforms(
            [decode_audio_data_url(item, f"audios[{i}]") for i, item in enumerate(raw_audios)]
        )

        answers: dict[str, Any] = {}
        total_input_tokens = 0
        for qid, task, question, criteria, score_values in plan:
            ans, tokens, _ = self._run_single_decision(
                task=task,
                question_id=qid,
                question=question,
                criteria=criteria,
                waveforms=waveforms,
                audio_roles=audio_roles,
                score_values=score_values,
            )
            answers[qid] = ans
            total_input_tokens += tokens

        return {
            "content_type": "application/json",
            "body": {
                "model": payload.get("model") or self.variant,
                "answers": answers,
                "usage": {"input_tokens": total_input_tokens, "output_tokens": len(answers)},
            },
        }

    def _handle_chat(self, payload: dict[str, Any]) -> dict[str, Any]:
        messages = payload.get("messages")
        if not isinstance(messages, list) or not messages:
            raise RequestError("messages must be a non-empty list")
        text, raw_audios = extract_chat_audios_and_text(messages)
        model_name = payload.get("model") or self.variant
        stream = bool(payload.get("stream"))

        if not raw_audios:
            usage = {"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}
            return {"content_type": "application/json", "body": build_chat_body(model_name, NO_AUDIO_GUIDE, usage, stream)}

        spec = parse_chat_prompt(text, len(raw_audios))
        criteria = spec["criteria"]
        score_values = validate_score_values(
            spec.get("score_values"), criteria if spec["task"] == "score" else None, "score_values"
        )
        audio_roles = validate_audio_roles(spec["audio_roles"], len(raw_audios), "audio_roles")
        waveforms, durations = self._decode_waveforms(raw_audios)
        answer, input_tokens, latency_ms = self._run_single_decision(
            task=spec["task"],
            question_id=spec["question_id"],
            question=spec["question"],
            criteria=criteria,
            waveforms=waveforms,
            audio_roles=audio_roles,
            score_values=score_values,
        )
        md = format_chat_markdown(spec, answer, durations, latency_ms, input_tokens)
        usage = {"prompt_tokens": input_tokens, "completion_tokens": 1, "total_tokens": input_tokens + 1}
        return {"content_type": "application/json", "body": build_chat_body(model_name, md, usage, stream)}

    def invoke(self, operation: str, payload: dict[str, Any], _files: dict[str, Any]) -> dict[str, Any]:
        if operation == "systemone.decide":
            return self._handle_systemone(payload)
        if operation == "openai.chat":
            return self._handle_chat(payload)
        raise RequestError(f"Qwen-Audio-Jev adapter does not implement {operation}")


def noul_answer(prob: float) -> dict[str, Any]:
    return {
        "type": "noul",
        "noul": prob,
        "decision": "true" if prob >= 0.5 else "false",
        "confidence": max(prob, 1.0 - prob),
    }


def choice_answer(names: list[str], probs: list[float]) -> dict[str, Any]:
    best = max(range(len(probs)), key=probs.__getitem__)
    return {
        "type": "choice",
        "choice": names[best],
        "decision": names[best],
        "confidence": float(probs[best]),
        "probabilities": {name: float(p) for name, p in zip(names, probs)},
    }


def score_answer(levels: list[str], probs: list[float], score_values: list[float] | None) -> dict[str, Any]:
    answer: dict[str, Any] = {
        "type": "score",
        "score": float(sum(i * p for i, p in enumerate(probs))),
        "legend": {str(i): label for i, label in enumerate(levels)},
        "probabilities": {str(i): float(p) for i, p in enumerate(probs)},
        "confidence": float(max(probs)),
    }
    if score_values is not None:
        mapped = sum(v * float(p) for v, p in zip(score_values, probs))
        if not math.isfinite(mapped):
            raise RequestError("score_values produced non-finite mapped_score")
        answer["mapped_score"] = float(mapped)
        answer["score_mapping"] = {
            "values": {str(i): v for i, v in enumerate(score_values)},
            "formula": "mapped_score = sum(probabilities[i] * values[i])",
        }
    return answer


def create(model: str, config: dict[str, Any]) -> QwenAudioJevAdapter:
    return QwenAudioJevAdapter(model, config)
