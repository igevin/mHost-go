package dnsserver

import (
	"context"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/igevin/mHost-go/internal/adblock"
	"github.com/igevin/mHost-go/internal/dnsrule"
)

// 广告屏蔽接进查询路径：顺序是**本地规则 → 广告 → 缓存 → 上游**。
//
// 本地规则优先于广告（#155）：本地规则是用户逐条手写的明确意图，广告屏蔽
// 是批量过滤，不能盖住明确意图。
//
// 与源项目的另一处有意差别：源项目「先查缓存、再判广告」，所以一个在开启
// 屏蔽之前被缓存的域名，在 TTL 内仍会返回旧答案 —— 用户看到的是「我明明
// 开了屏蔽，广告还在」。本项目先判广告：内存里的后缀匹配很便宜，换来
// 「开了就立刻生效」。

// newAdBlockEngine 建一个已启用的广告屏蔽引擎。
func newAdBlockEngine(rules adblock.Rules) *adblock.Engine {
	engine := adblock.NewEngine()
	engine.Apply(rules, true)
	return engine
}

// parseAnswer 把应答解出来，方便断言。
func parseAnswer(t *testing.T, packet []byte) dnsmessage.Message {
	t.Helper()
	var message dnsmessage.Message
	if err := message.Unpack(packet); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	return message
}

// TestAdBlockZeroAddressHit 命中 0.0.0.0 源：解析到 0.0.0.0，TTL 用本地
// 规则的 TTL。
func TestAdBlockZeroAddressHit(t *testing.T) {
	upstream := answerUpstream("203.0.113.10", 300)
	engine := NewEngine(EngineOptions{Upstream: upstream, RuleTTL: 60})
	engine.SetAdBlock(newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}))

	query := queryPacket(t, 0x1234, "ads.example.com.", dnsmessage.TypeA, false)
	response, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	message := parseAnswer(t, response)
	if message.Header.RCode != dnsmessage.RCodeSuccess {
		t.Fatalf("rcode = %v, want success", message.Header.RCode)
	}
	if len(message.Answers) != 1 {
		t.Fatalf("answers = %d, want 1", len(message.Answers))
	}
	answer := message.Answers[0]
	if answer.Header.Type != dnsmessage.TypeA {
		t.Fatalf("answer type = %v", answer.Header.Type)
	}
	if answer.Header.TTL != 60 {
		t.Fatalf("ttl = %d, want the local rule TTL", answer.Header.TTL)
	}
	body, ok := answer.Body.(*dnsmessage.AResource)
	if !ok {
		t.Fatalf("answer body = %T", answer.Body)
	}
	if netip.AddrFrom4(body.A) != netip.MustParseAddr("0.0.0.0") {
		t.Fatalf("answer = %v, want 0.0.0.0", netip.AddrFrom4(body.A))
	}
	if upstream.callCount() != 0 {
		t.Fatal("a blocked domain must not reach the upstream")
	}
}

// TestAdBlockNXDomainHit 命中 NXDOMAIN 源：返回 NXDOMAIN。
func TestAdBlockNXDomainHit(t *testing.T) {
	upstream := answerUpstream("203.0.113.10", 300)
	engine := NewEngine(EngineOptions{Upstream: upstream})
	engine.SetAdBlock(newAdBlockEngine(adblock.Rules{NXDomain: []string{"tracker.example.com"}}))

	query := queryPacket(t, 1, "tracker.example.com.", dnsmessage.TypeA, false)
	response, err := engine.Resolve(context.Background(), query)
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
	if upstream.callCount() != 0 {
		t.Fatal("a blocked domain must not reach the upstream")
	}
}

