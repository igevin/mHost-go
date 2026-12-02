#!/usr/bin/env bash
set -euo pipefail

# 校验 darwin/arm64 的打包产物。
#
# 校验对象有两份，缺一不可：
#   1. build/darwin-arm64/mHost-go.app —— 构建目录里的 app 包；
#   2. build/darwin-arm64/*.dmg      —— 用户真正下载的东西。
# DMG 以往只查了文件在不在，里面装的是不是好包完全没验。现在挂载 DMG，把
# 里面的 app 取出来再走一遍同样的检查。
#
# 每次校验都会写 build-metadata.txt（构建元数据）与 SHA256SUMS（DMG 校验和），
# 下游的 scripts/publish-release.sh 按 metadata 里记的文件名取产物。

root=$(cd "$(dirname "$0")/.." && pwd)
output="$root/build/darwin-arm64"
app="$output/mHost-go.app"

fail() {
  printf 'verify-darwin-arm64: %s\n' "$*" >&2
  exit 1
}

mount_dir=""
extract_dir=""
cleanup() {
  if [ -n "$mount_dir" ]; then
    hdiutil detach -quiet "$mount_dir" >/dev/null 2>&1 || true
    rmdir "$mount_dir" >/dev/null 2>&1 || true
  fi
  if [ -n "$extract_dir" ]; then
    rm -rf "$extract_dir" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

test "$(uname -s)" = "Darwin" || fail "只能在 macOS 上跑（当前 $(uname -s)）"
test "$(uname -m)" = "arm64" || fail "只能在 arm64 上跑（当前 $(uname -m)）"
test -d "$app" || fail "缺少应用包 $app"

# 签名方式必须是 ad-hoc：签名里不能带证书。
#
# 用证书签过的包，Gatekeeper 会按「未公证的第三方开发者应用」处理，提示
# 「Apple 无法检查是否包含恶意软件」，双击 DMG 就被拦下。ad-hoc 签名的
# 包走的是温和的提示，与参照项目 mHost 一致。判定交给
# scripts/check-signing-mode.sh，那边的判定逻辑有单测覆盖。
#
# 公开证书指纹那套校验已经下线：自签名证书不再接进发布链路。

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

  # 签名方式必须是 ad-hoc：签名里带证书的话，Gatekeeper 会按「未公证的
  # 第三方开发者应用」拦截，用户看到的是「Apple 无法检查是否包含恶意软件」。
  "$root/scripts/check-signing-mode.sh" adhoc "$bundle" "$label" ||
    fail "$label 的签名方式不对：见上面的 check-signing-mode 输出"

  "$bundle_proxy" -check >/dev/null || fail "$label 的包内 proxy 自检失败"

  # 图标必须是仓库里那份手写的 AppIcon.icns。mygo 的 macos.icon 配置一旦失效，
  # 打包不会报错，只会静默换成重采样过的版本（没有 16×16）。
  "$root/scripts/verify-app-icon.sh" "$bundle" ||
    fail "$label 的图标校验没过：见上面的 verify-app-icon 输出"
}

verify_app "$app" "构建目录里的 app"

# 读一个 bundle 的 Info.plist 字段。读不到就返回空，不让 plutil 的报错把脚本
# 直接打断（那样连中文提示都看不到）。
read_plist() {
  plutil -extract "$2" raw -o - "$1/Contents/Info.plist" 2>/dev/null || true
}

