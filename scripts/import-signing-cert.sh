#!/usr/bin/env bash
# 把自签名的代码签名证书导入钥匙串，并打印 identity 名字。
#
# 当前状态：**没有接进发布链路**。发布出来的包一律是 ad-hoc 签名（跟参照项目
# mHost 一致），CI 不再导入证书，Release 也不再附带公开证书。这个脚本留着，
# 是为了有 Developer ID 之前能手动复用这套流程。
#
# 为什么留着这套工具，但它解决不了 Gatekeeper 的提示措辞：
#
#   自签名证书不是 Apple 发的，也没有公证资格。带证书签过的包，macOS 会按
#   「未公证的第三方开发者应用」处理，Gatekeeper 的提示是「Apple 无法检查
#   是否包含恶意软件」——这比 ad-hoc 签名的温和提示更吓人。ad-hoc 走的是
#   「没有开发者身份」那一档，与参照项目 mHost 的体验一致。
#
#   自签名证书原本想换来的是：
#     1. 签名身份稳定：ad-hoc 签名的 designated requirement 里带的是构建
#        哈希，每换一个版本 macOS 就当成新应用，用户在「隐私与安全性」里授
#        过的权限全部作废。用固定证书签名，requirement 只含证书，换版本也
#        还是「同一个应用」，权限不丢。
#     2. 用户信任这张证书后，钥匙串里认得这个开发者。
#
#   证书私钥只放在本地（build/signing/），绝不进仓库；仓库里只放公开证书
#   （resources/signing/），仅作留档。
#
# 用法：
#   MACOS_SIGNING_P12_FILE=... MACOS_SIGNING_PASSWORD=... scripts/import-signing-cert.sh [--ci]
#
# 环境变量：
#   MACOS_SIGNING_P12_FILE  P12 文件路径
#   MACOS_SIGNING_P12       P12 的 base64 内容（当前不在 CI 里用）
#   MACOS_SIGNING_PASSWORD  P12 密码
#   MACOS_SIGNING_CERT_DIR  公开证书目录，默认 resources/signing
#   MACOS_SIGNING_PROBE_TIMEOUT  试签最多等多少秒，默认 30
#
# stdout 只输出 identity 名字（手动接到 scripts/build-darwin-arm64.sh --sign 上），
# 其余信息一律走 stderr。
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

cert_dir="${MACOS_SIGNING_CERT_DIR:-$root/resources/signing}"
cert_name="mHost-go-code-signing"
probe_timeout="${MACOS_SIGNING_PROBE_TIMEOUT:-30}"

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