// TestAdBlockSuffixMatch 子域名命中父级规则。
func TestAdBlockSuffixMatch(t *testing.T) {
	upstream := answerUpstream("203.0.113.10", 300)
	engine := NewEngine(EngineOptions{Upstream: upstream})
	engine.SetAdBlock(newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"example.com"}}))

	for _, name := range []string{"example.com", "ads.example.com", "a.b.c.example.com"} {
		query := queryPacket(t, 1, name+".", dnsmessage.TypeA, false)
		response, err := engine.Resolve(context.Background(), query)
		if err != nil {
			t.Fatalf("resolve %s: %v", name, err)
		}
		message := parseAnswer(t, response)
		if len(message.Answers) != 1 {
			t.Fatalf("%s: answers = %d, want the blocked answer", name, len(message.Answers))
		}
	}
	// 不按标签边界的不算命中。
	query := queryPacket(t, 1, "notexample.com.", dnsmessage.TypeA, false)
	response, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	message := parseAnswer(t, response)
	if len(message.Answers) != 1 {
		t.Fatalf("answers = %d", len(message.Answers))
	}
	if body, ok := message.Answers[0].Body.(*dnsmessage.AResource); !ok || netip.AddrFrom4(body.A) != netip.MustParseAddr("203.0.113.10") {
		t.Fatalf("answer = %+v, want the upstream answer", message.Answers[0])
	}
}

// TestAdBlockWhitelistHit 白名单命中：放行，且不计入拦截计数。
func TestAdBlockWhitelistHit(t *testing.T) {
	upstream := answerUpstream("203.0.113.10", 300)
	engine := NewEngine(EngineOptions{Upstream: upstream})
	adBlock := newAdBlockEngine(adblock.Rules{
		ZeroAddress: []string{"ads.example.com"},
		Whitelist:   []string{"example.com"},
	})
	engine.SetAdBlock(adBlock)

	query := queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeA, false)
	response, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	message := parseAnswer(t, response)
	if len(message.Answers) != 1 {
		t.Fatalf("answers = %d", len(message.Answers))
	}
	body, ok := message.Answers[0].Body.(*dnsmessage.AResource)
	if !ok || netip.AddrFrom4(body.A) != netip.MustParseAddr("203.0.113.10") {
		t.Fatalf("answer = %+v, want the upstream answer", message.Answers[0])
	}
	stats := adBlock.Stats()
	if stats.HitsWhitelist != 1 {
		t.Fatalf("whitelist hits = %d, want 1", stats.HitsWhitelist)
	}
	if stats.HitsZeroAddress != 0 || stats.HitsNXDomain != 0 || stats.Misses != 0 {
		t.Fatalf("stats = %+v, a whitelist hit must not count as a block or a miss", stats)
	}
}

// TestAdBlockNXDomainWinsOverZeroAddress 同一个域名同时命中两套规则：
// 按 NXDOMAIN 走。
func TestAdBlockNXDomainWinsOverZeroAddress(t *testing.T) {
	upstream := answerUpstream("203.0.113.10", 300)
	engine := NewEngine(EngineOptions{Upstream: upstream})
	engine.SetAdBlock(newAdBlockEngine(adblock.Rules{
		ZeroAddress: []string{"both.example.com"},
		NXDomain:    []string{"both.example.com"},
	}))

	query := queryPacket(t, 1, "both.example.com.", dnsmessage.TypeA, false)
	response, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if message := parseAnswer(t, response); message.Header.RCode != dnsmessage.RCodeNameError {
		t.Fatalf("rcode = %v, want NXDOMAIN", message.Header.RCode)
	}
}

// TestAdBlockFamilyMismatchIsNXDomain AAAA 查询命中 IPv4 规则：回 NXDOMAIN，
// 不是「NoError + 空答案」。
//
// 「NoError + 空答案」在 RFC 2308 语义里是「名字存在但没有这个类型的
// 记录」，客户端会继续去别处解析 —— 屏蔽意图被完全绕开。
func TestAdBlockFamilyMismatchIsNXDomain(t *testing.T) {
	upstream := answerUpstream("2001:db8::1", 300)
	engine := NewEngine(EngineOptions{Upstream: upstream})
	engine.SetAdBlock(newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}))

	query := queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeAAAA, false)
	response, err := engine.Resolve(context.Background(), query)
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
	if upstream.callCount() != 0 {
		t.Fatal("a blocked domain must not reach the upstream")
	}
}

