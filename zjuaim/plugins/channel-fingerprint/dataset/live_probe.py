#!/usr/bin/env python3
"""Run the tokenizer-delta probes against one upstream (host-side validation).

Usage:
    python3 live_probe.py <base_url_with_v1> <api_key> <model_id>

Reads dataset/probes.json, sends baseline + one request per probe string, and
prints the observed prompt_tokens deltas as JSON on the last line.
"""

from __future__ import annotations

import json
import pathlib
import ssl
import sys
import urllib.error
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parent
T0 = "Reply with exactly: OK"


def chat(base_url: str, key: str, model: str, text: str, max_tokens: int = 8) -> dict:
    body = {
        "model": model,
        "messages": [{"role": "user", "content": text}],
        "max_tokens": max_tokens,
        "temperature": 0,
    }
    req = urllib.request.Request(
        base_url.rstrip("/") + "/chat/completions",
        data=json.dumps(body).encode(),
        headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"},
    )
    with urllib.request.urlopen(req, timeout=90, context=ssl.create_default_context()) as resp:
        return json.loads(resp.read().decode("utf-8", "replace"))


def main() -> None:
    base_url, key, model = sys.argv[1], sys.argv[2], sys.argv[3]
    probes = json.loads((ROOT / "probes.json").read_text())

    base = chat(base_url, key, model, T0)
    base_tokens = base.get("usage", {}).get("prompt_tokens")
    print(f"baseline prompt_tokens={base_tokens}", file=sys.stderr)

    deltas: dict[str, int] = {}
    for name, text in probes.items():
        data = chat(base_url, key, model, T0 + "\n" + text)
        usage = data.get("usage", {})
        deltas[name] = usage.get("prompt_tokens") - base_tokens
        print(f"{name}: prompt_tokens={usage.get('prompt_tokens')} delta={deltas[name]}", file=sys.stderr)
    print(json.dumps({"model": model, "base": base_tokens, "deltas": deltas}))


if __name__ == "__main__":
    main()
