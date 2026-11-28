package hostssvc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/storage"
)

func TestSystemHostsContent(t *testing.T) {
	env := newTestEnv(t, "127.0.0.1 keep.me\n")
	content, err := env.service.SystemHostsContent(context.Background())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if content != "127.0.0.1 keep.me\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestExportProfile(t *testing.T) {
	profile := testProfile("11111111-1111-4111-8111-111111111111", "开发/env", "127.0.0.1 a.com\n")
	env := newTestEnv(t, "127.0.0.1 keep.me\n", profile)
	dir := t.TempDir()

	path, err := env.service.ExportProfile(context.Background(), profile.ID, dir)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if !strings.HasSuffix(path, ".hosts") || !strings.Contains(filepath.Base(path), "_env") {
		t.Fatalf("path = %q", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	if string(data) != "127.0.0.1 a.com\n" {
		t.Fatalf("export content = %q", data)
	}

	// 空目录拒绝
	if _, err := env.service.ExportProfile(context.Background(), profile.ID, "  "); err == nil {
		t.Fatal("empty dir should fail")
	}
	// 未知 profile
	if _, err := env.service.ExportProfile(context.Background(), "99999999-9999-4999-8999-999999999999", dir); err == nil {
		t.Fatal("unknown profile should fail")
	}
}

func TestImportProfileFile(t *testing.T) {
	env := newTestEnv(t, "127.0.0.1 keep.me\n")
	dir := t.TempDir()
	path := filepath.Join(dir, "office.hosts")
	if err := os.WriteFile(path, []byte("10.0.0.1 office.local\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	result, err := env.service.ImportProfileFile(context.Background(), path)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if result.Status != app.ProfileImportImported {
		t.Fatalf("status = %q, want imported", result.Status)
	}
	if result.Name != "office" {
		t.Fatalf("name = %q, want office", result.Name)
	}
	if result.Renamed {
		t.Fatal("a fresh import must not be reported as renamed")
	}

	// 非 .hosts 拒绝
	if _, err := env.service.ImportProfileFile(context.Background(), filepath.Join(dir, "x.txt")); err == nil {
		t.Fatal("non-.hosts should fail")
	}
	// 错误内容拒绝且不建 profile（拒绝是"跳过"，不是硬失败）
	bad := filepath.Join(dir, "bad.hosts")
	if err := os.WriteFile(bad, []byte("not-an-ip x.com\n"), 0o644); err != nil {
		t.Fatalf("write bad: %v", err)
	}
	skipped, err := env.service.ImportProfileFile(context.Background(), bad)
	if err != nil {
		t.Fatalf("invalid content should be skipped, got error: %v", err)
	}
	if skipped.Status != app.ProfileImportSkipped {
		t.Fatalf("status = %q, want skipped", skipped.Status)
	}
	profiles, _ := env.service.ListProfiles(context.Background())
	if len(profiles) != 1 {
		t.Fatalf("profiles = %+v", profiles)
	}
}

func TestImportProfileFileUsesExplicitSuffixForDuplicateName(t *testing.T) {
	profile := testProfile("11111111-1111-4111-8111-111111111111", "office", "127.0.0.1 existing.local\n")
	env := newTestEnv(t, "127.0.0.1 keep.me\n", profile)
	dir := t.TempDir()
	path := filepath.Join(dir, "office.hosts")
	if err := os.WriteFile(path, []byte("10.0.0.1 imported.local\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	result, err := env.service.ImportProfileFile(context.Background(), path)
	if err != nil {
		t.Fatalf("import duplicate: %v", err)
	}
	if result.Name != "office (imported)" {
		t.Fatalf("imported name = %q", result.Name)
	}
	if !result.Renamed {
		t.Fatal("a name conflict must be reported as renamed")
	}
	profiles, _ := env.service.ListProfiles(context.Background())
	if len(profiles) != 2 {
		t.Fatalf("profiles = %+v", profiles)
	}
}

func TestImportProfileFileComparesExistingSuffixesCaseInsensitively(t *testing.T) {
	base := testProfile("11111111-1111-4111-8111-111111111111", "office", "127.0.0.1 existing.local\n")
	existingSuffix := testProfile("22222222-2222-4222-8222-222222222222", "Office (imported)", "127.0.0.1 existing-import.local\n")
	env := newTestEnv(t, "127.0.0.1 keep.me\n", base, existingSuffix)
	dir := t.TempDir()
	path := filepath.Join(dir, "office.hosts")
	if err := os.WriteFile(path, []byte("10.0.0.1 imported.local\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	result, err := env.service.ImportProfileFile(context.Background(), path)
	if err != nil {
		t.Fatalf("import duplicate with case-only suffix conflict: %v", err)
	}
	if result.Name != "office (imported 2)" {
		t.Fatalf("imported name = %q", result.Name)
	}
}

// #36：导入结果必须逐项可定位——内容被拒绝是"跳过"，读不到是"失败"，
// 两者都要带上原因，失败项不得影响其他合法文件。
func TestImportProfileFileReportsSkipWithReason(t *testing.T) {
	env := newTestEnv(t, "127.0.0.1 keep.me\n")
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.hosts")
	if err := os.WriteFile(bad, []byte("not-an-ip x.com\n"), 0o644); err != nil {
		t.Fatalf("write bad: %v", err)
	}

	result, err := env.service.ImportProfileFile(context.Background(), bad)
	if err != nil {
		t.Fatalf("invalid content should be skipped, got error: %v", err)
	}
	if result.Status != app.ProfileImportSkipped {
		t.Fatalf("status = %q, want skipped", result.Status)
	}
	if result.Reason == "" {
		t.Fatal("a skipped file must carry a reason")
	}
	profiles, _ := env.service.ListProfiles(context.Background())
	if len(profiles) != 0 {
		t.Fatalf("profiles = %+v", profiles)
	}
}

func TestImportProfileFileReportsFailureWithReason(t *testing.T) {
	env := newTestEnv(t, "127.0.0.1 keep.me\n")
	dir := t.TempDir()
	// 用同名目录冒充 .hosts 文件：读取必然失败，且不依赖文件权限
	// （root 下 chmod 000 仍可读）。
	blocked := filepath.Join(dir, "blocked.hosts")
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	result, err := env.service.ImportProfileFile(context.Background(), blocked)
	if err == nil {
		t.Fatal("an unreadable file must fail")
	}
	if result.Status != app.ProfileImportFailed {
		t.Fatalf("status = %q, want failed", result.Status)
	}
	if result.Reason == "" {
		t.Fatal("a failed file must carry a reason")
	}
}

// #36：导出必须原子写入——成功后目录里不留临时文件，写入失败时目标
// 目录里已有的文件不得被截断或覆盖。
func TestExportProfileLeavesNoTemporaryFiles(t *testing.T) {
	profile := testProfile("11111111-1111-4111-8111-111111111111", "office", "127.0.0.1 a.com\n")
	env := newTestEnv(t, "127.0.0.1 keep.me\n", profile)
	dir := t.TempDir()

	path, err := env.service.ExportProfile(context.Background(), profile.ID, dir)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("export dir = %v, want only %q", entries, filepath.Base(path))
	}
}

func TestExportProfileFailureKeepsExistingFile(t *testing.T) {
	profile := testProfile("11111111-1111-4111-8111-111111111111", "office", "127.0.0.1 a.com\n")
	env := newTestEnv(t, "127.0.0.1 keep.me\n", profile)
	// 只有导出目标（.hosts）写入失败，profile JSON 不受影响。
	volume := storage.NewFaultyVolume(storage.NewOSVolume(), storage.Faults{
		FailAtomicWrite: func(path string) bool {
			return strings.HasSuffix(path, ".hosts")
		},
	})
	svc := New(env.root, env.hostsPath, env.backupDir, volume)
	dir := t.TempDir()
	target := filepath.Join(dir, "office.hosts")
	if err := os.WriteFile(target, []byte("old content\n"), 0o644); err != nil {
		t.Fatalf("seed target: %v", err)
	}

	_, err := svc.ExportProfile(context.Background(), profile.ID, dir)
	if err == nil {
		t.Fatal("export must fail when the write fails")
	}
	var uiErr *app.UIError
	if !errors.As(err, &uiErr) || uiErr.Kind != app.ErrorWrite {
		t.Fatalf("err = %v, want the write to be the failing step", err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(data) != "old content\n" {
		t.Fatalf("target content = %q, want the original file untouched", data)
	}
}

func TestExportProfileKeepsUnicodeName(t *testing.T) {
	profile := testProfile("11111111-1111-4111-8111-111111111111", "默认", "127.0.0.1 a.com\n")
	env := newTestEnv(t, "127.0.0.1 keep.me\n", profile)
	dir := t.TempDir()

	path, err := env.service.ExportProfile(context.Background(), profile.ID, dir)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if filepath.Base(path) != "默认.hosts" {
		t.Fatalf("basename = %q, want 默认.hosts", filepath.Base(path))
	}
}

// #36：导出目标目录必须已经存在——原子写会顺手建目录，那会把用户
// 拼错的路径变成"静默长出一棵目录树"。
func TestExportProfileRejectsMissingDirectory(t *testing.T) {
	profile := testProfile("11111111-1111-4111-8111-111111111111", "office", "127.0.0.1 a.com\n")
	env := newTestEnv(t, "127.0.0.1 keep.me\n", profile)
	missing := filepath.Join(t.TempDir(), "does-not-exist")

	if _, err := env.service.ExportProfile(context.Background(), profile.ID, missing); err == nil {
		t.Fatal("exporting into a missing directory must fail")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("the missing directory must not be created: %v", err)
	}
}

// #36：读不到文件的原因必须带上底层错误，用户才分得清是权限问题、
// 文件不存在还是把目录当成了文件。
func TestImportProfileFileFailureReasonCarriesCause(t *testing.T) {
	env := newTestEnv(t, "127.0.0.1 keep.me\n")
	dir := t.TempDir()
	blocked := filepath.Join(dir, "blocked.hosts")
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	result, err := env.service.ImportProfileFile(context.Background(), blocked)
	if err == nil {
		t.Fatal("an unreadable file must fail")
	}
	if !strings.Contains(result.Reason, "cannot read the file") {
		t.Fatalf("reason = %q, want the read failure", result.Reason)
	}
	if len(result.Reason) <= len("cannot read the file") {
		t.Fatalf("reason = %q, want the underlying cause appended", result.Reason)
	}
}

// #36：覆盖导出已有文件时沿用原权限——原子写会换 inode，权限被重置
// 成 0644 就把用户特意收紧的 0600 放宽了。
func TestExportProfileKeepsExistingFilePermissions(t *testing.T) {
	profile := testProfile("11111111-1111-4111-8111-111111111111", "office", "127.0.0.1 a.com\n")
	env := newTestEnv(t, "127.0.0.1 keep.me\n", profile)
	dir := t.TempDir()
	target := filepath.Join(dir, "office.hosts")
	if err := os.WriteFile(target, []byte("old\n"), 0o600); err != nil {
		t.Fatalf("seed target: %v", err)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	if _, err := env.service.ExportProfile(context.Background(), profile.ID, dir); err != nil {
		t.Fatalf("export: %v", err)
	}
	stat, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := stat.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %o, want 0600 preserved", got)
	}
}

// #36：导出写失败必须可重试，否则失败横幅上不会出现 Retry 按钮，
// 重试路径等于空转。
func TestExportProfileWriteFailureIsRetryable(t *testing.T) {
	profile := testProfile("11111111-1111-4111-8111-111111111111", "office", "127.0.0.1 a.com\n")
	env := newTestEnv(t, "127.0.0.1 keep.me\n", profile)
	// 只有导出目标（.hosts）写入失败，profile JSON 不受影响。
	volume := storage.NewFaultyVolume(storage.NewOSVolume(), storage.Faults{
		FailAtomicWrite: func(path string) bool {
			return strings.HasSuffix(path, ".hosts")
		},
	})
	svc := New(env.root, env.hostsPath, env.backupDir, volume)

	_, err := svc.ExportProfile(context.Background(), profile.ID, t.TempDir())
	if err == nil {
		t.Fatal("export must fail when the write fails")
	}
	var uiErr *app.UIError
	if !errors.As(err, &uiErr) {
		t.Fatalf("err = %v, want a UIError", err)
	}
	if uiErr.Kind != app.ErrorWrite {
		t.Fatalf("kind = %q, want a write failure", uiErr.Kind)
	}
	if !uiErr.Retryable {
		t.Fatal("a failed export write must be retryable")
	}
}
