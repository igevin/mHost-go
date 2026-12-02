package dnsserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/igevin/mHost-go/internal/dnscache"
	"github.com/igevin/mHost-go/internal/dnsrule"
)

// fakeUpstream 是测试用的上游替身：记录收到的查询，按需返回应答。
type fakeUpstream struct {
	mu      sync.Mutex
	calls   int
	queries [][]byte
	respond func(query []byte) []byte
	err     error
	block   chan struct{}
}

func (f *fakeUpstream) Exchange(ctx context.Context, query []byte) ([]byte, error) {
	f.mu.Lock()
	f.calls++
	f.queries = append(f.queries, append([]byte(nil), query...))
	f.mu.Unlock()

	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.respond == nil {
		return nil, errors.New("fake upstream has no response configured")
	}
	return f.respond(query), nil
}

// answerUpstream 是回正常应答的上游替身：按请求的问题段作答。
func answerUpstream(address string, ttl uint32) *fakeUpstream {
	return &fakeUpstream{respond: func(query []byte) []byte {
		return buildUpstreamResponse(query, address, ttl, dnsmessage.RCodeSuccess)
	}}
}

// nxdomainUpstream 是回 NXDOMAIN 的上游替身。
func nxdomainUpstream() *fakeUpstream {
	return &fakeUpstream{respond: func(query []byte) []byte {
		return buildUpstreamResponse(query, "", 0, dnsmessage.RCodeNameError)
	}}
}

// servfailUpstream 是回 SERVFAIL 的上游替身。
func servfailUpstream() *fakeUpstream {
	return &fakeUpstream{respond: func(query []byte) []byte {
		return buildUpstreamResponse(query, "", 0, dnsmessage.RCodeServerFailure)
	}}
}

// buildUpstreamResponse 按请求的问题段生成上游应答：真实上游会把问题段
// 原样带回来，事务 ID 也与请求一致。
func buildUpstreamResponse(query []byte, address string, ttl uint32, rcode dnsmessage.RCode) []byte {
	parsed, err := parseWireQuery(query)
	if err != nil {
		return nil
	}
	message := dnsmessage.Message{
		Header: dnsmessage.Header{
			ID:                 parsed.Header.ID,
			Response:           true,
			RecursionDesired:   parsed.Header.RecursionDesired,
			RecursionAvailable: true,
			RCode:              rcode,
		},
		Questions: []dnsmessage.Question{parsed.Question},
	}
	if address != "" && rcode == dnsmessage.RCodeSuccess {
		parsedAddress, err := netip.ParseAddr(address)
		if err == nil {
			unmapped := parsedAddress.Unmap()
			switch {
			case parsed.Question.Type == dnsmessage.TypeAAAA && unmapped.Is6():
				message.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{
						Name:  parsed.Question.Name,
						Type:  dnsmessage.TypeAAAA,
						Class: dnsmessage.ClassINET,
						TTL:   ttl,
					},
					Body: &dnsmessage.AAAAResource{AAAA: unmapped.As16()},
				}}
			case unmapped.Is4():
				message.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{
						Name:  parsed.Question.Name,
						Type:  dnsmessage.TypeA,
						Class: dnsmessage.ClassINET,
						TTL:   ttl,
					},
					Body: &dnsmessage.AResource{A: unmapped.As4()},
				}}
			}
		}
	}
	packet, err := message.Pack()
	if err != nil {
		return nil
	}
	return packet
}

func (f *fakeUpstream) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeUpstream) lastQuery() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queries) == 0 {
		return nil
	}
	return f.queries[len(f.queries)-1]
}

