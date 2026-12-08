// Package dnsstatus 把「应用认为的状态」与「系统实际 DNS」合成一个
// 用户能看懂的状态。
//
// 只显示一个开关是不够的：系统 DNS 可能被用户改掉了、proxy 可能已经
// 退出、上次崩溃可能留下没收干净的接管 —— 这些情况下界面如果说
// “运行中”，用户会以为规则生效着。
//
// 这一层是纯逻辑：不碰系统，也不依赖界面，所以状态判定可以被完整
// 地测出来。
package dnsstatus

import (
	"fmt"
	"strings"
)

// State 是 DNS 模式的对外状态。
type State string

const (
	// StateOff 表示 DNS 模式没开，系统 DNS 是用户自己的配置。
	StateOff State = "off"
	// StateStarting 表示正在接管系统 DNS。
	StateStarting State = "starting"
	// StateRunning 表示本地 proxy 在服务，系统 DNS 指向它。
	StateRunning State = "running"
	// StateMismatch 表示应用以为在跑，但系统 DNS 已经不指向本地了
	// （用户手改过，或别的软件接管了）。
	StateMismatch State = "mismatch"
	// StateProxyGone 表示 proxy 进程不在了：规则实际已不生效。
	StateProxyGone State = "proxy_gone"
	// StateNeedsManualRecovery 表示上一次接管没能恢复干净，系统 DNS
	// 可能还指着 127.0.0.1 —— 用户没有解析能力，要手工处理。
	StateNeedsManualRecovery State = "needs_manual_recovery"
	// StateLeftover 表示上次留下了残留的接管记录，等着恢复。
	StateLeftover State = "leftover"
	// StateNoUpstream 表示 DNS 模式开着，但没有可用的上游 DNS。
	//
	// 上游空 = 未命中规则的域名没有地方转发，全部 SERVFAIL：规则里的
	// 域名照常解析，其他域名一律解析不了。这种状态不能说“运行中”。
	StateNoUpstream State = "no_upstream"
	// StatePreempted 表示系统解析器先问的是另一个 resolver（典型是 VPN /
	// TUN 注册的 supplemental resolver），本应用的接管被抢先：规则一条都
	// 不生效。
	//
	// 这个判定只能来自 `scutil --dns`：networksetup 上的 DNS 列表看不到
	// NetworkExtension 注册的 resolver，配置写成功了不等于解析真的走我们
	// （#154）。
	StatePreempted State = "preempted"
	// StateNotRegistered 表示解析器列表里根本没有本应用的地址：接管没进
	// 系统解析器，规则不生效。
	StateNotRegistered State = "not_registered"
	// StateUpstreamUnreachable 表示上游地址还在配置里，但已经答不上话
	// （连续几次探测都不通）。
	//
	// 上游「还在」不等于「还通」：VPN / TUN 上下线之后，沿用的上游会变成
	// 不可达的死地址，而状态卡还显示一切正常（#158）。规则里的域名照常
	// 解析，profile 之外的域名全部解析不了 —— 影响范围必须说清楚。
	StateUpstreamUnreachable State = "upstream_unreachable"
)

// Resolver 是系统解析器列表里的一项（来自 `scutil --dns`）。
type Resolver struct {
	// Nameservers 是这个解析器用的 DNS 服务器。
	Nameservers []string
	// SearchDomains 是这个解析器声明的搜索后缀（`search domain[i]`），
	// 不是限定域；仅用于帮助用户识别抢先的解析器来源。
	SearchDomains []string
	// Order 是优先级：数字小的先被问。
	Order int
	// HasOrder 表示这一项真的报了 order；没报就不能参与优先级比较。
	HasOrder bool
	// Domain 是这个解析器只负责的域；空表示它不限定域。
	Domain string
}

// Action 是状态页可以提供的动作。
type Action string

const (
	// ActionStart 表示可以开启 DNS 模式。
	ActionStart Action = "start"
	// ActionStop 表示可以停止 DNS 模式并恢复系统 DNS。
	ActionStop Action = "stop"
	// ActionRestore 表示可以把系统 DNS 恢复成接管前的状态。
	ActionRestore Action = "restore"
)