// TestAdBlockDisabled 关闭广告屏蔽：完全不拦截，行为与改动前一致。
func TestAdBlockDisabled(t *testing.T) {
	tests := []struct {
		name  string
		apply func(*Engine)
	}{
		{name: "no engine attached", apply: func(*Engine) {}},
		{
			name: "engine disabled",
			apply: func(engine *Engine) {
				blocked := adblock.NewEngine()
				blocked.Apply(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}, false)
				engine.SetAdBlock(blocked)
			},
		},
		{
			name: "engine removed again",
			apply: func(engine *Engine) {
				engine.SetAdBlock(newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}))
				engine.SetAdBlock(nil)
			},
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			upstream := answerUpstream("203.0.113.10", 300)
			engine := NewEngine(EngineOptions{Upstream: upstream})
			testCase.apply(engine)

			query := queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeA, false)
			response, err := engine.Resolve(context.Background(), query)
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			message := parseAnswer(t, response)
			if len(message.Answers) != 1 {
				t.Fatalf("answers = %d", len(message.Answers))
			}
			body, ok := message.Answers[0].Body.(*dnsmessage.AResource)
			if !ok || netip.AddrFrom4(body.A) != netip.MustParseAddr("203.0.113.10") {
				t.Fatalf("answer = %+v, want the upstream answer", message.Answers[0])
			}
			if upstream.callCount() != 1 {
				t.Fatalf("upstream calls = %d, want 1", upstream.callCount())
			}
		})
	}
}

// TestLocalRulesTakePrecedenceOverAdBlock 本地 DNS 规则优先于广告屏蔽。
//
// 本地规则是用户**逐条手写的明确意图**，广告屏蔽是批量过滤：批量过滤盖住
// 明确意图时用户无从察觉（#155）。一条本地规则相当于「带地址的白名单」——
// 广告屏蔽对这个域名不再生效，这是显式的语义选择。
func TestLocalRulesTakePrecedenceOverAdBlock(t *testing.T) {
	tests := []struct {
		name     string
		local    dnsrule.Rule
		blocked  adblock.Rules
		question string
		want     string
	}{
		{
			name:     "exact local rule vs ad block rule for the same name",
			local:    rule(t, "r1", dnsrule.KindExact, "ads.example.com", "10.0.0.1"),
			blocked:  adblock.Rules{ZeroAddress: []string{"ads.example.com"}},
			question: "ads.example.com.",
			want:     "10.0.0.1",
		},
		{
			// 真机现场：来源里有 dns.com，用户手写 127.0.0.1 test3.dns.com。
			// 广告屏蔽按后缀匹配，会把这条手写规则盖成 NXDOMAIN。
			name:     "exact local rule vs suffix ad block rule",
			local:    rule(t, "r1", dnsrule.KindExact, "test3.dns.com", "127.0.0.1"),
			blocked:  adblock.Rules{NXDomain: []string{"dns.com"}},
			question: "test3.dns.com.",
			want:     "127.0.0.1",
		},
		{
			name:     "suffix local rule vs ad block rule",
			local:    rule(t, "r1", dnsrule.KindSuffix, "example.com", "10.0.0.2"),
			blocked:  adblock.Rules{ZeroAddress: []string{"ads.example.com"}},
			question: "ads.example.com.",
			want:     "10.0.0.2",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			upstream := answerUpstream("203.0.113.10", 300)
			engine := NewEngine(EngineOptions{Upstream: upstream, Rules: rulesWith(t, "v1", test.local)})
			engine.SetAdBlock(newAdBlockEngine(test.blocked))

			query := queryPacket(t, 1, test.question, dnsmessage.TypeA, false)
			response, err := engine.Resolve(context.Background(), query)
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			message := parseAnswer(t, response)
			if message.Header.RCode != dnsmessage.RCodeSuccess {
				t.Fatalf("rcode = %v, want the local rule to answer", message.Header.RCode)
			}
			if len(message.Answers) != 1 {
				t.Fatalf("answers = %d, want the local rule answer", len(message.Answers))
			}
			body, ok := message.Answers[0].Body.(*dnsmessage.AResource)
			if !ok || netip.AddrFrom4(body.A) != netip.MustParseAddr(test.want) {
				t.Fatalf("answer = %+v, want the local rule answer (%s), not the ad block answer", message.Answers[0], test.want)
			}
			if upstream.callCount() != 0 {
				t.Fatal("a locally answered domain must not reach the upstream")
			}
		})
	}
}

