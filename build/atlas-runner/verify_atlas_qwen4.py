#!/usr/bin/env python3
"""Reproducible end-to-end verification and streaming benchmark for Atlas on Qwen4-35B-A3B.

Runs with the Python 3 standard library only (no third-party packages). Works
against either a direct Atlas container (e.g. http://127.0.0.1:30000) or a
GPUWorks OpenAI-compatible gateway URL (pass --api-key and --skip-engine-endpoints
when targeting the gateway).

Examples:
  python3 verify_atlas_qwen4.py --base-url http://127.0.0.1:30000 --model qwen4-35b-a3b
  python3 verify_atlas_qwen4.py --base-url http://127.0.0.1:30000 --model qwen4-35b-a3b --mode smoke
  python3 verify_atlas_qwen4.py --base-url https://gw.example.com --api-key "$KEY" --model qwen4 --skip-engine-endpoints
"""

from __future__ import annotations

import argparse
import json
import re
import statistics
import sys
import time
import urllib.error
import urllib.request
from typing import Any

BENCH_PROMPTS = [
    (
        "code_lru",
        "Write a thread-safe LRU cache in Rust using only the standard library "
        "with O(1) get and put. Include unit tests for eviction and capacity 1.",
    ),
    (
        "code_parser",
        "Implement a minimal recursive-descent JSON parser in Python using only "
        "the standard library. Handle objects, arrays, strings with escapes, "
        "numbers, booleans, and null, and include a short self-test.",
    ),
    (
        "reasoning_sched",
        "Explain how continuous batching with chunked prefill and speculative "
        "decoding interact in a hybrid linear-attention + sparse-attention MoE "
        "inference engine. Keep the explanation concrete and concise.",
    ),
]


def http_request(
    url: str,
    method: str = "GET",
    payload: dict[str, Any] | None = None,
    api_key: str | None = None,
    timeout: float = 120.0,
) -> tuple[int, str]:
    headers: dict[str, str] = {}
    data: bytes | None = None
    if payload is not None:
        data = json.dumps(payload).encode("utf-8")
        headers["Content-Type"] = "application/json"
    if api_key:
        headers["Authorization"] = f"Bearer {api_key}"
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return resp.status, resp.read().decode("utf-8", errors="replace")


def parse_prometheus_metrics(text: str) -> dict[str, float]:
    out: dict[str, float] = {}
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        parts = line.split()
        if len(parts) < 2:
            continue
        name = parts[0]
        try:
            out[name] = float(parts[1])
        except ValueError:
            continue
    return out


