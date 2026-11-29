#!/usr/bin/env bash
set -euo pipefail

# 校验 darwin/arm64 的打包产物。
#
# 校验对象有两份，缺一不可：
#   1. build/darwin-arm64/mHost.app —— 构建目录里的 app 包；
#   2. build/darwin-arm64/*.dmg      —— 用户真正下载的东西。
# DMG 以往只查了文件在不在，里面装的是不是好包完全没验。现在挂载 DMG，把
# 里面的 app 取出来再走一遍同样的检查。
#
# 每次校验都会写 build-metadata.txt（构建元数据）与 SHA256SUMS（DMG 校验和），
# 下游的 scripts/publish-release.sh 按 metadata 里记的文件名取产物。

root=$(cd "$(dirname "$0")/.." && pwd)
output="$root/build/darwin-arm64"
app="$output/mHost.app"

fail() {
  printf 'verify-darwin-arm64: %s\n' "$*" >&2
  exit 1
}

test "$(uname -s)" = "Darwin" || fail "只能在 macOS 上跑（当前 $(uname -s)）"
test "$(uname -m)" = "arm64" || fail "只能在 arm64 上跑（当前 $(uname -m)）"
test -d "$app" || fail "缺少应用包 $app"

# 校验一个 app 包：主程序与包内 proxy 的架构、签名、proxy 自检。
# .app 本体与 DMG 里的副本共用这一套检查。
verify_app() {
  local bundle="$1" label="$2"
  local bundle_proxy="$bundle/Contents/Resources/bin/mhost-dns-proxy"
  local executable main

  test -x "$bundle_proxy" || fail "$label 里没有可执行的包内 proxy"
  executable=$(plutil -extract CFBundleExecutable raw -o - "$bundle/Contents/Info.plist")
  main="$bundle/Contents/MacOS/$executable"
  test -x "$main" || fail "$label 的主程序不可执行：$main"

  test "$(lipo -archs "$main")" = "arm64" || fail "$label 的主程序不是 arm64"
  test "$(lipo -archs "$bundle_proxy")" = "arm64" || fail "$label 的包内 proxy 不是 arm64"

  codesign --verify --strict "$bundle_proxy" || fail "$label 的包内 proxy 签名无效"
  # --deep：proxy 是 .app 里的嵌套代码，不递归验的话它自己坏了也发现不了
  codesign --verify --deep --strict "$bundle" || fail "$label 的签名无效"

  "$bundle_proxy" -check >/dev/null || fail "$label 的包内 proxy 自检失败"
}

verify_app "$app" "构建目录里的 app"

# 版本必须与 mygo.json 一致：mygo 把 mygo.json 的 version 写进
# CFBundleVersion 与 CFBundleShortVersionString，对不上说明产物不是这份配置
# 打出来的（改了配置没重新构建，或 Info.plist 被改坏）。
expected_version=$(sed -n 's/^[[:space:]]*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$root/mygo.json" | head -n 1)
[ -n "$expected_version" ] || fail "mygo.json 里读不到 version"
bundle_version=$(plutil -extract CFBundleShortVersionString raw -o - "$app/Contents/Info.plist")
[ "$bundle_version" = "$expected_version" ] ||
  fail "版本不符：Info.plist 是 $bundle_version，mygo.json 是 $expected_version"

# DMG 的文件名带版本（<slug>-<version>-<arch>.dmg）。按版本挑那个镜像，而不是
# 在目录里随便找一个同名文件：构建目录里可能留着上一次构建的 DMG，挑错了就
# 会把旧包当成这次的产物。
dmg=""
for candidate in "$output"/*.dmg; do
  [ -f "$candidate" ] || continue
  case "$(basename "$candidate")" in
  *"$bundle_version"*)
    dmg="$candidate"
    break
    ;;
  esac
done
[ -n "$dmg" ] || fail "找不到版本 $bundle_version 的 .dmg 安装镜像"

# 挂载 DMG，把里面的 app 取出来校验一遍。DMG 可能是旧包、坏包或架构不对的
# 包，只查文件存在的话这些问题一个都发现不了。
#
# 取出 app 再验，而不是直接在挂载点里执行：跟真机验证手册的步骤一致，也免了
# 从只读挂载点跑二进制可能碰到的 Gatekeeper / 权限问题。ditto 与 mygo 打包时
# 一样，保留 bundle 原样，签名不会因为拷贝坏掉。
mount_dir=$(mktemp -d)
extract_dir=$(mktemp -d)
cleanup() {
  hdiutil detach -quiet "$mount_dir" >/dev/null 2>&1 || true
  rmdir "$mount_dir" >/dev/null 2>&1 || true
  rm -rf "$extract_dir" >/dev/null 2>&1 || true
}
trap cleanup EXIT
hdiutil attach -nobrowse -readonly -mountpoint "$mount_dir" "$dmg" >/dev/null ||
  fail "挂载 $dmg 失败"
dmg_app=$(find "$mount_dir" -maxdepth 1 -name '*.app' -type d -print -quit)
[ -n "$dmg_app" ] || fail "DMG 里没有 .app"
extracted_app="$extract_dir/$(basename "$dmg_app")"
ditto "$dmg_app" "$extracted_app" || fail "从 DMG 取出 app 失败"
verify_app "$extracted_app" "DMG 里的 app"
dmg_app_version=$(plutil -extract CFBundleShortVersionString raw -o - "$extracted_app/Contents/Info.plist")
[ "$dmg_app_version" = "$bundle_version" ] ||
  fail "DMG 里的 app 版本是 $dmg_app_version，构建目录里的是 $bundle_version"

# commit 取 checkout 后的 HEAD：workflow_dispatch 时 GITHUB_SHA 是触发分支的
# commit，不是 tag 指向的 commit，记下来会指错构建。
commit=$(git -C "$root" rev-parse HEAD 2>/dev/null || echo "${GITHUB_SHA:-unknown}")
tag="${RELEASE_TAG:-}"
if [ -z "$tag" ]; then
  tag=$(git -C "$root" tag --points-at HEAD 2>/dev/null | head -n 1 || true)
fi
mygo_version=$(go list -m -f '{{.Version}}' github.com/egoist/mygo 2>/dev/null || echo unknown)
{
  printf 'commit=%s\n' "$commit"
  printf 'tag=%s\n' "$tag"
  printf 'app_version=%s\n' "$bundle_version"
  printf 'runner_arch=%s\n' "$(uname -m)"
  printf 'go_version=%s\n' "$(go version)"
  printf 'mygo_version=%s\n' "$mygo_version"
  printf 'app=%s\n' "$(basename "$app")"
  printf 'dmg=%s\n' "$(basename "$dmg")"
} >"$output/build-metadata.txt"
(
  cd "$output"
  shasum -a 256 "$(basename "$dmg")" >SHA256SUMS
)

# tag 的发布线版本与应用包版本是两套编号，不一致是正常的，但记下来，
# 发布说明里两个都写清楚，别让下载文件名和 Release 标题对不上。
if [ -n "$tag" ] && [ "${tag#v}" != "$bundle_version" ]; then
  printf '提示：tag %s 与应用包版本 %s 不同（发布线与应用版本是两套编号）\n' \
    "$tag" "$bundle_version"
fi

printf 'verified app: %s\n' "$app"
printf 'verified DMG: %s\n' "$dmg"
printf 'verified DMG payload: %s\n' "$dmg_app"
