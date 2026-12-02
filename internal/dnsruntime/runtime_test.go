package dnsruntime

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsrule"
)

// stubSystemDNS 是一份可编程的系统 DNS。
type stubSystemDNS struct {
	current dnslifecycle.DNSState
	capture dnslifecycle.DNSState
	setErr  error
}

func (s *stubSystemDNS) Capture(context.Context) (dnslifecycle.DNSState, error) {
	return s.capture, nil
}

func (s *stubSystemDNS) Set(_ context.Context, state dnslifecycle.DNSState) error {
	if s.setErr != nil {
		return s.setErr
	}
	s.current = state
	return nil
}

func (s *stubSystemDNS) Current(_ context.Context, service string) (dnslifecycle.DNSState, error) {
	state := s.current
	state.Service = service
	return state, nil
}

// stubProcess 是假 proxy 进程。
type stubProcess struct {
	wait chan error
}

func (p *stubProcess) Stop(context.Context) error {
	select {
	case p.wait <- nil:
	default:
	}
	return nil
}

func (p *stubProcess) Wait() error {
	return <-p.wait
}

// stubLauncher 记录启动次数。
type stubLauncher struct {
	starts int
}

func (l *stubLauncher) Start(context.Context) (dnslifecycle.ProxyProcess, error) {
	l.starts++
	return &stubProcess{wait: make(chan error, 1)}, nil
}

func (l *stubLauncher) StopStale(context.Context) error {
	return nil
}

// stubUpstreamSource 是可编程的系统 DNS 上游来源。
type stubUpstreamSource struct {
	servers  []string
	fallback []string
	dhcp     bool
}

func (s *stubUpstreamSource) Servers(context.Context) ([]string, error) {
	return s.servers, nil
}

func (s *stubUpstreamSource) SetFallback(servers []string, dhcp bool) {
	s.fallback = servers
	s.dhcp = dhcp
}

// plainUpstreamSource 是不支持兜底的上游来源。
type plainUpstreamSource struct{}

func (p *plainUpstreamSource) Servers(context.Context) ([]string, error) {
	return nil, nil
}

func newTestRuntime(t *testing.T, upstream *stubUpstreamSource) (*Runtime, *stubSystemDNS, *stubLauncher) {
	t.Helper()
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
	}
	launcher := &stubLauncher{}
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       launcher,
		UpstreamSource: upstream,
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		Rules: dnsrule.NewRuleSet("v1", []dnsrule.Rule{{
			ID:      "r1",
			Pattern: dnsrule.Pattern{Kind: dnsrule.KindExact, Domain: "phase4.test"},
			IP:      netip.MustParseAddr("192.0.2.53"),
		}}),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	return runtime, system, launcher
}

func TestNewRejectsUpstreamSourceWithoutFallback(t *testing.T) {
	// 上游来源不能接收接管前的快照：接管后系统 DNS 指向 127.0.0.1，
	// 没有兜底就等于没有上游。这种事要早点报错，不能靠运行时的类型断言
	// 悄悄跳过。
	_, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      &stubSystemDNS{},
		Launcher:       &stubLauncher{},
		UpstreamSource: &plainUpstreamSource{},
	})
	if err == nil {
		t.Fatal("expected the upstream source without fallback support to be rejected")
	}
}

func TestRuntimeStartServesDNSAndTakesOverSystemDNS(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime, system, launcher := newTestRuntime(t, upstream)

	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	if launcher.starts != 1 {
		t.Fatalf("proxy starts = %d, want 1", launcher.starts)
	}
	if got := system.current.Servers; len(got) != 1 || got[0] != "127.0.0.1" {
		t.Fatalf("system DNS = %v, want the loopback proxy", got)
	}
	if runtime.ServerAddr() == "" {
		t.Fatal("expected the runtime to report its local DNS address")
	}
}

func TestRuntimeStartRollsBackWhenSystemDNSCannotBeChanged(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime, system, _ := newTestRuntime(t, upstream)
	system.setErr = errors.New("networksetup failed")

	if err := runtime.Start(context.Background()); err == nil {
		t.Fatal("expected the start to fail")
	}
	if runtime.ServerAddr() != "" {
		t.Fatal("expected the local DNS server to be closed after a failed start")
	}
}