// TestAdBlockTakesPrecedenceOverTheCache 开启屏蔽后，之前缓存过的广告
// 域名立刻被拦截 —— 这是「先判广告、再查缓存」的核心价值。
func TestAdBlockTakesPrecedenceOverTheCache(t *testing.T) {
	upstream := answerUpstream("203.0.113.10", 300)
	engine := NewEngine(EngineOptions{Upstream: upstream})

	query := queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeA, false)
	first, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("first resolve: %v", err)
	}
	if len(parseAnswer(t, first).Answers) != 1 {
		t.Fatal("the first answer should come from the upstream")
	}
	if upstream.callCount() != 1 {
		t.Fatalf("upstream calls = %d, want 1", upstream.callCount())
	}

	// 现在开启屏蔽：同一个域名必须立刻被拦，不再走缓存。
	engine.SetAdBlock(newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}))
	second, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("second resolve: %v", err)
	}
	message := parseAnswer(t, second)
	if len(message.Answers) != 1 {
		t.Fatalf("answers = %d", len(message.Answers))
	}
	body, ok := message.Answers[0].Body.(*dnsmessage.AResource)
	if !ok || netip.AddrFrom4(body.A) != netip.MustParseAddr("0.0.0.0") {
		t.Fatalf("answer = %+v, want 0.0.0.0", message.Answers[0])
	}
	if upstream.callCount() != 1 {
		t.Fatalf("upstream calls = %d: the cached answer must not be served", upstream.callCount())
	}
}

// TestAdBlockAnswersAreNotCached 广告屏蔽的应答不进缓存：关掉之后域名
// 立刻恢复解析，不会被自己拦出来的应答拖住。
func TestAdBlockAnswersAreNotCached(t *testing.T) {
	upstream := answerUpstream("203.0.113.10", 300)
	engine := NewEngine(EngineOptions{Upstream: upstream})
	adBlock := newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"ads.example.com"}})
	engine.SetAdBlock(adBlock)

	query := queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeA, false)
	blocked, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if body, ok := parseAnswer(t, blocked).Answers[0].Body.(*dnsmessage.AResource); !ok || netip.AddrFrom4(body.A) != netip.MustParseAddr("0.0.0.0") {
		t.Fatalf("answer = %+v, want 0.0.0.0", parseAnswer(t, blocked).Answers[0])
	}

	// 关掉：同一个域名必须走到上游。
	adBlock.Apply(adblock.Rules{}, false)
	restored, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("resolve after disabling: %v", err)
	}
	body, ok := parseAnswer(t, restored).Answers[0].Body.(*dnsmessage.AResource)
	if !ok || netip.AddrFrom4(body.A) != netip.MustParseAddr("203.0.113.10") {
		t.Fatalf("answer = %+v, want the upstream answer", parseAnswer(t, restored).Answers[0])
	}
}

// TestAdBlockIgnoresOtherQueryTypes 只有 A/AAAA/HTTPS/SVCB 走广告屏蔽：
// MX/TXT 等其他类型照常透传上游。
func TestAdBlockIgnoresOtherQueryTypes(t *testing.T) {
	for _, queryType := range []dnsmessage.Type{dnsmessage.TypeMX, dnsmessage.TypeTXT} {
		upstream := answerUpstream("203.0.113.10", 300)
		engine := NewEngine(EngineOptions{Upstream: upstream})
		engine.SetAdBlock(newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}))

		query := queryPacket(t, 1, "ads.example.com.", queryType, false)
		response, err := engine.Resolve(context.Background(), query)
		if err != nil {
			t.Fatalf("resolve %v: %v", queryType, err)
		}
		if parseAnswer(t, response).Header.RCode == dnsmessage.RCodeNameError {
			t.Fatalf("a %v query must not be answered with NXDOMAIN by the ad blocker", queryType)
		}
		if upstream.callCount() != 1 {
			t.Fatalf("%v upstream calls = %d, want the query to be forwarded", queryType, upstream.callCount())
		}
	}
}

