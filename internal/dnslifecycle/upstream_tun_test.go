package dnslifecycle

import (
	"context"
	"net/netip"
	"reflect"
	"testing"
)

// TUN 代理（Stash / Clash / Surge）常使用 RFC 2544（198.18.0.0/15）作为 fake-ip
// 虚拟 DNS（例如 198.18.0.2）。它不是 loopback，若排在 DHCP 等真实上游前面，
// TUN 开启期间启动 mHost 或关 TUN 后残留该地址时，mHost 会把上游锁死在只有 TUN
// 开启才可达的虚拟地址上（#168）。
func TestIsTUNFakeIP(t *testing.T) {
	tests := []struct {
		addr string
		want bool
	}{
		{addr: "198.18.0.2", want: true},
		{addr: "198.18.0.1", want: true},
		{addr: "198.19.255.254", want: true},
		{addr: "::ffff:198.18.0.2", want: true},
		{addr: "198.17.255.254", want: false},
		{addr: "198.20.0.1", want: false},
		{addr: "192.168.1.1", want: false},
		{addr: "1.1.1.1", want: false},
		{addr: "127.0.0.1", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			parsed := netip.MustParseAddr(tt.addr)
			if got := IsTUNFakeIP(parsed); got != tt.want {
				t.Fatalf("IsTUNFakeIP(%s) = %v, want %v", tt.addr, got, tt.want)
			}
		})
	}
}

func TestUpstreamSourceDeprioritizesTUNFakeIP(t *testing.T) {
	const (
		portsOutput = "Hardware Port: Wi-Fi\nDevice: en0\n"
		nwiOutput   = `IPv4 network interface information
     en0 : flags      : 0x5 (IPv4,DNS)
           address    : 192.168.1.100
           reach      : 0x00000002 (Reachable)
   utun5 : flags      : 0x5 (IPv4,DNS)
           address    : 198.18.0.1
           reach      : 0x00000002 (Reachable)

Network interfaces: en0 utun5
`
	)

	tests := []struct {
		name           string
		outputs        map[string][]byte
		fallback       []string
		fallbackDHCP   bool
		publicFallback bool
		reachable      map[string]bool
		withProber     bool
		wantServers    []string
		wantTier       UpstreamTier
		wantErr        bool
	}{
		{
			name: "skips scutil 198.18.0.2 and uses physical DHCP upstream under utun",
			outputs: map[string][]byte{
				"route -n get default":                                []byte("  interface: utun5\n"),
				"networksetup -listallhardwareports":                  []byte(portsOutput),
				"/usr/sbin/scutil --nwi":                              []byte(nwiOutput),
				"networksetup -getdnsservers Wi-Fi":                   []byte("There aren't any DNS Servers set\n"),
				"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 198.18.0.2\n  order : 101200\n"),
				"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte("domain_name_server (ip): 192.168.1.1\n"),
			},
			fallbackDHCP: true,
			wantServers:  []string{"192.168.1.1"},
			wantTier:     UpstreamTierDHCP,
		},
		{
			name: "strips 198.18.0.2 when scutil also has a real upstream",
			outputs: map[string][]byte{
				"route -n get default":               []byte("  interface: en0\n"),
				"networksetup -listallhardwareports": []byte(portsOutput),
				"networksetup -getdnsservers Wi-Fi":  []byte("127.0.0.1\n"),
				"/usr/sbin/scutil --dns":             []byte("resolver #1\n  nameserver[0] : 198.18.0.2\nresolver #2\n  nameserver[0] : 192.168.1.1\n"),
			},
			fallbackDHCP: true,
			wantServers:  []string{"192.168.1.1"},
			wantTier:     UpstreamTierSystem,
		},
		{
			name: "falls back to DHCP even when Wi-Fi manual DNS holds stale 198.18.0.2",
			outputs: map[string][]byte{
				"route -n get default":                                []byte("  interface: en0\n"),
				"networksetup -listallhardwareports":                  []byte(portsOutput),
				"networksetup -getdnsservers Wi-Fi":                   []byte("198.18.0.2\n"),
				"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 198.18.0.2\n"),
				"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte("domain_name_server (ip): 192.168.1.1\n"),
			},
			fallback:     []string{"198.18.0.2"},
			fallbackDHCP: false,
			wantServers:  []string{"192.168.1.1"},
			wantTier:     UpstreamTierDHCP,
		},
		{
			name: "rejects unreachable stale 198.18.0.2 when no real upstream exists",
			outputs: map[string][]byte{
				"route -n get default":                                []byte("  interface: en0\n"),
				"networksetup -listallhardwareports":                  []byte(portsOutput),
				"networksetup -getdnsservers Wi-Fi":                   []byte("198.18.0.2\n"),
				"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 198.18.0.2\n"),
				"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(""),
			},
			fallback:     []string{"198.18.0.2"},
			fallbackDHCP: true,
			withProber:   true,
			reachable:    map[string]bool{},
			wantErr:      true,
		},
		{
			name: "uses public fallback instead of unreachable stale 198.18.0.2 when user enabled public fallback",
			outputs: map[string][]byte{
				"route -n get default":                                []byte("  interface: en0\n"),
				"networksetup -listallhardwareports":                  []byte(portsOutput),
				"networksetup -getdnsservers Wi-Fi":                   []byte("198.18.0.2\n"),
				"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 198.18.0.2\n"),
				"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(""),
			},
			fallback:       []string{"198.18.0.2"},
			fallbackDHCP:   true,
			publicFallback: true,
			withProber:     true,
			reachable:      map[string]bool{},
			wantServers:    publicUpstreamFallback(),
			wantTier:       UpstreamTierPublic,
		},
		{
			name: "allows reachable 198.18.0.2 as last resort when no real upstream exists",
			outputs: map[string][]byte{
				"route -n get default":                                []byte("  interface: utun5\n"),
				"networksetup -listallhardwareports":                  []byte(portsOutput),
				"/usr/sbin/scutil --nwi":                              []byte(nwiOutput),
				"networksetup -getdnsservers Wi-Fi":                   []byte("127.0.0.1\n"),
				"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 198.18.0.2\n"),
				"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(""),
			},
			fallbackDHCP: true,
			withProber:   true,
			reachable:    map[string]bool{"198.18.0.2": true},
			wantServers:  []string{"198.18.0.2"},
			wantTier:     UpstreamTierSystem,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := NewUpstreamSourceWithRunner(&stubRunner{outputs: tt.outputs})
			if len(tt.fallback) > 0 || tt.fallbackDHCP {
				source.SetFallback(tt.fallback, tt.fallbackDHCP)
			}
			source.SetPublicFallback(tt.publicFallback)
			if tt.withProber {
				source.SetProber(&stubProber{reachable: tt.reachable})
			}

			servers, err := source.Servers(context.Background())
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Servers() = %v, nil; want error", servers)
				}
				return
			}
			if err != nil {
				t.Fatalf("Servers(): %v", err)
			}
			if !reflect.DeepEqual(servers, tt.wantServers) {
				t.Fatalf("servers = %v, want %v", servers, tt.wantServers)
			}
			if source.Tier() != tt.wantTier {
				t.Fatalf("tier = %q, want %q", source.Tier(), tt.wantTier)
			}
		})
	}
}

