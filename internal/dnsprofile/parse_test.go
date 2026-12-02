package dnsprofile

import (
	"net/netip"
	"testing"
)

func TestParseReadsIPAndDomains(t *testing.T) {
	result := Parse("1.2.3.4 example.com www.example.com\n")
	if len(result.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", result.Errors)
	}
	if len(result.Rules) != 1 {
		t.Fatalf("rules = %d, want 1", len(result.Rules))
	}
	rule := result.Rules[0]
	if rule.IP != netip.MustParseAddr("1.2.3.4") {
		t.Fatalf("ip = %v", rule.IP)
	}
	if len(rule.Domains) != 2 || rule.Domains[0] != "example.com" || rule.Domains[1] != "www.example.com" {
		t.Fatalf("domains = %v", rule.Domains)
	}
	if rule.Line != 1 {
		t.Fatalf("line = %d", rule.Line)
	}
	if !rule.Enabled {
		t.Fatal("rule should be enabled")
	}
}

func TestParseKeepsDomainPatternsVerbatim(t *testing.T) {
	// 三种域名写法语义不同，回显时必须保留用户写的原样。
	result := Parse("1.2.3.4 example.com .example.com *.example.com\n")
	if len(result.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", result.Errors)
	}
	want := []string{"example.com", ".example.com", "*.example.com"}
	got := result.Rules[0].Domains
	if len(got) != len(want) {
		t.Fatalf("domains = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("domain %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestParseAcceptsIPv6(t *testing.T) {
	result := Parse("2001:db8::1 example.com\n")
	if len(result.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", result.Errors)
	}
	if result.Rules[0].IP != netip.MustParseAddr("2001:db8::1") {
		t.Fatalf("ip = %v", result.Rules[0].IP)
	}
}

func TestParseSkipsBlankLines(t *testing.T) {
	result := Parse("\n\n1.2.3.4 example.com\n\n")
	if len(result.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", result.Errors)
	}
	if len(result.Rules) != 1 {
		t.Fatalf("rules = %d, want 1", len(result.Rules))
	}
	if result.Rules[0].Line != 3 {
		t.Fatalf("line = %d, want 3", result.Rules[0].Line)
	}
}

func TestParseKeepsCommentLines(t *testing.T) {
	result := Parse("# a note\n1.2.3.4 example.com\n")
	if len(result.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", result.Errors)
	}
	if len(result.Rules) != 2 {
		t.Fatalf("rules = %d, want 2", len(result.Rules))
	}
	comment := result.Rules[0]
	if !comment.CommentOnly {
		t.Fatal("the first rule should be a comment placeholder")
	}
	if comment.Comment == nil || *comment.Comment != "# a note" {
		t.Fatalf("comment = %v", comment.Comment)
	}
}

func TestParseReportsInvalidIP(t *testing.T) {
	result := Parse("1.2.3.4 example.com\n999.1.1.1 broken.com\n")
	if len(result.Errors) != 1 {
		t.Fatalf("errors = %+v", result.Errors)
	}
	if result.Errors[0].Line != 2 {
		t.Fatalf("line = %d", result.Errors[0].Line)
	}
	if result.Errors[0].Kind != ErrInvalidIP {
		t.Fatalf("kind = %v", result.Errors[0].Kind)
	}
}

func TestParseReportsInvalidDomain(t *testing.T) {
	result := Parse("1.2.3.4 example.com\n1.2.3.5 bad_domain\n")
	if len(result.Errors) != 1 {
		t.Fatalf("errors = %+v", result.Errors)
	}
	if result.Errors[0].Line != 2 {
		t.Fatalf("line = %d", result.Errors[0].Line)
	}
	if result.Errors[0].Kind != ErrInvalidDomain {
		t.Fatalf("kind = %v", result.Errors[0].Kind)
	}
	if result.Errors[0].Token != "bad_domain" {
		t.Fatalf("token = %q", result.Errors[0].Token)
	}
}

func TestParseReportsMalformedLine(t *testing.T) {
	result := Parse("1.2.3.4\n")
	if len(result.Errors) != 1 {
		t.Fatalf("errors = %+v", result.Errors)
	}
	if result.Errors[0].Kind != ErrMalformedLine {
		t.Fatalf("kind = %v", result.Errors[0].Kind)
	}
}

func TestParseKeepsInlineComment(t *testing.T) {
	result := Parse("1.2.3.4 example.com # office\n")
	if len(result.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", result.Errors)
	}
	rule := result.Rules[0]
	if rule.Comment == nil || *rule.Comment != "office" {
		t.Fatalf("comment = %v", rule.Comment)
	}
	if len(rule.Domains) != 1 || rule.Domains[0] != "example.com" {
		t.Fatalf("domains = %v", rule.Domains)
	}
}

func TestFormatRendersRules(t *testing.T) {
	ip := netip.MustParseAddr("1.2.3.4")
	comment := "office"
	rules := []Rule{
		{IP: ip, Domains: []string{"example.com", ".example.org"}, Enabled: true},
		{IP: ip, Domains: []string{"disabled.com"}, Enabled: false},
		{CommentOnly: true, Comment: &comment},
	}
	got := Format(rules)
	want := "1.2.3.4 example.com .example.org\n# 1.2.3.4 disabled.com\n# office\n"
	if got != want {
		t.Fatalf("format =\n%q\nwant\n%q", got, want)
	}
}

func TestFormatRoundTripsThroughParse(t *testing.T) {
	content := "1.2.3.4 example.com .example.org *.example.net\n5.6.7.8 other.com # note\n"
	parsed := Parse(content)
	if len(parsed.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", parsed.Errors)
	}
	if got := Format(parsed.Rules); got != content {
		t.Fatalf("round trip =\n%q\nwant\n%q", got, content)
	}
}

func TestTemplateDescribesTheFormat(t *testing.T) {
	// 新建 profile 的模板要说清三种域名写法，用户不必猜。
	template := Template()
	parsed := Parse(template)
	if len(parsed.Errors) != 0 {
		t.Fatalf("the template must parse cleanly: %+v", parsed.Errors)
	}
	if len(parsed.Rules) == 0 {
		t.Fatal("the template should carry at least one example rule")
	}
}
