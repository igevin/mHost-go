#!/usr/bin/env bash
# verify-design-assets.sh 的测试。
#
# 为什么单独测：这个检查最危险的失败模式是"该报错时没报错"。design/logo 里
# 大半是生成物，规则一旦悄悄失效，破图和死文件就会重新长回来，而编译器、
# go test、打包流程一个都发现不了。
#
# 所以这里逐个把失败场景摆出来：每条规则都要能在坏输入上真的报错，
# 在好输入上真的放行。
#
# 用法: bash scripts/verify-design-assets_test.sh
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
script="$root/scripts/verify-design-assets.sh"
work=$(mktemp -d)
cleanup() { rm -rf "$work"; }
trap cleanup EXIT

failed=0
passed=0

# 造一个最小仓库：design/logo/index.html + 两个被引用的 PNG
make_repo() {
  local dir="$1"
  mkdir -p "$dir/design/logo/svg"
  cat > "$dir/design/logo/index.html" <<'HTML'
<!doctype html>
<meta charset="utf-8">
<div class="grid">
  <div class="card">
    <div class="hero"><img class="big" src="svg/app-x.png"></div>
    <div class="tray"><img src="svg/tray-x.png"><span>托盘</span></div>
  </div>
</div>
HTML
  printf 'png' > "$dir/design/logo/svg/app-x.png"
  printf 'png' > "$dir/design/logo/svg/tray-x.png"
  git -C "$dir" init -q
  git -C "$dir" add -A
}

check() {
  local name="$1" expect="$2" repo="$3" want_message="${4:-}"
  local out status
  set +e
  out=$("$script" --root "$repo" 2>&1)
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

# --- 场景 1：一切正常，放行 ---------------------------------------------------
good="$work/good"
make_repo "$good"
check "引用齐全的仓库要放行" 0 "$good" "ok"

# --- 场景 2：页面引用了不存在的文件，要拦下 -----------------------------------
broken="$work/broken"
make_repo "$broken"
cat >> "$broken/design/logo/index.html" <<'HTML'
<div class="hero"><img src="svg/gone.png"></div>
HTML
check "引用断链要拦下" 1 "$broken" "引用了不存在的文件"

# --- 场景 3：SVG 被跟踪入库，要拦下 -------------------------------------------
tracked_svg="$work/tracked-svg"
make_repo "$tracked_svg"
printf '<svg xmlns="http://www.w3.org/2000/svg"/>' > "$tracked_svg/design/logo/svg/app-x.svg"
git -C "$tracked_svg" add -A
check "SVG 入库要拦下" 1 "$tracked_svg" "被跟踪的 SVG"

# --- 场景 4：没人引用的 PNG（死文件），要拦下 ---------------------------------
dead="$work/dead"
make_repo "$dead"
printf 'png' > "$dead/design/logo/svg/dead-one.png"
git -C "$dead" add -A
check "死文件要拦下" 1 "$dead" "死文件"

# --- 场景 5：外链不算断链 ------------------------------------------------------
external="$work/external"
make_repo "$external"
cat >> "$external/design/logo/index.html" <<'HTML'
<link rel="stylesheet" href="https://example.com/a.css">
<a href="#anchor">跳</a>
<img src="data:image/png;base64,iVBORw0KGgo=">
HTML
check "外链与锚点不算断链" 0 "$external" "ok"

# --- 场景 6：不是 git 仓库要拦下（不是悄悄放行） -------------------------------
plain="$work/plain"
make_repo "$plain"
rm -rf "$plain/.git"
check "不是 git 仓库要拦下" 1 "$plain" "不是 git 仓库"

printf '\n%s passed, %s failed\n' "$passed" "$failed"
[ "$failed" -eq 0 ]
