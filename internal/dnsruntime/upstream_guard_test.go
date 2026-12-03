package dnsruntime

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsrule"
)

// 上游拿不到、又没有任何规则时，绝不能接管系统 DNS。
//
// 那时接管了也是全都不通：纯断网。这种情况必须拦在接管之前。
func TestRuntimeStartRefusesToTakeOverWithoutAnUpstream(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{}, fallback: []string{}}
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
	}
	store := dnslifecycle.NewFileStore(t.TempDir())
	runtime, err := New(Options{
		Store:          store,
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: upstream,
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:   "127.0.0.1:0",
		Rules:          dnsrule.NewRuleSet("v1", nil),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	err = runtime.Start(context.Background())
	if err == nil {
		t.Fatal("expected Start to fail without an upstream DNS server")
	}
	if !strings.Contains(err.Error(), "upstream") {
		t.Fatalf("error = %q, want it to mention the upstream", err)
	}
	// 系统 DNS 必须保持原样。
	if len(system.current.Servers) != 0 {
		t.Fatalf("system DNS = %v, want it untouched", system.current.Servers)
	}
	// 不能留下恢复记录：那会让下次启动以为有残留接管。
	if pending, pendingErr := store.Pending(); pendingErr != nil {
		t.Fatalf("Pending(): %v", pendingErr)
	} else if pending {
		t.Fatal("a recovery record was left behind")
	}
}

// 上游在运行中变空时，状态必须看得见：不能继续显示“运行中”。
//
// 现实路径：接管成功 → 切网络 / DHCP 续租 → 上游探测失败 → 上游空了。
// 那时命中规则的域名照常解析，其余域名全部 SERVFAIL —— 界面必须说出来。
func TestRuntimeStatusReportsAMissingUpstream(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"9.9.9.9"}}
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
	}
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: upstream,
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:   "127.0.0.1:0",
		Rules:          dnsrule.NewRuleSet("v1", nil),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	// 上游没了：网络切换后探测失败是这个样子。
	upstream.servers = nil
	if err := runtime.RefreshUpstream(context.Background()); err != nil {
		t.Fatalf("RefreshUpstream(): %v", err)
	}

	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if len(status.UpstreamServers) != 0 {
		t.Fatalf("upstream = %v, want none", status.UpstreamServers)
	}
	if status.UpstreamError == "" {
		t.Fatal("expected the missing upstream to be reported in the status")
	}
}

// 上游刷新失败不能让监视器退出。
//
// 切网络时上游会短暂消失（读不到 DHCP DNS）。监视器死了就再也不会更新，
// 用户会一直卡在旧上游上 —— 而新网络的 DNS 可能早就变了。
func TestWatchUpstreamSurvivesARefreshFailure(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"9.9.9.9"}}
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
	}
	runtime, err := New(Options{
		Store:            dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:        system,
		Launcher:         &stubLauncher{},
		UpstreamSource:   upstream,
		LocalAddresses:   func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:     "127.0.0.1:0",
		UpstreamInterval: 10 * time.Millisecond,
		Rules:            dnsrule.NewRuleSet("v1", nil),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	// 上游断了：刷新会失败。
	upstream.set(nil, errors.New("the system DNS is unreachable"))
	ctx, cancel := context.WithCancel(context.Background())
	watchDone := make(chan error, 1)
	go func() { watchDone <- runtime.WatchUpstream(ctx) }()

	// 上游恢复后，监视器必须还在跑：再读一次就能拿到新地址。
	time.Sleep(30 * time.Millisecond)
	upstream.set([]string{"1.1.1.1"}, nil)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(runtime.UpstreamServers()) > 0 && runtime.UpstreamServers()[0] == "1.1.1.1" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-watchDone:
	case <-time.After(time.Second):
		t.Fatal("the upstream watcher did not stop")
	}
	if got := runtime.UpstreamServers(); len(got) == 0 || got[0] != "1.1.1.1" {
		t.Fatalf("upstream = %v, want the recovered one", got)
	}
}

// 上游要跟着当前网络走（接管前是 DHCP）：切网络后上游必须跟着换。
//
// 不刷新就一直是旧地址：查询要么超时，要么打到上一张网的服务器上。
func TestRuntimeRefreshesTheUpstreamWhenTheNetworkChanges(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"192.168.1.1"}}
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
	}
	runtime, err := New(Options{
		Store:            dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:        system,
		Launcher:         &stubLauncher{},
		UpstreamSource:   upstream,
		LocalAddresses:   func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:     "127.0.0.1:0",
		UpstreamInterval: 10 * time.Millisecond,
		Rules:            dnsrule.NewRuleSet("v1", nil),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	// 换网络：DHCP 下发的地址变了。
	upstream.set([]string{"10.0.0.1"}, nil)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := runtime.UpstreamServers(); len(got) > 0 && got[0] == "10.0.0.1" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("upstream = %v, want the new network's one", runtime.UpstreamServers())
}

// 手动 DNS 是用户的意图：session 内不替他改上游。
func TestRuntimeKeepsManualDNSWithoutWatching(t *testing.T) {
	// 接管之后 live 读到的就是 127.0.0.1（我们自己），会被剔掉。
	upstream := &stubUpstreamSource{servers: []string{"127.0.0.1"}}
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"223.5.5.5"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"223.5.5.5"}},
	}
	runtime, err := New(Options{
		Store:            dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:        system,
		Launcher:         &stubLauncher{},
		UpstreamSource:   upstream,
		LocalAddresses:   func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:     "127.0.0.1:0",
		UpstreamInterval: 10 * time.Millisecond,
		Rules:            dnsrule.NewRuleSet("v1", nil),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	// 上游来源报了什么，界面就要能看见；手动 DNS 时上游保持接管前那版。
	upstream.set([]string{"10.0.0.1"}, nil)
	time.Sleep(50 * time.Millisecond)
	if got := runtime.UpstreamServers(); len(got) == 0 || got[0] != "223.5.5.5" {
		t.Fatalf("upstream = %v, want the manual one", got)
	}
}

// 上游拿不到、但有规则时：要接管。
//
// 真机教训：闸门太硬会把用户已经能用的规则一起弄没（用户反馈「DNS
// Profile 里的域名 ping 不通了」）。规则不需要上游 —— 有规则就还能服务
// 一部分域名，比完全不放行好。其余域名不解析这件事要由界面说出来。
func TestRuntimeTakesOverWhenThereAreRulesButNoUpstream(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{}, fallback: []string{}}
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
	}
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: upstream,
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:   "127.0.0.1:0",
		Rules: dnsrule.NewRuleSet("v1", []dnsrule.Rule{{
			ID:      "r1",
			Pattern: dnsrule.Pattern{Kind: dnsrule.KindExact, Domain: "phase4.test"},
			IP:      netip.MustParseAddr("192.0.2.53"),
		}}),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	// 接管发生了：系统 DNS 指向本机。
	if len(system.current.Servers) != 1 || system.current.Servers[0] != "127.0.0.1" {
		t.Fatalf("system DNS = %v, want the loopback proxy", system.current.Servers)
	}
	// 但原因必须看得见。
	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if status.UpstreamError == "" {
		t.Fatal("expected the missing upstream to be reported")
	}
}