func queryPacket(t *testing.T, id uint16, name string, queryType dnsmessage.Type, withEDNS bool) []byte {
	t.Helper()
	message := dnsmessage.Message{
		Header: dnsmessage.Header{ID: id, RecursionDesired: true},
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName(name),
			Type:  queryType,
			Class: dnsmessage.ClassINET,
		}},
	}
	if withEDNS {
		message.Additionals = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{
				Name:  dnsmessage.MustNewName("."),
				Type:  dnsmessage.TypeOPT,
				Class: dnsmessage.Class(1232),
				TTL:   0x8000,
			},
			Body: &dnsmessage.OPTResource{},
		}}
	}
	packet, err := message.Pack()
	if err != nil {
		t.Fatalf("pack query: %v", err)
	}
	return packet
}

func answerPacket(t *testing.T, name string, address string, ttl uint32) []byte {
	t.Helper()
	parsed, err := netip.ParseAddr(address)
	if err != nil {
		t.Fatalf("bad address %q: %v", address, err)
	}
	message := dnsmessage.Message{
		Header: dnsmessage.Header{ID: 0, Response: true, RecursionAvailable: true},
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName(name),
			Type:  dnsmessage.TypeA,
			Class: dnsmessage.ClassINET,
		}},
	}
	unmapped := parsed.Unmap()
	if unmapped.Is4() {
		message.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{
				Name:  dnsmessage.MustNewName(name),
				Type:  dnsmessage.TypeA,
				Class: dnsmessage.ClassINET,
				TTL:   ttl,
			},
			Body: &dnsmessage.AResource{A: unmapped.As4()},
		}}
	} else {
		message.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{
				Name:  dnsmessage.MustNewName(name),
				Type:  dnsmessage.TypeAAAA,
				Class: dnsmessage.ClassINET,
				TTL:   ttl,
			},
			Body: &dnsmessage.AAAAResource{AAAA: unmapped.As16()},
		}}
	}
	packet, err := message.Pack()
	if err != nil {
		t.Fatalf("pack answer: %v", err)
	}
	return packet
}

func nxdomainPacket(t *testing.T, name string) []byte {
	t.Helper()
	message := dnsmessage.Message{
		Header: dnsmessage.Header{ID: 0, Response: true, RCode: dnsmessage.RCodeNameError},
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName(name),
			Type:  dnsmessage.TypeA,
			Class: dnsmessage.ClassINET,
		}},
	}
	packet, err := message.Pack()
	if err != nil {
		t.Fatalf("pack nxdomain: %v", err)
	}
	return packet
}

func servfailPacket(t *testing.T, name string) []byte {
	t.Helper()
	message := dnsmessage.Message{
		Header: dnsmessage.Header{ID: 0, Response: true, RCode: dnsmessage.RCodeServerFailure},
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName(name),
			Type:  dnsmessage.TypeA,
			Class: dnsmessage.ClassINET,
		}},
	}
	packet, err := message.Pack()
	if err != nil {
		t.Fatalf("pack servfail: %v", err)
	}
	return packet
}

func rulesWith(t *testing.T, version string, rules ...dnsrule.Rule) *dnsrule.RuleSet {
	t.Helper()
	return dnsrule.NewRuleSet(version, rules)
}

func rule(t *testing.T, id string, kind dnsrule.Kind, domain string, address string) dnsrule.Rule {
	t.Helper()
	parsed, err := netip.ParseAddr(address)
	if err != nil {
		t.Fatalf("bad address %q: %v", address, err)
	}
	return dnsrule.Rule{
		ID:      id,
		Pattern: dnsrule.Pattern{Kind: kind, Domain: domain},
		IP:      parsed,
	}
}

func TestStartRejectsNonLoopbackListener(t *testing.T) {
	if _, err := Start(Options{Listen: "0.0.0.0:0"}); err == nil {
		t.Fatal("expected a non-loopback listener to be rejected")
	}
}

func TestStartRejectsLoopbackUpstream(t *testing.T) {
	_, err := Start(Options{Listen: "127.0.0.1:0", Upstreams: []string{"127.0.0.1:5353"}})
	if err == nil {
		t.Fatal("expected a loopback upstream to be rejected")
	}
}

