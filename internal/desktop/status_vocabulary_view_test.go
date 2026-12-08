package desktop

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/app/demo"
	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsruntime"
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

// 这一组是渲染层的验收：#91 要的不是“逻辑对”，而是“界面上用户看到
// 的是人话”。逻辑在 status_vocabulary_test.go 里测，这里测出帧。

// TestHostsHeaderSaysWhichVersionIsInEffect 已应用且有未保存修改时，标
// 题行要说明生效的是已保存的那一版。
func TestHostsHeaderSaysWhichVersionIsInEffect(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	applyFirstProfile(t, svc)
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 new.local\n")
	model.SyncFromEditor()

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Unsaved changes · the applied version is still in effect") {
		t.Fatalf("the summary does not say which version is in effect: %q", tester.Texts())
	}
}

// TestHostsSidebarHasNoStatusBadges 侧栏只做列表概览：状态不再用一串
// badge 重复一遍。
func TestHostsSidebarHasNoStatusBadges(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "dev")
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	// 用精确匹配：标题行的那句“Saved · …”是说明，不是侧栏的 badge。
	for _, unwanted := range []string{"Unsaved", "Disabled", "Saved", "Active", "Changed outside mHost"} {
		if _, ok := tester.Find(unwanted); ok {
			t.Fatalf("the sidebar still shows the %q badge: %q", unwanted, tester.Texts())
		}
	}
}

// TestHostsProfileActionsMenuHasNoStorageToggle 主流程不再摆独立的
// 启用/停用开关：Apply 会自动启用。
func TestHostsProfileActionsMenuHasNoStorageToggle(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if err := tester.Click("Profile actions"); err != nil {
		t.Fatal(err)
	}
	menu := tester.Menu()
	if len(menu) == 0 {
		t.Fatal("the profile actions menu did not open")
	}
	for _, item := range menu {
		if strings.Contains(item, "Enable") || strings.Contains(item, "Disable") {
			t.Fatalf("the menu still offers a storage-state toggle: %q", menu)
		}
	}
}

// TestHostsToolbarAlwaysOffersApply Apply 不再因为 Profile 停用而改头
// 换面。
func TestHostsToolbarAlwaysOffersApply(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "dev")
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Apply…") {
		t.Fatalf("the apply action is missing: %q", tester.Texts())
	}
	if tester.HasText("Enable and Preview…") {
		t.Fatalf("the apply action is still conditional on the storage state: %q", tester.Texts())
	}
}

// TestDNSStatusCardShowsStableStates 状态卡顶部只给三种稳定状态之一。
func TestDNSStatusCardShowsStableStates(t *testing.T) {
	cases := []struct {
		name    string
		verdict dnsstatus.Verdict
		want    string
	}{
		{
			name:    "off",
			verdict: dnsstatus.Verdict{State: dnsstatus.StateOff, Title: "DNS mode is off", Detail: "The system uses your own DNS settings.", Actions: []dnsstatus.Action{dnsstatus.ActionStart}},
			want:    "DNS mode is off",
		},
		{
			name:    "running",
			verdict: dnsstatus.Verdict{State: dnsstatus.StateRunning, Title: "DNS mode is running", Detail: "The domains in your DNS profiles are answered locally.", Actions: []dnsstatus.Action{dnsstatus.ActionStop}},
			want:    "DNS mode is running",
		},
		{
			name:    "needs attention",
			verdict: dnsstatus.Verdict{State: dnsstatus.StateProxyGone, Title: "The DNS proxy is no longer running", Detail: "The rules are not being applied any more.", Actions: []dnsstatus.Action{dnsstatus.ActionRestore, dnsstatus.ActionStart}},
			want:    "DNS mode needs attention",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			runtime := newFakeDNSRuntime()
			harness := newDNSWorkbenchWithRuntime(runtime)
			harness.model.Verdict = testCase.verdict
			tester := ui.NewTester(harness.model.View, 1120, 760)
			tester.Frame()
			if !tester.HasText(testCase.want) {
				t.Fatalf("the stable state title %q is missing: %q", testCase.want, tester.Texts())
			}
			// 具体状态不能丢：用户得知道到底是哪件事要处理。
			if testCase.verdict.Title != testCase.want && !tester.HasText(testCase.verdict.Title) {
				t.Fatalf("the concrete state %q is missing: %q", testCase.verdict.Title, tester.Texts())
			}
		})
	}
}

