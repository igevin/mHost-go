# Phase 4 · #70 退出与异常路径清理

> 目标：保证**任何退出或异常路径都不会把用户留在不可用的 DNS 上**，并让应用在下次启动时能收拾上一轮的残留状态。

实现说明见本文；真机验收清单在文末。

---

## 1. 一条清理流程，所有出口共用

新增 `internal/lifecycle`：

```
Coordinator
├── Step{Name, Run}   // 有序的清理步骤
├── Cleanup(ctx)       // 只跑一次；重复/并发调用返回第一次的结果
└── Cleaned()          // 是否已经清理过
```

`internal/desktop.App` 持有一个 `Coordinator`，并把它作为唯一的退出通道：

| 退出入口 | 路径 | 备注 |
| --- | --- | --- |
| 托盘 Quit | `OnBeforeQuit` → `finishQuit` → `Cleanup` | |
| Cmd-Q | 同上（应用菜单 Quit 走同一条路） | |
| SIGINT / SIGTERM | `lifecycle.WatchSignals` → `Cleanup` → `finishQuit` | 信号路径用 30 秒上限的独立 ctx，信号本身不会取消清理 |
| 系统登出 | `OnBeforeQuit`（`SessionEnding`） → `Cleanup`（3 秒上限） | 登出时不能再弹授权框，只能尽力恢复；失败就留记录，下次启动再恢复 |
| 应用崩溃 / `kill -9` | 应用自己跑不到清理 → 由提权 proxy 兜底（见第 3 节） | |
| 启动失败 | `defer a.Cleanup()` | |

要点：

- **注册的清理步骤排在关闭模型之前**：模型关闭通常会顺带停掉 DNS 运行时，等它关完再恢复就找不到运行时了。
- **先恢复系统 DNS，再停 proxy**：反过来的话，这两步之间应用被 `kill -9`，就会留下「系统 DNS 还指着 127.0.0.1、proxy 已经死了」的状态 —— 兜底的 guardian 也跟着 proxy 一起死了，用户彻底没有解析能力。先恢复的话，中间被打断只是多留一个孤儿 proxy（下次启动会清），系统 DNS 已经是好的。
- **启动新会话前先清孤儿 proxy**：不依赖恢复标记 —— 标记可能上一轮就清掉了，孤儿进程却还在占着 53 端口。
- **幂等**：清理只执行一次。托盘 Quit 和 Cmd-Q 几乎总是一起触发，重复恢复系统 DNS 会把用户刚恢复好的设置又搅一遍。
- **不递归退出**：清理里不会再次触发退出；`finishQuit` 有 `cleanupStarted` 闸门。
- **一步失败不挡后面的步骤**：停 proxy 失败也要继续恢复系统 DNS。
- 清理步骤可以注册：`app.AddCleanupStep(lifecycle.Step{...})`，#71 把「恢复系统 DNS」挂进去。

## 2. 恢复失败要说人话

`dnslifecycle.ErrManualRecoveryRequired`：恢复写回失败（提权被拒、系统设置被占用）时：

- **保留恢复记录** —— 下次启动还能再试，绝不静默丢弃；
- 恢复**成功**就清掉记录：系统 DNS 已经是好的，留着只会让下次启动再弹一次管理员密码框去重复恢复同一份 DNS；
- 错误里带明确指引：*系统 DNS 可能还指向 127.0.0.1，请在「系统设置 → 网络 → 高级 → DNS」里手动改回，或重新启动 mHost-go*。

界面要展示这条提示（#71 接线）。

## 3. proxy 猝死 / 应用被 kill -9

两层保护：

1. **应用侧**：`dnslifecycle.Manager` 盯着 proxy 进程，proxy 一退出就立刻恢复系统 DNS，并通过 `Errors()` 通道把「DNS 代理已退出」上报给界面（`dnsruntime.Runtime.Errors()`）。
2. **proxy 侧**（新增 `internal/dnsguardian`）：proxy 以 root 运行，它盯着**主人（应用进程）**：

   - 主人进程消失（应用崩溃、`kill -9`、登出）→ proxy 自己把系统 DNS 写回接管前的状态，然后退出；
   - 恢复失败时**不退出**：app 已经死了，系统 DNS 还指着 127.0.0.1，唯一能救的 root 进程就是 proxy 自己 —— 留着每 10 秒重试一次；
   - 主人的存活判定是保守的：`ps` 查不到路径只当「不确定，继续等」（误判主人已死是破坏性的：系统 DNS 会被改回去，规则静默失效）；只有 PID 确实还活着但已经不是那个应用（PID 被复用）才当作主人没了；
   - proxy 是 root，恢复不需要再弹授权框；
   - 恢复前会先读回当前状态：已经不是 `127.0.0.1`（有别的东西接管了 / 用户自己改过）→ 不动；
   - 恢复前会重读恢复记录：记录没了（会话已收尾）、主人 PID 变了或实例标识变了（新会话接管）→ 不动，避免旧 proxy 覆盖新会话；
   - 写回之后**读回验证**：命令报成功不等于系统真换了 DNS，验证不过就当没恢复成功（并报错）；
   - 恢复成功后清掉恢复记录与标记：留着的话下次启动会再弹一次管理员密码框去重复恢复同一份 DNS；
   - 记录里的网络服务名要过白名单（`dnslifecycle.ValidateService`），DNS 地址也要合法 —— 记录文件可能被篡改。

   **主人的存活判定**不只看 PID：PID 会被复用。proxy 会核对主人的可执行路径（`ps -o comm=` 与启动时记录的应用路径比对），确认这个 PID 确实还是那个应用；否则会一直等着不恢复，用户长期没有解析能力。

   启动 proxy 时由 `dnslifecycle` 把主人 PID 与恢复记录路径传进去（`ProxyContext`）：

   ```
   mhost-dns-proxy -owner-pid <应用 PID> -recovery-file <恢复记录>
   ```

