#!/usr/bin/env python3
"""从概念稿产出 mHost 的成品图标资源。

一条命令跑完：

    python3 design/logo/build_assets.py

产出：
  resources/icon.png                  1024x1024 应用图标（mygo 自动识别）
  resources/AppIcon.icns              手工封装的多尺寸 icns（macos.icon 用它）
  internal/desktop/assets/tray-icon.png  菜单栏 template 图标（纯黑 + alpha）
  design/logo/png/                    各尺寸 PNG，供预览与留档
  design/logo/svg/*.png               对比页预览图（按 index.html 的引用渲染）

design/logo/svg/ 下的 SVG 是中间格式，不入库：几何的唯一真相是
concepts.py，SVG 只是喂给 rsvg-convert 的输入。渲染完的 PNG 才进仓库。

macOS 的 iconutil/sips 本机没有，icns 按 Apple 的容器格式手写：
'icns' + 总长度，随后每项是 类型(4) + 长度(4, 含头) + 数据。
"""

import os
import re
import struct
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
SVG_DIR = os.path.join(HERE, "svg")
PNG_DIR = os.path.join(HERE, "png")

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


# 对比页主图与菜单栏实尺寸预览的默认像素尺寸。文件名带 -<数字> 后缀的
# 用后缀里的数字（app-xxx-32.png 就是 32px）。
PREVIEW_BASE_SIZE = {
    "app": 512,
    "tray": 22,
}


def _resolve_preview(stem):
    """把 "app-e6-loop-spiral-32" 拆成 (kind, slug, size, 源 svg 相对路径)。

    结尾的 -<数字> 看着像尺寸，但它也可能属于 slug 本身。所以两种读法都试，
    取能对上源 SVG 的那种：既不怕 slug 以数字结尾，也不会把尺寸认错。
    """
    readings = []
    m = re.match(r"^(.*)-(\d+)$", stem)
    if m:
        readings.append((m.group(1), int(m.group(2))))
    readings.append((stem, None))

    for base, size in readings:
        for kind in ("app", "tray"):
            if not base.startswith(kind + "-"):
                continue
            slug = base[len(kind) + 1:]
            svg_rel = "svg/%s-%s.svg" % (kind, slug)
            if not os.path.exists(os.path.join(HERE, svg_rel)):
                continue
            if size is None:
                size = PREVIEW_BASE_SIZE[kind]
            return kind, slug, size, svg_rel
    raise SystemExit("预览图 %s 找不到对应的源 SVG" % stem)


def preview_targets():
    """从对比页的 HTML 引用反推要渲染哪些预览图。

    返回 (png 相对路径, 源 svg 相对路径, 像素尺寸) 三元组列表。

    这里刻意不维护"每个概念该出哪几张图"的手工清单：清单和页面一旦对不上，
    轻则对比页破图，重则仓库里躺着一堆没人引用的死文件——正是 #60 要收拾的
    那些东西。让页面当唯一真相，scripts/verify-design-assets.sh 再兜一层。
    """
    targets = []
    seen = set()
    for name in sorted(os.listdir(HERE)):
        if not name.endswith(".html"):
            continue
        with open(os.path.join(HERE, name), encoding="utf-8") as f:
            content = f.read()
        for ref in sorted(set(re.findall(r'(?:src|href)="([^"]+)"', content))):
            if not ref.startswith("svg/") or not ref.endswith(".png"):
                continue
            if ref in seen:
                continue
            seen.add(ref)
            stem = os.path.basename(ref)[:-len(".png")]
            _, _, size, svg_rel = _resolve_preview(stem)
            targets.append((ref, svg_rel, size))
    return targets


def render_previews(targets):
    """对比页用的预览渲染。

    也放在这里，是为了让"改设计 -> 跑一条命令 -> 页面与资源同步"成立。
    预览图不进成品资源，只服务于 design/logo/index.html。
    """
    for png_rel, svg_rel, size in targets:
        render(os.path.join(HERE, svg_rel), size, os.path.join(HERE, png_rel))


def cleanup_previews(targets):
    """删掉 svg/ 下已经没人引用的旧预览 PNG。

    砍掉一个概念、或页面改了引用之后，旧 PNG 就成了没人用的死文件。留着
    的话要么靠人手 git rm，要么让 CI 的死文件检查一直报错。顺手删掉，
    "改设计 -> 跑一条命令 -> 页面与资源同步"才真的成立。

    只动 PNG：同目录下的 SVG 是渲染输入（且不入库），不能碰。
    """
    keep = {os.path.abspath(os.path.join(HERE, png_rel)) for png_rel, _, _ in targets}
    for name in sorted(os.listdir(SVG_DIR)):
        if not name.endswith(".png"):
            continue
        path = os.path.abspath(os.path.join(SVG_DIR, name))
        if path in keep:
            continue
        os.remove(path)
        print("removed unused preview svg/%s" % name)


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
    targets = preview_targets()
    render_previews(targets)
    cleanup_previews(targets)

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