func TestUpstreamSourcePrefersReachableLastGoodOverTUNFakeIPAndPreservesIt(t *testing.T) {
	// 先读到真实的路由器 DNS（192.168.1.1），之后接管且 TUN 打开导致所有真实层
	// 暂时读不到、只看到 198.18.0.2：
	// 1. 只要真实 lastGood 仍可达，优先沿用它，不被 TUN fake-ip 拐走；
	// 2. 若真实 lastGood 暂时不可达，可降级用可达的 198.18.0.2，且不覆盖 lastGood；
	// 3. TUN 关掉后 198.18.0.2 不可达、真实 lastGood 恢复可达时，自动切回真实上游。
	runner := &switchingRunner{
		before: map[string][]byte{
			"route -n get default":               []byte("  interface: en0\n"),
			"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":  []byte("192.168.1.1\n"),
		},
		after: map[string][]byte{
			"route -n get default":                                []byte("  interface: en0\n"),
			"networksetup -listallhardwareports":                  []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":                   []byte("127.0.0.1\n"),
			"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 198.18.0.2\n"),
			"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(""),
		},
	}
	prober := &stubProber{reachable: map[string]bool{
		"192.168.1.1": true,
		"198.18.0.2":  true,
	}}
	source := NewUpstreamSourceWithRunner(runner)
	source.SetProber(prober)

	// 初始读到真实上游。
	if _, err := source.Servers(context.Background()); err != nil {
		t.Fatalf("first Servers(): %v", err)
	}

	// 接管后且 TUN 开着、真实 lastGood 仍可达：不被 198.18.0.2 拐走。
	runner.takeover = true
	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers() with reachable lastGood: %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1"}) {
		t.Fatalf("servers = %v, want reachable real lastGood [192.168.1.1]", servers)
	}
	if source.Tier() != UpstreamTierLastKnown {
		t.Fatalf("tier = %q, want last_known", source.Tier())
	}

	// 真实 lastGood 暂时不可达时，降级到可达的 198.18.0.2，且不能覆盖 lastGood。
	prober.reachable["192.168.1.1"] = false
	servers, err = source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers() falling back to reachable TUN fake-ip: %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"198.18.0.2"}) {
		t.Fatalf("servers = %v, want [198.18.0.2]", servers)
	}

	// TUN 关闭（198.18.0.2 死）且真实上游恢复可达：自动回到之前记住的 192.168.1.1。
	prober.reachable["198.18.0.2"] = false
	prober.reachable["192.168.1.1"] = true
	servers, err = source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers() after TUN off: %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1"}) {
		t.Fatalf("servers = %v, want [192.168.1.1]", servers)
	}
	if source.Tier() != UpstreamTierLastKnown {
		t.Fatalf("tier = %q, want last_known", source.Tier())
	}
}
