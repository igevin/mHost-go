package desktop

import (
	"context"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/dnssvc"
	"github.com/igevin/mHost-go/internal/storage"
)

func newParityDNSWorkbench(t *testing.T) (*DNSWorkbenchModel, *dnssvc.Service) {
	t.Helper()
	svc := dnssvc.New(t.TempDir(), storage.NewOSVolume())
	model := NewDNSWorkbenchModel(svc)
	model.Admin = svc
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }
	return model, svc
}

func seedDNSProfile(t *testing.T, svc *dnssvc.Service, name, content string) app.DNSProfileDetail {
	t.Helper()
	detail, err := svc.CreateDNSProfile(context.Background(), name, content)
	if err != nil {
		t.Fatalf("create dns profile %q: %v", name, err)
	}
	return detail
}

// TestDNSEditorSupportsCmdFAndStatusBar DNS 编辑器支持 Cmd+F 查找条与底部
// 状态栏（#173）。
func TestDNSEditorSupportsCmdFAndStatusBar(t *testing.T) {
	model, svc := newParityDNSWorkbench(t)
	seedDNSProfile(t, svc, "Office", "10.0.0.1 api.office.local\n10.0.0.2 web.office.local\n")
	model.Load()

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	for _, want := range []string{"Ln 1, Col 1", "lines", "0 diagnostics", "Cmd-F find"} {
		if !tester.HasText(want) {
			t.Fatalf("DNS editor status bar missing %q: %q", want, tester.Texts())
		}
	}

	if err := tester.Click("DNS rules"); err != nil {
		t.Fatalf("focus DNS editor: %v", err)
	}
	tester.Frame()
	tester.Key(ui.Cmd, ui.KeyF)
	tester.Frame()
	if model.findBar == nil {
		t.Fatal("Cmd+F did not open the find bar in DNS editor")
	}
}

// TestDNSWorkbenchKeepsEditorFocusWhenProblemsAppearAndDisappear DNS 编辑器
// 在诊断出现和消失时保持键盘焦点，且 Problems 列表支持点击跳转（#173）。
func TestDNSWorkbenchKeepsEditorFocusWhenProblemsAppearAndDisappear(t *testing.T) {
	model, svc := newParityDNSWorkbench(t)
	seedDNSProfile(t, svc, "Office", "10.0.0.1 a.local\n10.0.0.2 b.local\n")
	model.Load()

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if len(model.Editor.Diagnostics()) != 0 {
		t.Fatalf("valid profile started with diagnostics: %+v", model.Editor.Diagnostics())
	}

	if err := tester.Click("DNS rules"); err != nil {
		t.Fatalf("click DNS editor: %v", err)
	}
	tester.Frame()
	if !model.Editor.Focused() {
		t.Fatal("DNS editor did not take focus")
	}

	// 敲出一条非法行：诊断从 0 变成 1，problems 面板出现且不丢焦点。
	model.Editor.Select(0, 0)
	tester.Type("not-an-ip\n")
	tester.Frame()
	if len(model.Editor.Diagnostics()) == 0 {
		t.Fatalf("typing invalid DNS rule produced no diagnostics: %q", model.Editor.Buffer.String())
	}
	if !tester.HasText("Problems (1)") {
		t.Fatalf("DNS problems panel missing: %q", tester.Texts())
	}
	if !model.Editor.Focused() {
		t.Error("DNS editor lost focus when problems panel appeared")
	}

	// 删掉非法行：诊断回 0，problems 面板消失且不丢焦点。
	model.Editor.Select(0, len("not-an-ip\n"))
	if !model.Editor.Run(editor.Backspace) {
		t.Fatal("backspace did nothing")
	}
	tester.Frame()
	if len(model.Editor.Diagnostics()) != 0 {
		t.Fatalf("fixed line still reports diagnostics: %+v", model.Editor.Diagnostics())
	}
	if tester.HasText("Problems (1)") {
		t.Errorf("problems panel still shown: %q", tester.Texts())
	}
	if !model.Editor.Focused() {
		t.Error("DNS editor lost focus when problems panel disappeared")
	}

	// 在第 3 行写入非法内容，把光标移回第 1 行，再点击 Problems 列表应跳回第 3 行。
	model.Editor.Buffer.Reset("10.0.0.1 a.local\n10.0.0.2 b.local\nnot-an-ip\n")
	model.Editor.GoTo(editor.Pos{Line: 0, Col: 0})
	tester.Frame()
	if err := tester.Click("Line 3: malformed line — expected: IP followed by one or more domains"); err != nil {
		t.Fatalf("click problem item: %v (texts=%q)", err, tester.Texts())
	}
	tester.Frame()
	if got := model.Editor.CursorPos().Line; got != 2 {
		t.Fatalf("cursor line after clicking problem = %d, want 2", got)
	}
}

