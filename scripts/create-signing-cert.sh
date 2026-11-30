#!/usr/bin/env bash
# 生成自签名的代码签名证书。
#
# 为什么是自签名：
#   Apple 的 Developer ID 与公证都要 Apple Developer Program（$99/年）。
#   这个项目还在 Alpha，先用一张自签名的代码签名证书把签名链路跑通：
#     · 签名身份固定：ad-hoc 签名的 designated requirement 里带构建哈希，
#       每换一个版本 macOS 就当成新应用，用户授过的权限全部作废。换成固定
#       证书签名，requirement 只含证书，换版本也还是「同一个应用」。
#     · 用户可以自己装证书、把它设为「始终信任」，之后 macOS 认得这个
#       开发者，拦截会少很多。
#   它换不来的是「完全不弹窗」：没有 Apple 公证，浏览器下载的包第一次打开
#   仍会被 Gatekeeper 拦，文档里写清了兜底做法。
#
# 产物：
#   build/signing/mhost-go-code-signing.p12          私钥（**不进仓库**，进 Secrets）
#   build/signing/mhost-go-code-signing.password     P12 密码（同样不进仓库）
#   resources/signing/mHost-go-code-signing.cer      公开证书（进仓库，发给用户）
#   resources/signing/mHost-go-code-signing.sha1     公开证书的 SHA-1 指纹（进仓库）
#
# 私钥丢了怎么办：重新跑一次这个脚本生成新证书，把新的 .cer 提交上去、
# 重新设置两个 Secret、再发一个版本。旧版本仍由旧证书签名，用户手里的
# 旧证书继续有效。
#
# 用法: scripts/create-signing-cert.sh [--out-dir DIR] [--cert-dir DIR] [--days N] [--force]
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

out_dir="$root/build/signing"
cert_dir="$root/resources/signing"
days=3650
force=false
identity="mHost-go Code Signing"
organization="mHost-go"

while [ $# -gt 0 ]; do
  case "$1" in
  --out-dir)
    [ $# -ge 2 ] || {
      printf 'create-signing-cert: --out-dir 后面要跟目录\n' >&2
      exit 2
    }
    out_dir="$2"
    shift 2
    ;;
  --cert-dir)
    [ $# -ge 2 ] || {
      printf 'create-signing-cert: --cert-dir 后面要跟目录\n' >&2
      exit 2
    }
    cert_dir="$2"
    shift 2
    ;;
  --days)
    [ $# -ge 2 ] || {
      printf 'create-signing-cert: --days 后面要跟天数\n' >&2
      exit 2
    }
    days="$2"
    shift 2
    ;;
  --force)
    force=true
    shift
    ;;
  -h | --help)
    sed -n '2,/^set -euo/p' "$0" | sed 's/^# \{0,1\}//'
    exit 0
    ;;
  *)
    printf 'create-signing-cert: 不认识的参数 %s\n' "$1" >&2
    exit 2
    ;;
  esac
done

die() {
  printf 'create-signing-cert: %s\n' "$*" >&2
  exit 1
}

command -v openssl >/dev/null 2>&1 || die "找不到 openssl"

p12="$out_dir/mhost-go-code-signing.p12"
password_file="$out_dir/mhost-go-code-signing.password"
public_cer="$cert_dir/mHost-go-code-signing.cer"
public_sha1="$cert_dir/mHost-go-code-signing.sha1"

# 已经有证书时默认不覆盖：换了证书，之前发的包与用户装的那张就对不上，
# 用户信任的还是旧证书，签名与信任对不上号。要换得显式 --force。
if [ "$force" != true ]; then
  for existing in "$p12" "$public_cer" "$public_sha1"; do
    [ -e "$existing" ] && die "已经有一份签名证书了（${existing}）：要重新生成请加 --force"
  done
fi

mkdir -p "$out_dir" "$cert_dir"

work=$(mktemp -d)
cleanup() { rm -rf "$work"; }
trap cleanup EXIT

key="$work/signing.key"
cert_pem="$work/signing.crt"

# 扩展项写在配置文件里，不用 openssl req -addext：LibreSSL（macOS 自带）
# 没有 -addext，用配置文件两边都能跑。
cat >"$work/openssl.cnf" <<EOF
[ req ]
prompt = no
distinguished_name = dn
x509_extensions = ext

[ dn ]
CN = $identity
O = $organization

[ ext ]
basicConstraints = critical,CA:FALSE
keyUsage = critical,digitalSignature
extendedKeyUsage = codeSigning
EOF

