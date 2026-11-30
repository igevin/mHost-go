# mHost 应用图标

从零设计，**不使用字母/字标表意**：已有其他 M 开头的 App，字母标在一组 App 里会互相稀释。
全部走图形隐喻 —— 宿主、映射、分岔、关口、循环。

**终选：E6「环-旋」** —— 两段不等长的弧，缺口斜向相对，读起来是一个旋转。
语义对应 Apply / Rollback 的可逆循环，适合一个常驻菜单栏的工具。

## 成品资源

| 文件 | 说明 |
|---|---|
| `resources/icon.png` | 1024×1024 应用图标。mygo 自动识别并转 `.icns` |
| `resources/AppIcon.icns` | 手工封装的多尺寸 icns（13 个条目），`mygo.json` 的 `macos.icon` 指向它 |
| `internal/desktop/assets/dock-icon.png` | Dock 图标，512×512 彩色，启动时运行时设置 |
| `internal/desktop/assets/tray-icon.png` | 菜单栏 template 图标，44×44 纯黑 + alpha |
| `design/logo/png/` | 终选各尺寸 PNG（16/32/64/128/256/512/1024）与托盘 44px |

### 目录里什么入库、什么不入库

| 路径 | 内容 | 入库 |
|---|---|---|
| `design/logo/concepts.py` | **几何的唯一真相**，每个 `glyph_*()` 定义 1024 坐标系内的图形 | ✅ |
| `design/logo/svg/*.svg` | `concepts.py` 生成的中间格式，只喂给 `rsvg-convert` | ❌ `.gitignore` |
| `design/logo/svg/*.png` | 对比页预览图，60 张 | ✅ |
| `design/logo/png/*.png` | 终选留档，9 张 | ✅ |
| `design/logo/*.html` | 对比页与成品展示页 | ✅ |

**SVG 不入库是有意的。** 几何写在 `concepts.py` 里，SVG 只是渲染的中间产物；
原先入库的 39 个 SVG（13 个方向 × app/light/tray 三份）会让"改一行几何"在
diff 里变成几百行 SVG 噪音，而这些文件本来也不该手改。跑一次
`build_assets.py` 就重新生成好了。

现在每个方向只出 app + tray 两份 SVG，共 26 个 —— `light-*.svg`（浅色背景单色
标记）方向定稿后没人用了，已经停掉。

`design/logo/png/dock-512.png` 不被任何 HTML 引用，但它是 Dock 图标的留档 ——
`internal/desktop/icon_test.go` 拿它和 `internal/desktop/assets/dock-icon.png`
逐字节比对，所以必须留着。

`design/logo/svg/` 下的 PNG 按 `index.html` 的引用渲染：对比页需要哪几张，
构建脚本就从 HTML 里读出来反推，不另维护一份清单。两边对不上时，
`scripts/verify-design-assets.sh` 会拦下（破图或死文件都跑不掉）。

反推出的那几张之外的旧 PNG，**构建脚本会顺手删掉** —— 砍掉一个概念之后
不用再手工 `git rm`，跑一次命令就干净了（删掉的会出现在 `git status` 里，
跟着提交即可）。

同理，`concepts.py` 会删掉**已经下线的概念**留下的 SVG。留着的话，页面要是
还引用着那个旧名字，构建脚本会拿旧设计渲染出旧图，而不是报错说源不存在。

### 三份图标资源的关系

`icon.png` 是**唯一真相**，其余两份由它生成 —— `build_assets.py` 在同一次运行里
先渲染主图，再把同一张图缩放成各尺寸打包成 icns、再渲染一份 512 的 Dock 图标，
所以三者不会漂移。

为什么三份都留：

- **`AppIcon.icns`** —— mygo 自己的 `pngToICNS` 只产出 8 个条目（ic11/ic12/ic07/
  ic13/ic08/ic14/ic09/ic10），**没有 16×16**（无 ic04/ic05/icp4/icp5/icp6），
  且缩放用的是自己的 box 滤波。手写的 icns 条目更全、缩放质量更好，
  所以 `macos.icon` 指向它。
- **`icon.png`** —— 留给 Windows / Linux 的图标（mygo 从 `c.Icon` 取）。
- **`dock-icon.png`** —— 见下。

确认 `macos.icon` 生效的办法：产物 `Contents/Resources/AppIcon.icns` 与
`resources/AppIcon.icns` 的 md5 相同即说明用的是我们这份；若走 mygo 自动路径，
条目数会是 8 而不是 13。

这条判据已经进了打包校验：`scripts/verify-app-icon.sh` 会在
`scripts/verify-darwin-arm64.sh` 校验每个 app 包时跑一遍，产物里的 icns 与仓库里
那份逐字节不同就拦下来。它的测试在 `scripts/verify-app-icon_test.sh`，CI 的
ubuntu runner 上跑（`plutil` 用替身）。

### Dock 图标为什么要在运行时设

