package adblock

import (
	"strings"
	"testing"
)

// 白名单条目的校验按 RFC 1123：标签结构、长度、去尾点、转小写。
// 非法条目非致命：其余条目照常生效，报 warning。

func TestNormalizeDomain(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr string // 非空表示必须报错，且错误里包含这段文字
	}{
		{name: "plain domain", input: "example.com", want: "example.com"},
		{name: "uppercase is lowercased", input: "Example.COM", want: "example.com"},
		{name: "surrounding spaces are trimmed", input: "  example.com\t", want: "example.com"},
		{name: "trailing dot is stripped", input: "example.com.", want: "example.com"},
		{name: "subdomain", input: "ads.tracker.example.com", want: "ads.tracker.example.com"},
		{name: "digits and hyphens", input: "a1-b2.example.com", want: "a1-b2.example.com"},
		{name: "all numeric label is allowed", input: "analytics.163.com", want: "analytics.163.com"},
		{name: "single label", input: "localhost", want: "localhost"},

		{name: "empty", input: "", wantErr: "empty"},
		{name: "only spaces", input: "   ", wantErr: "empty"},
		{name: "only a dot", input: ".", wantErr: "empty"},
		{name: "wildcard", input: "*.example.com", wantErr: "wildcard"},
		{name: "url", input: "https://example.com/list", wantErr: "URL or path"},
		{name: "path", input: "example.com/ads", wantErr: "URL or path"},
		{name: "inner whitespace", input: "exa mple.com", wantErr: "whitespace"},
		{name: "leading dot", input: ".example.com", wantErr: "empty label"},
		{name: "empty label", input: "foo..com", wantErr: "empty label"},
		{name: "label starting with dash", input: "-example.com", wantErr: "'-'"},
		{name: "label ending with dash", input: "example-.com", wantErr: "'-'"},
		{name: "two trailing dots", input: "example.com..", wantErr: "empty label"},
		{name: "underscore", input: "exa_mple.com", wantErr: "not a valid domain"},
		{name: "ip address", input: "127.0.0.1", wantErr: "not a valid domain"},
		{name: "too long", input: strings.Repeat("a", 64) + ".com", wantErr: "label longer than"},
		{name: "total too long", input: strings.Repeat("abcdefghij.", 26) + "com", wantErr: "exceeds the limit"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := NormalizeDomain(testCase.input)
			if testCase.wantErr != "" {
				if err == nil {
					t.Fatalf("NormalizeDomain(%q) = %q, want an error", testCase.input, got)
				}
				if !strings.Contains(err.Error(), testCase.wantErr) {
					t.Fatalf("error = %v, want it to mention %q", err, testCase.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeDomain(%q): %v", testCase.input, err)
			}
			if got != testCase.want {
				t.Fatalf("NormalizeDomain(%q) = %q, want %q", testCase.input, got, testCase.want)
			}
		})
	}
}

// TestNormalizeWhitelistKeepsValidEntries 非法条目不能连累其他条目：其余
// 条目照常生效，非法条目报 warning。
func TestNormalizeWhitelistKeepsValidEntries(t *testing.T) {
	entries := []string{
		"Trusted.Example.com",
		"*.wildcard.example.com", // 非法
		"ads.example.com.",
		"",             // 非法
		"example.com",  // 与上面规范化后的重复
		"not a domain", // 非法
	}
	normalized, issues := NormalizeWhitelist(entries)
	want := []string{"trusted.example.com", "ads.example.com", "example.com"}
	if len(normalized) != len(want) {
		t.Fatalf("normalized = %v, want %v", normalized, want)
	}
	for index, domain := range want {
		if normalized[index] != domain {
			t.Fatalf("normalized = %v, want %v", normalized, want)
		}
	}
	if len(issues) != 3 {
		t.Fatalf("issues = %+v, want one per invalid entry", issues)
	}
	for _, issue := range issues {
		if issue.Code != "invalid_whitelist_entry" {
			t.Fatalf("issue code = %q", issue.Code)
		}
		if issue.Severity != SeverityWarning {
			t.Fatalf("issue severity = %q, want warning (an invalid entry must not be fatal)", issue.Severity)
		}
	}
}

// TestNormalizeWhitelistOnEmptyInput 空输入返回空列表（不是 nil），写进
// adblock.json 时要是 []。
func TestNormalizeWhitelistOnEmptyInput(t *testing.T) {
	normalized, issues := NormalizeWhitelist(nil)
	if normalized == nil {
		t.Fatal("normalized must not be nil: it is written as [] in adblock.json")
	}
	if len(normalized) != 0 || len(issues) != 0 {
		t.Fatalf("normalized = %v, issues = %+v", normalized, issues)
	}
}
