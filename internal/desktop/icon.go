package desktop

import (
	_ "embed"
)

// trayIconPNG 是 mHost 的菜单栏标记：一枚纯黑 + alpha 的 template 图标，
// macOS 按菜单栏明暗自动反色。
//
// 它不是手画的，而是由设计稿生成的：
//
//	python3 design/logo/build_assets.py
//
// 生成的几何在 design/logo/concepts.py 里，参数与取舍见 design/logo/README.md。
//
//go:embed assets/tray-icon.png
var trayIconPNG []byte

// trayIcon 返回菜单栏图标的 PNG 字节。
func trayIcon() []byte {
	return trayIconPNG
}
