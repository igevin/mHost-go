#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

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
# 不传 -sign：传了会覆盖 mygo.json 的 "-"，把包签上证书。
go tool mygo build -platform darwin/arm64
