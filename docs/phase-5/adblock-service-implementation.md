# AdBlock 服务层与运行时接线（#109 PR-A）

父 issue：#106。子 issue：#109。本文件记录 PR-A 的实现：把 `internal/adblock`
接成界面能用的服务，并挂到 DNS 运行时上。页面（PR-B）与真机验收（PR-C）
不在这里。

## 为什么要这一层

`internal/adblock` 是无状态的部件：存储、抓取、解析、匹配引擎，各自都能
单独测。但界面需要的是「改完就生效」的操作，而且有三处状态必须对齐：

| 位置 | 内容 |
| --- | --- |
| 内存 | 界面渲染用的 `State` |
| 磁盘 | `adblock.json` + `adblock-cache/{id}.txt` |
| 引擎 | 原子快照，DNS server 直接读 |

`internal/app/adblocksvc` 负责让这三处一致。

## 一把锁管状态

`adblock.Refresher` 与 `adblock.CompileRules` 都**不加锁**（#125），调用方
负责串行化对同一个 `State` 的读写。这一层用 `mu` 把「读状态 → 改 → 写回」
整段包起来。

**落盘失败时内存状态不变。** 界面上「改了」而磁盘上没改，下一次启动就回到
旧值 —— 那比直接报错更糟。`commitState` 的顺序是：拷贝 → 改 → `Save` →
换入，`Save` 失败就在换入之前返回。

## 编译不在状态锁里，增量路径不重读缓存（#138）

全量编译要重读全部缓存并重建三套规则集，50 万条规则实测约 443ms。放在
`mu` 里会把界面读状态堵住；放在 UI 线程的点击回调里会顿一下。所以：

1. **编译在锁外**：`syncEngine` 先在 `mu` 里拷一份状态，解锁后编译。编译
   结束后在 `engineMu` 里**重新读一次最新状态**（开关、白名单），屏蔽规则
   用这次编译的结果、开关与白名单用最新的，再换入引擎。`compileMu` 串行化
   编译；
2. **改开关、白名单走增量路径**：`SetEnabled` 只调引擎的 `Engine.SetEnabled`
   （复用规则集指针），`AddWhitelist` / `RemoveWhitelist` 只调
   `adblock.CompileWhitelist` + `Engine.SetWhitelist`，**不读缓存**。实测
   50 万条规则下：切开关约 0.14µs、换白名单约 0.84µs；
3. **问题分两份存**：`blockIssues`（来源与缓存有关，来自上一次全量编译）与
   `whitelistIssues`（改白名单时重算）。`Issues()` 按 load + block +
   whitelist 的顺序合并 —— 与原来 `CompileRules` 的顺序一致。

**引擎更新串行化（AI Review 抓到）**：只靠 `compileMu` 挡不住不走编译的增量
路径 —— 编译期间用户切的开关会被编译结束时那份旧快照盖掉（磁盘说已开启、
引擎却是关的）。所以加了 `engineMu`：全量与增量的「读最新状态 → 写引擎」都
在它里面做，谁后写谁读到的就是最新状态。锁序 `compileMu → engineMu → mu`。
增量路径只拿 `engineMu → mu`，不会被一次长编译堵住（编译不持有 `engineMu`）。

顺带一个取舍：**关着的时候也照样编译屏蔽规则**（原来关着就不装，省内存）。
50 万条约 28MB，换来的是「切开关不重读缓存」；关着的时候引擎第一步就放行，
规则不影响裁决。

## 抓取不在状态锁里

网络慢的时候界面还得能读状态，所以刷新是三段：

1. **锁内**：确认来源还在，拷一份状态；
2. **锁外**：`Refresher.Refresh` 抓取、解析、写缓存；
3. **锁内**：只把「抓取结果」那几栏（`last_fetched_at`、`last_error`、
   `rule_count`、`etag`、耗时、失败时间）写回当前状态的拷贝并 `Save`
   （`applyRefreshResult`）；
4. **锁外**：`syncEngine` 编译并换入引擎。

第 3 步只写那几栏，是因为抓取期间用户可能改了名称、地址、开关或应答方式
—— 那些不该被一次抓取覆盖。整份状态替换会丢掉并发的白名单改动
（`TestRefreshKeepsConcurrentConfigChanges`）。

