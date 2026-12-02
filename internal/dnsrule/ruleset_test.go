package dnsrule

import (
	"net/netip"
	"testing"
)

func mustAddr(t *testing.T, raw string) netip.Addr {
	t.Helper()
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		t.Fatalf("bad test address %q: %v", raw, err)
	}
	return addr
}

func TestRuleSetLookupPriority(t *testing.T) {
	ruleSet := &RuleSet{
		Version: "v1",
		rules: []Rule{
			{ID: "wildcard", Pattern: Pattern{Kind: KindWildcard, Domain: "wild.test"}, IP: mustAddr(t, "192.0.2.1"), Order: 0},
			{ID: "suffix", Pattern: Pattern{Kind: KindSuffix, Domain: "example.com"}, IP: mustAddr(t, "192.0.2.2"), Order: 1},
			{ID: "suffix-long", Pattern: Pattern{Kind: KindSuffix, Domain: "cdn.example.com"}, IP: mustAddr(t, "192.0.2.3"), Order: 2},
			{ID: "exact", Pattern: Pattern{Kind: KindExact, Domain: "www.example.com"}, IP: mustAddr(t, "192.0.2.4"), Order: 3},
		},
	}

	cases := []struct {
		name   string
		query  string
		family Family
		want   string
	}{
		{"exact wins over suffix and wildcard", "www.example.com", FamilyAny, "exact"},
		{"longer suffix wins", "img.cdn.example.com", FamilyAny, "suffix-long"},
		{"suffix wins over wildcard", "other.example.com", FamilyAny, "suffix"},
		{"wildcard matches subdomains", "deep.wild.test", FamilyAny, "wildcard"},
		{"suffix beats wildcard for the same domain", "deep.other.example.com", FamilyAny, "suffix"},
		{"no match returns nothing", "example.org", FamilyAny, ""},
		{"ipv4 rule is skipped for ipv6 query", "www.example.com", FamilyIPv6, ""},
		{"ipv4 rule is used for ipv4 query", "www.example.com", FamilyIPv4, "exact"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule, ok := ruleSet.Lookup(tc.query, tc.family)
			if tc.want == "" {
				if ok {
					t.Fatalf("Lookup(%q) = %+v, want no match", tc.query, rule)
				}
				return
			}
			if !ok {
				t.Fatalf("Lookup(%q) found nothing, want %s", tc.query, tc.want)
			}
			if rule.ID != tc.want {
				t.Fatalf("Lookup(%q) = %s, want %s", tc.query, rule.ID, tc.want)
			}
		})
	}
}

func TestRuleSetLookupTieBreak(t *testing.T) {
	ruleSet := &RuleSet{
		Version: "v1",
		rules: []Rule{
			{ID: "first", Pattern: Pattern{Kind: KindExact, Domain: "example.com"}, IP: mustAddr(t, "192.0.2.1"), Order: 0},
			{ID: "second", Pattern: Pattern{Kind: KindExact, Domain: "example.com"}, IP: mustAddr(t, "192.0.2.2"), Order: 1},
		},
	}

	rule, ok := ruleSet.Lookup("example.com", FamilyAny)
	if !ok {
		t.Fatal("Lookup found nothing, want the first rule")
	}
	if rule.ID != "first" {
		t.Fatalf("Lookup = %s, want the earlier rule to win", rule.ID)
	}
}

func TestRuleSetLookupFallsBackToOtherFamily(t *testing.T) {
	ruleSet := &RuleSet{
		Version: "v1",
		rules: []Rule{
			{ID: "ipv4", Pattern: Pattern{Kind: KindExact, Domain: "example.com"}, IP: mustAddr(t, "192.0.2.1"), Order: 0},
			{ID: "ipv6", Pattern: Pattern{Kind: KindExact, Domain: "example.com"}, IP: mustAddr(t, "::1"), Order: 1},
		},
	}

	rule, ok := ruleSet.Lookup("example.com", FamilyIPv6)
	if !ok {
		t.Fatal("Lookup found nothing, want the ipv6 rule")
	}
	if rule.ID != "ipv6" {
		t.Fatalf("Lookup = %s, want the ipv6 rule", rule.ID)
	}
}

func TestRuleSetLen(t *testing.T) {
	ruleSet := &RuleSet{Version: "v1"}
	if ruleSet.Len() != 0 {
		t.Fatalf("Len() = %d, want 0", ruleSet.Len())
	}
	ruleSet.rules = append(ruleSet.rules, Rule{ID: "a"})
	if ruleSet.Len() != 1 {
		t.Fatalf("Len() = %d, want 1", ruleSet.Len())
	}
}