func TestRuntimeRefreshesUpstreamWhenSystemDNSChanges(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime, _, _ := newTestRuntime(t, upstream)

	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	if got := runtime.UpstreamServers(); len(got) != 1 || got[0] != "1.1.1.1" {
		t.Fatalf("upstream = %v, want [1.1.1.1]", got)
	}

	upstream.servers = []string{"9.9.9.9"}
	if err := runtime.RefreshUpstream(context.Background()); err != nil {
		t.Fatalf("RefreshUpstream(): %v", err)
	}
	if got := runtime.UpstreamServers(); len(got) != 1 || got[0] != "9.9.9.9" {
		t.Fatalf("upstream = %v, want [9.9.9.9]", got)
	}
}

func TestRuntimeKeepsOriginalDNSAsUpstreamFallback(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"127.0.0.1"}}
	runtime, _, _ := newTestRuntime(t, upstream)

	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	// 接管后系统 DNS 指向 loopback，上游来源必须还留着接管前的服务器。
	if len(upstream.fallback) != 1 || upstream.fallback[0] != "1.1.1.1" {
		t.Fatalf("fallback = %v, want [1.1.1.1]", upstream.fallback)
	}
}

func TestRuntimeDetectsEncryptedDNS(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime, _, _ := newTestRuntime(t, upstream)
	runtime.options.EncryptedDNS = &stubEncryptedDetector{}

	state, err := runtime.EncryptedDNS(context.Background())
	if err != nil {
		t.Fatalf("EncryptedDNS(): %v", err)
	}
	if !state.Enabled {
		t.Fatal("expected the encrypted DNS state to be reported")
	}
}

type stubEncryptedDetector struct{}

func (s *stubEncryptedDetector) Detect(context.Context) (dnslifecycle.EncryptedDNSState, error) {
	return dnslifecycle.EncryptedDNSState{Enabled: true, Sources: []string{"test"}}, nil
}

func TestRuntimeStopRestoresSystemDNS(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime, system, _ := newTestRuntime(t, upstream)

	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	if err := runtime.Stop(context.Background()); err != nil {
		t.Fatalf("Stop(): %v", err)
	}
	if got := system.current.Servers; len(got) != 1 || got[0] != "1.1.1.1" {
		t.Fatalf("system DNS = %v, want the original server", got)
	}
	if runtime.ServerAddr() != "" {
		t.Fatal("expected the local DNS server to be closed")
	}
}

// stubInspector 模拟“判断某个 PID 是不是本应用的进程”。
type stubInspector struct {
	owned map[int]bool
}

func (s *stubInspector) OwnedByApp(pid int) bool {
	return s.owned[pid]
}

func TestRuntimeStartFailureDoesNotTouchAnotherInstanceDNS(t *testing.T) {
	// 另一个实例正在服务系统 DNS，我们的启动失败（被互斥检查拦下）后
	// 的失败清理不能把它的系统 DNS 抢回来。
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"127.0.0.1"}},
	}
	store := dnslifecycle.NewFileStore(t.TempDir())
	foreign := dnslifecycle.RecoveryRecord{
		Original: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		Owner:    dnslifecycle.Owner{PID: 4242, Instance: "other"},
	}
	if err := store.Save(foreign); err != nil {
		t.Fatal(err)
	}
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime, err := New(Options{
		Store:          store,
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: upstream,
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:   "127.0.0.1:0",
		ManagerOptions: []dnslifecycle.Option{
			dnslifecycle.WithOwner(dnslifecycle.Owner{PID: 999, Instance: "mine"}),
			dnslifecycle.WithProcessAlive(func(int) bool { return true }),
			dnslifecycle.WithProcessInspector(&stubInspector{owned: map[int]bool{4242: true}}),
		},
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	err = runtime.Start(context.Background())
	if !errors.Is(err, dnslifecycle.ErrAnotherInstanceRunning) {
		t.Fatalf("error = %v, want ErrAnotherInstanceRunning", err)
	}
	if got := system.current.Servers; len(got) != 1 || got[0] != "127.0.0.1" {
		t.Fatalf("system DNS was touched: %+v", system.current)
	}
	pending, err := store.Pending()
	if err != nil || !pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}
