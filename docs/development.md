# 本地开发与调试指南

本文档说明如何在本机调试 mHost-go 代码，以及如何在本地编译 macOS（Apple Silicon）版应用镜像。日常命令均已收敛到 `Makefile`，`make help` 可查看全部入口。

## 环境准备

| 依赖 | 版本 | 说明 |
| --- | --- | --- |
| Go | `1.27.3+` | 以 `go.mod` 为准 |
| Delve | 最新 | 仅调试需要：`go install github.com/go-delve/delve/cmd/dlv@latest` |
| MyGo | `v0.10.0` | 已通过 `go.mod` 的 `tool` 指令内置，无需单独安装 |

本机若通过 mise 管理 Go，而 `go` 不在 PATH 中，可在 make 时覆盖变量：

```sh
make GO="mise exec go@1.27.3 -- go" test
```

## 常用命令速查

```sh
make help                # 全部命令及说明
make test                # 单元测试
make test-race           # 竞态检测
make vet                 # 静态检查
make fmt / make fmt-check
make build               # 编译全部 cmd 到 build/local/
make clean               # 清理 build/ 与覆盖率报告

python3 design/logo/build_assets.py   # 改了图标设计后重新生成全部图标资源
```

## 本地调试

### 命令行组件（DNS proxy）

DNS proxy 是独立的 `cmd/mhost-dns-proxy`，最适合命令行调试。**不要直接监听 53 或 1053 端口**：53 需要 root，1053 是桌面端 DNS 服务默认端口，容易和残留进程冲突。调试一律用高位端口：

```sh
make debug-proxy
# 等价于：
dlv debug ./cmd/mhost-dns-proxy -- -listen 127.0.0.1:15353 -target 127.0.0.1:11053
```

常用 dlv 交互命令：`b main.main` 下断点、`c` 继续、`n` 单步、`p proxy` 打印变量、`exit` 退出。也支持无头模式（供编辑器 attach）：

```sh
dlv debug --headless --listen=:2345 --api-version=2 --accept-multiclient ./cmd/mhost-dns-proxy -- -listen 127.0.0.1:15353
```

### 单元测试

测试集中在 `internal/` 下，均为无窗口测试，Linux/macOS 均可直接调试：

```sh
# 交互式调试某个包的某个测试
dlv test ./internal/dnslifecycle -- -test.run TestManager
# 或
make debug-test PKG=./internal/dnslifecycle PKGTEST=TestManager
```

VS Code 在 `.vscode/launch.json` 中添加配置即可图形化调试（属本地编辑器配置，不入库）：

```json
{
  "name": "Debug Test",
  "type": "go",
  "request": "launch",
  "mode": "test",
  "program": "${workspaceFolder}/internal/dnslifecycle",
  "args": ["-test.run", "TestManager"]
}
```

### 桌面端（`cmd/mhost`）

桌面端基于 MyGo 原生 GUI，**只能在 macOS 上真正启动窗口**；Linux 上 `go run ./cmd/mhost` 无法起 GUI，调试 UI 逻辑请走单元测试（`internal/desktop` 的 `app_test.go`、`model_test.go` 覆盖模型层）或到 macOS 上使用：

```sh
make debug-mhost   # 仅 macOS
```

### 三种运行方式与 DNS 模式

DNS 模式的开关需要一个**提权 helper**（监听 53 端口），它正常放在
`.app` 的 `Contents/Resources/bin/mhost-dns-proxy`。运行方式决定了它在不在：

| 方式 | 适用 | DNS 模式 |
| --- | --- | --- |
| `make run` | 日常 UI / Profile 开发 | **不可用**：`go run` 没有 app bundle，DNS 页显示“此构建没有 DNS 模式”的卡片（预期行为） |
| `make run-dns` | 开发调试 DNS 接管、状态卡、退出恢复 | **可用**：自动构建本机 helper，通过 `MHOST_DNS_PROXY` 显式指定 |
| `make build-darwin-arm64` 后打开 `.app` | 真机验收 | **可用**：与发布产物同一条路径，验收必须至少走一遍这条 |

`make run-dns` 会在开启 DNS 模式时照常弹管理员授权框 —— 它只是省掉
打包，不改变权限模型。`MHOST_DNS_PROXY` 必须是绝对路径且指向可执行文件；
显式指定了却不可用会直接报错，不会静默回退。

