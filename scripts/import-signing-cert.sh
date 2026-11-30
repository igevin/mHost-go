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
# --decode。挨个试，哪个解出来是对的用哪个。
#
# 光「解出来不报错」不够：解错了（比如参数用错、文件被截断）也会得到一个
# 看着正常的文件，等到 security import 才报 "Unknown format in import"，
# 那时已经看不出真正的原因了。所以解完要检查开头是不是 DER 的 0x30。
decode_p12() {
  local data="$1" out="$2" decoder
  for decoder in "base64 --decode" "base64 -D" "openssl base64 -d"; do
    # shellcheck disable=SC2086 # decoder 就是要拆成几个词
    if printf '%s' "$data" | $decoder >"$out" 2>/dev/null && [ -s "$out" ]; then
      if [ "$(od -An -tx1 -N1 "$out" | tr -d ' \n')" = "30" ]; then
        return 0
      fi
    fi
  done
  return 1
}

# --- 找到证书 ---------------------------------------------------------------
p12_file="${MACOS_SIGNING_P12_FILE:-}"
tmp_p12=""
tmpdir=$(mktemp -d)
cleanup() {
  if [ -n "$tmp_p12" ]; then
    rm -f "$tmp_p12"
  fi
  rm -rf "$tmpdir"
}
trap cleanup EXIT

if [ -z "$p12_file" ] && [ -n "${MACOS_SIGNING_P12:-}" ]; then
  tmp_p12=$(mktemp)
  decode_p12 "$MACOS_SIGNING_P12" "$tmp_p12" ||
    die "MACOS_SIGNING_P12 不是合法的 base64"
  p12_file="$tmp_p12"
fi

[ -n "$p12_file" ] ||
  die "找不到签名证书：给 MACOS_SIGNING_P12_FILE（文件）或 MACOS_SIGNING_P12（base64）"
[ -f "$p12_file" ] || die "签名证书文件不存在：$p12_file"

password="${MACOS_SIGNING_PASSWORD:-}"
[ -n "$password" ] ||
  die "缺少 MACOS_SIGNING_PASSWORD：CI 里没有人能回答交互式提示"

# 取钥匙串里某张证书的 SHA-1 指纹（40 位十六进制，不带冒号）。
#
# 优先用 PEM + openssl 算：security find-certificate -Z 打印的格式在不同
# 系统版本上不一样（有带冒号的、有不带的），拿正则去抠「连续 40 位十六
# 进制」在带冒号的格式上必然抠不出来。从 PEM 算没有这个歧义。
# 拿不到 PEM 时再从 -Z 的输出里解析，冒号与大小写都归一。
cert_fingerprint() {
  local name="$1" bundle="$2" pem fp
  if command -v openssl >/dev/null 2>&1; then
    pem=$(security find-certificate -c "$name" -p "$bundle" 2>/dev/null || true)
    if printf '%s' "$pem" | grep -q "BEGIN CERTIFICATE"; then
      fp=$(printf '%s\n' "$pem" | openssl x509 -noout -fingerprint -sha1 2>/dev/null |
        sed 's/.*=//' | tr -d ':\r\n ' | tr '[:lower:]' '[:upper:]')
      if [ -n "$fp" ]; then
        printf '%s' "$fp"
        return 0
      fi
    fi
  fi
  security find-certificate -c "$name" -Z "$bundle" 2>/dev/null |
    sed -n 's/.*[Hh][Aa][Ss][Hh][[:space:]]*[:=][[:space:]]*//p' | sed -n '1p' |
    tr -d ':\r\n ' | tr '[:lower:]' '[:upper:]'
}

# --- 导入钥匙串 -------------------------------------------------------------
#
# 这个脚本的 stdout 只输出 identity 名字（workflow 用 $(...) 捕获），所以
# 下面每条 security 命令的输出都要赶到 stderr：security 自己的提示
# （「1 certificate imported.」、钥匙串列表、钥匙串路径）都是 stdout，
# 混进来会让捕获到的 identity 变成多行垃圾。
if [ "$ci_mode" = true ]; then
  # CI 用一次性钥匙串：runner 是临时的，不用管清理；本地误用 --ci 时
  # 下次同名钥匙串会被先删掉重建。
  keychain="${keychain:-mhost-go-signing}"
  security delete-keychain "$keychain" >/dev/null 2>&1 || true
  security create-keychain -p "$password" "$keychain" >&2
  # codesign 只在钥匙串搜索列表里找 identity，新建的钥匙串不在列表里就
  # 签不了（报找不到指定的 identity）。CI 里没有别的东西要用，把列表换成
  # 只有这个钥匙串。
  security list-keychains -d user -s "$keychain" >&2
  security set-keychain-settings -t 3600 "$keychain" >&2
  security unlock-keychain -p "$password" "$keychain" >&2
  target="$keychain"
else
  target=$(security default-keychain | tr -d '"')
  # default-keychain 偶尔输出空（钥匙串刚被删掉等），退回到登录钥匙串的默认路径
  [ -n "$target" ] || target="$HOME/Library/Keychains/login.keychain-db"
  [ -n "$target" ] || die "拿不到默认钥匙串"
