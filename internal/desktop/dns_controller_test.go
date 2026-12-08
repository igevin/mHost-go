package desktop

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/app/alphaboot"
	"github.com/igevin/mHost-go/internal/app/dnssvc"
	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsruntime"
	"github.com/igevin/mHost-go/internal/dnsstatus"
	"github.com/igevin/mHost-go/internal/storage"
)

// fakeDNSRuntime 是界面用的运行时替身。
type fakeDNSRuntime struct {
	status     dnsruntime.Status
	statusErr  error
	runtimeErr error
	started    bool
	stopped    bool
	running    bool
	errors     chan error
	// startErr 让 Start 失败；forceErr 让 StartForce 失败。
	startErr     error
	forceErr     error
	forceStarted bool
	// publicFallback 记录公共兜底开关的状态。
	publicFallback bool
}

func newFakeDNSRuntime() *fakeDNSRuntime {
	return &fakeDNSRuntime{errors: make(chan error, 1)}
}

func (f *fakeDNSRuntime) Start(context.Context) error {
	if f.startErr != nil {
		return f.startErr
	}
	f.started = true
	f.running = true
	return nil
}

func (f *fakeDNSRuntime) StartForce(context.Context) error {
	f.forceStarted = true
	if f.forceErr != nil {
		return f.forceErr
	}
	f.started = true
	f.running = true
	return nil
}
func (f *fakeDNSRuntime) Stop(context.Context) error     { f.stopped = true; f.running = false; return nil }
func (f *fakeDNSRuntime) Shutdown(context.Context) error { f.stopped = true; return nil }
func (f *fakeDNSRuntime) RecoverLeftovers(context.Context) error {
	return nil
}
func (f *fakeDNSRuntime) Status(context.Context) (dnsruntime.Status, error) {
	return f.status, f.statusErr
}
func (f *fakeDNSRuntime) Running() bool                { return f.running }
func (f *fakeDNSRuntime) Errors() <-chan error         { return f.errors }
func (f *fakeDNSRuntime) PublicUpstreamFallback() bool { return f.publicFallback }
func (f *fakeDNSRuntime) SetPublicUpstreamFallback(enabled bool) error {
	f.publicFallback = enabled
	return nil
}

// dnsHarness 模拟界面线程：worker 把结果排进队列，由测试线程执行。
//
// 真实应用里 dispatch 是 window.Update（界面线程），测试里同步执行的话
// 就会在工作线程上写界面状态 —— race detector 会报，用户态也不会
// 出现这种时序。
type dnsHarness struct {
	model *DNSWorkbenchModel
	mu    sync.Mutex
	queue []func()
}

func newDNSWorkbenchWithRuntime(runtime DNSRuntime) *dnsHarness {
	harness := &dnsHarness{}
	model := NewDNSWorkbenchModel(nil)
	model.Runtime = runtime
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) {
		harness.mu.Lock()
		harness.queue = append(harness.queue, fn)
		harness.mu.Unlock()
	}
	harness.model = model
	return harness
}

// drain 执行排队的界面回调。
func (h *dnsHarness) drain() {
	h.mu.Lock()
	tasks := h.queue
	h.queue = nil
	h.mu.Unlock()
	for _, task := range tasks {
		task()
	}
}

// waitFor 等一个条件成立，同时把排队的界面回调执行掉。
func (h *dnsHarness) waitFor(condition func() bool) {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		h.drain()
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.drain()
	if condition() {
		return
	}
	panic("the condition did not hold in time")
}

func TestDNSStatusCardShowsTheRunningState(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.status = dnsruntime.Status{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9"},
	}
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model
	model.RefreshStatus()
	harness.waitFor(func() bool { return model.Verdict.State == dnsstatus.StateRunning })

	tester := ui.NewTester(model.View, 1100, 700)
	tester.Frame()
	if !tester.HasText("DNS mode is running") {
		t.Fatalf("the running state is missing: %q", tester.Texts())
	}
	if !tester.HasText("Turn Off") {
		t.Fatalf("the stop action is missing: %q", tester.Texts())
	}
}

