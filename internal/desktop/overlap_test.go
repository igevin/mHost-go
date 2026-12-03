package desktop

import (
	"strings"
	"testing"

	"github.com/igevin/mHost-go/internal/dnsprofile"
	"github.com/igevin/mHost-go/internal/dnsrule"
	"github.com/igevin/mHost-go/internal/hostsfile"
)

// 跨模式重叠（#95）：重叠判断必须考虑 DNS 的精确、后缀与通配写法，
// 不能只做字符串相等比较。

// TestHostsDomains 取出 hosts 文本里的域名。
func TestHostsDomains(t *testing.T) {
	domains := hostsDomains("127.0.0.1 a.com b.com\n# comment\n10.0.0.1 c.com\n")
	if len(domains) != 3 {
		t.Fatalf("domains = %v", domains)
	}
}

// TestDNSPatterns 取出 DNS 文本里的域名写法（保留 . 与 *. 的语义）。
func TestDNSPatterns(t *testing.T) {
	patterns := dnsPatterns("10.0.0.1 example.com .example.com *.example.com\n")
	if len(patterns) != 3 {
		t.Fatalf("patterns = %+v", patterns)
	}
	// 三种写法归一化后域名相同，靠 Kind 区分。
	wantKinds := []dnsrule.Kind{dnsrule.KindExact, dnsrule.KindSuffix, dnsrule.KindWildcard}
	if len(patterns) != len(wantKinds) {
		t.Fatalf("patterns = %+v", patterns)
	}
	for i, want := range wantKinds {
		if patterns[i].Kind != want {
			t.Fatalf("pattern %d = %v, want %v", i, patterns[i].Kind, want)
		}
	}
}

// TestOverlapBetween 用 dnsrule 的匹配语义找重叠。
func TestOverlapBetween(t *testing.T) {
	cases := []struct {
		name   string
		hosts  []string
		dns    []dnsrule.Pattern
		want   []string
		absent []string
	}{
		{
			name:  "exact overlap",
			hosts: []string{"a.com"},
			dns:   []dnsrule.Pattern{{Kind: dnsrule.KindExact, Domain: "a.com"}},
			want:  []string{"a.com"},
		},
		{
			name:  "a suffix rule covers the hosts domain",
			hosts: []string{"api.example.com"},
			dns:   []dnsrule.Pattern{{Kind: dnsrule.KindSuffix, Domain: "example.com"}},
			want:  []string{"api.example.com"},
		},
		{
			name:  "a wildcard rule covers the hosts domain",
			hosts: []string{"api.example.com"},
			dns:   []dnsrule.Pattern{{Kind: dnsrule.KindWildcard, Domain: "example.com"}},
			want:  []string{"api.example.com"},
		},
		{
			name:   "different domains do not overlap",
			hosts:  []string{"a.com"},
			dns:    []dnsrule.Pattern{{Kind: dnsrule.KindSuffix, Domain: "example.com"}},
			absent: []string{"a.com"},
		},
		{
			name:  "the suffix rule matches itself too",
			hosts: []string{"example.com"},
			dns:   []dnsrule.Pattern{{Kind: dnsrule.KindSuffix, Domain: "example.com"}},
			want:  []string{"example.com"},
		},
		{
			name:   "the wildcard rule does not match the domain itself",
			hosts:  []string{"example.com"},
			dns:    []dnsrule.Pattern{{Kind: dnsrule.KindWildcard, Domain: "example.com"}},
			absent: []string{"example.com"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := overlapBetween(testCase.hosts, testCase.dns)
			for _, want := range testCase.want {
				if !containsString(got, want) {
					t.Fatalf("overlap = %v, want it to contain %q", got, want)
				}
			}
			for _, unwanted := range testCase.absent {
				if containsString(got, unwanted) {
					t.Fatalf("overlap = %v, want it not to contain %q", got, unwanted)
				}
			}
		})
	}
}

// TestOverlapExplanation 只说清楚 Hosts 精确规则优先，不把可并存的重叠
// 说成冲突。
func TestOverlapExplanation(t *testing.T) {
	text := overlapExplanation([]string{"api.example.com"})
	if text == "" {
		t.Fatal("the explanation is empty")
	}
	if !strings.Contains(text, "Hosts") {
		t.Fatalf("the explanation does not say which one wins: %q", text)
	}
	for _, banned := range []string{"conflict", "Conflict", "error", "Error"} {
		if strings.Contains(text, banned) {
			t.Fatalf("the explanation calls an overlap a %q: %q", banned, text)
		}
	}
}

// containsString 判断列表里有没有这个字符串。
func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

var (
	_ = hostsfile.Parse
	_ = dnsprofile.Parse
)