func TestResolveAnswersFromRule(t *testing.T) {
	upstream := answerUpstream("203.0.113.9", 30)
	rules := rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "example.com", "192.0.2.10"))

	engine := NewEngine(EngineOptions{Rules: rules, Upstream: upstream})
	response, err := engine.Resolve(context.Background(), queryPacket(t, 7, "example.com.", dnsmessage.TypeA, false))
	if err != nil {
		t.Fatalf("Resolve(): %v", err)
	}

	var message dnsmessage.Message
	if err := message.Unpack(response); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	if message.ID != 7 || !message.Response {
		t.Fatalf("response header = %+v", message.Header)
	}
	if len(message.Answers) != 1 {
		t.Fatalf("answers = %+v", message.Answers)
	}
	answer, ok := message.Answers[0].Body.(*dnsmessage.AResource)
	if !ok {
		t.Fatalf("answer body = %+v", message.Answers[0].Body)
	}
	if answer.A != [4]byte{192, 0, 2, 10} {
		t.Fatalf("answer = %v", answer.A)
	}
	if upstream.callCount() != 0 {
		t.Fatalf("upstream was queried %d times, want 0", upstream.callCount())
	}
}

func TestResolveAAAAWithoutIPv6RuleGoesUpstream(t *testing.T) {
	upstream := &fakeUpstream{respond: func(query []byte) []byte {
		return buildUpstreamResponse(query, "2001:db8::1", 30, dnsmessage.RCodeSuccess)
	}}
	rules := rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "example.com", "192.0.2.10"))

	engine := NewEngine(EngineOptions{Rules: rules, Upstream: upstream})
	if _, err := engine.Resolve(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeAAAA, false)); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if upstream.callCount() != 1 {
		t.Fatalf("upstream was queried %d times, want 1", upstream.callCount())
	}
}

func TestResolveCachesUpstreamResponse(t *testing.T) {
	upstream := answerUpstream("203.0.113.9", 30)
	engine := NewEngine(EngineOptions{Upstream: upstream})

	for index := 0; index < 3; index++ {
		if _, err := engine.Resolve(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)); err != nil {
			t.Fatalf("Resolve(): %v", err)
		}
	}
	if upstream.callCount() != 1 {
		t.Fatalf("upstream was queried %d times, want 1", upstream.callCount())
	}
}

