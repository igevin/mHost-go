package dnslifecycle

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

// foreignRecord 造一个“别的实例留下的恢复记录”。
func foreignRecord() RecoveryRecord {
	return RecoveryRecord{Original: originalDNS, Owner: Owner{PID: 4242, Instance: "other"}}
}

// liveForeignManager 造一个管理器：store 里有一条别的实例留下的恢复记录，
// 那个实例还活着，而且确实还是本应用的进程。
func liveForeignManager(t *testing.T, dns *fakeDNS) (*Manager, *FileStore) {
	t.Helper()
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	manager = managerWithOwner(manager, Owner{PID: 999, Instance: "mine"}, true)
	manager.inspector = &stubInspector{owned: map[int]bool{4242: true}}
	if err := store.Save(foreignRecord()); err != nil {
		t.Fatal(err)
	}
	return manager, store
}

func TestManager_StopDoesNotRestoreAnotherLiveInstanceDNS(t *testing.T) {
	// 别的实例正在服务系统 DNS，我们的 Stop 不能把它抢回来：它的 proxy
	// 还在跑、UI 还显示“运行中”，系统 DNS 却已经不是 127.0.0.1，规则会
	// 静默失效，而且它之后也没法正确恢复（记录被清掉了）。
	dns := &fakeDNS{current: loopbackDNS}
	manager, store := liveForeignManager(t, dns)

	err := manager.Stop(context.Background())
	if !errors.Is(err, ErrAnotherInstanceRunning) {
		t.Fatalf("error = %v, want ErrAnotherInstanceRunning", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, loopbackDNS) {
		t.Fatalf("system DNS was touched: %+v", got)
	}
	if len(dns.setCalls) != 0 {
		t.Fatalf("system DNS was written: %+v", dns.setCalls)
	}
	pending, err := store.Pending()
	if err != nil || !pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_StopRestoresStaleRecordOfDeadInstance(t *testing.T) {
	// 记录的主人已经不在了（上次崩溃）：这时恢复系统 DNS 是对的，不能被
	// 归属判断堵住。
	dns := &fakeDNS{current: loopbackDNS}
	manager, store := newTestManager(t, dns, &fakeLauncher{})
	manager = managerWithOwner(manager, Owner{PID: 999, Instance: "mine"}, false)
	if err := store.Save(foreignRecord()); err != nil {
		t.Fatal(err)
	}

	if err := manager.Stop(context.Background()); err != nil {
		t.Fatalf("Stop(): %v", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, originalDNS) {
		t.Fatalf("system DNS was not restored: %+v", got)
	}
	pending, err := store.Pending()
	if err != nil || pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_RecoverForceRestoresAnotherLiveInstanceDNS(t *testing.T) {
	// 用户明确要求“我的 DNS 还给我”时，强制恢复必须能绕过归属判断。
	dns := &fakeDNS{current: loopbackDNS}
	manager, store := liveForeignManager(t, dns)

	if err := manager.RecoverForce(context.Background()); err != nil {
		t.Fatalf("RecoverForce(): %v", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, originalDNS) {
		t.Fatalf("system DNS was not restored: %+v", got)
	}
	pending, err := store.Pending()
	if err != nil || pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_StopRestoresRecordFromSamePID(t *testing.T) {
	// 同一个进程里的第二个 Manager（或者旧实例崩了、PID 被本进程复用）：
	// 记录是我们自己的，要能恢复。
	dns := &fakeDNS{current: loopbackDNS}
	manager, store := newTestManager(t, dns, &fakeLauncher{})
	manager = managerWithOwner(manager, Owner{PID: 999, Instance: "mine"}, true)
	manager.inspector = &stubInspector{owned: map[int]bool{999: true}}
	if err := store.Save(RecoveryRecord{
		Original: originalDNS,
		Owner:    Owner{PID: 999, Instance: "older-manager"},
	}); err != nil {
		t.Fatal(err)
	}

	if err := manager.Stop(context.Background()); err != nil {
		t.Fatalf("Stop(): %v", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, originalDNS) {
		t.Fatalf("system DNS was not restored: %+v", got)
	}
}

func TestManager_StopDoesNotRestoreOwnerlessRecordOfLiveInstance(t *testing.T) {
	// 没有实例标识的旧记录：如果它的主人还活着且确实是本应用，说明有人
	// 正在服务，不能抢。
	dns := &fakeDNS{current: loopbackDNS}
	manager, store := newTestManager(t, dns, &fakeLauncher{})
	manager = managerWithOwner(manager, Owner{PID: 999, Instance: "mine"}, true)
	manager.inspector = &stubInspector{owned: map[int]bool{4242: true}}
	if err := store.Save(RecoveryRecord{
		Original: originalDNS,
		Owner:    Owner{PID: 4242},
	}); err != nil {
		t.Fatal(err)
	}

	err := manager.Stop(context.Background())
	if !errors.Is(err, ErrAnotherInstanceRunning) {
		t.Fatalf("error = %v, want ErrAnotherInstanceRunning", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, loopbackDNS) {
		t.Fatalf("system DNS was touched: %+v", got)
	}
}

func TestManager_RestoreFailureKeepsRecordAndAsksForManualRecovery(t *testing.T) {
	// 恢复写回失败时：记录必须留着（下次启动还能恢复），并且要明确告诉
	// 用户“系统 DNS 还指着 127.0.0.1，请手动处理”，不能静默丢弃。
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	dns.mu.Lock()
	dns.setAnyErr = errors.New("networksetup failed")
	dns.mu.Unlock()

	err := manager.Stop(context.Background())
	if !errors.Is(err, ErrManualRecoveryRequired) {
		t.Fatalf("error = %v, want ErrManualRecoveryRequired", err)
	}
	if !strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("error = %v, want it to mention the loopback DNS", err)
	}
	pending, err := store.Pending()
	if err != nil || !pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_PassesOwnerAndRecoveryFileToLauncher(t *testing.T) {
	// 提权 proxy 要知道两件事：主人是谁、恢复记录在哪 —— 主人没了的时候
	// 它才能自己把系统 DNS 恢复回去。
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &contextLauncher{}
	manager := NewManager(NewFileStore(t.TempDir()), dns, launcher)
	manager = managerWithOwner(manager, Owner{PID: 4321, Instance: "mine"}, true)

	if err := manager.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	if launcher.context.OwnerPID != 4321 {
		t.Fatalf("owner pid = %d, want 4321", launcher.context.OwnerPID)
	}
	if launcher.context.RecoveryFile == "" {
		t.Fatal("the recovery file path was not passed to the launcher")
	}
	if _, err := os.Stat(launcher.context.RecoveryFile); err != nil {
		t.Fatalf("the recovery file does not exist: %v", err)
	}
}

// contextLauncher 记录启动前收到的上下文。
type contextLauncher struct {
	fakeLauncher
	context ProxyContext
}

func (l *contextLauncher) SetProxyContext(proxyContext ProxyContext) {
	l.context = proxyContext
}

func TestManager_StartContinuesWhenStaleCleanupFails(t *testing.T) {
	// 清孤儿 proxy 失败（pid 文件里的 PID 已被别的进程复用）不能把 DNS
	// 模式彻底堵死：继续往下走。
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{stopStaleErr: errors.New("pid 4242 belongs to another program")}
	manager, store := newTestManager(t, dns, launcher)
	if err := manager.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	if !manager.Running() {
		t.Fatal("manager should be running")
	}
	pending, err := store.Pending()
	if err != nil || !pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_StartFailureClearsTheRecordItJustWrote(t *testing.T) {
	// 启动失败时不能留下恢复记录：系统 DNS 根本没被改过，下次启动却要
	// 为它再弹一次管理员密码框。
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{startErr: errors.New("authorization failed")}
	manager, store := newTestManager(t, dns, launcher)
	if err := manager.Start(context.Background()); err == nil {
		t.Fatal("expected start error")
	}
	pending, err := store.Pending()
	if err != nil || pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_RecoverRefusesWhileASessionIsRunning(t *testing.T) {
	// 启动恢复是异步的，可能和用户“开启 DNS 模式”撞上：这时不能把刚起
	// 来的会话的 127.0.0.1 撤掉（界面却还显示运行中）。
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := manager.Recover(context.Background()); err == nil {
		t.Fatal("expected the recovery to be refused while a session is running")
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, loopbackDNS) {
		t.Fatalf("the running session was disturbed: %+v", got)
	}
	pending, err := store.Pending()
	if err != nil || !pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_RecoverForceRunsWhileASessionIsRunning(t *testing.T) {
	// 强制恢复不受“会话在跑就拒绝恢复”的限制：用户明确要求“我的 DNS 还
	// 给我”时，哪怕会话还在跑也要照做。
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := manager.RecoverForce(context.Background()); err != nil {
		t.Fatalf("RecoverForce(): %v", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, originalDNS) {
		t.Fatalf("system DNS was not restored: %+v", got)
	}
	_ = store
}

// activeServiceDNS 是能说出活动网络服务的假系统 DNS。
type activeServiceDNS struct {
	*fakeDNS
	active string
	// activeState 是活动服务自己的 DNS 状态（每个服务的 DNS 是独立的）。
	activeState DNSState
}

func (f *activeServiceDNS) ActiveService(context.Context) (string, error) {
	return f.active, nil
}

func (f *activeServiceDNS) Current(ctx context.Context, service string) (DNSState, error) {
	if service == f.active {
		return cloneState(f.activeState), nil
	}
	return f.fakeDNS.Current(ctx, service)
}

func TestManager_RestoreAlsoReleasesTheActiveServiceAfterANetworkChange(t *testing.T) {
	// 用户在接管期间换了网络（Wi-Fi → 以太网）：记录里的服务已经不是
	// 活动的那个。只恢复它的话，当前活动服务仍然指着 127.0.0.1 ——
	// 用户没有解析能力，而且 marker 被清掉后下次启动也不会再恢复。
	store := NewFileStore(t.TempDir())
	dns := &activeServiceDNS{
		fakeDNS: &fakeDNS{
			// 活动服务还指着 127.0.0.1：那是本次接管留下的，必须清掉。
			current: DNSState{Service: "Ethernet", Kind: KindManual, Servers: []string{"127.0.0.1"}},
			capture: DNSState{Service: "Wi-Fi", Kind: KindManual, Servers: []string{"1.1.1.1"}},
		},
		active: "Ethernet",
		activeState: DNSState{
			Service: "Ethernet", Kind: KindManual, Servers: []string{"127.0.0.1"},
		},
	}
	manager := NewManager(store, dns, &fakeLauncher{})
	if err := store.Save(RecoveryRecord{
		Original: DNSState{Service: "Wi-Fi", Kind: KindManual, Servers: []string{"1.1.1.1"}},
		Owner:    Owner{PID: 4242, Instance: "gone"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Recover(context.Background()); err != nil {
		t.Fatalf("Recover(): %v", err)
	}
	var released bool
	for _, call := range dns.setCalls {
		if call.Service == "Ethernet" && call.Kind == KindDHCPEmpty {
			released = true
		}
	}
	if !released {
		t.Fatalf("the active service was not released: %+v", dns.setCalls)
	}
}

func TestManager_RestoreKeepsTheUsersOwnDNSOnTheActiveService(t *testing.T) {
	// 用户在新网络上自己配了 DNS（8.8.8.8）：无条件清成 DHCP 就是把用户
	// 的配置静默丢掉，而且 marker 已清，找不回来。
	store := NewFileStore(t.TempDir())
	dns := &activeServiceDNS{
		fakeDNS: &fakeDNS{
			current: DNSState{Service: "Ethernet", Kind: KindManual, Servers: []string{"8.8.8.8"}},
			capture: DNSState{Service: "Wi-Fi", Kind: KindManual, Servers: []string{"1.1.1.1"}},
		},
		active: "Ethernet",
		activeState: DNSState{
			Service: "Ethernet", Kind: KindManual, Servers: []string{"8.8.8.8"},
		},
	}
	manager := NewManager(store, dns, &fakeLauncher{})
	if err := store.Save(RecoveryRecord{
		Original: DNSState{Service: "Wi-Fi", Kind: KindManual, Servers: []string{"1.1.1.1"}},
		Owner:    Owner{PID: 4242, Instance: "gone"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Recover(context.Background()); err != nil {
		t.Fatalf("Recover(): %v", err)
	}
	for _, call := range dns.setCalls {
		if call.Service == "Ethernet" {
			t.Fatalf("the user's own DNS was overwritten: %+v", call)
		}
	}
}
