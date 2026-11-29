#!/usr/bin/env bash
# 发布 mHost 的 GitHub Release。
#
# CI（.github/workflows/release.yml）在 `v*` tag push 时分两步调用本脚本：
#   prepare  把 build/darwin-arm64 的产物整理成可上传的 asset 集合，
#            并生成 RELEASE_NOTES.md；
#   publish  读取 RELEASE_NOTES.md，创建或更新该 tag 的 draft Release。
# 拆成两步，是为了让 workflow 在发布失败时仍然能上传 workflow artifact，
# 至少留下可手工取回的构建产物。
#
# Release 建为 draft：本项目的产物是 ad-hoc 自签名、未公证的 Alpha，
# 按 docs/phase-3/alpha-verification.md 的流程要先在 M 系列 Mac 真机验证，
# 再由人手动发布。源项目（igevin/mHost）的 release.yml 同样用 draft。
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
  publish  创建或更新该 tag 的 draft Release，并上传 asset
EOF
  exit 2
}

# 读取 build-metadata.txt 里的一个字段
read_meta() {
  sed -n "s/^$1=//p" "$output/build-metadata.txt" | head -n 1
}

# 计算 SHA-256：macOS 自带 shasum，Linux 只有 sha256sum，两者输出格式一致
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
    # 非 macOS：zip 保留不了资源分支与权限位，仅供本地演练。
    (cd "$output" && zip -qry "$(basename "$zip_path")" "$(basename "$app")")
  fi
}

cmd_prepare() {
  local tag="$1" dry_run="$2"

  [ -d "$output" ] || die "找不到构建目录 $output，请先运行 scripts/build-darwin-arm64.sh"
  [ -f "$output/build-metadata.txt" ] ||
    die "缺少 build-metadata.txt，请先运行 scripts/verify-darwin-arm64.sh"

  local app="$output/mHost.app"
  [ -d "$app" ] || die "缺少应用包 $app"

  local dmg
  dmg=$(find "$output" -maxdepth 1 -name '*.dmg' -type f -print -quit)
  [ -n "$dmg" ] || die "找不到 .dmg 安装镜像"

  local zip_path="$output/mHost.app.zip"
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

  # mygo.json 里的版本是应用包自身的版本（CFBundleShortVersionString），
  # 与 tag 的发布线不一定相同，Release 说明里两者都写清楚。
  local app_version
  app_version=$(sed -n 's/^[[:space:]]*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$root/mygo.json" | head -n 1)
  [ -n "$app_version" ] || app_version="未知"

  cat >"$notes_file" <<EOF
## mHost $tag（darwin/arm64）

由 tag \`$tag\` 触发，在 macOS Apple silicon runner 上构建。

### 产物

| 文件 | 说明 |
| --- | --- |
| \`$(basename "$dmg")\` | 安装镜像，Apple silicon（arm64） |
| \`mHost.app.zip\` | 应用包，免挂载 DMG 直接解压 |
| \`SHA256SUMS\` | 上面两个二进制的 SHA-256 校验和 |
| \`build-metadata.txt\` | 构建元数据（commit、Go/MyGo 版本、runner 架构） |

### 安装

1. 下载 \`$(basename "$dmg")\`。
2. 双击挂载，把 \`mHost.app\` 拖到 \`Applications\`。
3. 首次启动：应用是 ad-hoc 自签名、未经过 Apple 公证，Gatekeeper 会拦截。
   选「右键 → 打开」，或执行：

   \`\`\`bash
   xattr -dr com.apple.quarantine /Applications/mHost.app
   \`\`\`

### 校验

\`\`\`bash
shasum -a 256 -c SHA256SUMS
\`\`\`

### 构建信息

- tag：\`$tag\`
- commit：\`${commit:-未知}\`
- 应用包版本（mygo.json）：\`$app_version\`
- runner 架构：\`${runner_arch:-未知}\`
- Go：\`${go_version:-未知}\`
- MyGo：\`${mygo_version:-未知}\`

> 本 Release 为 draft：产物尚未公证，需先在 M 系列 Mac 真机验证再发布。
EOF

  if [ "$dry_run" = true ]; then
    printf 'DRY RUN: 将准备以下 asset（不访问 GitHub）\n'
    printf '  %s\n' "$(basename "$dmg")" "mHost.app.zip" "SHA256SUMS" "build-metadata.txt"
    printf '\n--- %s ---\n' "$notes_file"
    cat "$notes_file"
  else
    printf '已准备 release 资产与说明：%s\n' "$notes_file"
  fi
}

cmd_publish() {
  local tag="$1" dry_run="$2"

  [ -f "$notes_file" ] || die "缺少 $notes_file，请先运行 scripts/publish-release.sh prepare $tag"

  local dmg
  dmg=$(find "$output" -maxdepth 1 -name '*.dmg' -type f -print -quit)
  [ -n "$dmg" ] || die "找不到 .dmg 安装镜像"

  local assets=("$dmg" "$output/mHost.app.zip" "$output/SHA256SUMS" "$output/build-metadata.txt")
  for asset in "${assets[@]}"; do
    [ -f "$asset" ] || die "缺少 asset $asset"
  done

  local title="mHost $tag"

  if [ "$dry_run" = true ]; then
    printf 'DRY RUN: 将创建 draft Release %s\n' "$tag"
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
  release_id=$(gh api "repos/{owner}/{repo}/releases" --paginate \
    --jq ".[] | select(.tag_name == \"$tag\") | .id" | head -n 1)

  if [ -n "$release_id" ]; then
    printf 'Release %s 已存在（id=%s），覆盖 asset 并更新说明\n' "$tag" "$release_id"
    gh release upload "$tag" "${assets[@]}" --clobber
    gh release edit "$tag" --title "$title" --notes-file "$notes_file"
  else
    printf '创建 draft Release %s\n' "$tag"
    gh release create "$tag" --draft --title "$title" --notes-file "$notes_file" "${assets[@]}"
  fi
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

  case "$command" in
    prepare) cmd_prepare "$tag" "$dry_run" ;;
    publish) cmd_publish "$tag" "$dry_run" ;;
  esac
}

main "$@"