## 数据目录

mHost-go 把自己的数据放在**自己独占**的目录里：

| 平台 | 路径 |
| --- | --- |
| macOS | `~/Library/Application Support/mHost-go` |
| Linux | `~/.config/mHost-go` |

目录名与应用名同源（`internal/app/datadir` 的 `DirName` = `appname.Name`），改名时两边一起改，测试盯着它们不漂移。

### 为什么不跟源项目 mHost 共用一个目录

源项目 mHost（Rust）的数据目录是 `dirs::data_dir()/mHost`：

| 平台 | 源项目 mHost | 旧版 mHost-go |
| --- | --- | --- |
| macOS | `~/Library/Application Support/mHost` | 同左 |
| Linux | `$XDG_DATA_HOME/mHost`（默认 `~/.local/share/mHost`） | `~/.config/mHost` |

0.1.2-alpha 之前的 mHost-go 用的是第二个目录，两个应用同时写同一份 manifest 与 profile，后写的覆盖先写的（#66）。现在 mHost-go 只写自己的目录，源项目继续用它的，两边互不影响。

**删掉 mHost.app 不会删掉 mHost-go 的数据**：数据在 `~/Library/Application Support` 下，不在 `.app` 包里，删应用与删数据是两件事。

### 历史数据的一次性导入

自己的目录还是空的、而历史共享目录里有 `manifest.json` 时，首次启动会把共享目录里的数据**复制**一份到 mHost-go 的目录，并在启动横幅里写明来源。历史目录按上表的候选顺序找（macOS 一个，Linux 两个），取第一个本应用读得懂的。

- 只复制，不移动、不删除——源目录保持原样，源项目照常能用。
- 只搬本应用认识的条目：`manifest.json`、`profiles/`、`snapshots/`、`settings.json`、`adblock.json`。来源目录里的备份目录（`backups/`、`apply-backups/`）留在原地——它们的索引格式未必一致，搬进来会让后续写入解码失败。
- 只做一次：自己的目录里已经有数据时不再导入，也不会覆盖用户现有数据；这次跳过会在横幅里提示一次，之后不再刷屏。
- 导入的是 v1 数据时，紧接着完成 v1→v2 迁移（迁移只发生在自己的目录里）。
- 拷过来的数据不是本应用认得的存储目录（源应用正在写文件、或版本不认识）时，副本会被丢弃，数据目录保持干净，下次启动继续重试；源目录里的数据一个字节都没动。
- 失败待重试的那一轮里，如果用户已经在自己的目录里建了 profile，重试导入前会先把旧数据挪到 `<数据目录>.backup-<时间戳>`，绝不直接删除；横幅里会写明备份位置。
- 共享目录里有文件但没有 `manifest.json`（布局对不上）时，会提示「不是存储目录、什么都没导入」——避免用户看着空的 profile 列表以为数据丢了。这条提示也只出现一次。
- 某个候选目录自己都读不成存储目录时，提示一次并记下来：版本不受支持是终态（重试也不会变好），读取/解析失败、目录读不出来、当时还没有 manifest 都按可重试处理（源应用正在写文件、权限/挂载恢复、之后补上 manifest），下次启动再试。
- 一个候选导入失败不会挡住后面的候选：Linux 上 `~/.config/mHost` 复制失败时，`~/.local/share/mHost` 里的真数据仍会被导入。

处理结论记在数据目录里的 `.import-state`（点开头，不参与存储扫描），按来源目录分别记录：`imported` 表示已导入，`skipped` 表示因为目标目录已有数据而跳过，`not_storage` 表示当时不是存储目录（可重试），`unreadable` 表示读不出来（可重试），`rejected` 表示版本读不了（终态），`pending` 表示失败待重试。状态让提示只出现一次，也保证导入成功后的后续启动不会再提示「没有导入」；导入会替换整个数据目录，这些结论会合并写回，别的候选的提示不会因此重来一遍。

「目标目录里已有数据」只认本应用的数据条目（`manifest.json`、`profiles/` 等）：`.DS_Store` 这类系统残留不算——否则在 Finder 里点进目录就会让导入被永久跳过。

备份之后如果导入失败，备份会被装回数据目录；装不回去时提示里会写明备份路径（`<数据目录>.backup-<时间戳>`），用户的数据不会因为一次导入失败就消失得无声无息。

