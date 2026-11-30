#!/usr/bin/env bash
# check-signing-mode.sh 的测试。
#
# 为什么单独测：这个脚本是发布链路上的门禁——它要挡住的是「包被签上了
# 证书」这件事。2026-11-30 用户真机验证时发现，自签名证书签出来的 DMG
# 双击就被 Gatekeeper 拦下，提示「Apple 无法检查是否包含恶意软件」，
# 体验比参照项目 mHost（ad-hoc 签名 + 未签名 DMG）差得多。
#
# 这个门禁最危险的失败模式是「该报错时没报错」：签名方式不对时，脚本要是
# 悄悄放过，发出去的包就又带着证书，用户看到的还是那句吓人的提示。所以
# 这里把三种签名状态（ad-hoc / 证书 / 未签名）逐个摆出来，要求脚本真的
# 分得清、分得对。
#
# codesign 是 macOS 自带的，ubuntu 上没有。测试用一个只实现 -dv --verbose=4
# 的替身，让同一份用例在两个平台跑出同样的结果。
#
# 用法: bash scripts/check-signing-mode_test.sh
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
script="$root/scripts/check-signing-mode.sh"
work=$(mktemp -d)
cleanup() { rm -rf "$work"; }
trap cleanup EXIT

failed=0
passed=0

# --- codesign 替身 ----------------------------------------------------------
# 替身按 STUB_MODE 打印不同的 codesign 输出：
#   adhoc     ad-hoc 签名，签名里没有证书
#   cert      用证书签的，输出里有 Authority 行
#   unsigned  没签名，codesign 报错退出（非 0）
mkdir -p "$work/bin"
cat > "$work/bin/codesign" <<'STUB'
#!/usr/bin/env bash
case "${STUB_MODE:-}" in
adhoc)
  cat >&2 <<'OUT'
Executable=/tmp/app/Contents/MacOS/app
Identifier=com.example.app
Format=app bundle with Mach-O thin (arm64)
CodeDirectory v=20500 size=1024 flags=0x10002(nohash,adhoc) hashes=1+7 location=embedded
Signature=adhoc
Info.plist entries=12
OUT
  exit 0
  ;;
cert)
  cat >&2 <<'OUT'
Executable=/tmp/app/Contents/MacOS/app
Identifier=com.example.app
Format=app bundle with Mach-O thin (arm64)
CodeDirectory v=20500 size=1024 flags=0x10000 hashes=1+7 location=embedded
Signature=Developer ID Application: mHost-go Code Signing (ABCD1234)
Authority=Developer ID Application: mHost-go Code Signing (ABCD1234)
Authority=Developer ID Certification Authority
Authority=Apple Root CA
Info.plist entries=12
OUT
  exit 0
  ;;
unsigned)
  echo "code object is not signed at all" >&2
  exit 1
  ;;
*)
  echo "unknown STUB_MODE=${STUB_MODE}" >&2
  exit 2
  ;;
esac
STUB
chmod +x "$work/bin/codesign"
export PATH="$work/bin:$PATH"

target="$work/app"
mkdir -p "$target"
: >"$target/file"

# --- 用例 -------------------------------------------------------------------
# expect <期望退出码> <说明> <模式> <stub 模式>
expect() {
  local want="$1" desc="$2" mode="$3" stub="$4"
  local out status
  set +e
  out=$(STUB_MODE="$stub" "$script" "$mode" "$target" "测试包" 2>&1)
  status=$?
  set -e

  if [ "$status" -eq "$want" ]; then
    passed=$((passed + 1))
    printf 'ok   %s\n' "$desc"
    return 0
  fi

  failed=$((failed + 1))
  printf 'FAIL %s：期望退出码 %s，实际 %s\n' "$desc" "$want" "$status" >&2
  printf '%s\n' "$out" >&2
}

# ad-hoc 模式：只接受 ad-hoc 签名
expect 0 "ad-hoc 签名 + 要求 ad-hoc → 放行" adhoc adhoc
expect 1 "证书签名 + 要求 ad-hoc → 拦下" adhoc cert
expect 1 "未签名 + 要求 ad-hoc → 拦下" adhoc unsigned

# no-cert 模式：不许带证书，ad-hoc 与未签名都算干净
expect 0 "未签名 + 要求无证书 → 放行" no-cert unsigned
expect 0 "ad-hoc 签名 + 要求无证书 → 放行" no-cert adhoc
expect 1 "证书签名 + 要求无证书 → 拦下" no-cert cert

# --- 目标不存在的单独用例 ---------------------------------------------------
# 不能当成「没签名」放过去：文件都没了，谈不上签名干净。
set +e
out=$("$script" no-cert "$work/does-not-exist" "缺失的包" 2>&1)
status=$?
set -e
if [ "$status" -eq 1 ]; then
  passed=$((passed + 1))
  printf 'ok   目标不存在 → 拦下\n'
else
  failed=$((failed + 1))
  printf 'FAIL 目标不存在：期望退出码 1，实际 %s\n' "$status" >&2
  printf '%s\n' "$out" >&2
fi

if [ "$failed" -ne 0 ]; then
  printf '\n%s 个用例失败\n' "$failed" >&2
  exit 1
fi

printf '\n全部 %s 个用例通过\n' "$passed"
