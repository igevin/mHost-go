package desktop

import (
	"bytes"
	"image"
	"image/png"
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
