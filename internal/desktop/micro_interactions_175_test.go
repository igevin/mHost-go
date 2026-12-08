package desktop

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/adblock"
	"github.com/igevin/mHost-go/internal/app/adblocksvc"
	"github.com/igevin/mHost-go/internal/app/alphaboot"
	"github.com/igevin/mHost-go/internal/app/demo"
)

// TestDialogsDoNotShowValidationErrorBeforeTouched 表单弹窗打开时未输入不提前
// 标红；编辑清空或尝试提交后才展示校验错误（#175）。
func TestDialogsDoNotShowValidationErrorBeforeTouched(t *testing.T) {
	t.Run("dns create dialog", func(t *testing.T) {
		model, _ := newParityDNSWorkbench(t)
		model.RequestCreateProfile()

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		if tester.HasText("Name is required") {
			t.Fatalf("DNS create dialog showed validation error before user interaction: %q", tester.Texts())
		}
		// 直接按回车尝试提交空名称后才展示校验错误。
		tester.Key(0, ui.KeyEnter)
		tester.Frame()
		if !tester.HasText("Name is required") {
			t.Fatalf("DNS create dialog missing validation error after submitting empty name: %q", tester.Texts())
		}
	})

	t.Run("adblock add source dialog", func(t *testing.T) {
		svc, err := adblocksvc.New(t.TempDir())
		if err != nil {
			t.Fatalf("adblocksvc: %v", err)
		}
		t.Cleanup(svc.Close)
		model := NewAdBlockModel(svc)
		model.Async = func(fn func()) { fn() }
		model.Dispatch = func(fn func()) { fn() }
		model.OpenAddSource()

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		for _, premature := range []string{"Name is required", "Paste the address of the list"} {
			if tester.HasText(premature) {
				t.Fatalf("Add Source dialog showed premature error %q: %q", premature, tester.Texts())
			}
		}
		tester.Key(0, ui.KeyEnter)
		tester.Frame()
		if !tester.HasText("Name is required") {
			t.Fatalf("Add Source dialog missing Name validation error after submit: %q", tester.Texts())
		}
		if tester.HasText("Paste the address of the list") {
			t.Fatalf("submitting Name field must not prematurely mark untouched URL field as error: %q", tester.Texts())
		}
	})

	t.Run("hosts create dialog", func(t *testing.T) {
		svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
		model := newTestHostsWorkbench(svc)
		model.Admin = svc
		model.Load()
		model.RequestCreateProfile()
		model.createName = ""

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		if tester.HasText("Name is required") {
			t.Fatalf("Hosts create dialog showed premature error: %q", tester.Texts())
		}
		tester.Key(0, ui.KeyEnter)
		tester.Frame()
		if !tester.HasText("Name is required") {
			t.Fatalf("Hosts create dialog missing error after submit: %q", tester.Texts())
		}
	})
}

// TestAdBlockWhitelistEnterSubmitAndRemoveSourceConfirmation 白名单支持回车
// 添加且空输入禁用 Add；删除广告来源前弹出二次确认对话框（#175）。
func TestAdBlockWhitelistEnterSubmitAndRemoveSourceConfirmation(t *testing.T) {
	svc, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("adblocksvc: %v", err)
	}
	t.Cleanup(svc.Close)
	source, err := svc.AddSource(adblocksvc.SourceInput{
		Name: "EasyList", URL: "https://example.com/list.txt",
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	})
	if err != nil {
		t.Fatalf("add source: %v", err)
	}

	model := NewAdBlockModel(svc)
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()

	// 空输入时点击 Add 按钮不应触发报错（按钮应禁用）。
	_ = tester.Click("Add")
	tester.Frame()
	if model.Problem != nil {
		t.Fatalf("clicking Add with empty whitelist input produced error: %+v", model.Problem)
	}

	// 在白名单输入框输入域名并按回车提交（输入框位于 Add 按钮左侧）。
	addRect, ok := tester.Find("Add")
	if !ok {
		t.Fatalf("whitelist Add button missing: %q", tester.Texts())
	}
	tester.ClickAt(addRect.X-80, addRect.Y+addRect.H/2)
	tester.Frame()
	tester.Type("allowed.example.com")
	tester.Key(0, ui.KeyEnter)
	tester.Frame()
	if len(model.State.Whitelist) != 1 || model.State.Whitelist[0] != "allowed.example.com" {
		t.Fatalf("whitelist after Enter = %v, want [allowed.example.com]", model.State.Whitelist)
	}

	// 删除广告来源前先弹二次确认框。
	if err := tester.Click("Source actions"); err != nil {
		t.Fatalf("open Source actions: %v", err)
	}
	if err := tester.ChooseMenuItem("Remove"); err != nil {
		t.Fatalf("choose Remove: %v", err)
	}
	tester.Frame()
	if model.PendingRemoveSource != source.ID {
		t.Fatalf("PendingRemoveSource = %q, want %q", model.PendingRemoveSource, source.ID)
	}
	if !tester.HasText("Remove source") {
		t.Fatalf("remove confirmation dialog missing: %q", tester.Texts())
	}

	// 点 Cancel 保留来源。
	if err := tester.Click("Cancel"); err != nil {
		t.Fatalf("click Cancel: %v", err)
	}
	tester.Frame()
	if len(model.State.Sources) != 1 {
		t.Fatalf("source was removed after Cancel: %+v", model.State.Sources)
	}

	// 再次点 Remove 并确认删除。
	model.RequestRemoveSource(source.ID)
	tester.Frame()
	if err := tester.Click("Remove Source"); err != nil {
		t.Fatalf("confirm Remove Source: %v", err)
	}
	tester.Frame()
	if len(model.State.Sources) != 0 {
		t.Fatalf("source still present after confirming Remove: %+v", model.State.Sources)
	}
}

