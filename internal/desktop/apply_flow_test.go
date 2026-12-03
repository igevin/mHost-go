package desktop

import (
	"context"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/demo"
)

// Apply 的交互（#94）：纯新增一次确认就够；有修改、删除、冲突或换
// Profile 仍然展示预览；没有实际变化就什么都不做。

// TestPureAdditionNeedsOneConfirmation 纯新增只弹一次确认，确认后直接
// 应用：底层仍然走 PreviewApply + Apply。
func TestPureAdditionNeedsOneConfirmation(t *testing.T) {
	// 真实服务 + 空的系统 hosts：第一次应用是纯新增。
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 brandnew.dev.local\n")
	model.SyncFromEditor()

	model.StartApply()
	if model.Problem != nil {
		t.Fatalf("start apply problem = %+v", model.Problem)
	}
	// 不展示预览界面：直接是确认框。
	if model.Staged != nil {
		t.Fatalf("a pure addition should not open the preview: %+v", model.Staged)
	}
	if model.pendingQuickApply == nil {
		t.Fatal("the confirmation is missing")
	}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("new rule") {
		t.Fatalf("the confirmation does not say what will happen: %q", tester.Texts())
	}

	model.ConfirmQuickApply()
	if model.Applied.ProfileID == "" {
		t.Fatalf("the change was not applied: %+v", model.Applied)
	}
	if model.Receipt == nil {
		t.Fatal("the receipt is missing")
	}
}

// TestUnchangedApplyDoesNotTouchTheSystem 没有实际变化时不写文件、不
// 请求授权、不生成备份。
func TestUnchangedApplyDoesNotTouchTheSystem(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	service := svc
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)

	// 第一次应用：纯新增。
	model.StartApply()
	model.ConfirmQuickApply()
	if model.Applied.ProfileID == "" {
		t.Fatalf("the first apply did not happen: %+v", model.Applied)
	}
	backups, err := service.ListApplyBackups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	before := len(backups)

	// 第二次：内容没变。
	model.StartApply()
	if model.Problem != nil {
		t.Fatalf("start apply problem = %+v", model.Problem)
	}
	if model.Staged != nil || model.pendingQuickApply != nil {
		t.Fatalf("an unchanged apply should not ask for anything: staged=%v pending=%v",
			model.Staged != nil, model.pendingQuickApply != nil)
	}
	if !strings.Contains(model.Info, "Nothing changed") {
		t.Fatalf("info = %q, want the nothing-changed notice", model.Info)
	}
	after, err := service.ListApplyBackups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != before {
		t.Fatalf("backups = %d, want %d: an unchanged apply must not create a backup", len(after), before)
	}
}

// TestChangedMappingShowsThePreview 改了已有映射要展示预览。
func TestChangedMappingShowsThePreview(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.StartApply()
	model.ConfirmQuickApply()

	model.Editor.Buffer.Set("10.0.0.1 changed.local\n")
	model.SyncFromEditor()
	model.StartApply()
	if model.Staged == nil {
		t.Fatal("a changed mapping must show the preview")
	}
	if model.pendingQuickApply != nil {
		t.Fatal("a changed mapping must not use the quick path")
	}
}

// TestConflictShowsThePreview 冲突要展示预览。
func TestConflictShowsThePreview(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "conflict")
	model.StartApply()
	if model.Staged == nil {
		t.Fatal("a conflict must show the preview")
	}
	if len(model.Staged.Conflicts) == 0 {
		t.Fatalf("the plan has no conflicts: %+v", model.Staged)
	}
}

// TestConflictBulkChoiceFillsEveryConflict 批量选择把同一个 IP 定到所有
// 相关冲突上（用的还是同一份 resolutions 契约）。
func TestConflictBulkChoiceFillsEveryConflict(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "conflict")
	model.StartApply()
	if model.Staged == nil || len(model.Staged.Conflicts) == 0 {
		t.Fatalf("the plan has no conflicts: %+v", model.Staged)
	}
	ips := conflictIPs(model.Staged.Conflicts)
	if len(ips) < 2 {
		t.Fatalf("the conflicts have %d IPs, want at least 2", len(ips))
	}
	model.ChooseResolutionForAll(ips[0])
	for _, conflict := range model.Staged.Conflicts {
		if model.Resolutions[conflict.Domain] != ips[0] {
			t.Fatalf("conflict %q = %q, want %q", conflict.Domain, model.Resolutions[conflict.Domain], ips[0])
		}
	}
}

// TestCancellingTheConfirmationLeavesTheSystemAlone 取消确认框：系统
// hosts 一个字节都不动。
func TestCancellingTheConfirmationLeavesTheSystemAlone(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 brandnew.local\n")
	model.SyncFromEditor()
	model.StartApply()
	if model.pendingQuickApply == nil {
		t.Fatal("the confirmation is missing")
	}
	model.CancelQuickApply()
	if model.pendingQuickApply != nil {
		t.Fatal("the confirmation was not cleared")
	}
	if model.Applied.ProfileID != "" {
		t.Fatalf("the system was changed after cancelling: %+v", model.Applied)
	}
}

// TestReceiptKeepsOneLineAndUndo 成功回执是一行结果 + Undo，技术细节收
// 在可展开区里。
func TestReceiptKeepsOneLineAndUndo(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.StartApply()
	model.ConfirmQuickApply()
	if model.Receipt == nil {
		t.Fatal("the receipt is missing")
	}
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Applied successfully") {
		t.Fatalf("the receipt summary is missing: %q", tester.Texts())
	}
	if !tester.HasText("Undo This Apply") {
		t.Fatalf("the undo entry is missing: %q", tester.Texts())
	}
	// 技术细节默认折叠：Backup / 验证结果不占主界面。
	if tester.HasText("Verified after writing") {
		t.Fatalf("the technical details should be folded away: %q", tester.Texts())
	}
}

// TestApplyKeepsTheServiceContract 界面分流不改变服务契约：Apply 仍然
// 走 PreviewApply → Apply，冲突与修订号的校验都在服务层。
func TestApplyKeepsTheServiceContract(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.StartApply()
	if model.pendingQuickApply == nil {
		t.Fatal("the confirmation is missing")
	}
	plan := model.pendingQuickApply
	if plan.ID == "" {
		t.Fatal("the plan has no id: the confirmation would not be able to apply it")
	}
	if plan.CurrentBlock == "" && plan.MergedBlock == "" {
		t.Fatalf("the plan has no content: %+v", plan)
	}
}

var _ = app.ApplyPlan{}
