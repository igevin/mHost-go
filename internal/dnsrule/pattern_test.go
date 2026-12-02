package dnsrule

import "testing"

func TestParsePattern(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    Pattern
		wantErr bool
	}{
		{"exact", "example.com", Pattern{Kind: KindExact, Domain: "example.com"}, false},
		{"exact is lowercased", "EXAMPLE.com", Pattern{Kind: KindExact, Domain: "example.com"}, false},
		{"exact trims trailing dot", "example.com.", Pattern{Kind: KindExact, Domain: "example.com"}, false},
		{"suffix", ".example.com", Pattern{Kind: KindSuffix, Domain: "example.com"}, false},
		{"suffix without dot stays exact", "example.com", Pattern{Kind: KindExact, Domain: "example.com"}, false},
		{"wildcard", "*.example.com", Pattern{Kind: KindWildcard, Domain: "example.com"}, false},
		{"wildcard is lowercased", "*.EXAMPLE.com", Pattern{Kind: KindWildcard, Domain: "example.com"}, false},
		{"empty is invalid", "", Pattern{}, true},
		{"blank is invalid", "   ", Pattern{}, true},
		{"invalid characters are invalid", "exa mple.com", Pattern{}, true},
		{"only dots is invalid", "...", Pattern{}, true},
		{"leading dot only is invalid", ".", Pattern{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePattern(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParsePattern(%q) = %+v, want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParsePattern(%q): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParsePattern(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestPatternMatches(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		query   string
		want    bool
	}{
		{"exact matches itself", "example.com", "example.com", true},
		{"exact does not match subdomain", "example.com", "www.example.com", false},
		{"exact does not match parent", "www.example.com", "example.com", false},
		{"suffix matches apex", ".example.com", "example.com", true},
		{"suffix matches subdomain", ".example.com", "www.example.com", true},
		{"suffix matches deep subdomain", ".example.com", "a.b.example.com", true},
		{"suffix does not match other domain", ".example.com", "example.org", false},
		{"wildcard does not match apex", "*.example.com", "example.com", false},
		{"wildcard matches subdomain", "*.example.com", "www.example.com", true},
		{"wildcard matches deep subdomain", "*.example.com", "a.b.example.com", true},
		{"wildcard does not match other domain", "*.example.com", "www.example.org", false},
		{"query trailing dot is ignored", "example.com", "example.com.", true},
		{"query is lowercased", "www.example.com", "WWW.Example.COM", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pattern, err := ParsePattern(tc.pattern)
			if err != nil {
				t.Fatalf("ParsePattern(%q): %v", tc.pattern, err)
			}
			if got := pattern.Matches(tc.query); got != tc.want {
				t.Fatalf("pattern %q matches(%q) = %v, want %v", tc.pattern, tc.query, got, tc.want)
			}
		})
	}
}

func TestPatternString(t *testing.T) {
	cases := []struct {
		pattern string
		want    string
	}{
		{"example.com", "example.com"},
		{".example.com", ".example.com"},
		{"*.example.com", "*.example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.pattern, func(t *testing.T) {
			pattern, err := ParsePattern(tc.pattern)
			if err != nil {
				t.Fatalf("ParsePattern(%q): %v", tc.pattern, err)
			}
			if got := pattern.String(); got != tc.want {
				t.Fatalf("String() = %q, want %q", got, tc.want)
			}
		})
	}
}