# 版本必须与 mygo.json 一致：mygo 把 mygo.json 的 version 写进 CFBundleVersion
# 与 CFBundleShortVersionString，对不上说明产物不是这份配置打出来的（改了配置
# 没重新构建，或 Info.plist 被改坏）。
expected_version=$(sed -n 's/^[[:space:]]*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$root/mygo.json" | head -n 1)
[ -n "$expected_version" ] || fail "mygo.json 里读不到 version"

bundle_version=$(read_plist "$app" CFBundleVersion)
short_version=$(read_plist "$app" CFBundleShortVersionString)
[ -n "$bundle_version$short_version" ] || fail "$app 的 Info.plist 里没有版本字段"

# 两个字段 mygo 都写成 mygo.json 的 version，哪个对上都算数：万一以后 mygo 对
# 其中一个做了归一化（比如 pre-release 后缀留在 CFBundleVersion、
# ShortVersionString 只留数字），不该让打包流水线恒红。两个都不是配置里的版本，
# 才说明产物不是这份配置打出来的。
if [ "$bundle_version" = "$expected_version" ]; then
  app_version="$bundle_version"
elif [ "$short_version" = "$expected_version" ]; then
  app_version="$short_version"
else
  fail "版本不符：期望 ${expected_version}，Info.plist 里是 CFBundleVersion=$bundle_version / CFBundleShortVersionString=$short_version"
fi
if [ "$bundle_version" != "$short_version" ]; then
  printf '提示：Info.plist 的 CFBundleVersion(%s) 与 CFBundleShortVersionString(%s) 不一致\n' \
    "$bundle_version" "$short_version"
fi

# 找 DMG：优先挑文件名带版本的（mygo 的命名是 <slug>-<version>-<arch>.dmg）。
# 但文件名是 mygo 的约定，不是本仓库的约定，所以放宽：目录里只有一个 .dmg 就
# 用它，靠挂载后比对版本确认是不是这次的产物；多个又都匹配不上版本，才算歧义。
dmg=""
first=""
count=0
for candidate in "$output"/*.dmg; do
  [ -f "$candidate" ] || continue
  count=$((count + 1))
  [ -n "$first" ] || first="$candidate"
  case "$(basename "$candidate")" in
  *"$app_version"*)
    [ -n "$dmg" ] || dmg="$candidate"
    ;;
  esac
done
[ "$count" -gt 0 ] || fail "找不到 .dmg 安装镜像"
if [ -z "$dmg" ]; then
  if [ "$count" -eq 1 ]; then
    dmg="$first"
  else
    fail "有 $count 个 .dmg，没有一个的文件名带版本 ${app_version}，不知道该发哪个"
  fi
fi

# DMG 不能带证书签名。
#
# 用户下载的是 DMG，双击它就可能被 Gatekeeper 拦。带证书的 DMG（我们自己的
# 自签名证书也不行）会被按「未公证的第三方应用」处理，提示「Apple 无法检查
# 是否包含恶意软件」，用户连镜像都挂载不了。参照项目 mHost 的 DMG 根本没
# 签——mygo 在 ad-hoc 模式下也不签 DMG，所以这里允许「未签名」。
"$root/scripts/check-signing-mode.sh" no-cert "$dmg" "DMG" ||
  fail "DMG 的签名方式不对：见上面的 check-signing-mode 输出"

# 挂载 DMG，把里面的 app 取出来校验一遍。DMG 可能是旧包、坏包或架构不对的
# 包，只查文件存在的话这些问题一个都发现不了。
#
# 取出 app 再验，而不是直接在挂载点里执行：跟真机验证手册的步骤一致，也免了
# 从只读挂载点跑二进制可能碰到的 Gatekeeper / 权限问题。ditto 与 mygo 打包时
# 一样，保留 bundle 原样，签名不会因为拷贝坏掉。
mount_dir=$(mktemp -d)
extract_dir=$(mktemp -d)
hdiutil attach -nobrowse -readonly -mountpoint "$mount_dir" "$dmg" >/dev/null ||
  fail "挂载 $dmg 失败"
dmg_app=$(find "$mount_dir" -name '*.app' -type d -print -quit)
[ -n "$dmg_app" ] || fail "DMG 里没有 .app"
extracted_app="$extract_dir/$(basename "$dmg_app")"
ditto "$dmg_app" "$extracted_app" || fail "从 DMG 取出 app 失败"
verify_app "$extracted_app" "DMG 里的 app"
# 镜像里的版本必须跟构建目录里的一致：否则发出去的是另一个版本的包。
dmg_bundle_version=$(read_plist "$extracted_app" CFBundleVersion)
dmg_short_version=$(read_plist "$extracted_app" CFBundleShortVersionString)
if [ "$dmg_bundle_version" != "$app_version" ] && [ "$dmg_short_version" != "$app_version" ]; then
  fail "DMG 里的 app 版本是 $dmg_bundle_version / ${dmg_short_version}，构建目录里的是 $app_version"
fi

# commit 取 checkout 后的 HEAD：workflow_dispatch 时 GITHUB_SHA 是触发分支的
# commit，不是 tag 指向的 commit，记下来会指错构建。
commit=$(git -C "$root" rev-parse HEAD 2>/dev/null || echo "${GITHUB_SHA:-unknown}")
tag="${RELEASE_TAG:-}"
if [ -z "$tag" ]; then
  tag=$(git -C "$root" tag --points-at HEAD 2>/dev/null | head -n 1 || true)
fi
mygo_version=$(go list -m -f '{{.Version}}' github.com/egoist/mygo 2>/dev/null || echo unknown)

# 签名信息要记进 metadata：发布说明里要写清楚这个包是怎么签的，用户看到
# 的提示语也取决于它（ad-hoc → 温和的「无法验证开发者」；带证书 →
# 「Apple 无法检查是否包含恶意软件」）。
signing=adhoc
signing_identity=""

{
  printf 'commit=%s\n' "$commit"
  printf 'tag=%s\n' "$tag"
  printf 'app_version=%s\n' "$app_version"
  printf 'runner_arch=%s\n' "$(uname -m)"
  printf 'go_version=%s\n' "$(go version)"
  printf 'mygo_version=%s\n' "$mygo_version"
  printf 'app=%s\n' "$(basename "$app")"
  printf 'dmg=%s\n' "$(basename "$dmg")"
  printf 'signing=%s\n' "$signing"
  printf 'signing_identity=%s\n' "$signing_identity"
} >"$output/build-metadata.txt"
(
  cd "$output"
  shasum -a 256 "$(basename "$dmg")" >SHA256SUMS
)

# tag 的发布线版本与应用包版本必须一致：发布脚本会拿 tag 去掉 v 前缀后与
# mygo.json 的 version 比对，不一致直接拒绝发布。这里只提醒，不拦——
# 真正的门禁在 publish 步骤（产物都打完了才拦就晚了，这里早一步提醒）。
if [ -n "$tag" ] && [ "${tag#v}" != "$app_version" ]; then
  printf '警告：tag %s 与应用包版本 %s 不一致，发布步骤会拒绝发布\n' \
    "$tag" "$app_version"
fi

printf 'verified app: %s\n' "$app"
printf 'verified DMG: %s\n' "$dmg"
printf 'verified DMG payload: %s\n' "$dmg_app"
