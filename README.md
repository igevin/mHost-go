# mHost-go

[mHost](https://github.com/igevin/mHost) 的 Go 重写版本：一款面向 macOS 的轻量级 Hosts 与本地 DNS 管理工具。

本项目计划使用 Go 和 [MyGo](https://github.com/egoist/mygo) 构建原生桌面应用。在延续源项目核心功能、数据兼容要求和安全边界的同时，重新设计视觉、信息架构与交互，不复刻旧版中不合理的 UI 和操作逻辑。

> **当前状态：Phase 4 完成、Phase 5 广告屏蔽已实现。** 应用有两个工作台：Hosts（Profile 管理 + 改写 `/etc/hosts`，带预览、备份、读回验证与回滚）与 DNS（Profile 管理 + 域名 → IP 规则 + 启停 DNS 模式 + **Ad Blocking**）。DNS 模式开启时接管系统 DNS（提权 proxy 转发 53 端口），未配置进 Profile 的域名照常透传给原来的上游 DNS —— **DNS 规则是补充，不是取代**。广告屏蔽绑定在 DNS 模式上：**只有 DNS 模式开着才生效**。
>
> 下载与安装见 [Releases](https://github.com/igevin/mHost-go/releases)；产物是 ad-hoc 自签名、未公证的包，首次启动 Gatekeeper 会拦一下（放行方式见 Release 说明）。

## 项目方向

围绕源项目的主要功能域逐步实施，**优先保证 DNS 恢复、用户数据保护和权限操作的安全性**：

- ✅ Hosts Profile 管理、导入导出、快照、Apply 和 Rollback。
- ✅ DNS Profile、DNS 服务启停与系统 DNS 接管/恢复。
- ✅ 广告屏蔽（adblock）：绑定 DNS 模式，blocklist 来源管理、白名单、自动刷新与统计。
- ⬜ 托盘、窗口生命周期、设置和更新检查的部分收尾。
- ✅ 兼容源项目的代表性存储格式，并保留关键默认值语义。

详细需求与阶段安排见：

- [#1：Go 重写总体规划](https://github.com/igevin/mHost-go/issues/1)
- [#2：Phase 0 技术验证与行为基线](https://github.com/igevin/mHost-go/issues/2)
- [#3：Phase 1 Go 工程骨架与现有存储兼容](https://github.com/igevin/mHost-go/issues/3)
- [#6：Phase 4 DNS server、提权 proxy 与系统 DNS 恢复](https://github.com/igevin/mHost-go/issues/6)
- [#86：产品化减法（统一双模式体验）](https://github.com/igevin/mHost-go/issues/86)

## 当前阶段：Phase 4（DNS 模式）

Phase 4 由 #68（DNS 内核）→ #69（提权 proxy 与系统 DNS 生命周期）→ #70（退出与异常清理）→ #71（DNS Profile UI 与真机验收）依次交付，外加 #84～#89 这一轮真机问题修复：

- **DNS 内核**（`internal/dnsserver` / `dnsrule` / `dnscache`）：规则优先应答，其余转发上游；应答缓存按规则版本作废，命中时按剩余 TTL 回写。
- **提权 proxy 与系统 DNS 生命周期**（`internal/dnslifecycle` / `dnsproxy`）：接管前记下原始 DNS，写回后读回验证；提权 proxy 以 root 运行，主人进程消失时自己把系统 DNS 恢复回去（恢复不需要再弹授权框）。
- **上游分层**（`internal/dnslifecycle`）：`networksetup` → 接管前快照 → `scutil --dns` → DHCP（遍历所有接口）→ 公共 DNS 兜底（默认关闭，用户显式勾选）。状态卡显示当前上游与来源。
- **上游可达性**（`internal/dnsprobe`）：沿用上一次读到的上游之前先探一次（地址「还在」不等于「还通」），探不通就不再沿用、重新走分层探测；运行时也周期性地探当前上游（手动 DNS 场景不刷新上游，但照样探测），连续几次都不应答就在状态卡上明确报「上游不可达」并说明影响范围（规则里的域名照常解析，profile 之外的解析不了）。
- **DNS Profile UI**（`internal/dnsprofile` / `internal/desktop`）：域名写法三档（精确 `example.com`、后缀 `.example.com`、通配 `*.example.com`），启停立即热加载并刷新系统 DNS 缓存。
- **安全边界**：没有上游、也没有规则时**不接管**系统 DNS；有规则时接管但明确显示「没有上游」。规则变化后刷新系统缓存时会先确认接管还在，不在了就写回去。
- **启动闸门与出路**（`internal/dnslifecycle`）：四类失败可区分 —— 系统 DNS 被外部改过 / 已经指向本机地址（多半是 clash、stash 的 TUN）/ 53 端口被占 / 写回验证失败；报错里带着现场诊断（`scutil --dns` 里指向本机的解析器、`lsof` 里占着 53 端口的进程）。系统 DNS 被外部改过 / 已指向本机这两类在界面上给「仍然接管」入口（走 `StartForce`，按钮在壳层通知位上）；端口被占、读回验证失败、另一个实例在跑都不给 —— 强制接管绕不过它们，改为说明原因（详情里带着占用者）。
- **接管是否真的生效**（`internal/dnsstatus`）：状态卡不只看「网络服务上的 DNS 列表」，还会读 `scutil --dns` 的 resolver 列表与 `order` —— 被更高优先级的 resolver（典型是 VPN / TUN 注册的 supplemental resolver）抢先时不再显示「运行中」，而是说明是谁抢先、怎么解决；解析器列表里没有本应用时同样说明。读不到列表时不做判断，行为与从前一致。

> ⚠️ **域名语义与源项目不同**：源项目里 `example.com` 含整棵子树；本项目 `example.com` 只匹配域名本身，要管子树请写 `.example.com`（含本身）或 `*.example.com`（仅子域）。导入旧版 Profile 后请检查并补全前缀。

## Phase 5：广告屏蔽（AdBlock）

广告屏蔽绑定在 DNS 模式上：**DNS 模式没开时它一条也不拦**（页面会明说）。入口在 **DNS 页状态卡下面的「Ad Blocking」卡**（状态灯 + 一行状态 + Manage Ad Blocking 按钮），二级导航里也有同名入口，带同一套状态灯：灰=关、黄=开着但没在拦、绿=在拦。

- **来源**：自己加 blocklist 地址，显式选格式（hosts / 一行一个域名）与应答方式（回 `0.0.0.0` 或 NXDOMAIN）；刷新失败保留旧规则并说明原因，「0 条规则」算失败，规则超限整份拒绝不截断；
- **白名单最高优先**，其次 NXDOMAIN，再次 `0.0.0.0`，其余走上游；只拦 A/AAAA（本地 DNS 规则比这整套都更早作答，见下一条）；
- **查询顺序**：本地 DNS 规则 → 广告 → 缓存 → 上游。本地规则优先于广告：本地规则是逐条手写的明确意图，广告屏蔽是批量过滤，不能盖住它 —— 一条本地规则相当于「带地址的白名单」，**给广告域名写了本地规则时，广告屏蔽对这个域名失效**（显式的语义选择）。广告检查排在缓存之前，所以打开开关立刻生效，关掉立刻恢复（广告应答不进缓存）；
- **与源项目兼容**：`adblock.json` 字段与缓存格式一致，两个应用共用同一个存储目录时互通。

## 下一阶段

- [#109：AdBlock UI 与真机验收](https://github.com/igevin/mHost-go/issues/109) —— 真机验收清单与 6 条真机矩阵；
- [#112：布局重排](https://github.com/igevin/mHost-go/issues/112)；
- 托盘、窗口生命周期、设置和更新检查的收尾。

## 技术基线

- 源项目版本：`v0.4.2`
- 源项目 commit：[`ef1502e`](https://github.com/igevin/mHost/commit/ef1502e83a179e0b9b104a4246fe7f3c5d8f6e39)
- MyGo：`v0.10.0`
- Go：`1.27.3+`，以 MyGo 的工具链要求为准
- 目标平台：仅 `darwin/arm64`，不支持 Intel 或 universal 构建
- 签名方式：**ad-hoc 自签名**（签名里没有证书），不使用 Apple 开发者账号、Developer ID、公证或 stapling；与参照项目 mHost 完全一致

Phase 0 期间固定上述验证版本。确需调整时，必须在验证报告中记录原因和影响。

## 构建与验证

需要 Go `1.27.3+`。运行全部单元测试和无窗口 UI 测试：

```sh
go test ./...
go vet ./...
```

在 macOS 上运行 Hosts Rewrite Workbench（内存演示服务）：

```sh
go tool mygo dev
```

构建 arm64 主程序和包内 proxy：

```sh
./scripts/build-darwin-arm64.sh
```

脚本先交叉构建 `resources/darwin-arm64/bin/mhost-dns-proxy`，再执行 `go tool mygo build -platform darwin/arm64`。app 与 DMG 都是 ad-hoc 签名（DMG 不签名），macOS runner 会验证架构、代码签名方式、包内 proxy 自检与产物里的图标，并生成 DMG、`SHA256SUMS` 与构建元数据。签名方式由 `scripts/check-signing-mode.sh` 把关：app 必须是 ad-hoc 签名、DMG 不能带证书——带证书的包会被 Gatekeeper 按「未公证的第三方开发者应用」拦截，提示「Apple 无法检查是否包含恶意软件」。

日常开发（调试、测试、打包）推荐直接使用 `make`，命令清单见 `Makefile`，详细说明见 [docs/development.md](docs/development.md)。

## 运行测试构建

Alpha 构建产物用于 M 系列 Mac 真机验证。artifact 里是 `.dmg`、`SHA256SUMS` 与构建元数据（不含裸 `.app`：artifact 打包不保留可执行位，解压出来的 app 跑不起来）。先挂载 DMG 把 app 取出，再在“隐私与安全性”中显式允许打开，或仅对测试包移除 quarantine 属性：

```sh
# 挂载 DMG，取出 app。卷名默认取 mygo.json 的 name（这里是 mHost-go），挂载后用
# ls /Volumes 确认
hdiutil attach mhost-go-*-arm64.dmg
ls /Volumes
cp "/Volumes/mHost-go/mHost-go.app" /tmp/
hdiutil detach "/Volumes/mHost-go"

# 移除隔离属性
xattr -dr com.apple.quarantine "/tmp/mHost-go.app"
```

发布版本的 app 在对应 Release 的 `mHost-go.app.zip` 里，解压即可用。

签名：发布包是 ad-hoc 自签名、未经过 Apple 公证。Gatekeeper 会拦第一次启动，提示是温和的「无法验证开发者」这一类（不是「恶意软件」），按上面的方式放行即可；这不是包有问题。想要「完全零弹窗」需要 Apple Developer Program 的 Developer ID 证书并做公证，那要付费账号，目前没有。

签名方式的细节见 [docs/development.md](docs/development.md#代码签名)。

还提供两个用于调试验证的 Workbench：`MHOST_WORKBENCH=storage` 启动 Storage Workbench（使用真实磁盘服务：只读源检查、工作副本迁移、备份恢复）；`MHOST_WORKBENCH=hosts` 启动 Hosts Rewrite Workbench（由内存演示服务驱动，改写流程、冲突、失败与回滚全部发生在内存中，不会写入 `/etc/hosts`）。

## 数据存放位置

mHost-go 的数据放在**自己独占**的目录里：macOS 是 `~/Library/Application Support/mHost-go`，Linux 是 `~/.config/mHost-go`。

源项目 mHost 的数据目录是 `~/Library/Application Support/mHost`（macOS）。0.1.2-alpha 之前的 mHost-go 也往那个目录里写数据，两个应用会互相覆盖对方的内容（[#66](https://github.com/igevin/mHost-go/issues/66)）；现在两者分开，互不影响。

首次启动时，如果 mHost-go 的目录还是空的、而历史共享目录里有数据，会把那份数据**复制**一份过来（源目录保持原样，源项目照常可用），并在启动横幅里写明来源。

删除 mHost.app 不会删除这些数据：数据在 `~/Library/Application Support` 下，不在 `.app` 包里。覆盖数据目录的方式见 [docs/development.md](docs/development.md#数据目录)。

## 安全边界

- 当前主入口（Storage Workbench）只读取用户显式选择的目录；所有写入发生在独立工作副本，且均为先备份、原子替换、读回验证；测试只写隔离临时目录。
- Phase 2 Hosts Demo Service 只保存内存状态，不读取或写入真实 `/etc/hosts`；真实 Hosts 核心安全语义由 #4 实现并在受控环境验证。
- 当前主入口不启动 DNS server/proxy，不请求 DNS 提权，不修改系统 DNS。
- Phase 0 不写真实用户目录，不执行正式数据迁移，不修改生产 `/etc/hosts`。
- DNS 原型仅在专用 macOS 测试环境修改系统 DNS；GitHub Actions 不执行真实提权或系统 DNS 修改。
- 修改 DNS 前必须持久化原始状态和恢复标记，恢复并验证成功后才能删除标记。
- 调用系统工具时直接传递参数，不拼接 shell 命令，并保留接口名白名单和 DNS IP 校验。
- 不收集真实用户私有配置。

## Phase 0 非目标

- 不完成最终 UI 设计，也不要求复刻旧版页面和交互。
- 不实现正式 Profile、快照、导入导出或 Apply 工作流。
- 不实现完整 DNS resolver、缓存、广告规则引擎或热加载。
- 不覆盖完整的 Wi-Fi、DHCP 和授权异常矩阵。
- 不实现自动更新或正式发布流程。
- 不测启动时间、内存、p95，也不预设性能收益。

## 开发约定

- AI Agent 在本仓库工作时必须阅读并遵守 [AGENTS.md](AGENTS.md)。
- 除非明确授权，不在 `main`、`master`、`dev` 分支直接修改、提交或合并；默认从这些保护分支新建工作分支。
- 开发遵循 TDD：RED → GREEN → REFACTOR；纯配置、文档、重命名和 Wire DI 接线除外。
- Go 开发规范由用户级 `go-convention` skill 提供，项目约定作为补充。
- 不删除或覆盖 `.gitignore` 保护的本地独有配置文件。

## 许可证

本项目采用 [Apache License 2.0](LICENSE)。
