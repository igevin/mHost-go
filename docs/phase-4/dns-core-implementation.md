# Phase 4 · DNS 内核实现说明（#68）

关联 issue：#68（父 issue #6）。范围：DNS 模式的**内核**——规则模型、查询
匹配、loopback DNS server、上游转发与响应缓存。

本阶段**不碰系统 DNS**：不绑定 53 端口、不提权、不改 `networksetup`。
那些是 #69 的事；退出清理与异常恢复是 #70；UI 与真机验收矩阵是 #71。

## 包结构

| 包 | 职责 |
| --- | --- |
| `internal/dnsrule` | 规则模型：域名模式解析、匹配优先级、从 DNS Profile 编译规则集 |
| `internal/dnscache` | 应答缓存：按 TTL 过期、否定应答短 TTL、容量上限 |
| `internal/dnsserver` | DNS server：loopback 监听、规则作答、上游转发、并发与超时 |
| `internal/dnsreload` | 规则热加载：磁盘加载、内容版本、文件监视 |

数据流：

```
查询报文 ──▶ dnsserver.Engine
              ├─ 规则命中（A/AAAA）──▶ 自己生成应答
              ├─ 缓存命中 ──────────▶ 改回事务 ID 后回包
              └─ 其余 ──▶ dnsserver.Upstream（UDP 明文）──▶ 缓存 + 回包
```

## 域名匹配语义

规则里的域名有三种写法，语义各不相同：

| 写法 | 语义 | 例子 |
| --- | --- | --- |
| `example.com` | 精确：只匹配域名本身 | `example.com` 命中，`www.example.com` 不命中 |
| `.example.com` | 后缀：匹配域名本身及其任意子域 | `example.com`、`a.b.example.com` 都命中 |
| `*.example.com` | 通配：只匹配子域，不含域名本身 | `a.example.com` 命中，`example.com` 不命中 |

优先级：**精确 > 后缀 > 通配**；同一类里域名更长（更具体）的优先；完全
同级时先出现的规则优先。

地址族也参与筛选：IPv4 规则不回答 AAAA 查询，IPv6 规则不回答 A 查询，
两者都存在时各答各的。只有 A 与 AAAA 走规则，其它类型（MX、TXT 等）
一律透传上游。

规则来源是 `storage` 的 DNS Profile（`mode: "dns"`）里的 `HostRule`：

- Profile 或规则被禁用 → 不参与匹配；
- 规则没有 IP → 表示“这个域名交给上游解析”，不参与匹配；
- 域名非法 → 跳过这条规则并把问题汇总进 error（报错而不是静默生效，
  但一个笔误不该把整批规则一起作废）。

## 缓存

- 上游应答按应答里的最小 TTL 缓存，缓存时间上限 1 小时；
- 否定应答（NXDOMAIN、NODATA）用单独的短 TTL（默认 30 秒）；
- SERVFAIL、REFUSED **不缓存**：那是上游出问题了，缓存下来会把一次瞬时故障
  放大成持续故障；
- 缓存默认最多 4096 条，满了先丢过期条目再丢最早过期的；
- **规则优先于缓存**：规则随时可能被改，缓存里的旧应答不能压在规则上面；
- 缓存键包含 EDNS0 的 DO 位与客户端 advertised 的 UDP 载荷大小：缓存里存的是
  完整应答报文（含 OPT 记录），DNSSEC 请求与非 DNSSEC 请求不能互拿；
- 缓存命中时会把事务 ID 改回请求的 ID（缓存里的应答是别的查询存下来的）。

## 规则热加载

规则有两个来源：

1. **UI 保存 Profile** —— 保存后主动调 `dnsreload.Controller.Reload()`；
2. **外部编辑规则文件** —— `dnsreload.Source.Watch()` 轮询目录，指纹变了重载。

两条路最后都汇到同一件事：算出规则集的**版本号**，交给
`dnsserver.Engine.SetRules()`。版本号由规则文件内容算出（内容变了版本就
变了），版本一变，引擎把整块缓存作废——旧规则下的应答不该继续被回出去。

用轮询而不是 inotify：macOS 上没有稳定的 inotify 等价物，而规则文件改动
很稀疏，轮询开销可以忽略。

## 并发与超时

- 并发上游查询有上限（默认 256），超限**立刻失败**（SERVFAIL），不排队拖垮；
- 单次上游查询有超时（默认 3 秒），一个查询超时不影响其它查询；
- 上游按地址列表依次尝试，第一个有应答的算数。

## 安全边界

- **只监听显式 loopback 地址**：监听 `0.0.0.0` 之类的地址启动即报错，否则
  就成了一台开放的递归解析器；
- **上游不能指向 loopback**：系统 DNS 会被指向本机 `127.0.0.1`，上游再指向
  `127.0.0.1` 就是自己问自己（自递归）。测试里的假上游需要显式打开
  `AllowLoopbackUpstream` 才放行。

## EDNS0 为什么自己解析报文

`golang.org/x/net/dns/dnsmessage` 不认识 EDNS0 的 OPT 记录：unpack 和 pack
都会报 “parsing/packing of this type isn't available yet”。而 EDNS0 透传是
本阶段的明确要求，所以查询报文按 wire format 自己解析（`internal/dnsserver/
wire.go`）：

- 解析出事务 ID、问题与 EDNS0（UDP 载荷大小、DO 位）；
- 转发上游时**原样发出去**，上游的应答也**原样回给客户端**，EDNS0 与未知
  记录类型都不用操心；
- 规则作答时按请求补一条 OPT 记录（应答头的附加记录数加一，末尾追加）。

## 语料

`fixtures/dns/rules-corpus.json` 是“规则集 + 查询 + 期望结果”三件套，
覆盖精确/后缀/通配命中、无命中、冲突优先级、地址族过滤、类型过滤等场景。
`internal/dnsserver` 的测试按它跑一遍，#71 的差分验收共用同一份语料。

## 后续

- #69：把内核接到 53 端口与系统 DNS 生命周期（提权、恢复、互斥检测）。
- #70：退出与异常路径清理，下次启动恢复。
- #71：DNS 模式 UI 与 macOS 真机验收矩阵。
