package dnsserver

import (
	"context"
	"net/netip"
	"reflect"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// TestEngineSetUpstreamSwitchesUpstream 覆盖“网络变了要换上游”这条路径：
// 换上游之后新查询要发给新上游，旧上游的缓存不能继续用。
func TestEngineSetUpstreamSwitchesUpstream(t *testing.T) {
	first := answerUpstream("203.0.113.1", 300)
	second := answerUpstream("203.0.113.2", 300)
	engine := NewEngine(EngineOptions{Upstream: first})

	query := queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)
	response, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if address := answerAddress(t, response); address != "203.0.113.1" {
		t.Fatalf("answer = %s, want 203.0.113.1", address)
	}

	engine.SetUpstream(second)

	response, err = engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if address := answerAddress(t, response); address != "203.0.113.2" {
		t.Fatalf("answer = %s, want 203.0.113.2", address)
	}
	if first.callCount() != 1 {
		t.Fatalf("first upstream was queried %d times, want 1", first.callCount())
	}
	if second.callCount() != 1 {
		t.Fatalf("second upstream was queried %d times, want 1", second.callCount())
	}
}

func answerAddress(t *testing.T, response []byte) string {
	t.Helper()
	var message dnsmessage.Message
	if err := message.Unpack(response); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	if len(message.Answers) == 0 {
		t.Fatal("response has no answers")
	}
	record, ok := message.Answers[0].Body.(*dnsmessage.AResource)
	if !ok {
		t.Fatalf("answer body is %T, want an A record", message.Answers[0].Body)
	}
	return netip.AddrFrom4(record.A).String()
}

func TestServerSetUpstreamServersSwitchesUpstream(t *testing.T) {
	server, err := Start(Options{Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })

	// 换上游之后，本地 server 的查询要发给新的上游。
	server.SetUpstreamServers([]string{"203.0.113.9"})
	upstream := server.UpstreamServers()
	if !reflect.DeepEqual(upstream, []string{"203.0.113.9:53"}) {
		t.Fatalf("upstream = %v, want [203.0.113.9:53]", upstream)
	}
}

func TestServerSetUpstreamServersRejectsLocalAddresses(t *testing.T) {
	server, err := Start(Options{Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })

	// 上游不能指向本机：系统 DNS 已经被指向 127.0.0.1，再指过去就是
	// 自己问自己。
	server.SetUpstreamServers([]string{"127.0.0.1"})
	if got := server.UpstreamServers(); len(got) != 0 {
		t.Fatalf("upstream = %v, want none", got)
	}
}
