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

func (p *stubProber) Probe(_ context.Context, server string) error {
	p.calls++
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

func TestUpstreamSourceRefusesTheLastKnownUpstreamWhenTheResolversChanged(t *testing.T) {
	// 同一张网（还是 Wi-Fi），但解析器列表变了：VPN / TUN 上下线就是这种
	// 现场。上一套环境里读到的上游不能继续用。
	runner := &switchingRunner{
		before: map[string][]byte{
			"route -n get default":               []byte("   interface: en0\n"),
			"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":  []byte("198.18.0.2\n"),
			"/usr/sbin/scutil --dns": []byte(`resolver #1
  nameserver[0] : 198.18.0.2
  order    : 101200
`),
		},
		after: map[string][]byte{
			// TUN 关掉了：解析器列表里只剩我们自己，DHCP 也读不到。
			"route -n get default":                                []byte("   interface: en0\n"),
			"networksetup -listallhardwareports":                  []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":                   []byte("127.0.0.1\n"),
			"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 127.0.0.1\n"),
			"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(""),
		},
	}
	source := NewUpstreamSourceWithRunner(runner)
	// 上游其实还「答得上话」（探测不出问题），但环境已经换了。
	source.SetProber(&stubProber{reachable: map[string]bool{"198.18.0.2": true}})

	if _, err := source.Servers(context.Background()); err != nil {
		t.Fatalf("first Servers(): %v", err)
	}
	runner.takeover = true
	if _, err := source.Servers(context.Background()); err == nil {
		t.Fatal("an upstream read in another environment must not be reused")
	}
}

func TestResolverSignatureIgnoresScopedAndLocalResolvers(t *testing.T) {
	// 环境签名只认「无限定域、非本机」的解析器地址：
	//   - 带 `domain :` 的解析器只负责那个域，出现或消失不算换了环境；
	//   - 接管之后多出来的那个 loopback 解析器是我们自己，不能因此判成
	//     「环境变了」而拒绝沿用上一次读到的上游（#133 会回归）。
	before := []SCUtilResolver{
		{Nameservers: []string{"192.168.1.1"}, Order: 200000, HasOrder: true},
	}
	after := []SCUtilResolver{
		{Nameservers: []string{"10.0.0.53"}, Order: 100000, HasOrder: true, Domain: "corp.example"},
		{Nameservers: []string{"192.168.1.1"}, Order: 200000, HasOrder: true},
		{Nameservers: []string{"127.0.0.1"}, Order: 200001, HasOrder: true},
	}
	if environmentOf(before) != environmentOf(after) {
		t.Fatalf("environment changed: %+v vs %+v", environmentOf(before), environmentOf(after))
	}
}

func TestResolverSignatureNoticesAVanishedResolver(t *testing.T) {
	// TUN 关掉：clash 的 fake-ip 解析器消失了 —— 这就是「换了环境」。
	before := []SCUtilResolver{
		{Nameservers: []string{"198.18.0.2"}, Order: 101200, HasOrder: true},
	}
	after := []SCUtilResolver{
		{Nameservers: []string{"127.0.0.1"}, Order: 200000, HasOrder: true},
	}
	if environmentOf(before) == environmentOf(after) {
		t.Fatal("a vanished resolver must change the environment signature")
	}
}

func TestSameEnvironmentTreatsUnknownAsUnchanged(t *testing.T) {
	// 读不到解析器列表（平台不支持、scutil 失败）时不能判成「换了环境」：
	// 那是把「不知道」当成「变了」，会把正常会话误报成没有上游。
	known := environmentOf([]SCUtilResolver{{Nameservers: []string{"192.168.1.1"}}})
	if !sameEnvironment(environment{}, known) {
		t.Fatal("an unknown environment must not count as a change")
	}
	if !sameEnvironment(known, environment{}) {
		t.Fatal("an unknown recorded environment must not count as a change")
	}
}
