package dnsruntime

import (
	"context"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
)

// 接管前系统 DNS 若全是 TUN fake-ip（例如 Stash 残留的 198.18.0.2），不能把它
// 当作「用户的固定手动 DNS」而关闭上游监视器；必须启用 DHCP 发现与定期刷新，
// 同时恢复记录仍保留原样（#168）。
func TestStartFollowsNetworkWhenCapturedDNSIsTUNFakeIP(t *testing.T) {
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"198.18.0.2"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"198.18.0.2"}},
	}
	source := &stubUpstreamSource{servers: []string{"198.18.0.2"}}
	runtime, err := New(Options{
		Store:            dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:        system,
		Launcher:         &stubLauncher{},
		UpstreamSource:   source,
		LocalAddresses:   func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:     "127.0.0.1:0",
		UpstreamInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	if !source.dhcp {
		t.Fatal("expected dhcp fallback to be enabled when captured DNS is a TUN fake-ip")
	}

	// 模拟关掉 TUN 后真实上游出现：监视器必须自动把上游切到新地址，而不是
	// 永远停在 198.18.0.2。
	source.set([]string{"192.168.1.1"}, nil)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if reflect.DeepEqual(runtime.UpstreamServers(), []string{"192.168.1.1"}) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("upstream stayed %v, want [192.168.1.1] after network recovery", runtime.UpstreamServers())
}