导入过程中的临时目录是 `<数据目录>.importing`，启动时会顺手清掉上次中断留下的残留。

### 覆盖数据目录（开发与测试）

| 环境变量 | 作用 |
| --- | --- |
| `MHOST_DATA_DIR` | 指定数据目录。**指定后不做历史导入**：显式选择优先。 |
| `MHOST_LEGACY_DATA_DIR` | 指定历史共享目录（导入来源）。可用路径分隔符给多个候选。 |
| `MHOST_DNS_PROXY` | 开发用：显式指定提权 helper 的绝对路径（`make run-dns` 自动设置）。打包运行不需要它。 |

例：

```sh
MHOST_DATA_DIR=/tmp/mhost-sandbox \
MHOST_LEGACY_DATA_DIR=/tmp/mhost-legacy \
go run ./cmd/mhost
```

手动迁移也随时可以做（先退出两个应用）：

```sh
cp -R "$HOME/Library/Application Support/mHost" \
      "$HOME/Library/Application Support/mHost-go"
```

## 本地编译 mac 版

目标产物：`build/darwin-arm64/mHost-go.app`（以及 macOS 上的 `.dmg`）。仅支持 `darwin/arm64`。一律 ad-hoc 签名（见下面「代码签名」），不走 Apple 开发者账号。

### 在 Linux 上交叉编译（产出 .app）

```sh
make build-darwin-arm64
```

该命令执行 `scripts/build-darwin-arm64.sh`：

1. 交叉编译包内 DNS proxy：`GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build` → `resources/darwin-arm64/bin/mhost-dns-proxy`
2. `go tool mygo build -platform darwin/arm64` 产出 `.app`

**在 Linux 上 DMG 打包和 ad-hoc 签名会按预期跳过**（这是 MyGo 的平台行为，不是错误），可用于快速验证编译是否通过。生成的 `.app` 应拷贝到 macOS 上再用 `make verify-darwin-arm64` 或手动运行验收。

### 在 macOS 上完整打包（产出 .app + DMG）

```sh
make package-darwin    # = build-darwin-arm64 + verify-darwin-arm64
```

`verify-darwin-arm64.sh` 校验两份产物，缺一不可：

**构建目录里的 `mHost-go.app`**

- 主程序与包内 proxy 均为 arm64（`lipo -archs`）
- 签名有效（`codesign --verify --strict`；app 另加 `--deep`，包内 proxy 是嵌套代码，不递归验的话它自己坏了也发现不了）
- 签名方式对：app 必须是 ad-hoc 签名（签名里不能带证书），DMG 不能带证书签名——带证书的包会被 Gatekeeper 按「未公证的第三方开发者应用」拦截，提示「Apple 无法检查是否包含恶意软件」。判定交给 `scripts/check-signing-mode.sh`
- proxy 包内自检通过（`mhost-dns-proxy -check`）
- `Info.plist` 的 `CFBundleShortVersionString` 与 `mygo.json` 的 `version` 一致——mygo 是把这份配置写进 Info.plist 的，对不上说明产物不是这份配置打出来的
- 产物里的图标与仓库里那份 `resources/AppIcon.icns` 逐字节相同（`scripts/verify-app-icon.sh`）——mygo 的 `macos.icon` 配置一旦失效，打包**不会报错**，只会静默换成重采样过的 icns，那个版本没有 16×16，小尺寸下会糊

**`*.dmg` 镜像**（用户真正下载的东西）

- 挂载 DMG，把里面的 app 取出来，**再走一遍上面那整套检查**
- 镜像里 app 的版本要与构建目录里的一致，否则发出去的是另一个版本的包

DMG 以往只查了文件在不在，里面装的是不是好包完全没验。现在镜像里的 app 架构不对、签名坏了、版本跟本次构建对不上，都会在 CI 就被拦下。

挑哪个 DMG：优先挑文件名带版本的（mygo 的命名是 `<slug>-<version>-<arch>.dmg`）；但文件名是 mygo 的约定而不是本仓库的约定，所以目录里只有一个 `.dmg` 时就用它，靠挂载后比对版本确认是不是这次的产物；多个又都匹配不上版本才算歧义，直接失败。

校验通过后生成 `build-metadata.txt`（commit、tag、应用版本、Go/MyGo 版本、runner 架构、产物文件名、签名方式）和 `SHA256SUMS`（DMG 校验和）。下游的 `scripts/publish-release.sh` 按 metadata 里记的文件名取产物，不再各自猜路径。

