package dnsguardian

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
)

func loopbackState() dnslifecycle.DNSState {
	return dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"127.0.0.1"}}
}

func originalState() dnslifecycle.DNSState {
	return dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1", "8.8.8.8"}}
}

// fakeSystem 是一份可编程的系统 DNS。
type fakeSystem struct {
	current  dnslifecycle.DNSState
	restored *dnslifecycle.DNSState
	failWith error
}

func (f *fakeSystem) currentState(context.Context, string) (dnslifecycle.DNSState, error) {
	if f.failWith != nil {
		return dnslifecycle.DNSState{}, f.failWith
	}
	return f.current, nil
}

func (f *fakeSystem) restore(_ context.Context, state dnslifecycle.DNSState) error {
	if f.failWith != nil {
		return f.failWith
	}
	f.restored = &state
	f.current = state
	return nil
}

func TestGuardian_RestoresDNSWhenOwnerDies(t *testing.T) {
	// 应用被 kill -9：proxy 要把系统 DNS 恢复回去，然后自己退出。
	system := &fakeSystem{current: loopbackState()}
	alive := false
	guardian := &Guardian{
		OwnerPID: 4242,
		Original: originalState(),
		Alive:    func(int) bool { return alive },
		Current:  system.currentState,
		Restore:  system.restore,
		Interval: time.Millisecond,
	}
	if err := guardian.Run(context.Background()); err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if system.restored == nil {
		t.Fatal("system DNS was not restored")
	}
	if got := system.restored.Servers; len(got) != 2 || got[0] != "1.1.1.1" {
		t.Fatalf("restored = %+v", system.restored)
	}
}

func TestGuardian_SkipsRestoreWhenDNSIsNotLoopback(t *testing.T) {
	// 已经不是 127.0.0.1 了：说明有别的东西接管，或者用户自己改过。
	// 这时不要去动它。
	system := &fakeSystem{current: originalState()}
	guardian := &Guardian{
		OwnerPID: 4242,
		Original: originalState(),
		Alive:    func(int) bool { return false },
		Current:  system.currentState,
		Restore:  system.restore,
		Interval: time.Millisecond,
	}
	if err := guardian.Run(context.Background()); err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if system.restored != nil {
		t.Fatalf("system DNS was overwritten: %+v", system.restored)
	}
}