func TestResolveCacheEntryExpires(t *testing.T) {
	now := time.Unix(0, 0)
	upstream := answerUpstream("203.0.113.9", 1)
	cache := dnscache.New(dnscache.Options{Now: func() time.Time { return now }})
	engine := NewEngine(EngineOptions{Upstream: upstream, Cache: cache})

	if _, err := engine.Resolve(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	now = now.Add(2 * time.Second)
	if _, err := engine.Resolve(context.Background(), queryPacket(t, 2, "example.com.", dnsmessage.TypeA, false)); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if upstream.callCount() != 2 {
		t.Fatalf("upstream was queried %d times, want 2", upstream.callCount())
	}
}

func TestResolveRewritesIDOnCacheHit(t *testing.T) {
	upstream := answerUpstream("203.0.113.9", 30)
	engine := NewEngine(EngineOptions{Upstream: upstream})

	if _, err := engine.Resolve(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	response, err := engine.Resolve(context.Background(), queryPacket(t, 99, "example.com.", dnsmessage.TypeA, false))
	if err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	var message dnsmessage.Message
	if err := message.Unpack(response); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	if message.ID != 99 {
		t.Fatalf("response ID = %d, want 99", message.ID)
	}
}

func TestResolveCachesNegativeResponse(t *testing.T) {
	now := time.Unix(0, 0)
	upstream := nxdomainUpstream()
	cache := dnscache.New(dnscache.Options{
		Now:         func() time.Time { return now },
		NegativeTTL: 30 * time.Second,
	})
	engine := NewEngine(EngineOptions{Upstream: upstream, Cache: cache})

	query := queryPacket(t, 1, "missing.test.", dnsmessage.TypeA, false)
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if upstream.callCount() != 1 {
		t.Fatalf("upstream was queried %d times, want 1", upstream.callCount())
	}

	// 否定应答的 TTL 比正常应答短：过了负缓存时间就要重新问上游。
	now = now.Add(31 * time.Second)
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if upstream.callCount() != 2 {
		t.Fatalf("upstream was queried %d times, want 2", upstream.callCount())
	}
}

func TestResolveUpstreamNXDOMAINIsReturned(t *testing.T) {
	upstream := nxdomainUpstream()
	engine := NewEngine(EngineOptions{Upstream: upstream})

	response, err := engine.Resolve(context.Background(), queryPacket(t, 1, "missing.test.", dnsmessage.TypeA, false))
	if err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	rcode, _, _, _, ok := parseResponseInfo(response)
	if !ok {
		t.Fatal("failed to parse the response")
	}
	if rcode != uint16(dnsmessage.RCodeNameError) {
		t.Fatalf("rcode = %d, want %d", rcode, dnsmessage.RCodeNameError)
	}
}

func TestResolveRejectsMismatchedUpstreamResponse(t *testing.T) {
	cases := []struct {
		name    string
		respond func(query []byte) []byte
	}{
		{
			name: "wrong transaction id",
			respond: func(query []byte) []byte {
				response := buildUpstreamResponse(query, "203.0.113.9", 30, dnsmessage.RCodeSuccess)
				if len(response) >= 2 {
					response[0] = response[0] ^ 0xFF
				}
				return response
			},
		},
		{
			name: "response is a query",
			respond: func(query []byte) []byte {
				return query
			},
		},
		{
			name: "response is for another name",
			respond: func(query []byte) []byte {
				other := queryPacket(t, 1, "other.test.", dnsmessage.TypeA, false)
				return buildUpstreamResponse(other, "203.0.113.9", 30, dnsmessage.RCodeSuccess)
			},
		},
		{
			name: "response is for another type",
			respond: func(query []byte) []byte {
				other := queryPacket(t, 1, "example.com.", dnsmessage.TypeAAAA, false)
				return buildUpstreamResponse(other, "203.0.113.9", 30, dnsmessage.RCodeSuccess)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &fakeUpstream{respond: tc.respond}
			engine := NewEngine(EngineOptions{Upstream: upstream})

			if _, err := engine.Resolve(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)); err == nil {
				t.Fatal("expected the mismatched response to be rejected")
			}
			if engine.Cache().Len() != 0 {
				t.Fatalf("cache holds %d entries, want 0", engine.Cache().Len())
			}
		})
	}
}

func TestResolveDoesNotCacheTruncatedResponse(t *testing.T) {
	upstream := &fakeUpstream{respond: func(query []byte) []byte {
		response := buildUpstreamResponse(query, "203.0.113.9", 30, dnsmessage.RCodeSuccess)
		// 置上截断位：上游表示“还有更多内容”，不是“无此记录”。
		if len(response) >= 3 {
			response[2] |= 0x02
		}
		return response
	}}
	engine := NewEngine(EngineOptions{Upstream: upstream})

	query := queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if upstream.callCount() != 2 {
		t.Fatalf("upstream was queried %d times, want 2 (truncated responses must not be cached)", upstream.callCount())
	}
}

func TestResolveCacheHitRewritesTTL(t *testing.T) {
	now := time.Unix(0, 0)
	upstream := answerUpstream("203.0.113.9", 300)
	cache := dnscache.New(dnscache.Options{Now: func() time.Time { return now }})
	engine := NewEngine(EngineOptions{Upstream: upstream, Cache: cache})

	query := queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	now = now.Add(100 * time.Second)

	response, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	var message dnsmessage.Message
	if err := message.Unpack(response); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	if ttl := message.Answers[0].Header.TTL; ttl != 200 {
		t.Fatalf("cached answer TTL = %d, want 200 (the remaining time)", ttl)
	}
}

func TestResolveDoesNotCacheServfail(t *testing.T) {
	upstream := servfailUpstream()
	engine := NewEngine(EngineOptions{Upstream: upstream})

	query := queryPacket(t, 1, "broken.test.", dnsmessage.TypeA, false)
	for index := 0; index < 2; index++ {
		if _, err := engine.Resolve(context.Background(), query); err != nil {
			t.Fatalf("Resolve(): %v", err)
		}
	}
	if upstream.callCount() != 2 {
		t.Fatalf("upstream was queried %d times, want 2 (SERVFAIL must not be cached)", upstream.callCount())
	}
}

func TestResolveSeparatesEDNSQueriesInCache(t *testing.T) {
	upstream := answerUpstream("203.0.113.9", 300)
	engine := NewEngine(EngineOptions{Upstream: upstream})

	// 带 EDNS0（DO 位为 1）的查询与不带的不共用缓存条目：缓存里存的是
	// 完整应答报文（含 OPT 记录），DNSSEC 请求不能拿非 DNSSEC 的应答。
	if _, err := engine.Resolve(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, true)); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if _, err := engine.Resolve(context.Background(), queryPacket(t, 2, "example.com.", dnsmessage.TypeA, false)); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if upstream.callCount() != 2 {
		t.Fatalf("upstream was queried %d times, want 2", upstream.callCount())
	}
}

