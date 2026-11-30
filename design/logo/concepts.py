#!/usr/bin/env python3
"""mHost 应用图标概念稿生成器。

从零设计，不参考历史版本。输出每个概念的两份素材：
  - app-<name>.svg    1024 画布 + macOS 风格 squircle 容器（应用图标）
  - tray-<name>.svg   透明背景黑色单色（托盘 template 图标，18pt 网格）

画布按 macOS 应用图标规范：1024x1024，容器为 824x824 的 superellipse，
四周留 100px 边距。字形几何全部定义在 1024 坐标系内。

SVG 是生成物，不入库（.gitignore 挡着）：这个文件才是几何的唯一真相，
SVG 只是喂给 rsvg-convert 的中间格式。改动设计改这里，然后跑
build_assets.py 重新渲染。

早先还有第三份 light-<name>.svg（浅色背景单色标记），用来判断剪影和留白。
方向定稿之后它就没用了——留着只会让 svg/ 多出 13 个没人引用的文件，
所以已经停掉。
"""

import math
import os

OUT = os.path.dirname(os.path.abspath(__file__))
SVG_DIR = os.path.join(OUT, "svg")

WHITE = "#ffffff"
DIM = "#ffffff"  # 占位，半透明白在浅底上会消失
GREEN = "#22c55e"  # 与 UI theme.Success 同族：Active 状态色
INK = "#000000"

GRAD_TOP = "#4f93f9"
GRAD_BOTTOM = "#1d4ed8"


def squircle_path(cx=512, cy=512, a=412, n=5.0, steps=180):
    """macOS 风格的 superellipse 路径（n=5 接近 Apple 的实际形状）。"""
    pts = []
    for i in range(steps):
        t = 2 * math.pi * i / steps
        ct, st = math.cos(t), math.sin(t)
        x = cx + a * math.copysign(abs(ct) ** (2 / n), ct)
        y = cy + a * math.copysign(abs(st) ** (2 / n), st)
        pts.append((x, y))
    d = "M %.2f %.2f " % pts[0]
    d += " ".join("L %.2f %.2f" % p for p in pts[1:])
    return d + " Z"


def app_svg(glyph):
    return f"""<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024" viewBox="0 0 1024 1024">
  <defs>
    <linearGradient id="bg" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0" stop-color="{GRAD_TOP}"/>
      <stop offset="1" stop-color="{GRAD_BOTTOM}"/>
    </linearGradient>
  </defs>
  <path d="{squircle_path()}" fill="url(#bg)"/>
  {glyph}
</svg>
"""


def tray_svg(glyph):
    """macOS template 图标：纯黑 + alpha，系统按需着色。

    彩色和半透明一律转为黑色 / 黑色半透明。
    """
    g = glyph.replace(WHITE, "#000000")
    g = g.replace("rgba(255,255,255,0.45)", "rgba(0,0,0,0.45)")
    g = g.replace(GREEN, "#000000")
    return f"""<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024" viewBox="0 0 1024 1024">
  {g}
</svg>
"""


def tray_svg_ring(glyph):
    """环形结构的托盘版：去掉中心点。

    菜单栏只有约 18pt，环形图标里的中心点会和环身粘连成一团灰。
    去掉中心点后只剩两段带箭头的弧，双向语义依然读得出来。
    """
    g = glyph.replace(WHITE, "#000000")
    g = g.replace("rgba(255,255,255,0.45)", "rgba(0,0,0,0.45)")
    # 删掉所有圆形（中心点），保留弧带和箭头
    g = "\n".join(
        line for line in g.split("\n")
        if "<circle" not in line
    )
    return f"""<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024" viewBox="0 0 1024 1024">
  {g}
</svg>
"""


def arrow_right(x, y, size=52, fill=WHITE, stroke=26):
    """朝右的圆角箭头三角形，锚点在 (x, y) 的箭尖位置。"""
    return (
        f'<path d="M {x - size:.1f} {y - size:.1f} L {x + 6:.1f} {y:.1f} '
        f'L {x - size:.1f} {y + size:.1f} Z" fill="{fill}" '
        f'stroke="{fill}" stroke-width="{stroke}" stroke-linejoin="round"/>'
    )


# ---------------------------------------------------------------- 概念定义