// TestAdBlockBlocksHTTPSAndSVCB 现代 macOS / 浏览器会并发查 HTTPS(65)/SVCB(64)
// 记录（可能带 ipv4hint/ipv6hint 绕过 A/AAAA 拦截或泄露查询给上游），
// 命中广告规则时必须一并拦截并返回带短 TTL SOA 的 NXDOMAIN（#183）。
func TestAdBlockBlocksHTTPSAndSVCB(t *testing.T) {
	const (
		typeSVCB  = dnsmessage.Type(64)
		typeHTTPS = dnsmessage.Type(65)
	)
	tests := []struct {
		name      string
		rules     adblock.Rules
		question  string
		queryType dnsmessage.Type
	}{
		{
			name:      "zero_address blocks HTTPS",
			rules:     adblock.Rules{ZeroAddress: []string{"ads.example.com"}},
			question:  "ads.example.com.",
			queryType: typeHTTPS,
		},
		{
			name:      "zero_address blocks SVCB",
			rules:     adblock.Rules{ZeroAddress: []string{"ads.example.com"}},
			question:  "ads.example.com.",
			queryType: typeSVCB,
		},
		{
			name:      "nxdomain blocks HTTPS",
			rules:     adblock.Rules{NXDomain: []string{"tracker.example.com"}},
			question:  "tracker.example.com.",
			queryType: typeHTTPS,
		},
		{
			name:      "nxdomain blocks SVCB",
			rules:     adblock.Rules{NXDomain: []string{"tracker.example.com"}},
			question:  "tracker.example.com.",
			queryType: typeSVCB,
		},
		{
			name:      "suffix rule blocks subdomain HTTPS",
			rules:     adblock.Rules{ZeroAddress: []string{"example.com"}},
			question:  "cdn.ads.example.com.",
			queryType: typeHTTPS,
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			upstream := answerUpstream("203.0.113.10", 300)
			engine := NewEngine(EngineOptions{Upstream: upstream})
			engine.SetAdBlock(newAdBlockEngine(testCase.rules))

			query := queryPacket(t, 0x2026, testCase.question, testCase.queryType, true)
			response, err := engine.Resolve(context.Background(), query)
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
			if soa := findSOA(t, message); soa == nil || soa.MinTTL != syntheticNegativeTTL {
				t.Fatalf("soa = %+v, want short SOA (%ds)", soa, syntheticNegativeTTL)
			}
			if upstream.callCount() != 0 {
				t.Fatal("a blocked HTTPS/SVCB query must not reach the upstream")
			}
		})
	}
}

