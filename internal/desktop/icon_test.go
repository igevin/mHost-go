package desktop

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// 菜单栏图标是 macOS 的 template 图标：纯黑 + alpha，系统按明暗菜单栏
// 自动反色。所以资产必须"只有黑白与透明"，不能带任何彩色像素。
//
// 这组断言钉住资产契约。换设计时先改这里，再跑 design/logo/build_assets.py
// 重新生成 resources/ 与 internal/desktop/assets/。
func TestTrayIconIsTemplatePNG(t *testing.T) {
	raw := trayIcon()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("tray icon is not a decodable PNG: %v", err)
	}
	bounds := img.Bounds()
	// 44px：mygo 把 NSImage 高度固定成 18pt，44px 源在 Retina 上是
	// 44 -> 36 设备像素的有采样缩放，比 32px 更经得起看。
	if bounds.Dx() != 44 || bounds.Dy() != 44 {
		t.Errorf("tray icon size = %dx%d, want 44x44", bounds.Dx(), bounds.Dy())
	}

	rgba, ok := img.(*image.NRGBA)
	if !ok {
		t.Fatalf("tray icon decoded as %T, want *image.NRGBA", img)
	}

	opaque := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, a := rgba.At(x, y).RGBA()
			if a == 0 {
				continue
			}
			opaque++
			if r != 0 || g != 0 || b != 0 {
				t.Errorf("pixel (%d,%d) = %d,%d,%d, want pure black", x, y, r, g, b)
			}
		}
	}
	total := bounds.Dx() * bounds.Dy()
	ratio := float64(opaque) / float64(total)
	// 环身加两个箭头占画面的两成上下。低于 15% 说明环太细，22px 下会断；
	// 高于 40% 说明糊成了一团。
	if ratio < 0.15 || ratio > 0.40 {
		t.Errorf("tray icon coverage = %.1f%%, want 15%%..40%%", ratio*100)
	}

	// 环的左右两侧在垂直中线上有内容（弧身），四角留空。
	for _, p := range []image.Point{
		{X: bounds.Min.X, Y: bounds.Min.Y},
		{X: bounds.Max.X - 1, Y: bounds.Min.Y},
		{X: bounds.Min.X, Y: bounds.Max.Y - 1},
		{X: bounds.Max.X - 1, Y: bounds.Max.Y - 1},
	} {
		if _, _, _, a := rgba.At(p.X, p.Y).RGBA(); a != 0 {
			t.Errorf("corner (%d,%d) is not transparent", p.X, p.Y)
		}
	}
	mid := bounds.Min.Y + bounds.Dy()/2
	for _, x := range []int{bounds.Min.X + 4, bounds.Max.X - 5} {
		if _, _, _, a := rgba.At(x, mid).RGBA(); a == 0 {
			t.Errorf("ring body missing at (%d,%d): the mark has no left/right arc", x, mid)
		}
	}
}

// Dock 图标与应用图标同源，是彩色的；托盘图标是纯黑的 template。
// 这两者搞混会让 Dock 与菜单栏显示不一致，所以单独断言"必须有彩色像素"。
func TestDockIconIsColoredAppIcon(t *testing.T) {
	raw := dockIcon()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("dock icon is not a decodable PNG: %v", err)
	}
	bounds := img.Bounds()
	// 512：Dock 在 Retina 上是 128pt @2x = 256px，512 留了余量。
	if bounds.Dx() != 512 || bounds.Dy() != 512 {
		t.Errorf("dock icon size = %dx%d, want 512x512", bounds.Dx(), bounds.Dy())
	}

	rgba, ok := img.(*image.NRGBA)
	if !ok {
		t.Fatalf("dock icon decoded as %T, want *image.NRGBA", img)
	}
	colored, opaque := 0, 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, a := rgba.At(x, y).RGBA()
			if a == 0 {
				continue
			}
			opaque++
			if r != g || g != b {
				colored++
			}
		}
	}
	if colored == 0 {
		t.Error("dock icon has no colored pixel: it looks like the black template tray icon")
	}
	// squircle 之外是透明的，图形本身要占画面的大部分。
	ratio := float64(opaque) / float64(bounds.Dx()*bounds.Dy())
	if ratio < 0.4 || ratio > 0.95 {
		t.Errorf("dock icon coverage = %.1f%%, want 40%%..95%%", ratio*100)
	}
}

// Dock 图标必须是应用图标 512 版的同一份渲染。
//
// 图标产物必须与设计留档逐字节一致。
//
// 图标有三份产物：resources/icon.png（访达显示、也是 icns 的源）、
// assets/dock-icon.png（Dock，运行时设置）、assets/tray-icon.png（菜单栏
// template 图标）。它们与留档 design/logo/png/ 下的同名尺寸都由
// design/logo/build_assets.py 从同一张设计稿渲染。
//
// 只更新其中一边，访达、Dock、菜单栏三处就会显示不同的图，而且没有任何检查
// 会报错。这里拿留档做基准逐字节比对，任何一边被单独改过都会被抓到。
func TestShippedIconsMatchDesignArchive(t *testing.T) {
	cases := []struct {
		name      string
		shipped   func() []byte
		reference string
	}{
		{"应用主图", func() []byte { return repoFile(t, "resources", "icon.png") }, "icon-1024.png"},
		{"Dock 图标", dockIcon, "icon-512.png"},
		{"菜单栏图标", trayIcon, "tray-44.png"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reference := filepath.Join("..", "..", "design", "logo", "png", tc.reference)
			want, err := os.ReadFile(reference)
			if err != nil {
				t.Fatalf("read %s: %v", reference, err)
			}
			if got := tc.shipped(); !bytes.Equal(got, want) {
				t.Errorf("产物与留档 %s 不一致：重新跑 python3 design/logo/build_assets.py", tc.reference)
			}
		})
	}
}

// repoFile 读仓库根下的一个文件。测试跑在 internal/desktop/ 里，仓库根在
// 上两级。
func repoFile(t *testing.T, parts ...string) []byte {
	t.Helper()
	path := filepath.Join(append([]string{"..", ".."}, parts...)...)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}
