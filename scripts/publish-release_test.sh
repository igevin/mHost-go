#!/usr/bin/env bash
# publish-release.sh 的单测：预发布与正式版的判定、Release 说明的措辞。
#
# 这个脚本最危险的失败模式是"该报错时没报错"：prerelease 标志判错，Alpha
# 会抢正式版的 Latest 标记（或者反过来，正式版被当成预发布藏起来）。
# 只靠真发版时才会跑到，所以在这里用替身把判定逻辑单独钉住。
#
# 用法：bash scripts/publish-release_test.sh

set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

failures=0

# shellcheck source=/dev/null
source scripts/publish-release.sh

check() {
  local what="$1" expected="$2" actual="$3"
  if [ "$expected" = "$actual" ]; then
    printf 'ok   %s\n' "$what"
  else
    printf 'FAIL %s：期望 %q，实际 %q\n' "$what" "$expected" "$actual"
    failures=$((failures + 1))
  fi
}

# 预发布判定：tag 带预发布后缀算预发布，纯数字版本算正式版。
check "v0.1.2 不是预发布" "no" \
  "$(is_prerelease_tag v0.1.2 && echo yes || echo no)"
check "v0.1.2-alpha 是预发布" "yes" \
  "$(is_prerelease_tag v0.1.2-alpha && echo yes || echo no)"
check "v0.1.2-rc.1 是预发布" "yes" \
  "$(is_prerelease_tag v0.1.2-rc.1 && echo yes || echo no)"
check "v1.0.0 不是预发布" "no" \
  "$(is_prerelease_tag v1.0.0 && echo yes || echo no)"

# 说明措辞：预发布说预发布，正式版说正式版，且两边都点明 ad-hoc 未公证。
pre_note=$(release_kind_note v0.1.2-alpha)
stable_note=$(release_kind_note v0.1.2)

case "$pre_note" in
  *"预发布"*) printf 'ok   预发布说明写了预发布\n' ;;
  *) printf 'FAIL 预发布说明没写预发布：%s\n' "$pre_note"; failures=$((failures + 1)) ;;
esac
case "$stable_note" in
  *"正式版"*) printf 'ok   正式版说明写了正式版\n' ;;
  *) printf 'FAIL 正式版说明没写正式版：%s\n' "$stable_note"; failures=$((failures + 1)) ;;
esac
case "$stable_note" in
  *"ad-hoc"*) printf 'ok   正式版说明也点明 ad-hoc 未公证\n' ;;
  *) printf 'FAIL 正式版说明没提 ad-hoc：%s\n' "$stable_note"; failures=$((failures + 1)) ;;
esac

# 版本比较：决定补发旧 tag 时要不要抢 Latest 标记。
check "v0.1.2 >= v0.1.1" "yes" \
  "$(version_ge v0.1.2 v0.1.1 && echo yes || echo no)"
check "v0.1.2 >= v0.1.2" "yes" \
  "$(version_ge v0.1.2 v0.1.2 && echo yes || echo no)"
check "v0.1.2 >= v0.2.0" "no" \
  "$(version_ge v0.1.2 v0.2.0 && echo yes || echo no)"
check "v0.1.10 >= v0.1.9" "yes" \
  "$(version_ge v0.1.10 v0.1.9 && echo yes || echo no)"
check "v0.1.2 >= v0.1.2-alpha" "yes" \
  "$(version_ge v0.1.2 v0.1.2-alpha && echo yes || echo no)"
check "v0.1.2-alpha >= v0.1.2" "no" \
  "$(version_ge v0.1.2-alpha v0.1.2 && echo yes || echo no)"
check "v1.0.0 >= v0.9.9" "yes" \
  "$(version_ge v1.0.0 v0.9.9 && echo yes || echo no)"

if [ "$failures" -ne 0 ]; then
  printf '%s 个检查失败\n' "$failures" >&2
  exit 1
fi
printf 'publish-release 的判定逻辑检查通过\n'
