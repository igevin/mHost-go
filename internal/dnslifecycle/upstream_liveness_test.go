package dnslifecycle

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// 沿用 lastGood 之前必须先探一次：VPN / TUN 上下线之后，上一次读到的上游
// （典型是 clash 的 fake-ip DNS）会变成不可达的死地址，而它在配置里仍然是
// 一份完全合法的上游 —— 不探测就会无限期沿用，状态卡还显示一切正常
// （#158）。

// stubProber 是可编程的可达性探测器。
type stubProber struct {
	reachable map[string]bool
	err       error
	calls     int
}

func (p *stubProber) Probe(ctx context.Context, server string) error {
	p.calls++
	// 尊重 context：真实探测器在 ctx 到期时会立刻失败，替身也要这样，
	// 否则测不出「探测继承了已过期的 context」这类问题。
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.err != nil {
		return p.err
	}
	if p.reachable[server] {
		return nil
	}
	return errors.New("unreachable: " + server)
}

// takeoverRunner：接管前能读到 live 上游，接管之后各层都空。
func takeoverRunner() *switchingRunner {
	return &switchingRunner{
		before: map[string][]byte{
			"route -n get default":               []byte("   interface: en0\n"),
			"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":  []byte("192.168.1.1\n"),
		},
		after: map[string][]byte{
			"route -n get default":                                []byte("   interface: en0\n"),
			"networksetup -listallhardwareports":                  []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":                   []byte("127.0.0.1\n"),
			"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 127.0.0.1\n"),
			"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(""),
		},
	}
}

func TestUpstreamSourceReusesTheLastKnownUpstreamWhenItAnswers(t *testing.T) {
	// #133 的行为不能回归：上一次读到的上游还通，就继续用它。
	runner := takeoverRunner()
	source := NewUpstreamSourceWithRunner(runner)
	source.SetProber(&stubProber{reachable: map[string]bool{"192.168.1.1": true}})

	if _, err := source.Servers(context.Background()); err != nil {
		t.Fatalf("first Servers(): %v", err)
	}
	runner.takeover = true
	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers() after the takeover: %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1"}) {
		t.Fatalf("servers = %v, want the last known upstream", servers)
	}
	if source.Tier() != UpstreamTierLastKnown {
		t.Fatalf("tier = %q, want last_known", source.Tier())
	}
}

func TestUpstreamSourceDoesNotReuseADeadLastKnownUpstream(t *testing.T) {
	// TUN 关掉之后那个 fake-ip 上游已经不可达：不能继续拿它充数。
	runner := takeoverRunner()
	source := NewUpstreamSourceWithRunner(runner)
	source.SetProber(&stubProber{reachable: map[string]bool{}})

	if _, err := source.Servers(context.Background()); err != nil {
		t.Fatalf("first Servers(): %v", err)
	}
	runner.takeover = true
	if _, err := source.Servers(context.Background()); err == nil {
		t.Fatal("a dead last known upstream must not be reused")
	}
	if source.Tier() == UpstreamTierLastKnown {
		t.Fatal("tier must not claim last_known when nothing was reused")
	}
}

func TestUpstreamSourceKeepsOnlyTheReachablePartOfTheLastKnownUpstream(t *testing.T) {
	runner := &switchingRunner{
		before: map[string][]byte{
			"route -n get default":               []byte("   interface: en0\n"),
			"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":  []byte("192.168.1.1\n198.18.0.2\n"),
		},
		after: map[string][]byte{
			"route -n get default":                                []byte("   interface: en0\n"),
			"networksetup -listallhardwareports":                  []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":                   []byte("127.0.0.1\n"),
			"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 127.0.0.1\n"),
			"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(""),
		},
	}
	source := NewUpstreamSourceWithRunner(runner)
	// 198.18.0.2 是 TUN 的 fake-ip：TUN 关掉之后它已经死了。
	source.SetProber(&stubProber{reachable: map[string]bool{"192.168.1.1": true}})

	if _, err := source.Servers(context.Background()); err != nil {
		t.Fatalf("first Servers(): %v", err)
	}
	runner.takeover = true
	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers() after the takeover: %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1"}) {
		t.Fatalf("servers = %v, want only the reachable one", servers)
	}
}