// Snapshot 是状态判定需要的输入。
type Snapshot struct {
	// Running 表示应用认为 DNS 模式开着。
	Running bool
	// ProxyAlive 表示提权 proxy 进程还活着。
	ProxyAlive bool
	// SystemServers 是系统当前实际使用的 DNS 服务器。
	SystemServers []string
	// LocalServers 是应用接管时写入的地址（127.0.0.1）。
	LocalServers []string
	// Encrypted 表示系统开着自带加密 DNS。
	Encrypted bool
	// PendingRecovery 表示还有恢复记录没收干净。
	PendingRecovery bool
	// ManualRecovery 表示上一次恢复失败，需要用户手工把 DNS 改回去。
	ManualRecovery bool
	// Problem 是最近一次错误的可读说明。
	Problem string
	// UpstreamServers 是本地 DNS server 当前使用的上游服务器。
	//
	// 空 = 没有上游（DNS 模式没开时是正常的）。
	UpstreamServers []string
	// UpstreamTier 说明上游来自哪一层（手动设置 / 系统解析器 / DHCP /
	// 公共兜底）。
	UpstreamTier string
	// Resolvers 是系统解析器列表（`scutil --dns`）。
	//
	// 空 = 没能读到（平台不支持、scutil 失败、DNS 模式没开）：这时不对
	// 「是否被抢先」下任何判断，行为与从前一致 —— 探测失败不能变成报警。
	Resolvers []Resolver
	// UpstreamUnreachable 是探测不通的上游服务器。
	//
	// 非空 = 这些地址还在配置里、但已经答不上话：profile 之外的域名全部
	// 解析不了。空 = 没有探测、或者上游正常。
	UpstreamUnreachable []string
}

// Verdict 是判定结果：状态、说明与可执行的动作。
type Verdict struct {
	State  State
	Title  string
	Detail string
	// Actions 是这个状态下可以做的动作。
	Actions []Action
	// Warning 表示这段说明是警告（用户需要处理），不是普通信息。
	Warning bool
}

