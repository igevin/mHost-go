// Package dnsprofile 解析与渲染 DNS Profile 的规则文本。
//
// 文本模型与 hosts 规则同构：一行一条规则，格式是
//
//	<ip> <domain> [<domain> ...] [# comment]
//
// 差别在域名写法：DNS 规则支持三种模式，语义各不相同（见
// internal/dnsrule）：
//
//	example.com    精确：只匹配域名本身
//	.example.com   后缀：匹配该域名及其任意子域
//	*.example.com  通配：匹配该域名的任意子域，不含域名本身
//
// 校验走 internal/dnsrule 的同一套域名解析：界面说合法的域名，运行时
// 编译也必须认；反过来运行时认的写法，界面也不能拦。
package dnsprofile

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/igevin/mHost-go/internal/dnsrule"
	"github.com/igevin/mHost-go/internal/hostsfile"
)

// Rule 是解析出的一条 DNS 规则。
//
// CommentOnly 表示这是一行注释占位（IP 无意义）；Enabled 为 false
// 表示规则被注释掉了 —— 文本模型里“禁用 = 注释”，保证
// 加载 → 编辑 → 保存 全程不丢禁用语义。
type Rule struct {
	Line        int // 1-based 行号；无来源时为 0
	IP          netip.Addr
	Domains     []string
	Enabled     bool
	Comment     *string
	CommentOnly bool
}

// ErrorKind 分类 DNS 规则的解析错误。
type ErrorKind int

const (
	// ErrInvalidIP 表示 IP 解析不了。
	ErrInvalidIP ErrorKind = iota
	// ErrMalformedLine 表示行里既没有 IP 也没有域名。
	ErrMalformedLine
	// ErrInvalidDomain 表示域名写法非法。
	ErrInvalidDomain
)

func (k ErrorKind) String() string {
	switch k {
	case ErrInvalidIP:
		return "invalid_ip"
	case ErrMalformedLine:
		return "malformed_line"
	case ErrInvalidDomain:
		return "invalid_domain"
	}
	return "unknown"
}

// Error 是带 1-based 行号的解析错误。
type Error struct {
	Line  int
	Kind  ErrorKind
	Token string
}

func (e Error) Error() string {
	switch e.Kind {
	case ErrInvalidIP:
		return fmt.Sprintf("line %d: invalid ip %q", e.Line, e.Token)
	case ErrInvalidDomain:
		return fmt.Sprintf("line %d: invalid domain %q", e.Line, e.Token)
	case ErrMalformedLine:
		return fmt.Sprintf("line %d: malformed line %q", e.Line, e.Token)
	}
	return fmt.Sprintf("line %d: parse error", e.Line)
}

// ParseResult 是 Parse 的结构化输出。
type ParseResult struct {
	Rules  []Rule
	Errors []Error
}

// Parse 解析 DNS 规则文本。错误带行号，便于行内诊断。
func Parse(input string) ParseResult {
	result := ParseResult{}
	for index, line := range strings.Split(input, "\n") {
		line = strings.TrimSuffix(line, "\r")
		rule, parseErr := parseLine(line)
		if parseErr != nil {
			parseErr.Line = index + 1
			result.Errors = append(result.Errors, *parseErr)
			continue
		}
		if rule != nil {
			rule.Line = index + 1
			result.Rules = append(result.Rules, *rule)
		}
	}
	return result
}

// parseLine 解析一行。
func parseLine(line string) (*Rule, *Error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "#") {
		text := trimmed
		return &Rule{Enabled: false, Comment: &text, CommentOnly: true}, nil
	}

	body, inline := splitInlineComment(trimmed)
	fields := strings.Fields(body)
	if len(fields) == 0 {
		return nil, nil
	}
	if len(fields) < 2 {
		return nil, &Error{Kind: ErrMalformedLine, Token: trimmed}
	}

	address, err := netip.ParseAddr(fields[0])
	if err != nil {
		return nil, &Error{Kind: ErrInvalidIP, Token: fields[0]}
	}

	domains := fields[1:]
	for _, domain := range domains {
		if err := ValidateDomain(domain); err != nil {
			return nil, &Error{Kind: ErrInvalidDomain, Token: domain}
		}
	}

	rule := &Rule{IP: address, Domains: domains, Enabled: true}
	if inline != "" {
		comment := inline
		rule.Comment = &comment
	}
	return rule, nil
}

// splitInlineComment 拆出行内注释（'#' 之后的部分）。
func splitInlineComment(line string) (body, comment string) {
	index := strings.IndexByte(line, '#')
	if index < 0 {
		return line, ""
	}
	return strings.TrimSpace(line[:index]), strings.TrimSpace(line[index+1:])
}

// ValidateDomain 校验一个域名写法（精确 / 后缀 / 通配）。
//
// 校验走 dnsrule 的解析：界面放行的域名，运行时编译也必须认。
func ValidateDomain(domain string) error {
	trimmed := strings.TrimSpace(domain)
	if trimmed == "" {
		return fmt.Errorf("域名不能为空")
	}
	if _, err := dnsrule.ParsePattern(trimmed); err != nil {
		return err
	}
	return nil
}

// Format 把规则渲染回文本。禁用规则渲染成注释行，注释占位规则原样
// 渲染 —— 与 hosts 的渲染语义一致。
func Format(rules []Rule) string {
	var builder strings.Builder
	for _, rule := range rules {
		if rule.CommentOnly {
			text := "#"
			if rule.Comment != nil && *rule.Comment != "" {
				text = *rule.Comment
				if !strings.HasPrefix(text, "#") {
					text = "# " + text
				}
			}
			builder.WriteString(text)
			builder.WriteString("\n")
			continue
		}
		if !rule.Enabled {
			text := "# " + rule.IP.String()
			if len(rule.Domains) > 0 {
				text += " " + strings.Join(rule.Domains, " ")
			}
			if rule.Comment != nil && *rule.Comment != "" {
				text += " # " + *rule.Comment
			}
			builder.WriteString(text)
			builder.WriteString("\n")
			continue
		}
		builder.WriteString(rule.IP.String())
		for _, domain := range rule.Domains {
			builder.WriteString(" ")
			builder.WriteString(domain)
		}
		if rule.Comment != nil && *rule.Comment != "" {
			builder.WriteString(" # ")
			builder.WriteString(*rule.Comment)
		}
		builder.WriteString("\n")
	}
	return builder.String()
}

// Template 是新建 DNS Profile 时的初始内容：说清格式与三种域名写法。
func Template() string {
	return strings.Join([]string{
		"# DNS rules: <ip> <domain> [<domain> ...] [# comment]",
		"# Domain patterns:",
		"#   example.com     exact match",
		"#   .example.com    the domain and its subdomains",
		"#   *.example.com   subdomains only",
		"",
		"127.0.0.1 intranet.example.com",
		"",
	}, "\n")
}

// LooksLikeIP 判断一个 token 是不是 IP 外形（用于导入时判定文件类型）。
func LooksLikeIP(token string) bool { return hostsfile.LooksLikeIP(token) }
