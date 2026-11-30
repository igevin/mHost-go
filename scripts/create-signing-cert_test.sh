#!/usr/bin/env bash
# scripts/create-signing-cert.sh 的测试。
#
# 证书一旦生成就是发布链路的根：私钥进 GitHub Secrets，公开证书进仓库，
# 用户照着公开证书装进自己的钥匙串。这张证书错了要重新发一轮版，所以这里
# 把它的关键属性都验一遍：能用、名字对、用途是代码签名、指纹写得对。
#
# 这个脚本用真的 openssl 生成证书（不是替身）：证书的格式与扩展项在
# OpenSSL 与 LibreSSL 上不一样，替身测不出来。
#
# 用法: bash scripts/create-signing-cert_test.sh
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
script="$root/scripts/create-signing-cert.sh"
work=$(mktemp -d)
cleanup() { rm -rf "$work"; }
trap cleanup EXIT

failed=0
passed=0

if ! command -v openssl >/dev/null 2>&1; then
  printf '跳过：没有 openssl\n'
  exit 0
fi

out_dir="$work/out"
cert_dir="$work/certs"

check() {
  local name="$1" condition="$2"
  if [ "$condition" != 0 ]; then
    printf 'FAIL %s\n' "$name" >&2
    failed=$((failed + 1))
    return
  fi
  passed=$((passed + 1))
  printf 'ok   %s\n' "$name"
}

run() {
  local expect="$1"
  shift
  set +e
  "$@" >"$work/last-output" 2>&1
  local status=$?
  set -e
  [ "$status" = "$expect" ]
}

# 1. 生成证书与私钥
if run 0 "$script" --out-dir "$out_dir" --cert-dir "$cert_dir"; then
  check "生成证书" 0
else
  check "生成证书" 1
  printf '%s\n' "$(cat "$work/last-output")" >&2
fi

# 2. 产物齐全
check "P12 存在" "$([ -f "$out_dir/mhost-go-code-signing.p12" ] && echo 0 || echo 1)"
check "密码文件存在" "$([ -f "$out_dir/mhost-go-code-signing.password" ] && echo 0 || echo 1)"
check "公开证书存在" "$([ -f "$cert_dir/mHost-go-code-signing.cer" ] && echo 0 || echo 1)"
check "指纹文件存在" "$([ -f "$cert_dir/mHost-go-code-signing.sha1" ] && echo 0 || echo 1)"

# 3. 公开证书是 DER 格式的 X.509，名字与用途都对
#    用途必须是代码签名：macOS 只把带 codeSigning EKU 的证书当作代码签名
#    identity，security find-identity -p codesigning 才认它。
if [ -f "$cert_dir/mHost-go-code-signing.cer" ]; then
  subject=$(openssl x509 -in "$cert_dir/mHost-go-code-signing.cer" -inform DER -noout -subject 2>/dev/null || true)
  check "证书名字是 mHost-go Code Signing" "$(printf '%s' "$subject" | grep -qF 'mHost-go Code Signing' && echo 0 || echo 1)"

  eku=$(openssl x509 -in "$cert_dir/mHost-go-code-signing.cer" -inform DER -noout -text 2>/dev/null || true)
  check "证书用途是代码签名" "$(printf '%s' "$eku" | grep -qF 'Code Signing' && echo 0 || echo 1)"

  # 4. 指纹文件里的指纹必须与证书本身一致（import 脚本靠它核对）
  fingerprint=$(openssl x509 -in "$cert_dir/mHost-go-code-signing.cer" -inform DER -noout -fingerprint -sha1 2>/dev/null |
    sed 's/.*=//' | tr -d ':\r\n ' | tr '[:lower:]' '[:upper:]')
  recorded=$(tr -d ' \r\n:' <"$cert_dir/mHost-go-code-signing.sha1" | tr '[:lower:]' '[:upper:]')
  check "指纹文件与证书一致" "$([ "$fingerprint" = "$recorded" ] && echo 0 || echo 1)"
  check "指纹是 40 位十六进制" "$(printf '%s' "$recorded" | grep -qE '^[0-9A-F]{40}$' && echo 0 || echo 1)"
fi

# 5. P12 的加密算法必须是 macOS 读得懂的那套：SHA-1 MAC + RC2-40/3DES。
#    OpenSSL 3 默认导出 AES-256 + PBKDF2 + SHA-256，macOS 的 security
#    import 直接报 "Unknown format in import"。
if [ -f "$out_dir/mhost-go-code-signing.p12" ]; then
  password=$(cat "$out_dir/mhost-go-code-signing.password" 2>/dev/null || echo "")
  # -info 在没有 legacy provider 时读不懂 RC2-40 的袋子会报错，但算法信息
  # 照样打印出来，所以这里看输出内容而不是退出码。
  info=$(openssl pkcs12 -info -in "$out_dir/mhost-go-code-signing.p12" \
    -passin "pass:$password" -nokeys -nocerts 2>&1 || true)
  check "P12 不用 PBES2/AES" "$(printf '%s' "$info" | grep -qF 'PBES2' && echo 1 || echo 0)"
  check "P12 的 MAC 是 sha1" "$(printf '%s' "$info" | grep -qF 'MAC: sha1' && echo 0 || echo 1)"
  check "P12 用的是经典的 RC2-40/3DES" \
    "$(printf '%s' "$info" | grep -qE '40BitRC2-CBC|3-KeyTripleDES-CBC' && echo 0 || echo 1)"
fi

# 6. 重复生成必须被挡住：证书换了，之前发出去的包与用户装的那张就对不上
if run 1 "$script" --out-dir "$out_dir" --cert-dir "$cert_dir"; then
  check "重复生成要被挡住" 0
else
  check "重复生成要被挡住" 1
fi

# 7. --force 时才允许覆盖
if run 0 "$script" --out-dir "$out_dir" --cert-dir "$cert_dir" --force; then
  check "--force 可以覆盖" 0
else
  check "--force 可以覆盖" 1
  printf '%s\n' "$(cat "$work/last-output")" >&2
fi

printf '\n%s passed, %s failed\n' "$passed" "$failed"
[ "$failed" -eq 0 ]
