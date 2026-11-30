#!/usr/bin/env bash
# scripts/import-signing-cert.sh 的测试。
#
# 这个脚本在 CI 与本地都要跑：CI 里把自签名证书导入临时钥匙串，签出来的 app
# 才能被用户的钥匙串认成「同一个开发者」；本地是为了能出跟 CI 一致的包。
# 它直接调 security，参数错了在 CI 上要等好几分钟才看得出来，所以这里逐个
# 把失败场景摆出来，要求脚本真的拦下来。
#
# security 只有 macOS 自带，这里用一个替身：把每次调用记进日志，再按需要
# 伪造 find-identity / find-certificate 的输出。
#
# 用法: bash scripts/import-signing-cert_test.sh
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
script="$root/scripts/import-signing-cert.sh"
work=$(mktemp -d)
cleanup() { rm -rf "$work"; }
trap cleanup EXIT

failed=0
passed=0

# --- security 替身 ----------------------------------------------------------
mkdir -p "$work/bin"
cat > "$work/bin/security" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$SECURITY_LOG"
case "$1" in
default-keychain)
  printf '/tmp/import-signing-cert-test.keychain-db\n'
  ;;
find-identity)
  printf '1) ABCDEF0123456789 "mHost-go Code Signing"\n'
  ;;
find-certificate)
  # 真机上 -Z 打印的是带冒号的 SHA-1 指纹：SHA-1 hash: AA:BB:CC:…
  # 替身必须照这个格式写，否则脚本的正则在真机上匹配不到，测试却全绿。
  case " $* " in
  *" -p "*) exit 0 ;; # -p 要输出 PEM，这里不给，让脚本走 -Z 那条路
  esac
  printf 'SHA-1 hash: %s\n' "${STUB_CERT_HASH:-AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD}"
  ;;
esac
exit 0
STUB
chmod +x "$work/bin/security"
export PATH="$work/bin:$PATH"

# --- 造输入 -----------------------------------------------------------------
cert_dir="$work/certs"
mkdir -p "$cert_dir"
printf 'AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD\n' >"$cert_dir/mHost-go-code-signing.sha1"

p12="$work/signing.p12"
printf 'fake p12\n' >"$p12"

export MACOS_SIGNING_P12_FILE="$p12"
export MACOS_SIGNING_PASSWORD="test-password"
export MACOS_SIGNING_CERT_DIR="$cert_dir"
export SECURITY_LOG="$work/security.log"

# --- 用例 --------------------------------------------------------------------
# run <期望退出码> <用例名> [要临时去掉的环境变量...] -- <脚本参数...>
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
  local out status
  set +e
  out=$(env ${env_args[@]+"${env_args[@]}"} "$script" "$@" 2>&1)
  status=$?
  set -e
  if [ "$status" != "$expect" ]; then
    printf 'FAIL %s: exit %s, want %s\n%s\n' "$name" "$status" "$expect" "$out" >&2
    failed=$((failed + 1))
    return
  fi
  printf '%s' "$out" >"$work/last-output"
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

check_log_contains() {
  local name="$1" want="$2"
  if ! grep -qF -- "$want" "$SECURITY_LOG"; then
    printf 'FAIL %s: security 调用里没有 %s\n%s\n' "$name" "$want" "$(cat "$SECURITY_LOG")" >&2
    failed=$((failed + 1))
    return
  fi
  passed=$((passed + 1))
  printf 'ok   %s\n' "$name"
}

check_log_lacks() {
  local name="$1" unwanted="$2"
  if grep -qF -- "$unwanted" "$SECURITY_LOG"; then
    printf 'FAIL %s: security 调用里不该出现 %s\n%s\n' "$name" "$unwanted" "$(cat "$SECURITY_LOG")" >&2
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
run 0 "导入成功" -- --ci
check_output_contains "导入成功" "mHost-go Code Signing"

# 4. CI 模式建临时钥匙串、导入、授权 codesign 使用私钥、解锁
check_log_contains "导入成功" "create-keychain"
check_log_contains "导入成功" "import"
check_log_contains "导入成功" "set-key-partition-list"
check_log_contains "导入成功" "unlock-keychain"
# codesign 只在搜索列表里找 identity，新钥匙串必须加进去，否则签不了
check_log_contains "导入成功" "list-keychains -d user -s"
# codesign 要能拿到私钥，就必须把它加进 partition list
check_log_contains "导入成功" "-T /usr/bin/codesign"

# 5. 导入的证书必须与仓库里公开的那张一致：secret 里换了证书而没更新公开
#    证书的话，用户信任的是另一张，签名与信任就对不上了
export STUB_CERT_HASH="11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11:11"
run 1 "证书指纹对不上要报错" -- --ci
check_output_contains "证书指纹对不上要报错" "指纹"

export STUB_CERT_HASH="AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD"

# 6. 本地模式导入默认钥匙串，不建临时钥匙串
: >"$SECURITY_LOG"
run 0 "本地导入" --
check_log_lacks "本地导入" "create-keychain"

# 7. MACOS_SIGNING_P12 给 base64 时要能解出同一个文件
#    解码参数在 macOS（-D）与 GNU（--decode）上不同，解错了文件就不是 P12，
#    而 security import 只会说「格式不认识」，看不出真实原因。
der="$work/der.p12"
printf '\060\202\000\020fake p12 bytes' >"$der"
b64=$(base64 <"$der" | tr -d '\n')
run 0 "base64 也能导入" MACOS_SIGNING_P12_FILE "MACOS_SIGNING_P12=$b64" -- --ci
check_output_contains "base64 也能导入" "18 字节"

printf '\n%s passed, %s failed\n' "$passed" "$failed"
[ "$failed" -eq 0 ]