def stream_chat(
    base_url: str,
    payload: dict[str, Any],
    api_key: str | None = None,
    timeout: float = 300.0,
) -> dict[str, Any]:
    body = dict(payload)
    body["stream"] = True
    body["stream_options"] = {"include_usage": True}
    headers = {"Content-Type": "application/json"}
    if api_key:
        headers["Authorization"] = f"Bearer {api_key}"
    req = urllib.request.Request(
        f"{base_url.rstrip('/')}/v1/chat/completions",
        data=json.dumps(body).encode("utf-8"),
        headers=headers,
        method="POST",
    )

    t0 = time.perf_counter()
    first_token_t: float | None = None
    content_parts: list[str] = []
    reasoning_parts: list[str] = []
    usage: dict[str, Any] | None = None
    finish_reason: str | None = None
    chunk_count = 0

    with urllib.request.urlopen(req, timeout=timeout) as resp:
        for raw_line in resp:
            line = raw_line.decode("utf-8", errors="replace").strip()
            if not line or not line.startswith("data:"):
                continue
            data_str = line[5:].strip()
            if data_str == "[DONE]":
                break
            chunk = json.loads(data_str)
            if chunk.get("usage"):
                usage = chunk["usage"]
            choices = chunk.get("choices") or []
            if not choices:
                continue
            delta = choices[0].get("delta") or {}
            if choices[0].get("finish_reason"):
                finish_reason = choices[0]["finish_reason"]
            c = delta.get("content") or ""
            r = delta.get("reasoning_content") or delta.get("reasoning") or ""
            if (c or r) and first_token_t is None:
                first_token_t = time.perf_counter()
            if c:
                content_parts.append(c)
                chunk_count += 1
            if r:
                reasoning_parts.append(r)
                chunk_count += 1

    t1 = time.perf_counter()
    wall_s = t1 - t0
    ttft_s = (first_token_t - t0) if first_token_t is not None else wall_s
    decode_s = max(t1 - (first_token_t or t0), 1e-6)
    prompt_tokens = int((usage or {}).get("prompt_tokens") or 0)
    completion_tokens = int((usage or {}).get("completion_tokens") or chunk_count)
    decode_tps = (max(completion_tokens - 1, 1) / decode_s) if completion_tokens > 1 else 0.0
    e2e_tps = completion_tokens / max(wall_s, 1e-6)
    return {
        "wall_s": wall_s,
        "ttft_s": ttft_s,
        "decode_s": decode_s,
        "prompt_tokens": prompt_tokens,
        "completion_tokens": completion_tokens,
        "decode_tps": decode_tps,
        "e2e_tps": e2e_tps,
        "finish_reason": finish_reason,
        "content": "".join(content_parts),
        "reasoning": "".join(reasoning_parts),
    }


def check_health_and_models(
    base_url: str, model: str, api_key: str | None, skip_engine: bool
) -> dict[str, Any]:
    result: dict[str, Any] = {}
    if not skip_engine:
        status, body = http_request(f"{base_url}/health", api_key=api_key, timeout=15.0)
        if status != 200:
            raise RuntimeError(f"/health returned HTTP {status}: {body}")
        result["health"] = "ok"

    status, body = http_request(f"{base_url}/v1/models", api_key=api_key, timeout=15.0)
    if status != 200:
        raise RuntimeError(f"/v1/models returned HTTP {status}: {body}")
    models_json = json.loads(body)
    model_ids = [m.get("id") for m in models_json.get("data", [])]
    if model not in model_ids:
        raise RuntimeError(f"served model {model!r} not in /v1/models: {model_ids}")
    result["models"] = model_ids
    return result


def check_arithmetic(base_url: str, model: str, api_key: str | None) -> dict[str, Any]:
    payload = {
        "model": model,
        "messages": [
            {
                "role": "user",
                "content": "Compute 347 * 29. Reply with only the integer result.",
            }
        ],
        "temperature": 0.0,
        "max_tokens": 64,
        "chat_template_kwargs": {"enable_thinking": False},
    }
    status, body = http_request(
        f"{base_url}/v1/chat/completions", method="POST", payload=payload, api_key=api_key
    )
    if status != 200:
        raise RuntimeError(f"arithmetic check HTTP {status}: {body}")
    resp = json.loads(body)
    msg = resp["choices"][0]["message"]
    text = (msg.get("content") or "").strip()
    if not re.search(r"\b10063\b", text):
        raise RuntimeError(f"arithmetic mismatch: expected 10063, got {text!r}")
    return {"pass": True, "reply": text, "usage": resp.get("usage")}


def check_thinking(base_url: str, model: str, api_key: str | None) -> dict[str, Any]:
    payload = {
        "model": model,
        "messages": [
            {
                "role": "user",
                "content": "If a server processes 12 requests per second, how many requests does it process in 15 seconds? Give the final number.",
            }
        ],
        "temperature": 0.0,
        "max_tokens": 256,
        "chat_template_kwargs": {"enable_thinking": True},
    }
    status, body = http_request(
        f"{base_url}/v1/chat/completions", method="POST", payload=payload, api_key=api_key
    )
    if status != 200:
        raise RuntimeError(f"thinking check HTTP {status}: {body}")
    resp = json.loads(body)
    msg = resp["choices"][0]["message"]
    content = (msg.get("content") or "").strip()
    reasoning = (msg.get("reasoning_content") or msg.get("reasoning") or "").strip()
    combined = f"{reasoning}\n{content}"
    if "180" not in combined:
        raise RuntimeError(
            f"thinking check did not produce 180: reasoning={reasoning!r}, content={content!r}"
        )
    return {
        "pass": True,
        "has_reasoning": bool(reasoning),
        "content_preview": content[:120],
    }


