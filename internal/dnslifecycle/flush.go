package dnslifecycle

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// 刷系统 DNS 缓存用的命令。
//
// 路径写死：不走 PATH，免得像 `killall` 那样被同名程序劫持。
const (
	flushCacheCommand     = "/usr/bin/dscacheutil"
	flushResponderCommand = "/usr/bin/killall"
	flushNetworkSetupCmd  = "/usr/sbin/networksetup"
)

// loopbackResolver 是接管时写进系统设置的地址。
const loopbackResolver = "127.0.0.1"

// SystemDNSCacheFlusher 刷新系统 DNS 缓存，并保证刷新动作没有破坏接管。
//
// 刷新要两件事：
//   - dscacheutil -flushcache：清缓存目录；
//   - killall -HUP mDNSResponder：让 mDNSResponder 丢掉已缓存的应答
//     （正缓存与否定应答都算）。
//
// **但 HUP 有副作用**：mDNSResponder 收到 HUP 会重读自己的配置，它可能
// 改用 /etc/resolv.conf 里的地址 —— 那里通常没有 127.0.0.1，因为
// networksetup 改的是网络偏好设置，不改 /etc/resolv.conf。结果是接管
// 被悄悄撤销：DNS 模式还显示「运行中」，规则却一条都不生效。
//
// 所以刷新前后都要看接管是否还在（系统 DNS 是否指着 127.0.0.1）：
//   - 刷新前不在 → 用户自己改了 DNS（或本来没人接管）：别碰他的设置，
//     只做 dscacheutil 刷新；
//   - 刷新前在 → HUP 之后复查；不在了就把接管写回去。调用方是 root，
//     写回去不用弹授权框。
//
// 调用方必须是 root（提权 proxy）：普通用户 killall mDNSResponder 会
// 失败。这个类型不自己提权，也就不会弹授权框。
type SystemDNSCacheFlusher struct {
	runner CommandRunner
}

// NewSystemDNSCacheFlusher 创建刷缓存器，用真实命令执行器。
func NewSystemDNSCacheFlusher() *SystemDNSCacheFlusher {
	return &SystemDNSCacheFlusher{runner: newSystemRunner()}
}

// NewSystemDNSCacheFlusherWithRunner 创建刷缓存器，指定命令执行器。
// 主要给测试用。
func NewSystemDNSCacheFlusherWithRunner(runner CommandRunner) *SystemDNSCacheFlusher {
	return &SystemDNSCacheFlusher{runner: runner}
}

// Flush 刷新系统 DNS 缓存，必要时把被刷新动作撤销的接管写回去。
func (f *SystemDNSCacheFlusher) Flush(ctx context.Context, service string) error {
	var errs []error
	run := func(name string, arguments ...string) error {
		if f.runner == nil {
			return fmt.Errorf("%s: no command runner on this platform", name)
		}
		output, err := f.runner.Run(ctx, name, arguments...)
		if err != nil {
			return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(output)))
		}
		return nil
	}

	if err := run(flushCacheCommand, "-flushcache"); err != nil {
		errs = append(errs, err)
	}
	if service == "" {
		// 不知道接管在哪个服务上：不敢动系统设置，只清缓存。
		return errors.Join(errs...)
	}

	before, err := f.readServiceServers(ctx, service)
	if err != nil {
		errs = append(errs, fmt.Errorf("read the DNS servers of %q before flushing: %w", service, err))
		return errors.Join(errs...)
	}
	if !containsServer(before, loopbackResolver) {
		// 接管不在（用户改了 DNS）：HUP 会重读配置，没必要冒这个险。
		return errors.Join(errs...)
	}

	if err := run(flushResponderCommand, "-HUP", "mDNSResponder"); err != nil {
		errs = append(errs, err)
		return errors.Join(errs...)
	}

	after, err := f.readServiceServers(ctx, service)
	if err != nil {
		errs = append(errs, fmt.Errorf("read the DNS servers of %q after flushing: %w", service, err))
		return errors.Join(errs...)
	}
	if containsServer(after, loopbackResolver) {
		return errors.Join(errs...)
	}

	// HUP 把接管撤销了：写回去。用户看到的症状是「DNS 模式还在跑，规则
	// 一条都不生效」，必须自己修好，不能留着。
	if err := run(flushNetworkSetupCmd, "-setdnsservers", service, loopbackResolver); err != nil {
		errs = append(errs, fmt.Errorf("the DNS cache flush undid the takeover and it could not be restored: %w", err))
		return errors.Join(errs...)
	}
	// 写完必须读回验证：networksetup 报成功不等于系统真换了 DNS（服务
	// 名不对、服务被删、设置被策略覆盖，都会是「命令成功、设置没变」）。
	// 验证不过就当没恢复成功 —— 这个错误必须看得见，否则界面会继续
	// 显示「运行中」，而规则一条都不生效。
	restored, err := f.readServiceServers(ctx, service)
	if err != nil {
		errs = append(errs, fmt.Errorf("the DNS cache flush undid the takeover; reading it back failed: %w", err))
		return errors.Join(errs...)
	}
	if !containsServer(restored, loopbackResolver) {
		errs = append(errs, fmt.Errorf(
			"the DNS cache flush undid the takeover and it could not be restored: %q is not using %s anymore",
			service, loopbackResolver,
		))
	}
	return errors.Join(errs...)
}

// readServiceServers 读一个网络服务当前的 DNS 服务器。
//
// 出现非地址的行时当成「没有服务器」：networksetup 在没有设置 DNS 时会
// 打一行**本地化**的提示（英文是 “There aren't any DNS Servers set”），
// 那不是地址。当成错误会让非英文系统上的刷缓存整个失败；当成服务器则
// 更糟（列表里会多出一个叫这句话的「地址」）。
func (f *SystemDNSCacheFlusher) readServiceServers(ctx context.Context, service string) ([]string, error) {
	if f.runner == nil {
		return nil, fmt.Errorf("no command runner on this platform")
	}
	output, err := f.runner.Run(ctx, flushNetworkSetupCmd, "-getdnsservers", service)
	if err != nil {
		return nil, fmt.Errorf("networksetup -getdnsservers %s: %w: %s", service, err, strings.TrimSpace(string(output)))
	}
	text := strings.TrimSpace(string(output))
	if text == "" {
		return nil, nil
	}
	var servers []string
	for _, line := range strings.Split(text, "\n") {
		server := strings.TrimSpace(line)
		if server == "" {
			continue
		}
		if _, parseErr := netip.ParseAddr(server); parseErr != nil {
			return nil, nil
		}
		servers = append(servers, server)
	}
	return servers, nil
}

// containsServer 判断列表里有没有这个地址。
func containsServer(servers []string, target string) bool {
	for _, server := range servers {
		if server == target {
			return true
		}
	}
	return false
}
