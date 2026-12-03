package desktop

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// bannedUserFacingTerms 是界面上不该出现的内部术语。
//
// 这些词是实现细节：staged（预览是内部状态机的一环）、read-back
// （写完读回验证）、managed block（/etc/hosts 里 mHost 写的那一段）、
// drift（系统文件被外部改动这件事）。用户要看到的是「现在是什么情况、
// 我该做什么」，不是实现怎么做的。
var bannedUserFacingTerms = []string{
	"staged",
	"read-back",
	"read back",
	"managed block",
	"managed-block",
	"drift",
}

// TestUserFacingTextAvoidsInternalTerms 守住界面文案：内部术语不许出现在
// 用户能看到的字符串里。
//
// 用 AST 扫字符串字面量而不是 grep 全文：注释和标识符里的同名词不算
// 问题（代码里到处是 m.Applied.Drifted），用户能看到的才算。
func TestUserFacingTextAvoidsInternalTerms(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files++
		checkFileForBannedTerms(t, name)
	}
	if files == 0 {
		t.Fatal("no source files were scanned")
	}
}

// checkFileForBannedTerms 扫一个文件里的字符串字面量。
func checkFileForBannedTerms(t *testing.T, path string) {
	t.Helper()
	fileSet := token.NewFileSet()
	parsed, err := parser.ParseFile(fileSet, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	ast.Inspect(parsed, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(literal.Value)
		if err != nil {
			return true
		}
		lowered := strings.ToLower(value)
		for _, term := range bannedUserFacingTerms {
			if strings.Contains(lowered, term) {
				t.Errorf("%s:%d: user-facing text contains the internal term %q: %q",
					path, fileSet.Position(literal.Pos()).Line, term, value)
			}
		}
		return true
	})
}
