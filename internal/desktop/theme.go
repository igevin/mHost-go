package desktop

import (
	"github.com/egoist/mygo/ui"
)

// 品牌主题（#110）。
//
// 默认主题能用但没有品牌感：窗口、卡片、控件全在一个平面上。这里的
// 定制做三件事：主色钉住 logo 的品牌蓝、窗口底色与卡片面拉开层次、
// 圆角放大。配色只在浅色/深色两套基线上改字段，滚动条、焦点环这类
// 细节沿用库默认值。

// mhostTheme 返回 mHost 的品牌主题。
//
// dark 取自窗口当前的自动主题（跟随系统外观），系统切深浅色时窗口会
// 重建主题，这里每帧按当时的 dark 重算即可。
func mhostTheme(dark bool) *ui.Theme {
	if dark {
		theme := ui.DarkTheme()
		// 窗口底色压深、卡片面提亮：深色下的层次靠“卡片比窗口亮”表达。
		theme.Background = ui.Hex("#131316")
		theme.Surface = ui.Hex("#2a2a31")
		theme.SurfaceHover = ui.Hex("#34343c")
		theme.SurfacePressed = ui.Hex("#3f3f48")
		theme.Border = ui.Hex("#3d3d45")
		// 主色与状态色取自 logo：品牌蓝与绿点。
		theme.Accent = ui.Hex("#3b82f6")
		theme.AccentHover = ui.Hex("#60a5fa")
		theme.AccentPressed = ui.Hex("#2563eb")
		theme.Success = ui.Hex("#22c55e")
		theme.Radius = 8
		return theme
	}
	theme := ui.LightTheme()
	// 窗口底色用 macOS 的窗口灰，控件与卡片用白色浮在上面。
	theme.Background = ui.Hex("#f5f5f7")
	theme.Surface = ui.Hex("#ffffff")
	theme.SurfaceHover = ui.Hex("#f0f0f4")
	theme.SurfacePressed = ui.Hex("#e3e3e8")
	theme.Border = ui.Hex("#dcdce1")
	theme.Accent = ui.Hex("#2563eb")
	theme.AccentHover = ui.Hex("#1d4ed8")
	theme.AccentPressed = ui.Hex("#1e40af")
	theme.Success = ui.Hex("#16a34a")
	theme.Radius = 8
	return theme
}

// cardBackground 是卡片面颜色：浅色下纯白，深色下比窗口亮一档。
//
// 卡片面独立于控件面（Surface）：按钮放在卡片上，两个面同色按钮就
// 融进卡片里了。
func cardBackground(theme *ui.Theme) ui.Color {
	if theme.Dark {
		return ui.Hex("#1e1e24")
	}
	return ui.Hex("#ffffff")
}

// card 是一块卡片容器：分区背景 + 圆角 + 细边。状态卡、回执、通知都
// 用它，别让每个页面各画各的“卡片”。
func card(c *ui.Context) ui.Element {
	theme := c.Theme()
	return ui.Column(c).FillWidth().Gap(8).Padding(12, 14).Radius(theme.Radius).
		Background(cardBackground(theme)).BorderWidth(1).BorderColor(theme.Border)
}

// hostsNavIcon 是 Hosts 模式的导航图标：三行映射条目。
var hostsNavIcon = ui.MustParseSVG([]byte(
	`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16">` +
		`<rect x="2" y="3" width="12" height="2.4" rx="1.2"/>` +
		`<rect x="2" y="6.8" width="12" height="2.4" rx="1.2"/>` +
		`<rect x="2" y="10.6" width="12" height="2.4" rx="1.2"/></svg>`))

// dnsNavIcon 是 DNS 模式的导航图标：地球。
var dnsNavIcon = ui.MustParseSVG([]byte(
	`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5">` +
		`<circle cx="8" cy="8" r="5.8"/>` +
		`<path d="M2.2 8h11.6M8 2.2c2.2 1.9 2.2 9.7 0 11.6M8 2.2c-2.2 1.9-2.2 9.7 0 11.6"/></svg>`))
