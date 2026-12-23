#!/usr/bin/env python3
"""Count probe corpora across reference tokenizers.

Usage (inside python:3.12-slim, see README):

    PYTHONPATH=/work/.pylibs TIKTOKEN_CACHE_DIR=/work/.tiktoken-cache \
        python compute_counts.py

Reads dataset/probes.json ({"name": "text", ...}) and prints a tokenizer x
probe count matrix plus pairwise distance stats. The output feeds
build_dataset.py, which emits the JS dataset embedded in the plugin.
"""

from __future__ import annotations

import json
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parent
TOKENIZER_DIR = ROOT / "tokenizers"
PROBES = ROOT / "probes.json"


def load_tokenizers() -> dict[str, "Encoder"]:
    encoders: dict[str, object] = {}

    import tiktoken

    encoders["openai-o200k"] = tiktoken.get_encoding("o200k_base")
    encoders["openai-cl100k"] = tiktoken.get_encoding("cl100k_base")

    from tokenizers import Tokenizer

    family_files = {
        "qwen": TOKENIZER_DIR / "qwen3" / "tokenizer.json",
        "deepseek": TOKENIZER_DIR / "deepseek" / "tokenizer.json",
        "glm": TOKENIZER_DIR / "glm" / "tokenizer.json",
        "llama3": TOKENIZER_DIR / "llama3" / "tokenizer.json",
        "mistral": TOKENIZER_DIR / "mistral" / "tokenizer.json",
        "gemma": TOKENIZER_DIR / "gemma" / "tokenizer.json",
    }
    for name, path in family_files.items():
        if path.exists():
            encoders[name] = Tokenizer.from_file(str(path))
        else:
            print(f"warn: missing tokenizer {name} ({path})", file=sys.stderr)

    return encoders  # type: ignore[return-value]


def count(encoder, text: str) -> int:
    if hasattr(encoder, "encode_ordinary"):
        return len(encoder.encode_ordinary(text))
    return len(encoder.encode(text).ids)


def main() -> None:
    probes = json.loads(PROBES.read_text())
    encoders = load_tokenizers()

    names = list(encoders)
    counts: dict[str, dict[str, int]] = {n: {} for n in names}
    width = max(len(p) for p in probes) + 2
    header = "probe".ljust(width) + "".join(n.rjust(15) for n in names)
    print(header)
    for probe_name, text in probes.items():
        row = probe_name.ljust(width)
        for name in names:
            n = count(encoders[name], text)
            counts[name][probe_name] = n
            row += str(n).rjust(15)
        print(row)

    print()
    print("pairwise: min |count_a - count_b| over probes / max relative gap")
    for i, a in enumerate(names):
        for b in names[i + 1 :]:
            diffs = [abs(counts[a][p] - counts[b][p]) for p in probes]
            rel = [d / max(1, counts[a][p]) for d, p in zip(diffs, probes)]
            print(
                f"  {a:>13} vs {b:<13} min_abs={min(diffs):4d} "
                f"max_rel={max(rel):.3f}"
            )


if __name__ == "__main__":
    main()
