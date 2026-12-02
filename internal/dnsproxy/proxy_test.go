package dnsproxy

import (
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/igevin/mHost-go/internal/dnsrule"
	"github.com/igevin/mHost-go/internal/dnsserver"
	"golang.org/x/net/dns/dnsmessage"
)

func TestProxy_ForwardsDNSQuery(t *testing.T) {
	backend, err := dnsserver.Start(dnsserver.Options{
		Listen: "127.0.0.1:0",
		Rules: dnsrule.NewRuleSet("v1", []dnsrule.Rule{{
			ID:      "r1",
			Pattern: dnsrule.Pattern{Kind: dnsrule.KindExact, Domain: "phase0.test"},
			IP:      netip.MustParseAddr("192.0.2.53"),
		}}),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	proxy, err := Start("127.0.0.1:0", backend.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })

	query := dnsmessage.Message{
		Header: dnsmessage.Header{ID: 7, RecursionDesired: true},
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName("phase0.test."),
			Type:  dnsmessage.TypeA,
			Class: dnsmessage.ClassINET,
		}},
	}
	packet, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("udp", proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	if err := connection.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Write(packet); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 65535)
	n, err := connection.Read(buffer)
	if err != nil {
		t.Fatal(err)
	}
	var response dnsmessage.Message
	if err := response.Unpack(buffer[:n]); err != nil {
		t.Fatal(err)
	}
	if response.ID != 7 || len(response.Answers) != 1 {
		t.Fatalf("response = %+v", response)
	}
}

func TestProxy_CloseIsIdempotent(t *testing.T) {
	proxy, err := Start("127.0.0.1:0", "127.0.0.1:1053")
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.Close(); err != nil {
		t.Fatal(err)
	}
	if err := proxy.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStart_RejectsNonLoopbackAddresses(t *testing.T) {
	for _, test := range []struct{ listen, target string }{
		{listen: "0.0.0.0:0", target: "127.0.0.1:1053"},
		{listen: "127.0.0.1:0", target: "0.0.0.0:1053"},
	} {
		if _, err := Start(test.listen, test.target); err == nil {
			t.Errorf("Start(%q, %q) returned nil error", test.listen, test.target)
		}
	}
}

func TestProxy_RefusesToForwardToPort53(t *testing.T) {
	// 转发到 53 就是自己问自己：系统 DNS 已经指向本机 proxy，再把查询
	// 转回 53 会绕成死循环。
	if _, err := Start("127.0.0.1:0", "127.0.0.1:53"); err == nil {
		t.Fatal("expected forwarding to port 53 to be refused")
	}
}

func TestProxy_RefusesToForwardToItself(t *testing.T) {
	// 监听与转发目标同一个地址：包会永远在 proxy 里打转。
	if _, err := Start("127.0.0.1:0", "127.0.0.1:0"); err == nil {
		t.Fatal("expected forwarding to the listen address to be refused")
	}
}

func TestProxy_RefusesNonLoopbackAddresses(t *testing.T) {
	if _, err := Start("0.0.0.0:0", "127.0.0.1:1053"); err == nil {
		t.Fatal("expected a non-loopback listen address to be refused")
	}
	if _, err := Start("127.0.0.1:0", "8.8.8.8:53"); err == nil {
		t.Fatal("expected a non-loopback target address to be refused")
	}
}
