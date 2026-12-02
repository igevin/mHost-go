# Phase 4 · DNS 接管与系统 DNS 生命周期（#69）

本文记录 #69 的实现：把 Phase 0 的原型补成生产可用的链路——独立提权
proxy 接管 53 端口，把系统 DNS 安全地切到 loopback，并保证任何失败路径
都能把用户的系统 DNS 恢复回去。

> 这一阶段是 Phase 4 里**唯一会修改用户系统 DNS** 的部分。真机验证要重点
> 盯防：任何一条失败路径都不能留下不可用的系统 DNS。

## 模块分工

| 包 | 职责 |
| --- | --- |
| `internal/dnslifecycle` | 系统 DNS 生命周期：快照、接管、恢复、状态探测、互斥检测、加密 DNS 探测 |
| `internal/dnsruntime` | 组装层：本地 DNS server + 上游 + 提权 lifecycle 接成一条链路 |
| `internal/dnsupstream` | 跟踪系统 DNS，把它当上游；过滤本机地址，换上游时通知 |
| `internal/dnsserver` | 本地 DNS server（#68），本轮新增 `SetUpstreamServers` |
| `internal/dnsproxy` | 53 端口的提权转发进程 |
| `internal/elevate` | 提权脚本与错误分类（本轮抽出共享模板与 `Classify`） |

## 接管流程

```
Start
 ├─ 互斥检查：有没有别的实例正在接管（有就拒绝，不抢）
 ├─ 恢复上一次遗留的会话（应用崩溃留下的）
 ├─ 快照原始 DNS（过滤 loopback）
 ├─ 与上次记录对比：不一样说明用户（或 DHCP）动过 → 拒绝并说明
 ├─ 持久化恢复记录（含 owner：PID + 实例 ID）
 ├─ 启动提权 proxy（绑定 127.0.0.1:53，转发到本地 DNS server）
 ├─ 把系统 DNS 切到 127.0.0.1
 ├─ 读回验证：不是 127.0.0.1 就回滚（停 proxy + 恢复原 DNS）
 └─ 监控 proxy 进程：它死了就恢复系统 DNS 并报错
```

## 关键决策

### 写完必须读回验证

`networksetup` 报成功不等于系统真的换了 DNS。切到 loopback 之后立刻读回
一次，不是 `127.0.0.1` 就当没接管成功：停掉 proxy、恢复原始 DNS、报错。
不做这一步的话，系统 DNS 可能停在半路——用户既没有解析能力，也看不到
任何提示。

### 错误分三级

| 情况 | 行为 |
| --- | --- |
| 规则/配置文件坏了 | 不换规则，旧规则继续用（#68 的做法） |
| 系统 DNS 被手动改过 | **不接管**，报错说明差异；用户确认后可用 `StartForce` |
| 写系统 DNS 失败 | 停 proxy + 恢复原始 DNS + 保留恢复标记 |

用户手动改过 DNS 时不静默覆盖：默认拒绝接管并说明“上次看到的是什么、
现在是什么”。UI 上给一个“仍然接管”的入口（#71 接线），走 `StartForce`。

判定只看 DNS 服务器，不看网络服务名：从 Wi-Fi 换到以太网时服务名会变，但
那不是“手动改了 DNS”，不该拦下接管（换了网络就重记一份基线）。

> 注意：DHCP 换了 DNS 服务器也会触发这个提示（macOS 分不清“DHCP 给的”和
> “用户设的”）。提示文案里写明两种可能，由用户判断。

### 互斥检测不靠猜

恢复记录里写着 owner（PID + 随机实例 ID）。启动时如果记录还在、且 owner
进程还活着、且那个 PID 确实还是本应用的 proxy、且不是自己 → 说明另一个
实例正在接管，直接报 `ErrAnotherInstanceRunning`，**既不抢也不恢复它的
状态**。

owner 进程已经没了（上次崩溃）才走恢复流程。PID 会被复用，所以还要叠一层
“这个 PID 确实是本应用的 proxy”的校验（比对可执行文件完整路径）：只看
“PID 还活着”会把不相干的进程当成另一个实例，结果是既接管不了也恢复不了，
系统 DNS 卡在 loopback。

用户明确要求恢复时，走 `RecoverForce`：跳过互斥检查，把系统 DNS 还给用户。

源项目 mHost 或其它程序接管了系统 DNS 的情况：系统 DNS 指向 loopback
却没有我们的恢复记录 → 同样拒绝启动，并说明“可能有别的程序在控制系统
DNS”，不静默抢占。

### 上游永远不是本机地址

三层防护：

1. `dnsupstream` 过滤掉 loopback、unspecified、link-local 和**本机各接口
   的地址**；
2. `dnsserver.NewUDPUpstream` 拒绝 loopback 上游；
3. `dnsproxy` 拒绝把查询转发到 53 端口（自己问自己）。

接管之后系统 DNS 指向 127.0.0.1，这时读到的上游就是自己。所以接管前先
把原始 DNS 记下来（`UpstreamSource.SetFallback`），读不到可用上游时用它
兜底。

### 网络变化时刷新上游

`dnsupstream.Resolver.Watch` 定期读系统 DNS，比对变化，变了就通知。
`dnsserver.Engine.SetUpstream` 换上游并**作废缓存**：旧应答是按旧上游
得出的。