openssl req -x509 -newkey rsa:2048 -sha256 -days "$days" -nodes \
  -config "$work/openssl.cnf" -keyout "$key" -out "$cert_pem" >/dev/null 2>&1 ||
  die "生成证书失败"

# P12 的密码：能用环境变量指定就按它来，否则随机生成一份存到本地。
password="${MACOS_SIGNING_PASSWORD:-}"
if [ -z "$password" ]; then
  password=$(openssl rand -hex 16)
fi

# P12 的加密算法要用经典那套：SHA-1 MAC + 3DES + PKCS#12 v1 的 KDF。
#
# 为什么不用 openssl 的默认导出：OpenSSL 3+ 默认是 AES-256 + PBKDF2 +
# SHA-256，macOS 的 security import 读不了（报 "SecKeychainItemImport:
# Unknown format in import"）——Security framework 只认经典格式。
#
# 为什么不用 -legacy：那条路给出的是 RC2-40，OpenSSL 3+ 读它要额外加载
# legacy provider。CI 的 runner 上没有这个 provider，P12 就拆不开了（我们要
# 在 runner 上把它拆开、核对证书指纹、再重新打包成这台 macOS 认的格式）。
# 3DES + SHA-1 两头都认：macOS 的 security import 认它，OpenSSL 1.x/3.x/4.x
# 也读得动。
#
# 老版本 LibreSSL 不认这几个参数名，退回它的默认导出（它默认就是经典格式）。
export_p12() {
  if openssl pkcs12 -export -out "$p12" -inkey "$key" -in "$cert_pem" \
    -name "$identity" -passout "pass:$password" \
    -certpbe PBE-SHA1-3DES -keypbe PBE-SHA1-3DES -macalg sha1 >/dev/null 2>&1; then
    return 0
  fi
  if openssl pkcs12 -export -out "$p12" -inkey "$key" -in "$cert_pem" \
    -name "$identity" -passout "pass:$password" >/dev/null 2>&1; then
    return 0
  fi
  rm -f "$p12"
  return 1
}

export_p12 || die "导出 P12 失败（要用经典的 PKCS#12 格式，macOS 才读得了）"

# 导出的 P12 必须不靠 legacy provider 就能读回来：runner 上只有普通
# openssl，RC2-40 那种老格式它读不了（拆不开就没法核对证书指纹）。
openssl pkcs12 -in "$p12" -passin "pass:$password" -noout >/dev/null 2>&1 ||
  die "导出的 P12 读不回来（多半是 RC2-40 老格式）：用 OpenSSL 3 再生成一次（brew install openssl@3）"

openssl x509 -in "$cert_pem" -outform DER -out "$public_cer" ||
  die "导出公开证书失败"

sha1=$(openssl x509 -in "$cert_pem" -noout -fingerprint -sha1 |
  sed 's/.*=//' | tr -d '\r\n ')
sha256=$(openssl x509 -in "$cert_pem" -noout -fingerprint -sha256 |
  sed 's/.*=//' | tr -d '\r\n ')
printf '%s\n' "$sha1" >"$public_sha1"

printf '%s' "$password" >"$password_file"
chmod 600 "$p12" "$password_file"

# 私钥单独留在 PEM 里只是多一份要保管的东西，P12 里已经有了，删掉
rm -f "$key"

printf '已生成自签名代码签名证书\n'
printf '  identity：%s\n' "$identity"
printf '  私钥（P12）：%s\n' "$p12"
printf '  密码：%s\n' "$password_file"
printf '  公开证书：%s\n' "$public_cer"
printf '  SHA-1 指纹：%s\n' "$sha1"
printf '  SHA-256 指纹：%s\n' "$sha256"
printf '\n注意：这套工具当前没有接进发布链路（发布包一律 ad-hoc 签名）。\n'
printf '自签名证书换不来 Gatekeeper 的温和提示——带证书的包会被按「未公证的第三方应用」拦截。\n'
printf '仅在你要恢复「用证书签名并发布」那条链路时，才需要下面这两步：\n'
printf '  gh secret set MACOS_SIGNING_P12 --body "$(base64 <%s | tr -d "\\n")"\n' "$p12"
printf '  gh secret set MACOS_SIGNING_PASSWORD --body "$(cat %s)"\n' "$password_file"
printf '\n公开证书（%s）当前只作留档，不随 Release 发给用户。\n' "$public_cer"