def check_tool_call(base_url: str, model: str, api_key: str | None) -> dict[str, Any]:
    payload = {
        "model": model,
        "messages": [
            {
                "role": "user",
                "content": "What is the current GPU utilization on node spark-01?",
            }
        ],
        "tools": [
            {
                "type": "function",
                "function": {
                    "name": "get_node_metrics",
                    "description": "Fetch live GPU utilization for a named cluster node.",
                    "parameters": {
                        "type": "object",
                        "properties": {
                            "node": {"type": "string", "description": "Node hostname"}
                        },
                        "required": ["node"],
                    },
                },
            }
        ],
        "tool_choice": "auto",
        "temperature": 0.0,
        "max_tokens": 256,
        "chat_template_kwargs": {"enable_thinking": False},
    }
    status, body = http_request(
        f"{base_url}/v1/chat/completions", method="POST", payload=payload, api_key=api_key
    )
    if status != 200:
        raise RuntimeError(f"tool call check HTTP {status}: {body}")
    resp = json.loads(body)
    msg = resp["choices"][0]["message"]
    tool_calls = msg.get("tool_calls") or []
    if not tool_calls:
        raise RuntimeError(f"expected tool_calls, got message: {msg!r}")
    fn = tool_calls[0].get("function") or {}
    args = json.loads(fn.get("arguments") or "{}")
    if fn.get("name") != "get_node_metrics" or args.get("node") != "spark-01":
        raise RuntimeError(f"unexpected tool call: {tool_calls!r}")
    return {"pass": True, "tool_call": {"name": fn["name"], "arguments": args}}


def check_metrics(base_url: str, api_key: str | None) -> dict[str, float]:
    status, body = http_request(f"{base_url}/metrics", api_key=api_key, timeout=15.0)
    if status != 200:
        raise RuntimeError(f"/metrics returned HTTP {status}")
    parsed = parse_prometheus_metrics(body)
    required = [
        "atlas_requests_active",
        "atlas_requests_total",
        "atlas_prompt_tokens_total",
        "atlas_generation_tokens_total",
    ]
    missing = [k for k in required if k not in parsed]
    if missing:
        raise RuntimeError(f"/metrics missing required families: {missing}")
    return parsed


