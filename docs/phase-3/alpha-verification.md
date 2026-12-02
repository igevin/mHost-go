# Alpha 真机验证清单（#27）

关联 issue：#27。验证对象：macOS 打包产出的 `mhost-alpha-darwin-arm64` artifact，或正式 tag 下的 Release 资产（ad-hoc 签名的 DMG，仅 arm64；artifact 里不含裸 `.app`，见下）。

> 验证发生在**发布之后**：`v*` tag 触发的工作流会直接发布该 tag 的 Release，产物挂在 tag 页面上，下载入口是 `https://github.com/igevin/mHost-go/releases/tag/<tag>` 的 Assets 区。Release 是不是 prerelease **由 tag 决定**：tag 带预发布后缀（如 `v0.1.2-alpha`）是预发布，纯数字版本（如 `v0.1.2`）是正式版。真机验证不再充当发布闸门；验证不通过就补发一个新版本，而不是把发布卡住。

## 安装前

1. 下载产物并解压，里面是 `.dmg`、`SHA256SUMS` 与 `build-metadata.txt`（正式 tag 下则从 Release 的 Assets 区下载 `.dmg`、`mHost-go.app.zip` 等文件）。
2. 挂载 DMG，把 `mHost-go.app` 复制到独立测试目录（artifact 不含裸 `.app`：artifact 打包不保留可执行位，解压出来的 app 跑不起来）：
   ```sh
   hdiutil attach mhost-go-*-arm64.dmg
   ls /Volumes                                   # 卷名默认取 mygo.json 的 name（这里是 mHost-go）
   cp "/Volumes/mHost-go/mHost-go.app" /tmp/mHost-go.app
   hdiutil detach "/Volumes/mHost-go"
   ```
3. ad-hoc 签名的应用首次运行需移除隔离属性：
   ```sh
   xattr -dr com.apple.quarantine "/tmp/mHost-go.app"
   ```
4. 不用装任何证书。包是 ad-hoc 自签名的（签名里没有证书），跟参照项目 mHost 一致；
   Release 里也不再附带公开证书。

## 首次启动

- [ ] 双击下载的 app：系统提示「无法验证开发者」这一类——**这是预期的**，没有 Apple 公证的应用第一次打开都会被拦
- [ ] 提示里**没有**「恶意软件」字样（包是 ad-hoc 签名，不是证书签名；参照项目 mHost 的提示就是这一档）
- [ ] 双击下载的 DMG：能正常挂载，不会被「Apple 无法检查是否包含恶意软件」拦下
- [ ] 放行一次之后能正常打开：控制键点击 app → 「打开」，或「系统设置 → 隐私与安全性 → 仍要打开」
- [ ] 升级到新版本后，系统**可能**要求重新授权（hosts 改写授权等）：ad-hoc 签名的身份随构建变化，macOS 可能把它当成另一个应用。这是 ad-hoc 的已知代价，不是 bug
- [ ] 菜单栏与应用窗口标题显示的是 `mHost-go`（不是 `mHost`）
- [ ] 访达里的应用名是 `mHost-go.app`，图标正常

## 图标

应用图标是「环-旋」：蓝色圆角方块里两段白色双向弧，中心一个绿点。菜单栏托盘图标是同一个造型的纯黑单色版（macOS template 图标，系统按明暗菜单栏自动反色）。

- [ ] 访达里 `mHost-go.app` 显示 mHost 图标，不是 macOS 的通用占位图
- [ ] Dock 里是同一个图标，拖到最小尺寸也不糊成方块
- [ ] 访达图标视图（16×16）下仍看得出中心绿点与环形的轮廓，不是纯色圆角方块（16px 下弧线本就发碎，不要求锐利）
- [ ] 菜单栏托盘图标：浅色菜单栏下是黑色单色，深色菜单栏下自动反白；两段弧的箭头方向清楚，能看出是双向循环而不是一个实心圆
- [ ] 托盘图标与 Dock 图标是同一套造型（托盘版更粗、无绿点，这是有意的）

## 启动与数据兼容

- [ ] 应用启动后自动进入 Hosts 页，profile 列表非空（源项目有数据时应列出原 profile；空数据时自动创建「默认」）
- [ ] 数据目录是 mHost-go 自己的目录（macOS `~/Library/Application Support/mHost-go`），不是源项目的 `mHost` 目录；两个应用各写各的，互不覆盖（#66）
- [ ] 自己的目录为空、而 `~/Library/Application Support/mHost` 里有数据时：启动横幅提示「Existing data imported from …」，源项目目录内容原样未变
- [ ] 用源项目（mHost v0.4.2）的 v1 数据目录启动：横幅提示「Data upgraded from v1 to v2」，数据不丢失
- [ ] 设置页显示正确的数据目录与系统 hosts 路径

## 编辑 → 保存 → 应用 → 回滚闭环