func TestDefaultCacheIsBounded(t *testing.T) {
	upstream := answerUpstream("203.0.113.9", 3600)
	engine := NewEngine(EngineOptions{Upstream: upstream})

	for index := 0; index < defaultMaxCacheEntries+10; index++ {
		name := fmt.Sprintf("host-%d.test.", index)
		if _, err := engine.Resolve(context.Background(), queryPacket(t, 1, name, dnsmessage.TypeA, false)); err != nil {
			t.Fatalf("Resolve(): %v", err)
		}
	}
	if size := engine.Cache().Len(); size > defaultMaxCacheEntries {
		t.Fatalf("cache holds %d entries, want at most %d", size, defaultMaxCacheEntries)
	}
}

func TestSetRulesClearsCacheOnVersionChange(t *testing.T) {
	upstream := answerUpstream("203.0.113.9", 300)
	engine := NewEngine(EngineOptions{
		Upstream: upstream,
		Rules:    rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "example.com", "192.0.2.10")),
	})

	query := queryPacket(t, 1, "other.test.", dnsmessage.TypeA, false)
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if upstream.callCount() != 1 {
		t.Fatalf("upstream was queried %d times, want 1", upstream.callCount())
	}

	// 同一版本换规则：缓存仍然可用。
	engine.SetRules(rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "example.com", "192.0.2.11")))
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if upstream.callCount() != 1 {
		t.Fatalf("upstream was queried %d times, want 1", upstream.callCount())
	}

	// 版本变化：旧缓存必须作废。
	engine.SetRules(rulesWith(t, "v2", rule(t, "r1", dnsrule.KindExact, "example.com", "192.0.2.10")))
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if upstream.callCount() != 2 {
		t.Fatalf("upstream was queried %d times, want 2", upstream.callCount())
	}
}

func TestRuleWinsOverCachedUpstreamAnswer(t *testing.T) {
	upstream := answerUpstream("203.0.113.9", 300)
	engine := NewEngine(EngineOptions{Upstream: upstream})

	query := queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	engine.SetRules(rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "example.com", "192.0.2.10")))

	response, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	var message dnsmessage.Message
	if err := message.Unpack(response); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	answer, ok := message.Answers[0].Body.(*dnsmessage.AResource)
	if !ok {
		t.Fatalf("answer body = %+v", message.Answers[0].Body)
	}
	if answer.A != [4]byte{192, 0, 2, 10} {
		t.Fatalf("answer = %v, want the rule address", answer.A)
	}
}

