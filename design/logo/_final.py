#!/usr/bin/env python3
"""成品展示图：应用图标各尺寸 + 菜单栏托盘图标（浅底/深底）。"""
import os

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
PNG = os.path.join(HERE, "png")
OUT = os.path.join(HERE, "final.png")

html = f"""<!DOCTYPE html><html><head><meta charset="utf-8"><style>
body{{margin:0;padding:44px 52px;background:#ffffff;
     font:14px/1.6 -apple-system,"PingFang SC","Helvetica Neue",sans-serif;color:#18181b}}
h1{{font-size:26px;letter-spacing:-0.02em;margin:0 0 4px}}
.sub{{color:#71717a;margin:0 0 30px}}
.sec{{font-size:12px;letter-spacing:.08em;text-transform:uppercase;color:#a1a1aa;margin:0 0 12px}}
.row{{display:flex;align-items:flex-end;gap:26px;margin-bottom:30px}}
figure{{margin:0;text-align:center}}
figcaption{{font-size:11px;color:#71717a;margin-top:8px}}
.trayrow{{display:flex;gap:34px}}
.bar{{background:#f4f4f5;border:1px solid #e4e4e7;border-radius:12px;padding:14px 18px;display:flex;gap:20px;align-items:center}}
.darkbar{{background:#1c1c1e;border:1px solid #2c2c2e;border-radius:12px;padding:14px 18px;display:flex;gap:20px;align-items:center}}
.darkbar img{{filter:invert(1)}}
.note{{margin-top:26px;padding:16px 18px;background:#eff6ff;border:1px solid #bfdbfe;border-radius:10px;color:#1e40af;font-size:13px}}
</style></head><body>
<h1>mHost 应用图标 · E6「环-旋」</h1>
<p class="sub">两段不等长的弧，缺口斜向相对，一个旋转。绿点 = 当前生效的 host。</p>

<p class="sec">应用图标</p>
<div class="row">
  <figure><img src="png/icon-1024.png" width="200"><figcaption>1024</figcaption></figure>
  <figure><img src="png/icon-256.png" width="120"><figcaption>256</figcaption></figure>
  <figure><img src="png/icon-128.png" width="88"><figcaption>128</figcaption></figure>
  <figure><img src="png/icon-64.png" width="64"><figcaption>64</figcaption></figure>
  <figure><img src="png/icon-32.png" width="32"><figcaption>32</figcaption></figure>
  <figure><img src="png/icon-16.png" width="16"><figcaption>16</figcaption></figure>
</div>

<p class="sec">菜单栏托盘图标 · macOS template（44px 源，18pt 显示）</p>
<div class="trayrow">
  <div class="bar">
    <img src="png/tray-44.png" width="44">
    <img src="png/tray-44.png" width="22">
    <span style="color:#71717a">浅色菜单栏</span>
  </div>
  <div class="darkbar">
    <img src="png/tray-44.png" width="44">
    <img src="png/tray-44.png" width="22">
    <span style="color:#a1a1aa">深色菜单栏（系统自动反色）</span>
  </div>
</div>

<div class="note">
<b>为什么托盘版要单独画</b>：菜单栏只有 18pt，把应用图标缩下去会糊成一团黑环。
托盘版把环带从 92 加粗到 150、半径从 270 放大到 370、缺口从 30° 放宽到 40°，
并去掉中心点（环形结构里的小圆点在菜单栏会与环身粘连）。
</div>
</body></html>"""

open(os.path.join(HERE, "_final.html"), "w").write(html)
print(os.path.join(HERE, "_final.html"))
