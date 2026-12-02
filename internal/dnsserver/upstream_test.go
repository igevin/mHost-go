package dnsserver

import (
	"context"
	"net"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// startFakeDNSServer 起一个按请求作答的 UDP 服务，模拟上游。
func startFakeDNSServer(t *testing.T, address string, ttl uint32) string {
	t.Helper()
	connection, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen fake upstream: %v", err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	go func() {
		buffer := make([]byte, 65535)
		for {
			n, client, err := connection.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			response := buildUpstreamResponse(buffer[:n], address, ttl, dnsmessage.RCodeSuccess)
			if _, err := connection.WriteToUDP(response, client); err != nil {
				return
			}
		}
	}()
	return connection.LocalAddr().String()
}

func TestNewUDPUpstreamRejectsLoopback(t *testing.T) {
	if _, err := NewUDPUpstream([]string{"127.0.0.1:53"}, time.Second, false); err == nil {
		t.Fatal("expected a loopback upstream to be rejected")
	}
}

func TestNewUDPUpstreamRejectsUnspecified(t *testing.T) {
	if _, err := NewUDPUpstream([]string{"0.0.0.0:53"}, time.Second, false); err == nil {
		t.Fatal("expected an unspecified upstream to be rejected")
	}
}

func TestNewUDPUpstreamRejectsMalformedAddress(t *testing.T) {
	if _, err := NewUDPUpstream([]string{"not-an-address"}, time.Second, false); err == nil {
		t.Fatal("expected a malformed upstream address to be rejected")
	}
}

func TestNewUDPUpstreamRequiresAddress(t *testing.T) {
	if _, err := NewUDPUpstream(nil, time.Second, false); err == nil {
		t.Fatal("expected an empty upstream list to be rejected")
	}
}

func TestUDPUpstreamExchange(t *testing.T) {
	address := startFakeDNSServer(t, "203.0.113.9", 30)

	upstream, err := NewUDPUpstream([]string{address}, time.Second, true)
	if err != nil {
		t.Fatalf("NewUDPUpstream(): %v", err)
	}
	got, err := upstream.Exchange(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false))
	if err != nil {
		t.Fatalf("Exchange(): %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected a response")
	}
}

// startFakeDNSServerWithID 起一个回错事务 ID 的上游。
func startFakeDNSServerWithID(t *testing.T, id byte) string {
	t.Helper()
	connection, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen fake upstream: %v", err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	go func() {
		buffer := make([]byte, 65535)
		for {
			n, client, err := connection.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			response := buildUpstreamResponse(buffer[:n], "203.0.113.9", 30, dnsmessage.RCodeSuccess)
			if len(response) >= 2 {
				response[0] = id
			}
			if _, err := connection.WriteToUDP(response, client); err != nil {
				return
			}
		}
	}()
	return connection.LocalAddr().String()
}

func TestUDPUpstreamFallsBackToNextUpstream(t *testing.T) {
	// 第一个上游回错包（事务 ID 对不上），应当退到第二个上游。
	bad := startFakeDNSServerWithID(t, 0xFF)
	good := startFakeDNSServer(t, "203.0.113.9", 30)

	upstream, err := NewUDPUpstream([]string{bad, good}, time.Second, true)
	if err != nil {
		t.Fatalf("NewUDPUpstream(): %v", err)
	}
	if _, err := upstream.Exchange(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)); err != nil {
		t.Fatalf("Exchange(): %v", err)
	}
}

func TestUDPUpstreamExchangeTimesOut(t *testing.T) {
	connection, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = connection.Close() })

	upstream, err := NewUDPUpstream([]string{connection.LocalAddr().String()}, 50*time.Millisecond, true)
	if err != nil {
		t.Fatalf("NewUDPUpstream(): %v", err)
	}
	if _, err := upstream.Exchange(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)); err == nil {
		t.Fatal("expected a timeout error")
	}
}
