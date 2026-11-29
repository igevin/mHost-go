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

// dockIconPNG 是 mHost 的 Dock 图标：与应用图标同源的彩色版本。
//
// 打包后的 .app 由 Info.plist 的 CFBundleIconFile 提供图标；但 `go run`
// 或 dlv 调试跑的是裸可执行文件，不在 bundle 里，Dock 无从取图标，
// 只能显示通用占位图。启动时用 setApplicationIconImage: 设一次，
// 三种启动方式（go run / dlv / 打包后的 .app）就都一致了。
//
//go:embed assets/dock-icon.png
var dockIconPNG []byte

// dockIcon 返回 Dock 图标的 PNG 字节。
func dockIcon() []byte {
	return dockIconPNG
}
