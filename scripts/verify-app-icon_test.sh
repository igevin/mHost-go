#!/usr/bin/env bash
# verify-app-icon.sh 的测试。
#
# 为什么单独测：图标校验最危险的失败模式是"该报错时没报错"——mygo 静默重采样
# 之后，产物里的 icns 依然是合法文件，校验如果只看"文件在不在、有没有图标键"，
# 会一路放行。所以这里逐个把失败场景摆出来，要求脚本真的拦下来。
#
# plutil 是 macOS 自带的，ubuntu 上没有。测试用一个只实现 -extract 的替身，
# 让同一份用例在两个平台跑出同样的结果。
#
# 用法: bash scripts/verify-app-icon_test.sh
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
script="$root/scripts/verify-app-icon.sh"
work=$(mktemp -d)
cleanup() { rm -rf "$work"; }
trap cleanup EXIT

failed=0
passed=0

# --- plutil 替身 -------------------------------------------------------------
mkdir -p "$work/bin"
cat > "$work/bin/plutil" <<'STUB'
#!/usr/bin/env bash
key=""
file=""
while [ $# -gt 0 ]; do
  case "$1" in
    -extract) key="$2"; shift 2 ;;
    raw) shift ;;
    -o) shift 2 ;;
    -) shift ;;
    *) file="$1"; shift ;;
  esac
done
exec python3 - "$key" "$file" <<'PY'
import plistlib, sys
key, path = sys.argv[1], sys.argv[2]
with open(path, "rb") as f:
    data = plistlib.load(f)
value = data.get(key)
if value is None:
    sys.exit(1)
print(value)
PY
STUB
chmod +x "$work/bin/plutil"
export PATH="$work/bin:$PATH"

# --- 造一个 app 包 -----------------------------------------------------------
# make_bundle <目录> <icns 文件> [Info.plist 里的 CFBundleIconFile 值]
make_bundle() {
  local dir="$1" icon="$2" name="${3-AppIcon.icns}"
  mkdir -p "$dir/Contents/Resources"
  if [ -n "$icon" ]; then
    cp "$icon" "$dir/Contents/Resources/AppIcon.icns"
  fi
  if [ -n "$name" ]; then
    cat > "$dir/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleExecutable</key>
	<string>mhost</string>
	<key>CFBundleIconFile</key>
	<string>$name</string>
</dict>
</plist>
PLIST
  else
    cat > "$dir/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleExecutable</key>
	<string>mhost</string>
</dict>
</plist>
PLIST
  fi
}

# 一个"被 mygo 重采样过"的 icns：内容和仓库那份不同，但本身仍是合法 icns。
resampled="$work/resampled.icns"
cp "$root/resources/AppIcon.icns" "$resampled"
printf '\x00' >> "$resampled"

# --- 用例 --------------------------------------------------------------------
check() {
  local name="$1" expect="$2" bundle="$3" want_message="${4:-}"
  local out status
  set +e
  out=$("$script" "$bundle" 2>&1)
  status=$?
  set -e
  if [ "$status" != "$expect" ]; then
    printf 'FAIL %s: exit %s, want %s\n%s\n' "$name" "$status" "$expect" "$out" >&2
    failed=$((failed + 1))
    return
  fi
  if [ -n "$want_message" ] && ! printf '%s' "$out" | grep -q "$want_message"; then
    printf 'FAIL %s: 输出里没有 %s\n%s\n' "$name" "$want_message" "$out" >&2
    failed=$((failed + 1))
    return
  fi
  passed=$((passed + 1))
  printf 'ok   %s\n' "$name"
}

good="$work/good.app"
make_bundle "$good" "$root/resources/AppIcon.icns"
check "图标就是仓库里那份" 0 "$good"

# macOS 约定 CFBundleIconFile 通常省略 .icns 扩展名（写 "AppIcon"），
# mygo 现在写的是带扩展名的 "AppIcon.icns"。两种都得认。
noext="$work/noext.app"
make_bundle "$noext" "$root/resources/AppIcon.icns" "AppIcon"
check "CFBundleIconFile 不带扩展名也要认" 0 "$noext"

swapped="$work/swapped.app"
make_bundle "$swapped" "$resampled"
check "图标被重采样过要拦下" 1 "$swapped" "不是仓库里那份"

missing_key="$work/missing-key.app"
make_bundle "$missing_key" "$root/resources/AppIcon.icns" ""
check "Info.plist 没有 CFBundleIconFile 要拦下" 1 "$missing_key" "CFBundleIconFile"

missing_file="$work/missing-file.app"
mkdir -p "$missing_file/Contents/Resources"
cat > "$missing_file/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<key>CFBundleIconFile</key>
	<string>Other.icns</string>
</dict>
</plist>
PLIST
check "图标文件不存在要拦下" 1 "$missing_file" "没有图标文件"

check "不传参数要拦下" 1 ""

printf '\n%s passed, %s failed\n' "$passed" "$failed"
[ "$failed" -eq 0 ]
