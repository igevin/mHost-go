package dnsrule

import (
	"errors"
	"fmt"

	"github.com/igevin/mHost-go/internal/storage"
)

// Compile 把 DNS 模式的 Profile 编译成规则集。
//
// 只有启用的 DNS Profile 参与编译；规则本身必须启用、必须带 IP。
// 带 IP 的规则是“把这个域名指向这个 IP”；不带 IP 的规则表示这个域名
// 交给上游解析，不在本地作答，编译时直接跳过（它也不该挡住别的规则）。
//
// 域名非法时跳过这条规则并把问题汇总进 error：报错而不是静默生效，
// 但一个笔误不该把整批规则一起作废——那样用户会以为规则整体没生效。
func Compile(version string, profiles []storage.Profile) (*RuleSet, error) {
	rules := make([]Rule, 0)
	var problems []error
	for _, profile := range profiles {
		if profile.Mode != storage.ModeDNS || !profile.Enabled {
			continue
		}
		for _, rule := range profile.Rules {
			if !rule.Enabled || rule.IP == nil {
				continue
			}
			for _, domain := range rule.Domains {
				pattern, err := ParsePattern(domain)
				if err != nil {
					problems = append(problems, fmt.Errorf("profile %s rule %s: %w", profile.Name, rule.ID, err))
					continue
				}
				rules = append(rules, Rule{
					ID:      rule.ID,
					Pattern: pattern,
					IP:      *rule.IP,
					Source:  profile.Name,
				})
			}
		}
	}
	return NewRuleSet(version, rules), errors.Join(problems...)
}
