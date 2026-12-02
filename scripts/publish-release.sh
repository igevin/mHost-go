#!/usr/bin/env bash
# 发布 mHost 的 GitHub Release。
#
# CI（.github/workflows/release.yml）在 `v*` tag push 时分两步调用本脚本：
#   prepare  把 build/darwin-arm64 的产物整理成可上传的 asset 集合，
#            并生成 RELEASE_NOTES.md；
#   publish  读取 RELEASE_NOTES.md，创建或更新该 tag 的 Release。
# 拆成两步，是为了让 workflow 在发布失败时仍然能上传 workflow artifact，
# 至少留下可手工取回的构建产物。
#
# Release 建成已发布的（不是 draft）：draft 的 Release 页面地址是
# .../releases/tag/untagged-<sha>，而且 draft 的 asset 不出现在 tag 页面的
# Assets 区里——那儿的计数只含 GitHub 自动生成的 Source code (zip/tar.gz)。
# 也就是说，用 draft 发布等于产物没挂在 tag 下，下载的人看到的只有源码。
#
# prerelease 标志由 tag 决定：tag 带预发布后缀（v0.1.2-alpha）是预发布，
# 纯数字版本（v0.1.2）是正式版——正式版拿 GitHub 的 Latest 标记，预发布不拿，
# 免得 Alpha 抢正式版的位子。
#
# 真机验证（docs/phase-3/alpha-verification.md）因此落在发布之后：先发布
# prerelease 让人能下载到产物，再在 M 系列 Mac 上验证；验证不通过就补发新
# 版本，而不是把发布卡住。
#
# 幂等：Release 已存在时覆盖同名 asset，不会因为重跑 workflow 而失败。
#
# 用法：
#   scripts/publish-release.sh prepare v0.1
#   scripts/publish-release.sh publish v0.1
#   scripts/publish-release.sh prepare v0.1 --dry-run   # 只本地演练，不碰 GitHub

set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

output="$root/build/darwin-arm64"
notes_file="$output/RELEASE_NOTES.md"

die() {
  printf 'publish-release: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat >&2 <<'EOF'
用法:
  scripts/publish-release.sh prepare <tag> [--dry-run]
  scripts/publish-release.sh publish <tag> [--dry-run]

  prepare  整理产物：压缩 .app、重算 SHA256SUMS、生成 RELEASE_NOTES.md
  publish  创建或更新该 tag 的 Release（已发布），并上传 asset
EOF
  exit 2
}

# 读取 build-metadata.txt 里的一个字段
read_meta() {
  sed -n "s/^$1=//p" "$output/build-metadata.txt" 2>/dev/null | head -n 1 || true
}

# 定位本次构建的产物路径。找不到就输出空并正常返回，由调用处的 die 报错——
# 这里返回非 0 的话，set -e 会让脚本带着裸 exit 1 结束，die 的提示打不出来。
#
# build-metadata.txt 里记的是 verify 脚本实际校验过的文件名，比在目录里
# find 任意一个同名文件可靠。
resolve_artifact() {
  local kind="$1" name
  case "$kind" in
    app)
      name=$(read_meta app)
      if [ -n "$name" ] && [ -d "$output/$name" ]; then
        printf '%s' "$output/$name"
      elif [ -d "$output/mHost-go.app" ]; then
        printf '%s' "$output/mHost-go.app"
      fi
      ;;
    dmg)
      name=$(read_meta dmg)
      if [ -n "$name" ] && [ -f "$output/$name" ]; then
        printf '%s' "$output/$name"
      else
        find "$output" -maxdepth 1 -name '*.dmg' -type f -print -quit
      fi
      ;;
  esac
  return 0
}