## 4. 下次启动恢复

- `dnsruntime.Runtime.RecoverLeftovers(ctx)`：清掉孤儿 proxy 进程（`StopStale`，校验完整路径）、把系统 DNS 恢复回去、清掉恢复标记。
- `internal/desktop.StartupRecoverer`：模型可选实现 `RecoverOnStartup(ctx) error`，应用启动时调用；失败会作为可见问题上报。#71 的 DNS 模型实现它。
  恢复走提权通道可能要等用户输密码，所以放在后台 goroutine 里做（界面不卡），并带 2 分钟上限。
- **恢复前不启动新的 DNS 会话**：`dnslifecycle.Manager.Start` 的顺序是「互斥检查 → 恢复上一轮 → 记录原始 DNS → 启动 proxy → 切 DNS」，恢复永远在接管之前。
- **已有会话在跑时拒绝恢复**：启动恢复是异步的，可能和用户「开启 DNS 模式」撞上 —— 那会把刚起来的会话的 `127.0.0.1` 撤掉，界面却还显示运行中。`dnslifecycle.Manager` 在会话运行期间直接拒绝恢复。
  > #71 接线时还要保证：启动恢复没跑完之前，界面不提供「开启 DNS 模式」的入口。

## 5. 残留状态

| 残留 | 谁来清 |
| --- | --- |
| 恢复标记（`original-dns.json` / marker） | 恢复成功后 `store.Clear()` |
| 孤儿 proxy 进程 | 下次启动 `StopStale`（PID 文件 + 完整路径校验） |
| 指向已不存在进程的 DNS 配置 | 恢复流程本身：写回原始 DNS 后读回验证 |
| proxy 的 ready/pid/shutdown 文件 | proxy 正常停止时清理；进程已死时 `StopStale` 清理 |

## 6. 验证

- `go test ./...` 全绿；`internal/...` 跑 `-race` 通过；`gofmt`、`go vet`、darwin/arm64 交叉编译与 vet 通过。
- 覆盖到的行为（单测）：
  - 清理步骤按顺序执行、只执行一次、并发调用也只跑一次、一步失败不挡后面；
  - SIGINT 到达后先清理再通知；
  - 恢复失败 → 保留记录 + `ErrManualRecoveryRequired`；
  - proxy 猝死 → 自动恢复系统 DNS + 上报错误；
  - 应用崩溃残留 → `RecoverLeftovers` 恢复系统 DNS + 清标记；
  - guardian：主人消失 → 恢复；系统 DNS 已不是 loopback → 不动；记录已清或主人已换 → 不动。

---

## 7. 真机验收清单（macOS）

在装有 mHost-go 的 Mac 上跑一遍，每个退出入口一行，记下「系统 DNS 是否恢复」。

准备：

```bash
# 记下当前系统 DNS，作为基线
networksetup -getdnsservers "Wi-Fi"
scutil --dns | grep nameserver
```

| # | 场景 | 操作 | 期望 |
| --- | --- | --- | --- |
| 1 | 托盘 Quit | 开启 DNS 模式 → 托盘 → Quit | 系统 DNS 立刻回到基线；`networksetup -getdnsservers "Wi-Fi"` 与基线一致 |
| 2 | Cmd-Q | 开启 DNS 模式 → ⌘Q | 同上 |
| 3 | SIGINT | 终端里 `kill -INT <pid>` | 同上，进程退出码正常 |
| 4 | SIGTERM | `kill -TERM <pid>` | 同上 |
| 5 | 系统登出 | 开启 DNS 模式 → 登出 → 重新登录 | 登录后系统 DNS 可用（解析正常）；若登出时没能恢复，下次启动应用会自动恢复 |
| 6 | `kill -9` | 开启 DNS 模式 → `kill -9 <pid>` | **≤2 秒内**系统 DNS 回到基线（提权 proxy 兜底），proxy 进程自行退出 |
| 7 | 应用崩溃 | 开启 DNS 模式 → 让应用崩溃 | 同 #6 |
| 8 | proxy 被外部杀死 | 开启 DNS 模式 → `sudo kill -9 <proxy pid>` | 系统 DNS 自动恢复；应用弹出可展示的错误 |
| 9 | 多次启停 | 连续 开启/关闭 5 次 | 无残留 marker（`ls <数据目录>/dns-runtime`）、无孤儿 proxy 进程 |
| 10 | 恢复写回失败 | 开启 DNS 模式 → 撤销授权/让 `networksetup` 失败 → 退出 | 记录被保留；界面明确提示手动恢复；系统 DNS 指向 127.0.0.1 时提示要说清 |
| 11 | 双开 | 开启 DNS 模式 → 再启动一个实例 | 第二个实例被拦下，**第一个实例的系统 DNS 不受影响**（PR #75 修的场景） |

每一行记：入口 / 恢复耗时 / `networksetup -getdnsservers` 的结果 / 有无残留。

> CI 只能证明逻辑分支，不能证明「系统 DNS 真的恢复了」。这一节没跑完之前，#70 不算完成，#71 也不要开始灰度。
