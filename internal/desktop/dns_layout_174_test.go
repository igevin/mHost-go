package desktop

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/app/adblocksvc"
	"github.com/igevin/mHost-go/internal/dnsruntime"
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

func rowsOverlapVertically(a, b ui.Rect) bool {
	return a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

// TestDNSStatusCardPutsPrimaryActionOnHeroRow 验证 DNS 状态卡的主操作按钮
// （Turn On / Turn Off / Restore System DNS）位于 Hero 行右侧，与标题同一行（#174）。
func TestDNSStatusCardPutsPrimaryActionOnHeroRow(t *testing.T) {
	cases := []struct {
		name       string
		verdict    dnsstatus.Verdict
		title      string
		actionText string
	}{
		{
			name:       "off shows Turn On on hero row",
			verdict:    dnsstatus.Verdict{State: dnsstatus.StateOff, Title: "DNS mode is off", Actions: []dnsstatus.Action{dnsstatus.ActionStart}},
			title:      "DNS mode is off",
			actionText: "Turn On",
		},
		{
			name:       "running shows Turn Off on hero row",
			verdict:    dnsstatus.Verdict{State: dnsstatus.StateRunning, Title: "DNS mode is running", Actions: []dnsstatus.Action{dnsstatus.ActionStop}},
			title:      "DNS mode is running",
			actionText: "Turn Off",
		},
		{
			name:       "attention shows Restore System DNS on hero row",
			verdict:    dnsstatus.Verdict{State: dnsstatus.StateLeftover, Title: "System DNS still points at this app", Actions: []dnsstatus.Action{dnsstatus.ActionRestore}},
			title:      "DNS mode needs attention",
			actionText: "Restore System DNS",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runtime := newFakeDNSRuntime()
			harness := newDNSWorkbenchWithRuntime(runtime)
			harness.model.Verdict = tc.verdict

			tester := ui.NewTester(harness.model.View, 1120, 760)
			tester.Frame()
			titleRect, ok := tester.Find(tc.title)
			if !ok {
				t.Fatalf("status title %q missing: %q", tc.title, tester.Texts())
			}
			actionRect, ok := tester.Find(tc.actionText)
			if !ok {
				t.Fatalf("action button %q missing: %q", tc.actionText, tester.Texts())
			}
			if !rowsOverlapVertically(titleRect, actionRect) {
				t.Fatalf("action %q (%+v) must sit on the hero row with title %q (%+v)",
					tc.actionText, actionRect, tc.title, titleRect)
			}
		})
	}
}

// TestDNSPublicFallbackIsCollapsedByDefaultAndReachable 验证低频 Public DNS
// 兜底复选框默认收纳在可折叠区域中，展开后可切换；上游异常时自动可见（#174）。
func TestDNSPublicFallbackIsCollapsedByDefaultAndReachable(t *testing.T) {
	runtime := newFakeDNSRuntime()
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model
	model.RefreshStatus()
	harness.waitFor(func() bool { return model.Verdict.State == dnsstatus.StateOff })

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if tester.HasText("Use public DNS when no other DNS server is found") {
		t.Fatalf("public fallback checkbox should be collapsed by default: %q", tester.Texts())
	}
	if err := tester.Click("Upstream options"); err != nil {
		t.Fatalf("expand Upstream options: %v (texts=%q)", err, tester.Texts())
	}
	tester.Frame()
	if !tester.HasText("Use public DNS when no other DNS server is found") {
		t.Fatalf("public fallback checkbox missing after expanding Upstream options: %q", tester.Texts())
	}

	// 仅 UpstreamNote（沿用旧上游提醒）不应把兜底强行展开。
	model.upstreamOptionsOpen = false
	model.Status = dnsruntime.Status{
		Running:      true,
		ProxyAlive:   true,
		UpstreamNote: "Could not refresh the upstream DNS; keeping the previous one.",
	}
	tester.Frame()
	if tester.HasText("Use public DNS when no other DNS server is found") {
		t.Fatalf("UpstreamNote alone should not force-expand public fallback: %q", tester.Texts())
	}

	// 开启公共兜底后即使收起折叠区，标题也应回显状态。
	model.publicFallback = true
	tester.Frame()
	if !tester.HasText("Upstream options · Public fallback on") {
		t.Fatalf("collapsed header must reflect enabled public fallback: %q", tester.Texts())
	}
	model.publicFallback = false

	// 上游不可达时，无需手动展开即可直接看到兜底选项。
	model.upstreamOptionsOpen = false
	model.Status = dnsruntime.Status{
		Running:             true,
		ProxyAlive:          true,
		UpstreamUnreachable: []string{"10.0.0.1"},
		UpstreamError:       "No reachable upstream DNS server.",
	}
	tester.Frame()
	if !tester.HasText("Use public DNS when no other DNS server is found") {
		t.Fatalf("public fallback should auto-surface when upstream is unreachable: %q", tester.Texts())
	}
}

