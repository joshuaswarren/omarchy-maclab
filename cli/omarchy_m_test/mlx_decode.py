"""MLX pinned decode benchmark for the Benchmarks section (MacLab v2)."""
from __future__ import annotations

import json
import re

from .benchmarks import NOT_INSTALLED, _last_line
from .session import Context

MLX_DECODE = "benchmark.mlx-decode"
CHECK_IDS = (MLX_DECODE,)
SMOKE = ["omarchy-mlx-maclab-smoke"]
SUITE = 1
_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9 ./_+-]{0,127}")


def run(ctx: Context) -> list[dict]:
    return [_benchmark(ctx)]


def _benchmark(ctx: Context) -> dict:
    done = ctx.host.run(SMOKE)
    if done.returncode == NOT_INSTALLED:
        return _skip("omarchy-mlx-maclab-smoke isn't installed, and it isn't installed just for this run")
    try:
        payload = json.loads(done.stdout)
    except ValueError:
        payload = None
    if not isinstance(payload, dict):
        return _result("fail", [f"omarchy-mlx-maclab-smoke gave no JSON (exit {done.returncode}: {_last_line(done.stderr)})"])
    if payload.get("available") is False:
        return _skip(payload.get("reason") or "omarchy-mlx-maclab-smoke says it can't run here")
    model = payload.get("model")
    shown = model if isinstance(model, str) and _NAME.fullmatch(model) else "unnamed model"
    rate = payload.get("decode_tps_median")
    errors = payload.get("errors")
    digest = payload.get("ids_sha256_16")
    if errors or done.returncode != 0:
        return _result("fail", [f"{shown}: errors (exit {done.returncode})"])
    if not isinstance(rate, (int, float)) or isinstance(rate, bool) or rate <= 0:
        return _result("fail", [f"{shown}: no decode_tps_median in its result"])
    if not isinstance(digest, str) or len(digest) < 8:
        return _result("fail", [f"{shown}: no ids_sha256_16 in its result"])
    evidence = [
        (
            f"{shown}: {rate} tok/s median over {payload.get('tokens', 64)} tokens, "
            f"ids_sha256_16={digest}, {payload.get('calls', 3)} calls"
        ),
    ]
    return {
        **_result("pass", evidence),
        "score": {
            "value": int(float(rate) + 0.5),
            "unit": "tok/s",
            "tool": "omarchy-mlx-maclab-smoke",
            "suite": SUITE,
        },
    }


def _result(status: str, evidence: list[str]) -> dict:
    return {"id": MLX_DECODE, "kind": "automatic", "status": status, "evidence": evidence}


def _skip(reason: str) -> dict:
    return {**_result("skip", [reason])}