# 按 tag 找 Release 的 id。找不到输出空并正常返回。
#
# 走 releases 列表接口而不是 releases/tags：后者取不到 draft，
# 而发布流程的第一步恰好就是要建一个 draft。
find_release_id() {
  local tag="$1"
  # tag 通过 jq 的 env 传，不拼进 jq 表达式：workflow_dispatch 的 tag 是
  # 人工输入的，拼进去的话 tag 里带引号或反斜杠会让 jq 语法出错，甚至匹配
  # 到别的条目上。gh 内置的 jq 支持 env 引用，不额外依赖系统 jq。
  #
  # 不用 | head -n 1：head 先退出会让 gh 写下一页时收到 EPIPE 而非零退出，
  # 脚本开了 pipefail，整条命令就失败了。改成把匹配到的 id 全取出来，
  # 在 shell 里取第一行（不用管道，避免同样的 EPIPE 问题）。
  local ids first=""
  ids=$(TAG="$tag" gh api "repos/{owner}/{repo}/releases" --paginate \
    --jq '.[] | select(.tag_name == env.TAG) | .id')
  if [ -n "$ids" ]; then
    first=${ids%%$'\n'*}
  fi
  printf '%s' "$first"
}

# tag 是否是预发布：带预发布后缀（v0.1.2-alpha）算预发布，纯数字（v0.1.2）
# 算正式版。发布脚本据此决定 Release 的 prerelease 标志与 Latest 标记。
is_prerelease_tag() {
  case "$1" in
    *-*) return 0 ;;
    *) return 1 ;;
  esac
}

# 比较版本号：a >= b 返回 0。纯数字段逐段比；数字段全相同时，带预发布后缀
# 的更小（v0.1.2-alpha < v0.1.2）。只比发布线用的简单版本号，不处理
# build metadata（+xxx）。
version_ge() {
  local a="${1#v}" b="${2#v}"
  local a_pre=0 b_pre=0
  case "$a" in *-*) a_pre=1 ;; esac
  case "$b" in *-*) b_pre=1 ;; esac
  local a_core="${a%%-*}" b_core="${b%%-*}"
  local old_ifs="$IFS"
  IFS=.
  # shellcheck disable=SC2206
  local as=($a_core) bs=($b_core)
  IFS="$old_ifs"
  local count=${#as[@]}
  [ "${#bs[@]}" -gt "$count" ] && count=${#bs[@]}
  local i x y
  for ((i = 0; i < count; i++)); do
    x="${as[$i]:-0}"
    y="${bs[$i]:-0}"
    # 非数字段当 0 处理（防御输入）
    case "$x" in ''|*[!0-9]*) x=0 ;; esac
    case "$y" in ''|*[!0-9]*) y=0 ;; esac
    if [ "$x" -gt "$y" ]; then
      return 0
    fi
    if [ "$x" -lt "$y" ]; then
      return 1
    fi
  done
  # 数字段全相等：带预发布后缀的更小
  if [ "$a_pre" -eq "$b_pre" ]; then
    return 0
  fi
  [ "$a_pre" -lt "$b_pre" ]
}

# Release 说明末尾那段按 tag 性质给：预发布与正式版的措辞不能一样。正式版
# 照样是 ad-hoc 未公证包，不能因为“不是预发布”就把这点藏起来。
release_kind_note() {
  if is_prerelease_tag "$1"; then
    printf '%s\n' \
      "> 本 Release 为预发布（prerelease）：产物是 ad-hoc 自签名、未公证的 Alpha，" \
      "> 下载后请按 docs/phase-3/alpha-verification.md 在 M 系列 Mac 真机验证。"
  else
    printf '%s\n' \
      "> 本 Release 为正式版：产物仍是 ad-hoc 自签名、未公证（没有 Developer ID 证书），" \
      "> 首次启动 Gatekeeper 会拦一下，放行方式见上文「安装」一节。" \
      "> 建议按 docs/phase-3/alpha-verification.md 在 M 系列 Mac 上过一遍回归。"
  fi
}

# 读取 SHA-256：macOS 自带 shasum，Linux 只有 sha256sum，两者输出格式一致
sha256_of() {
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$@"
  else
    sha256sum "$@"
  fi
}

