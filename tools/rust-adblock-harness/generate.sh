#!/usr/bin/env bash
# 广告屏蔽引擎的 Rust/Go 差分 golden 生成脚本。
#
# 用法：
#   MHOST_SRC=/path/to/mHost tools/rust-adblock-harness/generate.sh
#
# 把源项目（固定 commit ef1502e）mhost-dns crate 的 adblock.rs 与 trie.rs
# 抽出来，构建一个只依赖标准库的小程序（parking_lot::RwLock 换成
# std::sync::RwLock，匹配语义不动），对 fixtures/adblock/corpus/*.txt 逐一
# 生成 fixtures/adblock/rust-golden/*.txt。
#
# Go 侧的 internal/adblock/diff_rust_test.go 用这些 golden 锁定匹配语义与
# 源项目一致。
#
# 为什么不直接 `cargo test -p mhost-dns`：那个 crate 依赖 macOS 平台代码
# （libc 等），在 Linux 上编译不过；引擎本身只依赖 trie 与原子量，抽出来
# 就能在任何平台跑。
set -euo pipefail

MHOST_SRC="${MHOST_SRC:?set MHOST_SRC to the mHost (Rust) repository checkout}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
DNS_CRATE="${MHOST_SRC}/src-tauri/crates/mhost-dns/src"

for required in "${DNS_CRATE}/adblock.rs" "${DNS_CRATE}/trie.rs"; do
    if [[ ! -f "${required}" ]]; then
        echo "missing ${required}" >&2
        exit 1
    fi
done

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

mkdir -p "${WORK_DIR}/src"
cp "${DNS_CRATE}/trie.rs" "${WORK_DIR}/src/trie.rs"
cp "${SCRIPT_DIR}/main.rs" "${WORK_DIR}/src/main.rs"

# 引擎部分：取 adblock.rs 里测试模块之前的全部内容，把 parking_lot 换成
# 标准库。改动只有 RwLock 的类型与 unwrap，匹配逻辑原样保留。
python3 - "${DNS_CRATE}/adblock.rs" "${WORK_DIR}/src/adblock.rs" <<'PY'
import sys

source_path, target_path = sys.argv[1], sys.argv[2]
source = open(source_path, encoding="utf-8").read()
engine = source.split("// ---------------------------------------------------------------------------")[0]
engine = engine.replace("use parking_lot::RwLock;", "use std::sync::RwLock;")
engine = engine.replace("self.current.read()", "self.current.read().unwrap()")
engine = engine.replace("self.current.write()", "self.current.write().unwrap()")
if "parking_lot" in engine:
    raise SystemExit("adblock.rs still references parking_lot; the extraction needs updating")
open(target_path, "w", encoding="utf-8").write(engine)
PY

cat > "${WORK_DIR}/Cargo.toml" <<'TOML'
[package]
name = "adblock-diff"
version = "0.0.0"
edition = "2021"
TOML

(cd "${WORK_DIR}" && cargo build --quiet --offline)

BIN="${WORK_DIR}/target/debug/adblock-diff"
CORPUS_DIR="${REPO_ROOT}/fixtures/adblock/corpus"
GOLDEN_DIR="${REPO_ROOT}/fixtures/adblock/rust-golden"
mkdir -p "${GOLDEN_DIR}"

for input in "${CORPUS_DIR}"/*.txt; do
    name="$(basename "${input}" .txt)"
    "${BIN}" < "${input}" > "${GOLDEN_DIR}/${name}.txt"
    echo "generated ${GOLDEN_DIR}/${name}.txt"
done
