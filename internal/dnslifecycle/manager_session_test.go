package dnslifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// managerWithOwner 给管理器装上实例标识与进程存活探测。
func managerWithOwner(manager *Manager, owner Owner, alive bool) *Manager {
	manager.owner = owner
	manager.processAlive = func(int) bool { return alive }
	return manager
}

// fakeDNS 的补充：可以模拟“系统设置没有真正生效”。
func (f *fakeDNS) ignoreSet(ignored bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ignoreSets = ignored
}

func TestManager_StartVerifiesLoopbackIsInEffect(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	dns.ignoreSet(true)

	err := manager.Start(context.Background())
	if err == nil {
		t.Fatal("expected the read-back verification to fail")
	}
	if !errors.Is(err, ErrVerifyFailed) {
		t.Fatalf("error = %v, want ErrVerifyFailed", err)
	}
	if manager.Running() {
		t.Fatal("manager should not be running after a failed verification")
	}
	pending, err := store.Pending()
	if err != nil || pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_StartRejectsAnotherLiveInstance(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	manager = managerWithOwner(manager, Owner{PID: 999, Instance: "mine"}, true)
	manager.inspector = &stubInspector{owned: map[int]bool{4242: true}}

	// 另一个实例留下的恢复记录，且它还活着。
	foreign := RecoveryRecord{Original: originalDNS, Owner: Owner{PID: 4242, Instance: "other"}}
	if err := store.Save(foreign); err != nil {
		t.Fatal(err)
	}

	err := manager.Start(context.Background())
	if !errors.Is(err, ErrAnotherInstanceRunning) {
		t.Fatalf("error = %v, want ErrAnotherInstanceRunning", err)
	}
	if len(dns.setCalls) != 0 {
		t.Fatalf("system DNS was changed: %+v", dns.setCalls)
	}
	pending, err := store.Pending()
	if err != nil || !pending {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
}

func TestManager_StartRecoversWhenOwnerProcessIsGone(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: loopbackDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	manager = managerWithOwner(manager, Owner{PID: 999, Instance: "mine"}, false)

	stale := RecoveryRecord{Original: originalDNS, Owner: Owner{PID: 4242, Instance: "other"}}
	if err := store.Save(stale); err != nil {
		t.Fatal(err)
	}

	if err := manager.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, loopbackDNS) {
		t.Fatalf("current DNS = %+v", got)
	}
}

func TestManager_StartReportsManualDNSChange(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)

	manual := DNSState{Service: "Wi-Fi", Kind: KindManual, Servers: []string{"9.9.9.9"}}
	if err := store.SaveBaseline(manual); err != nil {
		t.Fatal(err)
	}

	err := manager.Start(context.Background())
	if !errors.Is(err, ErrDNSChangedManually) {
		t.Fatalf("error = %v, want ErrDNSChangedManually", err)
	}
	if len(dns.setCalls) != 0 {
		t.Fatalf("system DNS was overwritten: %+v", dns.setCalls)
	}
}

func TestManager_StartForceOverridesManualChange(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)

	manual := DNSState{Service: "Wi-Fi", Kind: KindManual, Servers: []string{"9.9.9.9"}}
	if err := store.SaveBaseline(manual); err != nil {
		t.Fatal(err)
	}

	if err := manager.StartForce(context.Background()); err != nil {
		t.Fatalf("StartForce(): %v", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, loopbackDNS) {
		t.Fatalf("current DNS = %+v", got)
	}
}

func TestManager_StopRecordsBaseline(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)

	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}

	baseline, ok, err := store.LoadBaseline()
	if err != nil || !ok {
		t.Fatalf("baseline = %+v, ok = %v, err = %v", baseline, ok, err)
	}
	if !reflect.DeepEqual(baseline, originalDNS) {
		t.Fatalf("baseline = %+v, want %+v", baseline, originalDNS)
	}
}

func TestFileStore_BaselineIsPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runtime")
	store := NewFileStore(dir)
	if _, ok, err := store.LoadBaseline(); err != nil || ok {
		t.Fatalf("baseline should not exist yet: ok = %v, err = %v", ok, err)
	}
	if err := store.SaveBaseline(originalDNS); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "last-known-dns.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("baseline mode = %o, want 600", got)
	}
}

