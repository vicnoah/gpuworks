"""Request validation and audio decoding for the Qwen-Audio-Jev adapter.

Everything a request can get wrong is rejected here with a RequestError, which
gpuworks_serve.py turns into a 4xx response carrying `code`.
"""

from __future__ import annotations

import base64
import binascii
import math
import re
import struct
from typing import Any, NamedTuple


SAMPLE_RATE = 16000
MAX_AUDIOS = 2
# Resampling allocates output in proportion to 16000 / rate: bound the rate a header may claim.
MIN_SAMPLE_RATE = 8000
MAX_SAMPLE_RATE = 192000
DATA_URL_RE = re.compile(r"^data:audio/([a-zA-Z0-9.+-]+);base64,(.+)$", re.S)

WAV_FORMAT_PCM = 1
WAV_FORMAT_IEEE_FLOAT = 3
WAV_FORMAT_EXTENSIBLE = 0xFFFE


class RequestError(Exception):
    http_status = 400

    def __init__(self, message: str, code: str = "invalid_request"):
        super().__init__(message)
        self.code = code


class WavInfo(NamedTuple):
    format_tag: int
    channels: int
    sample_rate: int
    bits_per_sample: int
    data: bytes


def parse_wav(raw: bytes) -> WavInfo:
    """Read the fmt and data chunks of a RIFF/WAVE file; raise ValueError when it is not one."""
    if len(raw) < 12 or raw[:4] != b"RIFF" or raw[8:12] != b"WAVE":
        raise ValueError("not a RIFF/WAVE file")
    pos = 12
    fmt = None
    data = None
    while pos + 8 <= len(raw):
        chunk_id = raw[pos : pos + 4]
        chunk_size = struct.unpack_from("<I", raw, pos + 4)[0]
        start = pos + 8
        end = start + chunk_size
        if chunk_id == b"fmt ":
            if chunk_size < 16 or end > len(raw):
                raise ValueError("truncated fmt chunk")
            tag, channels, rate, _, _, bits = struct.unpack_from("<HHIIHH", raw, start)
            if tag == WAV_FORMAT_EXTENSIBLE:
                if chunk_size < 40:
                    raise ValueError("WAVE_FORMAT_EXTENSIBLE fmt chunk is shorter than 40 bytes")
                tag = struct.unpack_from("<H", raw, start + 24)[0]
            fmt = (tag, channels, rate, bits)
        elif chunk_id == b"data":
            # Streaming writers leave the size unset or too large; keep what arrived.
            data = raw[start : min(end, len(raw))]
        pos = end + (chunk_size & 1)
    if fmt is None:
        raise ValueError("missing fmt chunk")
    if data is None:
        raise ValueError("missing data chunk")
    tag, channels, rate, bits = fmt
    if not channels or not rate or not bits:
        raise ValueError("fmt chunk has zero channels, sample rate or bit depth")
    if not MIN_SAMPLE_RATE <= rate <= MAX_SAMPLE_RATE:
        raise ValueError(f"sample rate {rate} Hz is outside {MIN_SAMPLE_RATE}-{MAX_SAMPLE_RATE} Hz")
    return WavInfo(tag, channels, rate, bits, data)


def wav_samples(info: WavInfo) -> Any:
    """Convert parsed WAV data to mono float32 samples in [-1, 1]."""
    import numpy as np

    width = info.bits_per_sample // 8
    data = info.data[: len(info.data) - len(info.data) % max(1, width)]
    if info.format_tag == WAV_FORMAT_PCM:
        if info.bits_per_sample == 8:
            arr = (np.frombuffer(data, dtype=np.uint8).astype(np.float32) - 128.0) / 128.0
        elif info.bits_per_sample == 16:
            arr = np.frombuffer(data, dtype="<i2").astype(np.float32) / 32768.0
        elif info.bits_per_sample == 24:
            b = np.frombuffer(data, dtype=np.uint8).reshape(-1, 3).astype(np.int32)
            vals = b[:, 0] | (b[:, 1] << 8) | (b[:, 2] << 16)
            vals = np.where(vals >= 0x800000, vals - 0x1000000, vals)
            arr = vals.astype(np.float32) / 8388608.0
        elif info.bits_per_sample == 32:
            arr = np.frombuffer(data, dtype="<i4").astype(np.float32) / 2147483648.0
        else:
            raise ValueError(f"unsupported PCM bit depth: {info.bits_per_sample}")
    elif info.format_tag == WAV_FORMAT_IEEE_FLOAT:
        if info.bits_per_sample == 32:
            arr = np.frombuffer(data, dtype="<f4").astype(np.float32)
        elif info.bits_per_sample == 64:
            arr = np.frombuffer(data, dtype="<f8").astype(np.float32)
        else:
            raise ValueError(f"unsupported IEEE float bit depth: {info.bits_per_sample}")
    else:
        raise ValueError(f"unsupported WAV format tag: {info.format_tag}")
    if info.channels > 1:
        usable = len(arr) - len(arr) % info.channels
        arr = arr[:usable].reshape(-1, info.channels).mean(axis=1)
    return arr.astype(np.float32, copy=False)


