#!/usr/bin/env bash
# 把自签名的代码签名证书导入钥匙串，并打印 identity 名字。
#
# 为什么需要这个脚本：
#
#   我们的发布包用一张自签名的代码签名证书签名（见 scripts/create-signing-cert.sh）。
#   自签名证书不是 Apple 发的，Gatekeeper 不认它，浏览器下载的包第一次打开
#   仍会被拦（弹「Apple 无法验证…」）。它换来的是两件实在的东西：
#     1. 签名身份稳定：ad-hoc 签名的 designated requirement 里带的是构建
#        哈希，每换一个版本 macOS 就当成新应用，用户在「隐私与安全性」里授
#        过的权限全部作废。用固定证书签名，requirement 只含证书，换版本也
#        还是「同一个应用」，权限不丢。
#     2. 用户信任这张证书后，钥匙串里认得这个开发者，拦截会少很多。
#
#   证书私钥只放在 GitHub Secrets（MACOS_SIGNING_P12）里，绝不进仓库；
#   仓库里只放公开证书（resources/signing/），用户拿它装进自己的钥匙串。
#
# 用法：
#   MACOS_SIGNING_P12_FILE=... MACOS_SIGNING_PASSWORD=... scripts/import-signing-cert.sh [--ci]
#
# 环境变量：
#   MACOS_SIGNING_P12_FILE  P12 文件路径
#   MACOS_SIGNING_P12       P12 的 base64 内容（CI 从 secret 读，优先于文件）
#   MACOS_SIGNING_PASSWORD  P12 密码
#   MACOS_SIGNING_CERT_DIR  公开证书目录，默认 resources/signing
#
# stdout 只输出 identity 名字（workflow 捕获成 MACOS_SIGNING_IDENTITY），
# 其余信息一律走 stderr。
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

cert_dir="${MACOS_SIGNING_CERT_DIR:-$root/resources/signing}"
cert_name="mHost-go-code-signing"

ci_mode=false
keychain=""
while [ $# -gt 0 ]; do
  case "$1" in
  --ci)
    ci_mode=true
    shift
    ;;
  --keychain)
    [ $# -ge 2 ] || {
      printf 'import-signing-cert: --keychain 后面要跟钥匙串名\n' >&2
      exit 2
    }
    keychain="$2"
    shift 2
    ;;
  -h | --help)
    sed -n '2,/^set -euo/p' "$0" | sed 's/^# \{0,1\}//'
    exit 0
    ;;
  *)
    printf 'import-signing-cert: 不认识的参数 %s\n' "$1" >&2
    exit 2
    ;;
  esac
done

die() {
  printf 'import-signing-cert: %s\n' "$*" >&2
  exit 1
}

# base64 解码。macOS 自带的是 BSD 版 base64，解码参数是 -D；GNU 版是
# --decode。先探一下用哪个，别写死。
decode_base64() {
  if printf '' | base64 --decode >/dev/null 2>&1; then
    base64 --decode
  else
    base64 -D
  fi
}

# --- 找到证书 ---------------------------------------------------------------
p12_file="${MACOS_SIGNING_P12_FILE:-}"
tmp_p12=""
cleanup() {
  if [ -n "$tmp_p12" ]; then
    rm -f "$tmp_p12"
  fi
}
trap cleanup EXIT

if [ -z "$p12_file" ] && [ -n "${MACOS_SIGNING_P12:-}" ]; then
  tmp_p12=$(mktemp)
  if ! printf '%s' "$MACOS_SIGNING_P12" | decode_base64 >"$tmp_p12"; then
    die "MACOS_SIGNING_P12 不是合法的 base64"
  fi
  p12_file="$tmp_p12"
fi

[ -n "$p12_file" ] ||
  die "找不到签名证书：给 MACOS_SIGNING_P12_FILE（文件）或 MACOS_SIGNING_P12（base64）"
[ -f "$p12_file" ] || die "签名证书文件不存在：$p12_file"

password="${MACOS_SIGNING_PASSWORD:-}"
[ -n "$password" ] ||
  die "缺少 MACOS_SIGNING_PASSWORD：CI 里没有人能回答交互式提示"

# --- 导入钥匙串 -------------------------------------------------------------
if [ "$ci_mode" = true ]; then
  # CI 用一次性钥匙串：runner 是临时的，不用管清理；本地误用 --ci 时
  # 下次同名钥匙串会被先删掉重建。
  keychain="${keychain:-mhost-go-signing}"
  security delete-keychain "$keychain" >/dev/null 2>&1 || true
  security create-keychain -p "$password" "$keychain"
  # codesign 只在钥匙串搜索列表里找 identity，新建的钥匙串不在列表里就
  # 签不了（报找不到指定的 identity）。CI 里没有别的东西要用，把列表换成
  # 只有这个钥匙串。
  security list-keychains -d user -s "$keychain"
  security set-keychain-settings -t 3600 "$keychain"
  security unlock-keychain -p "$password" "$keychain"
  target="$keychain"
else
  target=$(security default-keychain | tr -d '"')
  # default-keychain 偶尔输出空（钥匙串刚被删掉等），退回到登录钥匙串的默认路径
  [ -n "$target" ] || target="$HOME/Library/Keychains/login.keychain-db"
  [ -n "$target" ] || die "拿不到默认钥匙串"
fi

# -T 把私钥的使用授权给 codesign 与 security：不加的话 codesign 会在
# 钥匙串授权对话框上等人回答，CI 里没人能点，构��就卡死在那儿。
security import "$p12_file" -k "$target" -P "$password" \
  -T /usr/bin/codesign -T /usr/bin/security
security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$password" "$target"
security unlock-keychain -p "$password" "$target"

# --- 找出 identity ----------------------------------------------------------
# find-identity 的输出形如： 1) 0123ABCD... "mHost-go Code Signing"
# 用 sed 取第一行的引号内容。不用 head -n 1：head 先退出会让 security 写下一行
# 时收到 EPIPE 而非零退出，脚本开了 pipefail，整条命令就失败了。
identities=$(security find-identity -v -p codesigning "$target")
identity=$(printf '%s\n' "$identities" | sed -n '1s/.*"\(.*\)"$/\1/p')
[ -n "$identity" ] || die "钥匙串里没有可用的代码签名 identity（导入的证书可能不是代码签名用途）"

# --- 核对证书是不是仓库里公开的那张 -----------------------------------------
# secret 里换了证书、仓库里的公开证书没换的话，用户装的是另一张：签名与
# 信任对不上，Gatekeeper 照样拦。这一步把这种不一致挡在发布之前。
published="$cert_dir/$cert_name.sha1"
[ -f "$published" ] || die "找不到公开证书指纹 $published"

expected=$(tr -d ' \r\n:' <"$published" | tr '[:lower:]' '[:upper:]')
[ -n "$expected" ] || die "公开证书指纹文件是空的：$published"

actual=$(security find-certificate -c "$identity" -Z "$target" |
  grep -oE '[0-9A-Fa-f]{40}' | sed -n '1p' | tr '[:lower:]' '[:upper:]')
[ -n "$actual" ] || die "拿不到导入证书的指纹"
if [ "$actual" != "$expected" ]; then
  die "导入的证书与仓库公开的证书不是同一张（指纹对不上）：导入的是 $actual，公开的是 $expected"
fi

printf '已导入签名证书：%s（指纹 %s）\n' "$identity" "$actual" >&2
printf '%s\n' "$identity"