func TestGuardian_KeepsWaitingWhileOwnerIsAlive(t *testing.T) {
	system := &fakeSystem{current: loopbackState()}
	alive := true
	guardian := &Guardian{
		OwnerPID: 4242,
		Original: originalState(),
		Alive:    func(int) bool { return alive },
		Current:  system.currentState,
		Restore:  system.restore,
		Interval: time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := guardian.Run(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the context deadline", err)
	}
	if system.restored != nil {
		t.Fatal("system DNS was restored while the owner was still alive")
	}
}

func TestGuardian_ReportsRestoreFailure(t *testing.T) {
	// 恢复失败要报出来：系统 DNS 可能还指着 127.0.0.1，用户需要知道。
	system := &fakeSystem{current: loopbackState(), failWith: errors.New("networksetup failed")}
	var reported error
	guardian := &Guardian{
		OwnerPID: 4242,
		Original: originalState(),
		Alive:    func(int) bool { return false },
		Current:  system.currentState,
		Restore:  system.restore,
		Interval: time.Millisecond,
		OnError:  func(err error) { reported = err },
	}
	if err := guardian.Run(context.Background()); err == nil {
		t.Fatal("expected the restore failure to be returned")
	}
	if reported == nil {
		t.Fatal("the restore failure was not reported")
	}
}

func TestGuardian_RequiresOwnerPID(t *testing.T) {
	guardian := &Guardian{
		Alive:   func(int) bool { return false },
		Current: func(context.Context, string) (dnslifecycle.DNSState, error) { return dnslifecycle.DNSState{}, nil },
		Restore: func(context.Context, dnslifecycle.DNSState) error { return nil },
	}
	if err := guardian.Run(context.Background()); err == nil {
		t.Fatal("expected an error for a missing owner pid")
	}
}

func TestGuardian_RequiresConfiguration(t *testing.T) {
	guardian := &Guardian{OwnerPID: 1}
	if err := guardian.Run(context.Background()); err == nil {
		t.Fatal("expected an error for an incomplete configuration")
	}
}

func TestGuardian_SkipsRestoreWhenAnotherSessionTookOver(t *testing.T) {
	// 新会话已经接管（恢复记录的主人换了）：旧 proxy 不能再去覆盖系统
	// DNS，否则新会话的规则会静默失效。
	directory := t.TempDir()
	recordPath := filepath.Join(directory, "original-dns.json")
	writeRecord(t, recordPath, dnslifecycle.RecoveryRecord{
		Original: originalState(),
		Owner:    dnslifecycle.Owner{PID: 5555, Instance: "new-session"},
	})
	system := &fakeSystem{current: loopbackState()}
	guardian := &Guardian{
		OwnerPID:     4242,
		Original:     originalState(),
		RecoveryFile: recordPath,
		Alive:        func(int) bool { return false },
		Current:      system.currentState,
		Restore:      system.restore,
		Interval:     time.Millisecond,
	}
	if err := guardian.Run(context.Background()); err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if system.restored != nil {
		t.Fatalf("system DNS was overwritten: %+v", system.restored)
	}
}

func TestGuardian_SkipsRestoreWhenRecordIsGone(t *testing.T) {
	// 记录已经被清掉：说明这一轮会话已经收尾（应用自己恢复过了）。
	recordPath := filepath.Join(t.TempDir(), "original-dns.json")
	system := &fakeSystem{current: loopbackState()}
	guardian := &Guardian{
		OwnerPID:     4242,
		Original:     originalState(),
		RecoveryFile: recordPath,
		Alive:        func(int) bool { return false },
		Current:      system.currentState,
		Restore:      system.restore,
		Interval:     time.Millisecond,
	}
	if err := guardian.Run(context.Background()); err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if system.restored != nil {
		t.Fatalf("system DNS was overwritten: %+v", system.restored)
	}
}

func TestGuardian_RestoresWhenRecordStillBelongsToOwner(t *testing.T) {
	recordPath := filepath.Join(t.TempDir(), "original-dns.json")
	writeRecord(t, recordPath, dnslifecycle.RecoveryRecord{
		Original: originalState(),
		Owner:    dnslifecycle.Owner{PID: 4242, Instance: "mine"},
	})
	system := &fakeSystem{current: loopbackState()}
	guardian := &Guardian{
		OwnerPID:     4242,
		Original:     originalState(),
		RecoveryFile: recordPath,
		Alive:        func(int) bool { return false },
		Current:      system.currentState,
		Restore:      system.restore,
		Interval:     time.Millisecond,
	}
	if err := guardian.Run(context.Background()); err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if system.restored == nil {
		t.Fatal("system DNS was not restored")
	}
}

// writeRecord 写一份恢复记录。
func writeRecord(t *testing.T, path string, record dnslifecycle.RecoveryRecord) {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGuardian_ClearsRecordAfterSuccessfulRestore(t *testing.T) {
	// 恢复成功后要清掉记录：留着的话，下次启动会再弹一次管理员密码框去
	// 重复恢复同一份 DNS。
	recordPath := filepath.Join(t.TempDir(), "original-dns.json")
	writeRecord(t, recordPath, dnslifecycle.RecoveryRecord{
		Original: originalState(),
		Owner:    dnslifecycle.Owner{PID: 4242, Instance: "mine"},
	})
	system := &fakeSystem{current: loopbackState()}
	var cleared atomic.Bool
	guardian := &Guardian{
		OwnerPID:      4242,
		OwnerInstance: "mine",
		Original:      originalState(),
		RecoveryFile:  recordPath,
		Alive:         func(int) bool { return false },
		Current:       system.currentState,
		Restore:       system.restore,
		Clear:         func() { cleared.Store(true) },
		Interval:      time.Millisecond,
	}
	if err := guardian.Run(context.Background()); err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if !cleared.Load() {
		t.Fatal("the recovery record was not cleared")
	}
}

func TestGuardian_ReportsFailedVerification(t *testing.T) {
	// 写回之后必须读回验证：命令报成功不等于系统真换了 DNS。验证不过
	// 就不能当成功 —— proxy 随即退出，系统 DNS 还指着 127.0.0.1。
	recordPath := filepath.Join(t.TempDir(), "original-dns.json")
	writeRecord(t, recordPath, dnslifecycle.RecoveryRecord{
		Original: originalState(),
		Owner:    dnslifecycle.Owner{PID: 4242, Instance: "mine"},
	})
	system := &fakeSystem{current: loopbackState()}
	guardian := &Guardian{
		OwnerPID:      4242,
		OwnerInstance: "mine",
		Original:      originalState(),
		RecoveryFile:  recordPath,
		Alive:         func(int) bool { return false },
		Current:       system.currentState,
		// 写回“成功”但系统没变：读回验证要能发现。
		Restore:  func(context.Context, dnslifecycle.DNSState) error { return nil },
		Interval: time.Millisecond,
	}
	err := guardian.Run(context.Background())
	if err == nil {
		t.Fatal("expected the verification failure to be reported")
	}
}

func TestGuardian_SkipsRestoreWhenAnotherInstanceOnSamePID(t *testing.T) {
	// 同一个 PID 上换成了另一个实例（新会话接管了）：旧 proxy 不能覆盖
	// 新会话的 127.0.0.1。
	recordPath := filepath.Join(t.TempDir(), "original-dns.json")
	writeRecord(t, recordPath, dnslifecycle.RecoveryRecord{
		Original: originalState(),
		Owner:    dnslifecycle.Owner{PID: 4242, Instance: "new-instance"},
	})
	system := &fakeSystem{current: loopbackState()}
	guardian := &Guardian{
		OwnerPID:      4242,
		OwnerInstance: "old-instance",
		Original:      originalState(),
		RecoveryFile:  recordPath,
		Alive:         func(int) bool { return false },
		Current:       system.currentState,
		Restore:       system.restore,
		Interval:      time.Millisecond,
	}
	if err := guardian.Run(context.Background()); err != nil {
		t.Fatalf("Run(): %v", err)
	}
	if system.restored != nil {
		t.Fatalf("system DNS was overwritten: %+v", system.restored)
	}
}

func TestNewFromFileRejectsUnknownNetworkService(t *testing.T) {
	// 记录文件可能被篡改：不能把 DNS 写到白名单之外的网络服务。
	recordPath := filepath.Join(t.TempDir(), "original-dns.json")
	writeRecord(t, recordPath, dnslifecycle.RecoveryRecord{
		Original: dnslifecycle.DNSState{Service: "Some VPN", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}},
		Owner:    dnslifecycle.Owner{PID: 4242, Instance: "mine"},
	})
	if _, err := NewFromFile(context.Background(), 4242, "mine", "", recordPath); err == nil {
		t.Fatal("expected an unknown network service to be rejected")
	}
}

func TestNewFromFileRejectsMissingRecord(t *testing.T) {
	if _, err := NewFromFile(context.Background(), 4242, "mine", "", ""); err == nil {
		t.Fatal("expected a missing recovery record to be rejected")
	}
}

func TestNewFromFileRejectsInvalidDNSServer(t *testing.T) {
	// 记录被损坏：非法地址不能写进系统设置（否则恢复直接失败，系统 DNS
	// 就卡在 127.0.0.1）。
	recordPath := filepath.Join(t.TempDir(), "original-dns.json")
	writeRecord(t, recordPath, dnslifecycle.RecoveryRecord{
		Original: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"not-an-ip"}},
		Owner:    dnslifecycle.Owner{PID: 4242, Instance: "mine"},
	})
	if _, err := NewFromFile(context.Background(), 4242, "mine", "", recordPath); err == nil {
		t.Fatal("expected an invalid DNS server to be rejected")
	}
}