fi

# -T 把私钥的使用授权给 codesign 与 security：不加的话 codesign 会在
# 钥匙串授权对话框上等人回答，CI 里没人能点，构建就卡死在那儿。
# 导入内容。先直接导 P12：私钥与证书在同一个包里，macOS 才会把它们配成
# 一个 identity（分开导入的话，证书与私钥配不上对，find-identity 找不到
# 带私钥的 identity）。拆成 PEM 单独导入留作兜底：macOS 的 security 对
# PKCS#12 的支持有限，有些格式读不了。
#
# 诊断信息要打出来：导入失败时，security 只会说一句「格式不认识」，不打印
# 文件长什么样、能不能被 openssl 解析，根本看不出是哪一步坏了。
printf '导入的证书文件：%s（%s 字节，开头 %s）\n' \
  "$p12_file" "$(wc -c <"$p12_file" | tr -d ' ')" \
  "$(od -An -tx1 -N8 "$p12_file" | tr -s ' ' | sed 's/^ //')" >&2
if command -v openssl >/dev/null 2>&1; then
  if openssl pkcs12 -info -in "$p12_file" -passin "pass:$password" -nokeys -nocerts >/dev/null 2>&1; then
    printf 'openssl 能解析这个 P12\n' >&2
  else
    printf 'openssl 也解析不了这个 P12\n' >&2
  fi
fi

imported=false
if security import "$p12_file" -k "$target" -P "$password" \
  -T /usr/bin/codesign -T /usr/bin/security >&2; then
  printf '直接导入 P12 成功\n' >&2
  imported=true
fi
if [ "$imported" != true ]; then
  key_pem="$tmpdir/signing-key.pem"
  cert_pem="$tmpdir/signing-cert.pem"
  if command -v openssl >/dev/null 2>&1 &&
    openssl pkcs12 -in "$p12_file" -nocerts -nodes -passin "pass:$password" \
    -out "$key_pem" >/dev/null 2>&1 &&
    openssl pkcs12 -in "$p12_file" -clcerts -nokeys -passin "pass:$password" \
    -out "$cert_pem" >/dev/null 2>&1; then
    printf '拆成 PEM 后分别导入\n' >&2
    if security import "$key_pem" -k "$target" \
      -T /usr/bin/codesign -T /usr/bin/security >&2 &&
      security import "$cert_pem" -k "$target" \
        -T /usr/bin/codesign -T /usr/bin/security >&2; then
      imported=true
    fi
  fi
fi
[ "$imported" = true ] || die "导入证书失败"
security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$password" "$target" >&2
security unlock-keychain -p "$password" "$target" >&2

# --- 找出 identity ----------------------------------------------------------
# find-identity 的输出形如： 1) 0123ABCD... "mHost-go Code Signing"
# 用 sed 取第一行的引号内容。不用 head -n 1：head 先退出会让 security 写下一行
# 时收到 EPIPE 而非零退出，脚本开了 pipefail，整条命令就失败了。
identities=$(security find-identity -v -p codesigning "$target")
identity=$(printf '%s\n' "$identities" | sed -n '1s/.*"\(.*\)"$/\1/p')
if [ -z "$identity" ]; then
  # 钥匙串里没有带私钥的代码签名 identity。把钥匙串里到底有什么打出来：
  # 只说「没有 identity」看不出是证书没导进去、私钥没配上对，还是证书的
  # 用途不被 codesigning 这个策略认。
  printf '钥匙串里的 identity（不限用途）：\n' >&2
  security find-identity -v "$target" >&2 || true
  printf '钥匙串里的证书：\n' >&2
  security find-certificate -a -Z "$target" >&2 || true
  die "钥匙串里没有可用的代码签名 identity（导入的证书可能不是代码签名用途）"
fi

# --- 核对证书是不是仓库里公开的那张 -----------------------------------------
# secret 里换了证书、仓库里的公开证书没换的话，用户装的是另一张：签名与
# 信任对不上，Gatekeeper 照样拦。这一步把这种不一致挡在发布之前。
published="$cert_dir/$cert_name.sha1"
[ -f "$published" ] || die "找不到公开证书指纹 $published"

# 两边的冒号都去掉再比：公开的指纹文件是带冒号的（97:45:1A:…），
# security 打印出来的也是带冒号的。
expected=$(tr -d ' \r\n:' <"$published" | tr '[:lower:]' '[:upper:]')
[ -n "$expected" ] || die "公开证书指纹文件是空的：$published"

actual=$(cert_fingerprint "$identity" "$target")
[ -n "$actual" ] || die "拿不到导入证书的指纹"
if [ "$actual" != "$expected" ]; then
  die "导入的证书与仓库公开的证书不是同一张（指纹对不上）：导入的是 $actual，公开的是 $expected"
fi

printf '已导入签名证书：%s（指纹 %s）\n' "$identity" "$actual" >&2
printf '%s\n' "$identity"
