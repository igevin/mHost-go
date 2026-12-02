package dnslifecycle

import (
	"context"
	"fmt"
	"net/netip"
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
func (s *UpstreamSource) SetFallback(servers []string) {
	copied := append([]string(nil), servers...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fallback = copied
}

// Servers 返回当前可用的上游服务器。
func (s *UpstreamSource) Servers(ctx context.Context) ([]string, error) {
	servers, err := s.setup.Servers(ctx)
	if err != nil {
		return nil, err
	}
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
	if len(usable) > 0 {
		return usable, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.fallback...), nil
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
