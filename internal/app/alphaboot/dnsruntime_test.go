package alphaboot

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestHelperExecutablePath_DevelopmentOverride(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "mhost-dns-proxy")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MHOST_DNS_PROXY", helper)

	path, err := helperExecutablePath()
	if err != nil {
		t.Fatalf("helperExecutablePath(): %v", err)
	}
	if path != helper {
		t.Fatalf("path = %q, want %q", path, helper)
	}
}

func TestHelperExecutablePath_RejectsAnInvalidOverride(t *testing.T) {
	// 显式指定了却不可用必须报错：静默回退会让开发者以为自己在测刚改的
	// helper，实际不是。
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{name: "relative path", value: "build/dev/mhost-dns-proxy", want: "absolute path"},
		{name: "missing file", value: filepath.Join(t.TempDir(), "missing"), want: "unusable helper"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("MHOST_DNS_PROXY", test.value)
			if _, err := helperExecutablePath(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}

	t.Run("not executable", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("executable permission bits are not meaningful on windows")
		}
		helper := filepath.Join(t.TempDir(), "mhost-dns-proxy")
		if err := os.WriteFile(helper, []byte("not executable"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MHOST_DNS_PROXY", helper)
		if _, err := helperExecutablePath(); err == nil || !strings.Contains(err.Error(), "executable") {
			t.Fatalf("error = %v, want an executable-file error", err)
		}
	})
}
