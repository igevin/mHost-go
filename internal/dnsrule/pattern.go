// Package dnsrule 实现 DNS 模式的规则模型与查询匹配。
//
// 规则来自 storage 的 DNS Profile（mode=dns）：一条 HostRule 带若干域名与
// 一个目标 IP。域名模式有三种写法，语义各不相同：
//
//	example.com    精确：只匹配域名本身
//	.example.com   后缀：匹配该域名及其任意子域
//	*.example.com  通配：匹配该域名的任意子域，不含域名本身
//
// 匹配优先级：精确 > 后缀 > 通配；同一类里更长的（更具体的）域名优先；
// 完全同级时先出现的规则优先。
package dnsrule

import (
	"fmt"
	"strings"

	"github.com/igevin/mHost-go/internal/hostsfile"
)

// Kind 是域名模式的匹配语义。
type Kind string

const (
	// KindExact 只匹配域名本身。
	KindExact Kind = "exact"
	// KindSuffix 匹配域名本身及其任意子域。
	KindSuffix Kind = "suffix"
	// KindWildcard 只匹配域名的子域，不含域名本身。
	KindWildcard Kind = "wildcard"
)

// Pattern 是解析后的域名模式。
type Pattern struct {
	Kind   Kind
	Domain string
}

// ParsePattern 解析一条规则里的域名写法，返回规范化后的模式。
// 规范化包括：去空白、转小写、去尾点、剥掉前导的 "." 或 "*."。
func ParsePattern(raw string) (Pattern, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Pattern{}, fmt.Errorf("域名模式为空")
	}
	lowered := strings.ToLower(trimmed)

	kind := KindExact
	switch {
	case strings.HasPrefix(lowered, "*."):
		kind = KindWildcard
		lowered = lowered[2:]
	case strings.HasPrefix(lowered, "."):
		kind = KindSuffix
		lowered = lowered[1:]
	}
	lowered = strings.TrimSuffix(lowered, ".")
	if !hostsfile.IsValidDomain(lowered) {
		return Pattern{}, fmt.Errorf("非法域名模式 %q", raw)
	}
	return Pattern{Kind: kind, Domain: lowered}, nil
}

// Matches 判断查询名是否命中该模式。查询名可以是 FQDN（带尾点），
// 大小写不敏感。
func (p Pattern) Matches(name string) bool {
	normalized := normalizeName(name)
	if normalized == "" {
		return false
	}
	switch p.Kind {
	case KindExact:
		return normalized == p.Domain
	case KindSuffix:
		return normalized == p.Domain || strings.HasSuffix(normalized, "."+p.Domain)
	case KindWildcard:
		return normalized != p.Domain && strings.HasSuffix(normalized, "."+p.Domain)
	default:
		return false
	}
}

// String 返回模式的原始写法，用于回显与诊断。
func (p Pattern) String() string {
	switch p.Kind {
	case KindSuffix:
		return "." + p.Domain
	case KindWildcard:
		return "*." + p.Domain
	default:
		return p.Domain
	}
}

// normalizeName 把查询名规范化成小写、无尾点的形式。
func normalizeName(name string) string {
	trimmed := strings.TrimSpace(name)
	for strings.HasSuffix(trimmed, ".") {
		trimmed = strings.TrimSuffix(trimmed, ".")
	}
	return strings.ToLower(trimmed)
}
