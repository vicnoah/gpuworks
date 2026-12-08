#!/usr/bin/env python3
"""Unit tests for the Qwen-Audio-Jev adapter without a GPU or a checkpoint.

Request validation, prompt parsing and the HTTP error paths need only the
standard library. WAV decoding and resampling need numpy; the endpoint cases
that hand tensors to the model need torch. Those cases skip without them, and
fail under GPUWORKS_TEST_STRICT=1. Here only the model forward pass is replaced,
by a stub that checks the decoded tensors it receives; the prompt and tensors
the forward pass gets are checked in qwen_audio_jev_prompt_test.py.
"""

import base64
import hashlib
import importlib.util
import io
import json
import math
import os
import pathlib
import struct
import sys
import tarfile
import tempfile
import threading
import unittest
import urllib.error
import urllib.request
from http.server import ThreadingHTTPServer

HERE = pathlib.Path(__file__).parent
ROOT = HERE.parents[1]
STRICT = os.environ.get("GPUWORKS_TEST_STRICT") == "1"
RUNTIME_SOURCES = (
    "gpuworks_serve.py",
    "qwen_audio_jev_adapter.py",
    "qwen_audio_jev_chat.py",
    "qwen_audio_jev_request.py",
)


def load(name: str):
    # The runtime imports its sibling modules by name (the bundle directory is
    # on sys.path), so the tests do too: RequestError must be one class.
    if str(HERE) not in sys.path:
        sys.path.insert(0, str(HERE))
    return importlib.import_module(name)


def have(module: str) -> bool:
    if importlib.util.find_spec(module) is not None:
        return True
    if STRICT:
        raise AssertionError(f"GPUWORKS_TEST_STRICT=1 but {module} is not installed")
    return False


def wav(data: bytes, *, tag: int, bits: int, rate: int = 16000, channels: int = 1, data_size=None, extensible=False) -> bytes:
    block = channels * bits // 8
    if extensible:
        fmt_body = struct.pack("<HHIIHH", 0xFFFE, channels, rate, rate * block, block, bits)
        fmt_body += struct.pack("<HHI", 22, bits, 0) + struct.pack("<H", tag) + b"\x00" * 14
    else:
        fmt_body = struct.pack("<HHIIHH", tag, channels, rate, rate * block, block, bits)
    fmt_chunk = b"fmt " + struct.pack("<I", len(fmt_body)) + fmt_body
    data_chunk = b"data" + struct.pack("<I", len(data) if data_size is None else data_size) + data
    body = b"WAVE" + fmt_chunk + data_chunk
    return b"RIFF" + struct.pack("<I", len(body)) + body


def pcm16(samples, rate=16000, channels=1) -> bytes:
    return wav(struct.pack(f"<{len(samples)}h", *samples), tag=1, bits=16, rate=rate, channels=channels)


def data_url(raw: bytes) -> str:
    return "data:audio/wav;base64," + base64.b64encode(raw).decode()


