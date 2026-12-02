package dnslifecycle

import (
	"context"
	"reflect"
	"testing"
)

func TestUpstreamSourceFallsBackToCapturedServers(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":                 []byte("   interface: en0\n"),
		"networksetup -listallhardwareports":   []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
		"networksetup -getdnsservers Wi-Fi":    []byte("There aren't any DNS Servers set\n"),
		"networksetup -getdnsservers Ethernet": []byte("There aren't any DNS Servers set\n"),
	}}
	source := NewUpstreamSourceWithRunner(runner)

	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers(): %v", err)
	}
	if len(servers) != 0 {
		t.Fatalf("servers = %v, want none", servers)
	}

	// 接管之后系统 DNS 指向 loopback，读不到上游了，要用接管前记下的。
	source.SetFallback([]string{"1.1.1.1", "8.8.8.8"}, false)
	servers, err = source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers(): %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"1.1.1.1", "8.8.8.8"}) {
		t.Fatalf("servers = %v, want the captured ones", servers)
	}
}

func TestUpstreamSourcePrefersLiveServers(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
		"networksetup -getdnsservers Wi-Fi":  []byte("9.9.9.9\n"),
	}}
	source := NewUpstreamSourceWithRunner(runner)
	source.SetFallback([]string{"1.1.1.1"}, false)

	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers(): %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"9.9.9.9"}) {
		t.Fatalf("servers = %v, want the live ones", servers)
	}
}

func TestUpstreamSourceDropsLoopback(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
		"networksetup -getdnsservers Wi-Fi":  []byte("127.0.0.1\n"),
	}}
	source := NewUpstreamSourceWithRunner(runner)

	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers(): %v", err)
	}
	if len(servers) != 0 {
		t.Fatalf("servers = %v, want none (loopback is our own proxy)", servers)
	}
}

func TestUpstreamSourceUsesLiveDHCPServersWhenOriginalWasDHCP(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
		"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(
			"domain_name_server (ip): 192.168.1.1\ndomain_name_server (ip): 192.168.1.2\n"),
	}}
	source := NewUpstreamSourceWithRunner(runner)
	// 接管前没有手动 DNS（DNS 由 DHCP 下发）：上游要跟着当前网络走。
	source.SetFallback(nil, true)

	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers(): %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1", "192.168.1.2"}) {
		t.Fatalf("servers = %v, want the DHCP ones", servers)
	}
}

func TestUpstreamSourceKeepsManualServersAfterNetworkSwitch(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
		"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(
			"domain_name_server (ip): 192.168.9.9\n"),
	}}
	source := NewUpstreamSourceWithRunner(runner)
	// 接管前是手动 DNS：手动设置会跟着系统设置走，切网络也不变，
	// 不能被 DHCP 的地址顶掉。
	source.SetFallback([]string{"1.1.1.1"}, false)

	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers(): %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"1.1.1.1"}) {
		t.Fatalf("servers = %v, want the manual ones", servers)
	}
}

func TestUpstreamSourceFallsBackWhenDHPCannotBeRead(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
	}}
	source := NewUpstreamSourceWithRunner(runner)
	source.SetFallback([]string{"9.9.9.9"}, true)

	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers(): %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"9.9.9.9"}) {
		t.Fatalf("servers = %v, want the captured fallback", servers)
	}
}
