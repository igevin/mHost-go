package datadir

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// isolateConfigDir 把用户配置目录指向临时目录，避免测试碰到真实用户目录。
func isolateConfigDir(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	t.Setenv("HOME", base)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "xdg"))
	got, err := os.UserConfigDir()
	if err != nil {
		t.Fatalf("user config dir: %v", err)
	}
	return got
}

func TestDefaultUsesAppOwnDirectory(t *testing.T) {
	base := isolateConfigDir(t)

	got, err := Default()
	if err != nil {
		t.Fatalf("default: %v", err)
	}
	if want := filepath.Join(base, "mHost-go"); got != want {
		t.Fatalf("default = %q, want %q", got, want)
	}
	legacy, err := Legacy()
	if err != nil {
		t.Fatalf("legacy: %v", err)
	}
	if got == legacy {
		t.Fatal("default directory must not be the legacy shared directory")
	}
}

func TestDefaultIsNotTheSharedDirectory(t *testing.T) {
	base := isolateConfigDir(t)

	defaultDir, err := Default()
	if err != nil {
		t.Fatalf("default: %v", err)
	}
	legacyDir, err := Legacy()
	if err != nil {
		t.Fatalf("legacy: %v", err)
	}
	if defaultDir == legacyDir {
		t.Fatalf("default and legacy directories are the same: %q", defaultDir)
	}
	if !strings.HasSuffix(defaultDir, "mHost-go") {
		t.Fatalf("default directory must be named after the app: %q", defaultDir)
	}
	if !strings.HasSuffix(legacyDir, "mHost") {
		t.Fatalf("legacy directory name changed: %q", legacyDir)
	}
	if want := filepath.Join(base, "mHost"); legacyDir != want {
		t.Fatalf("legacy dir = %q, want %q", legacyDir, want)
	}
}

func TestDirNameMatchesAppName(t *testing.T) {
	if DirName != "mHost-go" {
		t.Fatalf("dir name = %q, want %q", DirName, "mHost-go")
	}
}

func TestDefaultAndLegacyFailWithoutUserConfigDir(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")

	if _, err := Default(); err == nil {
		t.Fatal("expected error when the user config directory is unknown")
	}
	if _, err := Legacy(); err == nil {
		t.Fatal("expected error when the user config directory is unknown")
	}
}

// 源项目在非 macOS 平台用的是 dirs::data_dir()（XDG 数据目录），
// 旧版 mHost-go 用的是 os.UserConfigDir()：两个路径都要认。
func TestLegacyCandidatesCoverConfigAndXDGDataDirs(t *testing.T) {
	base := isolateConfigDir(t)
	dataHome := filepath.Join(base, "data")
	t.Setenv("XDG_DATA_HOME", dataHome)

	candidates, err := LegacyCandidates()
	if err != nil {
		t.Fatalf("candidates: %v", err)
	}
	if len(candidates) == 0 {
		t.Fatal("expected at least one candidate")
	}
	if want := filepath.Join(base, "mHost"); candidates[0] != want {
		t.Fatalf("first candidate = %q, want %q", candidates[0], want)
	}
	if runtime.GOOS == "darwin" {
		// macOS 上 dirs::data_dir() 与 os.UserConfigDir() 是同一个目录
		if len(candidates) != 1 {
			t.Fatalf("candidates = %v, want a single one on darwin", candidates)
		}
		return
	}
	if len(candidates) != 2 {
		t.Fatalf("candidates = %v, want two", candidates)
	}
	if want := filepath.Join(dataHome, "mHost"); candidates[1] != want {
		t.Fatalf("second candidate = %q, want %q", candidates[1], want)
	}
}
