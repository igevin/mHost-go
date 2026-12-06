# AdBlock UI 真机验收清单

对应 issue：#109（PR-C）、#106。

这份清单只管**真机**上「开了就真的挡住了」这件事。代码层面的行为由
`internal/adblock`、`internal/app/adblocksvc`（含全链路回归
`e2e_test.go`，#141）与 `internal/desktop` 的测试守着。

## 前置条件

- **必须用打包的 `.app`**（`scripts/build-darwin-arm64.sh` 或 Release 的
  DMG），不能用 `make run-dns`：53 端口提权与系统 DNS 接管只在打包产物里
  是完整的一条链；
- Phase 4 已验收：DNS 模式能接管、规则生效、未配置域名透传上游、退出能恢复
  系统 DNS；
- 建议自建本地 blocklist（见文末「复查方法」），不依赖外网，结果确定。

## 界面验收要点

| # | 要点 | 怎么看 |
| --- | --- | --- |
| 1 | 不出现内部术语 | 页面里只有「广告来源 / 白名单 / 已拦截」，没有 blocklist 源、快照、trie 之类 |
| 2 | 依赖关系说明白 | 页面有一句「广告屏蔽依赖 DNS 模式」；DNS 模式没开时状态行明说「开着但没在拦」 |
| 3 | 状态与 DNS 模式分开 | DNS 状态卡说 DNS 的事；Ad Blocking 自己的状态行说广告屏蔽的事，灯色独立 |
| 4 | 入口可发现 | DNS 页状态卡下面有「Ad Blocking」卡（状态灯 + 状态行 + Manage Ad Blocking）；二级导航同名入口带同一套灯：灰=关、黄=开着但没在拦、绿=在拦 |
| 5 | 通知走统一通知位 | 抓取失败、解析出 0 条规则等出现在全宽通知位，页面内不另起横幅 |
| 6 | 抓取有进度反馈 | 刷新时显示进度，不会看起来像卡死；失败保留表单，成功清空 |

## 真机矩阵（#109 的 6 条必测场景）

| # | 场景 | 操作 | 预期 |
| --- | --- | --- | --- |
| 1 | DNS 模式关闭时开启广告屏蔽 | DNS 页 Turn Off → Ad Blocking 勾 Block ads | 状态行明说「DNS 模式没开，什么都没拦」；灯为黄；DNS 页的 Ad Blocking 卡同样显示 |
| 2 | DNS 模式开启 + 广告屏蔽开启 | Turn On → Block ads → 刷新来源 | blocklist 里的域名解析为 `0.0.0.0`（0.0.0.0 来源）或 NXDOMAIN（NXDOMAIN 来源）；白名单域名照常解析；其余域名照常走上游 |
| 3 | 远程来源不可达 | 停掉 blocklist 服务或断网 → Refresh | 抓取失败有通知与失败原因；**旧规则继续生效**（仍被拦）；来源行显示上次失败时间 |
| 4 | 切换 DNS 模式开关 | Turn Off → Turn On | 拦截随 DNS 模式开/关；系统 DNS 恢复后广告域名回到正常解析 |
| 5 | 退出 / 重启 | 退出应用再启动 | 屏蔽配置（开关、来源、白名单）与缓存都还在，不用重新配置；拦截照常 |
| 6 | 热加载 | 添加一个来源 → Refresh | 立刻生效，不用重启应用，也不用重启 DNS 模式 |

## 结果记录

| 日期 | 结论 | 备注 |
| --- | --- | --- |
| 2026-12-05 | 用户真机反馈：**暂无问题** | 逐条结果未单独留档；上表保留预期与操作方法，供复查 |

如实说明：本次记录的是用户的整体反馈，不是逐条勾选的结果。灰度前如果要
留完整证据，建议按上表逐条跑一遍并把结果填进本表。

## 已知边界（本次验收不覆盖）

1. **macOS 系统缓存**：广告屏蔽的开关与规则变化**不会**刷新系统 DNS 缓存
   （DNS 规则变化会刷，走 root proxy 的 `-flush-file`）。所以用浏览器、
   `ping`、`dscacheutil` 验证时，可能看到开启屏蔽之前就缓存好的旧答案；
   用 `dig @127.0.0.1 -p 1053` 直连应用是准确的，或者手动刷：
   `sudo dscacheutil -flushcache && sudo killall -HUP mDNSResponder`。
2. **大列表性能**：10 万 / 50 万条规则下的界面响应只有本机基准（全量重建约
   95ms / 443ms；切开关约 0.14µs、换白名单约 0.84µs，#138），没有在验收
   机器上实测；
3. **Phase 4 退出矩阵**：#70 的 11 个退出场景仍未逐条补跑，与广告屏蔽无关，
   但灰度前需要；
4. **开发模式与打包产物的差异**：本次验收以打包 `.app` 为准；`make run-dns`
   只用于开发调试，不作为验收依据。

## 复查方法

起一个本地 blocklist（结果确定、不依赖外网）：

```bash
mkdir -p /tmp/adblock-test && cd /tmp/adblock-test
cat > hosts.txt <<'LIST'
0.0.0.0 ads.example.test
0.0.0.0 tracker.example.test
0.0.0.0 www.iana.org
LIST
cat > domains.txt <<'LIST'
banner.example.test
example.org
LIST
python3 -m http.server 8765 --bind 127.0.0.1
```

在 Ad Blocking 页加两个来源（都点一次 Refresh）。**列表格式不用选**（#147
起：声明的格式读不顺时自动探测另一种并回写），只在「Advanced」里把第二个
来源的应答方式改成 `Report no such domain`：

| 名称 | 地址 | 应答方式 | 格式 |
| --- | --- | --- | --- |
| 本地 hosts | `http://127.0.0.1:8765/hosts.txt` | Answer with an empty address | 不用选 |
| 本地 domains | `http://127.0.0.1:8765/domains.txt` | Report no such domain | 不用选 |

用 `dig` 直连应用（绕开 macOS 缓存）验证：

```bash
dig @127.0.0.1 -p 1053 ads.example.test A +short        # 0.0.0.0
dig @127.0.0.1 -p 1053 sub.ads.example.test A +short    # 0.0.0.0（后缀匹配）
dig @127.0.0.1 -p 1053 www.iana.org A +short            # 0.0.0.0（真实域名被拦）
dig @127.0.0.1 -p 1053 example.org A                    # status: NXDOMAIN
dig @127.0.0.1 -p 1053 example.com A +short             # 真实 IP（走上游）
dig @127.0.0.1 -p 1053 ads.example.test AAAA            # NXDOMAIN（命中 IPv4 规则）
dig @127.0.0.1 -p 1053 ads.example.test MX              # 走上游（只拦 A/AAAA）
```

白名单加 `www.iana.org` 后再查最后一条真实域名，应恢复真实 IP；取消勾选
Block ads 后，被拦域名立刻恢复。
