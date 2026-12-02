//go:build darwin

package dnsguardian

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
)

// networksetupPath 是 networksetup 的绝对路径。
//
// 系统命令用绝对路径：不依赖调用方的 PATH，也不受同名程序干扰。
const networksetupPath = "/usr/sbin/networksetup"

// systemDNS 是直接用 networksetup 读写系统 DNS 的实现。
//
// proxy 以 root 运行，networksetup 不需要再弹授权框，也不需要 osascript
// 包装。
type systemDNSImpl struct {
	timeout time.Duration
}

// Current 读回当前系统 DNS。
func (s systemDNSImpl) Current(ctx context.Context, service string) (dnslifecycle.DNSState, error) {
	output, err := s.run(ctx, "-getdnsservers", service)
	if err != nil {
		return dnslifecycle.DNSState{}, err
	}
	text := strings.TrimSpace(output)
	if text == "" || strings.Contains(text, "There aren't any DNS Servers set") {
		return dnslifecycle.DNSState{Service: service, Kind: dnslifecycle.KindDHCPEmpty}, nil
	}
	var servers []string
	for _, line := range strings.Split(text, "\n") {
		server := strings.TrimSpace(line)
		if server == "" {
			continue
		}
		if _, err := netip.ParseAddr(server); err != nil {
			return dnslifecycle.DNSState{}, fmt.Errorf("invalid DNS server %q from networksetup: %w", server, err)
		}
		servers = append(servers, server)
	}
	return dnslifecycle.DNSState{Service: service, Kind: dnslifecycle.KindManual, Servers: servers}, nil
}

// Restore 把系统 DNS 写回指定状态。
func (s systemDNSImpl) Restore(ctx context.Context, state dnslifecycle.DNSState) error {
	if err := dnslifecycle.ValidateDNSState(state); err != nil {
		return fmt.Errorf("refuse to write an invalid DNS state: %w", err)
	}
	arguments := []string{"-setdnsservers", state.Service}
	switch state.Kind {
	case dnslifecycle.KindDHCPEmpty:
		arguments = append(arguments, "Empty")
	case dnslifecycle.KindManual:
		if len(state.Servers) == 0 {
			return errors.New("manual DNS state requires at least one server")
		}
		arguments = append(arguments, state.Servers...)
	default:
		return fmt.Errorf("unknown DNS recovery kind %q", state.Kind)
	}
	_, err := s.run(ctx, arguments...)
	return err
}

// run 调用 networksetup。
func (s systemDNSImpl) run(ctx context.Context, arguments ...string) (string, error) {
	timeout := s.timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	output, err := exec.CommandContext(runCtx, networksetupPath, arguments...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("networksetup %s: %w: %s", arguments[0], err, strings.TrimSpace(string(output)))
	}
	return string(output), nil
}

// systemDNS 返回当前平台的系统 DNS 实现。
func systemDNS() systemDNSImpl {
	return systemDNSImpl{}
}

// processAlive 判断主人进程是否还活着。
//
// ownerPath 是主人的可执行路径：PID 会被复用，只看“PID 还活着”会把别的
// 程序当成主人，proxy 就会一直等着不恢复系统 DNS。
func processAlive(ownerPath string) func(int) bool {
	return func(pid int) bool {
		if pid <= 0 {
			return false
		}
		err := syscall.Kill(pid, 0)
		if err != nil && !errors.Is(err, syscall.EPERM) {
			return false
		}
		if ownerPath == "" {
			return true
		}
		output, err := exec.Command("/bin/ps", "-p", strconv.Itoa(pid), "-o", "comm=").CombinedOutput()
		if err != nil {
			// 查不到路径不等于主人死了：判成“还活着”继续等。把主人误判成
			// 已死是破坏性的 —— 系统 DNS 会被改回去，规则静默失效，界面
			// 还显示运行中。
			return true
		}
		// PID 确实还活着，但已经不是那个应用了：PID 被复用，当作主人没了。
		return dnslifecycle.SameExecutable(string(output), ownerPath)
	}
}
