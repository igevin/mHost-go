package dnslifecycle

import (
	"context"
	"reflect"
	"testing"
)

// 公共兜底默认不启用：公共 DNS 会绕过用户自己的 DNS 选择。
func TestUpstreamSourceDoesNotFallBackToThePublicResolversByDefault(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
	}}
	source := NewUpstreamSourceWithRunner(runner)
	// 接管前是 DHCP 空状态：兜底快照本身是空的。
	source.SetFallback(nil, true)

	if _, err := source.Servers(context.Background()); err == nil {
		t.Fatal("expected no upstream to be found without the public fallback")
	}
	if tier := source.Tier(); tier != "" {
		t.Fatalf("tier = %q, want none", tier)
	}
}

// 用户显式同意后，公共兜底才生效。
func TestUpstreamSourceFallsBackToThePublicResolversWhenAllowed(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
	}}
	source := NewUpstreamSourceWithRunner(runner)
	source.SetFallback(nil, true)
	source.SetPublicFallback(true)

	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers(): %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"8.8.8.8", "1.1.1.1"}) {
		t.Fatalf("servers = %v, want the public ones", servers)
	}
	if tier := source.Tier(); tier != UpstreamTierPublic {
		t.Fatalf("tier = %q, want %q", tier, UpstreamTierPublic)
	}
}

// 系统解析器（scutil）里的地址优先于 DHCP 读到的：它是解析器真正在用的。
func TestUpstreamSourcePrefersTheSystemResolver(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
		"/usr/sbin/scutil --dns": []byte(`resolver #1
  nameserver[0] : 10.0.0.53
`),
		"/usr/sbin/ipconfig getoption en0 domain_name_server": []byte(
			"domain_name_server[0] : 192.168.1.1\n"),
	}}
	source := NewUpstreamSourceWithRunner(runner)
	source.SetFallback(nil, true)

	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers(): %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"10.0.0.53"}) {
		t.Fatalf("servers = %v, want the system resolver ones", servers)
	}
	if tier := source.Tier(); tier != UpstreamTierSystem {
		t.Fatalf("tier = %q, want %q", tier, UpstreamTierSystem)
	}
}

// 手动 DNS 是用户的意图，不能被系统解析器或 DHCP 顶掉。
func TestUpstreamSourceKeepsTheManualServersFirst(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
		"/usr/sbin/scutil --dns": []byte(`resolver #1
  nameserver[0] : 10.0.0.53
`),
	}}
	source := NewUpstreamSourceWithRunner(runner)
	source.SetFallback([]string{"223.5.5.5"}, false)

	servers, err := source.Servers(context.Background())
	if err != nil {
		t.Fatalf("Servers(): %v", err)
	}
	if !reflect.DeepEqual(servers, []string{"223.5.5.5"}) {
		t.Fatalf("servers = %v, want the manual ones", servers)
	}
	if tier := source.Tier(); tier != UpstreamTierManual {
		t.Fatalf("tier = %q, want %q", tier, UpstreamTierManual)
	}
}
