#!/usr/bin/env python3
"""生成 fixtures/adblock/corpus/generated.txt（确定性伪随机语料）。

用法：python3 tools/rust-adblock-harness/gen-corpus.py

改了语料之后要重新生成 golden：
MHOST_SRC=/path/to/mHost tools/rust-adblock-harness/generate.sh
"""
import pathlib
import random

random.seed(20261101)

TLDS = ["com", "net", "org", "io", "cn", "co.uk", "de", "ru"]
WORDS = ["ads", "ad", "track", "tracker", "stat", "pixel", "banner", "promo",
         "click", "count", "metric", "beacon", "serve", "delivery", "rtb",
         "doubleclick", "adsystem", "adserver", "tag", "sync"]


def domain(depth: int) -> str:
    labels = [random.choice(WORDS) for _ in range(depth)]
    return ".".join(labels + [random.choice(TLDS)])


def main() -> None:
    rules_zero = [domain(random.randint(1, 3)) for _ in range(120)]
    rules_nx = [domain(random.randint(1, 3)) for _ in range(60)]
    rules_wl = [domain(random.randint(1, 3)) for _ in range(30)]
    # 三类规则刻意交叠，优先级才有东西可测。
    rules_nx += random.sample(rules_zero, 20)
    rules_wl += random.sample(rules_zero, 10)
    rules_zero.append("xyz")  # 只写 TLD 的规则

    queries = []
    for rule in rules_zero + rules_nx + rules_wl:
        queries.append(rule)                # 规则本身
        queries.append("sub." + rule)       # 子域
        queries.append("a.b." + rule)       # 深子域
        queries.append("not" + rule)        # 差前缀：不应命中
        queries.append(rule + "x")          # 差后缀：不应命中
    queries += [domain(random.randint(1, 4)) for _ in range(120)]
    queries += ["xyz", "a.xyz", "a.b.xyz", "notxyz", "xyzzy"]

    lines = [
        "# 确定性伪随机语料（seed 20261101）：120 条 0.0.0.0 规则、80 条 NXDOMAIN",
        "# 规则、40 条白名单，三类之间刻意交叠；查询覆盖规则本身、子域、深子域、",
        "# 差一个字符的近似与无关域名。",
        "#",
        "# 重新生成：python3 tools/rust-adblock-harness/gen-corpus.py",
        "",
    ]
    lines += ["zero " + d for d in rules_zero]
    lines += ["nx " + d for d in rules_nx]
    lines += ["wl " + d for d in rules_wl]
    lines += ["", "# 查询"]
    lines += ["query " + q for q in queries]

    root = pathlib.Path(__file__).resolve().parents[2]
    target = root / "fixtures" / "adblock" / "corpus" / "generated.txt"
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text("\n".join(lines) + "\n", encoding="utf-8")
    print(f"wrote {target} ({len(queries)} queries)")


if __name__ == "__main__":
    main()