class RequestValidationTest(unittest.TestCase):
    def setUp(self):
        self.req = load("qwen_audio_jev_request")

    def test_parse_wav_rejects_malformed_files(self):
        good = pcm16([0, 1, 2, 3])
        cases = {
            "not RIFF": b"RIFX" + good[4:],
            "not WAVE": good[:8] + b"AVI " + good[12:],
            "too short": b"RIFF",
            "missing data": good[:36],
            "missing fmt": good[:12] + good[36:],
            "truncated fmt": good[:12] + b"fmt " + struct.pack("<I", 16) + b"\x01\x00",
            "zero channels": wav(b"\x00\x00", tag=1, bits=16, channels=0),
            "1 Hz": wav(b"\x00\x00", tag=1, bits=16, rate=1),
            "384 kHz": wav(b"\x00\x00", tag=1, bits=16, rate=384000),
            "short extensible": good[:12] + b"fmt " + struct.pack("<I", 16)
            + struct.pack("<HHIIHH", 0xFFFE, 1, 16000, 32000, 2, 16) + good[36:],
        }
        for name, raw in cases.items():
            with self.subTest(name), self.assertRaises(ValueError):
                self.req.parse_wav(raw)

    def test_parse_wav_reads_extensible_and_tolerates_streaming_data_size(self):
        info = self.req.parse_wav(wav(b"\x01\x00\x02\x00", tag=3, bits=32, extensible=True))
        self.assertEqual(info.format_tag, 3)
        streamed = self.req.parse_wav(wav(b"\x01\x00\x02\x00", tag=1, bits=16, data_size=0xFFFFFFFF))
        self.assertEqual(streamed.data, b"\x01\x00\x02\x00")

    def test_decode_base64_and_data_urls_reject_bad_input(self):
        self.assertEqual(self.req.decode_audio_data_url(data_url(b"abc"), "audios[0]"), b"abc")
        wrapped = base64.b64encode(bytes(range(256)) * 2).decode()
        wrapped = "\r\n".join(wrapped[i : i + 76] for i in range(0, len(wrapped), 76))
        self.assertEqual(self.req.decode_base64(wrapped, "input_audio"), bytes(range(256)) * 2)
        for bad in (None, "", "data:image/png;base64,AAAA", "https://example.com/a.wav", "data:audio/wav;base64,!!"):
            with self.subTest(bad), self.assertRaises(self.req.RequestError) as ctx:
                self.req.decode_audio_data_url(bad, "audios[0]")
            self.assertEqual(ctx.exception.http_status, 400)
            self.assertIn("audios[0]", str(ctx.exception))

    def test_normalize_criteria_rejections(self):
        bad = [
            ("choice", ["only-one"]),
            ("choice", ["a", "a"]),
            ("choice", {"a": "x", " a": "y"}),
            ("choice", ["x"] * 65),
            ("choice", "a,b"),
            ("choice", {"a": "x", "b": 3}),
            ("choice", {"a": "x", "b": " "}),
            ("noul", {"maybe": 1}),
            ("noul", {"true": None, "false": ""}),
            ("noul", {"true": "T", "false": "F", "extra": "x"}),
            ("noul", [True, 1]),
            ("score", ["low", 2]),
            ("score", ["low"]),
            ("score", ["a", "a", "b"]),
            ("score", [str(i) for i in range(11)]),
            ("rank", ["a", "b"]),
            ("", None),
        ]
        for task, criteria in bad:
            with self.subTest(task=task, criteria=criteria), self.assertRaises(self.req.RequestError):
                self.req.normalize_criteria(task, criteria)
        self.assertEqual(self.req.normalize_criteria("noul", {"yes": "Y", "no": "N"}), {"true": "Y", "false": "N"})
        self.assertEqual(self.req.normalize_criteria("choice", {" a ": None, "b": " B "}), {"a": None, "b": "B"})

    def test_validate_score_values(self):
        levels = ["bad", "ok", "good"]
        self.assertIsNone(self.req.validate_score_values(None, levels, "sv"))
        self.assertEqual(self.req.validate_score_values([1, 2.5, 4], levels, "sv"), [1.0, 2.5, 4.0])
        for bad in ("abc", ["x", 1, 2], [1, 2], [1, 2, 3, 4], [True, 2, 3], [1, 2, math.inf], {"0": 1},
                    [5, 3, 1], [1, 1, 2]):
            with self.subTest(bad), self.assertRaises(self.req.RequestError):
                self.req.validate_score_values(bad, levels, "sv")
        with self.assertRaises(self.req.RequestError):
            self.req.validate_score_values([1, 2], None, "sv")

    def test_validate_audio_roles(self):
        self.assertEqual(self.req.validate_audio_roles(None, 2, "r"), ["reference", "comparison"])
        self.assertEqual(self.req.validate_audio_roles(None, 1, "r"), ["input"])
        self.assertEqual(
            self.req.validate_audio_roles([" input ", "comparison"], 2, "r"), ["input", "comparison"]
        )
        # Upstream trained only these three roles; anything else is out of distribution.
        for bad in (["input"], "input", ["input", ""], ["input", 1], ["speaker", "noise"]):
            with self.subTest(bad), self.assertRaises(self.req.RequestError):
                self.req.validate_audio_roles(bad, 2, "r")


