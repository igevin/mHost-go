#!/usr/bin/env bash
# 校验 .app 包里的图标是不是仓库里那份手写的 AppIcon.icns。
#
# 为什么要有这个检查：mygo 的 macos.icon 配置一旦被去掉或写错，打包**不会报错**。
# 它会静默退回用 resources/icon.png 重新采样生成一个 .icns —— 那个版本只有 8 个
# 条目（ic11/ic12/ic07/ic13/ic08/ic14/ic09/ic10），没有 16×16，小尺寸下会糊；
# 而仓库里手写的那份有 13 个条目（多出 ic04/ic05/icp4/icp5/icp6）。
#
# 构建照常成功、产物照常发出去，只有图标悄悄降级了 —— 这种问题靠人眼看
# Release 页面是看不出来的，必须在校验里挡住。
#
# 判据是校验和：产物里的 icns 必须与仓库里的 resources/AppIcon.icns 逐字节
# 相同。逐字节比而不是"看条目数"，是因为条目数只能证明是手写的那份，
# 证明不了它是**当前**这份 —— 用旧图标打包也会蒙混过关。
#
# 用法: scripts/verify-app-icon.sh <app bundle 路径>
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
bundle=${1:-}

fail() {
  printf 'verify-app-icon: %s\n' "$*" >&2
  exit 1
}

[ -n "$bundle" ] || fail "用法: $(basename "$0") <app bundle>"
[ -d "$bundle/Contents/Resources" ] || fail "$bundle 不像一个 app 包：没有 Contents/Resources"

# macOS 自带 shasum，Linux 只有 sha256sum，两个都要能跑 —— 这个脚本的测试
# 在 ubuntu 上跑（scripts/verify-app-icon_test.sh）。
sha256() {
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    sha256sum "$1" | awk '{print $1}'
  fi
}

# Info.plist 里 CFBundleIconFile 指向的文件必须存在。
# 用 plutil 而不是 grep：plist 是 XML，但键的顺序与转义由生成器决定，grep 不可靠。
icon_name=$(plutil -extract CFBundleIconFile raw -o - "$bundle/Contents/Info.plist" 2>/dev/null || true)
[ -n "$icon_name" ] || fail "$bundle 的 Info.plist 里没有 CFBundleIconFile"

# CFBundleIconFile 按 macOS 约定通常省略扩展名（写 "AppIcon"，系统自己补
# ".icns"），mygo 现在写的是带扩展名的 "AppIcon.icns"。两种都得认 ——
# 只认一种的话，另一种形态的产物会让发布流水线恒红，而图标其实完全正确。
icon_path=""
for candidate in "$bundle/Contents/Resources/$icon_name" "$bundle/Contents/Resources/$icon_name.icns"; do
  if [ -f "$candidate" ]; then
    icon_path="$candidate"
    break
  fi
done
[ -n "$icon_path" ] || fail "$bundle 里没有图标文件 $icon_name"

# 必须是仓库里那份，而不是 mygo 自动重采样的。
repo_icon="$root/resources/AppIcon.icns"
[ -f "$repo_icon" ] || fail "仓库里缺少 $repo_icon"

want=$(sha256 "$repo_icon")
got=$(sha256 "$icon_path")
[ "$want" = "$got" ] ||
  fail "$bundle 的图标（${got}）不是仓库里那份（${want}）：mygo 可能重采样过，16×16 会丢"

# 把实际对上的文件名也打出来：macOS 阶段跑的时候，日志里能看到
# CFBundleIconFile 的取值与它对应的资源文件名，契约是否一致一眼可见。
printf 'verified app icon: %s -> %s\n' "$icon_name" "$(basename "$icon_path")"
