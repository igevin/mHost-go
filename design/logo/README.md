# mHost 应用图标 · 概念方向

从零设计，**不使用字母/字标表意**：已有其他 M 开头的 App，字母标在一组 App 里会互相稀释。
全部改用概念隐喻 —— 宿主、映射、分岔、关口。

## 怎么改

```bash
cd design/logo
python3 concepts.py                  # 生成 svg/*.svg
for f in svg/app-*.svg; do n=$(basename "$f" .svg); rsvg-convert -w 512 -h 512 "$f" -o "svg/$n.png"; done
chromium --headless --disable-gpu --screenshot=overview.png "file://$PWD/index.html"
```

`concepts.py` 里每个 `glyph_*()` 函数返回一个 SVG 片段，定义在 1024 坐标系内。
`app_svg()` 加 macOS squircle 容器，`tray_svg()` 转成纯黑 template 图标。

## 八个方向

| 代号 | 名称 | 语义 | 判断 |
|---|---|---|---|
| G | 宿主 Host | 主机接出一条映射，绿点 = 生效中 | 最均衡的主图标候选 |
| I | 关口 Gateway | 一道拱门，门里亮着光 | 气质最好，适合品牌主视觉 |
| H | 分岔 Fork | 一条线分成两条路 | 动感好，但代理工具联想明显 |
| A | 行 Rows | hosts 的每一行是一组映射 | 语义最贴，像通用列表图标 |
| B | 指路 Redirect | 名字被指向一个地址 | 剪影独特，有 VPN 联想风险 |
| F | 树 Tree | 一个域名解析到多个 IP | DNS 原生语言，偏工具感 |
| E | 环 Loop | Apply/Rollback 是同一个循环 | 几何最干净，撞脸风险大 |
| C | 双槽 Switch | 两个 profile 之间切换 | 命中核心动作，32px 糊 |

## 落地约束

- **应用图标**：mygo 从 `resources/icon.png` 自动取图标并转 `.icns`（`pngToICNS` 出 ic11/ic12/ic07/ic13/ic08/ic14/ic09/ic10）。
  源图给 1024×1024 即可，其余尺寸由 mygo 缩放。
- **托盘图标**：`internal/desktop/icon.go` 现在是代码里画的 PNG，`IconIsTemplate: true`。
  macOS template 图标必须是纯黑 + alpha，系统自己反色适配明暗菜单栏。当前三条横线要换掉。
- **尺寸**：Finder 图标最小渲染到 16px；菜单栏托盘实际只有 18pt 左右，带描边或细节的方案在小尺寸会糊成一团。
- **绿色**：`#22c55e` 取自 UI 的 `theme.Success`，和「Active profile」状态点同源，语义一致。
- **托盘配色**：template 图标必须全单色（`tray_svg()` 会把绿色一并转黑），彩色版只用于应用图标。
