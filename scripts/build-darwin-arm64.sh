#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

proxy="$root/resources/darwin-arm64/bin/mhost-dns-proxy"
mkdir -p "$(dirname "$proxy")"
GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$proxy" ./cmd/mhost-dns-proxy

# 有签名 identity 就用它签：CI 里导入自签名证书后，app 与 DMG 都带着我们
# 的证书，用户装上那张证书后 macOS 才认得这个开发者（ad-hoc 签名里没有
# 证书，装了也没用）。
# 没有 identity（本地开发、fork 来的 PR）就退回 mygo 默认的 ad-hoc 签名，
# 照样能打包、能验证，只是不带证书。
if [ -n "${MACOS_SIGNING_IDENTITY:-}" ]; then
  go tool mygo build -platform darwin/arm64 -sign "$MACOS_SIGNING_IDENTITY"
else
  go tool mygo build -platform darwin/arm64
fi
