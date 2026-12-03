package desktop

import (
	"fmt"
	"strings"
	"testing"

	app "github.com/igevin/mHost-go/internal/app"
)

// TestPickNotificationPrefersErrors 错误优先于警告，警告优先于提示。
//
// 不是 FIFO：后到的一条普通提示不该把先前的一条错误顶掉。
func TestPickNotificationPrefersErrors(t *testing.T) {
	items := []Notification{
		{ID: "notice", Severity: SeverityNotice, Message: "DNS mode is on."},
		{ID: "warning", Severity: SeverityWarning, Message: "The system file was changed outside this app."},
		{ID: "error", Severity: SeverityError, Message: "The write failed."},
	}
	top, ok := pickNotification(items)
	if !ok {
		t.Fatal("no notification was picked")
	}
	if top.ID != "error" {
		t.Fatalf("picked %q, want the error", top.ID)
	}
}

func TestPickNotificationPrefersWarningOverNotice(t *testing.T) {
	items := []Notification{
		{ID: "notice", Severity: SeverityNotice, Message: "DNS mode is on."},
		{ID: "warning", Severity: SeverityWarning, Message: "The system file was changed outside this app."},
	}
	top, _ := pickNotification(items)
	if top.ID != "warning" {
		t.Fatalf("picked %q, want the warning", top.ID)
	}
}

// TestPickNotificationPrefersGlobalOnTie 同级时全局的排前面：它跟整个
// 应用有关，页面自己的问题其次。
func TestPickNotificationPrefersGlobalOnTie(t *testing.T) {
	items := []Notification{
		{ID: "page", Scope: "Hosts", Severity: SeverityError, Message: "page problem"},
		{ID: "global", Severity: SeverityError, Message: "global problem"},
	}
	top, _ := pickNotification(items)
	if top.ID != "global" {
		t.Fatalf("picked %q, want the global one", top.ID)
	}
}

// TestPickNotificationEmpty 没有通知时不该返回一条空的。
func TestPickNotificationEmpty(t *testing.T) {
	if _, ok := pickNotification(nil); ok {
		t.Fatal("an empty list should not produce a notification")
	}
}

// TestSeverityForProblem 错误分类映射到通知严重度。
//
// 用户取消不是错误（用户自己按了取消）；操作过期是警告（结果可能不是
// 用户想要的，但系统没坏）。
func TestSeverityForProblem(t *testing.T) {
	cases := []struct {
		kind app.UIErrorKind
		want Severity
	}{
		{kind: app.ErrorWrite, want: SeverityError},
		{kind: app.ErrorReadback, want: SeverityError},
		{kind: app.ErrorPermission, want: SeverityError},
		{kind: app.ErrorBackup, want: SeverityError},
		{kind: app.ErrorInternal, want: SeverityError},
		{kind: app.ErrorStale, want: SeverityWarning},
		{kind: app.ErrorCanceled, want: SeverityNotice},
		{kind: app.ErrorPickerCancelled, want: SeverityNotice},
	}
	for _, testCase := range cases {
		got := severityForProblem(&app.UIError{Kind: testCase.kind})
		if got != testCase.want {
			t.Fatalf("severityForProblem(%q) = %v, want %v", testCase.kind, got, testCase.want)
		}
	}
}

// TestSeverityLabelIsNotColorOnly 严重度要有文字：不能只靠颜色区分。
func TestSeverityLabelIsNotColorOnly(t *testing.T) {
	cases := map[Severity]string{
		SeverityError:   "Error",
		SeverityWarning: "Warning",
		SeverityNotice:  "Notice",
	}
	for severity, want := range cases {
		if got := severity.Label(); got != want {
			t.Fatalf("Severity(%v).Label() = %q, want %q", severity, got, want)
		}
	}
}

// TestDedupeNotifications 同一个问题被壳层与页面各报一次时只留一条。
func TestDedupeNotifications(t *testing.T) {
	items := []Notification{
		{ID: "global", Message: "The DNS proxy stopped unexpectedly."},
		{ID: "page", Scope: "DNS", Message: "The DNS proxy stopped unexpectedly."},
		{ID: "other", Scope: "Hosts", Message: "Something else."},
	}
	got := dedupeNotifications(items)
	if len(got) != 2 {
		t.Fatalf("deduped = %d notifications, want 2: %+v", len(got), got)
	}
	if got[0].ID != "global" {
		t.Fatalf("the global one should be kept, got %q", got[0].ID)
	}
}

