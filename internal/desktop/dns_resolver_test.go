package desktop

import (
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
			{Nameservers: []string{"1.0.0.1"}, Order: 101200, HasOrder: true},
			{Nameservers: []string{"127.0.0.1"}, Order: 200000, HasOrder: true},
		},
	}
	harness := newDNSWorkbenchWithRuntime(runtime)
	harness.model.RefreshStatus()
	harness.waitFor(func() bool { return harness.model.Verdict.State == dnsstatus.StatePreempted })
	if !harness.model.Verdict.Warning {
		t.Fatal("the status card must warn when the rules are not being applied")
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
