package desktop

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/alphaboot"
	"github.com/igevin/mHost-go/internal/app/dnssvc"
	"github.com/igevin/mHost-go/internal/dnsstatus"
	"github.com/igevin/mHost-go/internal/storage"
)

// 通知系统（#92）的渲染层验收：同一时刻只有一条全宽通知；严重度决定
// 先显示哪一条；通知带着页面归属；全局问题在任何页面都看得见。

// newNotificationShell 造一个带 DNS 页的壳层。
func newNotificationShell(t *testing.T) *AlphaModel {
	t.Helper()
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	boot := &alphaboot.Result{
		Service: svc,
		DNS:     dnssvc.New(t.TempDir(), storage.NewOSVolume()),
	}
	model := NewAlphaModel(boot, nil)
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }
	model.Hosts.Async = func(fn func()) { fn() }
	model.Hosts.Dispatch = func(fn func()) { fn() }
	if model.DNS != nil {
		model.DNS.Async = func(fn func()) { fn() }
		model.DNS.Dispatch = func(fn func()) { fn() }
	}
	return model
}

// TestNotificationSlotShowsOnlyOneAtATime 壳层与页面各有一条通知时，只
// 显示一条（最高优先级的那条），不叠两条横幅。
func TestNotificationSlotShowsOnlyOneAtATime(t *testing.T) {
	model := newNotificationShell(t)
	model.Hosts.Problem = &app.UIError{
		Kind:    app.ErrorWrite,
		Message: "The write failed.",
		Detail:  "the hosts file is read-only",
	}
	model.problem = &app.UIError{
		Kind:    app.ErrorInternal,
		Message: "The DNS proxy stopped unexpectedly.",
	}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()

	if !tester.HasText("The DNS proxy stopped unexpectedly.") {
		t.Fatalf("the global error is not shown: %q", tester.Texts())
	}
	if tester.HasText("The write failed.") {
		t.Fatalf("two notifications are stacked: %q", tester.Texts())
	}
}

// TestNotificationSlotPrefersTheErrorOverTheNotice 错误优先于提示。
func TestNotificationSlotPrefersTheErrorOverTheNotice(t *testing.T) {
	model := newNotificationShell(t)
	model.Hosts.Info = "The profile was saved."
	model.Hosts.Problem = &app.UIError{
		Kind:    app.ErrorWrite,
		Message: "The write failed.",
	}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()

	if !tester.HasText("The write failed.") {
		t.Fatalf("the error is not shown first: %q", tester.Texts())
	}
	if !tester.HasText("1 more") {
		t.Fatalf("the remaining notification is not reachable: %q", tester.Texts())
	}
}

// TestNotificationSlotKeepsTheRestReachable 多条通知时其余的仍可访问。
func TestNotificationSlotKeepsTheRestReachable(t *testing.T) {
	model := newNotificationShell(t)
	model.Hosts.Problem = &app.UIError{
		Kind:    app.ErrorWrite,
		Message: "The write failed.",
	}
	model.Hosts.Info = "The profile was saved."
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()

	if !tester.HasText("1 more") {
		t.Fatalf("the remaining notification is not reachable: %q", tester.Texts())
	}
	// 展开后能看到那条提示。
	if err := tester.Click("1 more"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if !tester.HasText("The profile was saved.") {
		t.Fatalf("the hidden notification is not visible after expanding: %q", tester.Texts())
	}
}

// TestNotificationSlotShowsTheSeverityInWords 严重度不能只靠颜色。
func TestNotificationSlotShowsTheSeverityInWords(t *testing.T) {
	model := newNotificationShell(t)
	model.Hosts.Problem = &app.UIError{
		Kind:    app.ErrorWrite,
		Message: "The write failed.",
	}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Error") {
		t.Fatalf("the severity is not spelled out: %q", tester.Texts())
	}
}

// TestNotificationKeepsItsPageScope 页面通知带着页面归属；切页后它不
// 跟着跑，回来还在。
func TestNotificationKeepsItsPageScope(t *testing.T) {
	model := newNotificationShell(t)
	model.Hosts.Problem = &app.UIError{
		Kind:    app.ErrorWrite,
		Message: "The hosts write failed.",
	}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Hosts") {
		t.Fatalf("the page scope is missing: %q", tester.Texts())
	}

	// 切到 DNS 页：Hosts 页的通知不该跟着跑。
	model.SelectedNav = 1
	tester.Frame()
	if tester.HasText("The hosts write failed.") {
		t.Fatalf("the hosts notification leaked into the DNS page: %q", tester.Texts())
	}

	// 切回来：上下文还在。
	model.SelectedNav = 0
	tester.Frame()
	if !tester.HasText("The hosts write failed.") {
		t.Fatalf("the notification did not come back: %q", tester.Texts())
	}
}

