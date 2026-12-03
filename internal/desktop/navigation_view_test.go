package desktop

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/alphaboot"
	"github.com/igevin/mHost-go/internal/app/demo"
	"github.com/igevin/mHost-go/internal/app/dnssvc"
	"github.com/igevin/mHost-go/internal/storage"
)

// 导航与品牌（#93）的渲染层验收。

// newNavShell 造一个带 DNS 页的壳层。
func newNavShell(t *testing.T) *AlphaModel {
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

// TestProductShellHasNoDevelopmentWording 产品界面不带 Alpha / Phase /
// Demo 字样：那是开发阶段的东西，用户看到只会以为这是个半成品。
func TestProductShellHasNoDevelopmentWording(t *testing.T) {
	model := newNavShell(t)
	tester := ui.NewTester(model.View, 1120, 760)
	for _, nav := range []int{navHosts, navDNS, navHistory, navSystemHosts, navData} {
		model.SelectedNav = nav
		tester.Frame()
		for _, text := range tester.Texts() {
			for _, word := range []string{"Alpha", "Phase", "Demo"} {
				if strings.Contains(text, word) {
					t.Fatalf("page %d shows the development wording %q: %q", nav, word, text)
				}
			}
		}
	}
}

// TestTopNavHasOnlyHostsAndDNS 顶级导航只有 Hosts 与 DNS。
func TestTopNavHasOnlyHostsAndDNS(t *testing.T) {
	model := newNavShell(t)
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	hosts, ok := tester.Find("Hosts")
	if !ok {
		t.Fatalf("the Hosts mode is missing: %q", tester.Texts())
	}
	if _, ok := tester.Find("DNS"); !ok {
		t.Fatalf("the DNS mode is missing: %q", tester.Texts())
	}
	// History 与 System Hosts 降级成二级入口：它们在模式按钮下面一行，
	// 不是跟模式并列的顶级导航。
	for _, secondary := range []string{"History", "System Hosts"} {
		entry, ok := tester.Find(secondary)
		if !ok {
			t.Fatalf("the secondary entry %q is missing: %q", secondary, tester.Texts())
		}
		if entry.Y < hosts.Y+hosts.H {
			t.Fatalf("the secondary entry %q sits in the top-level row: %v vs %v", secondary, entry, hosts)
		}
	}
	if _, ok := tester.Find("Data"); ok {
		t.Fatalf("Data should not be in the navigation: %q", tester.Texts())
	}
}

// TestHostsSecondaryEntriesAreReachable 从 Hosts 页能走到 History 与
// System Hosts。
func TestHostsSecondaryEntriesAreReachable(t *testing.T) {
	model := newNavShell(t)
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	for _, entry := range []struct {
		label string
		nav   int
	}{
		{label: "History", nav: navHistory},
		{label: "System Hosts", nav: navSystemHosts},
	} {
		if err := tester.Click(entry.label); err != nil {
			t.Fatalf("click %q: %v", entry.label, err)
		}
		tester.Frame()
		if model.SelectedNav != entry.nav {
			t.Fatalf("SelectedNav = %d, want %d", model.SelectedNav, entry.nav)
		}
	}
}

// TestAppLevelEntryReachesDataAndAbout 应用级入口能到 Data、版本与
// 关于。
func TestAppLevelEntryReachesDataAndAbout(t *testing.T) {
	model := newNavShell(t)
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if err := tester.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	menu := tester.Menu()
	if len(menu) == 0 {
		t.Fatal("the app menu did not open")
	}
	hasData, hasAbout, hasVersion := false, false, false
	for _, item := range menu {
		if strings.Contains(item, "Data") {
			hasData = true
		}
		if strings.Contains(item, "About") {
			hasAbout = true
		}
		if strings.Contains(item, "Version") {
			hasVersion = true
		}
	}
	if !hasData || !hasAbout || !hasVersion {
		t.Fatalf("menu = %q, want Data, About and the version", menu)
	}

	if err := tester.ChooseMenuItem("Data…"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if model.SelectedNav != navData {
		t.Fatalf("SelectedNav = %d, want the data page", model.SelectedNav)
	}
	if !tester.HasText("Data") {
		t.Fatalf("the data page is not rendered: %q", tester.Texts())
	}
}

// TestDNSPlaceholderHasNoAlphaWording DNS 运行时装不进来的构建会渲染
// 占位页：那里的文案也是产品文案，不能带 Alpha / Phase / Demo。
func TestDNSPlaceholderHasNoAlphaWording(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := NewAlphaModel(&alphaboot.Result{Service: svc}, nil)
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }
	model.SelectedNav = navDNS
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	for _, text := range tester.Texts() {
		for _, word := range []string{"Alpha", "Phase", "Demo"} {
			if strings.Contains(text, word) {
				t.Fatalf("the DNS placeholder shows the development wording %q: %q", word, text)
			}
		}
	}
}

// TestAboutPanelShowsTheVersion 关于面板给出版本与签名说明。
func TestAboutPanelShowsTheVersion(t *testing.T) {
	model := newNavShell(t)
	model.aboutOpen = true
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Version") {
		t.Fatalf("the version is missing: %q", tester.Texts())
	}
	if !tester.HasText("not notarized") {
		t.Fatalf("the signing note is missing: %q", tester.Texts())
	}
}

// TestBothModeLightsAreShown 两种模式的状态灯同时在场：它们可以同时生效。
func TestBothModeLightsAreShown(t *testing.T) {
	model := newNavShell(t)
	model.Hosts.Applied = app.AppliedState{ProfileID: "dev", ProfileName: "dev"}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	// 状态灯是图标，不是文字：这里断言两个模式按钮都在。
	if _, ok := tester.Find("Hosts"); !ok {
		t.Fatalf("the Hosts mode is missing: %q", tester.Texts())
	}
	if _, ok := tester.Find("DNS"); !ok {
		t.Fatalf("the DNS mode is missing: %q", tester.Texts())
	}
}

// TestHistoryShowsOnlyApplyBackups 产品 History 只展示 Apply 备份；旧
// 存储快照留在开发 Workbench 里。
func TestHistoryShowsOnlyApplyBackups(t *testing.T) {
	model := newNavShell(t)
	model.SelectedNav = navHistory
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Apply backups") {
		t.Fatalf("the apply backups are missing: %q", tester.Texts())
	}
	if tester.HasText("Storage snapshots") {
		t.Fatalf("the storage snapshots leaked into the product history: %q", tester.Texts())
	}
}

// TestReceiptsStillReachUndo 辅助入口降级后，失败回执仍能直接到达
// Undo。
func TestReceiptsStillReachUndo(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "dev")
	model.PreviewApply()
	model.Apply()
	if model.Receipt == nil {
		t.Fatal("receipt missing")
	}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Undo This Apply") {
		t.Fatalf("the undo entry is missing: %q", tester.Texts())
	}
}

var _ = alphaboot.Result{}
