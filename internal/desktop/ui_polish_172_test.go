package desktop

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/adblocksvc"
	"github.com/igevin/mHost-go/internal/app/alphaboot"
	"github.com/igevin/mHost-go/internal/app/demo"
	"github.com/igevin/mHost-go/internal/app/dnssvc"
	"github.com/igevin/mHost-go/internal/storage"
)

// TestSidebarsUseScrollContainers 源码护栏与渲染测试（#172）：
// Hosts 与 DNS 侧栏的 Profile 列表必须放进 ui.Scroll，顶部按钮/搜索栏
// 与底部状态说明留在滚动容器外，且大量 Profile 不被截断。
func TestSidebarsUseScrollContainers(t *testing.T) {
	cases := []struct {
		name      string
		file      string
		signature string
		headerTok string
		footerTok string
	}{
		{
			name:      "hosts sidebar",
			file:      "hosts_workbench_view.go",
			signature: "func (m *HostsWorkbenchModel) profileSidebar(",
			headerTok: `"PROFILES"`,
			footerTok: "m.activeStatusText()",
		},
		{
			name:      "dns sidebar",
			file:      "dns_workbench_view.go",
			signature: "func (m *DNSWorkbenchModel) profileSidebar(",
			headerTok: `"DNS PROFILES"`,
			footerTok: "Profiles are stored in the data directory",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := sourceFuncBody(t, tc.file, tc.signature)
			scroll := strings.Index(body, "ui.Scroll(")
			header := strings.Index(body, tc.headerTok)
			footer := strings.Index(body, tc.footerTok)
			if scroll < 0 {
				t.Fatalf("%s must wrap the profile list in ui.Scroll", tc.name)
			}
			if header < 0 || header > scroll {
				t.Fatalf("%s header must stay before ui.Scroll: header=%d scroll=%d", tc.name, header, scroll)
			}
			if footer < 0 || footer < scroll {
				t.Fatalf("%s footer must stay after ui.Scroll: footer=%d scroll=%d", tc.name, footer, scroll)
			}
			if strings.Contains(body, "BorderWidth(0, 0, 1, 0)") {
				t.Fatalf("%s should not draw a stray bottom border inside ui.Split", tc.name)
			}
		})
	}
}

func TestSidebarsRenderManyProfilesWithoutTruncation(t *testing.T) {
	const count = 35

	t.Run("hosts", func(t *testing.T) {
		model := newTestHostsWorkbench(demo.NewHostsService())
		profiles := make([]app.HostsProfile, 0, count)
		for i := 0; i < count; i++ {
			id := fmt.Sprintf("p-%02d", i)
			profiles = append(profiles, app.HostsProfile{ID: id, Name: fmt.Sprintf("env-%02d", i)})
			model.drafts[id] = &hostsDraft{content: "127.0.0.1 a.local\n", savedContent: "127.0.0.1 a.local\n"}
		}
		model.Profiles = profiles
		model.SelectedID = profiles[0].ID

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		for _, want := range []string{"env-00", "env-34", "No profile is in use"} {
			if !tester.HasText(want) {
				t.Fatalf("hosts sidebar missing %q: %q", want, tester.Texts())
			}
		}
	})

	t.Run("dns", func(t *testing.T) {
		svc := dnssvc.New(t.TempDir(), storage.NewOSVolume())
		model := NewDNSWorkbenchModel(svc)
		model.Async = func(fn func()) { fn() }
		model.Dispatch = func(fn func()) { fn() }
		profiles := make([]app.DNSProfile, 0, count)
		for i := 0; i < count; i++ {
			id := fmt.Sprintf("d-%02d", i)
			profiles = append(profiles, app.DNSProfile{ID: id, Name: fmt.Sprintf("dns-env-%02d", i)})
			model.drafts[id] = &dnsDraft{content: "127.0.0.1 a.local\n", savedContent: "127.0.0.1 a.local\n"}
		}
		model.Profiles = profiles
		model.SelectedID = profiles[0].ID

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		for _, want := range []string{"dns-env-00", "dns-env-34"} {
			if !tester.HasText(want) {
				t.Fatalf("dns sidebar missing %q: %q", want, tester.Texts())
			}
		}
	})
}

