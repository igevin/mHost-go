# Phase 4 · DNS 模式 UI（#71 第一部分）

本文说明 DNS 模式 UI 的第一部分：**DNS Profile 的管理与规则编辑**。
状态呈现、开关与加密 DNS 提示在第二部分（见文末「还没做」）。

## 信息架构

沿用源项目 mHost 的做法：**Profile 分模式管理**。

| 页面 | 管的 Profile | 规则语义 |
| --- | --- | --- |
| Hosts | `mode=hosts`，存在 `profiles/hosts/` | 改写系统 hosts 管理块 |
| DNS | `mode=dns`，存在 `profiles/dns/` | 本地 DNS server 直接作答 |

两条规则语义完全不同，混在一页会让用户以为同一条规则在两个地方都生效。
所以 DNS 是独立的一页（导航第二项）。

DNS Profile 落在 `profiles/dns/` 不是实现细节，而是前提：`dnsreload.Source`
只扫这一层，规则文件放别处运行时就看不到。

## 规则文本

一行一条规则，格式与 hosts 规则同构：

```
<ip> <domain> [<domain> ...] [# comment]
```

差别在域名写法 —— 三种模式语义不同：

| 写法 | 含义 |
| --- | --- |
| `example.com` | 精确：只匹配域名本身 |
| `.example.com` | 后缀：匹配该域名**及其任意子域** |
| `*.example.com` | 通配：只匹配子域，**不含**域名本身 |

匹配优先级：精确 > 后缀 > 通配；同类里更长的（更具体的）域名优先；
完全同级时先出现的规则优先。

新建 Profile 从模板起步，模板里写清了这三种写法，用户不必猜。

### 与源项目 mHost 的语义差异（迁移必读）

源项目（Rust 版）的 DNS 规则是**后缀链匹配**：注册 `example.com` 会同时
匹配 `example.com`、`a.example.com`、`a.b.example.com`（更具体的优先）。

我们版把三种写法分开了，**`example.com` 只匹配域名本身**：

| 想达到的效果 | 源项目写法 | 我们版写法 |
| --- | --- | --- |
| 只匹配一个域名 | `example.com` | `example.com` |
| 匹配该域名及其全部子域 | `example.com` | `.example.com` |
| 只匹配子域（不含本身） | — | `*.example.com` |

从 mHost 迁过来的用户最容易踩这一条：在源项目里配了 `example.com` 就
以为整棵子树都管住了，在我们版里 `ads.example.com` 并不受影响。
**导入旧 Profile 后要检查一遍**：需要管整棵子树的，把域名补成
`.example.com`（含本身）或 `*.example.com`（不含本身）。

## 一套语义，三处使用

界面、服务层、运行时用的是**同一套**域名与规则语义：

```
界面编辑器 ──┐
             ├─→ internal/dnsprofile（解析/渲染 + 域名校验）
服务层  ────┘        │
                      └─→ internal/dnsrule（域名模式解析）
                              │
                              └─→ 运行时编译与匹配
```

`dnsprofile.ValidateDomain` 内部调的就是 `dnsrule.ParsePattern`：界面放行
的写法运行时一定认，运行时认的写法界面也不会拦。这条不变量由差分测试
守着（见下）。

## 交互

- **行内诊断**：编辑器把解析错误标在出错的行上（error 级），并给出行内
  提示。诊断与服务层保存用的是同一个解析器（`internal/dnsprofile`）。
- **保存**：草稿按 Profile 存在内存里，切换 Profile 不丢数据；有未保存
  改动时列表项上标 `Unsaved`，退出应用时也会被拦下（提示先保存）。
- **管理**：新建、复制、重命名、启停、删除、导入目录、导出 `.dns` 文件。
  导入逐项回报成功/跳过/失败原因，不是只给一个总数。
- **内容不合法拒绝保存**：存储里永远是合法规则；否则运行时会把写错的
  那几行静默丢掉，用户以为规则生效了。

## 差分语料

`fixtures/dns/rules-corpus.json` 是 Phase 4 的共享语料（`dnsrule`、
`dnsserver` 的测试与本 issue 的差分验收共用）。

差分测试 `TestCorpusBehaviourThroughProfileText`
（`internal/dnsserver/corpus_profile_test.go`）把语料先写成 **Profile 规则
文本**（用户在编辑器里写的东西），再走一遍完整链路：

```
语料 → 规则文本 → dnsprofile.Parse → storage.Profile
      → dnsrule.Compile → dnsserver 查询 → 与语料期望比对
```

这样验收的是「界面与运行时之间那条缝」，而不只是引擎内部行为。

## 状态呈现（第二部分）

状态不是一个开关。系统 DNS 可能被用户改掉了、proxy 可能已经退出、上一轮
可能留下没收干净的接管 —— 这些情况下界面如果说“运行中”，用户会以为规则
生效着。

判定逻辑放在 `internal/dnsstatus`（纯逻辑，可完整测试）：