`refreshMu` 另外串行化刷新：两个刷新同时写同一个缓存文件、同时改同一个
来源记录，只会让「谁赢了」变得不可解释。

### 落盘失败但缓存已更新

刷新器先写缓存、后由这一层写状态。状态写失败时返回
`the rules were fetched but the state could not be saved: …`，但**引擎照样
同步** —— 引擎跟磁盘上的缓存走，不能让规则和缓存对不上。

## 来源的校验放在添加时

`adblock.ValidateSourceURL`（新增导出）让界面在添加来源时就校验地址：把
校验留到抓取那一步，用户要等一次抓取失败才知道地址写错了。名称、应答
类型、格式同样在 `commit` 之前校验 —— 被拒绝的输入不写任何文件。

**换地址或格式会丢掉旧缓存。** 旧缓存里的规则不再是这个来源的规则，留着
它用户会以为新列表已经在拦；删掉之后界面显示「还没有抓取过」
（`source_without_cache`）。只改名称不动缓存。

顺序是**先删缓存、再改状态**：反过来（先落盘新地址、再删缓存）在删失败时
会留下「新地址 + 旧规则」这种自相矛盾的状态 —— 用户以为换了列表，拦的
还是旧的。删不掉就整个更新不做：来源仍然指向旧地址，旧规则仍然属于它
（AI Review 第二轮）。

删除来源时连缓存一起删（删不掉会报错，不静默）。

### 丢弃抓取结果时清掉旧的成功记录（AI Review 第二轮）

「抓取期间来源被改」那一支除了删缓存，还要把 `rule_count` 与
`last_fetched_at` 归零：缓存都不在了，上一次成功的数字没有对应物，留着会
让界面同时显示「N 条规则」和「还没有缓存」两条互相矛盾的信息。

### 刷新与配置变更的竞态（AI Review 第一轮）

`refreshMu` 只串行化「刷新」，而改来源、删来源只拿状态锁 —— 一次正在抓取
的刷新能和它们交错：

- 刷新在抓 A → 用户把来源改成 B（`UpdateSource` 删掉旧缓存）→ 刷新随后把
  **A 的规则写进缓存**并把「抓取成功」写回 B 的记录：用户以为换到了新
  列表，拦的还是旧列表；
- 刷新期间来源被删 → 抓取线程仍然写缓存，留下没人清理的孤儿文件。

修法不是让配置变更也去抢 `refreshMu`（那会让界面在一次 30 秒的抓取期间
卡住），而是**写回之前核对来源还是不是发起时那一个**：

- 地址或格式变了：删掉刚写进去的缓存、把原因记进 `last_error`、返回错误；
- 来源被删了：删掉缓存，返回错误。

抓取结果被丢弃时**不写回**「抓取成功」那几栏 —— 界面不能显示「刚刚抓取
成功」而引擎里是旧列表的规则。

## 自动刷新

间隔有上限：`maxAutoRefreshHours = 8760`（一年）。没有上限的话，足够大
的小时数会让 `time.Duration` 溢出成负值，`time.NewTimer(负值)` 立刻触发
—— 自动刷新变成不停抓取的忙循环（源项目里这个字段是 `u32`，手工编辑或
旧文件都可能带来这种值）。`SetAutoRefresh` 拒绝超限值；读进来的超限值报
一条 `refresh_interval_too_large` warning，等待时长按上限夹住。

`StartAutoRefresh(ctx)` 起一个后台循环，每轮重新读设置：

- 开着且间隔 > 0：等一个间隔，然后 `RefreshAll`（只刷启用的来源）；
- 关着或间隔为 0：等一个 `idle`（默认 1 分钟）再复查 —— 用户随时可能再
  打开它。

**设置改了要立刻重新计时**（AI Review 第二轮）。循环原来在开头读一次
设置然后一睡到底：用户把间隔从 24 小时改成 1 小时，实际还要等最多 24
小时，看起来就像设置没生效。现在等待期间监听 `settingsChanged`，被通知后
重新读设置、重新计时（不抓取）；到期时再确认一次开关，等待期间用户可能
已经把它关掉了。

`Close()` 有两道独立的停止：取消循环的 context，以及 `closed` 原子量让
`Refresh` 直接报错（后到的那次抓取也不会再写文件）。`Close` **不抢状态
锁** —— 状态锁可能被一次卡住的抓取持有，退出清理不能被它拖住。

