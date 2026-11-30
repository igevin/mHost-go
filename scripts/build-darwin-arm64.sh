#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

die() {
  printf 'build-darwin-arm64: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat >&2 <<'EOF'
用法:
  scripts/build-darwin-arm64.sh                # 发布链路用的 ad-hoc 签名
  scripts/build-darwin-arm64.sh --sign <identity>   # 本地手动出带证书的包
EOF
  exit 2
}

# 签名 identity：默认空，也就是 ad-hoc 签名（mygo.json 的
# macos.signingIdentity 是 "-"）。只有本地手动出带证书的包时才传 --sign。
sign=""

while [ $# -gt 0 ]; do
  case "$1" in
  --sign)
    [ $# -ge 2 ] || usage
    sign="$2"
    shift 2
    ;;
  --sign=*)
    sign="${1#--sign=}"
    shift
    ;;
  *)
    usage
    ;;
  esac
done

[ -n "$sign" ] || sign="-"

# 以前 CI 会把证书 identity 写进这个环境变量，构建脚本读到就用它签名。
# 现在发布链路不再签名，环境变量留着会被静默忽略——照着旧文档做的人会拿到
# 一个 ad-hoc 包却以为签了证书，错误不会暴露。这里改成当场报错。
if [ -n "${MACOS_SIGNING_IDENTITY:-}" ] && [ "$sign" = "-" ]; then
  die "MACOS_SIGNING_IDENTITY 已设置，但发布链路一律 ad-hoc 签名，不再用它。
    要在本地手动出带证书的包，请显式传参：scripts/build-darwin-arm64.sh --sign \"\$MACOS_SIGNING_IDENTITY\""
fi

proxy="$root/resources/darwin-arm64/bin/mhost-dns-proxy"
mkdir -p "$(dirname "$proxy")"
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$proxy" ./cmd/mhost-dns-proxy

# app 与 DMG 一律 ad-hoc 签名（mygo.json 的 macos.signingIdentity 是 "-"），
# 与参照项目 mHost 完全一致：
#   - app：ad-hoc 签名，签名里没有证书；
#   - DMG：mygo 在 ad-hoc 模式下不给 DMG 签名（cmd/mygo/dmg.go 里只有
#     sign != "-" 才签 DMG），跟 mHost 发布的那个 DMG 一样。
#
# 为什么不用证书：2026-11-30 真机验证时，用项目自己的自签名证书签出来的
# DMG，双击就被 Gatekeeper 拦在「Apple 无法检查是否包含恶意软件」上。用
# 证书签过的东西，macOS 会当成「未公证的第三方开发者应用」，提示语最吓人；
# ad-hoc 的包走的是温和的「无法验证开发者」提示，与 mHost 的体验一致。
#
# 传 -sign 会覆盖 mygo.json 的 "-"，把包签上证书，所以只有显式 --sign 才行。
if [ "$sign" = "-" ]; then
  go tool mygo build -platform darwin/arm64
else
  printf '警告：这次用证书 %s 签名。带证书的包不进发布链路：Gatekeeper 会按「未公证的第三方应用」拦截，\n' \
    "$sign" >&2
  printf '      scripts/verify-darwin-arm64.sh 也会按发布链路口径把它拦下（这是预期的）。\n' >&2
  go tool mygo build -platform darwin/arm64 -sign "$sign"
fi