// Evaluate 根据快照判定状态。
//
// 判定顺序按“用户有没有解析能力”排：先看是不是需要手工恢复（那种
// 情况下用户已经上不了网），再看 proxy 是不是还活着，最后才看应用自己
// 以为的状态。
func Evaluate(snapshot Snapshot) Verdict {
	if snapshot.ManualRecovery {
		return Verdict{
			State:   StateNeedsManualRecovery,
			Title:   "System DNS may still point to 127.0.0.1",
			Detail:  "The last session could not restore the system DNS. Check your network settings and put the DNS back to what it was, or restart the app.",
			Actions: []Action{ActionRestore},
			Warning: true,
		}
	}

	if !snapshot.Running {
		if snapshot.PendingRecovery {
			return Verdict{
				State:   StateLeftover,
				Title:   "A previous session left the system DNS changed",
				Detail:  "The system DNS still points at the local resolver. Restore it to get the usual network behaviour back.",
				Actions: []Action{ActionRestore},
				Warning: true,
			}
		}
		return Verdict{
			State:   StateOff,
			Title:   "DNS mode is off",
			Detail:  "The system uses your own DNS settings. Turn DNS mode on to answer the domains in your DNS profiles locally.",
			Actions: []Action{ActionStart},
		}
	}

	if !snapshot.ProxyAlive {
		return Verdict{
			State:   StateProxyGone,
			Title:   "The DNS proxy is no longer running",
			Detail:  "The rules are not being applied any more. Restoring the system DNS puts it back to the value it had before this app took over, and the DNS profiles stop answering.",
			Actions: []Action{ActionRestore, ActionStart},
			Warning: true,
		}
	}

	if !pointsToLocal(snapshot.SystemServers, snapshot.LocalServers) {
		return Verdict{
			State:   StateMismatch,
			Title:   "The system DNS no longer points at this app",
			Detail:  "The system DNS was changed outside this app, so the DNS profiles are not being applied. Restoring puts the system DNS back to the value it had before this app took over — the domains then resolve the way they did before, not through your DNS profiles.",
			Actions: []Action{ActionRestore, ActionStart},
			Warning: true,
		}
	}

	// 解析器优先级检查排在网络服务上的 DNS 检查之后、上游检查之前：
	// 「系统 DNS 指向我们」只是配置写成功了，解析是不是真的先问我们要看
	// `scutil --dns`。被抢先比没有上游更根本 —— 规则一条都不生效。
	if verdict, ok := evaluateResolvers(snapshot); ok {
		return verdict
	}

	// 上游检查放在最后：proxy 没了、系统 DNS 被改了这两种情况更急。
	if len(snapshot.UpstreamServers) == 0 {
		return Verdict{
			State:   StateNoUpstream,
			Title:   "No upstream DNS is available",
			Detail:  "DNS mode is on, but there is no DNS server to forward the other domains to. The domains in your DNS profiles still resolve; everything else fails to resolve until this is fixed.",
			Actions: []Action{ActionStop, ActionRestore},
			Warning: true,
		}
	}

	// 上游不可达：一个上游都不剩比「有上游但探不通」更彻底，所以放在它
	// 后面。
	if len(snapshot.UpstreamUnreachable) > 0 {
		return Verdict{
			State:   StateUpstreamUnreachable,
			Title:   "The upstream DNS server is unreachable",
			Detail:  fmt.Sprintf("DNS mode is on, but the upstream DNS server %s no longer answers, so the domains outside your DNS profiles cannot be resolved. The domains in your DNS profiles still resolve. This often happens after a VPN or TUN mode is turned off; it usually clears once the network settles.", DescribeServers(snapshot.UpstreamUnreachable)),
			Actions: []Action{ActionStop},
			Warning: true,
		}
	}

	verdict := Verdict{
		State:   StateRunning,
		Title:   "DNS mode is running",
		Detail:  "The domains in your DNS profiles are answered locally; everything else goes to your system DNS.",
		Actions: []Action{ActionStop},
	}
	if snapshot.Encrypted {
		// 加密 DNS 的具体提示由界面单独一行给出（更醒目，也不用在
		// 这里重复一遍）。这里只把它标成需要注意的状态。
		verdict.Warning = true
	}
	return verdict
}

// evaluateResolvers 按解析器列表判断接管是否真的生效。
//
// 返回 ok=false 表示不下判断：列表没读到、或者比较不了（缺 order）。宁可
// 不说，也不能把「不知道」说成「被抢先」。
func evaluateResolvers(snapshot Snapshot) (Verdict, bool) {
	if len(snapshot.Resolvers) == 0 {
		return Verdict{}, false
	}
	ours, found := findLocalResolver(snapshot.Resolvers, snapshot.LocalServers)
	if !found {
		return Verdict{
			State:   StateNotRegistered,
			Title:   "This app is not in the system resolver list",
			Detail:  "The system resolvers do not include this app, so the domains in your DNS profiles are not answered locally. Turn DNS mode off and on again; if a VPN or TUN mode is running, it may be holding the system DNS.",
			Actions: []Action{ActionStop},
			Warning: true,
		}, true
	}
	if !ours.HasOrder {
		return Verdict{}, false
	}
	preempting := preemptingResolver(snapshot.Resolvers, snapshot.LocalServers, ours.Order)
	if preempting == nil {
		return Verdict{}, false
	}
	return Verdict{
		State:   StatePreempted,
		Title:   "Another DNS resolver is asked before this app",
		Detail:  fmt.Sprintf("The system asks %s before this app, so the domains in your DNS profiles are not answered locally. Turn off that resolver's DNS (a VPN or TUN mode often registers one) or make this app the first resolver.", describePreemptingResolver(*preempting)),
		Actions: []Action{ActionStop},
		Warning: true,
	}, true
}

// describePreemptingResolver 把抢先解析器渲染成可读对象：带 search domain 时
// 一并标出（如 "1.0.0.1 (stash)"），方便用户看出是哪个软件留下的 resolver。
func describePreemptingResolver(resolver Resolver) string {
	servers := DescribeServers(resolver.Nameservers)
	domains := cleanSearchDomains(resolver.SearchDomains)
	if len(domains) == 0 {
		return servers
	}
	return fmt.Sprintf("%s (%s)", servers, strings.Join(domains, ", "))
}

