package dnslifecycle

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"sync"
)

// UpstreamSource 把系统 DNS 当成本机 DNS server 的上游。
//
// 接管之后系统 DNS 指向 127.0.0.1，这时读到的就是自己，不能再当上游
// （自己问自己，查询永远转不出去）。所以接管前先把原始 DNS 记下来，
// 之后读不到可用的上游时就用它兜底。
//
// 网络变化（切 Wi-Fi、DHCP 续租）时，实时读到的服务器会变；只要还能读到
// 非 loopback 的地址，就用新的。
type UpstreamSource struct {
	setup *NetworkSetup

	mu       sync.Mutex
	fallback []string
	dhcp     bool
}

// NewUpstreamSource 创建上游来源，使用系统 networksetup。
func NewUpstreamSource() *UpstreamSource {
	return &UpstreamSource{setup: NewNetworkSetup()}
}

// NewUpstreamSourceWithRunner 创建上游来源，指定命令执行器。主要给测试用。
func NewUpstreamSourceWithRunner(runner CommandRunner) *UpstreamSource {
	return &UpstreamSource{setup: NewNetworkSetupWithRunner(runner)}
}

// SetFallback 记下接管前的原始 DNS，作为读不到上游时的兜底。
//
// dhcp 表示接管前没有手动 DNS（DNS 由 DHCP 下发）：这种时候上游要跟着
// 当前网络走，用 ipconfig 读 DHCP 下发的地址；手动 DNS 则跟着系统设置走，
// 切网络也不变。
func (s *UpstreamSource) SetFallback(servers []string, dhcp bool) {
	copied := append([]string(nil), servers...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fallback = copied
	s.dhcp = dhcp
}

// Servers 返回当前可用的上游服务器。
//
// 接管之后系统 DNS 指向 127.0.0.1，读到的上游是自己，所以这里分两种
// 情况：
//
//   - 接管前是手动 DNS：手动设置跟着系统设置走，切网络也不变，直接用；
//   - 接管前是 DHCP：用 ipconfig 读当前网络 DHCP 下发的地址，切网络、
//     DHCP 续租都能跟上；读不到时退回接管前记下的地址。
func (s *UpstreamSource) Servers(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	dhcp := s.dhcp
	fallback := append([]string(nil), s.fallback...)
	s.mu.Unlock()

	// 实时读到的非 loopback 地址优先：用户在接管期间改了系统设置，
	// 要跟着用户走。
	live, err := s.setup.Servers(ctx)
	if err == nil {
		if usable := usableServers(live); len(usable) > 0 {
			return usable, nil
		}
	}
	if dhcp {
		// 接管前是 DHCP：上游跟着当前网络走，切 Wi-Fi、DHCP 续租都能
		// 拿到新的地址。
		servers, dhcpErr := s.setup.DHCPServers(ctx)
		if dhcpErr == nil && len(servers) > 0 {
			return servers, nil
		}
	}
	return fallback, nil
}

// usableServers 剔掉不能当上游的地址：loopback 与 unspecified。
func usableServers(servers []string) []string {
	usable := make([]string, 0, len(servers))
	for _, server := range servers {
		address, parseErr := netip.ParseAddr(server)
		if parseErr != nil {
			continue
		}
		if address.IsLoopback() || address.IsUnspecified() {
			continue
		}
		usable = append(usable, address.String())
	}
	return usable
}

// DHCPServers 读取 DHCP 下发的 DNS 服务器。
//
// 接管之后手动 DNS 变成 127.0.0.1，networksetup 读到的上游是自己；但
// DHCP 下发的地址还在 ipconfig 里，而且它跟着当前网络走：切 Wi-Fi、
// DHCP 续租都能拿到新的。
func (n *NetworkSetup) DHCPServers(ctx context.Context) ([]string, error) {
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()
	device, _, err := n.activeDevice(ctx)
	if err != nil {
		return nil, err
	}
	output, err := n.runner.Run(ctx, "/usr/sbin/ipconfig", "getoption", device, "domain_name_server")
	if err != nil {
		// 没有 DHCP 选项时 ipconfig 会报错：那就没有 DHCP DNS。
		return nil, fmt.Errorf("read DHCP DNS servers: %w", err)
	}
	servers := make([]string, 0, 2)
	for _, line := range strings.Split(string(output), "\n") {
		_, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		address := strings.TrimSpace(value)
		if address == "" {
			continue
		}
		if _, parseErr := netip.ParseAddr(address); parseErr != nil {
			continue
		}
		servers = append(servers, address)
	}
	return servers, nil
}

// Servers 读取活动网络服务的 DNS 服务器。
//
// 与 Capture 不同：这里不做“只有 loopback 就报错”的检查——接管之后系统
// DNS 本来就是 loopback，那是正常状态。
func (n *NetworkSetup) Servers(ctx context.Context) ([]string, error) {
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()
	service, err := n.activeService(ctx)
	if err != nil {
		return nil, err
	}
	servers, err := n.readServers(ctx, service)
	if err != nil {
		return nil, fmt.Errorf("get DNS servers for %q: %w", service, err)
	}
	return servers, nil
}
