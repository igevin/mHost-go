package dnsserver

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"time"
)

// Upstream 是上游 DNS 服务的最小抽象，便于测试替换。
type Upstream interface {
	// Exchange 把原始查询报文发给上游，返回原始应答报文。
	Exchange(ctx context.Context, query []byte) ([]byte, error)
}

// UDPUpstream 是明文 UDP 上游：按顺序尝试各上游，第一个有应答的算数。
//
// 只支持 UDP 明文：DoH/DoT 不在当前阶段范围内。
type UDPUpstream struct {
	addresses []netip.AddrPort
	timeout   time.Duration
	dial      func(ctx context.Context, network, address string) (net.Conn, error)
}

// NewUDPUpstream 按地址列表创建上游。
//
// 上游不能是 loopback：系统 DNS 会被指向本机 127.0.0.1，上游再指向
// 127.0.0.1 就是自己问自己（自递归）。allowLoopback 只给测试里的假上游用，
// 生产路径不允许打开。
func NewUDPUpstream(addresses []string, timeout time.Duration, allowLoopback bool) (*UDPUpstream, error) {
	if len(addresses) == 0 {
		return nil, fmt.Errorf("no upstream configured")
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	resolved := make([]netip.AddrPort, 0, len(addresses))
	for _, address := range addresses {
		parsed, err := netip.ParseAddrPort(address)
		if err != nil {
			return nil, fmt.Errorf("parse upstream address %q: %w", address, err)
		}
		if parsed.Addr().IsLoopback() || parsed.Addr().IsUnspecified() {
			if !allowLoopback {
				return nil, fmt.Errorf("upstream %q is a local address: pointing the upstream at ourselves would loop", address)
			}
		}
		resolved = append(resolved, parsed)
	}
	return &UDPUpstream{
		addresses: resolved,
		timeout:   timeout,
		dial:      (&net.Dialer{}).DialContext,
	}, nil
}

// Exchange 向上游发一次查询并等待应答。
func (u *UDPUpstream) Exchange(ctx context.Context, query []byte) ([]byte, error) {
	if len(u.addresses) == 0 {
		return nil, fmt.Errorf("no upstream configured")
	}
	var lastErr error
	for _, address := range u.addresses {
		response, err := u.exchangeOne(ctx, address, query)
		if err == nil {
			return response, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("query upstream: %w", lastErr)
}

func (u *UDPUpstream) exchangeOne(ctx context.Context, address netip.AddrPort, query []byte) ([]byte, error) {
	timeout := u.timeout
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < timeout {
			timeout = remaining
		}
	}
	if timeout <= 0 {
		return nil, fmt.Errorf("upstream %s: no time left", address)
	}
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	connection, err := u.dial(dialCtx, "udp", address.String())
	if err != nil {
		return nil, fmt.Errorf("dial upstream %s: %w", address, err)
	}
	defer func() { _ = connection.Close() }()

	if err := connection.SetDeadline(time.Now().Add(timeout)); err != nil {
		return nil, fmt.Errorf("set upstream deadline: %w", err)
	}
	if _, err := connection.Write(query); err != nil {
		return nil, fmt.Errorf("write to upstream %s: %w", address, err)
	}
	buffer := make([]byte, 65535)
	n, err := connection.Read(buffer)
	if err != nil {
		return nil, fmt.Errorf("read from upstream %s: %w", address, err)
	}
	response := buffer[:n]
	// 回包必须跟这次查询对得上：陈旧包或伪造包不能当成应答，
	// 而是当成这个上游不可用，继续试下一个上游。
	if err := validateUpstreamResponse(query, response); err != nil {
		return nil, fmt.Errorf("upstream %s: %w", address, err)
	}
	return response, nil
}