# Resampling filter: windowed sinc with a cutoff just below the lower Nyquist
# frequency, so content above 8 kHz is removed before decimating to 16 kHz
# (upstream resamples with ffmpeg, whose swresample also low-passes first).
RESAMPLE_ZERO_CROSSINGS = 16
RESAMPLE_ROLLOFF = 0.97
RESAMPLE_KAISER_BETA = 9.0
# Above this many kernel coefficients (rates with no small ratio to 16 kHz),
# filter at the source rate and interpolate instead of using a polyphase bank.
RESAMPLE_MAX_KERNEL = 1 << 22
AUDIO_ROLES = ("input", "reference", "comparison")


def _polyphase_kernel(orig: int, new: int, width: int) -> Any:
    """Filter taps for every output phase when resampling by new/orig (both reduced)."""
    import numpy as np

    base = min(orig, new) * RESAMPLE_ROLLOFF
    idx = np.arange(-width, width + orig, dtype=np.float64)[None, :] / orig
    t = (idx - np.arange(new, dtype=np.float64)[:, None] / new) * base
    t = np.clip(t, -RESAMPLE_ZERO_CROSSINGS, RESAMPLE_ZERO_CROSSINGS)
    window = np.i0(RESAMPLE_KAISER_BETA * np.sqrt(1.0 - (t / RESAMPLE_ZERO_CROSSINGS) ** 2))
    window /= np.i0(RESAMPLE_KAISER_BETA)
    return np.sinc(t) * window * (base / orig)


def resample_16k(waveform: Any, src_rate: int) -> Any:
    """Band-limit and resample mono float32 samples from src_rate to 16 kHz."""
    import numpy as np

    if src_rate == SAMPLE_RATE or waveform.size == 0:
        return waveform
    g = math.gcd(src_rate, SAMPLE_RATE)
    orig, new = src_rate // g, SAMPLE_RATE // g
    dst_len = int(math.ceil(waveform.shape[0] * new / orig))
    x = waveform.astype(np.float64)
    width = int(math.ceil(RESAMPLE_ZERO_CROSSINGS * orig / (min(orig, new) * RESAMPLE_ROLLOFF)))
    if new * (2 * width + orig) <= RESAMPLE_MAX_KERNEL:
        kernel = _polyphase_kernel(orig, new, width)
        padded = np.pad(x, (width, width + orig))
        frames = np.lib.stride_tricks.sliding_window_view(padded, kernel.shape[1])[::orig]
        out = (frames @ kernel.T).reshape(-1)[:dst_len]
    else:
        # Low-pass at the source rate, then interpolate linearly onto the 16 kHz grid.
        cutoff = min(src_rate, SAMPLE_RATE) / 2 * RESAMPLE_ROLLOFF / src_rate
        half = int(math.ceil(RESAMPLE_ZERO_CROSSINGS / (2 * cutoff)))
        n = np.arange(-half, half + 1, dtype=np.float64)
        taps = 2 * cutoff * np.sinc(2 * cutoff * n) * np.kaiser(2 * half + 1, RESAMPLE_KAISER_BETA)
        filtered = np.convolve(x, taps, mode="same")
        positions = np.arange(dst_len, dtype=np.float64) * src_rate / SAMPLE_RATE
        out = np.interp(positions, np.arange(x.shape[0], dtype=np.float64), filtered)
    return out.astype(np.float32)


def decode_audio_bytes(raw: bytes) -> tuple[Any, float]:
    """Decode a WAV upload to 16 kHz mono float32 samples and their duration in seconds."""
    import numpy as np

    if not raw:
        raise RequestError("Audio payload is empty")
    try:
        info = parse_wav(raw)
        arr = wav_samples(info)
    except ValueError as exc:
        raise RequestError(
            f"Failed to decode audio: {exc}. This runtime accepts PCM (8/16/24/32-bit) "
            "or IEEE float (32/64-bit) WAV; convert other formats to WAV first",
            "unsupported_audio",
        ) from exc
    with np.errstate(all="ignore"):
        finite = bool(np.isfinite(arr).all())
    if arr.size == 0 or not finite:
        raise RequestError("Decoded audio is empty or contains non-finite values", "unsupported_audio")
    arr = np.clip(resample_16k(arr, info.sample_rate), -1.0, 1.0).astype(np.float32)
    return arr, float(arr.size) / float(SAMPLE_RATE)


