package desktop

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// 品牌主题（#110）的纯逻辑验收：配色与层次在这里测，渲染层只负责用。

// TestMhostThemeUsesBrandAccent 主题的主色要取自 logo 的品牌蓝，而不是
// 库里随手一个默认值 —— 就算数值恰好接近，也要钉住，防止哪天升级库
// 悄悄变色。
func TestMhostThemeUsesBrandAccent(t *testing.T) {
	light := mhostTheme(false)
	if light.Accent != ui.Hex("#2563eb") {
		t.Fatalf("light accent is %v, want the logo blue #2563eb", light.Accent)
	}
	dark := mhostTheme(true)
	if dark.Accent != ui.Hex("#3b82f6") {
		t.Fatalf("dark accent is %v, want the logo blue #3b82f6", dark.Accent)
	}
}

// TestMhostThemeSeparatesWindowAndCards 卡片要与窗口底色分层：卡片和
// 背景一个色，卡片化就等于没做。
//
// 浅色下卡片与控件面同为白色是有意的（macOS 的白控件灰窗口），按钮靠
// 描边区分；深色下卡片面要比控件面暗一档。
func TestMhostThemeSeparatesWindowAndCards(t *testing.T) {
	for _, dark := range []bool{false, true} {
		theme := mhostTheme(dark)
		if card := cardBackground(theme); card == theme.Background {
			t.Fatalf("dark=%v: the card color equals the window background %v", dark, card)
		}
	}
}

// TestMhostThemeHasSofterCorners 默认 6pt 圆角偏小，产品观感要更圆润。
func TestMhostThemeHasSofterCorners(t *testing.T) {
	for _, dark := range []bool{false, true} {
		if radius := mhostTheme(dark).Radius; radius < 8 {
			t.Fatalf("dark=%v: radius is %v, want at least 8", dark, radius)
		}
	}
}

// TestMhostThemePreservesMode 浅色/深色标记不能被定制弄丢：弄丢了系统
// 深色模式下界面会拿浅色配色画。
func TestMhostThemePreservesMode(t *testing.T) {
	if mhostTheme(true).Dark != true {
		t.Fatal("the dark theme lost its Dark flag")
	}
	if mhostTheme(false).Dark != false {
		t.Fatal("the light theme gained a Dark flag")
	}
}

// TestMhostThemeKeepsControlsDistinctFromCards 控件面（按钮、输入框）
// 与卡片面要分得开：按钮融进卡片里，用户就找不到操作了。
func TestMhostThemeKeepsControlsDistinctFromCards(t *testing.T) {
	for _, dark := range []bool{false, true} {
		theme := mhostTheme(dark)
		if cardBackground(theme) == theme.SurfaceHover {
			t.Fatalf("dark=%v: the card color equals the hover surface", dark)
		}
		if theme.Surface == theme.Background {
			t.Fatalf("dark=%v: controls blend into the window background", dark)
		}
	}
}

// TestFontLadderIsOrdered 字号阶梯必须单调：阶梯的意义就是层级，大小
// 关系乱了层级就垮了。
func TestFontLadderIsOrdered(t *testing.T) {
	ladder := []struct {
		name string
		size float32
	}{
		{"fontCaption", fontCaption},
		{"fontSecondary", fontSecondary},
		{"fontBody", fontBody},
		{"fontSection", fontSection},
		{"fontCardTitle", fontCardTitle},
		{"fontTitle", fontTitle},
		{"fontPageTitle", fontPageTitle},
	}
	for i := 1; i < len(ladder); i++ {
		if ladder[i].size <= ladder[i-1].size {
			t.Fatalf("%s (%v) is not larger than %s (%v)", ladder[i].name, ladder[i].size, ladder[i-1].name, ladder[i-1].size)
		}
	}
}

// TestSelectedBackgroundIsAccentTint 选中底色是品牌蓝的固定透明度
// 衍生：它必须是 Accent 的衍生色，而不是又一个随手挑的灰。
func TestSelectedBackgroundIsAccentTint(t *testing.T) {
	for _, dark := range []bool{false, true} {
		theme := mhostTheme(dark)
		got := selectedBackground(theme)
		if got == ui.Transparent {
			t.Fatalf("dark=%v: the selected background is transparent", dark)
		}
		if got != theme.Accent.Alpha(0.16) {
			t.Fatalf("dark=%v: the selected background %v is not the accent tint %v", dark, got, theme.Accent.Alpha(0.16))
		}
	}
}

// TestProductViewsUseStyleTokens 产品视图里不允许再出现字号与选中底色
// 的字面量：token 的意义就是收口，漏一个口子就会慢慢烂回去。
//
// 开发 Workbench（model.go、workbench_view.go）不是产品界面，不在约束
// 范围；token 定义本身（theme.go）当然豁免。
func TestProductViewsUseStyleTokens(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the package directory")
	}
	dir := filepath.Dir(thisFile)
	productViews := []string{
		"alpha_shell.go",
		"dns_workbench_view.go",
		"hosts_workbench_view.go",
		"adblock_view.go",
		"startup_error.go",
		"notification.go",
		"notification_pages.go",
		"navigation.go",
	}
	forbidden := []struct {
		pattern *regexp.Regexp
		instead string
	}{
		{regexp.MustCompile(`FontSize\(\d`), "the font ladder constants (fontCaption … fontPageTitle)"},
		{regexp.MustCompile(`Accent\.Alpha\(`), "selectedBackground(theme)"},
	}
	for _, name := range productViews {
		source, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for i, line := range strings.Split(string(source), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			for _, rule := range forbidden {
				if rule.pattern.MatchString(line) {
					t.Errorf("%s:%d uses a style literal, use %s instead: %s", name, i+1, rule.instead, strings.TrimSpace(line))
				}
			}
		}
	}
}