func TestUpstreamSourceProbesBeforeReusingTheLastKnownUpstream(t *testing.T) {
	runner := takeoverRunner()
	source := NewUpstreamSourceWithRunner(runner)
	prober := &stubProber{reachable: map[string]bool{"192.168.1.1": true}}
	source.SetProber(prober)

	if _, err := source.Servers(context.Background()); err != nil {
		t.Fatalf("first Servers(): %v", err)
	}
	if prober.calls != 0 {
		t.Fatalf("probe calls = %d: a freshly read upstream needs no probe", prober.calls)
	}
	runner.takeover = true
	if _, err := source.Servers(context.Background()); err != nil {
		t.Fatalf("Servers() after the takeover: %v", err)
	}
	if prober.calls == 0 {
		t.Fatal("the last known upstream must be probed before it is reused")
	}
}

func TestUpstreamSourceReusesTheLastKnownUpstreamAfterTakingOverTheSystemDNS(t *testing.T) {
	// 真机路径：接管**之前** scutil 里是真实 resolver，接管**之后**只剩我们
	// 自己（127.0.0.1）。这不能算「环境变了」—— 拿解析器列表当对照的话，
	// 接管这个动作本身就会让 lastGood 永远被拒绝，#133 回归。
	runner := &switchingRunner{
		before: map[string][]byte{
			"route -n get default":               []byte("   interface: en0\n"),
			"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":  []byte("192.168.1.1\n"),
			"/usr/sbin/scutil --dns": []byte(`resolver #1
  nameserver[0] : 192.168.1.1
  order    : 200000
`),
		},
		after: map[string][]byte{
			"route -n get default":                                []byte("   interface: en0\n"),
			"networksetup -listallhardwareports":                  []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":                   []byte("127.0.0.1\n"),
			"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 127.0.0.1\n"),
			"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(""),
		},
	}
	source := NewUpstreamSourceWithRunner(runner)
	source.SetProber(&stubProber{reachable: map[string]bool{"192.168.1.1": true}})

	if _, err := source.Servers(context.Background()); err != nil {
		t.Fatalf("first Servers(): %v", err)
	}
	runner.takeover = true
	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers() after the takeover: %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1"}) {
		t.Fatalf("servers = %v, want the last known upstream to be reused", servers)
	}
	if source.Tier() != UpstreamTierLastKnown {
		t.Fatalf("tier = %q, want last_known", source.Tier())
	}
}

func TestSCUtilSnapshotFallsBackWhenTheHeadersDoNotMatch(t *testing.T) {
	// 上游发现不能依赖 resolver 表头的格式：表头一个都对不上时要退回整段
	// 扫描 nameserver 行，否则上游列表会静默变空、状态卡直接报「没有上游」。
	snapshot := SCUtilSnapshot{Output: `DNS configuration
  nameserver[0] : 9.9.9.9
  nameserver[1] : 127.0.0.1
`}
	if !reflect.DeepEqual(snapshot.Nameservers(), []string{"9.9.9.9"}) {
		t.Fatalf("nameservers = %v, want [9.9.9.9]", snapshot.Nameservers())
	}
}

func TestSCUtilSnapshotReadsTheResolverList(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"/usr/sbin/scutil --dns": []byte(preemptingResolverOutput),
	}}
	setup := NewNetworkSetupWithRunner(runner)

	snapshot, err := setup.SCUtilSnapshot(context.Background())
	if err != nil {
		t.Fatalf("SCUtilSnapshot(): %v", err)
	}
	if len(snapshot.Resolvers) != 2 {
		t.Fatalf("resolvers = %d, want 2", len(snapshot.Resolvers))
	}
	// 汇总出来的上游候选不能含我们自己。
	if !reflect.DeepEqual(snapshot.Nameservers(), []string{"1.0.0.1"}) {
		t.Fatalf("nameservers = %v, want [1.0.0.1]", snapshot.Nameservers())
	}
}

func TestUpstreamSourceProbesTheLastKnownUpstreamWithAFreshContext(t *testing.T) {
	// 走到「各层都空、考虑沿用」时，调用方给的总预算可能已经用完（命令慢、
	// 网络慢）。探测不能继承那份预算：继承了就会必然失败，恰好在最需要沿用
	// 的场景下把 lastGood 判死。
	runner := takeoverRunner()
	source := NewUpstreamSourceWithRunner(runner)
	source.SetProber(&stubProber{reachable: map[string]bool{"192.168.1.1": true}})

	if _, err := source.Servers(context.Background()); err != nil {
		t.Fatalf("first Servers(): %v", err)
	}
	runner.takeover = true

	expired, cancel := context.WithCancel(context.Background())
	cancel()
	servers, err := source.Servers(expired)
	if err != nil {
		t.Fatalf("Servers() with an expired budget: %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1"}) {
		t.Fatalf("servers = %v, want the last known upstream", servers)
	}
}
