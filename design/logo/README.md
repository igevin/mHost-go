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

## 十四个方向

| 代号 | 名称 | 语义 | 判断 |
|---|---|---|---|
| E5 | 环-双-精 Loop dual refined | 两段弧各带箭头，双向循环 | 推荐：弧完整、箭头方向明确 |
| E6 | 环-旋 Loop spiral | 两段弧错位成 S 形 | 循环感最强，略像 S 形 |
| F2 | 树-实 Tree solid | 域名解析到多个 IP | 加粗后小尺寸成立，DNS 语言 |
| A2 | 行-实 Rows solid | hosts 的每一行是一组映射 | 语义最贴，和现有托盘图标同源 |
| G | 宿主 Host | 主机接出一条映射，绿点 = 生效中 | 均衡的主图标候选 |
| I | 关口 Gateway | 一道拱门，门里亮着光 | 气质最好，适合品牌主视觉 |
| H | 分岔 Fork | 一条线分成两条路 | 动感好，但代理工具联想明显 |
| A | 行 Rows | hosts 的每一行是一组映射 | 语义最贴，像通用列表图标 |
| B | 指路 Redirect | 名字被指向一个地址 | 剪影独特，有 VPN 联想风险 |
| F | 树 Tree | 一个域名解析到多个 IP | DNS 原生语言，偏工具感 |
| E4 | 环-双 Loop dual | 两段双向圆弧 | 缺口太窄，箭头与另一段几乎接上 |
| E | 环 Loop | Apply/Rollback 是同一个循环 | 几何最干净，但就是标准"刷新"符号 |
| E3 | 环-精 Loop refined | 单箭头圆环 | 缺口过大，视觉上像只画了一半 |
| C | 双槽 Switch | 两个 profile 之间切换 | 命中核心动作，32px 糊 |

## 22px 菜单栏实测

原始版本在 macOS 菜单栏实际尺寸（22px）下扫测，结果：

- **F 树**：三个节点糊成一团，细连线完全消失 → 加粗成 F2 后结构立住。
- **A 行**：细横线退化成模糊条纹 → 加粗成 A2 后三行清晰可辨。
- **E 环**：缺口和箭头糊住 → 环身加粗、箭头重做。
- **C 双槽**：仍然不可用（方块与箭头互相粘连）。

### 「环」这一支的迭代

1. **E**（原版）：标准"刷新"符号 —— 一圆环 + 细三角箭头。好看，但撞脸。
2. **E2**：去掉箭头，改成开口向上的 U 形回路。**失败** —— 读起来像马蹄 / 磁铁。
3. **E3**：退回圆形，把箭头和环身做成同一块几何。**失败** —— 缺口过大，
   视觉上像只画了左半边。
4. **E4**：断成两段的双向圆弧。方向定下来了，但缺口只有 28°，
   箭头塞进去之后和另一段弧几乎接上。
5. **E5**：缺口放宽到 62°，箭头改用标准构造 —— 两段弧完整、箭头方向明确。
6. **E6**：两段弧沿圆周错开成 S 形，循环感更强。

### 环形图标的托盘版处理

环形结构在 22px 下，中心点必然和环身粘连成一团灰。
`tray_svg_ring()` 专门给 E5/E6 生成**去掉中心点**的托盘版 ——
只剩两段带箭头的弧，双向语义仍然读得出来。

实现要点（`concepts.py`）：

- `arc_with_arrow()` 是正确的箭头构造：**等宽弧带 + 独立三角箭头**，尖端略微
  越过弧末端。之前试过的"环带末端收窄"不行 —— 内外侧同时收窄得到的是钝楔形，
  读起来是缺口而不是箭头。
- `tapered_arc()` 保留作为历史版本，但如果要用，宽度**不能全程渐变**，
  必须环身等宽、只在末端约 12~14% 区间快速收窄，否则会变成羽毛状。
- 弧末端切线（角度增大方向）= `(-sin a, cos a)`。
- `arc_path()` 用显式三次贝塞尔画弧，避开 SVG `sweep` / `large-arc` 标志位的
  方向坑（这两个标志在屏幕坐标系里很容易搞反）。

复现：

```bash
for f in svg/tray-*.svg; do n=$(basename "$f" .svg); rsvg-convert -w 22 -h 22 "$f" -o "/tmp/$n.png"; done
montage /tmp/tray-*.png -tile 8x1 -geometry +10+10 -background '#d4d4d8' -filter point -resize 600% /tmp/sweep.png
```

## 落地约束

- **应用图标**：mygo 从 `resources/icon.png` 自动取图标并转 `.icns`（`pngToICNS` 出 ic11/ic12/ic07/ic13/ic08/ic14/ic09/ic10）。
  源图给 1024×1024 即可，其余尺寸由 mygo 缩放。
- **圆角要自己画**：Apple 现在推荐"方形无圆角、系统自己遮罩"，但那是 Icon Composer /
  asset catalog 路线。mHost-go 走 mygo 的 `pngToICNS` → `.icns` 路线，系统不遮罩，
  必须自带圆角（mygo 自己的默认图标 `cmd/mygo/init.go:296` 就是内嵌圆角画的）。
  所以设计稿用 1024 画布 + 824 宽的 squircle 容器 + 四周 100px 留白。
- **托盘图标**：`internal/desktop/icon.go` 现在是代码里画的 PNG，`IconIsTemplate: true`。
  macOS template 图标必须是纯黑 + alpha，系统自己反色适配明暗菜单栏。当前三条横线要换掉。
- **尺寸**：Finder 图标最小渲染到 16px；菜单栏托盘实际只有 18pt 左右，带描边或细节的方案在小尺寸会糊成一团。
- **绿色**：`#22c55e` 取自 UI 的 `theme.Success`，和「Active profile」状态点同源，语义一致。
- **托盘配色**：template 图标必须全单色（`tray_svg()` 会把绿色一并转黑），彩色版只用于应用图标。
