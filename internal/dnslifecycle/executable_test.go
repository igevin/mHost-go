package dnslifecycle

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSameExecutableComparesFullPaths(t *testing.T) {
	cases := []struct {
		name     string
		command  string
		expected string
		want     bool
	}{
		{
			name:     "same path",
			command:  "/Applications/mHost-go.app/Contents/MacOS/mhost-dns-proxy",
			expected: "/Applications/mHost-go.app/Contents/MacOS/mhost-dns-proxy",
			want:     true,
		},
		{
			name:     "same path with noise",
			command:  "/Applications/mHost-go.app/Contents/MacOS/mhost-dns-proxy\n",
			expected: "/Applications/mHost-go.app/Contents/MacOS/mhost-dns-proxy",
			want:     true,
		},
		{
			name:     "different binary with the same name",
			command:  "/tmp/evil/mhost-dns-proxy",
			expected: "/Applications/mHost-go.app/Contents/MacOS/mhost-dns-proxy",
			want:     false,
		},
		{
			name:     "empty command",
			command:  "",
			expected: "/Applications/mHost-go.app/Contents/MacOS/mhost-dns-proxy",
			want:     false,
		},
		{
			name:     "empty expectation",
			command:  "/Applications/mHost-go.app/Contents/MacOS/mhost-dns-proxy",
			expected: "",
			want:     false,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := sameExecutable(testCase.command, testCase.expected); got != testCase.want {
				t.Fatalf("sameExecutable(%q, %q) = %v, want %v",
					testCase.command, testCase.expected, got, testCase.want)
			}
		})
	}
}

func TestSameExecutableResolvesSymlinks(t *testing.T) {
	directory := t.TempDir()
	real := filepath.Join(directory, "mhost-dns-proxy")
	if err := os.WriteFile(real, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "proxy-link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}

	if !sameExecutable(link, real) {
		t.Fatal("expected the symlink and its target to be treated as the same executable")
	}
}