@unittest.skipUnless(have("numpy"), "numpy is not installed")
class WavSamplesTest(unittest.TestCase):
    def setUp(self):
        self.req = load("qwen_audio_jev_request")

    def samples(self, raw):
        return self.req.wav_samples(self.req.parse_wav(raw)).tolist()

    def test_every_supported_encoding(self):
        expect = [0.0, 0.5, -0.5]
        cases = {
            "pcm8": wav(bytes([128, 192, 64]), tag=1, bits=8),
            "pcm16": pcm16([0, 16384, -16384]),
            "pcm24": wav(b"".join(v.to_bytes(3, "little", signed=True) for v in (0, 1 << 22, -(1 << 22))), tag=1, bits=24),
            "pcm32": wav(struct.pack("<3i", 0, 1 << 30, -(1 << 30)), tag=1, bits=32),
            "float32": wav(struct.pack("<3f", *expect), tag=3, bits=32),
            "float64": wav(struct.pack("<3d", *expect), tag=3, bits=64),
            "extensible pcm16": wav(struct.pack("<3h", 0, 16384, -16384), tag=1, bits=16, extensible=True),
        }
        for name, raw in cases.items():
            with self.subTest(name):
                for got, want in zip(self.samples(raw), expect, strict=True):
                    self.assertAlmostEqual(got, want, places=4)

    def test_stereo_is_mixed_down_and_a_partial_sample_is_dropped(self):
        raw = pcm16([16384, 0, -16384, -16384], channels=2)
        self.assertEqual(self.samples(raw), [0.25, -0.5])
        odd = wav(struct.pack("<2h", 16384, 16384) + b"\x01", tag=1, bits=16)
        self.assertEqual(self.samples(odd), [0.5, 0.5])

    def test_unsupported_encodings(self):
        for raw in (
            wav(b"\x00" * 6, tag=1, bits=12),
            wav(b"\x00" * 4, tag=3, bits=16),
            wav(b"\x00" * 4, tag=6, bits=8),  # A-law
        ):
            with self.assertRaises(ValueError):
                self.samples(raw)


@unittest.skipUnless(have("numpy"), "numpy is not installed")
class DecodeAudioBytesTest(unittest.TestCase):
    def setUp(self):
        self.req = load("qwen_audio_jev_request")

    def test_resamples_to_16k_and_reports_duration(self):
        wave, duration = self.req.decode_audio_bytes(pcm16([1000] * 8000, rate=8000))
        self.assertEqual(tuple(wave.shape), (16000,))
        self.assertAlmostEqual(duration, 1.0)
        self.assertAlmostEqual(float(wave.mean()), 1000 / 32768.0, places=4)
        same, _ = self.req.decode_audio_bytes(pcm16([0] * 1600))
        self.assertEqual(tuple(same.shape), (1600,))

    def test_resampling_removes_content_above_8k_and_keeps_the_passband(self):
        import numpy as np

        def tone(freq, rate, amp=0.5):
            t = np.arange(rate) / rate
            return pcm16((amp * 32767 * np.sin(2 * np.pi * freq * t)).astype(int).tolist(), rate=rate)

        def rms(wave):
            core = np.asarray(wave)[800:-800]  # skip the filter's edge transient
            return float(np.sqrt(np.mean(core ** 2)))

        for rate in (44100, 48000, 96000):
            with self.subTest(rate=rate):
                # Without a low-pass, 12 kHz at 48 kHz folds onto 4 kHz at full level.
                high, _ = self.req.decode_audio_bytes(tone(12000, rate))
                self.assertLess(rms(high), 0.001)
                low, duration = self.req.decode_audio_bytes(tone(1000, rate))
                self.assertEqual(len(low), 16000)
                self.assertAlmostEqual(duration, 1.0)
                self.assertAlmostEqual(rms(low), 0.5 / math.sqrt(2), delta=0.005)
        # A rate with no small ratio to 16 kHz takes the filter-then-interpolate path.
        odd_high, _ = self.req.decode_audio_bytes(tone(12000, 44101))
        self.assertLess(rms(odd_high), 0.001)
        odd_low, _ = self.req.decode_audio_bytes(tone(1000, 44101))
        self.assertAlmostEqual(rms(odd_low), 0.5 / math.sqrt(2), delta=0.01)

    def test_clips_out_of_range_float_samples(self):
        wave, _ = self.req.decode_audio_bytes(wav(struct.pack("<2f", 2.0, -3.0), tag=3, bits=32))
        self.assertEqual(wave.tolist(), [1.0, -1.0])

    def test_rejections_carry_400_and_a_code(self):
        cases = {
            "empty": (b"", "invalid_request"),
            "mp3": (b"ID3\x04" + b"\x00" * 64, "unsupported_audio"),
            "truncated header": (pcm16([0, 0])[:30], "unsupported_audio"),
            "no samples": (wav(b"", tag=1, bits=16), "unsupported_audio"),
            "nan": (wav(struct.pack("<2f", float("nan"), 0.0), tag=3, bits=32), "unsupported_audio"),
            "a-law": (wav(b"\x00" * 4, tag=6, bits=8), "unsupported_audio"),
        }
        for name, (raw, code) in cases.items():
            with self.subTest(name), self.assertRaises(self.req.RequestError) as ctx:
                self.req.decode_audio_bytes(raw)
            self.assertEqual((ctx.exception.http_status, ctx.exception.code), (400, code))


