package desktop

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/igevin/mHost-go/internal/app/demo"
)

// 编辑器外面那层结构必须恒定：mygo 的元素身份由「父 id + 子序号」决定，
// 诊断数在 0 与 N 之间切换如果改变树形（多包一层 SplitVerticalPercent），
// 编辑器的 id 会变、state 被 prune、键盘焦点被清空 —— 打字时出现或消失
// 一条报错就会打断输入，必须用鼠标重新点一次。
func TestHostsWorkbenchKeepsEditorFocusWhenProblemsAppearAndDisappear(t *testing.T) {
	model := newTestHostsWorkbench(demo.NewHostsService())
	loadAndSelect(t, model, "dev")
	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if len(model.Editor.Diagnostics()) != 0 {
		t.Fatalf("demo profile starts with diagnostics: %+v", model.Editor.Diagnostics())
	}

	// 点进编辑区取得焦点。
	tester.ClickAt(600, 300)
	tester.Frame()
	if !model.Editor.Focused() {
		t.Fatal("editor never took focus from the click")
	}

	// 敲出一条非法行：诊断从 0 变成 1，problems 面板出现。
	model.Editor.Select(0, 0)
	tester.Type("not-an-ip\n")
	tester.Frame()
	if len(model.Editor.Diagnostics()) == 0 {
		t.Fatalf("typing an invalid line produced no diagnostics: %q", model.Editor.Buffer.String())
	}
	if !tester.HasText("Problems (1)") {
		t.Errorf("problems panel missing: %q", tester.Texts())
	}
	if !model.Editor.Focused() {
		t.Error("editor lost focus when the problems panel appeared")
	}

	// 接着把那一行删掉：诊断回到 0，problems 面板消失。
	model.Editor.Select(0, len("not-an-ip\n"))
	if !model.Editor.Run(editor.Backspace) {
		t.Fatal("deleting the invalid line did nothing")
	}
	tester.Frame()
	if len(model.Editor.Diagnostics()) != 0 {
		t.Fatalf("fixed line still reports diagnostics: %+v", model.Editor.Diagnostics())
	}
	if tester.HasText("Problems (1)") {
		t.Errorf("problems panel still shown: %q", tester.Texts())
	}
	if !model.Editor.Focused() {
		t.Error("editor lost focus when the problems panel disappeared")
	}
}