func TestManager_RecoverRefusesToStealAnotherLiveInstance(t *testing.T) {
	dns := &fakeDNS{current: loopbackDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	manager = managerWithOwner(manager, Owner{PID: 999, Instance: "mine"}, true)
	manager.inspector = &stubInspector{owned: map[int]bool{4242: true}}

	foreign := RecoveryRecord{Original: originalDNS, Owner: Owner{PID: 4242, Instance: "other"}}
	if err := store.Save(foreign); err != nil {
		t.Fatal(err)
	}

	err := manager.Recover(context.Background())
	if !errors.Is(err, ErrAnotherInstanceRunning) {
		t.Fatalf("error = %v, want ErrAnotherInstanceRunning", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, loopbackDNS) {
		t.Fatalf("system DNS was restored while another instance is serving: %+v", got)
	}
}

// stubInspector 模拟“判断某个 PID 是不是本应用的进程”。
type stubInspector struct {
	owned map[int]bool
}

func (s *stubInspector) OwnedByApp(pid int) bool {
	return s.owned[pid]
}

func TestManager_StartIgnoresReusedPID(t *testing.T) {
	// owner 进程早就退了，PID 被别的程序复用：不能把它当成“另一个实例”，
	// 否则既接管不了也恢复不了。
	dns := &fakeDNS{capture: originalDNS, current: loopbackDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	manager = managerWithOwner(manager, Owner{PID: 999, Instance: "mine"}, true)
	manager.inspector = &stubInspector{owned: map[int]bool{4242: false}}

	stale := RecoveryRecord{Original: originalDNS, Owner: Owner{PID: 4242, Instance: "other"}}
	if err := store.Save(stale); err != nil {
		t.Fatal(err)
	}

	if err := manager.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, loopbackDNS) {
		t.Fatalf("current DNS = %+v", got)
	}
}

func TestManager_StartIgnoresDNSChangeOnAnotherNetwork(t *testing.T) {
	// 从 Wi-Fi 换到以太网：服务名变了，但不是用户手动改了 DNS，不该拦。
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)

	baseline := DNSState{Service: "Wi-Fi", Kind: KindManual, Servers: []string{"1.1.1.1"}}
	if err := store.SaveBaseline(baseline); err != nil {
		t.Fatal(err)
	}
	ethernet := DNSState{Service: "Ethernet", Kind: KindManual, Servers: []string{"1.1.1.1"}}
	dns.capture = ethernet

	if err := manager.Start(context.Background()); err != nil {
		t.Fatalf("Start(): %v", err)
	}
	expected := DNSState{Service: "Ethernet", Kind: KindManual, Servers: []string{"127.0.0.1"}}
	if got := dns.snapshot(); !reflect.DeepEqual(got, expected) {
		t.Fatalf("current DNS = %+v", got)
	}
}

func TestManager_RecoverForceRestoresDespiteAnotherInstance(t *testing.T) {
	dns := &fakeDNS{current: loopbackDNS}
	launcher := &fakeLauncher{}
	manager, store := newTestManager(t, dns, launcher)
	manager = managerWithOwner(manager, Owner{PID: 999, Instance: "mine"}, true)
	manager.inspector = &stubInspector{owned: map[int]bool{4242: true}}

	foreign := RecoveryRecord{Original: originalDNS, Owner: Owner{PID: 4242, Instance: "other"}}
	if err := store.Save(foreign); err != nil {
		t.Fatal(err)
	}

	if err := manager.RecoverForce(context.Background()); err != nil {
		t.Fatalf("RecoverForce(): %v", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, originalDNS) {
		t.Fatalf("system DNS was not restored: %+v", got)
	}
}

func TestFileStore_LoadsLegacyRecoveryRecord(t *testing.T) {
	// 旧版本写的是裸的 DNSState：读不出来就会把恢复记录卡住，系统 DNS
	// 一直指着 127.0.0.1。
	dir := t.TempDir()
	legacy := `{
  "service": "Wi-Fi",
  "kind": "manual",
  "servers": ["1.1.1.1", "8.8.8.8"]
}`
	if err := os.WriteFile(filepath.Join(dir, "original-dns.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "recovery_pending"), []byte("DNS recovery required\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	store := NewFileStore(dir)
	record, err := store.Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	expected := DNSState{Service: "Wi-Fi", Kind: KindManual, Servers: []string{"1.1.1.1", "8.8.8.8"}}
	if !reflect.DeepEqual(record.Original, expected) {
		t.Fatalf("original = %+v, want %+v", record.Original, expected)
	}
}