class ChatPromptTest(unittest.TestCase):
    def setUp(self):
        self.chat = load("qwen_audio_jev_chat")
        self.req = load("qwen_audio_jev_request")

    def test_parse_chat_prompt_variants(self):
        c = self.chat.parse_chat_prompt("这段音频里的乐器属于贝斯、吉他、键盘，还是人声？", 1)
        self.assertEqual((c["task"], list(c["criteria"])), ("choice", ["贝斯", "吉他", "键盘", "人声"]))
        n = self.chat.parse_chat_prompt("这两段录音来自同一位说话人吗？", 2)
        self.assertEqual((n["task"], n["audio_roles"]), ("noul", ["reference", "comparison"]))
        self.assertIn("same speaker", n["criteria"]["true"])
        s = self.chat.parse_chat_prompt("请按 1 到 5 分评估这段语音的听感质量", 1)
        self.assertEqual((s["task"], s["score_values"]), ("score", [1, 2, 3, 4, 5]))
        j = self.chat.parse_chat_prompt('```json\n{"task":"choice","question":"What?","criteria":["a","b"]}\n```', 1)
        self.assertEqual((j["task"], list(j["criteria"])), ("choice", ["a", "b"]))
        e = self.chat.parse_chat_prompt("Is this a violin, cello, or flute?", 1)
        self.assertEqual(list(e["criteria"]), ["a violin", "cello", "flute"])
        self.assertEqual(self.chat.parse_chat_prompt("", 2)["question_id"], "same_speaker")
        # The default criteria enter the model prompt: they stay as validated on hardware.
        self.assertEqual(
            self.chat.parse_chat_prompt("", 1)["criteria"],
            {"speech": "人声说话", "music": "音乐", "animal": "动物声音", "noise": "环境或机械噪声"},
        )

    def test_structured_lines(self):
        s = self.chat.parse_chat_prompt("任务: score\n问题: 清晰吗\n等级: 差,中,好\n分值: 0, 50, 100", 1)
        self.assertEqual((s["criteria"], s["score_values"]), (["差", "中", "好"], [0.0, 50.0, 100.0]))
        r = self.chat.parse_chat_prompt("question: same?\naudio_roles: input, input", 2)
        self.assertEqual((r["task"], r["audio_roles"]), ("noul", ["input", "input"]))
        for text in ("问题: 同一人?\n角色: a,b,c", "问题: 同一人?\n角色: speaker, noise", "任务: foo\n问题: x"):
            with self.subTest(text), self.assertRaises(self.req.RequestError) as ctx:
                self.chat.parse_chat_prompt(text, 2)
            self.assertEqual(ctx.exception.http_status, 400)
        with self.assertRaises(self.req.RequestError):
            self.chat.parse_chat_prompt("任务: choice\n选项: 只有一个", 1)
        with self.assertRaises(self.req.RequestError) as ctx:
            self.chat.parse_chat_prompt("任务: score\n分值: a,b", 1)
        self.assertEqual(ctx.exception.http_status, 400)
        with self.assertRaises(self.req.RequestError):
            self.chat.parse_chat_prompt('{"task":"choice","criteria":["a","b"]}', 1)
        with self.assertRaises(self.req.RequestError):
            self.chat.parse_chat_prompt('{"task":"rank","question":"q"}', 1)

    def test_extract_chat_audio_and_text(self):
        clip = pcm16([0] * 4)
        b64 = base64.b64encode(clip).decode()
        msgs = [
            {"role": "user", "content": [{"type": "input_audio", "input_audio": {"data": b64, "format": "wav"}}]},
            {"role": "assistant", "content": "ok"},
            {"role": "user", "content": [{"type": "text", "text": "again?"}]},
        ]
        self.assertEqual(self.chat.extract_chat_audios_and_text(msgs), ("again?", [clip]))
        url_msg = [{"role": "user", "content": [{"type": "audio_url", "audio_url": {"url": data_url(clip)}}]}]
        self.assertEqual(self.chat.extract_chat_audios_and_text(url_msg), ("", [clip]))
        bad = [
            [{"role": "system", "content": "x"}],
            [{"role": "user", "content": [{"type": "input_audio", "input_audio": {"data": "!!"}}]}],
            [{"role": "user", "content": [{"type": "input_audio", "input_audio": {}}]}],
            [{"role": "user", "content": [{"type": "input_audio", "input_audio": "UklGRg=="}]}],
            [{"role": "user", "content": [{"type": "audio_url", "audio_url": "data:audio/wav;base64,UklGRg=="}]}],
            [{"role": "user", "content": [{"type": "audio_url", "audio_url": {"url": "https://example.com/a.wav"}}]}],
            [{"role": "user", "content": [{"type": "audio_url", "audio_url": {"url": "data:audio/wav;base64,!!"}}]}],
        ]
        for messages in bad:
            with self.subTest(messages), self.assertRaises(self.req.RequestError):
                self.chat.extract_chat_audios_and_text(messages)

    def test_score_markdown_uses_the_value_range(self):
        adapter = load("qwen_audio_jev_adapter")
        answer = adapter.score_answer(["a", "b", "c"], [0.0, 0.5, 0.5], [0.0, 50.0, 100.0])
        self.assertEqual(answer["mapped_score"], 75.0)
        self.assertEqual(answer["score"], 1.5)
        md = self.chat.format_chat_markdown({"task": "score"}, answer, [1.0], 1.0, 10)
        self.assertIn("**75.00**（0–100", md)
        self.assertNotIn("/ 5.00", md)
        plain = self.chat.format_chat_markdown({"task": "score"}, adapter.score_answer(["a", "b"], [0.2, 0.8], None), [1.0], 1.0, 10)
        self.assertIn("**0.80**（期望等级 expected level，0–1）", plain)


