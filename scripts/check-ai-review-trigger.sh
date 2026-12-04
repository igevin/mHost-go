#!/usr/bin/env bash
# 检测 AI Code Review 的 pull_request_target 触发是否还在生效。
#
# 背景：GitHub 从 2026-12-02 起在 **public 仓库**默认封禁 pull_request_target
# 事件（默认 Actions 事件策略，见 GitHub 文档 "Securely using
# pull_request_target"）。仓库要继续用这个事件，必须显式配置一条允许它的
# 仓库级 Actions 策略。
#
# 策略一旦被删掉、或被改回默认，失效现场非常干净：run 的结论是
# startup_failure，一个 job 都不会创建，日志里也没有任何报错——GitHub 在
# 事件评估阶段就把这次运行掐掉了。于是 PR 上既没有审查意见，也没有日志说明
# 原因，看起来就像「AI 审查没发现问题」。这正是本脚本要盯的东西：把静默
# 失效变成一次显式的红灯。
#
# 判定依据只有一个：ai-review 最近一次 pull_request_target 运行的结论。
#   startup_failure → 触发没生效（被策略拦下，或工作流定义本身有语法错误）
#   其它结论         → 事件确实被放行了（排队中、运行中也算放行）
#   一次都没跑过     → 还没有 PR 触发过，不作判定
#
# 用法: bash scripts/check-ai-review-trigger.sh
#
# 依赖: gh CLI + GH_TOKEN（或 GITHUB_TOKEN）。读运行记录只需要 actions:read，
# GITHUB_TOKEN 默认就有——不需要任何仓库级 secret，也不读任何 workflow 文件。
set -euo pipefail

repo="${GITHUB_REPOSITORY:-}"
if [ -z "${repo}" ]; then
  printf 'check-ai-review-trigger: GITHUB_REPOSITORY 未设置，无法定位仓库
' >&2
  exit 2
fi

workflow="${AI_REVIEW_WORKFLOW:-ai-review.yml}"
event="${AI_REVIEW_EVENT:-pull_request_target}"

# 接口调用失败 ≠ 审查没问题，而是「查不到真相」。这种情况必须显式失败，
# 不能当成通过——否则守卫自己就成了静默失效的那一环。
runs=""
if ! runs=$(gh api "repos/${repo}/actions/workflows/${workflow}/runs?event=${event}&per_page=5" 2>&1); then
  printf 'check-ai-review-trigger: 读取 %s 的运行记录失败：%s
' "${workflow}" "${runs}" >&2
  exit 2
fi

count=$(printf '%s' "${runs}" | jq -r '.workflow_runs | length')
if [ "${count}" -eq 0 ]; then
  printf 'ok   %s 还没有 %s 运行记录（还没有 PR 触发过），不作判定
' "${workflow}" "${event}"
  exit 0
fi

conclusion=$(printf '%s' "${runs}" | jq -r '.workflow_runs[0].conclusion // "unknown"')
run_id=$(printf '%s' "${runs}" | jq -r '.workflow_runs[0].id // "unknown"')
run_url=$(printf '%s' "${runs}" | jq -r '.workflow_runs[0].html_url // ""')

if [ "${conclusion}" = "startup_failure" ]; then
  printf 'check-ai-review-trigger: %s 最近一次 %s 运行（#%s）结论是 startup_failure——审查触发没有生效。
' \
    "${workflow}" "${event}" "${run_id}" >&2
  if [ -n "${run_url}" ]; then
    printf '  运行记录：%s
' "${run_url}" >&2
  fi
  printf '  两种常见原因：
' >&2
  printf '    1) GitHub 的默认 Actions 事件策略在 public 仓库封禁了 %s。
' "${event}" >&2
  printf '       修复：仓库级 Actions 策略显式放行该事件——
' >&2
  printf '       Settings → Actions → Policies → workflow execution protection，事件白名单含 %s；
' "${event}" >&2
  printf '       或用 API 建一条允许该事件的策略：
' >&2
  printf '         gh api --method POST repos/%s/actions/policies \
' "${repo}" >&2
  printf '           --input - <<'JSON'
' >&2
  printf '         {"name":"Allow %s","target":"actions","enforcement":"active",
' "${event}" >&2
  printf '          "rules":[{"type":"restrict_action_events","parameters":{"allowed_events":["%s"]}}]}
' "${event}" >&2
  printf '         JSON
' >&2
  printf '    2) 工作流定义本身有语法错误：检查 .github/workflows/%s。
' "${workflow}" >&2
  exit 1
fi

printf 'ok   %s 最近一次 %s 运行（#%s）结论是 %s，事件已被放行
' \
  "${workflow}" "${event}" "${run_id}" "${conclusion}"
exit 0