| 状态 | 什么时候 | 用户看到什么 |
| --- | --- | --- |
| `needs_manual_recovery` | 上次恢复失败 | 系统 DNS 可能还指着 127.0.0.1，请手工改回或重启应用 |

| `leftover` | 应用崩了，留下没收干净的接管 | 系统 DNS 还指着本地解析器，提供恢复入口 |
| `proxy_gone` | proxy 进程不在了 | 规则已经不生效，提供恢复入口 |
| `mismatch` | 系统 DNS 被用户改掉了 | 与系统不一致，提供恢复入口 |
| `running` | 一切正常 | 正在本地作答，其余走系统 DNS |
| `off` | 没开 DNS 模式 | 系统用你自己的 DNS 设置 |

判定输入来自 `dnsruntime.Runtime.Status()`：应用以为的状态（`Running`）、
proxy 是不是还活着、系统当前实际用的 DNS、有没有没收干净的恢复记录、
系统加密 DNS 的状态。

**恢复失败要看得见**：`ErrManualRecoveryRequired` 会被记下来（`Runtime` 的
`manualRecovery` 标记），状态卡据此显示「系统 DNS 可能还指着 127.0.0.1」，
并给出明确的手工恢复指引。启动恢复的错误也呈现在壳层横幅上 —— 任何页面
都看得见（那种情况下用户可能已经上不了网）。

**加密 DNS**：系统自带 DoH 开着时，系统的解析请求可能直接走 DoH，不经过
本机的 127.0.0.1 proxy —— 那些域名就不受 DNS 规则管。状态卡会明确提示。

**恢复引导**：状态卡上的 “Restore System DNS” 就是出路 —— 点一下把系统
DNS 还回去（恢复成**接管前**的值，规则随之不再生效），不用用户自己去翻
网络设置。

> 恢复只写回**接管时改过的那个网络服务**。用户在接管期间换了网络时，
> 活动服务上的 DNS 不是本应用留下的（可能是用户自己的本地解析器配置），
> 恢复时不会去动它。

## 开关与接线

- **开启/停止**：状态卡上的按钮接 `dnsruntime.Runtime` 的 `Start`/`Stop`。
  接管系统 DNS 要提权（弹管理员授权框），所以在 worker 侧做，界面不卡。
- **规则热加载**：UI 保存 Profile 后立刻 `dnsreload.Controller.Reload()`；
  规则文件被外部改过时靠轮询指纹发现。两条路最后汇到同一件事：换规则集，
  版本变了缓存整块作废。
  DNS 模式**没开**时也要留住新规则 —— 否则用户改了 Profile、下次开启时
  用的还是启动时的旧规则（改了规则却不生效）。
- **启动恢复**：`AlphaModel` 实现 `desktop.StartupRecoverer`，启动时收拾
  上一轮的残留接管。恢复没跑完之前不提供「开启 DNS 模式」的入口 ——
  否则恢复流程会把刚接管的系统 DNS 撤掉，界面却显示运行中。
- **退出清理**：`AlphaModel` 实现 `desktop.DNSCleaner`，App 把它注册成
  退出清理的一步（排在关闭模型之前：模型关闭会顺带停掉 DNS 运行时）。
  所有退出入口（托盘 Quit、Cmd-Q、SIGINT、SIGTERM、登出）都会走它。
- **运行期错误**：proxy 猝死通过 `Runtime.Errors()` 变成界面上的可见提示。

## 还没做

- #69 / #70 的真机矩阵在 UI 上的复现与记录（需要一台 macOS 测试机）。
- 差分语料与源项目逐条比对的结果记录（语料已就位，比对脚本待补）。
- DNS 页的规则预览（像 hosts 页那样“应用前先看会改什么”）。

## 系统 DNS 缓存：规则改了要立刻看得见

DNS 应答有三层缓存，规则变化时每一层都要照顾到：

| 层 | 机制 |
| --- | --- |
| 应用内应答缓存 | 规则版本变化时 `Engine.SetRules` 整块作废（含否定应答） |
| macOS 系统缓存（mDNSResponder） | **规则变化后由 root proxy 刷新**：`dscacheutil -flushcache` + `killall -HUP mDNSResponder` |
| 应用自己的规则集 | UI 保存 / 启停后立即 reload，外部改动靠 2 秒轮询 |

**为什么必须刷系统缓存**（真机验收确认的现象）：新增规则总是立刻生效
（没有缓存），但删除规则后旧域名还能解析几十秒（系统正缓存按 TTL 返回），
等它失效后再加回来却仍不通（系统把 NXDOMAIN 也缓存了）。系统不来问，
应用规则再新也没用。

**为什么不弹授权框**：`killall -HUP mDNSResponder` 需要 root。提权 proxy
本来就是 root 且在运行，应用只写一个 `proxy.flush` 信号文件，proxy 每
100ms 检查一次，看到就删掉并执行那两条命令。刷新失败只记日志、通过
`Runtime.Errors()` 上报，不影响规则重载本身，proxy 也不会因此退出。