def glyph_rows():
    """A「行」：hosts 文件的行，激活的那一行用绿色点标记。

    语义：一份 hosts 是一组映射；当前生效的是其中一行。
    """
    parts = []
    rows = [(340, 656, False), (512, 812, True), (684, 588, False)]
    for y, end, active in rows:
        dot_fill = GREEN if active else "rgba(255,255,255,0.45)"
        bar_fill = WHITE if active else "rgba(255,255,255,0.45)"
        parts.append(f'<circle cx="268" cy="{y}" r="42" fill="{dot_fill}"/>')
        parts.append(
            f'<rect x="356" y="{y - 27}" width="{end - 356}" height="54" rx="27" fill="{bar_fill}"/>'
        )
    return "\n  ".join(parts)


def glyph_redirect():
    """B「指路」：域名节点沿折线指向目标，方向明确。

    语义：名字 -> 地址，hosts 的本质动作。
    """
    parts = [
        '<circle cx="252" cy="712" r="58" fill="%s"/>' % WHITE,
        '<path d="M 252 644 L 252 500 Q 252 400 352 400 L 560 400" '
        'stroke="%s" stroke-width="78" fill="none" stroke-linecap="round"/>' % WHITE,
        arrow_right(660, 400, 56),
    ]
    return "\n  ".join(parts)


def glyph_switch():
    """C「双槽」：两个 hosts 档位 + 双向箭头。

    语义：Profile 切换，是这个 app 的核心动作。
    """
    parts = [
        '<rect x="176" y="204" width="276" height="276" rx="68" fill="none" stroke="%s" stroke-width="40"/>' % WHITE,
        '<rect x="176" y="544" width="276" height="276" rx="68" fill="%s"/>' % WHITE,
        '<path d="M 580 720 L 580 372" stroke="%s" stroke-width="44" stroke-linecap="round"/>' % WHITE,
        '<path d="M 580 372 L 512 486 L 648 486 Z" fill="%s" stroke="%s" stroke-width="24" stroke-linejoin="round"/>'
        % (WHITE, WHITE),
        '<path d="M 740 372 L 740 720" stroke="%s" stroke-width="44" stroke-linecap="round"/>' % WHITE,
        '<path d="M 740 720 L 672 606 L 808 606 Z" fill="%s" stroke="%s" stroke-width="24" stroke-linejoin="round"/>'
        % (WHITE, WHITE),
    ]
    return "\n  ".join(parts)



def glyph_loop():
    """E「环」：回环箭头 + 中心节点。

    语义：Apply / Rollback 的可逆循环，管理的是同一个主机。
    """
    r = 250
    a0, a1 = 62, 292  # 缺口在右侧，留出箭头空间
    p1 = (512 + r * math.cos(math.radians(a0)), 512 + r * math.sin(math.radians(a0)))
    p2 = (512 + r * math.cos(math.radians(a1)), 512 + r * math.sin(math.radians(a1)))
    # 角度增大方向（顺时针视觉）的切线 = (-sin, cos)
    tx, ty = -math.sin(math.radians(a1)), math.cos(math.radians(a1))
    tip = (p2[0] + tx * 56, p2[1] + ty * 56)
    ang = math.degrees(math.atan2(ty, tx))
    parts = [
        '<path d="M %.1f %.1f A %d %d 0 1 1 %.1f %.1f" stroke="%s" '
        'stroke-width="92" fill="none" stroke-linecap="round"/>'
        % (p1[0], p1[1], r, r, p2[0], p2[1], WHITE),
        '<g transform="rotate(%.1f %.1f %.1f)">%s</g>'
        % (ang, tip[0], tip[1], arrow_right(tip[0], tip[1], 50)),
        '<circle cx="512" cy="512" r="54" fill="%s"/>' % WHITE,
    ]
    return "\n  ".join(parts)


def glyph_tree():
    """F「树」：一个域名节点向下解析到多个 IP。

    语义：名字 -> 地址的树状解析，也是 DNS 的图形语言。
    """
    parts = [
        '<circle cx="512" cy="268" r="62" fill="%s"/>' % WHITE,
        '<path d="M 512 330 L 512 404 M 300 512 L 724 512 M 300 512 L 300 596 M 724 512 L 724 596" '
        'stroke="%s" stroke-width="46" fill="none" stroke-linecap="round"/>' % WHITE,
        '<circle cx="300" cy="726" r="62" fill="%s"/>' % WHITE,
        '<circle cx="724" cy="726" r="62" fill="rgba(255,255,255,0.45)"/>',
    ]
    return "\n  ".join(parts)


