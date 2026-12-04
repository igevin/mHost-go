package desktop

import (
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

// 这一层是「界面怎么把状态说给人听」的纯逻辑：文案与判定分开，改
// 文案不需要碰状态判定，改判定也不会顺手改掉文案。
//
// 收敛的思路：把一串 badge（Saved / Unsaved / Active / Changed
// outside mHost）换成一句话，把实现术语（staged、read-back、managed
// block、drift）换成用户能懂的话。

// hostsProfileSummary 说明当前 Profile 的保存与应用状态。
//
// saved 表示内容已存盘，applied 表示这个 Profile 现在是系统里生效的
// 那一个。两个都为真且有未保存修改时，要说清楚**生效的是已保存的那
// 一版**：用户改完就以为生效了，是这类工具最容易踩的坑。
func hostsProfileSummary(saved, applied bool) string {
	switch {
	case !saved && applied:
		return "Unsaved changes · the applied version is still in effect"
	case !saved:
		return "Unsaved changes · not applied to the system yet"
	case applied:
		return "Saved · applied to the system"
	default:
		return "Saved · not applied to the system yet"
	}
}

// hostsDriftNotice 在系统 hosts 被外部改动时给一句人话提示。
//
// 系统 hosts 被别的工具改过之后，界面上显示的「已应用」其实已经不
// 成立了 —— 但这不是错误，只是需要用户知道。正常情况下不给任何提
// 示：常驻的警告等于没有警告。
func hostsDriftNotice(changedOutside bool) string {
	if !changedOutside {
		return ""
	}
	return "The system hosts file was changed outside this app. Apply again to bring it back in line."
}

// dnsProfileSummary 说明 DNS Profile 的保存与使用状态。
//
// inUse 表示这个 Profile 的规则参与应答（存储态的 Enabled）。DNS 侧
// 的这个开关对用户来说不是「启用/停用」这么工程的说法，而是「用不用
// 这个 Profile」。
func dnsProfileSummary(saved, inUse bool) string {
	switch {
	case !saved && inUse:
		return "Unsaved changes · the saved rules are still in effect"
	case !saved:
		return "Unsaved changes · not in effect yet"
	case inUse:
		return "Saved · in use"
	default:
		return "Saved · not in use"
	}
}

// dnsStatusView 是 DNS 状态卡要展示的内容。
type dnsStatusView struct {
	// State 是三种稳定状态之一。
	State dnsstatus.DisplayState
	// Title 是稳定状态的标题。
	Title string
	// Reason 是具体状态：稳定状态标题不足以说明问题时的补充（例
	// 如「提权 proxy 已经不在了」）。与 Title 相同时不重复。
	Reason string
	// Detail 是补充说明。
	Detail string
	// Warnings 是独立的警告行：警告不改变运行状态本身。
	Warnings []string
	// Stale 表示状态采集失败，展示的状态可能已经过期。
	Stale bool
	// StaleText 是给用户看的过期说明（已经是一句完整的话）。
	StaleText string
	// ShowRetry 表示要保留重试入口（只有采集失败时才需要）。
	ShowRetry bool
	// Collecting 表示还没采集到第一次状态：这是瞬时状态，不是“需要
	// 处理”。
	Collecting bool
	// Progress 是瞬时进度：开启、关闭、恢复期间显示。
	Progress string
	// Actions 是这个状态下可以做的动作。
	Actions []dnsstatus.Action
}

// dnsStatusView 把状态判定转成状态卡的展示内容。
//
// 三条规矩：
//  1. 顶部只给三种稳定状态之一（关闭 / 运行中 / 需要处理）；
//  2. 警告与运行状态分开表达：加密 DNS 时仍然是「运行中 + 警告」，
//     不能因为有警告就说成不健康，也不能把运行状态弄丢；
//  3. 状态采集失败要明说「可能已过期」，并保留重试入口；正常状态
//     不展示刷新按钮。
func (m *DNSWorkbenchModel) dnsStatusView() dnsStatusView {
	verdict := m.Verdict
	view := dnsStatusView{
		State:   dnsstatus.DisplayFor(verdict.State),
		Detail:  verdict.Detail,
		Actions: verdict.Actions,
	}
	if verdict.State == "" {
		// 还没采集到第一次状态：这是瞬时状态，不能当成“需要处理”——
		// 刚打开页面就报一个假问题，比什么都不说更糟。
		view.Collecting = true
		view.Title = "Checking the DNS status…"
		if m.statusErr != nil {
			view.Collecting = false
			view.Title = "The DNS status could not be read"
			view.Stale = true
			view.StaleText = m.statusErr.Error()
			view.ShowRetry = true
		}
		return view
	}
	switch view.State {
	case dnsstatus.DisplayOff:
		view.Title = "DNS mode is off"
	case dnsstatus.DisplayRunning:
		view.Title = "DNS mode is running"
	case dnsstatus.DisplayAttention:
		view.Title = "DNS mode needs attention"
	}
	if verdict.Title != "" && verdict.Title != view.Title {
		view.Reason = verdict.Title
	}
	if notice := encryptedDNSNotice(m.Status.Encrypted); notice != "" {
		view.Warnings = append(view.Warnings, notice)
	}
	if m.Status.UpstreamError != "" {
		view.Warnings = append(view.Warnings, m.Status.UpstreamError)
	}
	// 上游没能重新读到、沿用的那份可能已过期：独立一行警告，用户才看得
	// 到「解析不了」的原因。
	if m.Status.UpstreamNote != "" {
		view.Warnings = append(view.Warnings, m.Status.UpstreamNote)
	}
	if m.statusErr != nil {
		view.Stale = true
		view.StaleText = m.statusErr.Error()
		view.ShowRetry = true
	}
	if m.busy() {
		view.Progress = m.BusyLabel
	}
	return view
}