// cleanSearchDomains 去除空白和重复的 search domain，保持原顺序。
func cleanSearchDomains(raw []string) []string {
	cleaned := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, item := range raw {
		domain := strings.TrimSpace(item)
		if domain == "" || seen[domain] {
			continue
		}
		seen[domain] = true
		cleaned = append(cleaned, domain)
	}
	return cleaned
}

// findLocalResolver 找出指向本应用地址的那个解析器。
func findLocalResolver(resolvers []Resolver, local []string) (Resolver, bool) {
	for _, resolver := range resolvers {
		if resolverServesLocal(resolver, local) {
			return resolver, true
		}
	}
	return Resolver{}, false
}

// preemptingResolver 找出优先级高于本应用的解析器；没有就返回 nil。
//
// 口径按 macOS 的解析器选择语义：带 `domain :` 的解析器只负责那个域，其它
// 名字在**无限定域**的解析器里按 order 小的先问。
//
// 不算抢先的：
//   - 指向本应用地址的解析器（另一个 loopback resolver 不是「别的 DNS」，
//     那是 loopback 被占用，属于启动闸门的事，#157）；
//   - 带 `domain :` 的解析器：它只负责那个域，不会抢走其它名字；
//   - 没报 order 的解析器：无法比较优先级。
//
// 已知局限：`scutil --dns` 不说某个无限定域的 resolver 属于哪个网络服务，
// 也没法从输出里判断它是不是当前默认路由上的那个。已停用服务留下的
// 无限定域 resolver 理论上会造成误报；真机上没遇到过，遇到了再把判定收
// 窄到活动服务（#154 真机验收会看这一条）。
func preemptingResolver(resolvers []Resolver, local []string, ourOrder int) *Resolver {
	var winner *Resolver
	for index := range resolvers {
		resolver := resolvers[index]
		if !resolver.HasOrder || resolver.Order >= ourOrder {
			continue
		}
		if resolver.Domain != "" || resolverServesLocal(resolver, local) {
			continue
		}
		if winner == nil || resolver.Order < winner.Order {
			candidate := resolver
			winner = &candidate
		}
	}
	return winner
}

// resolverServesLocal 判断一个解析器是否指向本应用写入的地址。
func resolverServesLocal(resolver Resolver, local []string) bool {
	for _, server := range resolver.Nameservers {
		for _, want := range local {
			if strings.TrimSpace(server) == strings.TrimSpace(want) {
				return true
			}
		}
	}
	return false
}

// pointsToLocal 判断系统当前用的 DNS 是否就是应用接管时写入的那些。
func pointsToLocal(system, local []string) bool {
	if len(local) == 0 {
		return false
	}
	want := map[string]bool{}
	for _, server := range local {
		want[strings.TrimSpace(server)] = true
	}
	for _, server := range system {
		if !want[strings.TrimSpace(server)] {
			return false
		}
	}
	return len(system) > 0
}

// DescribeUpstreamTier 把上游来源翻译成一句可读的话。
//
// 界面上要说明白转发去了哪里：用户用 AdGuard 或自建 DNS 时，看到
// “转发到公共 DNS”才会知道自己的解析被绕开了。
func DescribeUpstreamTier(tier string) string {
	switch tier {
	case "manual":
		return "your DNS settings"
	case "system":
		return "the system resolver"
	case "dhcp":
		return "the DHCP-provided DNS"
	case "live":
		return "the current system settings"
	case "public":
		return "the public DNS fallback"
	case "last_known":
		return "the last upstream we could read (it could not be re-read)"
	default:
		return ""
	}
}

// DescribeServers 把服务器列表渲染成一句可读的说明。
func DescribeServers(servers []string) string {
	if len(servers) == 0 {
		return "none"
	}
	return strings.Join(servers, ", ")
}

// ProblemText 把错误渲染成一行说明。
func ProblemText(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprint(err)
}
