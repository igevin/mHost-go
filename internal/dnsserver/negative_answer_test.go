package dnsserver

import (
	"context"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/igevin/mHost-go/internal/adblock"
)

// 合成否定应答必须带 SOA（RFC 2308）。
//
// 没有 SOA 时，客户端按自己的默认值缓存 NXDOMAIN：用户关掉广告屏蔽之后，
// 客户端仍可能拿着旧的否定应答继续报 Unknown host，要等缓存自然过期或手动
// flush。SOA 的 MINIMUM（与 SOA 自身的 TTL 取小者）决定负缓存时长，我们给
// 一个很短的固定值，把「关掉屏蔽后仍然解析不了」的窗口压到几秒。

// findSOA 从应答的 authority 段里取出 SOA 记录。
func findSOA(t *testing.T, message dnsmessage.Message) *dnsmessage.SOAResource {
	t.Helper()
	for _, authority := range message.Authorities {
		if authority.Header.Type != dnsmessage.TypeSOA {
			continue
		}
		soa, ok := authority.Body.(*dnsmessage.SOAResource)
		if !ok {
			t.Fatalf("SOA body = %T, want *dnsmessage.SOAResource", authority.Body)
		}
		return soa
	}
	return nil
}

// TestAdBlockNXDomainCarriesShortSOA 广告屏蔽的 NXDOMAIN 应答带一条短 TTL
// 的 SOA —— 两条产生 NXDOMAIN 的路径都要覆盖。
func TestAdBlockNXDomainCarriesShortSOA(t *testing.T) {
	tests := []struct {
		name     string
		rules    adblock.Rules
		query    dnsmessage.Type
		question string
	}{
		{
			name:     "NXDOMAIN source",
			rules:    adblock.Rules{NXDomain: []string{"tracker.example.com"}},
			query:    dnsmessage.TypeA,
			question: "tracker.example.com.",
		},
		{
			name:     "AAAA query hits an IPv4 rule",
			rules:    adblock.Rules{ZeroAddress: []string{"ads.example.com"}},
			query:    dnsmessage.TypeAAAA,
			question: "ads.example.com.",
		},
		{
			name:     "HTTPS query hits a zero_address rule",
			rules:    adblock.Rules{ZeroAddress: []string{"ads.example.com"}},
			query:    dnsmessage.Type(65),
			question: "ads.example.com.",
		},
		{
			name:     "SVCB query hits an NXDOMAIN rule",
			rules:    adblock.Rules{NXDomain: []string{"tracker.example.com"}},
			query:    dnsmessage.Type(64),
			question: "tracker.example.com.",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			upstream := answerUpstream("203.0.113.10", 300)
			engine := NewEngine(EngineOptions{Upstream: upstream})
			engine.SetAdBlock(newAdBlockEngine(test.rules))

			response, err := engine.Resolve(context.Background(), queryPacket(t, 7, test.question, test.query, false))
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			message := parseAnswer(t, response)
			if message.Header.RCode != dnsmessage.RCodeNameError {
				t.Fatalf("rcode = %v, want NXDOMAIN", message.Header.RCode)
			}
			if len(message.Answers) != 0 {
				t.Fatalf("answers = %d, want none", len(message.Answers))
			}
			if len(message.Authorities) != 1 {
				t.Fatalf("authorities = %d, want exactly one SOA", len(message.Authorities))
			}
			authority := message.Authorities[0]
			if authority.Header.Type != dnsmessage.TypeSOA {
				t.Fatalf("authority type = %v, want SOA", authority.Header.Type)
			}
			if authority.Header.Name.String() != test.question {
				t.Fatalf("SOA owner = %q, want the queried name %q", authority.Header.Name.String(), test.question)
			}
			soa := findSOA(t, message)
			if soa == nil {
				t.Fatal("no SOA in the authority section")
			}
			// 负缓存时长 = min(SOA.TTL, SOA.MINIMUM)：两个都要短。
			if authority.Header.TTL != syntheticNegativeTTL {
				t.Fatalf("SOA ttl = %d, want %d", authority.Header.TTL, syntheticNegativeTTL)
			}
			if soa.MinTTL != syntheticNegativeTTL {
				t.Fatalf("SOA minimum = %d, want %d", soa.MinTTL, syntheticNegativeTTL)
			}
			if soa.NS.String() == "" || soa.MBox.String() == "" {
				t.Fatalf("SOA ns/mbox = %q/%q, want both set", soa.NS.String(), soa.MBox.String())
			}
			if upstream.callCount() != 0 {
				t.Fatal("a blocked domain must not reach the upstream")
			}
		})
	}
}

// TestAdBlockNegativeTTLIsShort 负缓存时长必须真的很短：SOA 出现就是为了把
// 客户端的负缓存压到几秒，写成一个小时等于没修。
func TestAdBlockNegativeTTLIsShort(t *testing.T) {
	if syntheticNegativeTTL > 60 {
		t.Fatalf("syntheticNegativeTTL = %d, want a short TTL (at most 60 seconds)", syntheticNegativeTTL)
	}
}

// TestAdBlockPositiveAnswerHasNoSOA 0.0.0.0 是正向应答，不该带 SOA：
// SOA 只属于否定应答。
func TestAdBlockPositiveAnswerHasNoSOA(t *testing.T) {
	engine := NewEngine(EngineOptions{Upstream: answerUpstream("203.0.113.10", 300)})
	engine.SetAdBlock(newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}))

	response, err := engine.Resolve(context.Background(), queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeA, false))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	message := parseAnswer(t, response)
	if len(message.Answers) != 1 {
		t.Fatalf("answers = %d, want the blocked answer", len(message.Answers))
	}
	if soa := findSOA(t, message); soa != nil {
		t.Fatal("a positive answer must not carry an SOA")
	}
}

// TestSyntheticServfailHasNoSOA 合成的 SERVFAIL 不带 SOA。
//
// RFC 2308 的负缓存只覆盖 NXDOMAIN 与 NODATA；SERVFAIL 表达的是「这次查询
// 失败了」，客户端不会按 SOA 缓存它。给它加 SOA 只会让报文变大、语义变乱。
func TestSyntheticServfailHasNoSOA(t *testing.T) {
	parsed, err := parseQuery(queryPacket(t, 9, "ads.example.com.", dnsmessage.TypeA, false))
	if err != nil {
		t.Fatalf("parse query: %v", err)
	}
	response, err := servfailResponse(parsed)
	if err != nil {
		t.Fatalf("servfail: %v", err)
	}
	message := parseAnswer(t, response)
	if message.Header.RCode != dnsmessage.RCodeServerFailure {
		t.Fatalf("rcode = %v, want SERVFAIL", message.Header.RCode)
	}
	if soa := findSOA(t, message); soa != nil {
		t.Fatal("SERVFAIL must not carry an SOA")
	}
}
