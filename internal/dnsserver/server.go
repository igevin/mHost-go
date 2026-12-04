// Package dnsserver 实现 DNS 模式的服务端：loopback 上的 UDP DNS 服务，
// 按规则作答，其余转发上游并缓存应答。
//
// 本阶段只做内核：不绑定 53 端口、不改系统 DNS（那是 #69 的事）。
package dnsserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/igevin/mHost-go/internal/adblock"
	"github.com/igevin/mHost-go/internal/dnscache"
	"github.com/igevin/mHost-go/internal/dnsrule"
)

// Options 是 DNS 服务的配置。
type Options struct {
	// Listen 是监听地址，必须是显式的 loopback 地址。
	Listen string
	// Upstreams 是上游 DNS 地址列表（host:port）。
	Upstreams []string
	// AllowLoopbackUpstream 允许上游指向 loopback。只给测试里的假上游用。
	AllowLoopbackUpstream bool
	// Rules 是初始规则集。
	Rules *dnsrule.RuleSet
	// Cache 是应答缓存，为空时自建一个。
	Cache *dnscache.Cache
	// Upstream 是上游实现，为空时按 Upstreams 创建 UDP 上游。
	Upstream Upstream
	// Timeout 是单次上游查询超时。
	Timeout time.Duration
	// MaxConcurrent 是并发上游查询上限。
	MaxConcurrent int
	// RuleTTL 是规则应答的 TTL。
	RuleTTL uint32
	// AdBlock 是广告屏蔽引擎，为空表示不接广告屏蔽。
	AdBlock *adblock.Engine
}

// Server 是运行中的 DNS 服务。
type Server struct {
	connection *net.UDPConn
	engine     *Engine
	closeOnce  sync.Once
	closeErr   error
	workers    sync.WaitGroup
	mu         sync.Mutex
	upstream   Upstream
}

// Start 启动 DNS 服务。
func Start(options Options) (*Server, error) {
	address, err := loopbackAddress(options.Listen)
	if err != nil {
		return nil, err
	}
	upstream := options.Upstream
	if upstream == nil && len(options.Upstreams) > 0 {
		upstream, err = NewUDPUpstream(options.Upstreams, options.Timeout, options.AllowLoopbackUpstream)
		if err != nil {
			return nil, err
		}
	}
	engine := NewEngine(EngineOptions{
		Rules:         options.Rules,
		Cache:         options.Cache,
		Upstream:      upstream,
		Timeout:       options.Timeout,
		MaxConcurrent: options.MaxConcurrent,
		RuleTTL:       options.RuleTTL,
		AdBlock:       options.AdBlock,
	})
	connection, err := net.ListenUDP("udp", address)
	if err != nil {
		return nil, fmt.Errorf("listen for DNS: %w", err)
	}
	server := &Server{connection: connection, engine: engine, upstream: upstream}
	server.workers.Add(1)
	go server.serve()
	return server, nil
}

// Addr 返回服务实际监听的地址。
func (s *Server) Addr() string {
	return s.connection.LocalAddr().String()
}

// SetUpstreamServers 换上游服务器列表。地址不带端口时按 53 处理。
//
// 上游不能是本机地址：系统 DNS 已经被切到 127.0.0.1，再把上游指向本机
// 就是自己问自己。带端口的地址按原样使用。
//
// 换不成功时**保留原来的上游**（总比没有上游强），但错误必须返回给
// 调用方：静默吞掉的话，引擎会拿着一个空上游回答所有查询，用户看到
// 的是“所有域名都解析不了”，而应用什么都不说。
func (s *Server) SetUpstreamServers(servers []string) error {
	addresses := make([]string, 0, len(servers))
	for _, server := range servers {
		if _, _, err := net.SplitHostPort(server); err != nil {
			server = net.JoinHostPort(server, "53")
		}
		addresses = append(addresses, server)
	}
	upstream, err := NewUDPUpstream(addresses, 0, false)
	if err != nil {
		return fmt.Errorf("set the DNS upstream: %w", err)
	}
	s.mu.Lock()
	s.upstream = upstream
	s.mu.Unlock()
	s.engine.SetUpstream(upstream)
	return nil
}

// UpstreamServers 返回当前上游的地址列表。
func (s *Server) UpstreamServers() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.upstream == nil {
		return nil
	}
	addresses, ok := s.upstream.(*UDPUpstream)
	if !ok {
		return nil
	}
	result := make([]string, 0, len(addresses.addresses))
	for _, address := range addresses.addresses {
		result = append(result, address.String())
	}
	return result
}

// Engine 返回服务的查询内核，热加载规则用。
func (s *Server) Engine() *Engine {
	return s.engine
}

// SetAdBlock 换掉广告屏蔽引擎（热加载用）。传 nil 表示不接广告屏蔽。
func (s *Server) SetAdBlock(engine *adblock.Engine) {
	s.engine.SetAdBlock(engine)
}

// Close 停止服务。
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.closeErr = s.connection.Close()
		s.workers.Wait()
	})
	return s.closeErr
}

func (s *Server) serve() {
	defer s.workers.Done()
	buffer := make([]byte, 65535)
	for {
		n, client, err := s.connection.ReadFromUDP(buffer)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		packet := make([]byte, n)
		copy(packet, buffer[:n])
		s.workers.Add(1)
		go s.handle(packet, client)
	}
}

// handle 处理一次查询并把应答写回客户端。
func (s *Server) handle(packet []byte, client *net.UDPAddr) {
	defer s.workers.Done()
	ctx, cancel := context.WithTimeout(context.Background(), s.engine.timeout+time.Second)
	defer cancel()

	response, err := s.engine.Resolve(ctx, packet)
	if err != nil {
		response = s.failure(packet)
	}
	if response == nil {
		return
	}
	_, _ = s.connection.WriteToUDP(response, client)
}

// failure 为无法处理的查询生成 SERVFAIL 应答。
func (s *Server) failure(packet []byte) []byte {
	parsed, err := parseQuery(packet)
	if err != nil {
		return nil
	}
	response, err := servfailResponse(parsed)
	if err != nil {
		return nil
	}
	return response
}

// loopbackAddress 解析监听地址，并拒绝非 loopback 的地址：DNS 服务只能
// 监听本机，不然就成了一台开放的递归解析器。
func loopbackAddress(value string) (*net.UDPAddr, error) {
	address, err := net.ResolveUDPAddr("udp", value)
	if err != nil {
		return nil, fmt.Errorf("resolve UDP address %q: %w", value, err)
	}
	if address.IP == nil || !address.IP.IsLoopback() {
		return nil, fmt.Errorf("address %q is not an explicit loopback address", value)
	}
	return address, nil
}
