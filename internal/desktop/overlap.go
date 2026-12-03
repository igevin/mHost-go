package desktop

import (
	"fmt"
	"strings"

	"github.com/igevin/mHost-go/internal/dnsprofile"
	"github.com/igevin/mHost-go/internal/dnsrule"
	"github.com/igevin/mHost-go/internal/hostsfile"
)

// 跨模式重叠（#95）。
//
// Hosts 与 DNS 可以并存：Hosts 给精确域名，DNS 支持通配与上游转发。
// 同一个域名两边都有规则时，Hosts 的精确规则优先 —— 这不是冲突，是
// 优先级。界面按需解释这一点，不做常驻警告。

// hostsDomains 取出一段 hosts 文本里的域名。
func hostsDomains(content string) []string {
	var domains []string
	for _, rule := range hostsfile.Parse(content).Rules {
		if rule.CommentOnly || !rule.Enabled || rule.IP == nil {
			continue
		}
		domains = append(domains, rule.Domains...)
	}
	return domains
}

// dnsPatterns 取出一段 DNS 文本里的域名写法。
//
// 保留 . 与 *. 的语义：解析成 dnsrule.Pattern，后面的匹配才能按规则
// 的真实语义走。
func dnsPatterns(content string) []dnsrule.Pattern {
	var patterns []dnsrule.Pattern
	for _, rule := range dnsprofile.Parse(content).Rules {
		if rule.CommentOnly || !rule.Enabled {
			continue
		}
		for _, domain := range rule.Domains {
			pattern, err := dnsrule.ParsePattern(domain)
			if err != nil {
				continue
			}
			patterns = append(patterns, pattern)
		}
	}
	return patterns
}

// overlapBetween 找出 Hosts 域名与 DNS 规则重叠的域名。
//
// 重叠判断必须考虑 DNS 的三种写法（精确、后缀、通配）：字符串相等
// 比较会漏掉 “api.example.com” 与 “.example.com” 的关系。复用
// dnsrule.Pattern.Matches 的语义，不另写一套匹配。
func overlapBetween(hostsDomains []string, dnsPatterns []dnsrule.Pattern) []string {
	var overlapping []string
	seen := map[string]bool{}
	for _, domain := range hostsDomains {
		if seen[domain] {
			continue
		}
		for _, pattern := range dnsPatterns {
			if pattern.Matches(domain) {
				seen[domain] = true
				overlapping = append(overlapping, domain)
				break
			}
		}
	}
	return overlapping
}

// overlapExplanation 解释重叠时的优先级。
//
// 只说清楚“Hosts 的精确规则优先”，不把可并存的重叠说成冲突：两种
// 模式本来就能同时开着。
func overlapExplanation(domains []string) string {
	if len(domains) == 0 {
		return ""
	}
	shown := domains
	suffix := ""
	if len(shown) > 5 {
		shown = shown[:5]
		suffix = fmt.Sprintf(" (and %d more)", len(domains)-5)
	}
	return fmt.Sprintf("These domains are in both modes: %s%s. The Hosts rule wins for them; the DNS rules still apply to every other domain.",
		strings.Join(shown, ", "), suffix)
}