class ServeHarness:
    """The real adapter routing and decoding behind gpuworks_serve; only the forward pass is a stub."""

    def __init__(self, test: unittest.TestCase):
        self.mod = load("qwen_audio_jev_adapter")
        serve = load("gpuworks_serve")
        self.calls = []
        inst = self.mod.QwenAudioJevAdapter.__new__(self.mod.QwenAudioJevAdapter)
        inst.variant = "qwen-audio-3.1-jev-tiny"
        inst._run_single_decision = self.forward
        self.state = serve.RuntimeState("qwen-audio-3.1-jev-tiny", ["openai.chat", "systemone.decide"], 4, 30)
        self.state.adapter = inst
        self.state.status = "ready"
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), serve.make_handler(self.state, 16 << 20))
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        test.addCleanup(self.close)

    def close(self):
        self.server.shutdown()
        self.server.server_close()
        self.state.close()

    def forward(self, *, task, question_id, question, criteria, waveforms, audio_roles, score_values=None):
        self.calls.append(
            {"task": task, "qid": question_id, "shapes": [tuple(w.shape) for w in waveforms],
             "roles": audio_roles, "score_values": score_values}
        )
        if task == "choice":
            names = list(criteria)
            return self.mod.choice_answer(names, [0.7] + [0.3 / (len(names) - 1)] * (len(names) - 1)), 140, 42.5
        if task == "noul":
            return self.mod.noul_answer(0.95), 150, 38.2
        probs = [0.0] * (len(criteria) - 1) + [1.0]
        return self.mod.score_answer(list(criteria), probs, score_values), 160, 40.0

    def post(self, path: str, body: dict):
        req = urllib.request.Request(
            f"http://127.0.0.1:{self.server.server_address[1]}{path}",
            data=json.dumps(body).encode(),
            headers={"Content-Type": "application/json"},
        )
        try:
            with urllib.request.urlopen(req, timeout=10) as r:
                return r.status, r.read().decode()
        except urllib.error.HTTPError as exc:
            return exc.code, exc.read().decode()


