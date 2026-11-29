# mHost 应用图标 · 概念方向

从零设计的六个方向，参考的是 mHost-go 自己的产品语义，不是历史上游版本。

## 怎么改

```bash
cd design/logo
python3 concepts.py                  # 生成 svg/*.svg
for f in svg/app-*.svg; do n=$(basename "$f" .svg); rsvg-convert -w 1024 -h 512 "$f" -o "svg/$n.png"; done
chromium --headless --disable-gpu --screenshot=overview.png "file://$PWD/index.html"
```

`concepts.py` 里每个 `glyph_*()` 函数返回一个 SVG 片段，定义在 1024 坐标系内。
`app_svg()` 加 macOS squircle 容器，`tray_svg()` 转成纯黑 template 图标。

## 六个方向

| 代号 | 名称 | 语义 | 判断 |
|---|---|---|---|
| A | 行 Rows | hosts 的每一行是一组映射，绿点 = Active | 语义最贴合，但像通用列表图标 |
| B | 指路 Redirect | 名字被指向一个地址 | 剪影最独特，有 VPN 联想风险 |
| C | 双槽 Switch | 两个 profile 之间切换 | 命中核心动作，32px 糊 |
| D | M 字 Monogram | m 的三条腿落在三个节点上 | 唯一能当图标 + 字标用 |
| E | 环 Loop | Apply/Rollback 是同一个循环 | 几何最干净，撞脸风险大 |
| F | 树 Tree | 一个域名解析到多个 IP | DNS 原生语言，偏工具感 |

## 落地约束

- **应用图标**：mygo 从 `resources/icon.png` 自动取图标并转 `.icns`（`pngToICNS` 出 ic11/ic12/ic07/ic13/ic08/ic14/ic09/ic10）。
  源图给 1024×1024 即可，其余尺寸由 mygo 缩放。
- **托盘图标**：`internal/desktop/icon.go` 现在是代码里画的 PNG，`IconIsTemplate: true`。
  macOS template 图标必须是纯黑 + alpha，系统自己反色适配明暗菜单栏。当前三条横线要换掉。
- **尺寸**：Finder 图标最小渲染到 16px；菜单栏托盘实际只有 18pt 左右，带描边或细节的方案在小尺寸会糊成一团。
- **绿色**：`#22c55e` 取自 UI 的 `theme.Success`，和「Active profile」状态点同源，语义一致。
