package dnslifecycle

import (
	"context"
	"reflect"
	"testing"
)

// `scutil --dns` 的 resolver 列表是「系统解析器到底先问谁」的权威视图：
// networksetup 只看得到网络服务上的 DNS 列表，看不到 NetworkExtension 注册
// 的 supplemental resolver（VPN / TUN 常常就是靠它抢先）。
//
// 真机现场（macOS + stash，#154）：
//
//	resolver #1
//	  search domain[0] : stash
//	  nameserver[0] : 1.0.0.1
//	  flags    : Supplemental, Request A records
//	  order    : 101200
//
//	resolver #2
//	  nameserver[0] : 127.0.0.1
//	  flags    : Request A records, Request AAAA records
//	  order    : 200000
//
// order 小的先被问：未加域后缀限定的名字先落到 VPN 的 1.0.0.1，本应用的
// 接管等于没生效。

const preemptingResolverOutput = `resolver #1
  search domain[0] : stash
  nameserver[0] : 1.0.0.1
  flags    : Supplemental, Request A records
  order    : 101200

resolver #2
  nameserver[0] : 127.0.0.1
  flags    : Request A records, Request AAAA records
  order    : 200000
`

func TestParseSCUtilResolversReadsOrderAndNameservers(t *testing.T) {
	resolvers := parseSCUtilResolvers(preemptingResolverOutput)
	want := []SCUtilResolver{
		{Nameservers: []string{"1.0.0.1"}, SearchDomains: []string{"stash"}, Order: 101200, HasOrder: true},
		{Nameservers: []string{"127.0.0.1"}, Order: 200000, HasOrder: true},
	}
	if !reflect.DeepEqual(resolvers, want) {
		t.Fatalf("resolvers = %+v, want %+v", resolvers, want)
	}
}

func TestParseSCUtilResolversReadsSearchDomains(t *testing.T) {
	tests := []struct {
		name              string
		input             string
		wantDomain        string
		wantSearchDomains []string
	}{
		{
			name: "single search domain without scoped domain",
			input: `resolver #1
  search domain[0] : stash
  nameserver[0] : 1.0.0.1
  order    : 101400
`,
			wantDomain:        "",
			wantSearchDomains: []string{"stash"},
		},
		{
			name: "deduplicates multiple search domains preserving order",
			input: `resolver #1
  search domain[0] : stash
  search domain[1] : corp.local
  search domain[2] : stash
  nameserver[0] : 1.0.0.1
  order    : 101400
`,
			wantDomain:        "",
			wantSearchDomains: []string{"stash", "corp.local"},
		},
		{
			name: "keeps scoped domain separate from search domains",
			input: `resolver #1
  domain   : stash
  nameserver[0] : 1.0.0.1
  order    : 101401
`,
			wantDomain:        "stash",
			wantSearchDomains: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolvers := parseSCUtilResolvers(tt.input)
			if len(resolvers) != 1 {
				t.Fatalf("resolvers = %d, want 1", len(resolvers))
			}
			if resolvers[0].Domain != tt.wantDomain {
				t.Fatalf("domain = %q, want %q", resolvers[0].Domain, tt.wantDomain)
			}
			if !reflect.DeepEqual(resolvers[0].SearchDomains, tt.wantSearchDomains) {
				t.Fatalf("searchDomains = %v, want %v", resolvers[0].SearchDomains, tt.wantSearchDomains)
			}
		})
	}
}

func TestParseSCUtilResolversKeepsLocalNameservers(t *testing.T) {
	// 解析器列表里必须保留 127.0.0.1：那正是本应用自己 —— 状态卡要靠它
	// 判断「我们排第几」。上游挑选那一侧另有过滤（parseSCUtilNameservers）。
	resolvers := parseSCUtilResolvers(preemptingResolverOutput)
	if len(resolvers) != 2 {
		t.Fatalf("resolvers = %d, want 2", len(resolvers))
	}
	if !reflect.DeepEqual(resolvers[1].Nameservers, []string{"127.0.0.1"}) {
		t.Fatalf("nameservers = %v, want the local resolver to be kept", resolvers[1].Nameservers)
	}
}