// TestAdBlockHTTPSAndSVCBRespectWhitelistAndLocalRules 白名单与本地 DNS 规则
// 同样优先于广告屏蔽：即使本地规则只有 IPv4，该域名的 AAAA/HTTPS/SVCB 也不该
// 被广告屏蔽错杀成 NXDOMAIN（#183）。
func TestAdBlockHTTPSAndSVCBRespectWhitelistAndLocalRules(t *testing.T) {
	const (
		typeSVCB  = dnsmessage.Type(64)
		typeHTTPS = dnsmessage.Type(65)
	)
	tests := []struct {
		name      string
		local     *dnsrule.RuleSet
		rules     adblock.Rules
		question  string
		queryType dnsmessage.Type
	}{
		{
			name:      "whitelisted HTTPS passes through",
			rules:     adblock.Rules{ZeroAddress: []string{"ads.example.com"}, Whitelist: []string{"ads.example.com"}},
			question:  "ads.example.com.",
			queryType: typeHTTPS,
		},
		{
			name:      "whitelisted SVCB passes through",
			rules:     adblock.Rules{NXDomain: []string{"ads.example.com"}, Whitelist: []string{"example.com"}},
			question:  "ads.example.com.",
			queryType: typeSVCB,
		},
		{
			name:      "IPv4 local rule protects HTTPS from adblock",
			local:     rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "ads.example.com", "127.0.0.1")),
			rules:     adblock.Rules{NXDomain: []string{"example.com"}},
			question:  "ads.example.com.",
			queryType: typeHTTPS,
		},
		{
			name:      "IPv4 local rule protects SVCB from adblock",
			local:     rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "ads.example.com", "127.0.0.1")),
			rules:     adblock.Rules{ZeroAddress: []string{"ads.example.com"}},
			question:  "ads.example.com.",
			queryType: typeSVCB,
		},
		{
			name:      "IPv4 local rule protects AAAA from adblock",
			local:     rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "ads.example.com", "127.0.0.1")),
			rules:     adblock.Rules{ZeroAddress: []string{"ads.example.com"}},
			question:  "ads.example.com.",
			queryType: dnsmessage.TypeAAAA,
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			upstream := &fakeUpstream{respond: func(query []byte) []byte {
				return buildUpstreamResponse(query, "203.0.113.10", 300, dnsmessage.RCodeSuccess)
			}}
			engine := NewEngine(EngineOptions{Upstream: upstream, Rules: testCase.local})
			adBlock := newAdBlockEngine(testCase.rules)
			engine.SetAdBlock(adBlock)

			query := queryPacket(t, 1, testCase.question, testCase.queryType, false)
			response, err := engine.Resolve(context.Background(), query)
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if rcode := parseAnswer(t, response).Header.RCode; rcode != dnsmessage.RCodeSuccess {
				t.Fatalf("rcode = %v, want upstream success", rcode)
			}
			if upstream.callCount() != 1 {
				t.Fatalf("upstream calls = %d, want 1", upstream.callCount())
			}
			stats := adBlock.Stats()
			if stats.HitsZeroAddress != 0 || stats.HitsNXDomain != 0 {
				t.Fatalf("stats = %+v, want zero block hits", stats)
			}
		})
	}
}

// TestAdBlockPreservesEDNS 应答要带上客户端的 EDNS0（与规则应答一致）。
func TestAdBlockPreservesEDNS(t *testing.T) {
	engine := NewEngine(EngineOptions{Upstream: answerUpstream("203.0.113.10", 300)})
	engine.SetAdBlock(newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}))

	query := queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeA, true)
	response, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	message := parseAnswer(t, response)
	found := false
	for _, additional := range message.Additionals {
		if additional.Header.Type == dnsmessage.TypeOPT {
			found = true
		}
	}
	if !found {
		t.Fatal("the OPT record must be echoed back")
	}
}

// TestAdBlockEngineSwapUnderLoad 热加载过程中并发查询：每次查询看到的都是
// 完整的一套规则（配合 -race）。
func TestAdBlockEngineSwapUnderLoad(t *testing.T) {
	engine := NewEngine(EngineOptions{Upstream: answerUpstream("203.0.113.10", 300)})
	blocked := adblock.NewEngine()
	blocked.Apply(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}, true)
	engine.SetAdBlock(blocked)

	var stop atomic.Bool
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		for !stop.Load() {
			blocked.Apply(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}, true)
			blocked.Apply(adblock.Rules{}, false)
		}
	}()
	query := queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeA, false)
	for reader := 0; reader < 4; reader++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for !stop.Load() {
				response, err := engine.Resolve(context.Background(), query)
				if err != nil {
					t.Errorf("resolve: %v", err)
					return
				}
				message := parseAnswer(t, response)
				// 两种合法结果：被拦（0.0.0.0）或放行（上游地址）。
				if len(message.Answers) != 1 {
					t.Errorf("answers = %d", len(message.Answers))
					return
				}
				body, ok := message.Answers[0].Body.(*dnsmessage.AResource)
				if !ok {
					t.Errorf("body = %T", message.Answers[0].Body)
					return
				}
				address := netip.AddrFrom4(body.A)
				if address != netip.MustParseAddr("0.0.0.0") && address != netip.MustParseAddr("203.0.113.10") {
					t.Errorf("unexpected answer %v", address)
					return
				}
			}
		}()
	}
	for i := 0; i < 5000; i++ {
		if _, err := engine.Resolve(context.Background(), query); err != nil {
			t.Fatalf("resolve: %v", err)
		}
	}
	stop.Store(true)
	wait.Wait()
}