> `build-metadata.txt` 里的 `commit` 取 checkout 后的 `HEAD`，不是 `GITHUB_SHA`：手动触发（`workflow_dispatch`）时 `GITHUB_SHA` 是触发分支的 commit，不是 tag 指向的 commit，记下来会指错构建。

macOS 首次运行时需在「系统设置 → 隐私与安全性」放行 ad-hoc 签名的应用。

## 代码签名

发布包一律用 **ad-hoc 自签名**（签名里没有证书），跟参照项目 mHost 完全一致：
app 是 ad-hoc 签名，DMG 不签名。不用 Apple Developer ID（那个要 $99/年），也不做 Apple 公证。

为什么是 ad-hoc：

- 用证书签过的东西，macOS 会按「未公证的第三方开发者应用」处理，Gatekeeper 的提示是
  「Apple 无法检查是否包含恶意软件」，双击 DMG 就被拦下。2026-11-30 的真机验证里，
  项目自己的自签名证书就是这么被拦的——**自签名证书解决不了这个问题**：Apple 要求
  公证必须用 Developer ID 证书，自签名证书没有公证资格。
- ad-hoc 签名里没有证书，Gatekeeper 走的是「没有开发者身份」的温和提示，与 mHost 一致。

代价：ad-hoc 的签名身份是「这一次构建的哈希」，每换一个版本，macOS 就当成另一个应用，
用户在「隐私与安全性」里授过的权限可能要重新授权；没有 Apple 公证，浏览器下载的包
第一次打开仍会被拦一次，这是系统的策略，跟包里有没有恶意代码无关。

**要「完全零弹窗」只有一条路**：Apple Developer Program 的 Developer ID 证书 + Apple
公证 + stapling。这需要付费账号，本项目目前没有。

2026-11-30 真机验证（`v0.1.2-alpha`）：用户在 M 系列 Mac 上确认 Gatekeeper 的提示与
mHost 同档，DMG 双击可直接挂载，提示里没有「恶意软件」字样。同一天实测了参照项目
mHost v0.4.0 的产物——它的 app 是 ad-hoc 签名、DMG 未签名，我们现在的发布包与它
姿态一致。这条结论是上面「不用证书」那几条的依据，别再改回去。

### 门禁：包不许带证书

`scripts/check-signing-mode.sh` 是发布链路上的门禁：

| 模式 | 含义 | 用在哪 |
| --- | --- | --- |
| `adhoc` | 目标必须有 ad-hoc 签名，签名里不能带证书 | app（构建目录里的、DMG 里的） |
| `no-cert` | 目标不许带证书签名：未签名或 ad-hoc 都算干净 | DMG |

`scripts/verify-darwin-arm64.sh` 用它检查构建目录里的 app、DMG 里的 app 和 DMG 本身。
判定逻辑有单测（`scripts/check-signing-mode_test.sh`，ubuntu 上用替身跑，CI 里执行）。

### 仓库里保留、但没接进发布链路的自签名工具

下面这些东西仍留在仓库里，但**已经不在发布链路里**：CI 不再导入证书，Release 不再附带
`.cer`，构建脚本也不再往 mygo 传 `-sign`。留着是为了有 Developer ID 之前能快速恢复，
也留个记录：自签名证书换不来 Gatekeeper 的温和提示。

| 文件 | 说明 |
| --- | --- |
| `resources/signing/mHost-go-code-signing.cer` | 公开证书（当前未使用） |
| `resources/signing/mHost-go-code-signing.sha1` | 公开证书的 SHA-1 指纹（当前未使用） |
| `scripts/create-signing-cert.sh` | 生成自签名证书（当前未使用） |
| `scripts/import-signing-cert.sh` | 把 P12 导入钥匙串（当前未使用） |

这两个脚本的测试仍在 CI 里跑（`scripts/create-signing-cert_test.sh`、
`scripts/import-signing-cert_test.sh`）：坏掉的脚本比没有更糟。

原来配的两个 GitHub Secret（`MACOS_SIGNING_P12`、`MACOS_SIGNING_PASSWORD`）已删除。

<details>
<summary>自签名工具的用法（当前未接进发布链路）</summary>