func TestResolveFailsFastWhenOverloaded(t *testing.T) {
	upstream := &fakeUpstream{
		respond: func(query []byte) []byte {
			return buildUpstreamResponse(query, "203.0.113.9", 30, dnsmessage.RCodeSuccess)
		},
		block: make(chan struct{}),
	}
	engine := NewEngine(EngineOptions{Upstream: upstream, MaxConcurrent: 1})

	first := make(chan error, 1)
	go func() {
		_, err := engine.Resolve(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false))
		first <- err
	}()

	// 等第一个查询占满并发额度。
	deadline := time.Now().Add(2 * time.Second)
	for upstream.callCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	_, err := engine.Resolve(context.Background(), queryPacket(t, 2, "example.com.", dnsmessage.TypeA, false))
	if !errors.Is(err, ErrOverloaded) {
		t.Fatalf("Resolve() error = %v, want ErrOverloaded", err)
	}
	close(upstream.block)
	<-first
}

func TestResolveUpstreamTimeout(t *testing.T) {
	upstream := &fakeUpstream{err: context.DeadlineExceeded}
	engine := NewEngine(EngineOptions{Upstream: upstream, Timeout: 50 * time.Millisecond})

	if _, err := engine.Resolve(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false)); err == nil {
		t.Fatal("expected an error when the upstream fails")
	}
}

func TestResolveForwardsEDNS0(t *testing.T) {
	upstream := answerUpstream("203.0.113.9", 30)
	engine := NewEngine(EngineOptions{Upstream: upstream})

	query := queryPacket(t, 1, "example.com.", dnsmessage.TypeA, true)
	if _, err := engine.Resolve(context.Background(), query); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	forwarded := upstream.lastQuery()
	if len(forwarded) != len(query) {
		t.Fatalf("forwarded query length = %d, want %d", len(forwarded), len(query))
	}
	var parsed dnsmessage.Message
	if err := parsed.Unpack(forwarded); err != nil {
		t.Fatalf("unpack forwarded query: %v", err)
	}
	if len(parsed.Additionals) != 1 || parsed.Additionals[0].Header.Type != dnsmessage.TypeOPT {
		t.Fatalf("forwarded query additionals = %+v, want an OPT record", parsed.Additionals)
	}
}

func TestResolveRuleAnswerKeepsEDNS0(t *testing.T) {
	rules := rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "example.com", "192.0.2.10"))
	engine := NewEngine(EngineOptions{Rules: rules})

	response, err := engine.Resolve(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, true))
	if err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	var message dnsmessage.Message
	if err := message.Unpack(response); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	if len(message.Additionals) != 1 || message.Additionals[0].Header.Type != dnsmessage.TypeOPT {
		t.Fatalf("response additionals = %+v, want an OPT record", message.Additionals)
	}
}

func TestResolveNonAddressTypeGoesUpstream(t *testing.T) {
	upstream := answerUpstream("203.0.113.9", 30)
	rules := rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "example.com", "192.0.2.10"))
	engine := NewEngine(EngineOptions{Rules: rules, Upstream: upstream})

	if _, err := engine.Resolve(context.Background(), queryPacket(t, 1, "example.com.", dnsmessage.TypeMX, false)); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
	if upstream.callCount() != 1 {
		t.Fatalf("upstream was queried %d times, want 1", upstream.callCount())
	}
}

// sendUDP 只发查询不读应答：用来占住并发额度。
func sendUDP(t *testing.T, addr string, packet []byte) {
	t.Helper()
	connection, err := net.Dial("udp", addr)
	if err != nil {
		t.Errorf("dial %s: %v", addr, err)
		return
	}
	defer func() { _ = connection.Close() }()
	if _, err := connection.Write(packet); err != nil {
		t.Errorf("write query: %v", err)
	}
}

func exchangeUDP(t *testing.T, addr string, packet []byte) []byte {
	t.Helper()
	connection, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	if err := connection.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if _, err := connection.Write(packet); err != nil {
		t.Fatalf("write query: %v", err)
	}
	buffer := make([]byte, 65535)
	n, err := connection.Read(buffer)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return buffer[:n]
}

