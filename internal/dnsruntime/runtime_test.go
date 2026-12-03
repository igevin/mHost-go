package dnsruntime

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsrule"
)

// stubSystemDNS 是一份可编程的系统 DNS。
type stubSystemDNS struct {
	setErr  error
	current dnslifecycle.DNSState
	capture dnslifecycle.DNSState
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
	starts  int
	process *stubProcess
}

func (l *stubLauncher) Start(context.Context) (dnslifecycle.ProxyProcess, error) {
	l.starts++
	l.process = &stubProcess{wait: make(chan error, 1)}
	return l.process, nil
}

func (l *stubLauncher) StopStale(context.Context) error {
	return nil
}

// stubUpstreamSource 是可编程的系统 DNS 上游来源。
type stubUpstreamSource struct {
	mu       sync.Mutex
	servers  []string
	fallback []string
	dhcp     bool
	// err 让来源读不到上游（模拟网络切换时的短暂失效）。
	err error
}

// Servers 模仿真实来源：live 的地址不可用（loopback，接管后就是自己）
// 时退回接管前记下的兜底。
func (s *stubUpstreamSource) Servers(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	for _, server := range s.servers {
		if address, err := netip.ParseAddr(server); err == nil && !address.IsLoopback() && !address.IsUnspecified() {
			return append([]string(nil), s.servers...), nil
		}
	}
	if len(s.fallback) > 0 {
		return append([]string(nil), s.fallback...), nil
	}
	return append([]string(nil), s.servers...), nil
}

// set 改来源的状态（测试与监视器并发时要加锁）。
func (s *stubUpstreamSource) set(servers []string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.servers = servers
	s.err = err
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

func TestRuntime_ShutdownIsIdempotent(t *testing.T) {
	// 多个退出入口都会调清理：只能执行一次，不能重复恢复系统 DNS。
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime, system, launcher := newTestRuntime(t, upstream)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	if err := runtime.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown(): %v", err)
	}
	first := len(system.current.Servers)
	if err := runtime.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() again: %v", err)
	}
	if len(system.current.Servers) != first {
		t.Fatal("second shutdown changed the system DNS again")
	}
	if launcher.starts != 1 {
		t.Fatalf("proxy started %d times, want 1", launcher.starts)
	}
}

func TestRuntime_RecoverLeftoversRestoresStaleSession(t *testing.T) {
	// 上一次崩了：系统 DNS 还指着 127.0.0.1，残留记录还在。启动时要先把
	// 上一轮收拾干净，再允许开启新的 DNS 会话。
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"127.0.0.1"}},
	}
	store := dnslifecycle.NewFileStore(t.TempDir())
	stale := dnslifecycle.RecoveryRecord{
		Original: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		Owner:    dnslifecycle.Owner{PID: 4242, Instance: "crashed"},
	}
	if err := store.Save(stale); err != nil {
		t.Fatal(err)
	}
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime, err := New(Options{
		Store:          store,
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: upstream,
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ManagerOptions: []dnslifecycle.Option{
			dnslifecycle.WithOwner(dnslifecycle.Owner{PID: 999, Instance: "mine"}),
			dnslifecycle.WithProcessAlive(func(int) bool { return false }),
		},
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	if err := runtime.RecoverLeftovers(context.Background()); err != nil {
		t.Fatalf("RecoverLeftovers(): %v", err)
	}
	if got := system.current.Servers; len(got) != 1 || got[0] != "1.1.1.1" {
		t.Fatalf("system DNS was not restored: %+v", system.current)
	}
	pending, err := store.Pending()
	if err != nil || pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestRuntime_RecoverLeftoversKeepsRecordWhenRestoreFails(t *testing.T) {
	// 恢复失败：记录必须留着（下次启动还能再试），并且明确报出来需要
	// 用户手动处理。
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"127.0.0.1"}},
		setErr:  errors.New("networksetup failed"),
	}
	store := dnslifecycle.NewFileStore(t.TempDir())
	stale := dnslifecycle.RecoveryRecord{
		Original: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		Owner:    dnslifecycle.Owner{PID: 4242, Instance: "crashed"},
	}
	if err := store.Save(stale); err != nil {
		t.Fatal(err)
	}
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime, err := New(Options{
		Store:          store,
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: upstream,
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ManagerOptions: []dnslifecycle.Option{
			dnslifecycle.WithOwner(dnslifecycle.Owner{PID: 999, Instance: "mine"}),
			dnslifecycle.WithProcessAlive(func(int) bool { return false }),
		},
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	err = runtime.RecoverLeftovers(context.Background())
	if !errors.Is(err, dnslifecycle.ErrManualRecoveryRequired) {
		t.Fatalf("error = %v, want ErrManualRecoveryRequired", err)
	}
	pending, err := store.Pending()
	if err != nil || !pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestRuntime_ReportsProxyDeathAndRestoresDNS(t *testing.T) {
	// proxy 运行中猝死：系统 DNS 要立刻恢复回去，并把错误上报给界面
	// （用户看到的是“DNS 代理已退出”，而不是“DNS 坏了却没提示”）。
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime, system, launcher := newTestRuntime(t, upstream)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	if got := system.current.Servers; len(got) != 1 || got[0] != "127.0.0.1" {
		t.Fatalf("system DNS was not taken over: %+v", system.current)
	}

	launcher.process.wait <- errors.New("killed")

	select {
	case err := <-runtime.Errors():
		if err == nil {
			t.Fatal("expected the proxy death to be reported")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("proxy death was not reported")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := system.current.Servers; len(got) == 1 && got[0] == "1.1.1.1" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("system DNS was not restored: %+v", system.current)
}

func TestRuntimeKeepsRulesChangedWhileTheModeIsOff(t *testing.T) {
	// DNS 模式没开的时候用户也可能改 Profile：那次重载不能被丢掉，
	// 否则下一次开启用的还是启动时的旧规则（用户改了规则却不生效）。
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
	}
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: &stubUpstreamSource{},
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:   "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	updated := dnsrule.NewRuleSet("v2", []dnsrule.Rule{{
		ID:      "r2",
		Pattern: dnsrule.Pattern{Kind: dnsrule.KindExact, Domain: "later.test"},
		IP:      netip.MustParseAddr("192.0.2.54"),
	}})
	runtime.SetRules(updated)

	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	defer func() { _ = runtime.Stop(context.Background()) }()
	rules := runtime.Rules()
	if rules == nil {
		t.Fatal("the runtime has no rules")
	}
	if len(rules.Rules()) != 1 || rules.Rules()[0].Pattern.Domain != "later.test" {
		t.Fatalf("the runtime kept the old rules: %+v", rules.Rules())
	}
}