def glyph_tree_solid():
    """F2「树-实」：把树的连线加粗、节点做实心，撑住小尺寸。

    22px 下原来的细线版本会糊成一团，这一版加粗到能在菜单栏读出结构。
    根节点与主干留出空隙，避免连成一根钉子。
    """
    parts = [
        '<path d="M 512 348 L 512 440 M 316 554 L 708 554 M 316 554 L 316 638 M 708 554 L 708 638" '
        'stroke="%s" stroke-width="68" fill="none" stroke-linecap="round"/>' % WHITE,
        '<circle cx="512" cy="248" r="82" fill="%s"/>' % WHITE,
        '<circle cx="316" cy="718" r="82" fill="%s"/>' % WHITE,
        '<circle cx="708" cy="718" r="82" fill="rgba(255,255,255,0.45)"/>',
    ]
    return "\n  ".join(parts)


def glyph_rows_solid():
    """A2「行-实」：把行加粗，激活行做满，给列表形态加辨识度。

    原版细横线在 22px 下会退化成模糊条纹，这一版笔画加粗。
    """
    parts = []
    rows = [(326, 632, False), (512, 800, True), (698, 560, False)]
    for y, end, active in rows:
        bar_fill = WHITE if active else "rgba(255,255,255,0.5)"
        dot_fill = GREEN if active else "rgba(255,255,255,0.5)"
        parts.append(f'<circle cx="252" cy="{y}" r="48" fill="{dot_fill}"/>')
        parts.append(
            f'<rect x="348" y="{y - 34}" width="{end - 348}" height="68" rx="34" fill="{bar_fill}"/>'
        )
    return "\n  ".join(parts)



def glyph_host():
    """G「宿主」：一台主机接出一条映射，当前生效的那条被点亮。

    语义：Host = 被管理的那台机器；主机连出去的指向里，
    当前生效的是绿色那条。回避字母表意。
    """
    parts = [
        '<rect x="152" y="300" width="320" height="320" rx="78" fill="none" stroke="%s" stroke-width="58"/>' % WHITE,
        '<path d="M 472 460 L 646 460" stroke="%s" stroke-width="52" stroke-linecap="round"/>' % WHITE,
        '<circle cx="716" cy="460" r="74" fill="%s"/>' % GREEN,
    ]
    return "\n  ".join(parts)


def glyph_fork():
    """H「分岔」：一条线分成两条路，一条被点亮。

    语义：同一个域名可以走两条路（直连 / 代理），
    当前生效的是其中一条。
    """
    parts = [
        '<circle cx="268" cy="512" r="74" fill="%s"/>' % WHITE,
        '<path d="M 342 512 L 420 512" stroke="%s" stroke-width="58" stroke-linecap="round"/>' % WHITE,
        # 两条分支从同一点散开；亮的那条一直画进绿点中心，避免脱节
        '<path d="M 420 512 L 700 272" stroke="%s" stroke-width="58" stroke-linecap="round"/>' % WHITE,
        '<path d="M 420 512 L 700 752" stroke="%s" stroke-width="58" '
        'stroke-linecap="round" opacity="0.42"/>' % WHITE,
        '<circle cx="700" cy="272" r="76" fill="%s"/>' % GREEN,
        '<circle cx="700" cy="752" r="76" fill="rgba(255,255,255,0.42)"/>',
    ]
    return "\n  ".join(parts)


def glyph_port():
    """I「端口」：一道拱门，门里亮着光。

    语义：/etc/hosts 是本机网络流量的关口，
    这里在决定从哪扇门出去。
    """
    parts = [
        '<path d="M 296 764 L 296 412 A 216 216 0 0 1 728 412 L 728 764" '
        'stroke="%s" stroke-width="60" fill="none" stroke-linecap="round"/>' % WHITE,
        '<path d="M 206 764 L 818 764" stroke="%s" stroke-width="60" stroke-linecap="round"/>' % WHITE,
        '<circle cx="512" cy="566" r="78" fill="%s"/>' % GREEN,
    ]
    return "\n  ".join(parts)




def tapered_arc(cx, cy, r, a0_deg, a1_deg, w_start, w_end, fill=WHITE,
                arrow_from=0.80, arrow_len=0.20):
    """一条圆环带，末端收成一个短促的箭头。

    宽度不是全程渐变：环身保持等宽，只在最后 arrow_len 比例的区间里
    快速收窄成箭头尖。渐变全程会变成羽毛状，没有箭头的样子。
    """
    a0, a1 = math.radians(a0_deg), math.radians(a1_deg)
    steps = 96
    outer, inner = [], []
    for i in range(steps + 1):
        t = i / steps
        a = a0 + (a1 - a0) * t
        # 末端区间内从 w_start 快速收到 w_end，其余保持等宽
        if t <= arrow_from:
            w = w_start
        else:
            k = (t - arrow_from) / max(arrow_len, 1e-6)
            w = w_start + (w_end - w_start) * (k ** 0.55)
        w /= 2.0
        ca, sa = math.cos(a), math.sin(a)
        outer.append((cx + (r + w) * ca, cy + (r + w) * sa))
        inner.append((cx + (r - w) * ca, cy + (r - w) * sa))
    # 末端内外侧收敛到同一点，闭合成实心箭头
    tipx, tipy = (outer[-1][0] + inner[-1][0]) / 2.0, (outer[-1][1] + inner[-1][1]) / 2.0
    outer[-1] = (tipx, tipy)
    inner[-1] = (tipx, tipy)
    d = "M %.1f %.1f " % outer[0]
    d += " ".join("L %.1f %.1f" % p for p in outer[1:])
    d += " ".join("L %.1f %.1f" % p for p in reversed(inner[1:]))
    return d + " Z"


