#!/usr/bin/env python3
"""Download the reference tokenizers used by the fingerprint dataset.

Run inside the python:3.12-slim container (see README) with:

    HF_ENDPOINT=https://hf-mirror.com python fetch_tokenizers.py

Files land in dataset/tokenizers/<family>/. tiktoken encodings are cached in
.tiktoken-cache/ and downloaded directly from the OpenAI public blob storage.
"""

from __future__ import annotations

import os
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parent
TOKENIZER_DIR = ROOT / "tokenizers"

# family -> (repo id, filename, how)
HF_FILES: dict[str, tuple[str, str]] = {
    "qwen3": ("Qwen/Qwen3-0.6B", "tokenizer.json"),
    "deepseek": ("deepseek-ai/DeepSeek-V3", "tokenizer.json"),
    "glm": ("zai-org/GLM-4.5", "tokenizer.json"),
    "llama3": ("NousResearch/Meta-Llama-3.1-8B", "tokenizer.json"),
    "mistral": ("mistralai/Mistral-7B-v0.3", "tokenizer.json"),
    "kimi": ("moonshotai/Kimi-K2-Instruct", "tokenizer.json"),
    "gemma": ("google/gemma-3-4b-it", "tokenizer.json"),
}


def fetch_hf() -> None:
    from huggingface_hub import hf_hub_download

    endpoint = os.environ.get("HF_ENDPOINT", "https://hf-mirror.com")
    os.environ["HF_ENDPOINT"] = endpoint
    for family, (repo, filename) in HF_FILES.items():
        target_dir = TOKENIZER_DIR / family
        target_dir.mkdir(parents=True, exist_ok=True)
        try:
            path = hf_hub_download(repo_id=repo, filename=filename, local_dir=target_dir)
            size = pathlib.Path(path).stat().st_size
            print(f"ok   {family}: {repo}/{filename} ({size / 1024:.0f} KiB)")
        except Exception as exc:  # noqa: BLE001 - report and continue
            print(f"FAIL {family}: {repo}/{filename}: {type(exc).__name__}: {exc}")


def fetch_tiktoken() -> None:
    os.environ.setdefault("TIKTOKEN_CACHE_DIR", str(ROOT.parent / ".tiktoken-cache"))
    import tiktoken

    for name in ("o200k_base", "cl100k_base"):
        enc = tiktoken.get_encoding(name)
        print(f"ok   tiktoken {name}: sample={'Hello, 世界'!r} -> {enc.encode('Hello, 世界')}")


if __name__ == "__main__":
    fetch_tiktoken()
    fetch_hf()
    print("done", file=sys.stderr)