class EndpointRejectionTest(unittest.TestCase):
    """4xx paths that are decided before any audio is decoded (no numpy/torch needed)."""

    def test_systemone_rejections(self):
        h = ServeHarness(self)
        clip = data_url(pcm16([0] * 1600))
        noul = {"type": "noul", "instructions": "Speech?"}
        cases = {
            "empty questions": {"audios": [clip], "questions": {}},
            "too many questions": {"audios": [clip], "questions": {f"q{i}": noul for i in range(17)}},
            "question not object": {"audios": [clip], "questions": {"q": "x"}},
            "no instructions": {"audios": [clip], "questions": {"q": {"type": "noul"}}},
            "unknown type": {"audios": [clip], "questions": {"q": {"type": "rank", "instructions": "x"}}},
            "bad criteria": {"audios": [clip], "questions": {"q": {"type": "choice", "instructions": "x", "criteria": ["a"]}}},
            "score_values text": {"audios": [clip], "questions": {"q": {
                "type": "score", "instructions": "x", "criteria": ["a", "b"], "score_values": "abc"}}},
            "score_values strings": {"audios": [clip], "questions": {"q": {
                "type": "score", "instructions": "x", "criteria": ["a", "b"], "score_values": ["x", "y"]}}},
            "score_values on noul": {"audios": [clip], "questions": {"q": {**noul, "score_values": [1, 2]}}},
            "no audios": {"questions": {"q": noul}},
            "three audios": {"audios": [clip] * 3, "questions": {"q": noul}},
            "audio is not a data url": {"audios": ["https://example.com/a.wav"], "questions": {"q": noul}},
            "bad base64": {"audios": ["data:audio/wav;base64,!!"], "questions": {"q": noul}},
            "bad audio_roles": {"audios": [clip, clip], "audio_roles": ["only-one"], "questions": {"q": noul}},
            "untrained audio_roles": {"audios": [clip, clip], "audio_roles": ["speaker", "noise"], "questions": {"q": noul}},
            "decreasing score_values": {"audios": [clip], "questions": {"q": {
                "type": "score", "instructions": "x", "criteria": ["a", "b"], "score_values": [5, 1]}}},
            "three clips in state.audios": {"state": {"audios": [clip] * 3}, "questions": {"q": noul}},
            "state without audios": {"state": {"task": "x"}, "questions": {"q": noul}},
        }
        for name, body in cases.items():
            with self.subTest(name):
                status, text = h.post("/v1/systemone", {"state": "s", **body})
                self.assertEqual(status, 400, text)
                self.assertEqual(json.loads(text)["error"]["code"], "invalid_request", text)
        self.assertEqual(h.calls, [], "no rejected request may reach the model")

    def test_chat_rejections_and_no_audio_guide(self):
        h = ServeHarness(self)
        b64 = base64.b64encode(pcm16([0] * 1600)).decode()
        part = {"type": "input_audio", "input_audio": {"data": b64, "format": "wav"}}
        cases = {
            "messages not a list": {"messages": "hi"},
            "no user message": {"messages": [{"role": "system", "content": "x"}]},
            "three audios": {"messages": [{"role": "user", "content": [part, part, part]}]},
            "bad score_values": {"messages": [{"role": "user", "content": [
                {"type": "text", "text": "任务: score\n等级: a,b\n分值: 1,2,3"}, part]}]},
            "bad structured value": {"messages": [{"role": "user", "content": [
                {"type": "text", "text": "任务: score\n分值: a,b"}, part]}]},
            "remote audio_url": {"messages": [{"role": "user", "content": [
                {"type": "audio_url", "audio_url": {"url": "https://example.com/a.wav"}}]}]},
            "wrong json roles": {"messages": [{"role": "user", "content": [
                {"type": "text", "text": '{"task":"noul","question":"q","audio_roles":["a","b"]}'}, part]}]},
            "roles line count": {"messages": [{"role": "user", "content": [
                {"type": "text", "text": "问题: 同一人?\n角色: a,b,c"}, part, part]}]},
            "unknown structured task": {"messages": [{"role": "user", "content": [
                {"type": "text", "text": "任务: foo\n问题: x"}, part]}]},
            "input_audio is a string": {"messages": [{"role": "user", "content": [
                {"type": "input_audio", "input_audio": b64}]}]},
        }
        for name, body in cases.items():
            with self.subTest(name):
                status, text = h.post("/v1/chat/completions", body)
                self.assertEqual(status, 400, text)
                self.assertEqual(json.loads(text)["error"]["code"], "invalid_request", text)
        self.assertEqual(h.calls, [])

        status, text = h.post("/v1/chat/completions", {"messages": [{"role": "user", "content": "hello"}]})
        self.assertEqual(status, 200, text)
        body = json.loads(text)
        self.assertEqual(body["object"], "chat.completion")
        self.assertIn("Upload 1–2 WAV", body["choices"][0]["message"]["content"])