# 把 .app 打成 zip：Release 的 asset 必须是单个文件，而 .app 是目录包。
# ditto 是 macOS 上唯一能正确保留符号链接与权限位的打包方式。
zip_app() {
  local app="$1" zip_path="$2"
  rm -f "$zip_path"
  if command -v ditto >/dev/null 2>&1; then
    ditto -c -k --sequesterRsrc --keepParent "$app" "$zip_path"
  else
    # 非 macOS：zip 保留不了资源分支、符号链接与权限位，解压出来的 .app
    # 在 macOS 上跑不起来。这个分支只用于本地演练发布流程，不要拿它发版。
    printf '警告：非 macOS 环境用 zip 兜底，产物丢失权限位与符号链接，仅供本地演练\n' >&2
    (cd "$output" && zip -qry "$(basename "$zip_path")" "$(basename "$app")")
  fi
}

cmd_prepare() {
  local tag="$1" dry_run="$2"

  [ -d "$output" ] || die "找不到构建目录 ${output}，请先运行 scripts/build-darwin-arm64.sh"
  [ -f "$output/build-metadata.txt" ] ||
    die "缺少 build-metadata.txt，请先运行 scripts/verify-darwin-arm64.sh"

  local app
  app=$(resolve_artifact app)
  [ -n "$app" ] && [ -d "$app" ] || die "缺少应用包 mHost-go.app"

  local dmg
  dmg=$(resolve_artifact dmg)
  [ -n "$dmg" ] && [ -f "$dmg" ] || die "找不到 .dmg 安装镜像"

  local zip_path="$output/mHost-go.app.zip"
  zip_app "$app" "$zip_path"
  [ -f "$zip_path" ] || die "压缩 $zip_path 失败"

  # 校验和覆盖本次要上传的全部二进制产物（verify 脚本原本只覆盖 DMG）
  (
    cd "$output"
    sha256_of "$(basename "$dmg")" "$(basename "$zip_path")" >SHA256SUMS
  )

  local commit runner_arch go_version mygo_version
  commit=$(read_meta commit)
  runner_arch=$(read_meta runner_arch)
  go_version=$(read_meta go_version)
  mygo_version=$(read_meta mygo_version)

  # 应用包自身的版本由 verify 脚本校验过，记在 build-metadata.txt 里，
  # 直接取，不用再解一遍 mygo.json。它与 tag 的发布线不一定相同，Release
  # 说明里两者都写清楚。
  local app_version
  app_version=$(read_meta app_version)
  [ -n "$app_version" ] || app_version="未知"

  # 签名方式由 verify 脚本记进 metadata。本项目一律 ad-hoc 签名，跟参照
  # 项目 mHost 一致：不带证书、不做 Apple 公证。
  local signing
  signing=$(read_meta signing)
  [ -n "$signing" ] || signing=adhoc

  # 安装说明固定是 ad-hoc 那一版：带证书的包已经被 verify 脚本挡下了，
  # 发布链路里不会再出现「先装公开证书」那套步骤。
  local install_section
  install_section=$(cat <<EOF
1. 下载 \`$(basename "$dmg")\`。
2. 双击挂载，把 \`mHost-go.app\` 拖到 \`Applications\`。
3. 首次启动：应用是 ad-hoc 自签名、未经过 Apple 公证，Gatekeeper 会拦一下，
   提示「无法验证开发者」这类温和提示（不是「恶意软件」）。放行方式：
   - 打开一次 app 被拦后，去「系统设置 → 隐私与安全性」点「仍要打开」；
   - 或者按住 Control 点击 app → 「打开」；
   - 或者在终端里去掉隔离属性：

   \`\`\`bash
   xattr -dr com.apple.quarantine "/Applications/mHost-go.app"
   \`\`\`

> 想要「完全零弹窗」需要 Apple Developer Program 的 Developer ID 证书并做公证，
> 那要付费账号，目前没有。这是当前唯一的取舍点。
EOF
)

  # 说明末尾那段按 tag 性质写：预发布与正式版的措辞不能一样。
  local release_kind_note
  release_kind_note=$(release_kind_note "$tag")

  cat >"$notes_file" <<EOF
## mHost-go ${tag}（darwin/arm64）

由 tag \`$tag\` 触发，在 macOS Apple silicon runner 上构建。

### 产物

| 文件 | 说明 |
| --- | --- |
| \`$(basename "$dmg")\` | 安装镜像，Apple silicon（arm64） |
| \`mHost-go.app.zip\` | 应用包，免挂载 DMG 直接解压 |
| \`SHA256SUMS\` | 下载文件的 SHA-256 校验和（\`shasum -a 256 -c SHA256SUMS\`） |
| \`build-metadata.txt\` | 构建元数据（commit、Go/MyGo 版本、runner 架构、签名方式） |

### 安装

${install_section}

### 校验

\`\`\`bash
shasum -a 256 -c SHA256SUMS
\`\`\`

### 构建信息

- tag：\`$tag\`
- commit：\`${commit:-未知}\`
- 应用包版本（mygo.json）：\`$app_version\`（发布时必须与 tag 一致，不一致会被拒绝）
- 签名方式：\`$signing\`（ad-hoc 自签名，不带证书、未公证）
- runner 架构：\`${runner_arch:-未知}\`
- Go：\`${go_version:-未知}\`
- MyGo：\`${mygo_version:-未知}\`

${release_kind_note}
EOF
  if [ "$dry_run" = true ]; then
    printf 'DRY RUN: 将准备以下 asset（不访问 GitHub）\n'
    printf '  %s\n' "$(basename "$dmg")" "mHost-go.app.zip" "SHA256SUMS" "build-metadata.txt"
    printf '\n--- %s ---\n' "$notes_file"
    cat "$notes_file"
  else
    printf '已准备 release 资产与说明：%s\n' "$notes_file"
  fi
}

# 按 release id 上传 asset。同名的先删后传，等价于 gh release upload --clobber。
upload_assets() {
  local release_id="$1" asset name existing_id upload_url
  shift

  # asset 要传到 uploads.github.com：api.github.com 上的同名接口对未发布的
  # Release 直接 404。upload_url 末尾带 {?name,label} 模板，要去掉。
  upload_url=$(gh api "repos/{owner}/{repo}/releases/$release_id" --jq '.upload_url')
  upload_url=${upload_url%%\{*}
  [ -n "$upload_url" ] || die "拿不到 release $release_id 的 upload_url"

  # 先记下本次要传哪些名字，后面清理旧 asset 时用得上。
  local wanted=()
  for asset in "$@"; do
    wanted+=("$(basename "$asset")")
  done

  for asset in "$@"; do
    name=$(basename "$asset")
    # 名字要进 query string，只放 URL 安全的字符
    case "$name" in
      *[!A-Za-z0-9._-]*) die "asset 名含 URL 不安全字符：$name" ;;
    esac

    # 不用 | head -n 1：head 先退出会让 gh 写下一页时收到 EPIPE 而非零
    # 退出，脚本开了 pipefail，整条命令就失败了。用 jq 直接取第一个
    # 匹配的 id。asset 名通过 env 传，不拼进 jq 表达式。
    existing_id=$(ASSET_NAME="$name" gh api \
      "repos/{owner}/{repo}/releases/$release_id/assets" --paginate \
      --jq '[.[] | select(.name == env.ASSET_NAME) | .id][0] // empty')
    if [ -n "$existing_id" ]; then
      gh api --method DELETE "repos/{owner}/{repo}/releases/assets/$existing_id" >/dev/null
    fi
    gh api --method POST "$upload_url?name=$name" \
      -H "Content-Type: application/octet-stream" \
      --input "$asset" >/dev/null
  done

  # 清理上一版遗留的旧产物：版本号变了（比如 v0.1.0-alpha 改成别的），
  # 旧 DMG 的文件名跟这次的不一样，同名覆盖删不掉，它会留在 Release 上。
  # 下载的人会看到两个 DMG，还不知道该下哪个。
  #
  # 只删本项目产物的命名形态，不碰 GitHub 自己生成的源码包：
  #   *.dmg / *.zip    安装镜像与应用包
  #   *.cer            公开签名证书（旧的发布带过，现在不再发；留着是为了
  #                    能把老 Release 上残留的那张清掉）
  #   SHA256SUMS       校验和
  #   build-metadata.txt  构建元数据
  #
  # 关键：要删的 id 必须一次算完再统一删。不能写成「循环里每轮查第一个
  # 非 wanted 的候选、删掉、再查下一轮」——同名的 asset 刚被重传过，id 变了，
  # 下一轮又会被当成残留删掉，最后连本次要传的 asset 都没了。
  # 先把候选连同名字一起取出来比对，算出该删的 id 集合，再一次性删。
  local candidates=() candidate candidate_id candidate_name is_wanted
  while IFS= read -r candidate; do
    [ -n "$candidate" ] || continue
    candidates+=("$candidate")
  done < <(gh api "repos/{owner}/{repo}/releases/$release_id/assets" --paginate \
    --jq '.[] | select(.name | test("^[^/]+\\.(dmg|zip|cer)$|^SHA256SUMS$|^build-metadata\\.txt$")) | "\(.id) \(.name)"')

  # 空数组在 bash 3.2（macOS 自带）下用 set -u 展开会报 unbound variable
  # 并直接中断脚本。runner 上跑的就是 bash 3.2，所以这里用
  # ${arr[@]+"${arr[@]}"}：数组为空时整个展开为空，非空时逐元素展开，
  # bash 3.2 与 4.4+ 行为一致。
  for candidate in ${candidates[@]+"${candidates[@]}"}; do
    candidate_id="${candidate%% *}"
    candidate_name="${candidate#* }"
    is_wanted=0
    for name in ${wanted[@]+"${wanted[@]}"}; do
      if [ "$candidate_name" = "$name" ]; then
        is_wanted=1
        break
      fi
    done
    if [ "$is_wanted" = 0 ]; then
      gh api --method DELETE "repos/{owner}/{repo}/releases/assets/$candidate_id" >/dev/null
      printf '清理旧产物：%s\n' "$candidate_name"
    fi
  done
}

cmd_publish() {
  local tag="$1" dry_run="$2"

  [ -f "$notes_file" ] || die "缺少 ${notes_file}，请先运行 scripts/publish-release.sh prepare $tag"
  [ -f "$output/build-metadata.txt" ] ||
    die "缺少 build-metadata.txt，请先运行 scripts/verify-darwin-arm64.sh"

  # Release 说明是 prepare 生成的，标题里的 tag 必须跟这次要发布的 tag 一致。
  # 不一致说明 prepare 和 publish 说的不是同一个版本，发出去会是个标题写 v0.2、
  # 正文与资产却是 v0.1 的 Release。
  expected_head="## mHost-go ${tag}（darwin/arm64）"
  actual_head=$(head -n 1 "$notes_file")
  [ "$actual_head" = "$expected_head" ] ||
    die "Release 说明的标题是 '$actual_head'，跟要发布的 tag '$tag' 对不上，请先用 $tag 重新 prepare"

  # 构建时的 tag 也要对得上。metadata 里没有 tag（本地演练时可能没有）就不强求。
  built_tag=$(read_meta tag)
  if [ -n "$built_tag" ] && [ "$built_tag" != "$tag" ]; then
    die "构建的 tag 是 ${built_tag}，要发布的是 ${tag}，产物不是这次要发的"
  fi

  local dmg
  dmg=$(resolve_artifact dmg)
  [ -n "$dmg" ] && [ -f "$dmg" ] || die "找不到 .dmg 安装镜像"

  # tag 与应用包版本必须一致：Release 标题写 v0.1.3、下载下去的却是 0.1.2
  # 的 DMG，下载者无从判断拿的是哪个版本。
  #
  # verify 脚本对这种不一致只给提示（历史上“发布线与应用版本是两套编号”），
  # 真正拦住它的是发布这一步：到这里产物已经打完了，再发出去就是错的版本。
  local app_version
  app_version=$(read_meta app_version)
  if [ -n "$app_version" ] && [ "${tag#v}" != "$app_version" ]; then
    die "tag ${tag} 与应用包版本 ${app_version} 不一致，拒绝发布：请先把 mygo.json 与 internal/app/version 的版本改成 ${tag#v}"
  fi

  local assets=("$dmg" "$output/mHost-go.app.zip" "$output/SHA256SUMS" "$output/build-metadata.txt")
  for asset in "${assets[@]}"; do
    [ -f "$asset" ] || die "缺少 asset $asset"
  done

  local title="mHost-go $tag"

  # prerelease 与 make_latest 都由 tag 决定：带后缀的是预发布（不拿 Latest），
  # 纯数字版本是正式版（拿 Latest）。
  local prerelease_flag=true make_latest_flag=false
  if is_prerelease_tag "$tag"; then
    prerelease_flag=true
    make_latest_flag=false
  else
    prerelease_flag=false
    make_latest_flag=true
    # 补发旧 tag 不能抢 Latest：手动触发的工作流能填任意已存在的 tag，
    # 把 v0.1.2 补发一次就把 Latest 指针拉回旧版本，下载页默认给的就变旧了。
    # 只有版本不低于当前 Latest 正式版时才抢。
    local latest_tag
    latest_tag=$(gh api "repos/{owner}/{repo}/releases/latest" --jq '.tag_name' 2>/dev/null || true)
    if [ -n "$latest_tag" ] && ! version_ge "${tag#v}" "${latest_tag#v}"; then
      make_latest_flag=false
      printf '注意：%s 低于当前 Latest（%s），不抢 Latest 标记\n' "$tag" "$latest_tag"
    fi
  fi

  if [ "$dry_run" = true ]; then
    printf 'DRY RUN: 将创建 Release %s（prerelease=%s, make_latest=%s）\n' \
      "$tag" "$prerelease_flag" "$make_latest_flag"
    printf '  title: %s\n' "$title"
    printf '  assets:\n'
    printf '    %s\n' "${assets[@]}"
    exit 0
  fi

  command -v gh >/dev/null 2>&1 || die "找不到 gh 命令"
  if [ -z "${GH_TOKEN:-}" ] && [ -z "${GITHUB_TOKEN:-}" ]; then
    die "需要 GH_TOKEN 或 GITHUB_TOKEN 才能发布 Release"
  fi
  export GH_TOKEN="${GH_TOKEN:-$GITHUB_TOKEN}"

  # draft release 无法通过 releases/tags 接口查到，所以走 releases 列表接口找。
  local release_id
  release_id=$(find_release_id "$tag")

  if [ -z "$release_id" ]; then
    printf '创建 Release %s\n' "$tag"
    # 先建 draft：asset 只能传到 uploads.github.com，那是未发布 Release
    # 唯一可用的上传入口。资产传完再统一 PATCH 转成已发布（正式版或预发布）。
    #
    # tag 必须已经在远端存在。gh release create 在 tag 不存在时会拿默认
    # 分支的提交悄悄建一个新 tag——那种 tag 指向的根本不是这次构建的提交，
    # 发布出去就是个错版本。所以这里先自己查一次，tag 不在就直接报错。
    #
    # 不用 gh 的 --verify-tag：它跟 --draft 一起用会报 404（gh CLI 的行为
    # 差异），单独用又拦不住 --draft 路径。
    if ! gh api "repos/{owner}/{repo}/git/ref/tags/$tag" >/dev/null 2>&1; then
      die "远端没有 tag ${tag}，拒绝发布：tag 必须先 push 到远端"
    fi
    #
    # 用 REST 直接建 draft，从 JSON 里取 id。
    # 不用 gh release create：它打印的是给人看的 URL，draft 的 html_url 是
    # .../releases/tag/untagged-<sha> 形态，从里头抠不出 id，抠出来的是
    # untagged-<sha>，后面 PATCH 会直接 404——那时 asset 已经传完、
    # Release 还停在 draft，状态很难收拾。
    # gh api 的 --jq 取 .id 是确定的，不依赖任何 URL 形态。
    local release_id
    release_id=$(gh api --method POST "repos/{owner}/{repo}/releases" \
      -f tag_name="$tag" -f name="$title" -f body="$(cat "$notes_file")" \
      -F draft=true -F prerelease=false --jq '.id')
    [ -n "$release_id" ] || die "创建 Release $tag 失败：拿不到它的 id"
  else
    printf 'Release %s 已存在（id=%s），覆盖 asset 并更新说明\n' "$tag" "$release_id"
  fi

  # 按 release id 传，不按 tag 查：REST 的 releases/tags 接口取不到 draft，
  # gh 是靠 GraphQL 的 pending tag 查询绕过去的，行为多绕一层。已经有 id
  # 就直接用它，路径确定。
  upload_assets "$release_id" "${assets[@]}"

  # 最后统一转正，两条分支共用同一段 PATCH：
  #   draft=false      让它出现在 tag 页面上（draft 的 asset 不显示在
  #                    tag 页面，只显示 GitHub 自动生成的源码包）
  #   prerelease       标明是预发布还是正式版（由 tag 决定）
  #   make_latest      正式版拿 Latest 标记，预发布不拿
  # tag_name 必须显式带上：漏掉它，GitHub 会把 draft 的 tag_name 重置成
  # untagged-<sha>，下次再跑就按 tag 找不到这个 Release 了。
  # 标题字段叫 name，不是 title。
  # 字段类型别搞混：draft / prerelease 是布尔，用 -F；make_latest 是字符串
  # 枚举（true/false/legacy），用 -f 传字符串。传错类型会被 API 判为
  # 参数不符。
  gh api --method PATCH "repos/{owner}/{repo}/releases/$release_id" \
    -f tag_name="$tag" -f name="$title" -f body="$(cat "$notes_file")" \
    -F draft=false -F prerelease="$prerelease_flag" -f make_latest="$make_latest_flag" >/dev/null
}

main() {
  local command="" tag="" dry_run=false
  for arg in "$@"; do
    case "$arg" in
      --dry-run) dry_run=true ;;
      -*) usage ;;
      *)
        if [ -z "$command" ]; then
          command="$arg"
        elif [ -z "$tag" ]; then
          tag="$arg"
        else
          usage
        fi
        ;;
    esac
  done

  case "$command" in
    prepare) ;;
    publish) ;;
    *) usage ;;
  esac
  [ -n "$tag" ] || usage

  # tag 会进 jq 表达式、URL 和 Release 标题，只放安全的字符。
  # jq 表达式是拼出来的（select(.tag_name == "$tag")），tag 里带引号或管道
  # 会把表达式撑变形，报出难懂的解析错误。
  case "$tag" in
    *[!A-Za-z0-9._+-]*) die "tag 含不支持的字符：$tag" ;;
  esac

  case "$command" in
    prepare) cmd_prepare "$tag" "$dry_run" ;;
    publish) cmd_publish "$tag" "$dry_run" ;;
  esac
}

# 直接执行时才跑 main：被测试脚本 source 进来时只取函数。
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  main "$@"
fi