P12 用**经典 PKCS#12 格式**导出（SHA-1 MAC + 3DES，`scripts/create-signing-cert.sh`
里写死了参数）：OpenSSL 3+ 默认导出的是 AES-256 + PBKDF2 + SHA-256，macOS 的
`security import` 读不了，会报 `SecKeychainItemImport: Unknown format in import`。
也不能用 `-legacy`（RC2-40）：那种老格式要额外的 legacy provider 才读得开，
CI 的 runner 上没有这个 provider，P12 就拆不开。

导入脚本还会**在用它的那台 macOS 上重新打包一次**再导入：PKCS#12 v1 的加密细节
各版本 openssl 不一样（KDF 用的哈希、袋子的加密算法都可能不同），别的机器打出来
的 P12 在 macOS 上就是读不了。所以在本地用本地 openssl 把袋子拆开、按同样的经典
格式重新打一遍，`security import` 才认。

导入脚本最后会**试签一个空文件**：导入成功不代表能签名，钥匙串授权没配好时
codesign 会一直等人在对话框里点确认（CI 里没人能点）。试签先用证书名字，认不
出来就改用证书的 SHA-1 指纹，两种都签不动就当场失败，别等到打包时才挂。所以
`MACOS_SIGNING_IDENTITY` 可能是证书名（`mHost-go Code Signing`），也可能是指纹。

导入脚本核对导入的证书与仓库里公开的那张是同一张（比对指纹）。`mygo build -sign`
在 mygo v0.10.0 里是有的（`cmd/mygo/build.go` 注册的旗标，参数是 identity 名字）；
不传时用 `mygo.json` 的 `macos.signingIdentity`，本仓库写的是 `-`，也就是 ad-hoc 签名。

私钥丢了、或者想换一张时：

```sh
scripts/create-signing-cert.sh --force     # 重新生成，写到 build/signing/
```

然后把新的 `.cer` 与 `.sha1` 提交进仓库。**若要恢复「用证书签名并发布」这条链路**，
还得重新创建两个 GitHub Secret（`MACOS_SIGNING_P12`、`MACOS_SIGNING_PASSWORD`，
当前已删除），并把 `release.yml` 的证书导入步骤接回去——但注意：那条链路会让用户
看到「Apple 无法检查是否包含恶意软件」的提示，不是我们想要的默认状态。

本地出带证书的包：

```sh
# 导入默认钥匙串，脚本会把 identity 名字打印到 stdout
identity=$(
  MACOS_SIGNING_P12_FILE=build/signing/mhost-go-code-signing.p12 \
  MACOS_SIGNING_PASSWORD="$(cat build/signing/mhost-go-code-signing.password)" \
    scripts/import-signing-cert.sh
)

# --sign 必须显式传：发布链路一律 ad-hoc，环境变量 MACOS_SIGNING_IDENTITY
# 也不再被构建脚本读取（设了会当场报错，免得拿到 ad-hoc 包却以为签了证书）
scripts/build-darwin-arm64.sh --sign "$identity"
```

导入脚本会在本机把 P12 重新打包成这台 macOS 认得的格式。identity 有时是证书名、
有时是证书指纹（见上面「代码签名」一节），直接用脚本打印出来的那个就行。

注意：这条路径出来的包会被 Gatekeeper 按「未公证的第三方应用」拦截，提示里带
「恶意软件」字样；`scripts/verify-darwin-arm64.sh` 也会按发布链路口径把它拦下。
现在发布链路不走它，只是留个工具。

</details>

### 从 CI 获取正式产物

master 或 PR 的 macOS CI（`.github/workflows/phase-2.yml`）会自动产出并上传 artifact，包含 `.dmg`、`build-metadata.txt`、`SHA256SUMS`，可作为本地构建的对照基线。

artifact 里不放裸 `.app`：artifact 打包不保留符号链接与可执行位，解压出来的 `.app` 跑不起来，容易被误判成构建坏了。要拿可直接运行的 app 包，用 Release 里的 `mHost-go.app.zip`（`ditto` 打的，权限位与符号链接都在）。

## 发布一个版本

打 `v*` tag 会触发 `Release` 工作流（`.github/workflows/release.yml`）：在 macOS Apple silicon runner 上打包，产出 `.app` / `.dmg`，并挂到该 tag 的 GitHub Release 上。

```sh
git tag -a v0.1 -m "Release v0.1"
git push origin v0.1
```