// TestSelectedModeAndDataNavSeparation 验证 Data 页不再归属 Hosts 模式，
// 进入 Data 页时不显示 Hosts 的二级导航（#172）。
func TestSelectedModeAndDataNavSeparation(t *testing.T) {
	cases := []struct {
		name string
		nav  int
		want int
	}{
		{name: "hosts", nav: navHosts, want: navHosts},
		{name: "history belongs to hosts", nav: navHistory, want: navHosts},
		{name: "system hosts belongs to hosts", nav: navSystemHosts, want: navHosts},
		{name: "dns", nav: navDNS, want: navDNS},
		{name: "adblock belongs to dns", nav: navAdBlock, want: navDNS},
		{name: "data is app-level", nav: navData, want: navData},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model := newNavShell(t)
			model.SelectedNav = tc.nav
			if got := model.selectedMode(); got != tc.want {
				t.Fatalf("selectedMode() for nav %d = %d, want %d", tc.nav, got, tc.want)
			}
		})
	}

	model := newNavShell(t)
	model.SelectedNav = navData
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Data") {
		t.Fatalf("Data page not rendered: %q", tester.Texts())
	}
	for _, forbidden := range []string{"History", "System Hosts", "Ad Blocking"} {
		if tester.HasText(forbidden) {
			t.Fatalf("Data page must not render mode secondary entry %q: %q", forbidden, tester.Texts())
		}
	}
}

// TestDNSSaveTooltipAndUnsavedHint 验证 DNS Save 按钮提示与启用状态一致（#172）。
func TestDNSSaveTooltipAndUnsavedHint(t *testing.T) {
	cases := []struct {
		name           string
		enabled        bool
		wantTipContain string
		forbidTip      string
		wantHint       string
	}{
		{
			name:           "enabled profile reloads immediately",
			enabled:        true,
			wantTipContain: "reload",
			forbidTip:      "without changing what is running",
			wantHint:       "Unsaved changes · save them to put them in effect",
		},
		{
			name:           "disabled profile saves without affecting running rules",
			enabled:        false,
			wantTipContain: "not in use",
			forbidTip:      "reload",
			wantHint:       "Unsaved changes · save to keep your edits",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tip := dnsSaveTooltip(tc.enabled)
			if !strings.Contains(strings.ToLower(tip), tc.wantTipContain) {
				t.Fatalf("dnsSaveTooltip(%v) = %q, want substring %q", tc.enabled, tip, tc.wantTipContain)
			}
			if strings.Contains(strings.ToLower(tip), tc.forbidTip) {
				t.Fatalf("dnsSaveTooltip(%v) = %q, must not contain %q", tc.enabled, tip, tc.forbidTip)
			}
			hint := dnsUnsavedHint(tc.enabled)
			if !strings.Contains(hint, tc.wantHint) {
				t.Fatalf("dnsUnsavedHint(%v) = %q, want substring %q", tc.enabled, hint, tc.wantHint)
			}
		})
	}
}