func TestRuntimeReportsManualRecovery(t *testing.T) {
	// 恢复失败时要记住：那种情况下系统 DNS 可能还指着 127.0.0.1，界面
	// 必须把它显示出来（用户可能已经上不了网）。
	store := dnslifecycle.NewFileStore(t.TempDir())
	if err := store.Save(dnslifecycle.RecoveryRecord{
		Original: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		Owner:    dnslifecycle.Owner{PID: 4242, Instance: "gone"},
	}); err != nil {
		t.Fatal(err)
	}
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		setErr:  errors.New("networksetup is not available"),
	}
	runtime, err := New(Options{
		Store:          store,
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: &stubUpstreamSource{},
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.RecoverLeftovers(context.Background()); err == nil {
		t.Fatal("expected the recovery to fail")
	}
	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if !status.ManualRecovery {
		t.Fatal("the manual recovery flag was not set")
	}
}

// flushStubProcess 记录系统缓存刷新次数的测试 proxy。
type flushStubProcess struct {
	*stubProcess
	flushes int
}

func (p *flushStubProcess) FlushSystemCache(context.Context) error {
	p.flushes++
	return nil
}

type flushStubLauncher struct {
	*stubLauncher
	process *flushStubProcess
}

func (l *flushStubLauncher) Start(context.Context) (dnslifecycle.ProxyProcess, error) {
	l.stubLauncher.starts++
	l.process = &flushStubProcess{stubProcess: &stubProcess{wait: make(chan error, 1)}}
	return l.process, nil
}

func TestRuntimeSetRulesFlushesTheSystemCacheOnAVersionChange(t *testing.T) {
	// 真机回归：删掉规则后旧域名还能解析几十秒、加回来后因系统负缓存
	// 仍不通；全新域名却总是立刻生效。应用内的缓存引擎会按规则版本
	// 作废，但 mDNSResponder 的正/负缓存不会，所以规则变了必须刷系统
	// 缓存（由 root proxy 执行，不弹授权框）。
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
	}
	flushing := &flushStubLauncher{stubLauncher: &stubLauncher{}}
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       flushing,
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

	rules := dnsrule.NewRuleSet("v2", nil)
	runtime.SetRules(rules)
	if flushing.process.flushes != 1 {
		t.Fatalf("flushes after a version change = %d, want 1", flushing.process.flushes)
	}
	// 版本没变不刷：保存无关内容不该让用户系统缓存白清一次。
	runtime.SetRules(dnsrule.NewRuleSet("v2", nil))
	if flushing.process.flushes != 1 {
		t.Fatalf("flushes without a version change = %d, want 1", flushing.process.flushes)
	}
}
