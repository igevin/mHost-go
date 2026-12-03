package desktop

import (
	"fmt"
	"strings"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/hostsfile"
)

// Apply 的风险分类（#94）。
//
// 目标：减少无风险 Apply 的确认打断 —— 纯新增规则时用户不想再看一遍
// 预览再点一次“应用”。但底层的每一步都不能少：仍然先 PreviewApply
// 生成计划，再 Apply；预览只是“不展示”，不是“不做”。

// applyRisk 是一次 Apply 的风险等级。
type applyRisk int

const (
	// applyRiskUnchanged 表示没有实际变化：写了也是白写，不该请求授权、
	// 不该再生成一份备份。
	applyRiskUnchanged applyRisk = iota
	// applyRiskAdditive 表示只有新增：已有的映射一个都没动。
	applyRiskAdditive
	// applyRiskOverwrite 表示有删除、有修改、有冲突，或者换成了另一个
	// 已应用的 Profile：这些都要让用户看清再动手。
	applyRiskOverwrite
)

// describe 给风险等级一句给用户看的话。
func (r applyRisk) describe() string {
	switch r {
	case applyRiskAdditive:
		return "Only new rules are added; the existing ones stay as they are."
	case applyRiskOverwrite:
		return "Some existing rules change; review the preview before applying."
	default:
		return "Nothing changed; there is nothing to write."
	}
}

// classifyApply 按计划内容给 Apply 分级。
//
// 判断针对 mHost 自己写的那一段（CurrentBlock / MergedBlock）：用户关心
// 的是“我们管的规则有没有变”，而不是“系统 hosts 文件有没有少一行” —
// 后者的说法不准确，我们从来不删系统自己的行。
//
// 另外两种情况一律按“有风险”处理：
//   - 计划里有冲突：得让用户挑保留哪个 IP；
//   - 计划属于另一个 Profile：等于用一份 Profile 覆盖掉正在生效的那份。
func classifyApply(plan app.ApplyPlan, appliedProfileID string) applyRisk {
	if len(plan.Conflicts) > 0 {
		return applyRiskOverwrite
	}
	if appliedProfileID != "" && plan.ProfileID != "" && plan.ProfileID != appliedProfileID {
		return applyRiskOverwrite
	}
	// “没有变化”按文本判定：管理块里多一行注释也是变化（写出去的文件
	// 不一样），按生效的映射判定会把用户的改动悄悄丢掉。
	if plan.CurrentBlock == plan.MergedBlock {
		return applyRiskUnchanged
	}
	added, removed, changed := applyChangeCounts(plan)
	switch {
	case removed > 0 || changed > 0:
		return applyRiskOverwrite
	case added == 0:
		// 文本变了但生效的映射没变（例如改了注释）：还是让用户看一眼。
		return applyRiskOverwrite
	default:
		return applyRiskAdditive
	}
}

// applyChangeCounts 数一数这次改动：新增几条、去掉几条、改了几条。
//
// 只看启用且带 IP 的规则：注释行与被注释掉的行不是生效的映射。
func applyChangeCounts(plan app.ApplyPlan) (added, removed, changed int) {
	current := hostsMappings(plan.CurrentBlock)
	merged := hostsMappings(plan.MergedBlock)
	for domain, ip := range merged {
		previous, existed := current[domain]
		switch {
		case !existed:
			added++
		case previous != ip:
			changed++
		}
	}
	for domain := range current {
		if _, existed := merged[domain]; !existed {
			removed++
		}
	}
	return added, removed, changed
}

// hostsMappings 把一段 hosts 文本解析成 域名 → IP 的映射。
func hostsMappings(content string) map[string]string {
	mappings := map[string]string{}
	for _, rule := range hostsfile.Parse(content).Rules {
		if rule.CommentOnly || !rule.Enabled || rule.IP == nil {
			continue
		}
		ip := rule.IP.String()
		for _, domain := range rule.Domains {
			// 同一域名多行时按第一次出现算：重复本身是冲突，走预览处理。
			if _, exists := mappings[domain]; !exists {
				mappings[domain] = ip
			}
		}
	}
	return mappings
}

// applyRiskSummary 给确认框一句话：会加几条、改几条。
func applyRiskSummary(risk applyRisk, plan app.ApplyPlan) string {
	added, removed, changed := applyChangeCounts(plan)
	switch risk {
	case applyRiskUnchanged:
		return "Nothing changed."
	case applyRiskAdditive:
		if added == 1 {
			return "Add 1 new rule to the system hosts file?"
		}
		return fmt.Sprintf("Add %d new rules to the system hosts file?", added)
	default:
		parts := []string{}
		if added > 0 {
			parts = append(parts, fmt.Sprintf("%d added", added))
		}
		if changed > 0 {
			parts = append(parts, fmt.Sprintf("%d changed", changed))
		}
		if removed > 0 {
			parts = append(parts, fmt.Sprintf("%d removed", removed))
		}
		return "Apply these changes to the system hosts file? " + strings.Join(parts, " · ")
	}
}
