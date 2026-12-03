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

// 上游拿不到时绝不能接管系统 DNS。
//
// 真机事故：上游探测失败 → 上游为空 → 引擎回答不了任何未命中规则的
// 域名 → 但系统 DNS 已经被切到 127.0.0.1 → 用户彻底断网，而且界面
// 什么都不说。安全闸就是拦住这一条：没有上游就不接管。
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