## 上游可见性与安全闸

DNS 模式是**补充**：命中规则的域名按规则应答，其余域名转发给原来的
上游 DNS。上游一旦拿不到，规则之外的域名会全部 SERVFAIL —— 用户的
网络等于半个断网。

因此有两条硬规则：

1. **没上游、也没规则时就不接管系统 DNS**（`Runtime.Start` 的安全闸）：
   `manager.Start`（接管）之前先校验上游列表非空。
   - **有规则**：照常接管。规则不需要上游 —— 命中规则的域名照常解析，
     上游只影响其余域名。只放行一部分域名好过完全不放行（真机教训：
     闸门太硬会把用户已经能用的规则一起弄没）。这时「没有上游」必须
     在状态卡上明确说出来。
   - **没规则**：接管了也是全都不通（纯断网），不接管。失败路径不留任何
     系统副作用（不写恢复记录、不起 proxy）。
2. **上游异常必须看得见**：
   - `Server.SetUpstreamServers` 返回错误，不再静默吞掉（旧上游保留，
     但错误报出来）；
   - `Runtime.Status` 带上 `UpstreamServers` 与 `UpstreamError`；
   - 状态判定新增 `no_upstream` 状态：**上游为空时不说“运行中”**，
     改成「No upstream DNS is available」；
   - 状态卡显示当前上游地址，异常时另起一行显示原因。

界面上的用户动作也不同：`no_upstream` 给的是 Turn Off / Restore
System DNS（去查网络设置），不是重开 DNS 模式。

> 上游探测本身不够准的问题（VPN / 热点 / 企业网下读不到 DHCP DNS、
> Tier 分层、公共兜底）见 #88。

## 刷新系统缓存不能撤销接管

规则变化后要刷系统 DNS 缓存（mDNSResponder 的正缓存与否定应答都不
认规则版本）。刷缓存的动作**本身可能把接管弄没**：

`killall -HUP mDNSResponder` 会让 mDNSResponder 重读自己的配置，它可能
改用 `/etc/resolv.conf` 里的地址 —— 那里通常没有 `127.0.0.1`
（`networksetup` 改的是网络偏好设置，不改 `/etc/resolv.conf`）。

表现极具迷惑性：DNS 模式还显示「运行中」，规则却一条都不生效；而其它
域名因为走回了原来的 DNS 又能解析 —— 看起来像“修好了”。

所以 flush 前后都要确认接管是否还在（系统 DNS 是否指着 `127.0.0.1`）：

- 刷新前就不在（用户自己改了 DNS）→ 只做 `dscacheutil -flushcache`，
  **不 HUP**，不碰用户的设置；
- 刷新前在 → HUP 之后复查，**不在了就把接管写回去**。proxy 是 root，
  写回去不用弹授权框。

## 上游分层（#88）

上游不是「读一次就定下来」的，它按层找，**越靠前越优先**：

| 层 | 来源 | 说明 |
| --- | --- | --- |
| live | `networksetup -getdnsservers <活动服务>` | 接管期间用户改过系统设置就跟着走 |
| manual | 接管前记下的手动 DNS | 用户的意图，不被别的东西顶掉 |
| system | `scutil --dns` 的 nameserver | 系统解析器真正在用的：DHCP 下发、VPN 推送、MDM 配的都在里面，**且不依赖默认路由** |
| dhcp | `ipconfig getoption <设备> domain_name_server` | 遍历所有接口（默认路由那个可能是 utun/p2p，读不到） |
| public | `8.8.8.8` / `1.1.1.1` | **默认关闭**，用户显式勾选才启用 |

**为什么加 scutil 这一层**：接管之后手动 DNS 变成 127.0.0.1，DHCP 下发的
地址只有 ipconfig 读得到 —— 而 VPN 时默认路由在 utun 上，按默认路由找
设备会失败。`scutil --dns` 报的是解析器真正在用的服务器，不受这些影响。

**为什么公共兜底默认关闭**：公共 DNS 会绕过用户自己的 DNS 选择（用
AdGuard、内网 DNS、自建 DoH 的用户不希望自己的解析被送到 8.8.8.8）。
源项目 mHost 是直接兜底 + 打一行日志，用户看不见；这里摆在 DNS 页的
勾选框里，由用户决定。启用后状态卡会显示「from the public DNS fallback」。

**上游从哪来要看得见**：状态卡显示 `Upstream DNS: 9.9.9.9 (from the
DHCP-provided DNS)`。排查「转发去了哪里」时，这比一个地址列表有用。

**刷新失败不能让监视器退出**：切网络时上游会短暂消失（读不到 DHCP
DNS）。监视器死了就再也不会更新，用户会一直卡在旧上游上。失败报出来，
然后继续轮询。
