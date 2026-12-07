package dnslifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	originalDNS = DNSState{Service: "Wi-Fi", Kind: KindManual, Servers: []string{"1.1.1.1", "8.8.8.8"}}
	loopbackDNS = DNSState{Service: "Wi-Fi", Kind: KindManual, Servers: []string{"127.0.0.1"}}
)

type fakeDNS struct {
	mu         sync.Mutex
	current    DNSState
	capture    DNSState
	setErr     error
	setAnyErr  error
	currentErr error
	setCalls   []DNSState
	setStarted chan struct{}
	setBlock   chan struct{}
	ignoreSets bool
}

func (f *fakeDNS) Capture(context.Context) (DNSState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneState(f.capture), nil
}

func (f *fakeDNS) Set(_ context.Context, state DNSState) error {
	if f.setBlock != nil && (len(state.Servers) != 1 || state.Servers[0] != "127.0.0.1") {
		f.setStarted <- struct{}{}
		<-f.setBlock
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setCalls = append(f.setCalls, cloneState(state))
	if f.setErr != nil && len(state.Servers) == 1 && state.Servers[0] == "127.0.0.1" {
		return f.setErr
	}
	if f.setAnyErr != nil {
		// 模拟“写系统 DNS 失败”，用来验证恢复失败时的处理。
		return f.setAnyErr
	}
	if f.ignoreSets {
		// 模拟“命令报成功但系统没真的换 DNS”。
		return nil
	}
	f.current = cloneState(state)
	return nil
}

func (f *fakeDNS) Current(_ context.Context, service string) (DNSState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.currentErr != nil {
		return DNSState{}, f.currentErr
	}
	state := cloneState(f.current)
	state.Service = service
	return state, nil
}

func (f *fakeDNS) snapshot() DNSState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneState(f.current)
}

func cloneState(state DNSState) DNSState {
	state.Servers = append([]string(nil), state.Servers...)
	return state
}

type fakeProcess struct {
	wait    chan error
	stopErr error
	stopped bool
	mu      sync.Mutex
}

func newFakeProcess() *fakeProcess {
	return &fakeProcess{wait: make(chan error, 1)}
}

func (p *fakeProcess) Stop(context.Context) error {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	p.wait <- nil
	return p.stopErr
}

func (p *fakeProcess) Wait() error {
	return <-p.wait
}

func (p *fakeProcess) exit(err error) {
	p.wait <- err
}

type fakeLauncher struct {
	process      *fakeProcess
	startErr     error
	stopStaleErr error
	staleCalls   int
}

func (l *fakeLauncher) Start(context.Context) (ProxyProcess, error) {
	if l.startErr != nil {
		return nil, l.startErr
	}
	l.process = newFakeProcess()
	return l.process, nil
}

func (l *fakeLauncher) StopStale(context.Context) error {
	l.staleCalls++
	return l.stopStaleErr
}

func newTestManager(t *testing.T, dns SystemDNS, launcher *fakeLauncher) (*Manager, *FileStore) {
	t.Helper()
	store := NewFileStore(t.TempDir())
	return NewManager(store, dns, launcher), store
}

func TestManager_StartAndStopRestoreOriginalDNS(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !manager.Running() {
		t.Fatal("manager is not running")
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, loopbackDNS) {
		t.Fatalf("current DNS = %+v", got)
	}
	pending, err := store.Pending()
	if err != nil || !pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
	if err := manager.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, originalDNS) {
		t.Fatalf("restored DNS = %+v", got)
	}
	pending, err = store.Pending()
	if err != nil || pending {
		t.Fatalf("pending after stop = %v, err = %v", pending, err)
	}
	calls := len(dns.setCalls)
	if err := manager.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(dns.setCalls) != calls {
		t.Fatal("idempotent stop changed DNS again")
	}
}

func TestManager_StartFailureRestoresAndStopsProxy(t *testing.T) {
	tests := []struct {
		name        string
		startErr    error
		setErr      error
		wantStopped bool
	}{
		{name: "proxy start fails", startErr: errors.New("authorization failed")},
		{name: "system DNS change fails", setErr: errors.New("networksetup failed"), wantStopped: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dns := &fakeDNS{capture: originalDNS, current: originalDNS, setErr: tt.setErr}
			launcher := &fakeLauncher{startErr: tt.startErr}
			manager, store := newTestManager(t, dns, launcher)
			if err := manager.Start(context.Background()); err == nil {
				t.Fatal("expected start error")
			}
			if got := dns.snapshot(); !reflect.DeepEqual(got, originalDNS) {
				t.Fatalf("DNS after failure = %+v", got)
			}
			pending, err := store.Pending()
			if err != nil || pending {
				t.Fatalf("pending = %v, err = %v", pending, err)
			}
			if launcher.process != nil {
				launcher.process.mu.Lock()
				stopped := launcher.process.stopped
				launcher.process.mu.Unlock()
				if stopped != tt.wantStopped {
					t.Fatalf("proxy stopped = %v, want %v", stopped, tt.wantStopped)
				}
			}
		})
	}
}

