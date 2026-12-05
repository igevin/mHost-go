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
)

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