// TestAlphaBusyCoversAllSubsystems 顶栏忙碌提示覆盖 Hosts / DNS / AdBlock /
// History 恢复（#172）。
func TestAlphaBusyCoversAllSubsystems(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*AlphaModel)
		want  bool
	}{
		{name: "idle", setup: func(*AlphaModel) {}, want: false},
		{name: "hosts busy", setup: func(m *AlphaModel) { m.Hosts.Phase = HostsPhaseApplying }, want: true},
		{name: "dns busy", setup: func(m *AlphaModel) { m.DNS.Phase = DNSPhaseOperating }, want: true},
		{name: "adblock busy", setup: func(m *AlphaModel) { m.AdBlock.BusyLabel = "Refreshing…" }, want: true},
		{name: "history restoring", setup: func(m *AlphaModel) { m.restoring = true }, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adSvc, err := adblocksvc.New(t.TempDir())
			if err != nil {
				t.Fatalf("adblocksvc: %v", err)
			}
			t.Cleanup(adSvc.Close)
			svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
			model := NewAlphaModel(&alphaboot.Result{
				Service: svc,
				DNS:     dnssvc.New(t.TempDir(), storage.NewOSVolume()),
				AdBlock: adSvc,
			}, nil)
			model.Async = func(fn func()) { fn() }
			model.Dispatch = func(fn func()) { fn() }
			tc.setup(model)
			if got := model.busy(); got != tc.want {
				t.Fatalf("busy() = %v, want %v", got, tc.want)
			}
			tester := ui.NewTester(model.View, 1120, 760)
			tester.Frame()
			if got := tester.HasText("working…"); got != tc.want {
				t.Fatalf("topNav shows working… = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestHistoryErrorsSurfaceThroughShellNotifications History 页的恢复失败、
// 列表读取失败与恢复成功提示走壳层统一通知槽（#172）。
func TestHistoryErrorsSurfaceThroughShellNotifications(t *testing.T) {
	model := newNavShell(t)
	model.SelectedNav = navHistory
	model.historyLoaded = true
	model.restoreProblem = &app.UIError{
		Kind:    app.ErrorWrite,
		Message: "permission denied",
		Detail:  "osascript returned 1",
	}
	model.historyErr = errors.New("disk read failed")
	model.restoreInfo = "Restored backup from 2026-12-01 10:00 · dev"

	items := model.shellNotifications()
	var sawRestoreErr, sawHistoryErr, sawRestoreInfo bool
	for _, item := range items {
		if item.Scope != "History" {
			continue
		}
		switch item.ID {
		case "history.restore_problem":
			sawRestoreErr = true
			if item.Severity != SeverityError {
				t.Fatalf("restore problem severity = %v, want error", item.Severity)
			}
		case "history.load_error":
			sawHistoryErr = true
			if item.Severity != SeverityError || !item.Retryable || item.Retry == nil {
				t.Fatalf("history load error notification invalid: %+v", item)
			}
		case "history.restore_info":
			sawRestoreInfo = true
			if item.Severity != SeverityNotice {
				t.Fatalf("restore info severity = %v, want notice", item.Severity)
			}
		}
	}
	if !sawRestoreErr || !sawHistoryErr || !sawRestoreInfo {
		t.Fatalf("missing history notifications: restoreErr=%v historyErr=%v restoreInfo=%v (items=%+v)",
			sawRestoreErr, sawHistoryErr, sawRestoreInfo, items)
	}

	// 切到 Hosts 页后，History 专属通知不跟着跑。
	model.SelectedNav = navHosts
	for _, item := range model.shellNotifications() {
		if item.Scope == "History" {
			t.Fatalf("History notification leaked to Hosts page: %+v", item)
		}
	}

	// 切回 History 页渲染，错误通过统一通知槽的 Error 标签展示，行间有视觉分隔。
	model.SelectedNav = navHistory
	model.history = []app.ApplyBackupRef{{
		ID: "b1", ProfileName: "dev", CreatedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Result: app.BackupResultApplied, Available: true,
	}}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Error") || !tester.HasText("History") || !tester.HasText("permission denied") {
		t.Fatalf("history error notification not rendered in shell slot: %q", tester.Texts())
	}

	rowBody := sourceFuncBody(t, "alpha_shell.go", "func (m *AlphaModel) historyRow(")
	if !strings.Contains(rowBody, "BorderWidth(") {
		t.Fatal("historyRow should render a subtle row divider for readability")
	}
}