`SweepTemporaries()`（#125 引入、此前没有调用方）在这里接上：启动时清掉
上一次崩溃留下的临时文件，清不掉只记一条 warning，不挡启动。

## 运行时接线

`dnsruntime.Options.AdBlock` 在 `Start` 时交给本地 DNS server；
`Runtime.SetAdBlock` 支持运行中热换，也支持还没开的时候先换（和规则一个
道理：那次换入不能被丢掉）。

引擎由 `adblocksvc` 长期持有，规则与开关在引擎内部是原子快照 —— 所以
**运行中不需要通知 server**，界面改完立刻在查询路径上生效。

`alphaboot` 先组广告屏蔽服务，再把引擎交给 DNS 运行时；状态读不出来时
服务为 `nil` + 一条 `adblock_unavailable` warning，应用照常启动。状态与
缓存放在数据目录根（`adblock.json` + `adblock-cache/`），与源项目同一
布局。

## 全链路回归（#141）

`e2e_test.go`：真实 HTTP 抓取 → 缓存文件 → 编译 → 引擎 → **真实 UDP DNS
应答**（上游也是一个真实的 UDP DNS 服务器）。每一段都有测试，但段与段之间
的缝以前没人守 —— #139 那种「抓到了、写了缓存、读回来少一条」只能靠真机
发现。

覆盖：两种 blocklist 格式、0.0.0.0 与 NXDOMAIN 两种应答、后缀匹配、AAAA
命中 IPv4 规则回 NXDOMAIN、白名单最高优先、开关打开立刻生效（即使答案已进
DNS 缓存）、关掉立刻恢复、`rule_count` 与引擎规则数一致、统计计数器。

把 `RenderCache` 或 `parseCanonicalCache` 改坏、抓取侧回到不查长度、白名单
不再最高优先、开关不接引擎 —— 这条测试都会红（5 条变异验证过）。

## 测试

`internal/app/adblocksvc/service_test.go`（17 个用例）：

- 启动：默认状态、清临时文件、损坏文件报 `corrupt_state`、读不出来返回
  错误；
- 开关与自动刷新：落盘、重启读回、未知字段原样保留、负间隔拒绝；
- 来源：六种非法输入不写文件、UUID、启停、改名/换地址、删除连缓存；
- 刷新：成功装规则并写元数据、失败保留旧规则与旧元数据、0 条规则算失败、
  未知来源、**抓取期间不持有状态锁**、**保留并发的配置改动**、只刷启用的
  来源；
- 白名单：规范化、重复拒绝、通配与 URL 拒绝、删除、白名单优先于拦截；
- 统计跟随引擎；8 个 goroutine 并发改状态后磁盘与内存一致；`Close` 之后
  不再抓取。

`internal/dnsruntime/adblock_test.go`（3 个用例）：`Start` 后被拦的域名真的
答 `0.0.0.0`（含子域）、运行中换引擎立刻生效、启动前换的引擎留给下一次
`Start`。

### 变异验证