func TestDNSStatusCardWarnsWhenTheSystemDNSChanged(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.status = dnsruntime.Status{
		Running:       true,
		ProxyAlive:    true,
		SystemServers: []string{"1.1.1.1"},
		LocalServers:  []string{"127.0.0.1"},
	}
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model
	model.RefreshStatus()
	harness.waitFor(func() bool { return model.Verdict.State == dnsstatus.StateMismatch })

	tester := ui.NewTester(model.View, 1100, 700)
	tester.Frame()
	if !tester.HasText("The system DNS no longer points at this app") {
		t.Fatalf("the mismatch state is missing: %q", tester.Texts())
	}
	if !tester.HasText("Restore System DNS") {
		t.Fatalf("the restore action is missing: %q", tester.Texts())
	}
}

func TestDNSStatusCardMentionsEncryptedDNS(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.status = dnsruntime.Status{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9"},
		Encrypted:       dnslifecycle.EncryptedDNSState{Enabled: true},
	}
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model
	model.RefreshStatus()
	harness.waitFor(func() bool { return model.Verdict.State == dnsstatus.StateRunning })

	tester := ui.NewTester(model.View, 1100, 700)
	tester.Frame()
	found := false
	for _, text := range tester.Texts() {
		if strings.Contains(text, "encrypted DNS") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the encrypted DNS notice is missing: %q", tester.Texts())
	}
}

func TestDNSTurnOnStartsTheRuntime(t *testing.T) {
	runtime := newFakeDNSRuntime()
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model
	model.RefreshStatus()
	harness.waitFor(func() bool { return model.Verdict.State == dnsstatus.StateOff })

	model.StartDNSMode()
	harness.drain()
	if !runtime.started {
		t.Fatal("the runtime was not started")
	}
}

func TestDNSTurnOffStopsTheRuntime(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.status = dnsruntime.Status{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9"},
	}
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model
	model.RefreshStatus()
	harness.waitFor(func() bool { return model.Verdict.State == dnsstatus.StateRunning })

	model.StopDNSMode()
	harness.drain()
	if !runtime.stopped {
		t.Fatal("the runtime was not stopped")
	}
}

func TestDNSRuntimeErrorsBecomeVisible(t *testing.T) {
	// proxy 猝死必须让用户看见：只写在日志里等于没有。
	runtime := newFakeDNSRuntime()
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model
	model.watchRuntimeErrors()
	runtime.errors <- context.DeadlineExceeded

	harness.waitFor(func() bool { return model.Problem != nil })
	if !strings.Contains(model.Problem.Message, "proxy") {
		t.Fatalf("problem = %+v", model.Problem)
	}
}

func TestDNSProfileSaveTriggersTheRuleReload(t *testing.T) {
	// 保存 Profile 后规则要立刻生效：不用等文件监视器发现变化。
	model := newTestDNSWorkbench(t)
	reloaded := false
	model.OnProfileSaved = func() { reloaded = true }
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	model.Editor.Select(0, 0)
	model.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.SyncFromEditor()

	model.Save()
	if !reloaded {
		t.Fatal("the rule reload was not triggered")
	}
}

func TestDNSCannotStartWhileTheStartupRecoveryRuns(t *testing.T) {
	// 启动恢复还在跑时开启会话，恢复流程会把刚接管的系统 DNS 撤掉。
	runtime := newFakeDNSRuntime()
	model := newDNSWorkbenchWithRuntime(runtime).model
	model.BeginStartupRecovery()
	defer model.EndStartupRecovery()

	model.StartDNSMode()
	if runtime.started {
		t.Fatal("the runtime must not start while the recovery is running")
	}
	if model.Problem == nil {
		t.Fatal("the user should be told why nothing happened")
	}
}

