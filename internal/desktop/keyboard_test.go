package desktop

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/demo"
)

// 键盘效率（#95）：Cmd+S 保存、Cmd+Return 应用、Profile 列表方向键导航。

// TestKeyboardSaveSavesTheDraft Cmd+S 保存草稿。
func TestKeyboardSaveSavesTheDraft(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "dev")
	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 typed.dev.local\n")
	model.SyncFromEditor()
	if !model.Modified() {
		t.Fatal("the draft should be modified")
	}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	// 先点一下侧栏：快捷键绑在焦点子树上，没有焦点就没人接键。
	if err := tester.Click("冲突样本"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	tester.Key(ui.Cmd, ui.KeyS)
	tester.Frame()
	if model.Modified() {
		t.Fatal("Cmd+S did not save the draft")
	}
	if model.Problem != nil {
		t.Fatalf("save problem = %+v", model.Problem)
	}
}

// TestKeyboardApplyStartsTheApplyFlow Cmd+Return 走应用流程。
func TestKeyboardApplyStartsTheApplyFlow(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "dev")
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if err := tester.Click("冲突样本"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	tester.Key(ui.Cmd, ui.KeyEnter)
	tester.Frame()
	// 纯新增走确认框，有修改走预览：两者都说明流程已经启动。
	if model.Staged == nil && model.pendingQuickApply == nil {
		t.Fatal("Cmd+Return did not start the apply flow")
	}
}

// TestKeyboardFindStillWorks 编辑器自己的快捷键不能被抢走：Cmd+F 仍然
// 打开查找条。
func TestKeyboardFindStillWorks(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "dev")
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	// 点一下编辑器，让它拿到焦点。
	if err := tester.Click("Hosts rules"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	tester.Key(ui.Cmd, ui.KeyF)
	tester.Frame()
	if model.findBar == nil {
		t.Fatal("Cmd+F did not open the find bar")
	}
}

// TestArrowKeysMoveTheProfileSelection 侧栏有焦点时方向键切换选中的
// Profile。
func TestArrowKeysMoveTheProfileSelection(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "dev")
	first := model.SelectedID
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	// 点一行，让侧栏拿到焦点。
	if err := tester.Click("冲突样本"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if model.SelectedID == first {
		t.Fatal("the click did not select the profile")
	}
	selected := model.SelectedID
	tester.Key(0, ui.KeyUp)
	tester.Frame()
	if model.SelectedID == selected {
		t.Fatalf("the up arrow did not move the selection (still %q)", selected)
	}
	up := model.SelectedID
	tester.Key(0, ui.KeyDown)
	tester.Frame()
	if model.SelectedID != selected {
		t.Fatalf("the down arrow did not move the selection back (now %q, want %q)", model.SelectedID, selected)
	}
	if up == "" {
		t.Fatal("the up arrow did not select anything")
	}
}

// TestSelectProfileByOffsetStopsAtTheEnds 方向键到头就停住，不循环。
func TestSelectProfileByOffsetStopsAtTheEnds(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "dev")
	first := model.SelectedID
	model.selectProfileByOffset(-1)
	if model.SelectedID != first {
		t.Fatalf("the selection moved above the first profile: %q", model.SelectedID)
	}
	model.selectProfileByOffset(1000)
	last := model.SelectedID
	model.selectProfileByOffset(1)
	if model.SelectedID != last {
		t.Fatalf("the selection moved past the last profile: %q", model.SelectedID)
	}
}

// TestCrossModeOverlapAppearsOnDemand 有重叠才出现提示入口，点开才解释；
// 没有重叠时界面上什么都没有。
func TestCrossModeOverlapAppearsOnDemand(t *testing.T) {
	model := newNotificationShell(t)
	// Hosts 侧：生效的 Profile 管着 api.example.com。
	model.Hosts.Applied = app.AppliedState{ProfileID: "dev", ProfileName: "dev"}
	model.Hosts.drafts["dev"] = &hostsDraft{content: "10.0.0.1 api.example.com\n", savedContent: "10.0.0.1 api.example.com\n"}

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if tester.HasText("Overlapping rules") {
		t.Fatalf("the overlap entry shows without any overlap: %q", tester.Texts())
	}

	// DNS 侧：启用的 Profile 用后缀写法盖住同一个域名。
	model.DNS.Profiles = []app.DNSProfile{{ID: "dns-1", Name: "Office", Enabled: true, RuleCount: 1}}
	model.DNS.drafts["dns-1"] = &dnsDraft{content: "10.0.0.2 .example.com\n", savedContent: "10.0.0.2 .example.com\n"}
	tester.Frame()
	if !tester.HasText("Overlapping rules") {
		t.Fatalf("the overlap entry is missing: %q", tester.Texts())
	}
	if err := tester.Click("Overlapping rules"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if !tester.HasText("The Hosts rule wins") {
		t.Fatalf("the explanation does not say which one wins: %q", tester.Texts())
	}
	if tester.HasText("conflict") {
		t.Fatalf("the explanation calls the overlap a conflict: %q", tester.Texts())
	}
}

// TestDataPageHasShowInFinder 数据目录能在 Finder 里打开。
func TestDataPageHasShowInFinder(t *testing.T) {
	model := newNotificationShell(t)
	model.Boot.DataDir = t.TempDir()
	model.SelectedNav = navData
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Show in Finder") {
		t.Fatalf("the reveal entry is missing: %q", tester.Texts())
	}
}
