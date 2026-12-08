package dnsstatus

import (
	"strings"
	"testing"
)

// 状态卡要按 `scutil --dns` 的 resolver 列表说话，而不是只看网络服务上的
// DNS 列表：被更高优先级的 resolver（典型是 VPN / TUN）抢先时，配置写成功
// 了但解析根本不走我们，规则一条都不生效（#154）。

// localResolver 是本应用接管后注册的那个解析器。
func localResolver(order int) Resolver {
	return Resolver{Nameservers: []string{"127.0.0.1"}, Order: order, HasOrder: true}
}

func runningSnapshot(resolvers ...Resolver) Snapshot {
	return Snapshot{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9"},
		Resolvers:       resolvers,
	}
}

func TestEvaluatePreemptedWhenAnotherResolverComesFirst(t *testing.T) {
	verdict := Evaluate(runningSnapshot(
		Resolver{Nameservers: []string{"1.0.0.1"}, Order: 101200, HasOrder: true},
		localResolver(200000),
	))
	if verdict.State != StatePreempted {
		t.Fatalf("state = %q, want %q", verdict.State, StatePreempted)
	}
	if !verdict.Warning {
		t.Fatal("being preempted must be a warning: the rules are not being applied")
	}
	if !strings.Contains(verdict.Detail, "1.0.0.1") {
		t.Fatalf("detail = %q, want it to name the resolver that wins", verdict.Detail)
	}
	if len(verdict.Actions) != 1 || verdict.Actions[0] != ActionStop {
		t.Fatalf("actions = %v, want [stop]", verdict.Actions)
	}
}

func TestEvaluatePreemptedIncludesSearchDomains(t *testing.T) {
	tests := []struct {
		name          string
		searchDomains []string
		wantSubstr    string
		forbidSubstr  string
	}{
		{
			name:          "single search domain identifies the preempting software",
			searchDomains: []string{"stash"},
			wantSubstr:    "1.0.0.1 (stash)",
		},
		{
			name:          "multiple search domains are trimmed, deduplicated, and joined",
			searchDomains: []string{" stash ", "", "corp.local", "stash"},
			wantSubstr:    "1.0.0.1 (stash, corp.local)",
		},
		{
			name:          "blank search domains do not leave empty parentheses",
			searchDomains: []string{" ", ""},
			wantSubstr:    "The system asks 1.0.0.1 before this app",
			forbidSubstr:  "()",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			verdict := Evaluate(runningSnapshot(
				Resolver{
					Nameservers:   []string{"1.0.0.1"},
					SearchDomains: tt.searchDomains,
					Order:         101400,
					HasOrder:      true,
				},
				localResolver(200000),
			))
			if verdict.State != StatePreempted {
				t.Fatalf("state = %q, want %q", verdict.State, StatePreempted)
			}
			if !strings.Contains(verdict.Detail, tt.wantSubstr) {
				t.Fatalf("detail = %q, want substring %q", verdict.Detail, tt.wantSubstr)
			}
			if tt.forbidSubstr != "" && strings.Contains(verdict.Detail, tt.forbidSubstr) {
				t.Fatalf("detail = %q, must not contain %q", verdict.Detail, tt.forbidSubstr)
			}
		})
	}
}

func TestEvaluatePreemptedBeatsNoUpstream(t *testing.T) {
	// 两个问题同时存在时，先说更根本的那个：解析根本没走我们，上游有没有
	// 都无所谓。
	snapshot := runningSnapshot(
		Resolver{Nameservers: []string{"1.0.0.1"}, Order: 101200, HasOrder: true},
		localResolver(200000),
	)
	snapshot.UpstreamServers = nil
	if verdict := Evaluate(snapshot); verdict.State != StatePreempted {
		t.Fatalf("state = %q, want %q", verdict.State, StatePreempted)
	}
}

func TestEvaluateNotRegisteredWhenNoResolverPointsAtTheApp(t *testing.T) {
	// 解析器列表读到了，但里面没有本应用的地址：接管没进系统解析器。
	verdict := Evaluate(runningSnapshot(
		Resolver{Nameservers: []string{"192.168.1.1"}, Order: 200000, HasOrder: true},
	))
	if verdict.State != StateNotRegistered {
		t.Fatalf("state = %q, want %q", verdict.State, StateNotRegistered)
	}
	if !verdict.Warning {
		t.Fatal("not being in the resolver list must be a warning")
	}
}

func TestEvaluateRunningWhenTheAppIsTheFirstResolver(t *testing.T) {
	verdict := Evaluate(runningSnapshot(
		localResolver(101200),
		Resolver{Nameservers: []string{"192.168.1.1"}, Order: 200000, HasOrder: true},
	))
	if verdict.State != StateRunning {
		t.Fatalf("state = %q, want %q", verdict.State, StateRunning)
	}
	if verdict.Warning {
		t.Fatal("a healthy session should not be a warning")
	}
}

