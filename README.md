# mHost-go

一款面向 macOS（Apple Silicon）的轻量级原生 **Hosts、本地 DNS 与广告屏蔽** 桌面管理工具，基于 Go 与 [MyGo](https://github.com/egoist/mygo) 构建，是 [mHost](https://github.com/igevin/mHost) 的 Go 重写版本。

设计目标：**安全可控的系统改写、直观低噪的双模式界面、即开即用的菜单栏托盘体验**。

- **下载安装**：前往 [Releases](https://github.com/igevin/mHost-go/releases) 获取最新 Apple Silicon（`arm64`）DMG 或 `.app.zip`
- **支持平台**：macOS Apple Silicon（`darwin/arm64`）
- **双模式并存**：Hosts 与本地 DNS 各自独立工作、可同时生效；同一域名两边均有规则时 Hosts 精确规则优先，顶栏按需提示重叠说明

---

## 核心功能

### 1. Hosts 模式（管理 `/etc/hosts`）

- **多 Profile 管理**：支持新建、重命名、复制、搜索过滤、删除与整个文件夹的批量导入/导出（导入前先展示文件清单与重名策略）。
- **专业规则编辑**：语法高亮、行内解析错误与重复域名诊断、底部状态栏、`Cmd+F` 页内查找、可点击跳转的 `Problems` 折叠面板。
- **风险分流的 Apply 流程**：
  - 无实际改动时直接提示，不触发授权或重复备份；
  - 纯新增规则走轻量二次确认框；
  - 涉及修改、删除、同域异 IP 冲突或切换 Profile 时进入同屏分栏 Diff 预览，支持逐项或一键批量选择保留的 IP。
- **安全写入与恢复**：仅操作 `/etc/hosts` 内的 mHost 管理块，每次写入前自动创建安全备份、原子替换并读回验证；底部回执支持一键 `Undo This Apply` 或 `Dismiss` 收起。
- **附属视图**：
  - **History**：按时间查看全部 Apply 与安全备份，支持一键恢复；
  - **System Hosts**：只读浏览当前系统 `/etc/hosts`，高亮标注 mHost 管理块并支持一键跳转与复制。

### 2. 本地 DNS 模式（补充式域名解析）

- **多 Profile 并行生效**：多个 DNS Profile 可同时参与应答，在 Profile 标题栏直接勾选 `Use this profile` 一键启停，保存后立即热加载并刷新系统 DNS 缓存。
- **三档域名匹配语法**：
  - `example.com`：精确匹配域名本身；
  - `.example.com`：匹配域名本身及其全部子域；
  - `*.example.com`：仅匹配子域，不含根域本身。
- **未命中自动透传上游**：开启后通过提权 helper（`mhost-dns-proxy`）监听 53 端口接管系统 DNS，规则外的查询照常转发给系统原有上游 DNS —— **本地规则是补充，不是取代**。
- **上游分层探测与 VPN / TUN 兼容**：
  - 自动按 `networksetup` → 接管前快照 → `scutil --dns` → DHCP 分层发现真实上游，并在沿用前及运行期间周期性探活；支持在 `Upstream options` 中按需开启公共 DNS 兜底（默认关闭）。
  - 兼容 Stash / Clash 等 VPN / TUN 虚拟网卡场景：默认路由指向 `utun*` 等虚拟接口时自动通过 `scutil --nwi` 回退到活跃物理网络服务；过滤 TUN fake-ip（`198.18.0.0/15`）避免污染真实上游；通过 `scutil --dns` 检测更高优先级的抢先 resolver 并指明来源。
  - 启动闸门可区分系统 DNS 被外部改动、已被占用、53 端口被占与读回验证失败，在可绕过的场景提供 `Take Over Anyway` 入口。
- **可靠恢复**：接管前持久化原始 DNS 与恢复标记，退出或应用异常终止时由守护进程自动还原系统 DNS 并读回验证。

> **注意（与原版 mHost 的域名匹配差异）**：原版 mHost 中 `example.com` 默认包含所有子域；本应用 `example.com` 仅匹配域名本身，需要匹配子域请使用 `.example.com` 或 `*.example.com`。从旧版导入 DNS Profile 后请核对并补齐前缀。

### 3. 广告屏蔽（Ad Blocking）

- **绑定 DNS 模式运行**：仅在 DNS 模式开启时生效；在 DNS 页顶部有紧凑状态条直达管理页，DNS 未开启时页面会明确提示并提供跳转入口。
- **来源管理与语法**：
  - 支持添加远程规则列表，提供 5 个内置精选预设列表（StevenBlack Hosts、OISD Small、HaGeZi Multi Light、Peter Lowe's List、anti-AD）一键添加并自动刷新；
  - 自动探测经典 `hosts` 格式与纯域名 / **Adblock DNS 语法**（`||domain^`、`@@||domain^`、`!` 注释）；
  - 默认以空地址（`0.0.0.0`）应答，高级选项支持切换 `NXDOMAIN` 与按来源覆盖规则上限（默认 50 万条，最高 200 万条）；支持编辑已有来源、单个/全部刷新、暂停/恢复与删除二次确认；刷新失败或规则异常时保留旧规则。
- **自动刷新与即时生效**：按 `LastFetchedAt` 调度到期刷新（跨休眠/重启及时补刷），受控并发抓取并支持 `ETag` / `Last-Modified` 条件请求；开关、白名单或启用来源变更时自动防抖刷新系统 DNS 缓存，冷启动后台异步编译缓存规则，不阻塞主窗口打开。
- **深度拦截与精细控制**：
  - 严格查询顺序：**本地 DNS 规则 → 广告屏蔽（白名单优先）→ 缓存 → 上游**，手写本地 DNS 规则永远优先于广告屏蔽，且拦截应答不污染常规缓存；
  - 同时拦截 `A`/`AAAA` 及 `HTTPS`/`SVCB` 记录，并支持 **CNAME 伪装（CNAME Cloaking）检测与拦截**（独立开关可按需启停）；
  - 支持临时暂停（5 / 10 / 15 / 30 分钟）与一键恢复，支持白名单关键字筛选、批量逗号/换行粘贴添加以及可折叠的「自定义手动屏蔽域名」列表。
- **可观测与排障**：内置域名裁决测试器（`Check a domain`，支持一键加白）、可折叠的近期内存活动日志（支持关键字筛选、展示 CNAME 触发链路与一键加白），以及本次运行累计拦截、白名单放行与常规透传计数。

### 4. 菜单栏托盘与键盘效率

- **常驻菜单栏托盘**：关闭主窗口后自动隐藏至 macOS 菜单栏，托盘 Tooltip 与顶部只读条目实时反映 Hosts 生效 Profile（含外部修改漂移提示）、DNS 运行状态与广告屏蔽状态（含暂停倒计时与等待 DNS 模式提示）。
- **托盘快捷操作**：支持直接在托盘一键开启/关闭/恢复 DNS 模式、开关与临时暂停/恢复 `Block Ads`（5/10/15/30 分钟），以及通过 `Switch Hosts Profile` 子菜单切换 Hosts Profile（完整沿用安全分流与预览确认流程，自动唤起主窗口确认；托盘 DNS 操作失败时亦自动唤起主窗口定位到 DNS 页）。

| 快捷键 | 作用域 | 功能 |
| :--- | :--- | :--- |
| `Cmd+1` | 全局 | 切换到 Hosts 模式 |
| `Cmd+2` | 全局 | 切换到 DNS 模式 |
| `Cmd+,` | 全局 | 打开 Data 页面 |
| `Cmd+N` | Hosts / DNS 工作台 | 新建 Profile |
| `Cmd+S` | Hosts / DNS 工作台 | 保存当前 Profile（DNS 启用中立即热加载） |
| `Cmd+Return` | Hosts 工作台 | 发起 Apply 流程 |
| `Cmd+F` | 规则编辑器 / System Hosts | 打开页内查找条 |
| `↑` / `↓` | 侧栏 Profile 列表 | 上下切换选中的 Profile |

### 5. 应用更新检查

- **自动与手动检查**：应用启动时在后台静默检查 GitHub Releases 最新版本，发现新版本时通过顶部通知条提示并给出发布页下载入口；也可随时通过 `Settings → Check for Updates…` 或 About 面板手动触发检查（仅在浏览器打开 Release 页面，不自动下载覆盖）。

---

## 下载与安装

仅提供 **macOS Apple Silicon（`darwin/arm64`）** 构建，可在 [Releases](https://github.com/igevin/mHost-go/releases) 下载：

- `mhost-go-<version>-arm64.dmg`：标准磁盘镜像，打开后将 `mHost-go.app` 拖入「应用程序」；
- `mHost-go.app.zip`：解压即用的应用包（保留符号链接与可执行位）；
- `SHA256SUMS` 与 `build-metadata.txt`：构建元数据与校验和。

### 关于首次启动（ad-hoc 自签名）

发布包采用 **ad-hoc 自签名、未经 Apple 公证**（与原版 mHost 一致）。首次打开从浏览器下载的应用时，macOS Gatekeeper 会提示「无法验证开发者」，按以下任一方式放行即可：

1. 在「系统设置 → 隐私与安全性」中点击 **仍要打开**；
2. 或在终端移除隔离属性：

```sh
xattr -dr com.apple.quarantine "/Applications/mHost-go.app"
```

---

## 数据存放与安全边界

- **独立数据目录**：
  - macOS：`~/Library/Application Support/mHost-go`
  - Linux：`~/.config/mHost-go`
  - 与原版 mHost（`~/Library/Application Support/mHost`）隔离，互不覆盖。首次启动且自身目录为空时，会自动从历史目录**复制**一份数据过来（原目录保持只读不变），并兼容旧版存储格式自动升级。
  - 删除 `mHost-go.app` 不会删除数据目录；可在应用内 `Settings → Data…` 一键复制路径或在 Finder 中打开。
- **系统改写安全不变量**：
  - `/etc/hosts` 写入均经写前安全备份、原子替换与读回验证，绝不改动 mHost 管理块之外的系统条目；
  - 系统 DNS 接管与恢复经提权通道执行，网络服务名经过严格白名单校验；修改前持久化恢复记录，读回验证一致后才清理恢复标记；
  - 退出应用（`Cmd+Q` / 托盘 Quit / 信号）统一检查未保存草稿并先恢复系统 DNS 再关闭进程。

---

## 本地开发与构建

环境要求：**Go `1.27.3+`**（`MyGo v0.10.0` 已通过 `go.mod` 的 `tool` 指令声明，无需单独安装）。

```sh
make help                # 查看全部开发命令
make test                # 运行全部单元测试与无窗口 UI 测试
make test-race           # 带竞态检测运行测试
make vet                 # 静态检查
make run-dns             # 在 macOS 上开发运行（自动编译本地 helper，支持 DNS 模式）
make build-darwin-arm64  # 交叉编译 darwin/arm64 .app 与包内 mhost-dns-proxy
make package-darwin      # 在 macOS 上完整打包并校验 .app 与 DMG
```

本机若通过 `mise` 管理 Go 工具链，可覆盖 `GO` 变量：

```sh
make GO="mise exec go@1.27.3 -- go" test
```

更完整的本地调试、环境变量覆盖、数据迁移机制、签名门禁与发布流程说明，请参阅 [docs/development.md](docs/development.md)。AI 协作与代码规范见 [AGENTS.md](AGENTS.md)。

---

## 许可证

本项目采用 [Apache License 2.0](LICENSE)。
