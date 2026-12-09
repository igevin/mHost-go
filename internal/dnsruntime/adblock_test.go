package dnsruntime

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/igevin/mHost-go/internal/adblock"
	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsrule"
	"github.com/igevin/mHost-go/internal/dnsupstream"
)

// 广告屏蔽接进运行时：引擎在 Start 时交给本地 DNS server，运行中换引擎
// 也要立刻生效（规则与开关本来就是原子快照，server 持有同一个引擎实例）。

// queryA 向 addr 查一个 A 记录，返回答案里的地址。
//
// 只用来查**被广告规则挡住**的域名：那些查询在本地就答了，不会真的打到
// 上游（测试里的上游是 1.1.1.1，真发出去既慢又不可靠）。
func queryA(t *testing.T, addr string, domain string) []netip.Addr {
	t.Helper()
	name := dnsmessage.MustNewName(domain + ".")
	message := dnsmessage.Message{
		Header: dnsmessage.Header{ID: 42, RecursionDesired: true},
		Questions: []dnsmessage.Question{{
			Name:  name,
			Type:  dnsmessage.TypeA,
			Class: dnsmessage.ClassINET,
		}},
	}
	packed, err := message.Pack()
	if err != nil {
		t.Fatalf("pack: %v", err)
	}
	conn, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("deadline: %v", err)
	}
	if _, err := conn.Write(packed); err != nil {
		t.Fatalf("write: %v", err)
	}
	buffer := make([]byte, 4096)
	read, err := conn.Read(buffer)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var response dnsmessage.Message
	if err := response.Unpack(buffer[:read]); err != nil {
		t.Fatalf("unpack: %v", err)
	}
	if response.Header.ID != message.Header.ID {
		t.Fatalf("response id = %d, want %d", response.Header.ID, message.Header.ID)
	}
	var addresses []netip.Addr
	for _, answer := range response.Answers {
		if record, ok := answer.Body.(*dnsmessage.AResource); ok {
			addresses = append(addresses, netip.AddrFrom4(record.A))
		}
	}
	return addresses
}

func blockingEngine(t *testing.T, domains ...string) *adblock.Engine {
	t.Helper()
	engine := adblock.NewEngine()
	engine.Apply(adblock.Rules{ZeroAddress: domains}, true)
	return engine
}

func newAdBlockRuntime(t *testing.T, engine *adblock.Engine) *Runtime {
	t.Helper()
	system := &stubSystemDNS{
		// DHCP：接管前没有手动 DNS —— 上游要跟着当前网络走，监视器才会
		// 启动（手动 DNS 是用户的意图，会话内不替用户改）。
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
	}
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: &stubUpstreamSource{servers: []string{"1.1.1.1"}},
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		Rules:          dnsrule.NewRuleSet("v1", nil),
		ServerListen:   "127.0.0.1:0",
		AdBlock:        engine,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	return runtime
}

func TestRuntimeStartServesAdBlockRules(t *testing.T) {
	runtime := newAdBlockRuntime(t, blockingEngine(t, "ads.example.com"))
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	addresses := queryA(t, runtime.ServerAddr(), "ads.example.com")
	if len(addresses) != 1 || addresses[0] != netip.MustParseAddr("0.0.0.0") {
		t.Fatalf("addresses = %v, want 0.0.0.0", addresses)
	}
	// 后缀匹配：子域同样被挡。
	if got := queryA(t, runtime.ServerAddr(), "cdn.ads.example.com"); len(got) != 1 || got[0] != netip.MustParseAddr("0.0.0.0") {
		t.Fatalf("subdomain addresses = %v, want 0.0.0.0", got)
	}
}

func TestRuntimeSetAdBlockSwapsTheEngineWhileRunning(t *testing.T) {
	runtime := newAdBlockRuntime(t, blockingEngine(t, "ads.example.com"))
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	if got := queryA(t, runtime.ServerAddr(), "ads.example.com"); len(got) != 1 {
		t.Fatalf("addresses = %v, want the first engine to block", got)
	}

	runtime.SetAdBlock(blockingEngine(t, "other.example.com"))
	if got := queryA(t, runtime.ServerAddr(), "other.example.com"); len(got) != 1 || got[0] != netip.MustParseAddr("0.0.0.0") {
		t.Fatalf("addresses = %v, want the new engine to block", got)
	}
}

func TestRuntimeSetAdBlockBeforeStartIsUsedByStart(t *testing.T) {
	runtime := newAdBlockRuntime(t, nil)
	// DNS 模式还没开：换上去的引擎要留给下一次 Start（和规则一个道理）。
	runtime.SetAdBlock(blockingEngine(t, "ads.example.com"))
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	if got := queryA(t, runtime.ServerAddr(), "ads.example.com"); len(got) != 1 || got[0] != netip.MustParseAddr("0.0.0.0") {
		t.Fatalf("addresses = %v, want 0.0.0.0", got)
	}
}