打包后的 `.app` 由 `Info.plist` 的 `CFBundleIconFile` 提供 Dock 图标。
但 `make run`（`go run ./cmd/mhost`）和 `make debug-mhost`（dlv）跑的是
**裸可执行文件**，不在 bundle 里，Dock 无从取图标，只能显示通用占位图。

所以 `internal/desktop/app.go` 在应用就绪时显式设一次：

```go
mygo.App.Dock.SetIcon(dockIcon())
```

这样三种启动方式（`go run` / dlv / 打包后的 `.app`）的 Dock 图标一致。

`internal/desktop/icon_test.go` 里有一条护栏：Dock 图标必须与
`design/logo/png/icon-512.png` **逐字节一致**（两者都是同一张主图的 512 版渲染）。
改了设计只更新其中一份，测试就会失败并提示重跑 `build_assets.py`。

### `resourcesExclude` 必须加

mygo 把自己生成的图标写成 `Contents/Resources/AppIcon.icns`，而 `resources/` 目录里的
内容会作为应用资源拷进同一个位置，同名直接让打包失败：

```
error: resource resources/AppIcon.icns would replace the app's own AppIcon.icns
```

`icon.png` 与 `AppIcon.icns` 都是构建输入、不是应用资源，用 `resourcesExclude` 排除掉。
排除后 `Contents/Resources/` 只有 `AppIcon.icns` 与 `bin/`。

## 怎么改

```bash
python3 design/logo/build_assets.py          # 重新生成上面全部成品资源
cd design/logo && python3 concepts.py         # 只重画 svg/*.svg（本地中间产物，不入库）
```

> **改了设计就只跑 `build_assets.py`。** `concepts.py` 只重画 SVG，不碰任何产物 ——
> 只跑它的话，`git status` 里只会看到 SVG 变了（而 SVG 不入库，`git status` 干脆是空的），
> 而 app 的图标、菜单栏图标、Dock 图标都还是旧的，看起来像"改了设计"但应用里没变化。
>
> `internal/desktop/icon_test.go` 会拿产物与 `design/logo/png/` 下的留档逐字节
> 比对，只更新一边会被它拦下（并提示重跑 `build_assets.py`）。

`concepts.py` 里每个 `glyph_*()` 返回一段 1024 坐标系内的 SVG；
`app_svg()` 加 macOS squircle 容器，`tray_svg()` 转成纯黑 template 图标。
`build_assets.py` 会顺带把对比页与成品图用的预览 PNG 一起重渲染
（按 `index.html` 的引用清单来，不另维护一份"该出哪几张"的表），
保证"改设计 -> 跑一条命令 -> 页面与资源同步"。

改完跑一次目录自洽检查，确认对比页没破图、仓库里没留下死文件：

```bash
bash scripts/verify-design-assets.sh
```

它查三件事：HTML 引用的本地文件都在、`design/logo/svg/` 下没有被跟踪的 SVG、
`design/logo/svg/` 下每个 PNG 都真的被引用到。它是本地门禁，改完设计跑一次；
它自己的测试在 `scripts/verify-design-assets_test.sh`（6 个场景，含"该报错时
没报错"这种最危险的失败模式）。

预览图集合的推导逻辑（文件名结尾的 `-<数字>` 是尺寸还是 slug 的一部分、
旧预览图删干净了没有）另有单元测试：`python3 design/logo/design_assets_test.py`。

预览对比页：

```bash
cd design/logo
chromium --headless --disable-gpu --no-sandbox --hide-scrollbars \
  --window-size=1400,2600 --screenshot=overview.png "file://$PWD/index.html"
python3 preview.py && chromium --headless --disable-gpu --no-sandbox --hide-scrollbars \
  --window-size=900,780 --screenshot=final.png "file://$PWD/final.html"
```

## 方向清单

| 代号 | 名称 | 语义 | 判断 |
|---|---|---|---|
| **E6** | **环-旋 Loop spiral** | **两段不等长弧，斜向缺口** | **已选定** |
| E5 | 环-双-精 Loop dual refined | 两段弧各带箭头，双向循环 | 备选，构图更对称 |
| F2 | 树-实 Tree solid | 域名解析到多个 IP | 加粗后小尺寸成立，DNS 语言 |
| A2 | 行-实 Rows solid | hosts 的每一行是一组映射 | 语义最贴，和旧托盘图标同源 |
| G | 宿主 Host | 主机接出一条映射，绿点 = 生效中 | 均衡的主图标候选 |
| I | 关口 Gateway | 一道拱门，门里亮着光 | 气质最好，适合品牌主视觉 |
| H | 分岔 Fork | 一条线分成两条路 | 动感好，但代理工具联想明显 |
| A | 行 Rows | hosts 的每一行是一组映射 | 像通用列表图标 |
| B | 指路 Redirect | 名字被指向一个地址 | 剪影独特，有 VPN 联想风险 |
| F | 树 Tree | 一个域名解析到多个 IP | DNS 原生语言，偏工具感 |
| E4 | 环-双 Loop dual | 两段双向圆弧 | 缺口太窄，箭头与另一段几乎接上 |
| E | 环 Loop | Apply/Rollback 是同一个循环 | 几何最干净，但就是标准"刷新"符号 |
| C | 双槽 Switch | 两个 profile 之间切换 | 命中核心动作，32px 糊 |

