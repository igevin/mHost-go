package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestWriteReadyFileUsesPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.ready")
	if err := writeReadyFile(path, 4321); err != nil {
		t.Fatalf("writeReadyFile(): %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// 就绪文件由 root 创建、应用以普通用户读取：必须可读。
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("ready file mode = %o, want 644", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strconv.Itoa(4321) + "\n"; string(data) != got {
		t.Fatalf("ready file content = %q, want %q", string(data), got)
	}
}

func TestWriteReadyFileReplacesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy.ready")
	if err := os.WriteFile(path, []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeReadyFile(path, 99); err != nil {
		t.Fatalf("writeReadyFile(): %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "99\n" {
		t.Fatalf("ready file content = %q", string(data))
	}
}