def run_bench(
    base_url: str,
    model: str,
    api_key: str | None,
    max_tokens: int,
    thinking: bool,
    skip_engine: bool,
) -> dict[str, Any]:
    # Warm-up request (excluded from reported medians).
    _ = stream_chat(
        base_url,
        {
            "model": model,
            "messages": [{"role": "user", "content": "Say hello in one sentence."}],
            "temperature": 0.0,
            "max_tokens": 32,
            "chat_template_kwargs": {"enable_thinking": False},
        },
        api_key=api_key,
    )

    m_before = {} if skip_engine else check_metrics(base_url, api_key)
    runs: list[dict[str, Any]] = []
    for name, prompt in BENCH_PROMPTS:
        res = stream_chat(
            base_url,
            {
                "model": model,
                "messages": [{"role": "user", "content": prompt}],
                "temperature": 0.0,
                "max_tokens": max_tokens,
                "chat_template_kwargs": {"enable_thinking": thinking},
            },
            api_key=api_key,
        )
        runs.append(
            {
                "name": name,
                "prompt_tokens": res["prompt_tokens"],
                "completion_tokens": res["completion_tokens"],
                "ttft_ms": round(res["ttft_s"] * 1000.0, 1),
                "decode_tps": round(res["decode_tps"], 2),
                "e2e_tps": round(res["e2e_tps"], 2),
                "finish_reason": res["finish_reason"],
            }
        )
    m_after = {} if skip_engine else check_metrics(base_url, api_key)

    spec_summary: dict[str, float] = {}
    if not skip_engine:
        drafts = m_after.get("vllm:spec_decode_num_drafts_total", 0.0) - m_before.get(
            "vllm:spec_decode_num_drafts_total", 0.0
        )
        draft_toks = m_after.get(
            "vllm:spec_decode_num_draft_tokens_total", 0.0
        ) - m_before.get("vllm:spec_decode_num_draft_tokens_total", 0.0)
        acc_toks = m_after.get(
            "vllm:spec_decode_num_accepted_tokens_total", 0.0
        ) - m_before.get("vllm:spec_decode_num_accepted_tokens_total", 0.0)
        if drafts > 0:
            spec_summary = {
                "draft_steps": int(drafts),
                "mean_accept_length": round((acc_toks / drafts) + 1.0, 2),
                "draft_accept_rate": round(acc_toks / max(draft_toks, 1.0), 4),
            }

    return {
        "max_tokens": max_tokens,
        "thinking": thinking,
        "runs": runs,
        "median_decode_tps": round(statistics.median(r["decode_tps"] for r in runs), 2),
        "median_e2e_tps": round(statistics.median(r["e2e_tps"] for r in runs), 2),
        "median_ttft_ms": round(statistics.median(r["ttft_ms"] for r in runs), 1),
        "spec_decode": spec_summary,
    }


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--base-url", required=True, help="e.g. http://127.0.0.1:30000")
    ap.add_argument("--model", required=True, help="Served model name")
    ap.add_argument("--api-key", default=None, help="Optional Bearer token")
    ap.add_argument(
        "--mode",
        choices=["all", "smoke", "bench"],
        default="all",
        help="Verification scope (default: all)",
    )
    ap.add_argument(
        "--max-tokens",
        type=int,
        default=384,
        help="Max output tokens per streaming benchmark prompt (default: 384)",
    )
    ap.add_argument(
        "--thinking",
        action="store_true",
        help="Enable thinking mode during the streaming benchmark prompts",
    )
    ap.add_argument(
        "--skip-engine-endpoints",
        action="store_true",
        help="Skip direct /health and /metrics checks (use when testing through a gateway)",
    )
    ap.add_argument("--out-json", default=None, help="Optional path to save JSON report")
    args = ap.parse_args()
    base = args.base_url.rstrip("/")

    report: dict[str, Any] = {"base_url": base, "model": args.model, "mode": args.mode}
    report["discovery"] = check_health_and_models(
        base, args.model, args.api_key, args.skip_engine_endpoints
    )
    if args.mode in ("all", "smoke"):
        report["arithmetic"] = check_arithmetic(base, args.model, args.api_key)
        report["thinking"] = check_thinking(base, args.model, args.api_key)
        report["tool_call"] = check_tool_call(base, args.model, args.api_key)
        if not args.skip_engine_endpoints:
            metrics = check_metrics(base, args.api_key)
            report["metrics_families_present"] = sorted(
                k for k in metrics if k.startswith(("atlas_", "vllm:spec_decode_"))
            )
    if args.mode in ("all", "bench"):
        report["bench"] = run_bench(
            base,
            args.model,
            args.api_key,
            args.max_tokens,
            args.thinking,
            args.skip_engine_endpoints,
        )

    out_text = json.dumps(report, indent=2)
    print(out_text)
    if args.out_json:
        with open(args.out_json, "w", encoding="utf-8") as fh:
            fh.write(out_text + "\n")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (urllib.error.URLError, RuntimeError, KeyError, ValueError) as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        sys.exit(1)