// TestAdBlockWithNoUpstream 广告屏蔽命中时不需要上游：没有上游也照样拦。
func TestAdBlockWithNoUpstream(t *testing.T) {
	engine := NewEngine(EngineOptions{})
	engine.SetAdBlock(newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}))

	query := queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeA, false)
	response, err := engine.Resolve(context.Background(), query)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	message := parseAnswer(t, response)
	if len(message.Answers) != 1 {
		t.Fatalf("answers = %d", len(message.Answers))
	}
	body, ok := message.Answers[0].Body.(*dnsmessage.AResource)
	if !ok || netip.AddrFrom4(body.A) != netip.MustParseAddr("0.0.0.0") {
		t.Fatalf("answer = %+v, want 0.0.0.0", message.Answers[0])
	}
}

// TestServerStartsWithAdBlock 服务启动时就能带上广告屏蔽：没有「服务已经
// 在跑、规则还没装进去」的漏拦空窗。
func TestServerStartsWithAdBlock(t *testing.T) {
	adBlock := newAdBlockEngine(adblock.Rules{ZeroAddress: []string{"ads.example.com"}})
	server, err := Start(Options{
		Listen:  "127.0.0.1:0",
		AdBlock: adBlock,
		Upstream: &fakeUpstream{respond: func(query []byte) []byte {
			return buildUpstreamResponse(query, "203.0.113.10", 300, dnsmessage.RCodeSuccess)
		}},
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = server.Close() }()

	if server.Engine().AdBlock() != adBlock {
		t.Fatal("the server must start with the ad block engine attached")
	}
	response, err := server.Engine().Resolve(context.Background(),
		queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeA, false))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	message := parseAnswer(t, response)
	if len(message.Answers) != 1 {
		t.Fatalf("answers = %d", len(message.Answers))
	}
	body, ok := message.Answers[0].Body.(*dnsmessage.AResource)
	if !ok || netip.AddrFrom4(body.A) != netip.MustParseAddr("0.0.0.0") {
		t.Fatalf("answer = %+v, want 0.0.0.0", message.Answers[0])
	}

	// 热替换：换成 nil 之后不再拦。
	server.SetAdBlock(nil)
	response, err = server.Engine().Resolve(context.Background(),
		queryPacket(t, 1, "ads.example.com.", dnsmessage.TypeA, false))
	if err != nil {
		t.Fatalf("resolve after removing the engine: %v", err)
	}
	body, ok = parseAnswer(t, response).Answers[0].Body.(*dnsmessage.AResource)
	if !ok || netip.AddrFrom4(body.A) != netip.MustParseAddr("203.0.113.10") {
		t.Fatalf("answer = %+v, want the upstream answer", parseAnswer(t, response).Answers[0])
	}
}

