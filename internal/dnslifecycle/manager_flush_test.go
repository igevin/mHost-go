package dnslifecycle

import (
	"context"
	"testing"
)

// flushFakeProcess 支持刷新系统缓存的测试进程。
type flushFakeProcess struct {
	*fakeProcess
	flushes int
}

func (p *flushFakeProcess) FlushSystemCache(context.Context) error {
	p.flushes++
	return nil
}

func TestManagerFlushSystemCacheDelegatesToTheProxy(t *testing.T) {
	// 规则变了要刷系统缓存：mDNSResponder 按 TTL 留着旧应答（含否定
	// 应答），系统不来问，应用规则再新也没用。刷新委托给 root proxy，
	// 这样不用弹授权框。
	process := &flushFakeProcess{fakeProcess: newFakeProcess()}
	manager := NewManager(NewFileStore(t.TempDir()), &fakeDNS{}, &fakeLauncher{})
	manager.process = process
	if err := manager.FlushSystemCache(context.Background()); err != nil {
		t.Fatalf("FlushSystemCache(): %v", err)
	}
	if process.flushes != 1 {
		t.Fatalf("flushes = %d, want 1", process.flushes)
	}
}

func TestManagerFlushSystemCacheIsSafeWithoutAProxy(t *testing.T) {
	manager := NewManager(NewFileStore(t.TempDir()), &fakeDNS{}, &fakeLauncher{})
	if err := manager.FlushSystemCache(context.Background()); err != nil {
		t.Fatalf("FlushSystemCache() without a proxy: %v", err)
	}
	// 测试替身不支持刷新时也不能炸。
	manager.process = newFakeProcess()
	if err := manager.FlushSystemCache(context.Background()); err != nil {
		t.Fatalf("FlushSystemCache() with an incapable proxy: %v", err)
	}
}
