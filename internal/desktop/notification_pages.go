package desktop

import (
	"fmt"
	"strings"

	app "github.com/igevin/mHost-go/internal/app"
)

// Notifications 暴露页面当前的通，交给壳层统一展示。
//
// 页面自己不再画横幅（壳层托管时）：壳层一条、页面一条，堆在一起用户
// 不知道该先看哪条。页面归属靠 Scope 保留 —— 用户在 Hosts 页看到一条
// 通知，知道它是 Hosts 页的事；切到别的页它不跟着跑，回来还在。
func (m *HostsWorkbenchModel) Notifications() []Notification {
	var items []Notification
	if m.Problem != nil {
		items = append(items, Notification{
			ID:        "hosts.problem",
			Key:       problemKey(m.Problem),
			Scope:     "Hosts",
			Severity:  severityForProblem(m.Problem),
			Message:   notificationMessageText(m.Problem),
			Detail:    notificationDetailText(m.Problem),
			Retryable: m.Problem.Retryable && m.canRetryProblem(),
			Retry:     m.RetryProblem,
			Dismiss:   m.DismissProblem,
		})
	}
	if m.Info != "" {
		items = append(items, Notification{
			ID:       "hosts.info",
			Scope:    "Hosts",
			Severity: SeverityNotice,
			Message:  m.Info,
			Dismiss:  func() { m.Info = "" },
		})
	}
	if len(m.ImportResults) > 0 {
		items = append(items, Notification{
			ID:       "hosts.import",
			Scope:    "Hosts",
			Severity: importResultSeverity(m.ImportResults),
			Message:  "Import results · " + importResultSummary(m.ImportResults),
			Detail:   strings.Join(formatImportResults(m.ImportResults), "\n"),
			Dismiss:  func() { m.ImportResults = nil },
		})
	}
	return items
}

// problemKey 是同一个问题的标识。
//
// 同一个错误可能既进页面又进壳层（DNS 运行异常就是这样）：两边拿到
// 的是同一个错误对象，用指针当 key 就能认出是同一件事，只留一条。
func problemKey(problem *app.UIError) string {
	if problem == nil {
		return ""
	}
	return fmt.Sprintf("%p", problem)
}

// Notifications 暴露页面当前的通，交给壳层统一展示。
//
// 与 Hosts 页同一套做法：页面归属靠 Scope 保留，严重度与统一通知位
// 由壳层处理。
func (m *DNSWorkbenchModel) Notifications() []Notification {
	var items []Notification
	if m.Problem != nil {
		item := Notification{
			ID:        "dns.problem",
			Key:       problemKey(m.Problem),
			Scope:     "DNS",
			Severity:  severityForProblem(m.Problem),
			Message:   notificationMessageText(m.Problem),
			Detail:    notificationDetailText(m.Problem),
			Retryable: m.Problem.Retryable,
			Dismiss:   func() { m.setProblem(nil) },
		}
		// 「仍然接管」必须出现在壳层的通知位上：发布版不画页面横幅，只在
		// 横幅上放按钮等于真实用户没有出路（#157）。
		if m.ProblemCanForce {
			item.ActionLabel = "Take Over Anyway"
			item.Action = m.StartDNSModeForce
		}
		items = append(items, item)
	}
	if m.Info != "" {
		items = append(items, Notification{
			ID:       "dns.info",
			Scope:    "DNS",
			Severity: SeverityNotice,
			Message:  m.Info,
			Dismiss:  func() { m.Info = "" },
		})
	}
	if len(m.ImportResults) > 0 {
		items = append(items, Notification{
			ID:       "dns.import",
			Scope:    "DNS",
			Severity: importResultSeverity(m.ImportResults),
			Message:  "Import results · " + importResultSummary(m.ImportResults),
			Detail:   strings.Join(formatImportResults(m.ImportResults), "\n"),
			Dismiss:  func() { m.ImportResults = nil },
		})
	}
	return items
}
