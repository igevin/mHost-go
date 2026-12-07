package dnsruntime

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
)

// 状态要带上系统解析器列表（scutil --dns）：状态卡靠它判断「我们是不是排
// 在第一」（#154）。networksetup 上的 DNS 列表看不到 VPN 注册的
// supplemental resolver，只看它会把「被抢先」误报成「运行中」。

// resolverListSystemDNS 是能报出解析器列表的系统 DNS 替身。
type resolverListSystemDNS struct {
	*stubSystemDNS
	resolvers []dnslifecycle.SCUtilResolver
	err       error
}

func (s *resolverListSystemDNS) SCUtilResolvers(context.Context) ([]dnslifecycle.SCUtilResolver, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.resolvers, nil
}

func newResolverListRuntime(t *testing.T, system *resolverListSystemDNS) *Runtime {
	t.Helper()
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: &stubUpstreamSource{servers: []string{"1.1.1.1"}},
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		Rules:          nil,
		ServerListen:   "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	return runtime
}

func TestStatusCarriesTheSystemResolverList(t *testing.T) {
	system := &resolverListSystemDNS{
		stubSystemDNS: &stubSystemDNS{
			capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
			current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		},
		resolvers: []dnslifecycle.SCUtilResolver{
			{Nameservers: []string{"1.0.0.1"}, Order: 101200, HasOrder: true},
			{Nameservers: []string{"127.0.0.1"}, Order: 200000, HasOrder: true},
		},
	}
	runtime := newResolverListRuntime(t, system)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if len(status.Resolvers) != 2 {
		t.Fatalf("resolvers = %+v, want the two resolvers from scutil", status.Resolvers)
	}
	if !status.Resolvers[0].HasOrder || status.Resolvers[0].Order != 101200 {
		t.Fatalf("first resolver = %+v, want order 101200", status.Resolvers[0])
	}
}

func TestStatusLeavesTheResolverListEmptyWhenItCannotBeRead(t *testing.T) {
	// 读不到就不报：单项探测失败不能把「不知道」变成「被抢先」。
	system := &resolverListSystemDNS{
		stubSystemDNS: &stubSystemDNS{
			capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
			current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		},
		err: errors.New("scutil is only supported on macOS"),
	}
	runtime := newResolverListRuntime(t, system)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if status.Resolvers != nil {
		t.Fatalf("resolvers = %+v, want nil when the list cannot be read", status.Resolvers)
	}
}

func TestStatusSkipsTheResolverListWhenDNSModeIsOff(t *testing.T) {
	// DNS 模式没开时不必跑 scutil：那时解析器列表里没有我们是天经地义。
	system := &resolverListSystemDNS{
		stubSystemDNS: &stubSystemDNS{
			capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
			current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		},
		resolvers: []dnslifecycle.SCUtilResolver{{Nameservers: []string{"192.168.1.1"}, Order: 200000, HasOrder: true}},
	}
	runtime := newResolverListRuntime(t, system)

	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if status.Resolvers != nil {
		t.Fatalf("resolvers = %+v, want nil while DNS mode is off", status.Resolvers)
	}
}
