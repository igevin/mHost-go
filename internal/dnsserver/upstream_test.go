package dnsserver

import (
	"context"
	"net"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// startFakeDNSServer 起一个只应答固定报文的 UDP 服务，模拟上游。
func startFakeDNSServer(t *testing.T, response []byte) string {
	t.Helper()
	connection, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen fake upstream: %v", err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	go func() {
		buffer := make([]byte, 65535)
		for {
			_, client, err := connection.ReadFromUDP(buffer)
			if err != nil {
				return
			}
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
	response := answerPacket(t, "example.com.", "203.0.113.9", 30)
	address := startFakeDNSServer(t, response)

	upstream, err := NewUDPUpstream([]string{address}, time.Second, true)
	if err != nil {
		t.Fatalf("NewUDPUpstream(): %v", err)
	}
	got, err := upstream.Exchange(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false))
	if err != nil {
		t.Fatalf("Exchange(): %v", err)
	}
	if len(got) != len(response) {
		t.Fatalf("response length = %d, want %d", len(got), len(response))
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
