package dnsrule

import (
	"net/netip"
	"testing"
	"time"

	"github.com/igevin/mHost-go/internal/storage"
)

func ipPtr(t *testing.T, raw string) *netip.Addr {
	t.Helper()
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		t.Fatalf("bad test ip %q: %v", raw, err)
	}
	return &addr
}

func dnsProfile(name string, enabled bool, rules ...storage.HostRule) storage.Profile {
	return storage.Profile{
		ID:        "11111111-1111-4111-8111-111111111111",
		Name:      name,
		Enabled:   enabled,
		Protected: true,
		Tags:      []string{"dns"},
		Rules:     rules,
		Mode:      storage.ModeDNS,
		CreatedAt: time.Unix(0, 0).UTC(),
		UpdatedAt: time.Unix(0, 0).UTC(),
	}
}

func hostRule(id string, ip *netip.Addr, domains []string, enabled bool) storage.HostRule {
	return storage.HostRule{
		ID:      id,
		IP:      ip,
		Domains: domains,
		Enabled: enabled,
		Source:  storage.RuleSource{Type: "Manual"},
	}
}

func TestCompile(t *testing.T) {
	cases := []struct {
		name     string
		version  string
		profiles []storage.Profile
		wantIDs  []string
		wantErr  bool
	}{
		{
			name:    "dns profile rules are compiled",
			version: "v1",
			profiles: []storage.Profile{
				dnsProfile("lab", true, hostRule("r1", ipPtr(t, "192.0.2.1"), []string{"example.com"}, true)),
			},
			wantIDs: []string{"r1"},
		},
		{
			name:    "hosts profile is ignored",
			version: "v1",
			profiles: []storage.Profile{
				{
					ID:      "22222222-2222-4222-8222-222222222222",
					Name:    "hosts",
					Enabled: true,
					Mode:    storage.ModeHosts,
					Rules:   []storage.HostRule{hostRule("r1", ipPtr(t, "192.0.2.1"), []string{"example.com"}, true)},
				},
			},
			wantIDs: nil,
		},
		{
			name:    "disabled profile is ignored",
			version: "v1",
			profiles: []storage.Profile{
				dnsProfile("lab", false, hostRule("r1", ipPtr(t, "192.0.2.1"), []string{"example.com"}, true)),
			},
			wantIDs: nil,
		},
		{
			name:    "disabled rule is ignored",
			version: "v1",
			profiles: []storage.Profile{
				dnsProfile("lab", true, hostRule("r1", ipPtr(t, "192.0.2.1"), []string{"example.com"}, false)),
			},
			wantIDs: nil,
		},
		{
			name:    "rule without ip is ignored",
			version: "v1",
			profiles: []storage.Profile{
				dnsProfile("lab", true, hostRule("r1", nil, []string{"example.com"}, true)),
			},
			wantIDs: nil,
		},
		{
			name:    "one rule with several domains becomes several rules",
			version: "v1",
			profiles: []storage.Profile{
				dnsProfile("lab", true, hostRule("r1", ipPtr(t, "192.0.2.1"), []string{"example.com", "www.example.com"}, true)),
			},
			wantIDs: []string{"r1", "r1"},
		},
		{
			name:    "invalid domain is skipped but the other rules stay",
			version: "v1",
			profiles: []storage.Profile{
				dnsProfile("lab", true,
					hostRule("r1", ipPtr(t, "192.0.2.1"), []string{"not a domain"}, true),
					hostRule("r2", ipPtr(t, "192.0.2.2"), []string{"example.com"}, true),
				),
			},
			wantIDs: []string{"r2"},
			wantErr: true,
		},
		{
			name:    "invalid domain in disabled profile is ignored",
			version: "v1",
			profiles: []storage.Profile{
				dnsProfile("lab", false, hostRule("r1", ipPtr(t, "192.0.2.1"), []string{"not a domain"}, true)),
			},
			wantIDs: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ruleSet, err := Compile(tc.version, tc.profiles)
			if tc.wantErr && err == nil {
				t.Fatalf("Compile() = %+v, want error", ruleSet)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Compile(): %v", err)
			}
			if ruleSet == nil {
				t.Fatal("Compile() returned no rule set")
			}
			rules := ruleSet.Rules()
			if len(rules) != len(tc.wantIDs) {
				t.Fatalf("Compile() returned %d rules, want %d (%v)", len(rules), len(tc.wantIDs), tc.wantIDs)
			}
			for index, want := range tc.wantIDs {
				if rules[index].ID != want {
					t.Fatalf("rule %d id = %s, want %s", index, rules[index].ID, want)
				}
			}
			if ruleSet.Version != tc.version {
				t.Fatalf("Version = %q, want %q", ruleSet.Version, tc.version)
			}
		})
	}
}

func TestCompileKeepsProfileOrder(t *testing.T) {
	first := dnsProfile("first", true, hostRule("r1", ipPtr(t, "192.0.2.1"), []string{"a.test"}, true))
	second := dnsProfile("second", true, hostRule("r2", ipPtr(t, "192.0.2.2"), []string{"b.test"}, true))

	ruleSet, err := Compile("v1", []storage.Profile{first, second})
	if err != nil {
		t.Fatalf("Compile(): %v", err)
	}
	rules := ruleSet.Rules()
	if len(rules) != 2 {
		t.Fatalf("expected 2 rules, got %d", len(rules))
	}
	if rules[0].Source != "first" || rules[1].Source != "second" {
		t.Fatalf("sources = %q, %q; want first, second", rules[0].Source, rules[1].Source)
	}
}
