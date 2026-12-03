package desktop

import (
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