def arc_with_arrow(cx, cy, r, a0_deg, a1_deg, width, fill=WHITE,
                   head_len=0.66, head_half=0.74, head_back=0.20, soften=12):
    """等宽弧带 + 外张三角箭头，组成一个方向明确的回转箭头。

    构造要点（都踩过坑）：
    - 箭头必须"底边比弧身宽"。底边和弧身一样宽时，轮廓只是一条渐细的
      楔形，读起来像豁口而不是箭头；底边更宽才有肩，视线才抓得到箭头。
    - 底边要往弧身里压一小段（head_back），否则箭头和弧带之间会裂开。
    - 尖端沿切线外伸 head_len 倍带宽。伸得太短会变成"戳出去的尖刺"。

    箭头底边中心在弧末端切线方向上回退 head_back 处，垂直方向半宽 head_half。
    """
    a0, a1 = math.radians(a0_deg), math.radians(a1_deg)
    # 弧末端切线（角度增大方向）= (-sin a, cos a)
    tx, ty = -math.sin(a1), math.cos(a1)
    px, py = -ty, tx  # 垂直方向
    ex, ey = cx + r * math.cos(a1), cy + r * math.sin(a1)

    half = width * head_half
    base = (ex - tx * width * head_back, ey - ty * width * head_back)
    tip = (ex + tx * width * head_len, ey + ty * width * head_len)
    b1 = (base[0] + px * half, base[1] + py * half)
    b2 = (base[0] - px * half, base[1] - py * half)

    parts = [
        '<path d="M %.1f %.1f A %d %d 0 0 1 %.1f %.1f" stroke="%s" '
        'stroke-width="%d" fill="none" stroke-linecap="butt"/>'
        % (cx + r * math.cos(a0), cy + r * math.sin(a0), r, r, ex, ey, fill, width),
        '<path d="M %.1f %.1f L %.1f %.1f L %.1f %.1f Z" fill="%s" stroke="%s" '
        'stroke-width="%d" stroke-linejoin="round"/>'
        % (tip[0], tip[1], b1[0], b1[1], b2[0], b2[1], fill, fill, soften),
    ]
    return "\n  ".join(parts)



def glyph_loop_dual():
    """E4「环-双」：断成两段的双向圆弧，两段各收出一个箭头。

    单箭头圆环 = 系统的"刷新"。双箭头圆弧读作"两个方向来回"，
    正好是 Apply / Rollback 的可逆语义，且不是任何系统符号。
    """
    r = 244
    parts = [
        '<path d="%s" fill="%s"/>'
        % (tapered_arc(512, 512, r, 194, 346, 86, 10, arrow_from=0.86, arrow_len=0.14), WHITE),
        '<path d="%s" fill="%s"/>'
        % (tapered_arc(512, 512, r, 14, 166, 86, 10, arrow_from=0.86, arrow_len=0.14), WHITE),
        '<circle cx="512" cy="512" r="72" fill="%s"/>' % GREEN,
    ]
    return "\n  ".join(parts)


def glyph_loop_dual_refined():
    """E5「环-双-精」：E4 的细化版。

    E4 的问题是缺口太窄（28°），箭头塞进去之后和另一段弧几乎接上。
    这一版把缺口放宽到 62°、箭头收窄、中心点缩小，各元素留出呼吸空间。
    箭头改用"等宽弧带 + 独立三角"的构造，方向明确。
    """
    r = 244
    parts = [
        # 上段：194° -> 344°（跨过顶部），箭头在末端指向右下
        arc_with_arrow(512, 512, r, 194, 344, 84),
        # 下段：14° -> 164°（跨过底部），箭头在末端指向左上
        arc_with_arrow(512, 512, r, 14, 164, 84),
        '<circle cx="512" cy="512" r="62" fill="%s"/>' % GREEN,
    ]
    return "\n  ".join(parts)