工作流跑完，tag 下会出现一个**已发布**的 Release，资产包括 `.dmg`、`mHost-go.app.zip`、`SHA256SUMS`、`build-metadata.txt`。

产物直接挂在 tag 页面上（`https://github.com/igevin/mHost-go/releases/tag/v0.1.2` 的 Assets 区），下载者不用去 Actions 里翻 artifact。Release 是不是 prerelease **由 tag 决定**：tag 带预发布后缀（`v0.1.2-alpha`）就是预发布，页面明确写「预发布」，也不抢 Latest；纯数字版本（`v0.1.2`）是正式版，会被标成 Latest。

tag 必须等于应用版本：发布脚本（`scripts/publish-release.sh`）会比对 tag 去掉 `v` 前缀后的版本与 `mygo.json` 的 `version`，对不上直接拒绝发布（避免 Release 标题写 v0.1.3、下载的却是 0.1.2 的 DMG）。所以发版前要先改 `mygo.json` 和 `internal/app/version/version.go` 里的版本常量（两处必须一致，有测试盯着）。

正式版（纯数字 tag）会抢 GitHub 的 Latest 标记，但补发旧 tag 不会：只有版本不低于当前 Latest 正式版时才拿 Latest。

> 不用 draft 的原因：draft 的 Release 真实地址是 `.../releases/tag/untagged-<sha>`，而且**draft 的 asset 不出现在 tag 页面的 Assets 区**——那儿的计数只含 GitHub 自动生成的 Source code (zip/tar.gz)。用 draft 发布等于产物没挂到 tag 下，下载的人看到的只有源码。

产物是 ad-hoc 自签名、未公证的 Alpha，下载后按 [phase-3 真机验证清单](phase-3/alpha-verification.md) 在 M 系列 Mac 上验证。验证不通过就补发一个新版本，而不是把发布卡在 draft 里等着。

已经打出去的 tag 不会因为工作流后来才加上而自动补发。这种情况用工作流的手动触发补发：在 Actions 页选 `Release` → Run workflow → 填入 tag（例如 `v0.1`）。手动触发时工作流仍按 tag 检出代码，产物与 tag 指向的提交一致。

### 三个工作流各管一段

| 工作流 | 触发 | 跑在哪 | 内容 |
| --- | --- | --- | --- |
| `CI`（`ci.yml`） | push master / PR | ubuntu | 格式、vet、单测、竞态、交叉编译 |
| `Alpha packaging`（`phase-2.yml`） | push master / PR | macOS | 打包 `.app` / DMG + 校验（含挂载 DMG 验镜像内容），上传 artifact |
| `Release`（`release.yml`） | push `v*` tag | macOS | 打包 + 校验 + 发布该 tag 的 Release（预发布标志按 tag 判定） |

tag 的发布路径只在 `release.yml` 里，`phase-2.yml` 不监听 tag——否则同一个 tag 会打两次包，白白吃掉 macOS 分钟。

### 本地演练发布

`scripts/publish-release.sh` 是发布工作流里的那两步，可以本地单独跑：

```sh
make package-darwin                              # 先在 macOS 上产出 .app + DMG
scripts/publish-release.sh prepare v0.1          # 压缩 .app、重算 SHA256SUMS、生成说明
scripts/publish-release.sh prepare v0.1 --dry-run
scripts/publish-release.sh publish v0.1 --dry-run
```

`publish` 需要 `GH_TOKEN` 或 `GITHUB_TOKEN`，并且是幂等的：Release 已存在时覆盖同名 asset，不会因为重跑工作流而失败。

### tag 版本必须等于应用包版本

应用版本只有一个来源：仓库根目录的 `mygo.json` 的 `version`。它同时决定打包出来的 `CFBundleShortVersionString`、DMG 文件名与应用运行时显示的版本；Go 侧的常量在 `internal/app/version`，并有测试盯着它跟 `mygo.json` 不漂移。

发版时用同一个版本号打 tag（如 `v0.1.2` 对应应用版本 `0.1.2`），这样 Release 标题、下载到的文件名、应用显示的版本三者完全一致。**两者不一致会被发布脚本直接拒绝**（`scripts/publish-release.sh`），校验脚本也会先给一次警告。改版本要同时改 `mygo.json` 和 `internal/app/version` 的常量，测试会拦住只改一处的情况。

## PR 会自动跑什么

