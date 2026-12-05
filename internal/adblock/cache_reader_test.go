package adblock

import (
	"strings"
	"testing"
)

// 缓存读取器（parseCanonicalCache）必须与 hosts 解析器
// （ParseHostsBlocklist）逐条一致 —— 它只是省掉了每行的 Rule 结构与字段
// 切片，语义一个字都不能改。

// TestCacheReaderMatchesTheHostsParser 差分：同一份输入，两边解析出的域名
// 与错误行数必须完全一样。
func TestCacheReaderMatchesTheHostsParser(t *testing.T) {
	inputs := []string{
		"",
		"\n",
		"   \n\t\n",
		"0.0.0.0 ads.example.com",
		"0.0.0.0 ads.example.com\n",
		"0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com",
		"0.0.0.0 ads.example.com\r\n0.0.0.0 tracker.example.com\r\n",
		"# 注释行\n0.0.0.0 ads.example.com\n# 结尾注释",
		"0.0.0.0 ads.example.com # 行内注释\n",
		"0.0.0.0 a.example.com b.example.com c.example.com\n",
		"127.0.0.1 ads.example.com\n",
		"::1 ipv6.example.com\n",
		"0.0.0.0 MiXed.ExAmPlE.com\n",
		"  0.0.0.0   spaced.example.com   \n",
		"0.0.0.0\ttabbed.example.com\n",
		// 错误行
		"this is not a hosts line\n",
		"999.1.1.1 bad-ip.example.com\n",
		"0.0.0.0\n",
		"0.0.0.0 not_a_domain\n",
		"0.0.0.0 good.example.com bad..example.com\n",
		"0.0.0.0 good.example.com 0.0.0.0\n",
		"ads.example.com\n",
		// 混合
		"# header\n0.0.0.0 a.example.com\nbroken line\n0.0.0.0 b.example.com\n\n# tail\n",
		"0.0.0.0 a.example.com\n\n\n0.0.0.0 b.example.com\n",
		"0.0.0.0 dup.example.com\n0.0.0.0 dup.example.com\n",
		"0.0.0.0 -dash.example.com\n0.0.0.0 dash-.example.com\n",
		"0.0.0.0 .leading.example.com\n0.0.0.0 trailing.example.com.\n",
		"0.0.0.0 xn--bcher-kva.example.com\n",
		// 长度：两侧都必须判坏行（#139 之前只有缓存读取器判）。
		"0.0.0.0 " + strings.Repeat("a", 64) + ".example.com\n",
		"0.0.0.0 ok.example.com " + strings.Repeat("b", 64) + ".example.com\n",
	}
	for _, input := range inputs {
		want := ParseHostsBlocklist(input)
		got := parseCanonicalCache(input)
		if got.ErrorCount != want.ErrorCount {
			t.Fatalf("input %q: error count = %d, want %d", input, got.ErrorCount, want.ErrorCount)
		}
		if len(got.Domains) != len(want.Domains) {
			t.Fatalf("input %q: domains = %v, want %v", input, got.Domains, want.Domains)
		}
		for index := range want.Domains {
			if got.Domains[index] != want.Domains[index] {
				t.Fatalf("input %q: domains = %v, want %v", input, got.Domains, want.Domains)
			}
		}
	}
}

// TestCacheReaderIsStricterWhereItShouldBe 一处有意的收紧：出现时必须是
// 「报出解析错误」，而不是被悄悄接受。
//
// 域名长度（标签 ≤ 63、整体 ≤ 253）**不再是**两侧的差异：抓取侧现在也按
// RFC 1123 校验（#139），否则超长域名会被写进缓存、读回时整行丢掉。
func TestCacheReaderIsStricterWhereItShouldBe(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "non-ASCII whitespace is not a separator",
			input: "0.0.0.0\u00a0ads.example.com\n",
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			result := parseCanonicalCache(testCase.input)
			if result.ErrorCount != 1 {
				t.Fatalf("error count = %d, want 1 (the cache was edited by hand)", result.ErrorCount)
			}
			if len(result.Domains) != 0 {
				t.Fatalf("domains = %v, want none", result.Domains)
			}
		})
	}
}

// TestCacheReaderOnRenderedCache 我们自己写出去的缓存，读回来必须一字不差。
func TestCacheReaderOnRenderedCache(t *testing.T) {
	domains := []string{"ads.example.com", "a.b.tracker.example.net", "xn--bcher-kva.example.com"}
	cache := RenderCache(domains)
	result := parseCanonicalCache(cache)
	if result.ErrorCount != 0 {
		t.Fatalf("error count = %d, want 0", result.ErrorCount)
	}
	if len(result.Domains) != len(domains) {
		t.Fatalf("domains = %v, want %v", result.Domains, domains)
	}
	for index, domain := range domains {
		if result.Domains[index] != domain {
			t.Fatalf("domains = %v, want %v", result.Domains, domains)
		}
	}
}
