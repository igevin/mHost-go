package desktop

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui/editor"
	"github.com/igevin/mHost-go/internal/dnsprofile"
)

// DNSLanguage 是 DNS 规则文本的语法高亮（高亮规则与解析语义无关）。
func DNSLanguage() *editor.Language {
	return &editor.Language{
		Name:        "DNS",
		Extensions:  []string{".dns"},
		LineComment: "#",
		Tokenizer: editor.TokenizerFunc(func(line string, state uint64, tokens []editor.Token) ([]editor.Token, uint64) {
			comment := strings.IndexByte(line, '#')
			if comment == 0 {
				return append(tokens, editor.Token{End: len(line), Kind: editor.TokenComment}), 0
			}
			rule := line
			if comment >= 0 {
				rule = line[:comment]
			}
			offset := 0
			fieldIndex := 0
			for _, field := range strings.Fields(rule) {
				at := strings.Index(rule[offset:], field) + offset
				if at > offset {
					tokens = append(tokens, editor.Token{End: at, Kind: editor.TokenText})
				}
				kind := editor.TokenString
				if fieldIndex == 0 {
					kind = editor.TokenKeyword
				}
				tokens = append(tokens, editor.Token{End: at + len(field), Kind: kind})
				offset = at + len(field)
				fieldIndex++
			}
			if comment >= 0 {
				if comment > len(rule) {
					tokens = append(tokens, editor.Token{End: comment, Kind: editor.TokenText})
				}
				tokens = append(tokens, editor.Token{End: len(line), Kind: editor.TokenComment})
			}
			return tokens, 0
		}),
	}
}

// DNSDiagnostics 把 DNS 规则的解析错误映射为编辑器诊断。
//
// 校验走 internal/dnsprofile：与服务层保存、运行时编译是同一套语义，
// 界面说合法的规则，运行时也认。
func DNSDiagnostics(buffer *editor.Buffer) []editor.Diagnostic {
	parsed := dnsprofile.Parse(buffer.String())
	var diagnostics []editor.Diagnostic
	for _, err := range parsed.Errors {
		line := err.Line - 1
		if line < 0 || line >= buffer.LineCount() {
			continue
		}
		message := "invalid IP address"
		switch err.Kind {
		case dnsprofile.ErrMalformedLine:
			message = "malformed line — expected: IP followed by one or more domains"
		case dnsprofile.ErrInvalidDomain:
			message = fmt.Sprintf("invalid domain %q", err.Token)
		}
		diagnostics = append(diagnostics, dnsDiagnostic(buffer, line, editor.SeverityError, message))
	}
	return diagnostics
}

func dnsDiagnostic(buffer *editor.Buffer, line int, severity editor.Severity, message string) editor.Diagnostic {
	return editor.Diagnostic{
		Start:    buffer.Offset(editor.Pos{Line: line}),
		End:      buffer.Offset(editor.Pos{Line: line}) + len(buffer.Line(line)),
		Severity: severity,
		Message:  message,
		Source:   "dns",
	}
}
