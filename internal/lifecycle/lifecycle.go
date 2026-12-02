// Package lifecycle 提供统一的退出与异常清理流程。
//
// 应用有多个退出入口：托盘 Quit、Cmd-Q、SIGINT、SIGTERM、系统登出，
// 每一处都可能带着系统层面的副作用（比如系统 DNS 被切到了 127.0.0.1）。
// 清理必须满足三件事：
//
//   - 同一套流程：所有入口都走 Coordinator，不各写一份；
//   - 幂等：多个入口同时触发也只执行一次，不重复恢复系统 DNS；
//   - 不递归：清理过程中不能再触发一次退出。
package lifecycle

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Step 是一步清理。
type Step struct {
	// Name 是步骤名，出错时用来定位是哪一步坏了。
	Name string
	// Run 执行清理。返回的错误会被收集起来，不影响后面的步骤。
	Run func(context.Context) error
}

// Coordinator 收集清理步骤，保证整条流程只跑一次。
type Coordinator struct {
	mu    sync.Mutex
	steps []Step

	once sync.Once
	err  error
	done atomic.Bool
}

// Add 追加一步清理。
//
// 清理已经跑过之后追加的步骤不会被执行。
func (c *Coordinator) Add(step Step) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.steps = append(c.steps, step)
}

// Cleanup 执行所有清理步骤。
//
// 整条流程只跑一次：重复调用（包括并发调用）返回第一次的结果，不会重复
// 恢复系统 DNS。某一步失败不挡住后面的步骤，所有错误汇总返回。
func (c *Coordinator) Cleanup(ctx context.Context) error {
	c.once.Do(func() {
		defer c.done.Store(true)
		c.mu.Lock()
		steps := append([]Step(nil), c.steps...)
		c.mu.Unlock()
		c.err = runSteps(ctx, steps)
	})
	return c.err
}

// Cleaned 报告清理是否已经跑过。
func (c *Coordinator) Cleaned() bool {
	return c.done.Load()
}

// runSteps 按顺序执行清理步骤，汇总错误。
func runSteps(ctx context.Context, steps []Step) error {
	var errs []error
	for _, step := range steps {
		if step.Run == nil {
			continue
		}
		if err := step.Run(ctx); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", step.Name, err))
		}
	}
	return joinErrors(errs)
}

// joinErrors 合并错误，保留 errors.Is 的链路。
func joinErrors(errs []error) error {
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	default:
		joined := errs[0]
		for _, err := range errs[1:] {
			joined = fmt.Errorf("%w; %w", joined, err)
		}
		return joined
	}
}

// WatchSignals 监听信号，收到后先执行清理，再调用 onSignal。
//
// 返回一个停止函数，重复调用是安全的。onSignal 里触发退出，不要在清理
// 过程中再递归调用退出。
func WatchSignals(
	ctx context.Context,
	coordinator *Coordinator,
	onSignal func(),
	signals ...os.Signal,
) func() {
	if len(signals) == 0 {
		signals = []os.Signal{os.Interrupt, syscall.SIGTERM}
	}
	channel := make(chan os.Signal, 1)
	signal.Notify(channel, signals...)
	done := make(chan struct{})
	var stopOnce sync.Once
	go func() {
		select {
		case <-ctx.Done():
		case <-done:
		case <-channel:
			// 清理不能被信号本身取消：用一个新的、带上限的 ctx。
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), CleanupTimeout)
			defer cancel()
			_ = coordinator.Cleanup(cleanupCtx)
			if onSignal != nil {
				onSignal()
			}
		}
	}()
	return func() {
		stopOnce.Do(func() {
			signal.Stop(channel)
			close(done)
		})
	}
}

// CleanupTimeout 是信号路径上清理步骤的时间上限。
//
// 清理包含提权操作（恢复系统 DNS），但用户此时已经在等退出了，不能一直
// 挂着。
const CleanupTimeout = 30 * time.Second
