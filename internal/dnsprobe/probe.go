// Package dnsprobe 探测上游 DNS 服务器是否可达。
//
// 为什么需要：上游地址「还在」不等于「还通」。VPN / TUN 上下线之后，上一次
// 读到的上游（典型是 clash 的 fake-ip DNS）会变成不可达的死地址，而它在
// 配置里仍然是一份完全合法的上游 —— 没有探测就只会一直静默超时，状态卡
// 还显示一切正常（#158）。
package dnsprobe

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// defaultTimeout 是单次探测的默认超时。
//
// 探测是周期性的、且可能对着死地址：超时必须短，否则它会把上游刷新拖慢。
const defaultTimeout = time.Second

// defaultPort 是 DNS 的默认端口。
const defaultPort uint16 = 53

// Prober 探测一个上游 DNS 服务器是否可达。
type Prober interface {
	// Probe 向 server 发一条查询并等应答。
	//
	// 收到任何应答（哪怕 REFUSED / SERVFAIL / NXDOMAIN）都算可达：我们要
	// 判断的是「这台服务器还在不在」，不是「它愿不愿意回答这个域名」。
	Probe(ctx context.Context, server string) error
}

// Options 是 UDPProber 的配置。
type Options struct {
	// Timeout 是单次探测的超时，0 表示默认 1 秒。
	Timeout time.Duration
	// Port 是探测端口，0 表示 53。测试里的假上游用非特权端口。
	Port uint16
	// Dial 覆盖拨号实现，主要给测试用。
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// UDPProber 用一条明文 UDP 查询探测上游是否可达。
type UDPProber struct {
	timeout time.Duration
	port    uint16
	dial    func(ctx context.Context, network, address string) (net.Conn, error)
}

// NewUDPProber 创建 UDP 探测器。
func NewUDPProber(options Options) *UDPProber {
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	port := options.Port
	if port == 0 {
		port = defaultPort
	}
	dial := options.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	return &UDPProber{timeout: timeout, port: port, dial: dial}
}

// Probe 向 server 发一条根 NS 查询并等应答。
//
// 为什么查根 NS：任何一台 DNS 服务器都会回答它（答什么都不重要），不需要
// 挑一个「一定存在」的域名，也不依赖上游能不能出网。
func (p *UDPProber) Probe(ctx context.Context, server string) error {
	address, err := netip.ParseAddr(server)
	if err != nil {
		return fmt.Errorf("probe upstream %q: invalid address: %w", server, err)
	}
	id, err := probeID()
	if err != nil {
		return fmt.Errorf("probe upstream %q: %w", server, err)
	}
	query, err := probeQuery(id)
	if err != nil {
		return fmt.Errorf("probe upstream %q: %w", server, err)
	}

	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	target := net.JoinHostPort(address.String(), strconv.Itoa(int(p.port)))
	conn, err := p.dial(ctx, "udp", target)
	if err != nil {
		return fmt.Errorf("probe upstream %q: %w", server, err)
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write(query); err != nil {
		return fmt.Errorf("probe upstream %q: %w", server, err)
	}
	buffer := make([]byte, 512)
	n, err := conn.Read(buffer)
	if err != nil {
		return fmt.Errorf("probe upstream %q: %w", server, err)
	}
	if n < 12 {
		return fmt.Errorf("probe upstream %q: answer is too short (%d bytes)", server, n)
	}
	if binary.BigEndian.Uint16(buffer[:2]) != id {
		return fmt.Errorf("probe upstream %q: answer is for another query", server)
	}
	// QR 位必须是 1：收到的是应答，不是别人的查询。
	if buffer[2]&0x80 == 0 {
		return fmt.Errorf("probe upstream %q: answer is not a response", server)
	}
	return nil
}

// probeID 生成一个查询 ID。
func probeID() (uint16, error) {
	var raw [2]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return 0, fmt.Errorf("generate probe id: %w", err)
	}
	return binary.BigEndian.Uint16(raw[:]), nil
}

// probeQuery 构造探测用的查询报文。
func probeQuery(id uint16) ([]byte, error) {
	message := dnsmessage.Message{
		Header: dnsmessage.Header{ID: id, RecursionDesired: true},
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName("."),
			Type:  dnsmessage.TypeNS,
			Class: dnsmessage.ClassINET,
		}},
	}
	packet, err := message.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack probe query: %w", err)
	}
	return packet, nil
}
