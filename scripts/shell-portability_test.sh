#!/usr/bin/env bash
# shell 脚本的可移植性检查。
#
# macOS 自带的是 bash 3.2，Linux 上是 bash 5。两者对「变量引用后面紧跟一个
# 多字节字符」的解析不一样：bash 3.2 会把这个字符并进变量名——`$var）` 里的
# 变量名变成 `var）`，一个从没赋过值的名字——`set -u` 之下直接报
# "unbound variable"；bash 5 正确地把多字节字符当成普通字符。
#
# 这个坑在本地（Linux）跑不出来，只有 macOS 上才炸。2026-11-30 发
# v0.1.1-alpha 时，发布说明里的 ${signing_identity:+（$signing_identity）}
# 就是这么把发布流水线打断的：打包与校验都过了，生成发布说明时炸掉。
#
# 规矩：变量引用后面紧跟非 ASCII 字符时，写成 ${var}——用花括号把变量名
# 界定清楚，任何版本的 bash 都不会歧义。
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

# 在 C 区域下匹配：[^ -~[:space:]] 就是「非 ASCII 的可见字符」。
#
# 注释里的 $ 不会被展开，不算问题：只放过「整行是注释」的行（行首就是 #），
# 代码行里恰好出现 ":#" 的照样要查出来。
matches=$(LC_ALL=C grep -rnE '\$[A-Za-z_][A-Za-z0-9_]*[^ -~[:space:]]' \
  --include='*.sh' --include='*.yml' scripts tools .github 2>/dev/null |
  grep -vE ':[0-9]+:[[:space:]]*#' || true)

if [ -n "$matches" ]; then
  printf '变量引用后面紧跟了非 ASCII 字符，要写成 ${var}（macOS 的 bash 3.2 会误判）：\n%s\n' \
    "$matches" >&2
  exit 1
fi

printf 'ok   变量引用都用花括号界定（macOS 的 bash 3.2 也不会误判）\n'
