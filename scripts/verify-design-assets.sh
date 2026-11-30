#!/usr/bin/env bash
# verify-design-assets.sh —— design/logo 目录的自洽性检查。
#
# 为什么要有它：design/logo 下面大半个是生成物。生成规则一旦和页面引用对不上，
# 就会出现两种编译器发现不了的坏状态——
#   1. 页面引用了已经不存在的 PNG，对比页开出来是破图；
#   2. 仓库里躺着没人引用的文件（死文件），目录只会越滚越大。
# 这两条都只能靠专门检查拦。
#
# 三条规则：
#   1. design/logo 下的 HTML 引用的本地文件必须都在（不破图）；
#   2. design/logo/svg/ 下不允许有被 git 跟踪的 .svg（SVG 是 concepts.py 的生成物）；
#   3. design/logo/svg/ 下每个被跟踪的 .png 都必须被 HTML 引用到（不留死文件）。
#
# 第 2 条只查"被跟踪的"：SVG 是本地生成物，跑一次 build_assets.py 就会在
# 工作区里出现，.gitignore 之后它们只是本地文件，不该因此报错。
#
# 用法: bash scripts/verify-design-assets.sh [--root <仓库根目录>]
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
while [ $# -gt 0 ]; do
  case "$1" in
    --root) root="$2"; shift 2 ;;
    -h|--help) sed -n '2,20p' "$0"; exit 0 ;;
    *) printf '未知参数: %s\n' "$1" >&2; exit 2 ;;
  esac
done
root=$(cd "$root" && pwd)
design="$root/design/logo"

if [ ! -d "$design" ]; then
  printf '找不到 design/logo 目录: %s\n' "${design}" >&2
  exit 1
fi

if ! git -C "$root" rev-parse --git-dir >/dev/null 2>&1; then
  printf '不是 git 仓库，无法核对被跟踪的文件: %s\n' "${root}" >&2
  exit 1
fi

failed=0
work=$(mktemp -d)
cleanup() { rm -rf "$work"; }
trap cleanup EXIT
refs="$work/refs"

# HTML 里引用的本地资源，统一记成相对于 design/logo 的路径。
: > "$refs"

# --- 规则 1：引用不能断 -------------------------------------------------------
for html in "$design"/*.html; do
  [ -e "$html" ] || continue
  dir=$(dirname "$html")
  while IFS= read -r ref; do
    [ -n "$ref" ] || continue
    case "$ref" in
      http://*|https://*|//*|data:*|mailto:*|javascript:*|\#*) continue ;;
    esac
    if [ ! -e "$dir/${ref#./}" ]; then
      printf '引用了不存在的文件: %s -> %s\n' "$(basename "$html")" "${ref}" >&2
      failed=$((failed + 1))
      continue
    fi
    # 相对于 design/logo 的路径，规则 3 要用。
    prefix=${dir#"$design"}
    prefix=${prefix#/}
    if [ -n "$prefix" ]; then
      printf '%s/%s\n' "$prefix" "${ref#./}" >> "$refs"
    else
      printf '%s\n' "${ref#./}" >> "$refs"
    fi
  done < <(grep -ohE '(src|href)="[^"]+"' "$html" 2>/dev/null |
    sed -E 's/^[a-zA-Z]+="//; s/"$//' || true)
done

# --- 规则 2：SVG 是生成物，不入库 ---------------------------------------------
tracked_svg=$(git -C "$root" ls-files -- 'design/logo/svg/*.svg')
if [ -n "$tracked_svg" ]; then
  printf 'design/logo/svg/ 下有被跟踪的 SVG（生成物不该入库）:\n%s\n' "$tracked_svg" >&2
  failed=$((failed + 1))
fi

# --- 规则 3：svg/ 下不留没人引用的 PNG ----------------------------------------
tracked_png=$(git -C "$root" ls-files -- 'design/logo/svg/*.png')
for png in $tracked_png; do
  rel=${png#"design/logo/"}
  if ! grep -qxF "$rel" "$refs"; then
    printf '死文件: %s 没有被任何 HTML 引用\n' "${png}" >&2
    failed=$((failed + 1))
  fi
done

if [ "$failed" -ne 0 ]; then
  printf '\ndesign/logo 自洽性检查未通过，共 %s 项问题\n' "$failed" >&2
  exit 1
fi

printf 'ok   design/logo 自洽（引用不断、SVG 未入库、无死文件）\n'