// TestAdBlockRecordsActivityEvents 验证 DNS 查询路径会把拦截与白名单放行记入
// 内存环形日志，含准确记录类型与命中的父级规则；普通放行与本地规则命中不污染日志（#186）。
func TestAdBlockRecordsActivityEvents(t *testing.T) {
	upstream := &fakeUpstream{respond: func(query []byte) []byte {
		return buildUpstreamResponse(query, "203.0.113.10", 300, dnsmessage.RCodeSuccess)
	}}
	adBlock := newAdBlockEngine(adblock.Rules{
		ZeroAddress: []string{"ads.example.com"},
		NXDomain:    []string{"tracker.example.net"},
		Whitelist:   []string{"safe.ads.example.com"},
	})
	engine := NewEngine(EngineOptions{
		Upstream: upstream,
		Rules:    rulesWith(t, "v1", rule(t, "r1", dnsrule.KindExact, "local.ads.example.com", "127.0.0.1")),
		AdBlock:  adBlock,
	})

	queries := []struct {
		domain string
		qtype  dnsmessage.Type
	}{
		{"pixel.ads.example.com.", dnsmessage.TypeA},
		{"pixel.ads.example.com.", dnsmessage.TypeAAAA},
		{"cdn.tracker.example.net.", typeHTTPS},
		{"cdn.tracker.example.net.", typeSVCB},
		{"app.safe.ads.example.com.", dnsmessage.TypeA},
		// 普通未命中与本地规则命中不应写入广告屏蔽活动日志。
		{"normal.example.org.", dnsmessage.TypeA},
		{"local.ads.example.com.", dnsmessage.TypeA},
	}
	for i, q := range queries {
		packet := queryPacket(t, uint16(i+1), q.domain, q.qtype, false)
		if _, err := engine.Resolve(context.Background(), packet); err != nil {
			t.Fatalf("resolve %s (%v): %v", q.domain, q.qtype, err)
		}
	}

	events := adBlock.RecentActivity()
	if len(events) != 5 {
		t.Fatalf("len(RecentActivity) = %d, want 5: %+v", len(events), events)
	}
	// 最新在前：whitelist → SVCB → HTTPS → AAAA → A
	want := []struct {
		domain string
		qtype  string
		action adblock.Action
		reason adblock.Reason
		rule   string
	}{
		{"app.safe.ads.example.com", "A", adblock.ActionNone, adblock.ReasonWhitelist, "safe.ads.example.com"},
		{"cdn.tracker.example.net", "SVCB", adblock.ActionNXDomain, adblock.ReasonNXDomain, "tracker.example.net"},
		{"cdn.tracker.example.net", "HTTPS", adblock.ActionNXDomain, adblock.ReasonNXDomain, "tracker.example.net"},
		{"pixel.ads.example.com", "AAAA", adblock.ActionZeroAddress, adblock.ReasonZeroAddress, "ads.example.com"},
		{"pixel.ads.example.com", "A", adblock.ActionZeroAddress, adblock.ReasonZeroAddress, "ads.example.com"},
	}
	for i, w := range want {
		got := events[i]
		if got.Domain != w.domain || got.QueryType != w.qtype || got.Action != w.action || got.Reason != w.reason || got.MatchedRule != w.rule {
			t.Fatalf("events[%d] = %+v, want %+v", i, got, w)
		}
		if got.Time.IsZero() {
			t.Fatalf("events[%d].Time is zero", i)
		}
	}
}

// BenchmarkResolveWithAdBlock 记录广告屏蔽在查询路径上的开销。
//
// 只是把数字摆出来（不设门槛）：关着时应该与不接广告屏蔽一样；开着时多出
// 一次后缀匹配与一个查询名字符串。
func BenchmarkResolveWithAdBlock(b *testing.B) {
	upstream := answerUpstream("203.0.113.10", 300)
	blocked := adblock.NewEngine()
	blocked.Apply(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}, true)
	disabled := adblock.NewEngine()
	disabled.Apply(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}, false)

	cases := []struct {
		name   string
		attach *adblock.Engine
	}{
		{name: "not_attached"},
		{name: "disabled", attach: disabled},
		{name: "enabled", attach: blocked},
	}
	for _, benchCase := range cases {
		b.Run(benchCase.name, func(b *testing.B) {
			engine := NewEngine(EngineOptions{Upstream: upstream})
			engine.SetAdBlock(benchCase.attach)
			query := benchQueryPacket(b, 1, "untouched.example.com.", dnsmessage.TypeA)
			// 先跑一次把缓存填上，量的是缓存命中路径。
			if _, err := engine.Resolve(context.Background(), query); err != nil {
				b.Fatalf("resolve: %v", err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := engine.Resolve(context.Background(), query); err != nil {
					b.Fatalf("resolve: %v", err)
				}
			}
		})
	}
}

// benchQueryPacket 是基准测试用的查询报文构造（queryPacket 要 *testing.T）。
func benchQueryPacket(b *testing.B, id uint16, name string, queryType dnsmessage.Type) []byte {
	b.Helper()
	message := dnsmessage.Message{
		Header: dnsmessage.Header{ID: id, RecursionDesired: true},
		Questions: []dnsmessage.Question{{
			Name:  dnsmessage.MustNewName(name),
			Type:  queryType,
			Class: dnsmessage.ClassINET,
		}},
	}
	packet, err := message.Pack()
	if err != nil {
		b.Fatalf("pack query: %v", err)
	}
	return packet
}
