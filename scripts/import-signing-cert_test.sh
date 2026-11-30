#!/usr/bin/env bash
# scripts/import-signing-cert.sh 的测试。
#
# 这个脚本在 CI 与本地都要跑：CI 里把自签名证书导入临时钥匙串，签出来的 app
# 才能被用户的钥匙串认成「同一个开发者」；本地是为了能出跟 CI 一致的包。
# 它直接调 security，参数错了在 CI 上要等好几分钟才看得出来，所以这里逐个
# 把失败场景摆出来，要求脚本真的拦下来。
#
# security 与 codesign 只有 macOS 自带，这里各用一个替身：把每次调用记进
# 日志，再按需要伪造成功、失败与卡住。
#
# 证书不用替身：脚本要真的把它拆开、算指纹、重新打包，假文件过不了这一步，
# 测的就不是同一条路径了。所以这里用 scripts/create-signing-cert.sh 造一张
# 真证书出来。
#
# 用法: bash scripts/import-signing-cert_test.sh
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
script="$root/scripts/import-signing-cert.sh"
cert_script="$root/scripts/create-signing-cert.sh"
work=$(mktemp -d)
cleanup() { rm -rf "$work"; }
trap cleanup EXIT

failed=0
passed=0

if ! command -v openssl >/dev/null 2>&1; then
  printf '跳过：没有 openssl\n'
  exit 0
fi

# --- security / codesign 替身 -----------------------------------------------
mkdir -p "$work/bin"
cat >"$work/bin/security" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$SECURITY_LOG"
case "$1" in
default-keychain)
  printf '/tmp/import-signing-cert-test.keychain-db\n'
  ;;
import)
  # 记下真正被导入的那个文件：脚本会重新打包成 macOS 认得的格式，测试要
  # 确认它确实是经典格式，而不是把 secret 里的东西原样丢进去。
  for arg in "$@"; do
    case "$arg" in
    *.p12) cp "$arg" "$IMPORTED_P12" 2>/dev/null || true ;;
    esac
  done
  ;;
esac
exit 0
STUB
cat >"$work/bin/codesign" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$CODESIGN_LOG"
case "${STUB_CODESIGN_MODE:-ok}" in
ok) exit 0 ;;
fail) exit 1 ;;
hang) exec sleep 60 ;;
esac
STUB
chmod +x "$work/bin/security" "$work/bin/codesign"
export PATH="$work/bin:$PATH"
export SECURITY_LOG="$work/security.log"
export CODESIGN_LOG="$work/codesign.log"
export IMPORTED_P12="$work/imported.p12"

# --- 造输入：一张真的证书与它的 P12 -----------------------------------------
cert_dir="$work/certs"
out_dir="$work/out"
"$cert_script" --out-dir "$out_dir" --cert-dir "$cert_dir" >/dev/null
p12="$out_dir/mhost-go-code-signing.p12"
password=$(cat "$out_dir/mhost-go-code-signing.password")

export MACOS_SIGNING_P12_FILE="$p12"
export MACOS_SIGNING_PASSWORD="$password"
export MACOS_SIGNING_CERT_DIR="$cert_dir"

# --- 用例 --------------------------------------------------------------------
# run <期望退出码> <用例名> [要临时去掉或设置的环境变量...] -- <脚本参数...>
#
# 去掉环境变量用 env -u 而不是子 shell：子 shell 里跑的用例累加不到外面的
# 计数器上，失败会被算成通过。
run() {
  local expect="$1" name="$2"
  shift 2
  local env_args=()
  while [ $# -gt 0 ] && [ "$1" != "--" ]; do
    case "$1" in
    *=*) env_args+=("$1") ;;
    *) env_args+=("-u" "$1") ;;
    esac
    shift
  done
  [ "${1:-}" = "--" ] && shift
  local status
  set +e
  env ${env_args[@]+"${env_args[@]}"} "$script" "$@" \
    >"$work/last-stdout" 2>"$work/last-stderr"
  status=$?
  set -e
  cat "$work/last-stdout" "$work/last-stderr" >"$work/last-output"
  if [ "$status" != "$expect" ]; then
    printf 'FAIL %s: exit %s, want %s\n%s\n' "$name" "$status" "$expect" \
      "$(cat "$work/last-output")" >&2
    failed=$((failed + 1))
    return
  fi
  passed=$((passed + 1))
  printf 'ok   %s\n' "$name"
}

check_output_contains() {
  local name="$1" want="$2"
  if ! grep -qF -- "$want" "$work/last-output"; then
    printf 'FAIL %s: 输出里没有 %s\n%s\n' "$name" "$want" "$(cat "$work/last-output")" >&2
    failed=$((failed + 1))
    return
  fi
  passed=$((passed + 1))
  printf 'ok   %s\n' "$name"
}

# stdout 必须是干净的：workflow 用 $(...) 捕获它，混进 security 的输出就会
# 得到多行垃圾，签名的 identity 直接认不出来。
check_stdout_equals() {
  local name="$1" want="$2"
  if [ "$(cat "$work/last-stdout")" != "$want" ]; then
    printf 'FAIL %s: stdout 不是 %s\n%s\n' "$name" "$want" "$(cat "$work/last-stdout")" >&2
    failed=$((failed + 1))
    return
  fi
  passed=$((passed + 1))
  printf 'ok   %s\n' "$name"
}