- [ ] 编辑 profile：行内诊断出现（故意写 `999.999.999.999 x.com` 与重复域名验证 error/warning）
- [ ] 保存解析错误内容被拒绝并逐行给出原因
- [ ] 修改 Profile 后点击 Apply…：内容先自动保存，再显示管理块 diff；保存失败时停留在编辑态并显示原因
- [ ] Apply… 预览显示管理块 diff；预览与编辑器同屏，可直接修改后点击 Update Preview
- [ ] 真实 Alpha 预览显示 `System target: /etc/hosts`，Demo 才显示 simulated，二者不会混淆
- [ ] 有冲突时先完成多个 Keep 选择，再点击 Update Preview；未更新前 Apply Changes 禁用且原因可见
- [ ] 预览存在解析错误时显示 Go to Problem，并可跳到编辑器对应行
- [ ] Back to Editing 返回编辑器且不改系统 Hosts；自动保存后取消预览提示 Profile 已保存、系统 Hosts 未修改
- [ ] Apply 后 `/etc/hosts` 管理块（`# ---- mHost start ----`）内容与预览一致，块外内容未变
- [ ] Apply/Rollback 弹出系统管理员密码框；等待授权期间界面显示具体阶段；输入密码后 `/etc/hosts` 管理块写入成功，回执默认显示 `Applied successfully · Verified`
- [ ] 展开 Details 可见 System Hosts / Read-back verification 等步骤；不显示 readback true、managed_block 等内部字段名
- [ ] 写入失败时回执明确说明系统 Hosts 未改变；读回失败显示 `Verification did not pass`，具体恢复结果以 Details 为准，并提供 Retry/Undo 路径
- [ ] 在密码框点取消：hosts 不变，回执显示 `Apply canceled · System hosts unchanged`（中性提示，不是可重试错误）
- [ ] 回滚后 `/etc/hosts` 恢复为应用前内容，Header 应用态跟随变化
- [ ] 外部改动管理块后，Header 显示 Changed outside mHost

## Profile 管理

- [ ] 新建：弹出命名对话框，输入名称后创建并选中；空名称不能提交
- [ ] 新建/重命名时重名被拒绝并说明原因；导入同名 `.hosts` 文件时生成 `(imported)` 后缀而不是覆盖
- [ ] Rename 修改已有 Profile 名称；规则内容不变；Active Profile 重命名后全局 Active 展示同步
- [ ] 受保护 Profile 不能删除或重命名，并显示原因
- [ ] 复制/启停/删除可从 `Profile actions` 菜单发现；Delete 位于危险区域并需二次确认
- [ ] 删除后列表与选中态正确
- [ ] **删除确认弹窗在 Alpha 壳内正确覆盖整个窗口**（壳嵌套了 workbench 的 AlertDialog，需真机确认覆盖层行为）
- [ ] **New/Rename 命名对话框在 Alpha 壳内正确覆盖整个窗口**，并在确认、取消、点击遮罩后回到正确状态
- [ ] 停用 Profile 的主按钮显示 `Enable and Preview…`；有未保存草稿时先保存，再启用并进入预览
- [ ] 停用当前 Active Profile 后提示：系统 Hosts 仍会使用它，直到 Apply 其他 Profile 或 Rollback
- [ ] 启停后再编辑保存不报错（草稿修订号同步）
- [ ] 搜索过滤生效
- [ ] 界面使用 Saved/Unsaved、Active、Changed outside mHost；不再显示 Stored/Modified/Managed block 等内部文案
- [ ] 长 Profile 名称与 900×620 窗口下，Profile actions、Save、Apply… 仍可达
- [ ] 带未保存修改切换 profile 不弹确认，侧栏保留草稿标记，切回后内容仍在
- [ ] 有未保存草稿时 Cmd+Q/托盘退出：显示 Save All、Quit Without Saving、Cancel；Save All 成功后退出，取消后草稿仍在

## 导入导出与页面

- [ ] Export… 导出 `.hosts` 文件到所选目录；Import… 从目录导入并出现在列表
- [ ] 快照页列出已有快照；存在孤儿快照文件时可见 `orphan_snapshot` 提示
- [ ] 系统 Hosts 页只读显示当前 `/etc/hosts` 并定位管理块行号

## 生命周期

- [ ] 关闭窗口后驻留托盘，托盘 Open 可唤回
- [ ] Apply 进行中退出被门禁拦截；若此时仍有其他未保存草稿，操作完成后显示退出选择框，而不是直接退出

## 试用跟踪

验证中发现的问题记录到本文件下方（或新开 issue 关联 #27）；连续试用一周无数据损坏或阻断级问题后关闭 #5。

## 已知限制（验证时不必当 bug 上报）

- 提权走系统管理员密码框（osascript），每次 Apply/Rollback 弹一次（#30 起已接入）
- 快照创建/恢复未开放；DNS/AdBlock 未开放
