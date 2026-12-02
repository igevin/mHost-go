package lifecycle

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestCoordinator_CleanupRunsStepsInOrder(t *testing.T) {
	coordinator := &Coordinator{}
	var order []string
	coordinator.Add(Step{Name: "stop proxy", Run: func(context.Context) error {
		order = append(order, "stop proxy")
		return nil
	}})
	coordinator.Add(Step{Name: "restore dns", Run: func(context.Context) error {
		order = append(order, "restore dns")
		return nil
	}})

	if err := coordinator.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup(): %v", err)
	}
	if len(order) != 2 || order[0] != "stop proxy" || order[1] != "restore dns" {
		t.Fatalf("step order = %v", order)
	}
}

func TestCoordinator_CleanupIsIdempotent(t *testing.T) {
	// 多个退出入口（Tray Quit、Cmd-Q、信号）都会调清理：只能跑一次，
	// 重复调用返回第一次的结果。
	coordinator := &Coordinator{}
	var calls atomic.Int32
	coordinator.Add(Step{Name: "restore dns", Run: func(context.Context) error {
		calls.Add(1)
		return errors.New("boom")
	}})

	first := coordinator.Cleanup(context.Background())
	second := coordinator.Cleanup(context.Background())
	if first == nil || second == nil {
		t.Fatalf("errors = %v, %v, want the cleanup error", first, second)
	}
	if !errors.Is(second, first) {
		t.Fatalf("second error = %v, want the first one", second)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("step ran %d times, want 1", got)
	}
	if !coordinator.Cleaned() {
		t.Fatal("coordinator should report the cleanup as done")
	}
}

func TestCoordinator_CleanupContinuesAfterFailure(t *testing.T) {
	// 一步失败不能挡住后面的步骤：停 proxy 失败也要继续恢复系统 DNS。
	coordinator := &Coordinator{}
	var ran []string
	coordinator.Add(Step{Name: "stop proxy", Run: func(context.Context) error {
		ran = append(ran, "stop proxy")
		return errors.New("stop failed")
	}})
	coordinator.Add(Step{Name: "restore dns", Run: func(context.Context) error {
		ran = append(ran, "restore dns")
		return nil
	}})

	err := coordinator.Cleanup(context.Background())
	if err == nil {
		t.Fatal("expected the cleanup error")
	}
	if len(ran) != 2 || ran[1] != "restore dns" {
		t.Fatalf("steps = %v, want the restore step to run anyway", ran)
	}
}

func TestCoordinator_CleanupConcurrentCallersRunStepsOnce(t *testing.T) {
	coordinator := &Coordinator{}
	var calls atomic.Int32
	coordinator.Add(Step{Name: "restore dns", Run: func(context.Context) error {
		calls.Add(1)
		time.Sleep(10 * time.Millisecond)
		return nil
	}})

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := coordinator.Cleanup(context.Background()); err != nil {
				t.Errorf("Cleanup(): %v", err)
			}
		}()
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("step ran %d times, want 1", got)
	}
}

func TestWatchSignals_CleansUpBeforeReporting(t *testing.T) {
	coordinator := &Coordinator{}
	var cleaned atomic.Bool
	coordinator.Add(Step{Name: "restore dns", Run: func(context.Context) error {
		cleaned.Store(true)
		return nil
	}})

	signalled := make(chan struct{})
	stop := WatchSignals(context.Background(), coordinator, func() {
		close(signalled)
	}, syscall.SIGUSR1)
	defer stop()

	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatalf("send signal: %v", err)
	}
	select {
	case <-signalled:
	case <-time.After(3 * time.Second):
		t.Fatal("signal was not handled")
	}
	if !cleaned.Load() {
		t.Fatal("cleanup did not run before the signal was reported")
	}
}

func TestWatchSignals_StopUnregisters(t *testing.T) {
	coordinator := &Coordinator{}
	signalled := make(chan struct{})
	stop := WatchSignals(context.Background(), coordinator, func() {
		close(signalled)
	}, syscall.SIGUSR1)
	stop()
	stop() // 重复调用不能 panic

	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatalf("send signal: %v", err)
	}
	select {
	case <-signalled:
		t.Fatal("signal was still handled after stop")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestCoordinator_CleanupHonoursContext(t *testing.T) {
	coordinator := &Coordinator{}
	coordinator.Add(Step{Name: "restore dns", Run: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := coordinator.Cleanup(ctx); err == nil {
		t.Fatal("expected the cleanup to honour the context deadline")
	}
}

func TestCoordinator_CleanupWithoutSteps(t *testing.T) {
	coordinator := &Coordinator{}
	if err := coordinator.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup(): %v", err)
	}
}

func TestCoordinator_AddAfterCleanupIsIgnored(t *testing.T) {
	// 清理跑完后再追加步骤没有意义，也不能让它再跑一次。
	coordinator := &Coordinator{}
	if err := coordinator.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	coordinator.Add(Step{Name: "late", Run: func(context.Context) error {
		calls.Add(1)
		return nil
	}})
	if err := coordinator.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("late step ran %d times, want 0", got)
	}
}

func TestCoordinator_CleanupReportsStepName(t *testing.T) {
	coordinator := &Coordinator{}
	coordinator.Add(Step{Name: "restore dns", Run: func(context.Context) error {
		return errors.New("networksetup failed")
	}})
	err := coordinator.Cleanup(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "restore dns") {
		t.Fatalf("error = %v, want it to name the failing step", err)
	}
}
