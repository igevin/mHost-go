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
	source.SetFallback([]string{"1.1.1.1", "8.8.8.8"})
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
	source.SetFallback([]string{"1.1.1.1"})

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