func TestParseSCUtilResolversReadsTheScopedDomain(t *testing.T) {
	// `domain :` 是「这个解析器只负责这个域」；`search domain[i] :` 不是，
	// 不能把它当成限定域（issue 里的 VPN resolver 正是只有 search domain）。
	resolvers := parseSCUtilResolvers(`resolver #1
  domain : corp.example
  nameserver[0] : 10.0.0.53
  order    : 100000

resolver #2
  search domain[0] : stash
  nameserver[0] : 1.0.0.1
  order    : 101200
`)
	if len(resolvers) != 2 {
		t.Fatalf("resolvers = %d, want 2", len(resolvers))
	}
	if resolvers[0].Domain != "corp.example" {
		t.Fatalf("domain = %q, want corp.example", resolvers[0].Domain)
	}
	if resolvers[1].Domain != "" {
		t.Fatalf("domain = %q, want empty (a search domain is not a scope)", resolvers[1].Domain)
	}
}

func TestParseSCUtilResolversWithoutOrder(t *testing.T) {
	// 没报 order 的解析器不能参与优先级比较：HasOrder 为 false，调用方据此
	// 放弃「被抢先」的判断，而不是把 0 当成最高优先级。
	resolvers := parseSCUtilResolvers(`resolver #1
  nameserver[0] : 192.168.1.1
`)
	if len(resolvers) != 1 {
		t.Fatalf("resolvers = %d, want 1", len(resolvers))
	}
	if resolvers[0].HasOrder {
		t.Fatal("a resolver without an order line must not claim to have one")
	}
	if resolvers[0].Order != 0 {
		t.Fatalf("order = %d, want the zero value when it was not reported", resolvers[0].Order)
	}
}

func TestParseSCUtilResolversSkipsNonAddressNameservers(t *testing.T) {
	resolvers := parseSCUtilResolvers(`resolver #1
  nameserver[0] : not-an-address
  nameserver[1] : 9.9.9.9
`)
	if len(resolvers) != 1 {
		t.Fatalf("resolvers = %d, want 1", len(resolvers))
	}
	if !reflect.DeepEqual(resolvers[0].Nameservers, []string{"9.9.9.9"}) {
		t.Fatalf("nameservers = %v, want [9.9.9.9]", resolvers[0].Nameservers)
	}
}

func TestSCUtilResolversReadsTheResolverList(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"/usr/sbin/scutil --dns": []byte(preemptingResolverOutput),
	}}
	setup := NewNetworkSetupWithRunner(runner)

	resolvers, err := setup.SCUtilResolvers(context.Background())
	if err != nil {
		t.Fatalf("SCUtilResolvers(): %v", err)
	}
	if len(resolvers) != 2 {
		t.Fatalf("resolvers = %d, want 2", len(resolvers))
	}
	if !resolvers[0].HasOrder || resolvers[0].Order != 101200 {
		t.Fatalf("first resolver = %+v, want order 101200", resolvers[0])
	}
}

func TestParseSCUtilNameserversFallsBackWhenTheHeadersDoNotMatch(t *testing.T) {
	// 上游发现不能依赖 resolver 表头的格式：表头一旦对不上，整份上游列表
	// 会静默变空，状态卡直接报「没有上游」。对不上时退回整段扫描 nameserver
	// 行（改动前的做法）。
	servers := parseSCUtilNameservers(`DNS configuration
  nameserver[0] : 9.9.9.9
  nameserver[1] : 127.0.0.1
`)
	if !reflect.DeepEqual(servers, []string{"9.9.9.9"}) {
		t.Fatalf("servers = %v, want [9.9.9.9]", servers)
	}
}
