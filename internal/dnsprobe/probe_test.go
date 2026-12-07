package dnsprobe

import (
	"context"
	"net"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// answeringServerWithPort 起一个假上游：收到查询就按给定 rcode 回一个应答。
// 返回监听地址与端口。
func answeringServerWithPort(t *testing.T, rcode dnsmessage.RCode) (string, uint16) {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buffer := make([]byte, 512)
		for {
			n, client, err := conn.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			var query dnsmessage.Message
			if err := query.Unpack(buffer[:n]); err != nil {
				continue
			}
			reply := dnsmessage.Message{
				Header: dnsmessage.Header{
					ID:                 query.Header.ID,
					Response:           true,
					RecursionDesired:   query.Header.RecursionDesired,
					RecursionAvailable: true,
					RCode:              rcode,
				},
				Questions: query.Questions,
			}
			packet, err := reply.Pack()
			if err != nil {
				continue
			}
			_, _ = conn.WriteToUDP(packet, client)
		}
	}()
	address := conn.LocalAddr().(*net.UDPAddr)
	return address.AddrPort().Addr().String(), uint16(address.Port)
}

func TestProbeSucceedsWhenTheServerAnswers(t *testing.T) {
	server, port := answeringServerWithPort(t, dnsmessage.RCodeSuccess)
	prober := NewUDPProber(Options{Timeout: time.Second, Port: port})
	if err := prober.Probe(context.Background(), server); err != nil {
		t.Fatalf("Probe(): %v", err)
	}
}

// 探测只判断「这台服务器还在不在」：它拒绝回答、或者回 SERVFAIL，都说明
// 它活着 —— 不能把「不愿意答这个域名」当成「不可达」。
func TestProbeAcceptsAnyResponseCode(t *testing.T) {
	for _, rcode := range []dnsmessage.RCode{
		dnsmessage.RCodeServerFailure,
		dnsmessage.RCodeRefused,
		dnsmessage.RCodeNameError,
	} {
		server, port := answeringServerWithPort(t, rcode)
		prober := NewUDPProber(Options{Timeout: time.Second, Port: port})
		if err := prober.Probe(context.Background(), server); err != nil {
			t.Fatalf("Probe() with rcode %v: %v", rcode, err)
		}
	}
}

func TestProbeFailsWhenNothingAnswers(t *testing.T) {
	// 黑洞：收得到包、永远不回。这就是 VPN/TUN 关掉之后死上游的样子。
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	address := conn.LocalAddr().(*net.UDPAddr)
	prober := NewUDPProber(Options{Timeout: 200 * time.Millisecond, Port: uint16(address.Port)})

	start := time.Now()
	if err := prober.Probe(context.Background(), address.AddrPort().Addr().String()); err == nil {
		t.Fatal("a silent server must be reported as unreachable")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Probe() took %v, want it to give up near the timeout", elapsed)
	}
}

func TestProbeFailsWhenNothingListens(t *testing.T) {
	// 先占一个端口再放掉：几乎不可能被别的进程抢走。
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := uint16(conn.LocalAddr().(*net.UDPAddr).Port)
	_ = conn.Close()

	prober := NewUDPProber(Options{Timeout: 500 * time.Millisecond, Port: port})
	if err := prober.Probe(context.Background(), "127.0.0.1"); err == nil {
		t.Fatal("a closed port must be reported as unreachable")
	}
}

func TestProbeRejectsAnInvalidServer(t *testing.T) {
	prober := NewUDPProber(Options{Timeout: time.Second})
	if err := prober.Probe(context.Background(), "not-an-address"); err == nil {
		t.Fatal("an invalid server address must be an error, not a silent success")
	}
}

func TestProbeHonoursTheContext(t *testing.T) {
	server, port := answeringServerWithPort(t, dnsmessage.RCodeSuccess)
	prober := NewUDPProber(Options{Timeout: 5 * time.Second, Port: port})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := prober.Probe(ctx, server); err == nil {
		t.Fatal("a cancelled context must abort the probe")
	}
}