def decode_base64(data: Any, where: str) -> bytes:
    if not isinstance(data, str) or not data.strip():
        raise RequestError(f"{where} must be nonempty base64")
    try:
        # MIME-style encoders wrap lines; whitespace is not part of the payload.
        return base64.b64decode(re.sub(r"\s+", "", data), validate=True)
    except (binascii.Error, ValueError) as exc:
        raise RequestError(f"{where} is not valid base64") from exc


def decode_audio_data_url(item: Any, where: str) -> bytes:
    if not isinstance(item, str) or not item.strip():
        raise RequestError(f"{where} must be a base64 data:audio/... URL")
    match = DATA_URL_RE.match(item.strip())
    if not match:
        raise RequestError(f"{where} must start with data:audio/<type>;base64,")
    return decode_base64(match.group(2), where)


def normalize_criteria(task: str, criteria: Any) -> Any:
    if task == "choice":
        if isinstance(criteria, list):
            if not all(isinstance(x, str) and x.strip() for x in criteria) or len(set(criteria)) != len(criteria):
                raise RequestError("Choice criteria list must contain distinct nonempty strings")
            criteria = {x.strip(): x.strip() for x in criteria}
        if not isinstance(criteria, dict) or not 2 <= len(criteria) <= 64:
            raise RequestError("Choice criteria must have 2-64 distinct candidates")
        out = {}
        for k, v in criteria.items():
            if not isinstance(k, str) or not k.strip():
                raise RequestError("Choice candidate names must be nonempty strings")
            if v is not None and not (isinstance(v, str) and v.strip()):
                raise RequestError("Choice candidate descriptions must be nonempty strings or null")
            out[k.strip()] = v.strip() if isinstance(v, str) else None
        if len(out) != len(criteria):
            raise RequestError("Choice candidate names must stay distinct after trimming spaces")
        return out
    if task == "noul":
        if criteria is None or (criteria == [0, 1] and not any(isinstance(x, bool) for x in criteria)):
            return {
                "true": "The proposition in the question is true.",
                "false": "The proposition in the question is false.",
            }
        if isinstance(criteria, dict) and set(criteria) in ({"true", "false"}, {"yes", "no"}):
            true, false = (criteria["true"], criteria["false"]) if "true" in criteria else (criteria["yes"], criteria["no"])
            if isinstance(true, str) and true.strip() and isinstance(false, str) and false.strip():
                return {"true": true.strip(), "false": false.strip()}
        raise RequestError("Noul criteria must be omitted, [0,1], or {true, false} with nonempty string descriptions")
    if task == "score":
        if not isinstance(criteria, list) or not 2 <= len(criteria) <= 10:
            raise RequestError("Score criteria must be a list of 2-10 ordered levels")
        if not all(isinstance(x, str) and x.strip() for x in criteria):
            raise RequestError("Score levels must be nonempty strings")
        levels = [x.strip() for x in criteria]
        if len(set(levels)) != len(levels):
            raise RequestError("Score levels must be distinct")
        return levels
    raise RequestError(f"Unsupported task type: {task!r} (must be choice, noul, or score)")


def validate_score_values(values: Any, levels: Any, where: str) -> list[float] | None:
    """Return the per-level values used for mapped_score, or None when the request has none."""
    if values is None:
        return None
    if not isinstance(levels, list):
        raise RequestError(f"{where} applies only to score questions")
    if not isinstance(values, list) or len(values) != len(levels):
        raise RequestError(f"{where} must be a list with one number per score level ({len(levels)})")
    out = []
    for v in values:
        if isinstance(v, bool) or not isinstance(v, (int, float)) or not math.isfinite(v):
            raise RequestError(f"{where} must contain only finite numbers")
        out.append(float(v))
    if any(a >= b for a, b in zip(out, out[1:])):
        raise RequestError(f"{where} must be strictly increasing, in the order of the score levels")
    return out


def validate_audio_roles(roles: Any, count: int, where: str) -> list[str]:
    """The checkpoint was trained only with the roles input, reference and comparison."""
    if roles is None:
        return ["reference", "comparison"] if count == 2 else ["input"] * count
    if not isinstance(roles, list) or len(roles) != count:
        raise RequestError(f"{where} must list one role per audio ({count})")
    out = [r.strip() if isinstance(r, str) else r for r in roles]
    if any(r not in AUDIO_ROLES for r in out):
        raise RequestError(f"{where} entries must be one of {', '.join(AUDIO_ROLES)}")
    return out