// TestDNSAdBlockStripIsSingleRowCompact 验证 DNS 页上的 Ad Blocking 入口
// 收敛为单行紧凑状态条（#174）。
func TestDNSAdBlockStripIsSingleRowCompact(t *testing.T) {
	runtime := newFakeDNSRuntime()
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model

	adSvc, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("adblocksvc: %v", err)
	}
	t.Cleanup(adSvc.Close)
	adModel := NewAdBlockModel(adSvc)
	adModel.Async = func(fn func()) { fn() }
	adModel.Dispatch = func(fn func()) { fn() }
	model.AdBlock = adModel
	opened := false
	model.OnOpenAdBlocking = func() { opened = true }

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	titleRect, ok := tester.Find("Ad Blocking")
	if !ok {
		t.Fatalf("Ad Blocking label missing: %q", tester.Texts())
	}
	statusRect, ok := tester.Find(adModel.StatusLine())
	if !ok {
		t.Fatalf("Ad Blocking status %q missing: %q", adModel.StatusLine(), tester.Texts())
	}
	btnRect, ok := tester.Find("Manage Ad Blocking")
	if !ok {
		t.Fatalf("Manage Ad Blocking button missing: %q", tester.Texts())
	}
	if !rowsOverlapVertically(titleRect, statusRect) || !rowsOverlapVertically(titleRect, btnRect) {
		t.Fatalf("Ad Blocking strip should be single-row: title=%+v status=%+v button=%+v",
			titleRect, statusRect, btnRect)
	}
	if err := tester.Click("Manage Ad Blocking"); err != nil {
		t.Fatalf("click Manage Ad Blocking: %v", err)
	}
	if !opened {
		t.Fatal("Manage Ad Blocking click did not invoke OnOpenAdBlocking")
	}
}

// TestDNSProfileUseToggleLivesInHeader 验证 DNS Profile 启停开关外置到主
// 工作面标题栏，可直接点击切换，不再藏在 Profile actions 菜单中（#174）。
func TestDNSProfileUseToggleLivesInHeader(t *testing.T) {
	model, svc := newParityDNSWorkbench(t)
	seedDNSProfile(t, svc, "Office", "10.0.0.1 api.office\n")
	model.Load()

	initial := model.selectedProfile().Enabled
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()

	// 主工作面直接展示「Use this profile」开关，点击一次即可切换。
	if err := tester.Click("Use this profile"); err != nil {
		t.Fatalf("click header Use this profile toggle: %v (texts=%q)", err, tester.Texts())
	}
	tester.Frame()
	if model.selectedProfile().Enabled == initial {
		t.Fatalf("profile Enabled stayed %v after clicking header toggle", initial)
	}

	// 再点一次切回来。
	if err := tester.Click("Use this profile"); err != nil {
		t.Fatalf("click header Use this profile toggle second time: %v", err)
	}
	tester.Frame()
	if model.selectedProfile().Enabled != initial {
		t.Fatalf("profile Enabled = %v, want %v after toggling back", model.selectedProfile().Enabled, initial)
	}

	// Profile actions 菜单里不再重复放启停项，也绝不出现 Enable/Disable。
	if err := tester.Click("Profile actions"); err != nil {
		t.Fatalf("open Profile actions menu: %v", err)
	}
	for _, item := range tester.Menu() {
		if item == "Use this profile" || item == "Stop using this profile" || item == "Enable" || item == "Disable" {
			t.Fatalf("Profile actions menu should not duplicate toggle or use storage wording: %q", tester.Menu())
		}
	}
}
