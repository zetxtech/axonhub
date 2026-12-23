#!/usr/bin/env python3
"""Sanity-check the delta method against the live Nvidia observations.

Observed on channel 5 (nvidia/nemotron-3.5-bolt-e4b), model message text:
  A = "Reply with exactly: OK"                      -> usage.prompt_tokens = 14
  B = A + "\n" + S1                                 -> 234
  C = A + "\n" + S2                                 -> 101
so observed deltas: d1 = 220, d2 = 87.
"""
import json, pathlib, sys
ROOT = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(ROOT))

from compute_counts import load_tokenizers, count  # noqa: E402

probes = json.loads((ROOT / "probes.json").read_text())
T0 = "Reply with exactly: OK"
encoders = load_tokenizers()
def d(tok, s):
    return count(tok, T0 + "\n" + s) - count(tok, T0)
print(f"{'family':>16}  d1_pred  d2_pred   |  obs=(220, 87)  L1")
for name, tok in encoders.items():
    d1, d2 = d(tok, probes["S1"]), d(tok, probes["S2"])
    print(f"{name:>16}  {d1:7d}  {d2:7d}   |  L1={abs(d1-220)+abs(d2-87)}")