func TestEvaluateRunningWhenTheResolverListIsUnknown(t *testing.T) {
	// 读不到 resolver 列表（平台不支持、scutil 失败）时不做任何判断：行为
	// 与改动前一致，不能因为探测失败就报警。
	verdict := Evaluate(runningSnapshot())
	if verdict.State != StateRunning {
		t.Fatalf("state = %q, want %q", verdict.State, StateRunning)
	}
}

func TestEvaluateIgnoresScopedResolvers(t *testing.T) {
	// 带 `domain :` 的解析器只负责那个域，不会抢走其它名字 —— 不能因为它
	// order 更小就报警。
	verdict := Evaluate(runningSnapshot(
		Resolver{Nameservers: []string{"10.0.0.53"}, Order: 100000, HasOrder: true, Domain: "corp.example"},
		localResolver(200000),
	))
	if verdict.State != StateRunning {
		t.Fatalf("state = %q, want %q", verdict.State, StateRunning)
	}
}

func TestEvaluateIgnoresResolversWithoutAnOrder(t *testing.T) {
	// 没报 order 就无法比较优先级：宁可不说，也不能把「不知道」说成
	// 「被抢先」。
	verdict := Evaluate(runningSnapshot(
		Resolver{Nameservers: []string{"1.0.0.1"}},
		localResolver(200000),
	))
	if verdict.State != StateRunning {
		t.Fatalf("state = %q, want %q", verdict.State, StateRunning)
	}
}

func TestEvaluateIgnoresAnotherLocalResolver(t *testing.T) {
	// 另一个解析器也指向 loopback（clash/stash 的 TUN 常这么干）：它不是
	// 「别的 DNS 抢先」，而是 loopback 被占用 —— 那是启动闸门的事（#157），
	// 这里不重复报警。
	verdict := Evaluate(runningSnapshot(
		Resolver{Nameservers: []string{"127.0.0.1"}, Order: 101200, HasOrder: true},
		localResolver(200000),
	))
	if verdict.State != StateRunning {
		t.Fatalf("state = %q, want %q", verdict.State, StateRunning)
	}
}

func TestEvaluatePreemptedWhenTheAppIsNotRunning(t *testing.T) {
	// DNS 模式没开时，resolver 列表里没有我们是对的，不能报「没注册」。
	snapshot := runningSnapshot(Resolver{Nameservers: []string{"192.168.1.1"}, Order: 200000, HasOrder: true})
	snapshot.Running = false
	snapshot.ProxyAlive = false
	if verdict := Evaluate(snapshot); verdict.State != StateOff {
		t.Fatalf("state = %q, want %q", verdict.State, StateOff)
	}
}

// 上游不可达（#158）：上游地址「还在」不等于「还通」。VPN / TUN 上下线之后
// 沿用的上游会变成死地址，状态卡不能显示「运行中」。

func TestEvaluateReportsAnUnreachableUpstream(t *testing.T) {
	snapshot := runningSnapshot(localResolver(200000))
	snapshot.UpstreamUnreachable = []string{"198.18.0.2"}
	verdict := Evaluate(snapshot)
	if verdict.State != StateUpstreamUnreachable {
		t.Fatalf("state = %q, want %q", verdict.State, StateUpstreamUnreachable)
	}
	if !verdict.Warning {
		t.Fatal("an unreachable upstream must be a warning")
	}
	if !strings.Contains(verdict.Detail, "198.18.0.2") {
		t.Fatalf("detail = %q, want it to name the unreachable upstream", verdict.Detail)
	}
	// 影响范围要说清楚：规则里的域名照常解析，profile 之外的解析不了。
	if !strings.Contains(verdict.Detail, "outside your DNS profiles") {
		t.Fatalf("detail = %q, want it to explain what stops resolving", verdict.Detail)
	}
	if len(verdict.Actions) != 1 || verdict.Actions[0] != ActionStop {
		t.Fatalf("actions = %v, want [stop]", verdict.Actions)
	}
}

func TestEvaluateNoUpstreamWinsOverUnreachable(t *testing.T) {
	// 一个上游都没有比「有上游但探不通」更彻底：先说没有上游。
	snapshot := runningSnapshot(localResolver(200000))
	snapshot.UpstreamServers = nil
	snapshot.UpstreamUnreachable = []string{"198.18.0.2"}
	if verdict := Evaluate(snapshot); verdict.State != StateNoUpstream {
		t.Fatalf("state = %q, want %q", verdict.State, StateNoUpstream)
	}
}

func TestEvaluateRunningWhenTheUpstreamIsReachable(t *testing.T) {
	if verdict := Evaluate(runningSnapshot(localResolver(200000))); verdict.State != StateRunning {
		t.Fatalf("state = %q, want %q", verdict.State, StateRunning)
	}
}
