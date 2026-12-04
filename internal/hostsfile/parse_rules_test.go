package hostsfile

import (
	"reflect"
	"testing"
)

// ParseRules 与 Parse 用**同一套**逐行语义，只是不做重复检测。
//
// 广告屏蔽要解析订阅来的 blocklist：几十万行是常态（源项目的默认上限是
// 50 万条规则）。重复检测要为每个域名建一个 map 再排序，对 blocklist 来说
// 这部分开销占了解析的四分之三（实测 50 万行：1.11s / 402MB，其中重复
// 检测约 0.83s / 294MB），而广告屏蔽根本不看重复 —— 命中就是命中。
//
// 逐行语义必须与 Parse 完全一致：注释、行内注释、字段切分、非法 IP 与
// 非法域名的分类都由同一个 parseLine 决定，所以两个入口不会漂移。

func TestParseRulesMatchesParseLineSemantics(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{name: "empty", input: ""},
		{name: "plain rules", input: "127.0.0.1 localhost\n0.0.0.0 ads.example.com\n"},
		{name: "comments and blanks", input: "# header\n\n0.0.0.0 ads.example.com\n   \n# tail\n"},
		{name: "inline comment", input: "0.0.0.0 ads.example.com # tracker\n"},
		{name: "multiple domains", input: "0.0.0.0 a.example.com b.example.com\n"},
		{name: "ipv6", input: "::1 localhost\n"},
		{name: "invalid ip", input: "999.1.1.1 ads.example.com\n"},
		{name: "malformed line", input: "just some text\n"},
		{name: "invalid domain", input: "0.0.0.0 not_a_domain\n"},
		{name: "crlf", input: "0.0.0.0 ads.example.com\r\n0.0.0.0 b.example.com\r\n"},
		{name: "duplicates", input: "0.0.0.0 ads.example.com\n127.0.0.1 ads.example.com\n"},
		{name: "mixed", input: "# list\n0.0.0.0 a.example.com\nbroken line\n0.0.0.0 b.example.com\n"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			want := Parse(testCase.input)
			got := ParseRules(testCase.input)
			if !reflect.DeepEqual(got.Rules, want.Rules) {
				t.Fatalf("rules = %+v, want %+v", got.Rules, want.Rules)
			}
			if !reflect.DeepEqual(got.Errors, want.Errors) {
				t.Fatalf("errors = %+v, want %+v", got.Errors, want.Errors)
			}
			if got.Duplicates != nil {
				t.Fatalf("duplicates = %+v, want none (ParseRules does not detect them)", got.Duplicates)
			}
		})
	}
}

// TestParseRulesSkipsDuplicateDetection 重复的域名照常解析出来，只是不做
// 重复检测。
func TestParseRulesSkipsDuplicateDetection(t *testing.T) {
	input := "0.0.0.0 ads.example.com\n127.0.0.1 ads.example.com\n"
	if len(Parse(input).Duplicates) != 1 {
		t.Fatalf("Parse should still report the duplicate: %+v", Parse(input).Duplicates)
	}
	result := ParseRules(input)
	if len(result.Rules) != 2 {
		t.Fatalf("rules = %+v, want both lines", result.Rules)
	}
	if len(result.Duplicates) != 0 {
		t.Fatalf("duplicates = %+v, want none", result.Duplicates)
	}
}