已废弃（素材已删除，过程保留在 git 历史里）：
字母标 D（违反"不用字母"的前提）、E2 环-实（U 形回路，读起来像马蹄/磁铁）、
E3 环-精（缺口过大，视觉上像只画了左半边）。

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
5. **E5**：缺口放宽，箭头改用标准构造 —— 两段弧完整、箭头方向明确。
6. **E6**：两段弧不等长（170° / 130°），两个缺口都留 30° 且斜向相对。

### 箭头构造（踩过的坑）

`arc_with_arrow()` 是唯一的箭头构造：**等宽弧带 + 外张三角**。

- **底边必须比弧身宽。** 底边和弧身一样宽时，轮廓只是一条渐细的楔形，
  读起来像豁口而不是箭头；底边更宽才有肩，视线才抓得到箭头。
- **底边要往弧身里压一小段**（`head_back`），否则箭头和弧带之间会裂开。
- **尖端沿切线外伸**（`head_len`）。伸得太短会变成"戳出去的尖刺"。
- 之前试过的"环带末端收窄"（`tapered_arc()`）不行 —— 内外侧同时收窄得到的是钝楔形；
  真要用，宽度也不能全程渐变，必须环身等宽、只在末端约 12~14% 区间快速收窄，
  否则会变成羽毛状。

### 托盘版要单独画

菜单栏只有 18pt。把应用图标直接缩下去会糊成一团黑环，所以 E6 的托盘版
是单独画的（`glyph_loop_spiral_tray()`）：

| 参数 | 应用图标 | 托盘版 |
|---|---|---|
| 半径 | 270 | 370 |
| 环带宽度 | 92 | 150 |
| 缺口 | 30° | 40° |
| 中心点 | 绿色 r=92 | 无 |

应用图标的半径 270 / 环带 92 让图形占 squircle 宽度的 77%：在 Dock 和访达里
既有分量又不贴边（更小的 r=244 缩在蓝方块里显 timid）。

环形结构里的中心点在菜单栏会与环身粘连成一团灰，所以托盘版去掉了它，
只剩两段带箭头的弧，方向语义仍然读得出来。

复现 22px 实测（`svg/*.svg` 是本地生成物、仓库里没有，先跑一次 `python3 concepts.py`）：

```bash
cd design/logo
for f in svg/tray-*.svg; do n=$(basename "$f" .svg); rsvg-convert -w 22 -h 22 "$f" -o "/tmp/$n.png"; done
magick $(ls /tmp/tray-*.png) +append -background '#d4d4d8' -alpha remove -alpha off \
  -filter point -resize 600% /tmp/sweep.png
```

## 落地约束

- **圆角要自己画**：Apple 现在推荐"方形无圆角、系统自己遮罩"，但那是 Icon Composer /
  asset catalog 路线。mHost-go 走 `.icns` 路线，系统不遮罩，必须自带圆角
  （mygo 自己的默认图标 `cmd/mygo/init.go:296` 也是内嵌圆角画的）。
  所以设计稿用 1024 画布 + 824 宽的 squircle 容器 + 四周 100px 留白。
- **托盘图标必须纯黑 + alpha**：macOS template 图标规范，系统自动反色适配明暗菜单栏。
  `internal/desktop/icon.go` 用 `go:embed` 引入 `assets/tray-icon.png`，
  `IconIsTemplate: true`（`internal/desktop/app.go:154`）。
- **托盘图标的尺寸**：mygo 把 NSImage 高度固定成 18pt，所以源图给 44px ——
  Retina 上是 44 → 36 设备像素的有采样缩放，比 32px 更经得起看。
- **Dock 图标**：`.app` bundle 走 `Info.plist`，裸可执行文件走运行时的
  `setApplicationIconImage:`。两份都得有，否则 `make run` 时 Dock 是通用占位图。
  Dock 在 Retina 上是 128pt @2x = 256px，源图给 512px 留余量。
- **绿色**：`#22c55e` 取自 UI 的 `theme.Success`，和「Active profile」状态点同源，语义一致。
  托盘 template 版必须全单色（`tray_svg()` 会把绿色一并转黑），彩色只用于应用图标。
- **icns 是手写的**：本机没有 macOS 的 `iconutil` / `sips`，
  `build_assets.py` 按 Apple 的容器格式直接打包（`'icns'` + 总长度，
  随后每项是 类型(4) + 长度(4, 含头) + PNG 数据）。
