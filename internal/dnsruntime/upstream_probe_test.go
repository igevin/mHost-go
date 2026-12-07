package dnsruntime

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsprobe"
)

// 上游「还在」不等于「还通」：VPN / TUN 上下线之后，上一次读到的上游会变成
// 不可达的死地址，而状态卡还显示一切正常（#158）。运行时因此要周期性地探
// 一下当前上游，探不通就在状态里明确说出来。
//
// #133 的行为不能回归：刷新失败但上游还通 → 不报警。

// stubProber 是可编程的可达性探测器。
type stubProber struct {
	reachable map[string]bool
	calls     int
}

func (p *stubProber) Probe(_ context.Context, server string) error {
	p.calls++
	if p.reachable[server] {
		return nil
	}
	return errors.New("unreachable: " + server)
}

// prober 参数是接口而不是 *stubProber：传 nil 时要是真正的空接口，
// 否则一个带类型的 nil 指针会被当成「装了探测器」，调用时直接 panic。
func newProbeRuntime(t *testing.T, prober dnsprobe.Prober, servers ...string) *Runtime {
	t.Helper()
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
	}
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: &stubUpstreamSource{servers: servers},
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:   "127.0.0.1:0",
		UpstreamProber: prober,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	return runtime
}

func unreachableServers(t *testing.T, runtime *Runtime) []string {
	t.Helper()
	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	return status.UpstreamUnreachable
}

func TestStatusReportsAnUnreachableUpstream(t *testing.T) {
	prober := &stubProber{reachable: map[string]bool{}}
	runtime := newProbeRuntime(t, prober, "198.18.0.2")

	// 一次探测失败可能是瞬时抖动，不能立刻报警（#133 的教训）。
	if got := unreachableServers(t, runtime); len(got) != 0 {
		t.Fatalf("unreachable = %v after the first probe, want no alarm yet", got)
	}
	if err := runtime.RefreshUpstream(context.Background()); err != nil {
		t.Fatalf("RefreshUpstream(): %v", err)
	}
	got := unreachableServers(t, runtime)
	if len(got) != 1 || got[0] != "198.18.0.2" {
		t.Fatalf("unreachable = %v, want [198.18.0.2]", got)
	}
}

func TestStatusStaysQuietWhenTheUpstreamAnswers(t *testing.T) {
	prober := &stubProber{reachable: map[string]bool{"1.1.1.1": true}}
	runtime := newProbeRuntime(t, prober, "1.1.1.1")

	for range 3 {
		if err := runtime.RefreshUpstream(context.Background()); err != nil {
			t.Fatalf("RefreshUpstream(): %v", err)
		}
	}
	if got := unreachableServers(t, runtime); len(got) != 0 {
		t.Fatalf("unreachable = %v, want none while the upstream answers", got)
	}
}

func TestStatusStaysQuietWhenAtLeastOneUpstreamAnswers(t *testing.T) {
	// 引擎按顺序试各上游：只要还有一个活着，未命中规则的域名就还能解析。
	prober := &stubProber{reachable: map[string]bool{"1.1.1.1": true}}
	runtime := newProbeRuntime(t, prober, "198.18.0.2", "1.1.1.1")

	for range 3 {
		if err := runtime.RefreshUpstream(context.Background()); err != nil {
			t.Fatalf("RefreshUpstream(): %v", err)
		}
	}
	if got := unreachableServers(t, runtime); len(got) != 0 {
		t.Fatalf("unreachable = %v, want none while one upstream still answers", got)
	}
}

func TestStatusClearsTheAlarmWhenTheUpstreamComesBack(t *testing.T) {
	prober := &stubProber{reachable: map[string]bool{}}
	runtime := newProbeRuntime(t, prober, "198.18.0.2")

	if err := runtime.RefreshUpstream(context.Background()); err != nil {
		t.Fatalf("RefreshUpstream(): %v", err)
	}
	if got := unreachableServers(t, runtime); len(got) == 0 {
		t.Fatal("the upstream should have been reported as unreachable")
	}

	prober.reachable["198.18.0.2"] = true
	if err := runtime.RefreshUpstream(context.Background()); err != nil {
		t.Fatalf("RefreshUpstream(): %v", err)
	}
	if got := unreachableServers(t, runtime); len(got) != 0 {
		t.Fatalf("unreachable = %v, want the alarm to be cleared", got)
	}
}

func TestStatusDoesNotProbeWithoutAProber(t *testing.T) {
	// 没装探测器（平台差异、测试替身）时行为与从前完全一致。
	runtime := newProbeRuntime(t, nil, "198.18.0.2")
	for range 3 {
		if err := runtime.RefreshUpstream(context.Background()); err != nil {
			t.Fatalf("RefreshUpstream(): %v", err)
		}
	}
	if got := unreachableServers(t, runtime); len(got) != 0 {
		t.Fatalf("unreachable = %v, want none without a prober", got)
	}
}

func TestLivenessIsProbedForManualDNSWithoutTheUpstreamWatcher(t *testing.T) {
	// 接管前是手动 DNS：上游是用户的意图，session 内不替他改，所以上游监视
	// 器不刷新。但仍然要探它还通不通 —— 否则状态卡永远不会说「上游不可达」
	// （#158 的真机现场正是手动/沿用场景）。
	prober := &stubProber{reachable: map[string]bool{}}
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"198.18.0.2"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"198.18.0.2"}},
	}
	runtime, err := New(Options{
		Store:            dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:        system,
		Launcher:         &stubLauncher{},
		UpstreamSource:   &stubUpstreamSource{servers: []string{"198.18.0.2"}},
		LocalAddresses:   func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:     "127.0.0.1:0",
		UpstreamProber:   prober,
		UpstreamInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := unreachableServers(t, runtime); len(got) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("a manual-DNS session never reported the unreachable upstream")
}

func TestProbeFailuresResetWhenTheUpstreamListChanges(t *testing.T) {
	// 上游从 A 换成 B：旧列表的失败次数不能带到新列表上，否则新上游只失败
	// 一次就越过阈值报警。
	source := &stubUpstreamSource{servers: []string{"198.18.0.2"}}
	prober := &stubProber{reachable: map[string]bool{}}
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"198.18.0.2"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"198.18.0.2"}},
	}
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: source,
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:   "127.0.0.1:0",
		UpstreamProber: prober,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	// Start 里已经探过一次（失败）：不报警。
	if got := unreachableServers(t, runtime); len(got) != 0 {
		t.Fatalf("unreachable = %v after one failure, want no alarm yet", got)
	}

	// 换成另一个上游：它第一次探测失败也不该立刻报警 —— 旧列表的失败不能
	// 算到新上游头上。
	source.set([]string{"198.18.0.3"}, nil)
	if err := runtime.RefreshUpstream(context.Background()); err != nil {
		t.Fatalf("RefreshUpstream(): %v", err)
	}
	if got := unreachableServers(t, runtime); len(got) != 0 {
		t.Fatalf("unreachable = %v right after the upstream changed, want no alarm yet", got)
	}

	// 第二次失败：报警。
	if err := runtime.RefreshUpstream(context.Background()); err != nil {
		t.Fatalf("RefreshUpstream(): %v", err)
	}
	if got := unreachableServers(t, runtime); len(got) != 1 || got[0] != "198.18.0.3" {
		t.Fatalf("unreachable = %v, want [198.18.0.3]", got)
	}
}
