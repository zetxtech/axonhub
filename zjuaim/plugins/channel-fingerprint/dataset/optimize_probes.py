#!/usr/bin/env python3
"""Pick probe corpora that maximize pairwise tokenizer separation.

Generates candidate strings, counts them across reference tokenizers, and
greedily selects `--pick N` strings maximizing the minimum pairwise L1
distance summed over the selection. Writes dataset/probes.json.
"""

from __future__ import annotations

import argparse
import itertools
import json
import pathlib
import random
import sys

ROOT = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(ROOT))

from compute_counts import count, load_tokenizers  # noqa: E402

CANDIDATES: dict[str, str] = {
    # Common Chinese prose: CJK merges differ between Chinese-tuned vocabs.
    "cjk_prose": (
        "在模型指纹检测的实际工作中，我们需要构造足够长、语义无关但字符分布自然的语料，"
        "使得不同词表在并合规则上的差异被充分放大。浙江大学智能创新药物研究院部署的网关"
        "承担着多供应商聚合、协议转换与负载均衡的职责，检测插件通过比较两段文本的提示词"
        "计数差值来估计上游实际使用的分词器家族。如果声称的模型与实际后端不一致，"
        "计数差值通常会更接近后者。"
    ),
    # Rare CJK extension blocks: most vocabs lack these, producing many tokens.
    "cjk_rare": "𠀀𠀁𠀂𠀃𠀄𠀅𠀆𠀇𠀈𠀉𠀊𠀋𪜀𪜁𪜂𫝀𫝁𬺰𬺱一丨丶丿乙亅二亠人儿入八冂冖冫几凵刀力勹匕匚匸十卜卩厂厶又口囗土士夂夊夕大女子宀寸小尢尸屮山巛工己巾干幺广廴廾弋弓彐彡彳心戈戶手斤支攴文斗斤方无日曰月木欠止歹殳毋比毛氏气水火爪父爻爿片牙牛犬玄玉瓜瓦甘生用田疋疒癶白皮皿目矛矢石示禸禾穴立",
    # Emoji / ZWJ sequences: byte-level merges vary a lot.
    "emoji_zwj": "👨‍👩‍👧‍👦👩‍❤️‍💋‍👨🧑🏽‍🚀🏳️‍🌈🇨🇳🇺🇸🇯🇵🇩🇪🇫🇷🇮🇳🇧🇷🇷🇺🇰🇷🇬🇧🇪🇸🇲🇽🇮🇹🇳🇱🇸🇦 1️⃣2️⃣3️⃣4️⃣5️⃣ ✅❌⭕❗❓♻️✳️✴️〰️〽️©️®️™️🈚️🈲️㊙️🈴🈵🈹🈶🈯🉐㊗️",
    # Code with indentation, tabs, long identifiers.
    "code": (
        "func fingerprint(tokens []int, expected map[string][]int) (string, float64) {\n"
        "\tbest, bestScore := \"\", math.MaxFloat64\n"
        "\tfor family, counts := range expected {\n"
        "\t\tscore := 0.0\n"
        "\t\tfor i := range counts { score += math.Abs(float64(tokens[i] - counts[i])) }\n"
        "\t\tif score < bestScore { best, bestScore = family, score }\n"
        "\t}\n"
        "\treturn best, bestScore\n}"
    ),
    # Mixed scripts in one line: Arabic, Hebrew, Devanagari, Thai, Burmese, Greek.
    "multi_script": (
        "الحمد لله رب العالمين שלום עולם नमस्ते दुनिया สวัสดีชาวโลก မင်္ဂလာပါကမ္ဘာလောက "
        "Γειά σου Κόσμε Привет мир Здравей свят Γεια σου κόσμε 안녕하세요 세계 こんにちは世界"
    ),
    # Long digit runs and repeated patterns.
    "digits": (
        "0123456789 9876543210 11223344556677889900 102030405060708090100 "
        "31415926535897932384626433832795028841971693993751058209749445923078164062862089986280348253421170679"
    ),
    # Base64-ish random alphanumeric blob.
    "blob": "QWxsIG1vZGVzIGFyZSB3cm9uZyBzb21lIGFyZSB1c2VmdWwgZXNwZWNpYWxseSB3aGVuIHRoZXkgYXJlIG5vdCB0b28gd3Jvbmc",
    # Zealous whitespace: tabs, spaces, newlines in odd places.
    "whitespace": "a\tb  c   d\t\te\n\nf   g\th\n i \t j    k\n\tl\n\n\nm\t n",
    # Long English prose with punctuation.
    "english": (
        "Tokenization is the first step in every language model pipeline and the last "
        "place you'd expect a provider to cut corners, yet the vocabulary and merges "
        "used upstream leak through in usage counters with surprising fidelity. "
        "Attention is all you need, but attribution needs more than attention."
    ),
    # Word soup mixing CJK and Latin in short runs.
    "soup": "模型 model 检测 detect 指纹 fingerprint 分词 tokenizer 真伪 authenticity 渠道 channel 上游 upstream 聚合 aggregator 差异 difference 归因 attribution 证据 evidence",
    # CJK with traditional/simplified mix + rare chars.
    "cjk_mix": "繁體與简体混排：龍的傳人 говорит 汉字 﨩飯飼 華嚴經 龘齉爩纞 喆龑麤靐飝",
    # Math and symbols.
    "symbols": "∀x∈ℝ: ⌊x⌋ ≤ x ≤ ⌈x⌉ ∧ √2 ∉ ℚ ∑∫∂∇≈≌∝∞∴∵⊂⊃⊆⊇⊕⊗⟶⇔≤≥≠≡→←↑↓↔⇒⇐⇑⇓ ①②③④⑤⑴⑵⑶ⓐⓑⓒ",
}


def build_matrix() -> tuple[dict[str, dict[str, int]], list[str]]:
    encoders = load_tokenizers()
    names = list(encoders)
    counts: dict[str, dict[str, int]] = {n: {} for n in names}
    for cand_name, text in CANDIDATES.items():
        for name in names:
            counts[name][cand_name] = count(encoders[name], text)
    return counts, names


def l1(counts: dict[str, dict[str, int]], a: str, b: str, probes: list[str]) -> int:
    return sum(abs(counts[a][p] - counts[b][p]) for p in probes)


def pick(counts: dict[str, dict[str, int]], names: list[str], k: int) -> list[str]:
    pool = list(CANDIDATES)
    best_combo: list[str] = []
    best_min = -1
    for combo in itertools.combinations(pool, k):
        sep = min(l1(counts, a, b, list(combo)) for a, b in itertools.combinations(names, 2))
        if sep > best_min:
            best_min, best_combo = sep, list(combo)
    print(f"best min pairwise L1 over {k} probes: {best_min} ({best_combo})")
    return best_combo


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--pick", type=int, default=3)
    args = parser.parse_args()
    counts, names = build_matrix()
    combo = pick(counts, names, args.pick)

    width = max(len(c) for c in CANDIDATES) + 2
    print("candidate".ljust(width) + "".join(n.rjust(12) for n in names))
    for cand in CANDIDATES:
        row = cand.ljust(width)
        for n in names:
            row += str(counts[n][cand]).rjust(12)
        mark = "*" if cand in combo else " "
        print(mark + row)

    out = {f"S{i + 1}": CANDIDATES[c] for i, c in enumerate(combo)}
    (ROOT / "probes.json").write_text(json.dumps(out, ensure_ascii=False, indent=2) + "\n")
    print("wrote probes.json:", list(out))


if __name__ == "__main__":
    main()
