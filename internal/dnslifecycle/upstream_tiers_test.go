package dnslifecycle

import (
	"context"
	"reflect"
	"testing"
)

// scutil --dns 是系统解析器的权威视图：DHCP 下发的 DNS、VPN 的 DNS、
// MDM 推的 DNS 都在里面，而且不依赖默认路由（VPN 时默认路由在 utun 上，
// 按默认路由找设备的做法会失败）。
func TestSCUtilServersReadsTheResolverState(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"/usr/sbin/scutil --dns": []byte(`resolver #1
  search domain[0] : lan
  nameserver[0] : 192.168.1.1
  nameserver[1] : 2001:db8::1
  flags   : Request A records
  reach   : 0x00020002 (Messages)

resolver #2
  search domain[0] : corp
  nameserver[0] : 10.0.0.53
`),
	}}
	setup := NewNetworkSetupWithRunner(runner)

	servers, err := setup.SCUtilServers(context.Background())
	if err != nil {
		t.Fatalf("SCUtilServers(): %v", err)
	}
	want := []string{"192.168.1.1", "2001:db8::1", "10.0.0.53"}
	if !reflect.DeepEqual(servers, want) {
		t.Fatalf("servers = %v, want %v", servers, want)
	}
}

func TestParseSCUtilNameserversSkipsTheLocalResolver(t *testing.T) {
	// 接管之后 scutil 也会报 127.0.0.1：那是我们自己，不能当上游。
	servers := parseSCUtilNameservers(`resolver #1
  nameserver[0] : 127.0.0.1
  nameserver[1] : 9.9.9.9
`)
	if !reflect.DeepEqual(servers, []string{"9.9.9.9"}) {
		t.Fatalf("servers = %v, want [9.9.9.9]", servers)
	}
}

// 上游要分层挑：第一层能用就用第一层，全是本机地址就往下走。
func TestSelectUpstreamPicksTheFirstUsableTier(t *testing.T) {
	servers, tier := selectUpstream([]upstreamCandidate{
		{tier: UpstreamTierLive, servers: []string{"127.0.0.1"}},
		{tier: UpstreamTierSystem, servers: []string{"192.168.1.1"}},
		{tier: UpstreamTierDHCP, servers: []string{"8.8.8.8"}},
	})
	if tier != UpstreamTierSystem {
		t.Fatalf("tier = %q, want %q", tier, UpstreamTierSystem)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1"}) {
		t.Fatalf("servers = %v, want [192.168.1.1]", servers)
	}
}

func TestSelectUpstreamFallsBackToThePublicResolvers(t *testing.T) {
	servers, tier := selectUpstream([]upstreamCandidate{
		{tier: UpstreamTierLive, servers: []string{"127.0.0.1"}},
		{tier: UpstreamTierPublic, servers: []string{"8.8.8.8", "1.1.1.1"}},
	})
	if tier != UpstreamTierPublic {
		t.Fatalf("tier = %q, want %q", tier, UpstreamTierPublic)
	}
	if !reflect.DeepEqual(servers, []string{"8.8.8.8", "1.1.1.1"}) {
		t.Fatalf("servers = %v, want the public ones", servers)
	}
}

func TestSelectUpstreamReportsNothingWhenEveryTierIsEmpty(t *testing.T) {
	servers, tier := selectUpstream([]upstreamCandidate{
		{tier: UpstreamTierLive, servers: []string{"127.0.0.1"}},
		{tier: UpstreamTierDHCP},
	})
	if len(servers) != 0 {
		t.Fatalf("servers = %v, want none", servers)
	}
	if tier != "" {
		t.Fatalf("tier = %q, want none", tier)
	}
}

// DHCP 的 DNS 要遍历所有接口：默认路由那个设备可能是 utun（VPN），
// 只试它一个会读不到。
func TestDHCPServersTriesEveryInterface(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: utun3\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n\nHardware Port: Ethernet\nDevice: en1\n"),
		"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(
			"domain_name_server[0] : 192.168.1.1\n"),
	}}
	setup := NewNetworkSetupWithRunner(runner)

	servers, err := setup.DHCPServers(context.Background())
	if err != nil {
		t.Fatalf("DHCPServers(): %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1"}) {
		t.Fatalf("servers = %v, want [192.168.1.1]", servers)
	}
}
