package dnsproxy

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

type Proxy struct {
	listener  *net.UDPConn
	target    *net.UDPAddr
	closeOnce sync.Once
	closeErr  error
	workers   sync.WaitGroup
}

func Start(listen, target string) (*Proxy, error) {
	listenAddress, err := loopbackAddress(listen)
	if err != nil {
		return nil, fmt.Errorf("listen address: %w", err)
	}
	targetAddress, err := loopbackAddress(target)
	if err != nil {
		return nil, fmt.Errorf("target address: %w", err)
	}
	if targetAddress.Port == 53 {
		// 转发到 53 就是自己问自己：系统 DNS 已经指向本机 proxy，再把
		// 查询转回 53 会绕成死循环。
		return nil, fmt.Errorf("target address %q would forward the query back to the proxy itself", target)
	}
	if targetAddress.Port == listenAddress.Port && targetAddress.IP.Equal(listenAddress.IP) {
		// 监听与转发目标同一个地址：每收一个包就转回自己，收包的速度
		// 永远追不上发包的速度。
		return nil, fmt.Errorf("target address %q is the same as the listen address", target)
	}
	listener, err := net.ListenUDP("udp", listenAddress)
	if err != nil {
		if listenAddress.Port == 53 {
			// 53 端口要么没权限（没提权），要么已经被别的程序占了
			//（比如另一个 DNS 接管程序）。两种都要说清楚。
			return nil, fmt.Errorf("listen for DNS proxy on %s: %w (port 53 needs administrator rights and must not be taken)", listenAddress, err)
		}
		return nil, fmt.Errorf("listen for DNS proxy: %w", err)
	}
	proxy := &Proxy{listener: listener, target: targetAddress}
	proxy.workers.Add(1)
	go proxy.serve()
	return proxy, nil
}

func (p *Proxy) Addr() string {
	return p.listener.LocalAddr().String()
}

func (p *Proxy) Close() error {
	p.closeOnce.Do(func() {
		p.closeErr = p.listener.Close()
		p.workers.Wait()
	})
	return p.closeErr
}

func (p *Proxy) serve() {
	defer p.workers.Done()
	buffer := make([]byte, 65535)
	for {
		n, client, err := p.listener.ReadFromUDP(buffer)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		packet := append([]byte(nil), buffer[:n]...)
		p.workers.Add(1)
		go p.forward(packet, client)
	}
}

func (p *Proxy) forward(packet []byte, client *net.UDPAddr) {
	defer p.workers.Done()
	connection, err := net.DialUDP("udp", nil, p.target)
	if err != nil {
		return
	}
	defer func() {
		_ = connection.Close()
	}()
	if err := connection.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return
	}
	if _, err := connection.Write(packet); err != nil {
		return
	}
	buffer := make([]byte, 65535)
	n, err := connection.Read(buffer)
	if err != nil {
		return
	}
	_, _ = p.listener.WriteToUDP(buffer[:n], client)
}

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
