package dnsrule

import (
	"net/netip"
)

// Family 是查询的地址族，用于在多条同名规则里挑出能回答该查询的那条。
type Family string

const (
	// FamilyAny 不限地址族。
	FamilyAny Family = "any"
	// FamilyIPv4 只接受 IPv4 目标。
	FamilyIPv4 Family = "ipv4"
	// FamilyIPv6 只接受 IPv6 目标。
	FamilyIPv6 Family = "ipv6"
)

// Rule 是一条编译后的 DNS 规则：把某类域名指向一个 IP。
type Rule struct {
	// ID 是来源规则在 storage 里的 ID。
	ID string
	// Pattern 是域名的匹配模式。
	Pattern Pattern
	// IP 是目标地址。
	IP netip.Addr
	// Order 是规则在规则集里的先后次序，同优先级时小的先赢。
	Order int
	// Source 描述规则来自哪个 Profile，便于诊断。
	Source string
}

// RuleSet 是编译后的规则集合。规则集自带版本号：版本变化意味着规则内容
// 变化，缓存要跟着作废。
type RuleSet struct {
	Version string
	rules   []Rule
}

// NewRuleSet 用给定的规则构造规则集。rules 的顺序即 Order 的顺序。
func NewRuleSet(version string, rules []Rule) *RuleSet {
	copied := make([]Rule, len(rules))
	copy(copied, rules)
	for index := range copied {
		copied[index].Order = index
	}
	return &RuleSet{Version: version, rules: copied}
}

// Rules 返回规则集里的全部规则（副本）。
func (rs *RuleSet) Rules() []Rule {
	copied := make([]Rule, len(rs.rules))
	copy(copied, rs.rules)
	return copied
}

// Len 返回规则数量。
func (rs *RuleSet) Len() int {
	if rs == nil {
		return 0
	}
	return len(rs.rules)
}

// Lookup 找出与查询名匹配、且地址族符合要求的最佳规则。
//
// 优先级：精确 > 后缀 > 通配；同一类里域名更长（更具体）的优先；
// 完全同级时先出现的规则优先。地址族不符的规则会被跳过，因此
// “只有 A 记录”的域名在 AAAA 查询上会落到上游。
//
// 单趟扫完所有规则，不排序、不分配：每个 DNS 查询都要走这里。
func (rs *RuleSet) Lookup(name string, family Family) (Rule, bool) {
	best, matchedFamily, _ := rs.LookupWithAny(name, family)
	return best, matchedFamily
}

// LookupWithAny 单趟扫描找出与查询名匹配的最佳目标地址族规则，同时报告
// 是否存在任意地址族的匹配规则（matchedAny）。
//
// 用于 DNS 查询热路径：A/AAAA 查询在检查本地规则时顺带得知该域名是否受
// 本地规则保护，避免后续广告屏蔽阶段再遍历一遍规则集（#183）。
func (rs *RuleSet) LookupWithAny(name string, family Family) (best Rule, matchedFamily bool, matchedAny bool) {
	if rs == nil {
		return Rule{}, false, false
	}
	for _, rule := range rs.rules {
		if !rule.Pattern.Matches(name) {
			continue
		}
		matchedAny = true
		if !familyMatches(rule.IP, family) {
			continue
		}
		if !matchedFamily || moreSpecific(rule, best) {
			best, matchedFamily = rule, true
		}
	}
	return best, matchedFamily, matchedAny
}

// moreSpecific 判断 left 是否比 right 更具体（left 更该赢）。
func moreSpecific(left, right Rule) bool {
	leftRank := kindRank(left.Pattern.Kind)
	rightRank := kindRank(right.Pattern.Kind)
	if leftRank != rightRank {
		return leftRank < rightRank
	}
	if len(left.Pattern.Domain) != len(right.Pattern.Domain) {
		return len(left.Pattern.Domain) > len(right.Pattern.Domain)
	}
	return left.Order < right.Order
}

// kindRank 把匹配语义映射成优先级数值，越小越具体。
func kindRank(kind Kind) int {
	switch kind {
	case KindExact:
		return 0
	case KindSuffix:
		return 1
	case KindWildcard:
		return 2
	default:
		return 3
	}
}

// familyMatches 判断目标地址能不能回答该地址族的查询。
func familyMatches(addr netip.Addr, family Family) bool {
	if !addr.IsValid() {
		return false
	}
	unmapped := addr.Unmap()
	switch family {
	case FamilyIPv4:
		return unmapped.Is4()
	case FamilyIPv6:
		return unmapped.Is6() && !unmapped.Is4In6()
	default:
		return true
	}
}
