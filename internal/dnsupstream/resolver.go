// Package dnsupstream 跟踪系统 DNS 服务器，把它们当作本机 DNS server 的
// 上游。
//
// 两件事最要紧：
//
//   - **上游不能是本机地址**：系统 DNS 被切到 127.0.0.1 之后，再拿它当
//     上游就成了自己问自己，查询永远转不出去；
//   - **上游会变**：切 Wi-Fi、DHCP 续租、用户手动改 DNS，都会换上游，
//     变化时要通知调用方刷新。
package dnsupstream

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// defaultWatchInterval 是 Watch 的默认轮询间隔。
const defaultWatchInterval = 5 * time.Second

// Source 提供当前系统 DNS 服务器列表。
type Source interface {
	// Servers 返回当前系统 DNS 服务器地址。
	Servers(ctx context.Context) ([]string, error)
}

// FallbackSource 是能接收“接管前快照”的来源。
//
// 接管之后系统 DNS 指向 127.0.0.1，这时读到的上游就是自己。来源必须
// 记住接管前的原始 DNS，读不到可用上游时用它兜底。这是显式契约，不靠
// 类型断言碰运气：断言失败就意味着接管后没有上游。
type FallbackSource interface {
	Source
	// SetFallback 记下接管前的原始 DNS。
	//
	// dhcp 表示接管前没有手动 DNS（DNS 由 DHCP 下发）：那种情况下上游
	// 要跟着当前网络走，不能用接管前那一版。
	SetFallback(servers []string, dhcp bool)
}

// Options 是 Resolver 的配置。
type Options struct {
	// Source 是系统 DNS 的来源，不能为空。
	Source Source
	// LocalAddresses 返回本机各接口的地址，用来把本机地址从上游里剔掉。
	// 为空时只按 loopback/unspecified/link-local 过滤。
	LocalAddresses func() ([]netip.Addr, error)
	// OnChange 在上游列表变化时被调用。首次刷新也会调用一次。
	OnChange func(servers []string)
}

// Resolver 跟踪系统 DNS 上游的变化。
type Resolver struct {
	source    Source
	local     func() ([]netip.Addr, error)
	onChange  func([]string)
	mu        sync.RWMutex
	servers   []string
	haveValue bool
}

// NewResolver 创建上游解析器。
func NewResolver(options Options) *Resolver {
	local := options.LocalAddresses
	if local == nil {
		local = func() ([]netip.Addr, error) { return nil, nil }
	}
	return &Resolver{
		source:   options.Source,
		local:    local,
		onChange: options.OnChange,
		servers:  []string{},
	}
}

// Refresh 读取当前系统 DNS，刷新上游列表。有变化时通知 OnChange。
func (r *Resolver) Refresh(ctx context.Context) error {
	if r.source == nil {
		return fmt.Errorf("upstream source is not configured")
	}
	raw, err := r.source.Servers(ctx)
	if err != nil {
		return fmt.Errorf("read system DNS servers: %w", err)
	}
	local, err := r.local()
	if err != nil {
		return fmt.Errorf("read local addresses: %w", err)
	}
	servers := usableServers(raw, local)

	r.mu.Lock()
	changed := !r.haveValue || !slices.Equal(r.servers, servers)
	r.servers = servers
	r.haveValue = true
	r.mu.Unlock()

	if changed && r.onChange != nil {
		r.onChange(servers)
	}
	return nil
}

// Watch 定期刷新上游，变化时通知 OnChange，直到 ctx 取消。
//
// 用来接住“切 Wi-Fi、DHCP 续租、用户手动改 DNS”这类变化：系统 DNS 不是
// 事件驱动的，只能轮询。
func (r *Resolver) Watch(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = defaultWatchInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := r.Refresh(ctx); err != nil {
				return err
			}
		}
	}
}

// Servers 返回当前上游列表。
func (r *Resolver) Servers() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.servers)
}

// usableServers 剔除不能当上游的地址：解析不了的、loopback、unspecified、
// link-local，以及本机自己的地址。
func usableServers(raw []string, local []netip.Addr) []string {
	servers := make([]string, 0, len(raw))
	for _, item := range raw {
		address, err := netip.ParseAddr(item)
		if err != nil {
			continue
		}
		if !address.IsValid() || address.IsLoopback() || address.IsUnspecified() ||
			address.IsLinkLocalUnicast() || address.IsLinkLocalMulticast() {
			continue
		}
		if slices.Contains(local, address) {
			continue
		}
		text := address.String()
		if slices.Contains(servers, text) {
			continue
		}
		servers = append(servers, text)
	}
	return servers
}