// TestFormatNotificationList 其余通知的详情列表要能读。
func TestFormatNotificationList(t *testing.T) {
	items := []Notification{
		{Scope: "Hosts", Severity: SeverityWarning, Message: "one"},
		{Severity: SeverityNotice, Message: "two"},
	}
	lines := formatNotificationList(items)
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	if !strings.Contains(lines[0], "Hosts") || !strings.Contains(lines[0], "one") {
		t.Fatalf("the scope is missing: %q", lines[0])
	}
	if !strings.Contains(lines[1], "two") {
		t.Fatalf("the message is missing: %q", lines[1])
	}
}

// TestFormatImportResults 导入的逐项结果折成详情行。
func TestFormatImportResults(t *testing.T) {
	results := []app.ProfileImportResult{
		{Path: "/tmp/a.hosts", Name: "a", Status: app.ProfileImportImported},
		{Path: "/tmp/b.hosts", Name: "b", Status: app.ProfileImportSkipped, Reason: "same name"},
	}
	lines := formatImportResults(results)
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	if !strings.Contains(lines[0], "a") || !strings.Contains(lines[1], "skipped") {
		t.Fatalf("lines = %q", lines)
	}
}

// TestImportResultSummary 导入结果给一句话总结：成功几个、失败几个。
func TestImportResultSummary(t *testing.T) {
	results := []app.ProfileImportResult{
		{Path: "/tmp/a.hosts", Name: "a", Status: app.ProfileImportImported},
		{Path: "/tmp/b.hosts", Name: "b", Status: app.ProfileImportImported},
		{Path: "/tmp/c.hosts", Name: "c", Status: app.ProfileImportFailed, Reason: "bad format"},
	}
	summary := importResultSummary(results)
	if !strings.Contains(summary, "2") || !strings.Contains(summary, "1") {
		t.Fatalf("summary = %q", summary)
	}
	if !strings.Contains(summary, "failed") {
		t.Fatalf("summary = %q", summary)
	}
}

// TestNotificationScopeLabel 全局通知不标页面归属，页面通知标出来。
func TestNotificationScopeLabel(t *testing.T) {
	if got := notificationScopeLabel(Notification{Scope: "Hosts"}); got != "Hosts" {
		t.Fatalf("scope label = %q", got)
	}
	if got := notificationScopeLabel(Notification{}); got != "" {
		t.Fatalf("scope label = %q, want empty", got)
	}
}

// TestNotificationMessageText 通知的正文要带上错误分类前缀（授权取消要
// 说成“通知”而不是“错误”）。
func TestNotificationMessageText(t *testing.T) {
	problem := &app.UIError{Kind: app.ErrorCanceled, Message: "The authorization was canceled."}
	got := notificationMessageText(problem)
	// 严重度标签已经写在通知位上了，正文里不重复一遍。
	if strings.Contains(got, "Notice") {
		t.Fatalf("the severity label is repeated in the message: %q", got)
	}
	if !strings.Contains(got, "canceled") {
		t.Fatalf("message = %q", got)
	}
	// 别的分类前缀要留着：比干巴巴一句报错有用。
	write := notificationMessageText(&app.UIError{Kind: app.ErrorWrite, Message: "The write failed."})
	if !strings.Contains(write, "Write error") {
		t.Fatalf("the error kind prefix is missing: %q", write)
	}
}

// TestNotificationDetailText 技术细节为空时不要给空的可展开区。
func TestNotificationDetailText(t *testing.T) {
	if got := notificationDetailText(&app.UIError{Message: "boom"}); got != "" {
		t.Fatalf("detail = %q, want empty", got)
	}
	got := notificationDetailText(&app.UIError{Message: "boom", Detail: "stack"})
	if got != "stack" {
		t.Fatalf("detail = %q", got)
	}
}

var _ = fmt.Sprintf
