package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	app "github.com/igevin/mHost-go/internal/app"
)

// writeHostsFile 在 dir 下写一个 .hosts 文件。
func writeHostsFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

// #36：导入前必须先展示文件清单并由用户确认；确认前不得创建任何
// profile，取消也不得留下任何副作用。
func TestImportRequiresConfirmationBeforeCreatingProfiles(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	importDir := t.TempDir()
	writeHostsFile(t, importDir, "one.hosts", "10.0.0.1 one.local\n")
	writeHostsFile(t, importDir, "two.hosts", "10.0.0.2 two.local\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.Picker = fakePicker{dir: importDir}

	model.ImportFromDirectory()
	if len(model.PendingImportFiles) != 2 {
		t.Fatalf("pending files = %v, want 2", model.PendingImportFiles)
	}
	if model.PendingImportDir != importDir {
		t.Fatalf("pending dir = %q, want %q", model.PendingImportDir, importDir)
	}
	if len(model.Profiles) != 1 {
		t.Fatalf("profiles = %+v, import must not create anything before confirmation", model.Profiles)
	}

	model.CancelImport()
	if len(model.PendingImportFiles) != 0 {
		t.Fatalf("pending files = %v, want cleared after cancel", model.PendingImportFiles)
	}
	if len(model.Profiles) != 1 {
		t.Fatalf("profiles = %+v, cancel must not import", model.Profiles)
	}
}

// #36：确认后逐项导入，合法文件成功、非法内容被跳过并给出原因。
func TestImportConfirmsAndReportsPerFileResults(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	importDir := t.TempDir()
	writeHostsFile(t, importDir, "good.hosts", "10.0.0.1 good.local\n")
	writeHostsFile(t, importDir, "bad.hosts", "not-an-ip bad.local\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.Picker = fakePicker{dir: importDir}

	model.ImportFromDirectory()
	model.ConfirmImport()

	if len(model.ImportResults) != 2 {
		t.Fatalf("results = %+v, want one entry per file", model.ImportResults)
	}
	byStatus := map[app.ProfileImportStatus]int{}
	for _, result := range model.ImportResults {
		byStatus[result.Status]++
		if result.Status != app.ProfileImportImported && result.Reason == "" {
			t.Fatalf("result %+v must carry a reason", result)
		}
	}
	if byStatus[app.ProfileImportImported] != 1 {
		t.Fatalf("imported = %d, want 1", byStatus[app.ProfileImportImported])
	}
	if byStatus[app.ProfileImportSkipped] != 1 {
		t.Fatalf("skipped = %d, want 1", byStatus[app.ProfileImportSkipped])
	}
	if len(model.Profiles) != 2 {
		t.Fatalf("profiles = %+v, the valid file must be imported", model.Profiles)
	}
	if model.Info == "" {
		t.Fatal("import summary missing")
	}
}

// #36：同名文件不覆盖已有 profile，逐项结果里要能看到最终名字。
func TestImportReportsRenamedProfileOnNameConflict(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 existing.local\n")
	importDir := t.TempDir()
	writeHostsFile(t, importDir, "profile-1.hosts", "10.0.0.1 imported.local\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.Picker = fakePicker{dir: importDir}

	model.ImportFromDirectory()
	model.ConfirmImport()

	if len(model.ImportResults) != 1 {
		t.Fatalf("results = %+v", model.ImportResults)
	}
	result := model.ImportResults[0]
	if result.Status != app.ProfileImportImported {
		t.Fatalf("status = %q, want imported", result.Status)
	}
	if !result.Renamed {
		t.Fatalf("result %+v must report the rename", result)
	}
	if result.Name != "profile-1 (imported)" {
		t.Fatalf("name = %q", result.Name)
	}
}

// #36：空目录给明确空态，不创建任何 profile。
func TestImportEmptyDirectoryShowsEmptyState(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	importDir := t.TempDir()
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.Picker = fakePicker{dir: importDir}

	model.ImportFromDirectory()
	if len(model.PendingImportFiles) != 0 {
		t.Fatalf("pending files = %v, want none", model.PendingImportFiles)
	}
	if len(model.ImportResults) != 0 {
		t.Fatalf("results = %+v, want none", model.ImportResults)
	}
	if !strings.Contains(model.Info, "No .hosts files") {
		t.Fatalf("info = %q, want an explicit empty state", model.Info)
	}
	if len(model.Profiles) != 1 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
}

// #36：导出遇到未保存修改时先保存再导出，导出内容与编辑器一致，
// 而不是仅禁用按钮。
func TestExportSavesUnsavedDraftBeforeExporting(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	exportDir := t.TempDir()
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 draft.local\n")
	model.SyncFromEditor()
	if !model.Modified() {
		t.Fatal("draft not modified")
	}
	model.Picker = fakePicker{dir: exportDir}

	model.ExportSelected()
	if model.Problem != nil {
		t.Fatalf("export problem = %+v", model.Problem)
	}
	if model.Modified() {
		t.Fatal("export must save the draft before exporting")
	}
	entries, err := os.ReadDir(exportDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("exports = %v err=%v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(exportDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	if !strings.Contains(string(data), "draft.local") {
		t.Fatalf("exported content = %q, want the current editor content", data)
	}
	// 保存后编辑器被同步成规范化文本，导出的文件必须与编辑器逐字一致——
	// 用户拿文件跟编辑器一对，不该觉得"内容被改了"。
	if editor := model.Editor.Buffer.String(); editor != string(data) {
		t.Fatalf("exported content = %q, editor = %q", data, editor)
	}
}

// #36：没有未保存修改时导出的是已保存版本，提示要说清楚导出了什么。
func TestExportWithoutDraftExportsSavedProfile(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 saved.local\n")
	exportDir := t.TempDir()
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.Picker = fakePicker{dir: exportDir}

	model.ExportSelected()
	if model.Problem != nil {
		t.Fatalf("export problem = %+v", model.Problem)
	}
	entries, err := os.ReadDir(exportDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("exports = %v err=%v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(exportDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	if !strings.Contains(string(data), "saved.local") {
		t.Fatalf("exported content = %q", data)
	}
	if strings.Contains(model.Info, "Draft saved") {
		t.Fatalf("info = %q, must not claim a draft was saved", model.Info)
	}
}

// #36：导入前必须把文件清单、数量、目标目录和同名策略摆在用户面前。
func TestImportPreviewShowsFileListAndConflictPolicy(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	importDir := t.TempDir()
	writeHostsFile(t, importDir, "alpha.hosts", "10.0.0.1 alpha.local\n")
	writeHostsFile(t, importDir, "beta.hosts", "10.0.0.2 beta.local\n")
	model := newAdminWorkbench(t, svc)
	model.Picker = fakePicker{dir: importDir}
	model.Load()
	model.ImportFromDirectory()

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	for _, text := range []string{"alpha.hosts", "beta.hosts", "2 .hosts file(s)", "never overwritten"} {
		if !tester.HasText(text) {
			t.Fatalf("%q missing from the import preview: %q", text, tester.Texts())
		}
	}
}

// #36：导入结果逐项展示成功、跳过与失败原因。
func TestImportResultsPanelShowsPerFileOutcomes(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	importDir := t.TempDir()
	writeHostsFile(t, importDir, "good.hosts", "10.0.0.1 good.local\n")
	writeHostsFile(t, importDir, "bad.hosts", "not-an-ip bad.local\n")
	model := newAdminWorkbench(t, svc)
	model.Picker = fakePicker{dir: importDir}
	model.Load()
	model.ImportFromDirectory()
	model.ConfirmImport()

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	for _, text := range []string{"Import results", "good.hosts", "bad.hosts", "skipped"} {
		if !tester.HasText(text) {
			t.Fatalf("%q missing from the import results: %q", text, tester.Texts())
		}
	}
}

// #36：导出菜单项必须说清楚导出的是已保存版本还是当前编辑器内容，
// 并在草稿未保存时同时给出"保存后导出"和"只导出已保存版本"两条路。
func TestExportMenuLabelsDistinguishSavedAndDraftVersions(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newAdminWorkbench(t, svc)
	model.Picker = fakePicker{dir: t.TempDir()}
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)

	entries := model.ExportMenuEntries()
	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want a single export item", entries)
	}
	if entries[0].Title != "Export…" {
		t.Fatalf("title = %q, want the plain export label", entries[0].Title)
	}
	if !strings.Contains(entries[0].Subtitle, "saved profile") {
		t.Fatalf("subtitle = %q, must name the exported version", entries[0].Subtitle)
	}

	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 draft.local\n")
	model.SyncFromEditor()
	entries = model.ExportMenuEntries()
	if len(entries) != 2 {
		t.Fatalf("entries = %+v, want both a save-then-export and a saved-version item", entries)
	}
	if entries[0].Title != "Save and Export…" {
		t.Fatalf("title = %q, want the save-then-export label", entries[0].Title)
	}
	if !strings.Contains(entries[0].Subtitle, "Saves your changes") {
		t.Fatalf("subtitle = %q, must mention the save", entries[0].Subtitle)
	}
	if entries[1].Title != "Export Saved Version…" {
		t.Fatalf("title = %q, want the saved-version label", entries[1].Title)
	}
	if !strings.Contains(entries[1].Subtitle, "unsaved changes stay") {
		t.Fatalf("subtitle = %q, must say the draft is left alone", entries[1].Subtitle)
	}
}

// #36：草稿有未保存修改时，"只导出已保存版本"必须导出存储里的内容，
// 且草稿原样留在编辑器里（不被保存、也不被丢弃）。
func TestExportSavedVersionLeavesDraftUntouched(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 saved.local\n")
	exportDir := t.TempDir()
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 draft.local\n")
	model.SyncFromEditor()
	model.Picker = fakePicker{dir: exportDir}

	model.ExportSavedVersion()
	if model.Problem != nil {
		t.Fatalf("export problem = %+v", model.Problem)
	}
	if !model.Modified() {
		t.Fatal("exporting the saved version must not save the draft")
	}
	entries, err := os.ReadDir(exportDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("exports = %v err=%v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(exportDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	if !strings.Contains(string(data), "saved.local") {
		t.Fatalf("exported content = %q, want the stored profile", data)
	}
	if strings.Contains(string(data), "draft.local") {
		t.Fatalf("exported content = %q, must not contain the unsaved draft", data)
	}
}

// #36：取消目录选择不留任何结果，也不导入任何东西。
func TestImportPickerCancelLeavesEverythingUnchanged(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	importDir := t.TempDir()
	writeHostsFile(t, importDir, "one.hosts", "10.0.0.1 one.local\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.Picker = fakePicker{dir: importDir, err: app.ErrPickerCancelled}

	model.ImportFromDirectory()
	if model.Problem != nil {
		t.Fatalf("cancel must not raise an error: %+v", model.Problem)
	}
	if len(model.PendingImportFiles) != 0 {
		t.Fatalf("pending files = %v, want none", model.PendingImportFiles)
	}
	if len(model.ImportResults) != 0 {
		t.Fatalf("results = %+v, want none", model.ImportResults)
	}
	if len(model.Profiles) != 1 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
	if model.busy() {
		t.Fatal("phase should return to idle after cancel")
	}
}

// #36：读不到的文件（无权限/不是普通文件）算失败并给出原因，且不
// 影响同批次的其他合法文件。
func TestImportUnreadableFileFailsWithoutBlockingOthers(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	importDir := t.TempDir()
	writeHostsFile(t, importDir, "good.hosts", "10.0.0.1 good.local\n")
	// 悬空符号链接：会被列进清单，但读不到（不依赖文件权限，root 下也成立）。
	if err := os.Symlink(filepath.Join(importDir, "missing-target"), filepath.Join(importDir, "blocked.hosts")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.Picker = fakePicker{dir: importDir}

	model.ImportFromDirectory()
	model.ConfirmImport()

	if len(model.ImportResults) != 2 {
		t.Fatalf("results = %+v, want one entry per file", model.ImportResults)
	}
	failed, imported := 0, 0
	for _, result := range model.ImportResults {
		switch result.Status {
		case app.ProfileImportFailed:
			failed++
			if result.Reason == "" {
				t.Fatalf("failed result %+v must carry a reason", result)
			}
		case app.ProfileImportImported:
			imported++
		}
	}
	if failed != 1 || imported != 1 {
		t.Fatalf("imported = %d failed = %d, want 1 and 1", imported, failed)
	}
	if len(model.Profiles) != 2 {
		t.Fatalf("profiles = %+v, the valid file must still be imported", model.Profiles)
	}
}

// #36：文件很多时导入预览不能撑破窗口——清单要能滚动。
func TestImportPreviewStaysInsideWindowWithManyFiles(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	importDir := t.TempDir()
	for i := 0; i < 40; i++ {
		writeHostsFile(t, importDir, fmt.Sprintf("profile-%02d.hosts", i), "10.0.0.1 host.local\n")
	}
	model := newAdminWorkbench(t, svc)
	model.Picker = fakePicker{dir: importDir}
	model.Load()
	model.ImportFromDirectory()

	const width, height = 1120, 760
	tester := ui.NewTester(model.View, width, height)
	tester.Frame()
	label := "Import 40 file(s)"
	rect, ok := tester.Find(label)
	if !ok {
		t.Fatalf("%q not found: %q", label, tester.Texts())
	}
	if rect.X < 0 || rect.Y < 0 || rect.X+rect.W > width || rect.Y+rect.H > height {
		t.Fatalf("%q is outside the window: %+v", label, rect)
	}
}

// #36：没有任何 Profile 时也必须能导入——空态页面没有侧栏，导入入口
// 只挂在侧栏上就等于这条流程在全新安装时够不着。
func TestImportIsReachableFromTheEmptyView(t *testing.T) {
	svc, _ := newRealHostsService(t)
	importDir := t.TempDir()
	writeHostsFile(t, importDir, "one.hosts", "10.0.0.1 one.local\n")
	model := newAdminWorkbench(t, svc)
	model.Picker = fakePicker{dir: importDir}
	model.Load()
	if len(model.Profiles) != 0 {
		t.Fatalf("profiles = %+v, want none", model.Profiles)
	}

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Import Folder…") {
		t.Fatalf("import entry missing from the empty view: %q", tester.Texts())
	}
	if err := tester.Click("Import Folder…"); err != nil {
		t.Fatalf("click import: %v", err)
	}
	tester.Frame()
	if len(model.PendingImportFiles) != 1 {
		t.Fatalf("pending files = %v, want the import preview to open", model.PendingImportFiles)
	}
}

// #36：全部导入失败时往往一个 Profile 都没有，此时逐项原因不能因为
// "没有选中 Profile"而看不见。
func TestImportResultsShowEvenWithoutAnyProfile(t *testing.T) {
	svc, _ := newRealHostsService(t)
	importDir := t.TempDir()
	writeHostsFile(t, importDir, "bad.hosts", "not-an-ip bad.local\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.Picker = fakePicker{dir: importDir}

	model.ImportFromDirectory()
	model.ConfirmImport()
	if len(model.Profiles) != 0 {
		t.Fatalf("profiles = %+v, want none", model.Profiles)
	}

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("bad.hosts") {
		t.Fatalf("per-file reason missing without a selected profile: %q", tester.Texts())
	}
}

// #36：保存后不该还显示"未保存"。服务返回的是它自己的规范化文本
// （一行多主机会被拆成多行），保存时必须把草稿基线一并同步成规范化
// 结果——否则 Profile 永远停在"未保存"状态，退出时还会误报有草稿要丢，
// "保存后导出"也会被守卫拦住。
func TestSaveClearsTheUnsavedFlag(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.Editor.Select(0, 0)
	model.Editor.Insert("127.0.0.1 b.com c.com\n")
	model.SyncFromEditor()
	if !model.Modified() {
		t.Fatal("draft not modified")
	}

	model.Save()
	if model.Problem != nil {
		t.Fatalf("save problem = %+v", model.Problem)
	}
	if model.Modified() {
		draft := model.currentDraft()
		t.Fatalf("still modified after save: content=%q saved=%q", draft.content, draft.savedContent)
	}
	if model.hasUnsavedDrafts() {
		t.Fatal("no draft should be reported as unsaved after save")
	}
}

// #36：失败横幅的 Retry 重试的是"导出这一步"，不该顺手把当前草稿
// 也存了——用户点的是"重试导出"，不是"保存并导出"。
func TestExportRetryDoesNotSaveTheDraft(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	exportDir := t.TempDir()
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 draft.local\n")
	model.SyncFromEditor()
	model.Picker = fakePicker{dir: exportDir}

	// 模拟一次失败的导出：草稿仍未保存。
	model.Problem = &app.UIError{Kind: app.ErrorWrite, Message: "Export failed", Operation: "export_profile", Retryable: true}
	if !model.canRetryProblem() {
		t.Fatal("export failure should offer a retry")
	}
	model.RetryProblem()
	if !model.Modified() {
		t.Fatal("retrying an export must not save the draft")
	}
	entries, err := os.ReadDir(exportDir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("exports = %v, want the retry to write the file", entries)
	}
	data, err := os.ReadFile(filepath.Join(exportDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	if strings.Contains(string(data), "draft.local") {
		t.Fatalf("exported content = %q, the retry must not include the unsaved draft", data)
	}
}

// #36："保存并导出"的保存阶段失败后，横幅的 Retry 要接着走完导出，
// 而不是只完成保存那半步。
func TestExportRetryAfterSaveFailureContinuesToExport(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	exportDir := t.TempDir()
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 draft.local\n")
	model.SyncFromEditor()
	model.Picker = fakePicker{dir: exportDir}

	// 保存阶段失败用的操作标识是这条链自己的，重试要能接上导出。
	model.Problem = &app.UIError{Kind: app.ErrorValidation, Message: "save failed", Operation: "save_and_export", Retryable: true}
	if !model.canRetryProblem() {
		t.Fatal("a failed save-and-export should offer a retry")
	}
	model.RetryProblem()
	if model.Problem != nil {
		t.Fatalf("retry problem = %+v", model.Problem)
	}
	entries, err := os.ReadDir(exportDir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("exports = %v, the retry must save and then export", entries)
	}
}

// #36：saveDraftThenExport 会在 worker 上调 PickDirectory/ExportProfile，
// 缺 Admin 或 Picker 就是 worker goroutine 里的 panic——不可恢复，整个
// 应用直接没了。入口得自己查全。
func TestSaveDraftThenExportNeedsAdminAndPicker(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 draft.local\n")
	model.SyncFromEditor()

	for _, tc := range []struct {
		name  string
		admin ProfileAdmin
		pick  app.DirectoryPicker
	}{
		{"no admin", nil, fakePicker{dir: t.TempDir()}},
		{"no picker", svc, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newAdminWorkbench(t, svc)
			m.Load()
			m.SelectProfile(m.Profiles[0].ID)
			m.Editor.Select(0, 0)
			m.Editor.Insert("10.0.0.9 draft.local\n")
			m.SyncFromEditor()
			m.Admin = tc.admin
			m.Picker = tc.pick
			m.saveDraftThenExport()
			if m.busy() {
				t.Fatal("the export must not start without its dependencies")
			}
			if !m.Modified() {
				t.Fatal("the draft must not be saved when the export cannot run")
			}
		})
	}
}

// #36：保存链路在没有草稿时必须把相位还回去——否则界面永久卡在忙碌
// 态：按钮全灰、没有错误横幅，除了重启没有出路。
func TestSaveCurrentDraftWithoutDraftRestoresPhase(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	// 丢掉草稿，模拟"没有可保存的内容"。
	delete(model.drafts, model.SelectedID)

	id, ctx := model.beginOperation()
	model.Phase = HostsPhaseApplying
	model.saveCurrentDraft(id, ctx, "save", func() {
		t.Fatal("after() must not run without a draft")
	})
	if model.busy() {
		t.Fatal("phase must return to idle when there is no draft to save")
	}
}

// #36：保存并导出后，侧栏里的规则数要跟着更新——保存改过规则的话，旧
// 数字会一直挂在列表上。
func TestExportRefreshesTheProfileList(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.com\n")
	exportDir := t.TempDir()
	model := newAdminWorkbench(t, svc)
	model.Load()
	model.SelectProfile(model.Profiles[0].ID)
	model.Editor.Select(0, 0)
	model.Editor.Insert("10.0.0.9 extra.local\n")
	model.SyncFromEditor()
	model.Picker = fakePicker{dir: exportDir}

	model.ExportSelected()
	if model.Problem != nil {
		t.Fatalf("export problem = %+v", model.Problem)
	}
	for _, profile := range model.Profiles {
		if profile.ID != model.SelectedID {
			continue
		}
		if profile.RuleCount != 2 {
			t.Fatalf("rule count = %d, want the refreshed count 2", profile.RuleCount)
		}
		return
	}
	t.Fatal("the exported profile disappeared from the list")
}