// TestHostsReceiptCanBeDismissed Hosts Apply 回执卡片提供 Dismiss 按钮（#175）。
func TestHostsReceiptCanBeDismissed(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "dev")
	model.PreviewApply()
	model.Apply()
	if model.Receipt == nil {
		t.Fatal("receipt missing after apply")
	}

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Dismiss") {
		t.Fatalf("receipt card missing Dismiss button: %q", tester.Texts())
	}
	if err := tester.Click("Dismiss"); err != nil {
		t.Fatalf("click receipt Dismiss: %v", err)
	}
	tester.Frame()
	if model.Receipt != nil {
		t.Fatal("receipt was not cleared after Dismiss")
	}
	if tester.HasText("Undo This Apply") {
		t.Fatalf("receipt card still rendered after Dismiss: %q", tester.Texts())
	}
}

// TestCopyButtonsShowCopiedFeedbackAndReset 点击复制按钮后立刻显示 Copied
// 反馈，并在短暂延迟后自动恢复（#175）。
func TestCopyButtonsShowCopiedFeedbackAndReset(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newSyncAlphaModel(t, svc)
	model.Boot = &alphaboot.Result{Service: svc, DataDir: "/tmp/mhost-data", HostsPath: "/tmp/mhost-hosts"}
	model.copyFeedbackTTL = 40 * time.Millisecond
	model.SelectedNav = navData
	t.Cleanup(func() { _ = model.Close() })
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()

	// 先消费掉 LoadBackupCount 的 dispatch，再监听复制反馈复位。
	done := make(chan struct{}, 1)
	model.Dispatch = func(fn func()) {
		fn()
		if model.copyButtonLabel("data.Data directory", "Copy") == "Copy" {
			select {
			case done <- struct{}{}:
			default:
			}
		}
	}

	if err := tester.Click("Copy"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	tester.Frame()
	if !tester.HasText("Copied") {
		t.Fatalf("Copy button did not show Copied feedback: %q", tester.Texts())
	}

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("copied feedback did not reset")
	}
	tester.Frame()
	if tester.HasText("Copied") {
		t.Fatalf("Copied feedback stayed stuck after TTL: %q", tester.Texts())
	}
}

// TestShellNavigationShortcuts 验证壳层全局导航快捷键 Cmd+1 / Cmd+2 / Cmd+,
// 以及弹层打开时不误切页面（#175）。
func TestShellNavigationShortcuts(t *testing.T) {
	model := newNavShell(t)
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	// 先点一下顶栏确保窗口获得焦点。
	if err := tester.Click("Hosts"); err != nil {
		t.Fatalf("focus window: %v", err)
	}
	tester.Frame()

	cases := []struct {
		name string
		key  ui.Key
		want int
	}{
		{name: "Cmd+2 switches to DNS", key: ui.Key2, want: navDNS},
		{name: "Cmd+, switches to Data", key: ui.KeyComma, want: navData},
		{name: "Cmd+1 switches to Hosts", key: ui.Key1, want: navHosts},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tester.Key(ui.Cmd, tc.key)
			tester.Frame()
			if model.SelectedNav != tc.want {
				t.Fatalf("SelectedNav = %d, want %d", model.SelectedNav, tc.want)
			}
		})
	}

	// 弹层打开时快捷键不应切走底层页面。
	model.SelectedNav = navHosts
	model.aboutOpen = true
	tester.Frame()
	tester.Key(ui.Cmd, ui.Key2)
	tester.Frame()
	if model.SelectedNav != navHosts {
		t.Fatalf("shortcut switched nav while modal was open: got %d, want %d", model.SelectedNav, navHosts)
	}
}