// TestDNSStatusCardHidesRefreshWhenHealthy 状态正常时不摆“刷新”按钮。
func TestDNSStatusCardHidesRefreshWhenHealthy(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.status = dnsruntime.Status{Running: true, ProxyAlive: true}
	harness := newDNSWorkbenchWithRuntime(runtime)
	harness.model.Verdict = dnsstatus.Verdict{State: dnsstatus.StateRunning, Title: "DNS mode is running", Actions: []dnsstatus.Action{dnsstatus.ActionStop}}
	tester := ui.NewTester(harness.model.View, 1120, 760)
	tester.Frame()
	if tester.HasText("Refresh Status") {
		t.Fatalf("the refresh button is shown in the normal path: %q", tester.Texts())
	}
}

// TestDNSStatusCardOffersRetryWhenStale 采集失败时标记状态可能过期，
// 并保留重试入口。
func TestDNSStatusCardOffersRetryWhenStale(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.statusErr = errString("networksetup: timed out")
	harness := newDNSWorkbenchWithRuntime(runtime)
	harness.model.Verdict = dnsstatus.Verdict{State: dnsstatus.StateRunning, Title: "DNS mode is running", Actions: []dnsstatus.Action{dnsstatus.ActionStop}}
	harness.model.statusErr = runtime.statusErr
	tester := ui.NewTester(harness.model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("may be out of date") {
		t.Fatalf("the stale marker is missing: %q", tester.Texts())
	}
	if !tester.HasText("Try Again") {
		t.Fatalf("the retry entry is missing: %q", tester.Texts())
	}
}

// TestDNSProfileActionsMenuUsesProfileLanguage DNS 的启停开关外置在标题栏，
// 措辞用“用不用这个 Profile”，不使用存储层术语 Enable / Disable（#174）。
func TestDNSProfileActionsMenuUsesProfileLanguage(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.Load()
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Use this profile") {
		t.Fatalf("the header does not offer the profile switch: %q", tester.Texts())
	}
	if tester.HasText("Enable") || tester.HasText("Disable") {
		t.Fatalf("the page still uses the storage wording: %q", tester.Texts())
	}
	if err := tester.Click("Profile actions"); err != nil {
		t.Fatal(err)
	}
	menu := tester.Menu()
	if len(menu) == 0 {
		t.Fatal("the profile actions menu did not open")
	}
	for _, item := range menu {
		if item == "Enable" || item == "Disable" {
			t.Fatalf("the menu still uses the storage wording: %q", menu)
		}
	}
}

// errString 是一个带固定文本的错误。
type errString string

func (e errString) Error() string { return string(e) }

