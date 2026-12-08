package desktop

import (
	"strings"
	"testing"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsruntime"
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

// 状态卡要按解析器列表说话：被 VPN 的 resolver 抢先时不能显示「运行中」
// （#154）。判定在 dnsstatus 里，这里只保证运行时状态被原样传过去。

func TestDNSStatusCardReportsAPreemptingResolver(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.status = dnsruntime.Status{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9"},
		Resolvers: []dnslifecycle.SCUtilResolver{
			{Nameservers: []string{"1.0.0.1"}, SearchDomains: []string{"stash"}, Order: 101400, HasOrder: true},
			{Nameservers: []string{"127.0.0.1"}, Order: 200000, HasOrder: true},
		},
	}
	harness := newDNSWorkbenchWithRuntime(runtime)
	harness.model.RefreshStatus()
	harness.waitFor(func() bool { return harness.model.Verdict.State == dnsstatus.StatePreempted })
	if !harness.model.Verdict.Warning {
		t.Fatal("the status card must warn when the rules are not being applied")
	}
	if !strings.Contains(harness.model.Verdict.Detail, "1.0.0.1 (stash)") {
		t.Fatalf("detail = %q, want search domain clue (stash)", harness.model.Verdict.Detail)
	}
}

func TestDNSStatusCardStaysRunningWithoutAResolverList(t *testing.T) {
	// 读不到解析器列表时行为不变。
	runtime := newFakeDNSRuntime()
	runtime.status = dnsruntime.Status{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9"},
	}
	harness := newDNSWorkbenchWithRuntime(runtime)
	harness.model.RefreshStatus()
	harness.waitFor(func() bool { return harness.model.Verdict.State == dnsstatus.StateRunning })
}

// 去抖直接测 evaluate（同步、确定性）：RefreshStatus 每次都起一个 goroutine，
// 中途改运行时状态既会竞态，也不能保证几次采集按顺序落地。

func notRegisteredStatus() dnsruntime.Status {
	return dnsruntime.Status{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9"},
		Resolvers: []dnslifecycle.SCUtilResolver{
			{Nameservers: []string{"192.168.1.1"}, Order: 200000, HasOrder: true},
		},
	}
}

func registeredStatus() dnsruntime.Status {
	status := notRegisteredStatus()
	status.Resolvers = []dnslifecycle.SCUtilResolver{
		{Nameservers: []string{"127.0.0.1"}, Order: 200000, HasOrder: true},
	}
	return status
}

func TestEvaluateWaitsBeforeReportingTheAppIsNotRegistered(t *testing.T) {
	// networksetup 写进去到 mDNSResponder 生效之间有延迟：刚开启 DNS 模式的
	// 头一两次采集可能「配置写成功但解析器列表里还没有我们」。这时不能立刻
	// 报警（还会建议用户关掉重开），要连着两次都这样才说。
	model := NewDNSWorkbenchModel(nil)

	if verdict := model.evaluate(notRegisteredStatus()); verdict.State == dnsstatus.StateNotRegistered {
		t.Fatalf("state = %q on the first refresh: mDNSResponder may not have caught up yet", verdict.State)
	}
	verdict := model.evaluate(notRegisteredStatus())
	if verdict.State != dnsstatus.StateNotRegistered {
		t.Fatalf("state = %q, want %q once the miss is confirmed", verdict.State, dnsstatus.StateNotRegistered)
	}
	if !verdict.Warning {
		t.Fatal("a confirmed miss must be a warning")
	}
}

func TestEvaluateForgetsTheMissAfterTheResolverShowsUp(t *testing.T) {
	// 解析器列表里出现本应用之后，之前的「没看到」要清零：不能把一次瞬时
	// 抖动攒成下一次的误报。
	model := NewDNSWorkbenchModel(nil)
	model.evaluate(notRegisteredStatus())

	if verdict := model.evaluate(registeredStatus()); verdict.State != dnsstatus.StateRunning {
		t.Fatalf("state = %q, want %q", verdict.State, dnsstatus.StateRunning)
	}
	if verdict := model.evaluate(notRegisteredStatus()); verdict.State == dnsstatus.StateNotRegistered {
		t.Fatalf("state = %q: one miss after a healthy refresh must not alarm", verdict.State)
	}
}

func TestDNSStatusCardReportsAnUnreachableUpstream(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.status = dnsruntime.Status{
		Running:             true,
		ProxyAlive:          true,
		SystemServers:       []string{"127.0.0.1"},
		LocalServers:        []string{"127.0.0.1"},
		UpstreamServers:     []string{"198.18.0.2"},
		UpstreamUnreachable: []string{"198.18.0.2"},
	}
	harness := newDNSWorkbenchWithRuntime(runtime)
	harness.model.RefreshStatus()
	harness.waitFor(func() bool {
		return harness.model.Verdict.State == dnsstatus.StateUpstreamUnreachable
	})
	if !harness.model.Verdict.Warning {
		t.Fatal("an unreachable upstream must be a warning")
	}
}