func TestManager_StopFailureStillRestoresDNS(t *testing.T) {
	// proxy 停不掉时，系统 DNS 仍然要恢复回去：用户能不能解析跟 proxy
	// 停没停掉没关系。恢复记录也随之清掉 —— 系统 DNS 已经是好的，留着
	// 只会让下次启动再弹一次授权框重复恢复同一份 DNS。
	//
	// 停不掉的孤儿 proxy 由下次启动的 StopStale 清（不依赖恢复标记）。
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	launcher.process.stopErr = errors.New("shutdown timed out")
	if err := manager.Stop(context.Background()); err == nil {
		t.Fatal("expected proxy stop error")
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, originalDNS) {
		t.Fatalf("DNS after failed proxy stop = %+v", got)
	}
	pending, err := store.Pending()
	if err != nil || pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_StopKeepsMarkerWhenVerificationFails(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	dns.currentErr = errors.New("cannot read DNS")
	if err := manager.Stop(context.Background()); err == nil {
		t.Fatal("expected verification error")
	}
	pending, err := store.Pending()
	if err != nil || !pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_UnexpectedProxyExitTriggersRecovery(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	launcher.process.exit(errors.New("proxy crashed"))
	waitFor(t, func() bool {
		pending, err := store.Pending()
		return err == nil && !pending && reflect.DeepEqual(dns.snapshot(), originalDNS)
	})
	if manager.Running() {
		t.Fatal("manager still running after proxy exit")
	}
	// 错误事件与 DNS 恢复是两条独立的路径，waitFor 只等到了后者。
	// 原来这里用非阻塞 select 直接读通道，事件稍晚一步就判失败 ——
	// CI 机器负载高时偶发。改成等一小段时间。
	select {
	case err := <-manager.Errors():
		if err == nil || !strings.Contains(err.Error(), "exited") {
			t.Fatalf("proxy event = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("proxy exit did not publish a lifecycle event")
	}
}

func TestManager_RunningDoesNotBlockDuringUnexpectedRecovery(t *testing.T) {
	dns := &fakeDNS{
		capture:    originalDNS,
		current:    originalDNS,
		setStarted: make(chan struct{}, 1),
		setBlock:   make(chan struct{}),
	}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	var unblock sync.Once
	unblockRecovery := func() { unblock.Do(func() { close(dns.setBlock) }) }
	defer unblockRecovery()

	launcher.process.exit(errors.New("proxy crashed"))
	select {
	case <-dns.setStarted:
	case <-time.After(time.Second):
		t.Fatal("recovery did not start")
	}
	running := make(chan bool, 1)
	go func() { running <- manager.Running() }()
	select {
	case <-running:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Running blocked behind DNS recovery")
	}
	unblockRecovery()
	// 等恢复真正做完再收尾：恢复流程会写恢复记录，测试目录被提前清掉会
	// 留下“目录非空”的报错。
	waitFor(t, func() bool {
		pending, err := store.Pending()
		return err == nil && !pending
	})
}

func TestManager_RecoverAfterApplicationKill(t *testing.T) {
	dns := &fakeDNS{current: loopbackDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	if err := store.Save(RecoveryRecord{Original: originalDNS}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if launcher.staleCalls != 1 {
		t.Fatalf("stale cleanup calls = %d", launcher.staleCalls)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, originalDNS) {
		t.Fatalf("restored DNS = %+v", got)
	}
	pending, err := store.Pending()
	if err != nil || pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_RecoveryStillRestoresDNSWhenStaleProxyCannotBeStopped(t *testing.T) {
	// 停不掉残留 proxy 不等于不能恢复系统 DNS：proxy 已经死了而系统 DNS
	// 还指着 127.0.0.1 的话，用户一点解析能力都没有。
	dns := &fakeDNS{current: loopbackDNS}
	launcher := &fakeLauncher{stopStaleErr: errors.New("proxy still running")}
	manager, store := newTestManager(t, dns, launcher)
	if err := store.Save(RecoveryRecord{Original: originalDNS}); err != nil {
		t.Fatal(err)
	}
	err := manager.Recover(context.Background())
	if err == nil {
		t.Fatal("expected the stale proxy failure to be reported")
	}
	if !strings.Contains(err.Error(), "stop stale DNS proxy") {
		t.Fatalf("error = %v, want it to mention the stale proxy", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, originalDNS) {
		t.Fatalf("DNS was not restored: %+v", got)
	}
	pending, err := store.Pending()
	if err != nil || pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_StartRejectsUnrecordedLoopback(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	dns.capture.Servers = []string{"127.0.0.1"}
	manager, _ := newTestManager(t, dns, &fakeLauncher{})
	if err := manager.Start(context.Background()); err == nil {
		t.Fatal("expected unrecorded loopback capture to fail")
	}
}

func TestFileStore_PersistsPrivateRecoveryState(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runtime")
	store := NewFileStore(dir)
	pending, err := store.Pending()
	if err != nil || pending {
		t.Fatalf("initial pending = %v, err = %v", pending, err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Pending created runtime directory: %v", err)
	}
	if err := store.Save(RecoveryRecord{Original: originalDNS}); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load()
	if err != nil || !reflect.DeepEqual(loaded.Original, originalDNS) {
		t.Fatalf("loaded = %+v, err = %v", loaded, err)
	}
	for _, name := range []string{"original-dns.json", "recovery_pending"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("%s mode = %o", name, got)
		}
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("runtime dir mode = %o", got)
	}
	if err := store.Clear(); err != nil {
		t.Fatal(err)
	}
	if err := store.Clear(); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatal("condition did not become true")
		case <-ticker.C:
			if condition() {
				return
			}
		}
	}
}