// TestDNSStatusCardCoversEveryState 逐个状态过一遍：界面不能把任何一个
// 状态显示成“一正常”，也不能把具体状态吞掉。
func TestDNSStatusCardCoversEveryState(t *testing.T) {
	cases := []struct {
		name       string
		verdict    dnsstatus.Verdict
		wantTexts  []string
		wantAbsent []string
	}{
		{
			name:      "off",
			verdict:   dnsstatus.Verdict{State: dnsstatus.StateOff, Title: "DNS mode is off", Detail: "The system uses your own DNS settings.", Actions: []dnsstatus.Action{dnsstatus.ActionStart}},
			wantTexts: []string{"DNS mode is off", "Turn On"},
		},
		{
			name:      "running",
			verdict:   dnsstatus.Verdict{State: dnsstatus.StateRunning, Title: "DNS mode is running", Detail: "The domains in your DNS profiles are answered locally.", Actions: []dnsstatus.Action{dnsstatus.ActionStop}},
			wantTexts: []string{"DNS mode is running", "Turn Off"},
		},
		{
			name:      "mismatch",
			verdict:   dnsstatus.Verdict{State: dnsstatus.StateMismatch, Title: "The system DNS no longer points at this app", Detail: "The system DNS was changed outside this app.", Actions: []dnsstatus.Action{dnsstatus.ActionRestore, dnsstatus.ActionStart}},
			wantTexts: []string{"DNS mode needs attention", "The system DNS no longer points at this app", "Restore System DNS"},
		},
		{
			name:      "proxy gone",
			verdict:   dnsstatus.Verdict{State: dnsstatus.StateProxyGone, Title: "The DNS proxy is no longer running", Detail: "The rules are not being applied any more.", Actions: []dnsstatus.Action{dnsstatus.ActionRestore, dnsstatus.ActionStart}},
			wantTexts: []string{"DNS mode needs attention", "The DNS proxy is no longer running"},
		},
		{
			name:      "manual recovery",
			verdict:   dnsstatus.Verdict{State: dnsstatus.StateNeedsManualRecovery, Title: "System DNS may still point to 127.0.0.1", Detail: "Check your network settings.", Actions: []dnsstatus.Action{dnsstatus.ActionRestore}},
			wantTexts: []string{"DNS mode needs attention", "System DNS may still point to 127.0.0.1"},
		},
		{
			name:      "leftover",
			verdict:   dnsstatus.Verdict{State: dnsstatus.StateLeftover, Title: "A previous session left the system DNS changed", Detail: "Restore it to get the usual network behaviour back.", Actions: []dnsstatus.Action{dnsstatus.ActionRestore}},
			wantTexts: []string{"DNS mode needs attention", "A previous session left the system DNS changed"},
		},
		{
			name:      "no upstream",
			verdict:   dnsstatus.Verdict{State: dnsstatus.StateNoUpstream, Title: "No upstream DNS is available", Detail: "The domains in your DNS profiles still resolve.", Actions: []dnsstatus.Action{dnsstatus.ActionStop, dnsstatus.ActionRestore}},
			wantTexts: []string{"DNS mode needs attention", "No upstream DNS is available"},
			// 没有上游时不能说“运行中”：规则之外的域名全都不通。
			wantAbsent: []string{"DNS mode is running"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			runtime := newFakeDNSRuntime()
			harness := newDNSWorkbenchWithRuntime(runtime)
			harness.model.Verdict = testCase.verdict
			tester := ui.NewTester(harness.model.View, 1120, 760)
			tester.Frame()
			for _, want := range testCase.wantTexts {
				if !tester.HasText(want) {
					t.Fatalf("text %q missing: %q", want, tester.Texts())
				}
			}
			for _, unwanted := range testCase.wantAbsent {
				if tester.HasText(unwanted) {
					t.Fatalf("text %q should not be shown: %q", unwanted, tester.Texts())
				}
			}
		})
	}
}

// TestDNSStatusCardKeepsRunningStateWithEncryptedWarning 加密 DNS 时仍然
// 是“运行中”，警告单独一行：不能误报成不健康，也不能丢掉运行状态。
func TestDNSStatusCardKeepsRunningStateWithEncryptedWarning(t *testing.T) {
	runtime := newFakeDNSRuntime()
	harness := newDNSWorkbenchWithRuntime(runtime)
	harness.model.Verdict = dnsstatus.Verdict{
		State:   dnsstatus.StateRunning,
		Title:   "DNS mode is running",
		Detail:  "The domains in your DNS profiles are answered locally.",
		Warning: true,
	}
	harness.model.Status = dnsruntime.Status{
		Encrypted: dnslifecycle.EncryptedDNSState{Enabled: true},
	}
	tester := ui.NewTester(harness.model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("DNS mode is running") {
		t.Fatalf("the running state is lost: %q", tester.Texts())
	}
	if !tester.HasText("encrypted DNS") {
		t.Fatalf("the encrypted DNS warning is missing: %q", tester.Texts())
	}
	if tester.HasText("DNS mode needs attention") {
		t.Fatalf("the encrypted DNS warning was reported as a failure: %q", tester.Texts())
	}
}