# 取证书的 CN（common name），也就是 identity 的名字。
#
# openssl 各版本打印 subject 的格式不一样：OpenSSL 3 是 "CN = 名字, O = …"，
# OpenSSL 1.x 与 LibreSSL 是 "/CN=名字/O=…"。两种都要认，否则同一个脚本在
# 不同机器上会一会儿有名字一会儿没有。
cert_cn() {
  local subject="$1" cn
  # openssl 打印的是 "subject=CN = 名字"，先把前缀去掉。
  subject=$(printf '%s' "$subject" | sed 's/^[[:space:]]*subject=//')
  cn=$(printf '%s' "$subject" | tr ',' '\n' |
    sed -n 's/^[[:space:]]*CN[[:space:]]*=[[:space:]]*//p' | sed -n '1p')
  [ -n "$cn" ] || cn=$(printf '%s' "$subject" | tr '/' '\n' |
    sed -n 's/^[[:space:]]*CN[[:space:]]*=[[:space:]]*//p' | sed -n '1p')
  printf '%s' "$cn"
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

# --- 导入钥匙串 -------------------------------------------------------------
#
# 这个脚本的 stdout 只输出 identity 名字（workflow 用 $(...) 捕获），所以
# 下面每条 security 命令的输出都要赶到 stderr：security 自己的提示
# （「1 identity imported.」、钥匙串列表、钥匙串路径）都是 stdout，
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
  #
  # 注意列表换了之后不恢复：打包那一步（mygo build -sign）紧接着就要用这把
  # 私钥签，钥匙串不在搜索列表里就签不了。CI 的 runner 是一次性的，本机
  # 误用 --ci 的话按提示手动恢复原来的列表。
  security list-keychains -d user -s "$keychain" >&2
  printf '提示：钥匙串搜索列表已换成 %s；本机上用过 --ci 的话，用完记得恢复原来的列表\n' \
    "$keychain" >&2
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
#
# 导入分三步：拆成 PEM、核对证书、按 macOS 认得的格式重新打包再导入。
#
# 为什么非要「重新打包」：PKCS#12 v1 的加密细节各版本 openssl 不一样
# （KDF 用的哈希、袋子的加密算法都可能不同），macOS 的 security import
# 只认其中一种。别的机器打出来的 P12 在 macOS 上会报
# "SecKeychainItemImport: Unknown format in import"，而同一台 macOS 自己
# 的 openssl 打出来的就没事。所以在本地用本地 openssl 按固定参数重打一遍，
# 格式就跟这台 macOS 认的了。
#
# 私钥与证书必须在同一个包里导入，macOS 才会把它们配成一个 identity；
# 分开导入的话两边是两个独立条目，codesign 找不到带私钥的 identity。
key_pem="$tmpdir/signing-key.pem"
cert_pem="$tmpdir/signing-cert.pem"
macos_p12="$tmpdir/signing-macos.p12"

printf '导入的证书文件：%s（%s 字节，开头 %s）\n' \
  "$p12_file" "$(wc -c <"$p12_file" | tr -d ' ')" \
  "$(od -An -tx1 -N8 "$p12_file" | tr -s ' ' | sed 's/^ //')" >&2

command -v openssl >/dev/null 2>&1 || die "找不到 openssl：拆包与重打包都要它"

openssl pkcs12 -in "$p12_file" -nocerts -nodes -passin "pass:$password" \
  -out "$key_pem" >/dev/null 2>&1 || die "P12 里读不出私钥（密码不对，或文件损坏）"
openssl pkcs12 -in "$p12_file" -clcerts -nokeys -passin "pass:$password" \
  -out "$cert_pem" >/dev/null 2>&1 || die "P12 里读不出证书（密码不对，或文件损坏）"

# --- 核对证书是不是仓库里公开的那张 -----------------------------------------
# secret 里换了证书、仓库里的公开证书没换的话，用户装的是另一张：签名与
# 信任对不上，Gatekeeper 照样拦。这一步把这种不一致挡在发布之前。
published="$cert_dir/$cert_name.sha1"
[ -f "$published" ] || die "找不到公开证书指纹 $published"

# 两边的冒号都去掉再比：公开的指纹文件是带冒号的（97:45:1A:…），
# openssl 打印出来的也是带冒号的。
published_fp=$(tr -d ' \r\n' <"$published")
expected=$(printf '%s' "$published_fp" | tr -d ':' | tr '[:lower:]' '[:upper:]')
[ -n "$expected" ] || die "公开证书指纹文件是空的：$published"

# actual_fp 保持 openssl 打印的样子（带冒号：97:45:1A:…），跟仓库里的
# .sha1 文件、Release 说明里让用户核对的格式一致；actual 是去掉冒号的
# 大写十六进制，只用来跟 expected 比。
actual_fp=$(openssl x509 -in "$cert_pem" -noout -fingerprint -sha1 2>/dev/null |
  sed 's/.*=//' | tr -d '\r\n ')
actual=$(printf '%s' "$actual_fp" | tr -d ':' | tr '[:lower:]' '[:upper:]')
[ -n "$actual" ] || die "算不出证书的 SHA-1 指纹"
if [ "$actual" != "$expected" ]; then
  die "导入的证书与仓库公开的证书不是同一张（指纹对不上）：导入的是 ${actual_fp}，公开的是 $published_fp"
fi

# identity 的名字就是证书的 CN（common name）。不靠 security find-identity
# 找：自签名证书没被信任时它不列这个 identity（显示 0 valid identities），
# 但 codesign 用这个名字照样签得了。
subject=$(openssl x509 -in "$cert_pem" -noout -subject 2>/dev/null || true)
identity=$(cert_cn "$subject")
[ -n "$identity" ] || die "证书里没有 CN，算不出 identity 的名字"

# 按 macOS 认得的格式重新打包：SHA-1 MAC + 3DES 的袋子 + PKCS#12 v1 的 KDF。
#
# 显式指定算法参数是最稳的一条路：OpenSSL 1.x/3.x/4.x 都认这几个参数，
# macOS 的 security import 也认。但 openssl 的实现有差别：LibreSSL 不认
# 参数名，就退回它的默认导出——它的默认本来就是经典格式（RC2-40 + SHA-1），
# macOS 同样认。
#
# 打完还要检查一下不是 PBES2/AES：macOS 读不了 AES 袋子，读不了就会报
# "Unknown format in import"，那时已经看不出是哪一步坏了。
is_pbes2() {
  openssl pkcs12 -info -in "$1" -passin "pass:$password" -nokeys -nocerts 2>&1 |
    grep -q 'PBES2'
}

export_macos_p12() {
  if openssl pkcs12 -export -out "$macos_p12" -inkey "$key_pem" -in "$cert_pem" \
    -name "$identity" -passout "pass:$password" \
    -certpbe PBE-SHA1-3DES -keypbe PBE-SHA1-3DES -macalg sha1 >/dev/null 2>&1 &&
    ! is_pbes2 "$macos_p12"; then
    return 0
  fi
  if openssl pkcs12 -export -out "$macos_p12" -inkey "$key_pem" -in "$cert_pem" \
    -name "$identity" -passout "pass:$password" >/dev/null 2>&1 &&
    ! is_pbes2 "$macos_p12"; then
    return 0
  fi
  rm -f "$macos_p12"
  return 1
}

export_macos_p12 || die "重新打包 P12 失败（要经典 PKCS#12 格式，macOS 才读得了）"

security import "$macos_p12" -k "$target" -P "$password" \
  -T /usr/bin/codesign -T /usr/bin/security >&2 ||
  die "导入证书失败"
# 让 codesign 能直接用这把私钥：不给 partition list 的话，它会弹钥匙串授权
# 对话框等人回答，CI 里没人能点，构建就卡死在那儿。
security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$password" "$target" >&2
security unlock-keychain -p "$password" "$target" >&2

# --- 试签一次，确认这个 identity 真能用 -------------------------------------
# 导入成功不代表能签名：钥匙串授权没配好时 codesign 会一直等人在对话框里
# 点确认。这里先签一个空文件试一下，不行就当场失败，别等到打包时才挂。
#
# codesign 认 identity 有两种写法：证书名字，或者证书的 SHA-1 指纹。
# 自签名证书没被信任时 find-identity 不列它，按名字找可能挑不出来，这时用
# 指纹更稳，所以两种都试，谁签得成就用谁。
dummy="$tmpdir/signing-probe"
printf 'probe\n' >"$dummy"

sign_probe() {
  "$@" >/dev/null 2>&1 &
  local pid=$!
  (sleep "$probe_timeout"; kill -9 "$pid" 2>/dev/null) >/dev/null 2>&1 &
  local watcher=$!
  wait "$pid"
  local rc=$?
  kill "$watcher" 2>/dev/null || true
  return $rc
}

sha1_hex="$actual"
try_sign() {
  local candidate="$1"
  if sign_probe codesign --force --sign "$candidate" "$dummy"; then
    identity="$candidate"
    return 0
  fi
  return 1
}

if ! try_sign "$identity" && ! try_sign "$sha1_hex"; then
  die "导入的 identity 不能用来签名（codesign 失败或一直等授权）"
fi

printf '已导入签名证书：%s（指纹 %s）\n' "$identity" "$actual_fp" >&2

printf '%s\n' "$identity"
