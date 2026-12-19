"""benchmark.mlx-decode via omarchy-mlx-maclab-smoke."""
from __future__ import annotations

import json
import unittest

from omarchy_m_test import bundled, catalogue, mlx_decode
from omarchy_m_test.recording import RecordedHost
from omarchy_m_test.session import Changes, Context
from tests.test_core_checks import M2_MAX
from tests.test_seam_a import SCHEMA
from tests.schema_validator import errors

SMOKE_OUT = json.dumps({
    "available": True,
    "model": "/var/mlx/Qwen3.5-2B-4bit",
    "decode_tps_median": 2.5,
    "ids_sha256_16": "abcd1234ef567890",
    "errors": 0,
    "tokens": 64,
    "calls": 3,
})


def ctx(smoke: dict | None = None) -> Context:
    commands = []
    if smoke:
        commands.append({"argv": mlx_decode.SMOKE, "stderr": "", **smoke})
    mac = RecordedHost({"recording_version": 1, "commands": commands})
    return Context(mac, M2_MAX, catalogue.parse(bundled.catalogue_text()), Changes(mac))


class MlxDecodeBenchmarkTest(unittest.TestCase):
    def bench(self, smoke: dict) -> dict:
        return mlx_decode._benchmark(ctx(smoke))

    def test_clean_run_scores_tok_per_second(self):
        found = self.bench({"returncode": 0, "stdout": SMOKE_OUT})
        self.assertEqual(found["status"], "pass")
        self.assertEqual(found["score"], {"value": 2.5, "unit": "tok/s", "tool": "omarchy-mlx-maclab-smoke", "suite": mlx_decode.SUITE})
        self.assertEqual(errors(SCHEMA["properties"]["checks"]["items"]["properties"]["score"], found["score"]), [])

    def test_not_installed_skips(self):
        self.assertEqual(self.bench({"returncode": 127, "stdout": ""})["status"], "skip")

    def test_unavailable_skips(self):
        out = json.dumps({"available": False, "reason": "no model path"})
        self.assertEqual(self.bench({"returncode": 2, "stdout": out})["status"], "skip")
