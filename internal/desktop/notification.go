package desktop

import (
	"fmt"
	"strings"

	app "github.com/igevin/mHost-go/internal/app"
)

// 通知层：把散在壳层与页面里的“问题、提示、回执”收成一个统一的通知
// 展示位。
//
// 之前的做法是壳层一条横幅、页面再一条横幅：两条同时出现时用户不知道
// 该先看哪条，而且两页各画各的，样式和说法都不一样。这里把通知变成
// 数据，由壳层统一挑选与渲染。

// Severity 是通知的严重度。
type Severity int

const (
	// SeverityNotice 是普通提示：告诉用户发生了什么，不要求处理。
	SeverityNotice Severity = iota
	// SeverityWarning 是警告：用户最好看一眼，但不挡着别的操作。
	SeverityWarning
	// SeverityError 是错误：出了问题，需要用户处理。
	SeverityError
)

// Label 是严重度的文字标签。
//
// 严重度不能只靠颜色表达：色觉障碍的用户看不出来，截图里也丢掉了。
func (s Severity) Label() string {
	switch s {
	case SeverityError:
		return "Error"
	case SeverityWarning:
		return "Warning"
	default:
		return "Notice"
	}
}

// Notification 是一条通知。
type Notification struct {
	// ID 是这条通知的标识：同一条通知更新时靠它替换，而不是越堆越多。
	ID string
	// Key 用来识别“同一个问题”：同一个问题被壳层与页面各报一次时只留
	// 一条。空表示用 Message 兜底。
	Key string
	// Scope 是归属：空表示与应用整体有关，否则是页面名。
	//
	// 页面归属要保留：用户在 Hosts 页看到一条通知，得知道它是 Hosts 页
	// 的问题，不是别的页面的。
	Scope string
	// Severity 是严重度。
	Severity Severity
	// Message 是给用户看的一句话。
	Message string
	// Detail 是技术细节（收在可展开区里）。
	Detail string
	// Retryable 表示可以重试。
	Retryable bool
	// Retry 是重试动作。
	Retry func()
	// ActionLabel 是额外动作按钮上的字；空表示没有额外动作。
	//
	// 「重试」之外的出路用它给：例如启动被闸门挡住时的「仍然接管」（#157）。
	// 发布版走壳层托管，页面横幅根本不画 —— 只在页面横幅上放按钮，真实
	// 用户是看不到的。
	ActionLabel string
	// Action 是额外动作。
	Action func()
	// Dismiss 是关闭动作（没有就只展示，不给关闭按钮）。
	Dismiss func()
}

// severityForProblem 把错误分类映射成通知严重度。
//
// 用户自己按了取消不是错误；操作过期是警告（结果可能不是用户想要的，
// 但系统没坏）。
func severityForProblem(problem *app.UIError) Severity {
	if problem == nil {
		return SeverityNotice
	}
	switch problem.Kind {
	case app.ErrorCanceled, app.ErrorPickerCancelled:
		return SeverityNotice
	case app.ErrorStale:
		return SeverityWarning
	default:
		return SeverityError
	}
}

// pickNotification 按严重度挑出要展示的那一条。
//
// 不是 FIFO：后到的一条普通提示不该把先前的一条错误顶掉 —— 用户会
// 以为事情过去了。错误优先于警告，警告优先于普通提示；同级时全局的
// 排前面（它跟整个应用有关）。
func pickNotification(items []Notification) (Notification, bool) {
	if len(items) == 0 {
		return Notification{}, false
	}
	best := items[0]
	for _, item := range items[1:] {
		if beats(item, best) {
			best = item
		}
	}
	return best, true
}

// beats 判断一条通知是否比另一条更该先展示。
func beats(candidate, current Notification) bool {
	if candidate.Severity != current.Severity {
		return candidate.Severity > current.Severity
	}
	// 同级：全局的排前面。
	return candidate.Scope == "" && current.Scope != ""
}

// dedupeNotifications 去掉重复报了两遍的同一个问题。
//
// 同一个错误可能既进页面又进壳层（比如 DNS 运行异常）：用户看到两条
// 一模一样的横幅只会觉得界面坏了。
func dedupeNotifications(items []Notification) []Notification {
	seen := map[string]bool{}
	out := make([]Notification, 0, len(items))
	for _, item := range items {
		key := item.Key
		if key == "" {
			key = item.Message
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, item)
	}
	return out
}

// notificationScopeLabel 返回通知的归属标签。
func notificationScopeLabel(item Notification) string {
	return item.Scope
}

// notificationMessageText 把错误渲染成给用户看的一句话。
//
// 错误分类的前缀要留着（“Authorization: …”比干巴巴一句报错有用），但
// 跟严重度标签重复的那个要去掉：通知位已经写了“Notice”，正文里再来
// 一遍“Notice: ”看着像手滑。
func notificationMessageText(problem *app.UIError) string {
	if problem == nil {
		return ""
	}
	label := hostsErrorLabel(*problem)
	message := problem.Message
	if label == severityForProblem(problem).Label()+": " {
		label = ""
	}
	return label + message
}

// notificationDetailText 返回技术细节。
func notificationDetailText(problem *app.UIError) string {
	if problem == nil {
		return ""
	}
	return problem.Detail
}

// notificationLine 把一条通知渲染成一行文字。
func notificationLine(item Notification) string {
	line := item.Severity.Label()
	if scope := notificationScopeLabel(item); scope != "" {
		line += " · " + scope
	}
	return line + " · " + item.Message
}

// formatNotificationList 把其余通知渲染成详情行。
func formatNotificationList(items []Notification) []string {
	lines := make([]string, 0, len(items))
	for _, item := range items {
		lines = append(lines, notificationLine(item))
	}
	return lines
}

// formatImportResults 把导入的逐项结果渲染成详情行。
func formatImportResults(results []app.ProfileImportResult) []string {
	lines := make([]string, 0, len(results))
	for _, result := range results {
		lines = append(lines, importResultText(result))
	}
	return lines
}

// importResultSummary 给导入结果一句话总结。
func importResultSummary(results []app.ProfileImportResult) string {
	imported, skipped, failed := 0, 0, 0
	for _, result := range results {
		switch result.Status {
		case app.ProfileImportImported:
			imported++
		case app.ProfileImportSkipped:
			skipped++
		case app.ProfileImportFailed:
			failed++
		}
	}
	parts := []string{fmt.Sprintf("%d imported", imported)}
	if skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", skipped))
	}
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", failed))
	}
	return strings.Join(parts, " · ")
}

// importResultSeverity 导入结果的严重度：有失败项就是警告（用户得知道
// 哪个文件没进来），全成功只是提示。
func importResultSeverity(results []app.ProfileImportResult) Severity {
	for _, result := range results {
		if result.Status == app.ProfileImportFailed {
			return SeverityWarning
		}
	}
	return SeverityNotice
}