func TestServerAnswersOverUDP(t *testing.T) {
	upstream := answerUpstream("203.0.113.9", 30)
	server, err := Start(Options{
		Listen:   "127.0.0.1:0",
		Upstream: upstream,
		Rules:    rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "example.com", "192.0.2.10")),
	})
	if err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })

	response := exchangeUDP(t, server.Addr(), queryPacket(t, 42, "example.com.", dnsmessage.TypeA, false))
	var message dnsmessage.Message
	if err := message.Unpack(response); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	if message.ID != 42 || !message.Response {
		t.Fatalf("response header = %+v", message.Header)
	}
	answer, ok := message.Answers[0].Body.(*dnsmessage.AResource)
	if !ok {
		t.Fatalf("answer body = %+v", message.Answers[0].Body)
	}
	if answer.A != [4]byte{192, 0, 2, 10} {
		t.Fatalf("answer = %v", answer.A)
	}
}

// selectiveUpstream 对指定域名不回应，其余域名正常应答。
type selectiveUpstream struct {
	respond  func(query []byte) []byte
	slowName string
}

func (s *selectiveUpstream) Exchange(ctx context.Context, query []byte) ([]byte, error) {
	parsed, err := parseWireQuery(query)
	if err == nil && parsed.Question.Name.String() == s.slowName {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.respond == nil {
		return nil, errors.New("selective upstream has no response configured")
	}
	return s.respond(query), nil
}

func TestResolveTimeoutDoesNotBlockOtherQueries(t *testing.T) {
	upstream := &selectiveUpstream{
		respond: func(query []byte) []byte {
			return buildUpstreamResponse(query, "203.0.113.9", 30, dnsmessage.RCodeSuccess)
		},
		slowName: "slow.test.",
	}
	engine := NewEngine(EngineOptions{Upstream: upstream, Timeout: 50 * time.Millisecond})

	if _, err := engine.Resolve(context.Background(), queryPacket(t, 1, "slow.test.", dnsmessage.TypeA, false)); err == nil {
		t.Fatal("expected the slow query to fail")
	}
	if _, err := engine.Resolve(context.Background(), queryPacket(t, 2, "fast.test.", dnsmessage.TypeA, false)); err != nil {
		t.Fatalf("Resolve(): %v", err)
	}
}

func TestServerAnswersServfailWhenOverloaded(t *testing.T) {
	upstream := &fakeUpstream{
		respond: func(query []byte) []byte {
			return buildUpstreamResponse(query, "203.0.113.9", 30, dnsmessage.RCodeSuccess)
		},
		block: make(chan struct{}),
	}
	server, err := Start(Options{
		Listen:        "127.0.0.1:0",
		Upstream:      upstream,
		MaxConcurrent: 1,
		Timeout:       30 * time.Second,
	})
	if err != nil {
		t.Fatalf("Start(): %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })

	// 第一个查询占住并发额度（它会一直等上游）。
	go sendUDP(t, server.Addr(), queryPacket(t, 1, "example.com.", dnsmessage.TypeA, false))

	deadline := time.Now().Add(2 * time.Second)
	for upstream.callCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	response := exchangeUDP(t, server.Addr(), queryPacket(t, 2, "example.com.", dnsmessage.TypeA, false))
	var message dnsmessage.Message
	if err := message.Unpack(response); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	if message.RCode != dnsmessage.RCodeServerFailure {
		t.Fatalf("rcode = %s, want SERVFAIL", message.RCode)
	}
	close(upstream.block)
}

func TestServerCloseIsIdempotent(t *testing.T) {
	server, err := Start(Options{Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("Start(): %v", err)
	}
	if err := server.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
	if err := server.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
}

func TestServerCloseAllowsNilAfterStartupFailure(t *testing.T) {
	var server *Server
	if err := server.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
}
