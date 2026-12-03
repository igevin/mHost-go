//go:build darwin

package dnslifecycle

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/igevin/mHost-go/internal/elevate"
)

// SetProxyContext 记下启动 proxy 时要传的上下文。
func (l *OSProxyLauncher) SetProxyContext(proxyContext ProxyContext) {
	l.proxyContext = proxyContext
}

func (l *OSProxyLauncher) Start(ctx context.Context) (ProxyProcess, error) {
	if err := validateProxyExecutable(l.proxyPath); err != nil {
		return nil, err
	}
	info, err := os.Stat(l.proxyPath)
	if err != nil {
		return nil, fmt.Errorf("stat DNS proxy: %w", err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		return nil, fmt.Errorf("DNS proxy %q is not an executable file", l.proxyPath)
	}
	for _, name := range []string{proxyReadyFile, proxyShutdownFile, proxyFlushFile} {
		if err := removeIfExists(l.path(name)); err != nil {
			return nil, fmt.Errorf("clear stale proxy %s: %w", name, err)
		}
	}
	script := administratorScript(proxyCommand(l.proxyPath, l.runtimeDir, l.proxyContext))
	// 授权框要留够时间让人输密码，所以给宽松的上限；调用方的 ctx 仍然
	// 优先。跟 networksetup 的写操作保持同一套策略。
	privilegedCtx, cancel := context.WithTimeout(ctx, privilegedTimeout)
	defer cancel()
	output, err := exec.CommandContext(privilegedCtx, "/usr/bin/osascript", "-e", script).CombinedOutput()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("authorize DNS proxy: %w", ctxErr)
		}
		// 用户取消与授权失败要分开报：前者系统 DNS 没被动过，可以直接重试。
		return nil, fmt.Errorf("authorize DNS proxy: %w", elevate.Classify(err, output))
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil || pid <= 0 {
		return nil, fmt.Errorf("parse DNS proxy pid %q", output)
	}
	if err := writePrivateFile(l.path(proxyPIDFile), []byte(strconv.Itoa(pid)+"\n")); err != nil {
		return nil, fmt.Errorf("save DNS proxy pid: %w", err)
	}
	process := &OSProxyProcess{pid: pid, launcher: l}
	if err := process.waitReady(ctx); err != nil {
		return nil, err
	}
	return process, nil
}

// OwnedByApp 判断 pid 是不是本应用的提权 proxy。
//
// PID 会被复用：owner 进程退了之后，PID 可能归了别的程序。只看“PID 还
// 活着”会把不相干的进程当成另一个实例，既接管不了也恢复不了。
func (l *OSProxyLauncher) OwnedByApp(pid int) bool {
	if pid <= 0 {
		return false
	}
	output, err := exec.Command("/bin/ps", "-p", strconv.Itoa(pid), "-o", "comm=").CombinedOutput()
	if err != nil {
		return false
	}
	return sameExecutable(string(output), l.proxyPath)
}

func (l *OSProxyLauncher) StopStale(ctx context.Context) error {
	data, err := os.ReadFile(l.path(proxyPIDFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read stale proxy pid: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return fmt.Errorf("invalid stale proxy pid %q", data)
	}
	if !processExists(pid) {
		l.cleanup()
		return nil
	}
	output, err := exec.CommandContext(ctx, "/bin/ps", "-p", strconv.Itoa(pid), "-o", "comm=").CombinedOutput()
	if err != nil {
		return fmt.Errorf("inspect stale proxy: %w: %s", err, output)
	}
	// 校验完整路径，不只是文件名：同名文件不能冒充本应用的 proxy。
	if !sameExecutable(string(output), l.proxyPath) {
		// pid 文件是陈旧垃圾（PID 被别的进程复用了）：清掉它，否则每次
		// 启动都会卡在这里，用户再也开不了 DNS 模式。
		l.cleanup()
		return fmt.Errorf("pid %d belongs to %q, not %q", pid, strings.TrimSpace(string(output)), l.proxyPath)
	}
	process := &OSProxyProcess{pid: pid, launcher: l}
	return process.Stop(ctx)
}

type OSProxyProcess struct {
	pid      int
	launcher *OSProxyLauncher
}

func (p *OSProxyProcess) waitReady(ctx context.Context) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		data, err := os.ReadFile(p.launcher.path(proxyReadyFile))
		if err == nil && strings.TrimSpace(string(data)) == strconv.Itoa(p.pid) {
			return nil
		}
		if !processExists(p.pid) {
			return fmt.Errorf("DNS proxy exited before readiness: %s", p.launcher.logTail())
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for DNS proxy readiness: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func (p *OSProxyProcess) Wait() error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		if !processExists(p.pid) {
			return nil
		}
	}
	return nil
}

func (p *OSProxyProcess) Stop(ctx context.Context) error {
	err := stopWithEscalation(
		ctx,
		p.pid,
		func() bool { return processExists(p.pid) },
		func() error {
			if err := writePrivateFile(p.launcher.path(proxyShutdownFile), []byte("stop\n")); err != nil {
				return fmt.Errorf("write proxy shutdown signal: %w", err)
			}
			return nil
		},
		func(signal string) error { return p.signal(ctx, signal) },
		5*time.Second,
	)
	if err != nil {
		return err
	}
	p.launcher.cleanup()
	return nil
}

// FlushSystemCache 让 root proxy 刷新 macOS 的系统 DNS 缓存。
//
// 应用只是写一个信号文件：真正的 dscacheutil / killall 由 proxy 以 root
// 执行，**不需要再弹授权框**。普通用户跑 killall -HUP mDNSResponder 会
// 失败，而系统缓存不清掉的话，规则改了用户也要等 TTL 到期才看得到。
func (p *OSProxyProcess) FlushSystemCache(context.Context) error {
	if err := writePrivateFile(p.launcher.path(proxyFlushFile), []byte("flush\n")); err != nil {
		return fmt.Errorf("write DNS cache flush signal: %w", err)
	}
	return nil
}

func (p *OSProxyProcess) signal(ctx context.Context, signal string) error {
	command := fmt.Sprintf("/bin/kill -%s %d", signal, p.pid)
	privilegedCtx, cancel := context.WithTimeout(ctx, privilegedTimeout)
	defer cancel()
	output, err := exec.CommandContext(privilegedCtx, "/usr/bin/osascript", "-e", administratorScript(command)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("authorize proxy signal: %w", elevate.Classify(err, output))
	}
	return nil
}

// logTail 读 proxy 日志的末尾，用来解释“它为什么没起来”。
func (l *OSProxyLauncher) logTail() string {
	data, err := os.ReadFile(l.path(proxyLogFile))
	if err != nil {
		return fmt.Sprintf("(no log at %s)", l.path(proxyLogFile))
	}
	const limit = 512
	text := strings.TrimSpace(string(data))
	if len(text) > limit {
		text = "..." + text[len(text)-limit:]
	}
	return text
}

func (l *OSProxyLauncher) cleanup() {
	for _, name := range []string{proxyReadyFile, proxyPIDFile, proxyShutdownFile, proxyFlushFile} {
		_ = os.Remove(l.path(name))
	}
}

func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