每个指向 master 的 PR 会并行触发三个工作流：

| 工作流 | 跑在哪 | 内容 |
| --- | --- | --- |
| `CI`（`ci.yml`） | ubuntu | `gofmt` 格式门禁、`go vet`、单元测试 + 覆盖率、`go test -race` 竞态检测、`go build`、darwin/arm64 交叉编译 + vet |
| `Alpha packaging`（`phase-2.yml`） | macOS | 打包 `.app` / DMG、签名、包内校验（DMG 镜像内容也校验） |
| `AI Code Review`（`ai-review.yml`） | ubuntu | 以 `gevinyu` 身份在 PR 上发一条 AI 审查意见 |

### AI 审查的性质

审查是**建议性（advisory）**的：它发的是 `COMMENTED` review，不计入 mergeability，不会挡住合并。
判定权仍在人手里——AI 只提供信息，不构成门禁。

结论会分成三档：

- ✅ **可以合并**——没有发现需要处理的问题；
- 🟡 **建议改进**——不影响正确性，可以合并；
- ⛔ **需要修改后再合**——存在必须先处理的问题。

复审时会把上一轮结论喂回模型，因此**只报本轮新增的问题**；连续复审没有新增 🔴 时才会给「可以合并」。
每条审查开头都带被审查的 head SHA，评论里也会写明它取代上一轮哪一条。

### 几个容易误解的地方

- **fork PR 不做 AI 审查。** CI 与打包照跑，但审查会跳过——审查用的凭据是个人 PAT，不对外部作者的 PR 暴露。
- **审查依据只信 master 上的版本。** 评审标准（`.github/ai-review-prompt.md`）与防线（`.github/ai-review/guard.ts`）都从 master 恢复，PR 里的副本不可信。master 上缺这两个文件时审查直接拒绝运行，不会降级成一份无标准、无防线的自由审查。
- **审查程序本身也来自 master。** 工作流用 `pull_request_target` 触发，执行的是 master 上的工作流定义，PR 只作为**数据**被读取，从不被执行。
- **审查能不能被触发，取决于一条仓库级 Actions 策略。** GitHub 自 2026-12-02 起在 public 仓库默认封禁 `pull_request_target`，仓库必须显式配置一条允许该事件的策略。被封时的现场很干净：run 结论是 `startup_failure`、零个 job、日志里没有报错，PR 上看起来就像「AI 审查没发现问题」。`AI Review Trigger Guard`（`ai-review-guard.yml`）盯这条链，被封时报红并给出修复方法；判定逻辑在 `scripts/check-ai-review-trigger.sh`。仓库这条策略已于 2026-12-04 建好（id `22438`，`enforcement=active`，覆盖本仓库全部工作流）——白名单里留着全部事件，只封这一个事件会把 CI 与打包一起封掉。
- **没配置密钥时是「跳过」而不是「失败」。** 缺少模型 API key 或 reviewer token 时审查不跑，check 保持绿色并在日志里告警。补齐密钥后重新触发即可自动开始。
- **diff 超过 2000 行会降级。** 此时只审核心目录（`internal`、`cmd`、依赖清单、CI 工作流与构建脚本）；PR 不涉及核心目录时改为审完整 diff。评论横幅会写明这次实际审的范围与是否被截断。

## 目录与端口约定

| 路径 / 端口 | 用途 |
| --- | --- |
| `build/local/` | `make build` 的本地二进制输出 |
| `build/darwin-arm64/` | mac 打包产物（.app / .dmg / 校验文件） |
| `resources/darwin-arm64/bin/mhost-dns-proxy` | 打进 .app 包内的 proxy 二进制 |
| `resources/icon.png` | 应用图标源图（1024×1024），mygo 自动识别 |
| `resources/AppIcon.icns` | 手工封装的多尺寸 icns，`mygo.json` 的 `macos.icon` 指向它 |
| `internal/desktop/assets/` | 菜单栏与 Dock 图标，`go:embed` 进二进制 |
| `design/logo/` | 图标设计稿与生成脚本；改设计后跑 `python3 design/logo/build_assets.py` |
| `53` | DNS proxy 默认监听端口，需 root，仅产品形态使用 |
| `1053` | 桌面端内置 DNS 服务端口，勿与残留进程冲突 |
| `15353` / `11053` | 本地调试约定的 proxy 监听 / 目标高位端口 |
