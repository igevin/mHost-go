#!/usr/bin/env python3
"""从概念稿产出 mHost 的成品图标资源。

一条命令跑完：

    python3 design/logo/build_assets.py

产出：
  resources/icon.png                  1024x1024 应用图标（mygo 自动识别）
  resources/AppIcon.icns              手工封装的多尺寸 icns（macos.icon 用它）
  internal/desktop/assets/tray-icon.png  菜单栏 template 图标（纯黑 + alpha）
  design/logo/png/                    各尺寸 PNG，供预览与留档

macOS 的 iconutil/sips 本机没有，icns 按 Apple 的容器格式手写：
'icns' + 总长度，随后每项是 类型(4) + 长度(4, 含头) + 数据。
"""

import os
import struct
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
SVG_DIR = os.path.join(HERE, "svg")
PNG_DIR = os.path.join(HERE, "png")

sys.dont_write_bytecode = True  # 别在 design/logo 下留 __pycache__
sys.path.insert(0, HERE)
import concepts  # noqa: E402

APP_SLUG = "e6-loop-spiral"

# icns 里每种类型对应的像素尺寸。ic11/ic12/ic13/ic14 是 @2x，
# icp4/icp5/icp6 是只支持 PNG 的类型。
ICNS_ENTRIES = [
    ("ic04", 16),
    ("ic05", 32),
    ("ic07", 128),
    ("ic08", 256),
    ("ic09", 512),
    ("ic10", 1024),
    ("ic11", 32),
    ("ic12", 64),
    ("ic13", 256),
    ("ic14", 512),
    ("icp4", 16),
    ("icp5", 32),
    ("icp6", 64),
]

# 留档用的 PNG 尺寸
DOC_SIZES = [16, 32, 64, 128, 256, 512, 1024]

# 菜单栏图标：mygo 把 NSImage 高度固定成 18pt，44px 源在 Retina 上是
# 44 -> 36 设备像素的有采样缩放，比 32px 更经得起看。
TRAY_SIZE = 44

# Dock 图标：运行时用 setApplicationIconImage: 设置（裸可执行文件没有
# .app bundle，Dock 无从取图标）。Dock 在 Retina 上是 128pt @2x = 256px，
# 512 留了余量。
DOCK_SIZE = 512


def render(svg_path, size, out_path):
    subprocess.run(
        ["rsvg-convert", "-w", str(size), "-h", str(size), svg_path, "-o", out_path],
        check=True,
    )
    with open(out_path, "rb") as f:
        return f.read()


def render_previews(slugs):
    """对比页用的预览渲染。

    也放在这里，是为了让"改设计 -> 跑一条命令 -> 页面与资源同步"成立。
    预览图不进成品资源，只服务于 design/logo/index.html。
    """
    for slug in slugs:
        app = os.path.join(SVG_DIR, f"app-{slug}.svg")
        base = os.path.join(SVG_DIR, f"app-{slug}")
        render(app, 512, base + ".png")
        render(app, 128, base + "-128.png")
        render(app, 32, base + "-32.png")
        tray = os.path.join(SVG_DIR, f"tray-{slug}.svg")
        render(tray, 22, os.path.join(SVG_DIR, f"tray-{slug}.png"))


def build_icns(png_by_size):
    body = b""
    for kind, size in ICNS_ENTRIES:
        data = png_by_size[size]
        body += kind.encode("ascii")
        body += struct.pack(">I", len(data) + 8)
        body += data
    out = b"icns" + struct.pack(">I", len(body) + 8) + body
    return out


def main():
    os.makedirs(PNG_DIR, exist_ok=True)
    os.makedirs(os.path.join(ROOT, "resources"), exist_ok=True)
    assets = os.path.join(ROOT, "internal", "desktop", "assets")
    os.makedirs(assets, exist_ok=True)

    # 概念稿先跑一遍，保证 svg/ 里的文件是最新的
    subprocess.run([sys.executable, os.path.join(HERE, "concepts.py")], check=True)
    render_previews(sorted(concepts.CONCEPTS))

    app_svg = os.path.join(SVG_DIR, f"app-{APP_SLUG}.svg")
    tray_svg = os.path.join(SVG_DIR, f"tray-{APP_SLUG}.svg")

    png_by_size = {}
    for size in DOC_SIZES:
        out = os.path.join(PNG_DIR, f"icon-{size}.png")
        png_by_size[size] = render(app_svg, size, out)
        print("png", out)

    # mygo 自动认 resources/icon.png
    icon_png = os.path.join(ROOT, "resources", "icon.png")
    with open(icon_png, "wb") as f:
        f.write(png_by_size[1024])
    print("wrote", icon_png)

    # 手写 icns：macos.icon 直接用它，省掉 mygo 的重采样
    icns = build_icns(png_by_size)
    icns_path = os.path.join(ROOT, "resources", "AppIcon.icns")
    with open(icns_path, "wb") as f:
        f.write(icns)
    print("wrote", icns_path, len(icns), "bytes")

    # 菜单栏 template 图标：纯黑 + alpha，系统自己反色
    tray_png = render(tray_svg, TRAY_SIZE, os.path.join(PNG_DIR, f"tray-{TRAY_SIZE}.png"))
    tray_path = os.path.join(assets, "tray-icon.png")
    with open(tray_path, "wb") as f:
        f.write(tray_png)
    print("wrote", tray_path)

    # Dock 图标：与应用图标同源，只是小一号的彩色版本。
    # 运行时 setApplicationIconImage: 用它，裸可执行文件也有图标。
    dock_png = render(app_svg, DOCK_SIZE, os.path.join(PNG_DIR, f"dock-{DOCK_SIZE}.png"))
    dock_path = os.path.join(assets, "dock-icon.png")
    with open(dock_path, "wb") as f:
        f.write(dock_png)
    print("wrote", dock_path)


if __name__ == "__main__":
    main()