check_log_contains() {
  local name="$1" log="$2" want="$3"
  if ! grep -qF -- "$want" "$log"; then
    printf 'FAIL %s: 调用日志里没有 %s\n%s\n' "$name" "$want" "$(cat "$log")" >&2
    failed=$((failed + 1))
    return
  fi
  passed=$((passed + 1))
  printf 'ok   %s\n' "$name"
}

check_log_lacks() {
  local name="$1" log="$2" unwanted="$3"
  if grep -qF -- "$unwanted" "$log"; then
    printf 'FAIL %s: 调用日志里不该出现 %s\n%s\n' "$name" "$unwanted" "$(cat "$log")" >&2
    failed=$((failed + 1))
    return
  fi
  passed=$((passed + 1))
  printf 'ok   %s\n' "$name"
}

# 单纯的布尔断言：条件成立（0）算通过。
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

# 1. 没有证书时必须报错退出，不能默默跳过（悄悄跳过等于发布没签名的包）
run 1 "没有 P12 要报错" MACOS_SIGNING_P12_FILE MACOS_SIGNING_P12 --
check_output_contains "没有 P12 要报错" "MACOS_SIGNING_P12"

# 2. 没有密码时必须报错：CI 里没人能回答交互式提示
run 1 "没有密码要报错" MACOS_SIGNING_PASSWORD --
check_output_contains "没有密码要报错" "MACOS_SIGNING_PASSWORD"

# 3. 正常导入：stdout 只有 identity 名字
: >"$SECURITY_LOG"
: >"$CODESIGN_LOG"
run 0 "导入成功" -- --ci
check_stdout_equals "导入成功" "mHost-go Code Signing"

# 4. CI 模式建临时钥匙串、导入、授权 codesign 使用私钥、解锁
check_log_contains "导入成功" "$SECURITY_LOG" "create-keychain"
check_log_contains "导入成功" "$SECURITY_LOG" "import"
check_log_contains "导入成功" "$SECURITY_LOG" "set-key-partition-list"
check_log_contains "导入成功" "$SECURITY_LOG" "unlock-keychain"
# codesign 只在搜索列表里找 identity，新钥匙串必须加进去，否则签不了
check_log_contains "导入成功" "$SECURITY_LOG" "list-keychains -d user -s"
# codesign 要能拿到私钥，就必须把它加进 partition list
check_log_contains "导入成功" "$SECURITY_LOG" "-T /usr/bin/codesign"

# 5. 试签用的是这张证书（名字或指纹都算），签不动说明这张证书没法用
check_log_contains "导入成功" "$CODESIGN_LOG" "--force --sign"

# 6. 导入的文件是重新打包过的经典格式：macOS 的 security import 只认
#    SHA-1 MAC + 3DES 那套，原样导入 secret 里的文件会报 Unknown format
if [ -f "$IMPORTED_P12" ]; then
  info=$(openssl pkcs12 -info -in "$IMPORTED_P12" -passin "pass:$password" \
    -nokeys -nocerts 2>&1 || true)
  check "导入的是经典格式" \
    "$(printf '%s' "$info" | grep -qF 'MAC: sha1' && echo 0 || echo 1)"
  check "导入的是 3DES" \
    "$(printf '%s' "$info" | grep -qF '3-KeyTripleDES-CBC' && echo 0 || echo 1)"
else
  check "导入的是经典格式" 1
fi

# 7. 导入的证书必须与仓库里公开的那张一致：secret 里换了证书而没更新公开
#    证书的话，用户信任的是另一张，签名与信任就对不上了
other_dir="$work/other-certs"
mkdir -p "$other_dir"
"$cert_script" --out-dir "$work/other-out" --cert-dir "$other_dir" >/dev/null
run 1 "证书指纹对不上要报错" "MACOS_SIGNING_CERT_DIR=$other_dir" -- --ci
check_output_contains "证书指纹对不上要报错" "指纹"

# 8. 公开证书的指纹文件不在：签名与信任就无从核对，不能继续
run 1 "没有公开证书指纹要报错" "MACOS_SIGNING_CERT_DIR=$work/no-such-dir" -- --ci
check_output_contains "没有公开证书指纹要报错" "公开证书指纹"

# 9. 本地模式导入默认钥匙串，不建临时钥匙串
: >"$SECURITY_LOG"
run 0 "本地导入" --
check_log_lacks "本地导入" "$SECURITY_LOG" "create-keychain"

# 10. MACOS_SIGNING_P12 给 base64 时要能解出同一个文件
#     解码参数在 macOS（-D）与 GNU（--decode）上不同，解错了文件就不是 P12，
#     而 security import 只会说「格式不认识」，看不出真实原因。
b64=$(base64 <"$p12" | tr -d '\n')
run 0 "base64 也能导入" MACOS_SIGNING_P12_FILE "MACOS_SIGNING_P12=$b64" -- --ci
check_stdout_equals "base64 也能导入" "mHost-go Code Signing"

# 11. codesign 签不动：这张证书不能用来签名，要当场失败，别等到打包时才挂
: >"$CODESIGN_LOG"
run 1 "签不动要报错" "STUB_CODESIGN_MODE=fail" -- --ci
check_output_contains "签不动要报错" "签名"

# 12. codesign 一直等人在对话框里点确认：不能把 CI 挂死，超时后失败
run 1 "codesign 卡住要超时" "STUB_CODESIGN_MODE=hang" "MACOS_SIGNING_PROBE_TIMEOUT=1" -- --ci
check_output_contains "codesign 卡住要超时" "签名"

printf '\n%s passed, %s failed\n' "$passed" "$failed"
[ "$failed" -eq 0 ]