def glyph_loop_spiral():
    """E6「环-旋」：两段不等长的弧，缺口斜向相对，读起来是一个旋转。

    上一版两段弧几乎等长、缺口极窄，箭头会顶到另一段的端头；
    这一版把长弧收成 170°、短弧 130°，两个缺口都留到 30°，
    箭头有地方落脚，斜向相对的缺口又把视线推成旋转。

    半径 270 / 环带 92：图形占 squircle 宽度的 77%，在 Dock 和访达里
    既有分量又不贴边（更小的 r=244 缩在蓝方块里显 timid）。
    """
    r = 270
    parts = [
        # 长弧：215° -> 25°（跨过顶部），箭头指向右下
        arc_with_arrow(512, 512, r, 215, 25, 92),
        # 短弧：55° -> 185°（跨过底部），箭头指向左上
        arc_with_arrow(512, 512, r, 55, 185, 92),
        '<circle cx="512" cy="512" r="92" fill="%s"/>' % GREEN,
    ]
    return "\n  ".join(parts)


def glyph_loop_spiral_tray():
    """E6 的托盘版：同一套造型，但加粗环身、放大半径、缺口放宽。

    菜单栏只有 18pt，直接把应用图标缩下去会糊成一团黑环。
    这里把环带从 84 加粗到 150、半径从 244 放大到 370、缺口从 30° 放宽到 40°，
    箭头的相对尺寸不变，于是 22px 下仍然读得出"两个方向在转"。
    中心点去掉：环形结构里的小圆点在菜单栏会与环身粘连。
    """
    r = 370
    parts = [
        arc_with_arrow(512, 512, r, 220, 20, 150),
        arc_with_arrow(512, 512, r, 60, 180, 150),
    ]
    return "\n  ".join(parts)


CONCEPTS = {
    "a-rows": ("A 行 / Rows", glyph_rows),
    "a2-rows-solid": ("A2 行-实 / Rows solid", glyph_rows_solid),
    "b-redirect": ("B 指路 / Redirect", glyph_redirect),
    "c-switch": ("C 双槽 / Switch", glyph_switch),
    "e-loop": ("E 环 / Loop", glyph_loop),
    "e4-loop-dual": ("E4 环-双 / Loop dual", glyph_loop_dual),
    "e5-loop-dual-refined": ("E5 环-双-精 / Loop dual refined", glyph_loop_dual_refined),
    "e6-loop-spiral": ("E6 环-旋 / Loop spiral", glyph_loop_spiral),
    "f-tree": ("F 树 / Tree", glyph_tree),
    "f2-tree-solid": ("F2 树-实 / Tree solid", glyph_tree_solid),
    "g-keys": ("G 宿主 / Host", glyph_host),
    "h-fork": ("H 分岔 / Fork", glyph_fork),
    "i-port": ("I 端口 / Port", glyph_port),
}

# 环形结构在菜单栏尺寸下中心点会和环身粘连，托盘版去掉中心点。
RING_SLUGS = {"e5-loop-dual-refined"}

# 有些方向在菜单栏尺寸下需要单独画一套加粗版，而不是缩小应用图标。
# 值是生成托盘图形的函数。
TRAY_OVERRIDES = {
    "e6-loop-spiral": glyph_loop_spiral_tray,
}


def main():
    os.makedirs(SVG_DIR, exist_ok=True)
    keep = set()
    for slug, (label, fn) in CONCEPTS.items():
        g = fn()
        with open(os.path.join(SVG_DIR, f"app-{slug}.svg"), "w") as f:
            f.write(app_svg(g))
        keep.add("app-%s.svg" % slug)
        override = TRAY_OVERRIDES.get(slug)
        if override is not None:
            tray = tray_svg(override())
        elif slug in RING_SLUGS:
            tray = tray_svg_ring(g)
        else:
            tray = tray_svg(g)
        with open(os.path.join(SVG_DIR, f"tray-{slug}.svg"), "w") as f:
            f.write(tray)
        keep.add("tray-%s.svg" % slug)
        print("wrote", slug)

    # 已经下线的概念留下的 SVG 要删掉。留着的话，页面要是还引用着那个旧名字，
    # 构建脚本会拿旧设计渲染出旧图，而不是报错说源不存在——真相被生成物顶替了。
    # 同目录下的 PNG 不归这里管（那些是 build_assets.py 渲染出来的产物）。
    for name in sorted(os.listdir(SVG_DIR)):
        if name.endswith(".svg") and name not in keep:
            os.remove(os.path.join(SVG_DIR, name))
            print("removed stale", name)


if __name__ == "__main__":
    main()
