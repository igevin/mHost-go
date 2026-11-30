#!/usr/bin/env bash
# 校验产物的签名方式。
#
# 背景：本项目发布的包一律用 ad-hoc 签名（mygo.json 的 macos.signingIdentity
# 写的是 "-"），跟参照项目 mHost 保持一致。
#
# 为什么不签证书：2026-11-30 的真机验证里，用项目自己的自签名证书签出来的
# DMG，双击就被 Gatekeeper 拦在「Apple 无法检查是否包含恶意软件」上——用
# 证书签过的东西，macOS 会当成「未公证的第三方开发者应用」，提示语最吓人；
# ad-hoc 签名的包走的是「没有开发者身份」的温和提示，跟 mHost 一致。
#
# 这个脚本就是防止有人（或者某个还留在仓库里的旧脚本）又把包签上证书：
# 证书一签上去，发布出去的包用户体验就退回去，而且这事在 CI 里是静默的
# ——包照样能打包、能校验、能发布，只有用户点开时才发现不对。
#
# 用法:
#   scripts/check-signing-mode.sh adhoc   <路径> [标签]   # 必须是 ad-hoc 签名
#   scripts/check-signing-mode.sh no-cert <路径> [标签]   # 不许带证书签名
#
# no-cert 允许「未签名」：mygo 在 ad-hoc 模式下不给 DMG 签名
# （cmd/mygo/dmg.go 里只有 sign != "-" 才签 DMG），未签名的 DMG 跟
# mHost 发布的那个一样，是预期状态。
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
用法:
  scripts/check-signing-mode.sh adhoc   <路径> [标签]
  scripts/check-signing-mode.sh no-cert <路径> [标签]

  adhoc    目标必须有 ad-hoc 签名（签名里没有证书）
  no-cert  目标不许带证书签名：未签名或 ad-hoc 都算干净
EOF
  exit 2
}

mode="${1:-}"
target="${2:-}"
label="${3:-目标}"

case "$mode" in
adhoc | no-cert) ;;
*) usage ;;
esac

[ -n "$target" ] || usage

fail() {
  printf 'check-signing-mode: %s\n' "$*" >&2
  exit 1
}

# 目标必须先存在。codesign 对不存在的文件也会报错退出，但那是「找不到
# 文件」，不是「没有签名」——两件事不能混，否则丢文件会被当成签名干净
# 放过去。
[ -e "$target" ] || fail "${label}不存在：$target"

# codesign -dv --verbose=4 把签名信息打到 stderr。没有签名时它报错退出
# （"code object is not signed at all"），有签名时退出码是 0。
sign_output=""
signed=1
if ! sign_output=$(codesign -dv --verbose=4 "$target" 2>&1); then
  signed=0
fi

is_adhoc=0
has_cert=0
case "$sign_output" in
*"Signature=adhoc"*) is_adhoc=1 ;;
esac
# CodeDirectory 那行也会标出 adhoc，两处都认，认错了要出事
case "$sign_output" in
*"adhoc"*) is_adhoc=1 ;;
esac
case "$sign_output" in
*"Authority="*) has_cert=1 ;;
esac

if [ "$mode" = adhoc ]; then
  [ "$signed" -eq 1 ] || fail "${label}没有签名，需要 ad-hoc 签名：$target"
  [ "$is_adhoc" -eq 1 ] ||
    fail "${label}不是 ad-hoc 签名（签名里带证书），Gatekeeper 会按「未公证的第三方应用」拦截：$target"
  [ "$has_cert" -eq 0 ] ||
    fail "${label}的 ad-hoc 签名里带证书，签名方式不对：$target"
  printf 'ok   %s 是 ad-hoc 签名（没有证书）\n' "$label"
  exit 0
fi

# no-cert
if [ "$signed" -eq 1 ] && [ "$has_cert" -eq 1 ]; then
  fail "${label}带证书签名，发布链路里不允许：$target"
fi
if [ "$signed" -eq 1 ]; then
  printf 'ok   %s 没有证书签名（ad-hoc）\n' "$label"
else
  printf 'ok   %s 没有签名（预期状态：DMG 不签名）\n' "$label"
fi