@unittest.skipUnless(have("torch") and have("numpy"), "torch/numpy are not installed")
class EndpointDecodeTest(unittest.TestCase):
    """Requests that decode real WAV bytes before reaching the stubbed forward pass."""

    def test_systemone_decodes_audio_and_answers_every_question(self):
        h = ServeHarness(self)
        status, text = h.post("/v1/systemone", {
            "model": "svc",
            "state": "speaker verification",
            "audios": [data_url(pcm16([0] * 1600)), data_url(pcm16([0] * 800, rate=8000))],
            "audio_roles": ["reference", "comparison"],
            "questions": {
                "same": {"type": "noul", "instructions": "Same speaker?"},
                "mos": {"type": "score", "instructions": "Quality?", "criteria": ["bad", "ok", "good"],
                        "score_values": [1, 3, 5]},
            },
        })
        self.assertEqual(status, 200, text)
        body = json.loads(text)
        self.assertEqual(body["model"], "svc")
        self.assertAlmostEqual(body["answers"]["same"]["noul"], 0.95)
        self.assertEqual(body["answers"]["mos"]["mapped_score"], 5.0)
        self.assertEqual(body["usage"], {"input_tokens": 310, "output_tokens": 2})
        self.assertEqual([c["shapes"] for c in h.calls], [[(1600,), (1600,)]] * 2)
        self.assertEqual(h.calls[0]["roles"], ["reference", "comparison"])
        self.assertEqual(h.calls[1]["score_values"], [1.0, 3.0, 5.0])

    def test_systemone_reads_clips_from_a_json_state(self):
        # The Playground decision form sends only state and questions.
        h = ServeHarness(self)
        status, text = h.post("/v1/systemone", {
            "state": {"audios": [data_url(pcm16([0] * 1600))], "note": "ignored"},
            "questions": {"q": {"type": "noul", "instructions": "Speech?"}},
        })
        self.assertEqual(status, 200, text)
        self.assertEqual([c["shapes"] for c in h.calls], [[(1600,)]])

    def test_systemone_rejects_undecodable_audio(self):
        h = ServeHarness(self)
        status, text = h.post("/v1/systemone", {
            "state": "s",
            "audios": ["data:audio/mpeg;base64," + base64.b64encode(b"ID3\x04" + b"\x00" * 64).decode()],
            "questions": {"q": {"type": "noul", "instructions": "x"}},
        })
        self.assertEqual(status, 400, text)
        self.assertEqual(json.loads(text)["error"]["code"], "unsupported_audio")
        self.assertEqual(h.calls, [])

    def test_chat_streams_and_returns_json(self):
        h = ServeHarness(self)
        b64 = base64.b64encode(pcm16([0] * 1600)).decode()
        content = [
            {"type": "text", "text": "这段声音是贝斯、吉他，还是人声？"},
            {"type": "input_audio", "input_audio": {"data": b64, "format": "wav"}},
        ]
        status, sse = h.post("/v1/chat/completions", {"stream": True, "messages": [{"role": "user", "content": content}]})
        self.assertEqual(status, 200, sse)
        self.assertIn("data: [DONE]", sse)
        first = next(line[6:] for line in sse.splitlines() if line.startswith("data: {"))
        chunk = json.loads(first)
        self.assertEqual(chunk["object"], "chat.completion.chunk")
        self.assertIn("`贝斯`", chunk["choices"][0]["delta"]["content"])

        status, text = h.post("/v1/chat/completions", {"messages": [{"role": "user", "content": content}]})
        self.assertEqual(status, 200, text)
        body = json.loads(text)
        self.assertEqual(body["object"], "chat.completion")
        self.assertEqual(body["usage"], {"prompt_tokens": 140, "completion_tokens": 1, "total_tokens": 141})
        self.assertEqual(h.calls[-1]["shapes"], [(1600,)])


