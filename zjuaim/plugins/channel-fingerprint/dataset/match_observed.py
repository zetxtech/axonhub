#!/usr/bin/env python3
"""Match observed delta vectors against reference tokenizers."""
import json, pathlib, sys
ROOT = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(ROOT))
from compute_counts import load_tokenizers, count

probes = json.loads((ROOT / "probes.json").read_text())
T0 = "Reply with exactly: OK"
encoders = load_tokenizers()

def predicted(tok):
    return {name: count(tok, T0 + "\n" + text) - count(tok, T0) for name, text in probes.items()}

obs_file = sys.argv[1]
obs = json.loads(open(obs_file).read())["deltas"]
names = list(probes)
print("observed:", [obs[n] for n in names])
rows = []
for fam, tok in encoders.items():
    pred = predicted(tok)
    l1 = sum(abs(obs[n] - pred[n]) for n in names)
    rows.append((l1, fam, [pred[n] for n in names]))
rows.sort()
for l1, fam, pred in rows:
    print(f"{fam:>15}  pred={pred}  L1={l1}")