接管之后系统 DNS 指向 127.0.0.1，读到的上游是自己，所以上游分两种来源：

- **接管前是手动 DNS**：手动设置跟着系统设置走，切网络也不变，用接管前
  记下的地址；
- **接管前是 DHCP**：用 `ipconfig getoption <device> domain_name_server` 读
  当前网络 DHCP 下发的地址 —— 切 Wi-Fi、DHCP 续租都能跟上，读不到时退回
  接管前记下的地址。

接管期间用户改了系统设置时，实时读到的非 loopback 地址优先。

### 加密 DNS 探测

系统自带 DoH 开着时，系统的解析请求可能直接走 DoH，不经过本机 proxy，
DNS 规则就管不到那些域名。`dnslifecycle.EncryptedDNSDetector` 探测两处：

- `scutil --dns` 输出里的 `encrypted` 标记或 DoH 地址；
- `/etc/resolver/*.plist` 里的 `<key>encrypted</key>`。

判定依据会一并返回（`Sources`），界面上要说明白“为什么这么认为”。

> 探测是启发式的：不同 macOS 版本把状态放在不同地方。真机上要确认一遍
> 开启/关闭时的表现，见验收清单。

### 权限边界

- 只监听显式 loopback：proxy（53）与本地 DNS server（1053）都拒绝非
  loopback 地址；
- proxy 身份校验比对**完整路径**（`ps -o comm=`），不是文件名：只比名字
  的话，别人放一个同名文件就能骗过检查，我们会去停一个不属于本应用的
  进程；
- 运行时文件权限：应用自己写的（PID、关机信号、恢复记录）0600，运行目录
  0700；**就绪文件例外**，它是 0644 —— proxy 以 root 运行、由 root 创建，
  而读它的应用进程是普通用户，0600 会让应用读不到 PID，就绪检查永远
  不通过。文件里只有一个 PID，没有敏感信息；
- 提权脚本统一走 `elevate.Script`：关闭 AppleScript 默认的 120 秒超时，
  别让用户在密码框输入时被超时打断。Go 侧**不再给提权调用套内部
  deadline** —— 那个 deadline 会把“人类输密码”的时间算进去，用户超过
  15 秒就被杀掉，看到的只是超时；边界由调用方的 ctx 决定；
- 提权失败分类清楚：**用户取消**（`ErrCanceled`，系统 DNS 没动过，可以
  直接重试）与**授权失败**（`ErrAuthFailed`，密码错了）分开报。

### 接口名白名单

只有白名单里的网络服务能被改（Wi-Fi、Ethernet、USB 网卡、Thunderbolt
Bridge/Ethernet），其它名字直接拒绝。

## 未做 / 留给后续

- **launchd 守护化**：v1 走前台 spawn + 一次 osascript 提权；proxy 崩了由
  应用内的监控兜住，launchd 化留作 Phase 4 后续。
- **TCP 53**：不监听，只做 UDP。
- **DoH/DoT 上游**：不做。
- **界面接线**：DNS 模式 UI、接管确认弹窗、加密 DNS 提示都在 #71。
- **真机验收**：需要一台 macOS 测试机，按下面的清单跑。

## 真机验收清单

授权类：

- [ ] 授权弹窗接受 → 接管成功，系统 DNS 变成 127.0.0.1
- [ ] 授权弹窗取消 → 明确提示“已取消”，系统 DNS 没动
- [ ] 密码错误 → 明确提示“授权失败”，系统 DNS 没动
- [ ] 授权框放着不管 → 超时后明确报错，不留下半接管状态

生命周期：

- [ ] 正常启停 → 恢复后读回验证通过
- [ ] 重复切换（开→关→开→关）→ 每次都恢复正确
- [ ] proxy 启动失败 → 系统 DNS 恢复
- [ ] proxy 运行中死亡 → 系统 DNS 自动恢复
- [ ] 残留 proxy 停不掉（路径变了/进程被复用）→ 系统 DNS 仍要恢复，停进程的问题单独报错
- [ ] 退出超时 → 明确报错，恢复标记保留

DNS 状态：

- [ ] DHCP 形态的原始 DNS → 快照与恢复都对
- [ ] 手动形态的原始 DNS → 快照与恢复都对
- [ ] 用户在系统设置里改了 DNS 后再开启 → 提示差异，不静默覆盖
- [ ] 用户在系统设置里改了 DNS 后再关闭 → 正常恢复
- [ ] 从 Wi-Fi 换到以太网 → 不误报“手动改过 DNS”，正常接管

网络：

- [ ] 断网 → 上游变化被刷新，查询不卡死
- [ ] 切 Wi-Fi → 上游跟着换
- [ ] DHCP 换 DNS → 上游跟着换
- [ ] 上游列表里不出现本机地址（防自递归）

共存：

- [ ] 源项目 mHost 在跑 → 拒绝启动并说明原因
- [ ] 另一个 mHost-go 实例在跑 → 拒绝启动并说明原因
- [ ] 加密 DNS 开着 → 界面明确提示可能绕过本地 proxy

## 验证

- `go test ./...` 全绿；`dnslifecycle` / `dnsupstream` / `dnsserver` /
  `dnsproxy` 跑 `-race` 通过；`gofmt`、`go vet`、darwin/arm64 交叉编译与
  vet 通过。
- 授权错误分类、提权脚本模板、身份校验、可编程的 fake 上游都有单测。