// newRuntimeForUpstream 用指定的上游来源建一个运行时（不起会话）。
func newRuntimeForUpstream(t *testing.T, upstream dnsupstream.Source) *Runtime {
	t.Helper()
	return newRuntimeForUpstreamWithInterval(t, upstream, 0)
}

func newRuntimeForUpstreamWithInterval(t *testing.T, upstream dnsupstream.Source, interval time.Duration) *Runtime {
	t.Helper()
	system := &stubSystemDNS{
		// DHCP：接管前没有手动 DNS —— 上游要跟着当前网络走，监视器才会
		// 启动（手动 DNS 是用户的意图，会话内不替用户改）。
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
	}
	runtime, err := New(Options{
		Store:            dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:        system,
		Launcher:         &stubLauncher{},
		UpstreamSource:   upstream,
		LocalAddresses:   func() ([]netip.Addr, error) { return nil, nil },
		Rules:            dnsrule.NewRuleSet("v1", nil),
		ServerListen:     "127.0.0.1:0",
		UpstreamInterval: interval,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	return runtime
}

// TestRuntimeKeepsQuietWhenARefreshFailsButUpstreamStillWorks 真机反馈
// （#133）：接管之后上游探测可能读不到（系统 DNS 是我们自己、DHCP 选项读
// 不到），但解析器手里的上游还在用 —— 这时不能报警。
func TestRuntimeKeepsQuietWhenARefreshFailsButUpstreamStillWorks(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime := newRuntimeForUpstream(t, upstream)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	// 让来源开始报错（模拟接管后各层都读不到）。
	upstream.set([]string{"1.1.1.1"}, errors.New("no upstream DNS server could be found"))

	if err := runtime.RefreshUpstream(context.Background()); err == nil {
		t.Fatal("the refresh itself must still report the failure to its caller")
	}
	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if status.UpstreamError != "" {
		t.Fatalf("upstream error = %q, want none while the upstream in hand still works", status.UpstreamError)
	}
	if len(status.UpstreamServers) == 0 {
		t.Fatalf("upstream servers = %v, want the previous ones kept", status.UpstreamServers)
	}
	select {
	case err := <-runtime.Errors():
		t.Fatalf("a runtime error was reported while the upstream still works: %v", err)
	default:
	}
}

// TestRuntimeWatcherKeepsQuietWhenUpstreamStillWorks 监视器每 5 秒刷新一次：
// 探测失败而上游还在用时，它不能一直往错误通道里塞东西（真机反馈 #133）。
func TestRuntimeWatcherKeepsQuietWhenUpstreamStillWorks(t *testing.T) {
	upstream := &stubUpstreamSource{servers: []string{"1.1.1.1"}}
	runtime := newRuntimeForUpstreamWithInterval(t, upstream, 20*time.Millisecond)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	upstream.set([]string{"1.1.1.1"}, errors.New("no upstream DNS server could be found"))

	select {
	case err := <-runtime.Errors():
		t.Fatalf("the watcher reported %v while the upstream still works", err)
	case <-time.After(300 * time.Millisecond):
	}
}

// tieredUpstreamSource 是能报告上游层级的来源替身。
type tieredUpstreamSource struct {
	stubUpstreamSource
	tier dnslifecycle.UpstreamTier
}

func (s *tieredUpstreamSource) Tier() dnslifecycle.UpstreamTier { return s.tier }

// TestRuntimeKeepsQuietWhenTheUpstreamIsTheLastKnownOne 沿用同一张网络上
// 上一次读到的上游，是接管之后的常态（系统 DNS 指向我们自己）：这时既不
// 记错误、也不留警告（#136 Review 🟡：不能把常态显示成警告）。
func TestRuntimeKeepsQuietWhenTheUpstreamIsTheLastKnownOne(t *testing.T) {
	upstream := &tieredUpstreamSource{tier: dnslifecycle.UpstreamTierLastKnown}
	upstream.set([]string{"1.1.1.1"}, nil)
	runtime := newRuntimeForUpstream(t, upstream)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	upstream.set([]string{"1.1.1.1"}, errors.New("no upstream DNS server could be found"))

	if err := runtime.RefreshUpstream(context.Background()); err == nil {
		t.Fatal("the refresh itself must still report the failure to its caller")
	}
	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if status.UpstreamError != "" || status.UpstreamNote != "" {
		t.Fatalf("error = %q, note = %q, want both empty", status.UpstreamError, status.UpstreamNote)
	}
	if status.UpstreamTier != string(dnslifecycle.UpstreamTierLastKnown) {
		t.Fatalf("tier = %q, want last_known", status.UpstreamTier)
	}
}

// TestRuntimeWarnsWhenTheUpstreamCouldNotBeReRead 来源一个可沿用的上游都
// 没有（切了网络、公共兜底被关掉……）时，手里留着的那份可能已经失效：状态
// 里要留一条说明，但不能当成错误弹出来（#136 Review 🟡）。
func TestRuntimeWarnsWhenTheUpstreamCouldNotBeReRead(t *testing.T) {
	upstream := &tieredUpstreamSource{}
	upstream.set([]string{"1.1.1.1"}, nil)
	runtime := newRuntimeForUpstream(t, upstream)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	upstream.set([]string{"1.1.1.1"}, errors.New("no upstream DNS server could be found"))

	if err := runtime.RefreshUpstream(context.Background()); err == nil {
		t.Fatal("the refresh must fail")
	}
	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if status.UpstreamError != "" {
		t.Fatalf("upstream error = %q, want none: 这不是错误，是一条说明", status.UpstreamError)
	}
	if status.UpstreamNote == "" {
		t.Fatal("the status must explain that the upstream could not be re-read")
	}
	select {
	case err := <-runtime.Errors():
		t.Fatalf("a runtime error was reported: %v", err)
	default:
	}
}

// TestRuntimeClearsTheNoteAfterASuccessfulRefresh 读到上游之后，说明要清掉：
// 留着过期的提示和完全不说一样误导人。
func TestRuntimeClearsTheNoteAfterASuccessfulRefresh(t *testing.T) {
	upstream := &tieredUpstreamSource{}
	upstream.set([]string{"1.1.1.1"}, nil)
	runtime := newRuntimeForUpstream(t, upstream)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	upstream.set([]string{"1.1.1.1"}, errors.New("no upstream DNS server could be found"))
	if err := runtime.RefreshUpstream(context.Background()); err == nil {
		t.Fatal("the refresh must fail")
	}
	upstream.set([]string{"1.1.1.1"}, nil)
	if err := runtime.RefreshUpstream(context.Background()); err != nil {
		t.Fatalf("RefreshUpstream(): %v", err)
	}
	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if status.UpstreamNote != "" {
		t.Fatalf("note = %q, want it cleared after a successful refresh", status.UpstreamNote)
	}
}

// TestRuntimeWatcherNotesAnUpstreamThatCouldNotBeReRead 监视器也要留说明：
// 手里那份上游可能已经失效，状态里不能说「一切正常」。
func TestRuntimeWatcherNotesAnUpstreamThatCouldNotBeReRead(t *testing.T) {
	upstream := &tieredUpstreamSource{}
	upstream.set([]string{"1.1.1.1"}, nil)
	runtime := newRuntimeForUpstreamWithInterval(t, upstream, 20*time.Millisecond)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	upstream.set([]string{"1.1.1.1"}, errors.New("no upstream DNS server could be found"))

	deadline := time.After(2 * time.Second)
	for {
		status, err := runtime.Status(context.Background())
		if err != nil {
			t.Fatalf("Status(): %v", err)
		}
		if status.UpstreamNote != "" {
			break
		}
		select {
		case err := <-runtime.Errors():
			t.Fatalf("a runtime error was reported: %v", err)
		case <-deadline:
			t.Fatal("the watcher never explained that the upstream could not be re-read")
		case <-time.After(20 * time.Millisecond):
		}
	}
	select {
	case err := <-runtime.Errors():
		t.Fatalf("a runtime error was reported: %v", err)
	default:
	}
}

// TestRuntimeClearsTheNoteWhenTheSessionStops 关掉 DNS 模式之后，上游的说明
// 不该还挂在状态卡上。
func TestRuntimeClearsTheNoteWhenTheSessionStops(t *testing.T) {
	upstream := &tieredUpstreamSource{}
	upstream.set([]string{"1.1.1.1"}, nil)
	runtime := newRuntimeForUpstream(t, upstream)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	upstream.set([]string{"1.1.1.1"}, errors.New("no upstream DNS server could be found"))
	if err := runtime.RefreshUpstream(context.Background()); err == nil {
		t.Fatal("the refresh must fail")
	}
	if err := runtime.Stop(context.Background()); err != nil {
		t.Fatalf("Stop(): %v", err)
	}
	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if status.UpstreamNote != "" {
		t.Fatalf("note = %q, want it cleared when the session stops", status.UpstreamNote)
	}
}

// TestRuntimeReportsWhenNoUpstreamIsLeft 兜底不能削弱报警：解析器手里一个
// 上游都没有时，刷新失败仍然要记录原因。
func TestRuntimeReportsWhenNoUpstreamIsLeft(t *testing.T) {
	upstream := &stubUpstreamSource{err: errors.New("no upstream DNS server could be found")}
	runtime := newRuntimeForUpstream(t, upstream)

	if err := runtime.RefreshUpstream(context.Background()); err == nil {
		t.Fatal("the refresh must fail")
	}
	status, err := runtime.Status(context.Background())
	if err != nil {
		t.Fatalf("Status(): %v", err)
	}
	if status.UpstreamError == "" {
		t.Fatal("the reason must be recorded when no upstream is left")
	}
}

// —— 广告屏蔽变更联动系统 DNS 缓存刷新（#183）——

type flushRecordingProcess struct {
	*stubProcess
	flushes atomic.Int32
	err     atomic.Pointer[error]
}

func (p *flushRecordingProcess) FlushSystemCache(context.Context) error {
	p.flushes.Add(1)
	if ptr := p.err.Load(); ptr != nil {
		return *ptr
	}
	return nil
}

type flushRecordingLauncher struct {
	process *flushRecordingProcess
}

func (l *flushRecordingLauncher) Start(context.Context) (dnslifecycle.ProxyProcess, error) {
	l.process = &flushRecordingProcess{stubProcess: &stubProcess{wait: make(chan error, 1)}}
	return l.process, nil
}

func (l *flushRecordingLauncher) StopStale(context.Context) error { return nil }

func newFlushTestRuntime(t *testing.T, debounce time.Duration) (*Runtime, *flushRecordingLauncher) {
	t.Helper()
	system := &stubSystemDNS{
		capture: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindDHCPEmpty},
	}
	launcher := &flushRecordingLauncher{}
	runtime, err := New(Options{
		Store:              dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:          system,
		Launcher:           launcher,
		UpstreamSource:     &stubUpstreamSource{servers: []string{"1.1.1.1"}},
		LocalAddresses:     func() ([]netip.Addr, error) { return nil, nil },
		Rules:              dnsrule.NewRuleSet("v1", nil),
		ServerListen:       "127.0.0.1:0",
		CacheFlushDebounce: debounce,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	return runtime, launcher
}

func TestRuntimeScheduleSystemCacheFlushDebouncesAndRespectsRunningState(t *testing.T) {
	runtime, launcher := newFlushTestRuntime(t, 40*time.Millisecond)

	// DNS 模式未运行时调度刷新必须静默跳过。
	runtime.ScheduleSystemCacheFlush()
	time.Sleep(80 * time.Millisecond)
	if launcher.process != nil {
		t.Fatal("proxy should not have started")
	}

	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	// 连续快速触发多次，防抖窗口内应合并为一次实际刷新。
	for i := 0; i < 5; i++ {
		runtime.ScheduleSystemCacheFlush()
		time.Sleep(5 * time.Millisecond)
	}

	deadline := time.Now().Add(2 * time.Second)
	for launcher.process.flushes.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)
	if got := launcher.process.flushes.Load(); got != 1 {
		t.Fatalf("flushes = %d, want 1 merged flush", got)
	}

	// 刷新失败时错误必须通过 Errors() 暴露。
	flushErr := errors.New("mDNSResponder unavailable")
	launcher.process.err.Store(&flushErr)
	runtime.ScheduleSystemCacheFlush()
	select {
	case err := <-runtime.Errors():
		if !errors.Is(err, flushErr) {
			t.Fatalf("error = %v, want wrapped %v", err, flushErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("flush error was not reported on Runtime.Errors()")
	}
}

func TestRuntimeStopCancelsPendingSystemCacheFlush(t *testing.T) {
	runtime, launcher := newFlushTestRuntime(t, 150*time.Millisecond)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	runtime.ScheduleSystemCacheFlush()
	if err := runtime.Stop(context.Background()); err != nil {
		t.Fatalf("Stop(): %v", err)
	}
	time.Sleep(220 * time.Millisecond)
	if got := launcher.process.flushes.Load(); got != 0 {
		t.Fatalf("flushes after Stop = %d, want 0", got)
	}
}

func TestRuntimeStartWaitsForAdBlockReadyBeforeServing(t *testing.T) {
	engine := adblock.NewEngine()
	waitCalled := make(chan struct{}, 1)

	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      &stubSystemDNS{},
		Launcher:       &stubLauncher{},
		UpstreamSource: &stubUpstreamSource{servers: []string{"1.1.1.1"}},
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		Rules:          dnsrule.NewRuleSet("v1", nil),
		ServerListen:   "127.0.0.1:0",
		AdBlock:        engine,
		WaitAdBlockReady: func(ctx context.Context) error {
			// 模拟异步冷启动编译在 DNS 启动前落地规则。
			engine.Apply(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}, true)
			waitCalled <- struct{}{}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })

	select {
	case <-waitCalled:
	default:
		t.Fatal("WaitAdBlockReady was not invoked before starting DNS server")
	}
	if got := queryA(t, runtime.ServerAddr(), "ads.example.com"); len(got) != 1 || got[0] != netip.MustParseAddr("0.0.0.0") {
		t.Fatalf("addresses = %v, want 0.0.0.0 immediately after Start (no leak window)", got)
	}
}