| 变异 | 结果 |
| --- | --- |
| 抓取期间持有状态锁 | `TestRefreshDoesNotHoldTheStateLockWhileFetching` 2.00s 失败 |
| 刷新整份状态覆盖 | `TestRefreshKeepsConcurrentConfigChanges` 失败 |
| `RemoveSource` 不删缓存 | `TestRemoveSourceDeletesItsCache` 失败 |
| 换地址不丢旧缓存 | `TestUpdateSourceDropsTheStaleCache` 失败 |
| 白名单不去重 | `TestWhitelistAddAndRemove` 失败 |
| 来源输入不校验 | `TestAddSourceValidatesBeforeTouchingAnything` 失败 |
| 落盘失败仍换入内存状态 | `TestCommitKeepsTheStateWhenTheFileCannotBeWritten` 失败 |
| `Close` 之后仍可刷新 | `TestCloseStopsTheAutoRefresh` 失败 |
| `Start` 不把引擎交给 server | 两条运行时测试失败 |
| `Start` 忽略启动前换入的引擎 | `TestRuntimeSetAdBlockBeforeStartIsUsedByStart` 失败 |
| `SetAdBlock` 不通知运行中的 server | `TestRuntimeSetAdBlockSwapsTheEngineWhileRunning` 失败 |
| 换地址后仍然写回抓取结果 | `TestRefreshDiscardsRulesWhenTheSourceChangedDuringTheFetch` 失败 |
| 来源被删后不清孤儿缓存 | `TestRefreshDiscardsRulesWhenTheSourceWasRemovedDuringTheFetch` 失败 |
| 间隔不夹上限（忙循环） | `TestAutoRefreshIntervalIsBounded` 失败 |
| `SetAutoRefresh` 不设上限 | `TestAutoRefreshIntervalIsBounded` 失败 |
| 读进来的超大间隔不报 | `TestAutoRefreshIntervalIsBounded` 失败 |
| 导入不搬 `adblock-cache/` | `TestImportEntriesCarryTheAdBlockCache` 失败 |
| 设置变了不重新计时 | `TestAutoRefreshPicksUpAnIntervalChange` 失败 |
| 丢弃抓取结果时不清旧的成功记录 | `TestRefreshDiscardsRulesWhenTheSourceChangedDuringTheFetch` 失败 |
| 删缓存失败仍然继续改状态 | `TestUpdateSourceKeepsTheSourceWhenTheOldCacheCannotBeRemoved` 失败 |
| 改回「先落盘、后删缓存」 | 上面两条都失败 |
| 不发条件请求 | `TestRefreshUsesTheETagAndKeepsTheRulesOn304` 失败 |
| 304 当失败 | 同上 |
| 没有缓存也发条件请求 | `TestRefreshSkipsTheConditionalRequestWithoutACache` 失败 |
| 304 时把空 body 当内容 | 同上（0 条规则 → 失败） |
| `Close()` 不关广告屏蔽 | `TestAlphaModelCloseStopsTheAdBlockBackgroundWork` 失败 |

「`Close` 不取消自动刷新」这一条**测不出来**：`closed` 门禁已经让抓取直接
报错，循环还在转但不会再发请求。行为上是对的（两道停止互为兜底），只是
没有单独的信号能区分。

### 过程中修掉的两个测试问题

1. `TestRefreshDoesNotHoldTheStateLockWhileFetching` 原来用 `sleep` 等抓取
   开始，`State()` 可能抢在 `Refresh` 拿锁之前返回 —— 变异后测试不是失败
   而是**挂到 10 分钟超时**。改成服务器用 channel 通知「抓取真的开始了」，
   变异后 2 秒内失败；
2. `TestAutoRefreshTicksAndStops` 原来等「服务器被访问过」就断言规则数，
   而命中计数在处理请求的第一行就加了 —— 偶发失败。改成等规则真的装进
   引擎。

### 条件请求（AI Review 第三轮）

自动刷新是这一层真正跑起来的；ETag 存了却不用，每次到期都把整份列表
（可达数十 MiB）重下一遍，还给用户「已支持增量更新」的错觉。

`Fetcher.FetchConditional(ctx, url, etag)` 带 `If-None-Match`；服务器答 304
时 `FetchResult.NotModified` 为 true、body 为空。`Refresher` 只在**有 ETag
且缓存还在**时发条件请求 —— 缓存不在了必须完整抓一遍，304 没有 body，
条件请求会让规则凭空消失。

304 算成功：缓存与规则数照旧，`last_fetched_at` 更新到这次检查的时间，
失败记录清掉。

### 退出路径（AI Review 第三轮）

`AlphaModel.Close()` 调 `Boot.AdBlock.Close()`。不接的话退出过程中后台刷新
可能正在抓取并往 `adblock.json` / `adblock-cache/` 写文件。

### 导入要连缓存一起搬（AI Review 第一轮）

`internal/storage` 的 `ImportEntries` 原来只搬 `adblock.json`。只搬状态文件
的话，从源项目导入之后来源都在、开关是开的，却一条规则都不拦，只能等
用户逐个刷新（或 24 小时后的自动刷新）。现在 `adblock-cache/` 与
`adblock.json` 成对搬运（`TestImportEntriesCarryTheAdBlockCache`）。

## 还没做的（PR-B / PR-C）

- 页面：DNS 二级入口 `Ad Blocking`、总开关、自动刷新、来源管理、白名单、
  统计、「需要 DNS 模式」那句说明、问题走统一通知位（#92）；
- 退出时调 `AdBlock.Close()`（当前靠进程退出）；
- 真机矩阵 6 条。