// TestGlobalDNSProblemIsVisibleOnTheHostsPage DNS 运行异常在用户停在
// Hosts 页时也要看得见。
func TestGlobalDNSProblemIsVisibleOnTheHostsPage(t *testing.T) {
	model := newNotificationShell(t)
	model.problem = &app.UIError{
		Kind:    app.ErrorInternal,
		Message: "The DNS proxy stopped unexpectedly.",
	}
	tester := ui.NewTester(model.View, 1120, 760)
	model.SelectedNav = 0
	tester.Frame()
	if !tester.HasText("The DNS proxy stopped unexpectedly.") {
		t.Fatalf("the DNS problem is not visible on the hosts page: %q", tester.Texts())
	}
}

// TestDismissingANotificationDoesNotPretendTheProblemIsGone 关掉通知不
// 改变真实状态：DNS 页的状态卡仍然说 proxy 没了。
func TestDismissingANotificationDoesNotPretendTheProblemIsGone(t *testing.T) {
	model := newNotificationShell(t)
	model.DNS.Runtime = newFakeDNSRuntime()
	model.DNS.Verdict = dnsstatus.Verdict{
		State:   dnsstatus.StateProxyGone,
		Title:   "The DNS proxy is no longer running",
		Detail:  "The rules are not being applied any more.",
		Actions: []dnsstatus.Action{dnsstatus.ActionRestore, dnsstatus.ActionStart},
	}
	model.problem = &app.UIError{
		Kind:    app.ErrorInternal,
		Message: "The DNS proxy stopped unexpectedly.",
	}
	tester := ui.NewTester(model.View, 1120, 760)
	model.SelectedNav = 1
	tester.Frame()
	if !tester.HasText("The DNS proxy stopped unexpectedly.") {
		t.Fatalf("the problem is not shown: %q", tester.Texts())
	}
	if err := tester.Click("Dismiss"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if tester.HasText("The DNS proxy stopped unexpectedly.") {
		t.Fatalf("the notification was not dismissed: %q", tester.Texts())
	}
	// 真实状态还在：状态卡仍然说 proxy 不在了。
	if !tester.HasText("The DNS proxy is no longer running") {
		t.Fatalf("the real state was hidden by the dismissal: %q", tester.Texts())
	}
}

// TestImportResultsLiveInTheNotificationDetails 导入的逐项结果收在可
// 展开详情里，不变成一堆横幅。
func TestImportResultsLiveInTheNotificationDetails(t *testing.T) {
	model := newNotificationShell(t)
	model.Hosts.ImportResults = []app.ProfileImportResult{
		{Path: filepath.Join(t.TempDir(), "a.hosts"), Name: "a", Status: app.ProfileImportImported},
		{Path: filepath.Join(t.TempDir(), "b.hosts"), Name: "b", Status: app.ProfileImportFailed, Reason: "bad format"},
	}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Import results") {
		t.Fatalf("the import summary is missing: %q", tester.Texts())
	}
	if tester.HasText("bad format") {
		t.Fatalf("the per-item details should be folded away: %q", tester.Texts())
	}
	if err := tester.Click("Details"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if !tester.HasText("bad format") {
		t.Fatalf("the per-item details are not reachable: %q", tester.Texts())
	}
}

// TestAuthorizationCancellationKeepsItsNarrative 授权取消要保持原来的
// 说法（是通知不是错误），不能被统一通知位改成“错误”。
func TestAuthorizationCancellationKeepsItsNarrative(t *testing.T) {
	model := newNotificationShell(t)
	model.Hosts.Problem = &app.UIError{
		Kind:    app.ErrorCanceled,
		Message: "The authorization was canceled.",
	}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Notice") {
		t.Fatalf("the cancellation is not presented as a notice: %q", tester.Texts())
	}
	if tester.HasText("Error") {
		t.Fatalf("the cancellation is presented as an error: %q", tester.Texts())
	}
}

// TestShellNotificationsCollectsTheCurrentPageOnly 当前页面的通知才被
// 收集。
func TestShellNotificationsCollectsTheCurrentPageOnly(t *testing.T) {
	model := newNotificationShell(t)
	model.Hosts.Problem = &app.UIError{Kind: app.ErrorWrite, Message: "hosts problem"}
	model.DNS.Problem = &app.UIError{Kind: app.ErrorWrite, Message: "dns problem"}

	model.SelectedNav = 0
	items := model.shellNotifications()
	if !containsMessage(items, "hosts problem") {
		t.Fatalf("the hosts problem is missing: %+v", items)
	}
	if containsMessage(items, "dns problem") {
		t.Fatalf("the dns problem leaked into the hosts page: %+v", items)
	}

	model.SelectedNav = 1
	items = model.shellNotifications()
	if !containsMessage(items, "dns problem") {
		t.Fatalf("the dns problem is missing: %+v", items)
	}
	if containsMessage(items, "hosts problem") {
		t.Fatalf("the hosts problem leaked into the dns page: %+v", items)
	}
}

// containsMessage 判断通知列表里有没有这条消息。
func containsMessage(items []Notification, message string) bool {
	for _, item := range items {
		if strings.Contains(item.Message, message) {
			return true
		}
	}
	return false
}

var _ = context.Background