func TestAlphaRecoversAndShutsDownTheDNSRuntime(t *testing.T) {
	// 启动恢复与退出清理都要走到 runtime 上：系统 DNS 是全局副作用。
	boot := &alphaboot.Result{DataDir: t.TempDir(), HostsPath: filepath.Join(t.TempDir(), "hosts")}
	boot.DNS = dnssvc.New(boot.DataDir, storage.NewOSVolume())
	model := NewAlphaModel(boot, nil)
	model.DNS.Runtime = newFakeDNSRuntime()
	model.DNS.Async = func(fn func()) { fn() }
	model.DNS.Dispatch = func(fn func()) { fn() }

	if err := model.RecoverOnStartup(context.Background()); err != nil {
		t.Fatalf("RecoverOnStartup: %v", err)
	}
	if err := model.ShutdownDNS(context.Background()); err != nil {
		t.Fatalf("ShutdownDNS: %v", err)
	}
}

func TestDNSTurnOnRestartsTheRunningSession(t *testing.T) {
	// 会话还活着时不能直接 Start：旧的 server 还占着端口，新 server 起
	// 不来，用户只会看到 “address already in use”。先停后开。
	runtime := newFakeDNSRuntime()
	runtime.running = true
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model

	model.StartDNSMode()
	harness.drain()
	if !runtime.stopped {
		t.Fatal("the previous session was not stopped")
	}
	if !runtime.started {
		t.Fatal("the session was not restarted")
	}
}

// 上游为空时状态卡不能说“运行中”。
//
// 上游空 = 规则之外的域名全部 SERVFAIL。用户看到“运行中”会以为整个
// 网络都正常，直到别的网站打不开才发现问题。
func TestDNSStatusCardWarnsWhenThereIsNoUpstream(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.status = dnsruntime.Status{
		Running:       true,
		ProxyAlive:    true,
		SystemServers: []string{"127.0.0.1"},
		LocalServers:  []string{"127.0.0.1"},
		UpstreamError: "no upstream DNS server is available",
	}
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model
	model.RefreshStatus()
	harness.waitFor(func() bool { return model.Verdict.State == dnsstatus.StateNoUpstream })

	tester := ui.NewTester(model.View, 1100, 700)
	tester.Frame()
	if tester.HasText("DNS mode is running") {
		t.Fatalf("the running state must not be shown without an upstream: %q", tester.Texts())
	}
	if !tester.HasText("No upstream DNS is available") {
		t.Fatalf("the missing upstream is not shown: %q", tester.Texts())
	}
	if !tester.HasText("no upstream DNS server is available") {
		t.Fatalf("the upstream error is not shown: %q", tester.Texts())
	}
}

// 上游地址要显示出来：用户要能确认转发去了哪里。
func TestDNSStatusCardShowsTheUpstream(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.status = dnsruntime.Status{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9", "1.1.1.1"},
	}
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model
	model.RefreshStatus()
	harness.waitFor(func() bool { return model.Verdict.State == dnsstatus.StateRunning })

	tester := ui.NewTester(model.View, 1100, 700)
	tester.Frame()
	if !tester.HasText("Upstream DNS: 9.9.9.9, 1.1.1.1") {
		t.Fatalf("the upstream is not shown: %q", tester.Texts())
	}
}

// 公共兜底默认关着，用户勾上才生效：公共 DNS 会绕过用户自己的 DNS 选择。
func TestDNSWorkbenchOffersThePublicFallback(t *testing.T) {
	runtime := newFakeDNSRuntime()
	harness := newDNSWorkbenchWithRuntime(runtime)
	model := harness.model
	model.RefreshStatus()
	harness.waitFor(func() bool { return model.Verdict.State == dnsstatus.StateOff })

	tester := ui.NewTester(model.View, 1100, 700)
	tester.Frame()
	if err := tester.Click("Upstream options"); err != nil {
		t.Fatalf("expand upstream options: %v (texts=%q)", err, tester.Texts())
	}
	tester.Frame()
	if !tester.HasText("Use public DNS when no other DNS server is found") {
		t.Fatalf("the public fallback switch is missing: %q", tester.Texts())
	}
	if runtime.publicFallback {
		t.Fatal("the public fallback must be off by default")
	}

	model.TogglePublicFallback(true)
	harness.waitFor(func() bool { return runtime.publicFallback })
	if !model.publicFallback {
		t.Fatal("the model did not record the new setting")
	}
}
