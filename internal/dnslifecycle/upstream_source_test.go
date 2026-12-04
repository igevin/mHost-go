package dnslifecycle

import (
	"context"
	"errors"
	"reflect"
	"strings"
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

	// 读不到任何上游要报错：调用方（安全闸）必须知道「没有上游」，
	// 不能拿到一个空列表还当没事。
	if _, err := source.Servers(context.Background()); err == nil {
		t.Fatal("expected an error when no upstream can be found")
	}

	// 接管之后系统 DNS 指向 loopback，读不到上游了，要用接管前记下的。
	source.SetFallback([]string{"1.1.1.1", "8.8.8.8"}, false)
	servers, err := source.Servers(context.Background())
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

	if _, err := source.Servers(context.Background()); err == nil {
		t.Fatal("expected an error when only the local resolver is available")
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

// TestUpstreamSourceKeepsTheLastKnownUpstream 真机反馈（#133）：接管之后
// 系统 DNS 指向自己，DHCP 探测也可能读不到，于是每一层都空 —— 但**上一次
// 读到的上游还在用**（解析一切正常）。这时继续用它，而不是每 5 秒报一次
// 「no upstream DNS server could be found」。
func TestUpstreamSourceKeepsTheLastKnownUpstream(t *testing.T) {
	runner := &switchingRunner{
		before: map[string][]byte{
			"route -n get default":               []byte("   interface: en0\n"),
			"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":  []byte("192.168.1.1\n"),
		},
		after: map[string][]byte{
			// 接管之后：系统 DNS 是我们自己，DHCP 选项也读不到。
			"route -n get default":                                []byte("   interface: en0\n"),
			"networksetup -listallhardwareports":                  []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
			"networksetup -getdnsservers Wi-Fi":                   []byte("127.0.0.1\n"),
			"/usr/sbin/scutil --dns":                              []byte("resolver #1\n  nameserver[0] : 127.0.0.1\n"),
			"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(""),
		},
	}
	source := NewUpstreamSourceWithRunner(runner)

	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("first Servers(): %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1"}) {
		t.Fatalf("servers = %v", servers)
	}
	if source.Tier() != UpstreamTierLive {
		t.Fatalf("tier = %q, want live", source.Tier())
	}

	runner.takeover = true
	servers, err = source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers() after the takeover must not fail: %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"192.168.1.1"}) {
		t.Fatalf("servers = %v, want the last known upstream", servers)
	}
	if source.Tier() != UpstreamTierLive {
		t.Fatalf("tier = %q, want the tier of the servers in use", source.Tier())
	}
}

// TestUpstreamSourceStillFailsWithoutAnyUpstream 兜底不能削弱安全闸：一次都
// 没读到过上游时仍然要报错（无规则 + 无上游时运行时会拒绝接管）。
func TestUpstreamSourceStillFailsWithoutAnyUpstream(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
		"networksetup -getdnsservers Wi-Fi":  []byte("There aren't any DNS Servers set\n"),
	}}
	source := NewUpstreamSourceWithRunner(runner)
	if _, err := source.Servers(context.Background()); err == nil {
		t.Fatal("expected an error when no upstream was ever found")
	}
	if _, err := source.Servers(context.Background()); err == nil {
		t.Fatal("expected the error to persist")
	}
}

// switchingRunner 在 takeover 之后换一套命令输出。
type switchingRunner struct {
	before   map[string][]byte
	after    map[string][]byte
	takeover bool
}

func (r *switchingRunner) Run(_ context.Context, name string, arguments ...string) ([]byte, error) {
	key := strings.TrimSpace(name + " " + strings.Join(arguments, " "))
	outputs := r.before
	if r.takeover {
		outputs = r.after
	}
	if output, ok := outputs[key]; ok {
		return output, nil
	}
	return nil, errors.New("unexpected command: " + key)
}