// TestDNSSavePreservesCursorPosition DNS 保存规范化后保留光标位置，行数
// 缩短时安全钳位到末行（#173）。
func TestDNSSavePreservesCursorPosition(t *testing.T) {
	cases := []struct {
		name     string
		initial  string
		edited   string
		cursorAt editor.Pos
		wantLine int
	}{
		{
			name:     "keeps middle line position",
			initial:  "10.0.0.1 a.local\n10.0.0.2 b.local\n10.0.0.3 c.local\n",
			edited:   "10.0.0.1 a.local\n10.0.0.2 b.local\n10.0.0.3 c.local\n10.0.0.4 d.local\n",
			cursorAt: editor.Pos{Line: 2, Col: 5},
			wantLine: 2,
		},
		{
			name:     "clamps when normalized content has fewer lines",
			initial:  "10.0.0.1 a.local\n",
			edited:   "10.0.0.1 a.local\n\n\n\n10.0.0.2 b.local\n",
			cursorAt: editor.Pos{Line: 4, Col: 2},
			wantLine: -1, // 断言不超过新行数 - 1 且 >= 0
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model, svc := newParityDNSWorkbench(t)
			seedDNSProfile(t, svc, "Office", tc.initial)
			model.Load()

			model.Editor.Buffer.Reset(tc.edited)
			model.Editor.GoTo(tc.cursorAt)
			model.SyncFromEditor()
			model.Save()

			if model.Problem != nil {
				t.Fatalf("save failed: %+v", model.Problem)
			}
			got := model.Editor.CursorPos()
			lineCount := model.Editor.Buffer.LineCount()
			if tc.wantLine >= 0 {
				if got.Line != tc.wantLine {
					t.Fatalf("cursor line after save = %d, want %d (lines=%d)", got.Line, tc.wantLine, lineCount)
				}
			} else {
				if got.Line < 0 || got.Line >= lineCount {
					t.Fatalf("cursor line after save = %d out of bounds [0, %d)", got.Line, lineCount)
				}
			}
		})
	}
}

// TestDNSSidebarSearchAndArrowNavigation DNS 侧栏支持搜索过滤与方向键
// 按过滤结果移动（#173）。
func TestDNSSidebarSearchAndArrowNavigation(t *testing.T) {
	model, svc := newParityDNSWorkbench(t)
	seedDNSProfile(t, svc, "Office", "10.0.0.1 a.office\n")
	seedDNSProfile(t, svc, "Staging", "10.0.0.2 a.staging\n")
	seedDNSProfile(t, svc, "Prod", "10.0.0.3 a.prod\n")
	model.Load()

	model.SearchQuery = "stag"
	filtered := model.filteredProfiles()
	if len(filtered) != 1 || filtered[0].Name != "Staging" {
		t.Fatalf("filteredProfiles(%q) = %+v, want only Staging", model.SearchQuery, filtered)
	}

	// 方向键在过滤后的列表上移动，应选中 Staging。
	model.selectProfileByOffset(1)
	if model.selectedProfile() == nil || model.selectedProfile().Name != "Staging" {
		t.Fatalf("selected after arrow = %+v, want Staging", model.selectedProfile())
	}

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Staging") || tester.HasText("Office") {
		t.Fatalf("sidebar did not apply search filter: %q", tester.Texts())
	}

	model.SearchQuery = "nonexistent"
	tester.Frame()
	if !tester.HasText("No profiles match") {
		t.Fatalf("empty search feedback missing: %q", tester.Texts())
	}
}

// TestDNSKeyboardCmdNOpensCreateDialog DNS 工作台支持 Cmd+N 新建 Profile（#173）。
func TestDNSKeyboardCmdNOpensCreateDialog(t *testing.T) {
	model, svc := newParityDNSWorkbench(t)
	seedDNSProfile(t, svc, "Office", "10.0.0.1 a.office\n")
	model.Load()

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if err := tester.Click("Office"); err != nil {
		t.Fatalf("focus DNS sidebar: %v", err)
	}
	tester.Frame()
	tester.Key(ui.Cmd, ui.KeyN)
	tester.Frame()
	if !model.PendingCreate {
		t.Fatal("Cmd+N did not open the create DNS profile dialog")
	}
}

// TestDNSEmptyViewHasPrimaryCTAAndImportFolder DNS 空态主按钮使用
// PrimaryButton，并在 Picker 可用时提供 Import Folder… 入口（#173）。
func TestDNSEmptyViewHasPrimaryCTAAndImportFolder(t *testing.T) {
	model, _ := newParityDNSWorkbench(t)
	model.Picker = &stubDirectoryPicker{}

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	for _, want := range []string{"Create the first profile", "Import Folder…"} {
		if !tester.HasText(want) {
			t.Fatalf("DNS empty view missing %q: %q", want, tester.Texts())
		}
	}

	body := sourceFuncBody(t, "dns_workbench_view.go", "func (m *DNSWorkbenchModel) dnsEmptyView(")
	if !strings.Contains(body, `ui.PrimaryButton(c, "Create the first profile")`) {
		t.Fatal("DNS empty view primary CTA must use ui.PrimaryButton")
	}
}
