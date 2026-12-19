# 30: MLX pinned decode benchmark (MacLab v2 / local-AI)

**What to build:** A Benchmarks check `benchmark.mlx-decode` that scores Apple-GPU MLX decode when `omarchy-mlx-maclab-smoke` is already installed (same install policy as `benchmark.ane`).

**Blocked by:** 29

**Status:** implemented (CLI + reports label); golden refresh on next lab recording.

- [x] `benchmark.mlx-decode`: runs `omarchy-mlx-maclab-smoke` only when installed; never downloads weights; skips with reason when mlx, bench_decode or `OMARCHY_MLX_MACLAB_MODEL` is missing
- [x] Score: median `decode_tps` over 64 greedy tokens, suite 1, unit `tok/s`; three runs must share one `ids_sha256_16`
- [x] Companion tool ships from omarchy-mlx (`packaging/omarchy-mlx-maclab-smoke.py`); MacLab compares only scores with the same suite and model path basename
- [ ] Real recordings on enrolled MacLab machines once the smoke binary is in omarchy-mlx packages