class CheckpointAndBundleTest(unittest.TestCase):
    def setUp(self):
        self.mod = load("qwen_audio_jev_adapter")

    def test_catalog_bundles_match_tested_sources(self):
        expected = {name: (HERE / name).read_bytes() for name in RUNTIME_SOURCES}
        for model_id in ("funaudiollm/qwen-audio-3.1-jev-tiny", "funaudiollm/qwen-audio-3.1-jev"):
            model_dir = ROOT / "internal/server/inferencecatalog/seed/catalog/models" / model_id
            bundle_path = model_dir / "assets/gpuworks-qwen-audio-jev-runtime.tar.gz"
            raw = bundle_path.read_bytes()
            self.assertIn(f"sha256: {hashlib.sha256(raw).hexdigest()}", (model_dir / "model.yaml").read_text(encoding="utf-8"))
            with tarfile.open(fileobj=io.BytesIO(raw), mode="r:gz") as tf:
                members = {m.name: tf.extractfile(m).read() for m in tf.getmembers()}
            self.assertEqual(members, expected)

    def test_verify_checkpoint_module_hashes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            hashes = {}
            for name in ("configuration_jev.py", "audio_jev.py", "modeling_jev.py"):
                body = f"# {name}\n".encode("utf-8")
                (root / name).write_bytes(body)
                hashes[name] = hashlib.sha256(body).hexdigest()
            self.assertEqual(
                set(self.mod.verify_checkpoint_module_hashes(root, hashes)),
                {"configuration_jev", "audio_jev", "modeling_jev"},
            )
            with self.assertRaises(ValueError):
                self.mod.verify_checkpoint_module_hashes(root, None)
            with self.assertRaises(ValueError):
                self.mod.verify_checkpoint_module_hashes(root, {**hashes, "audio_jev.py": "not-hex"})
            with self.assertRaises(RuntimeError):
                self.mod.verify_checkpoint_module_hashes(root, {**hashes, "modeling_jev.py": "0" * 64})
            (root / "audio_jev.py").unlink()
            with self.assertRaises(FileNotFoundError):
                self.mod.verify_checkpoint_module_hashes(root, hashes)


if __name__ == "__main__":
    unittest.main()
