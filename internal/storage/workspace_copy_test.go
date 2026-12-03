package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// 创建工作副本时不能把来源的备份目录搬进来（#118）。
//
// ImportEntries 的注释写着这条规矩：备份目录的索引格式与来源应用不一定
// 一致，搬进工作副本会让后续写入解码失败。导入路径守住了，创建工作
// 副本这条路径却用了 CopyTree（整棵树全搬）—— 同一件事两种做法。

// TestCreateWorkspaceDoesNotCopyBackupDirectories 工作副本里不该出现
// 来源的 backups/ 与 apply-backups/。
func TestCreateWorkspaceDoesNotCopyBackupDirectories(t *testing.T) {
	service := newTestService(t)
	sourceRoot := copyFixture(t, "v1-hosts")
	// 来源目录里有备份目录（源项目 mHost 的 backups/ 里放的是 .bak 文件）
	sourceBackups := filepath.Join(sourceRoot, DirBackups)
	if err := os.MkdirAll(sourceBackups, 0o700); err != nil {
		t.Fatalf("mkdir backups: %v", err)
	}
	foreignIndex := filepath.Join(sourceBackups, "index.json")
	if err := os.WriteFile(foreignIndex, []byte(`{"backups":"这不是本应用的索引格式"}`), 0o600); err != nil {
		t.Fatalf("write foreign index: %v", err)
	}
	legacyBackup := filepath.Join(sourceBackups, "hosts-20260101_120000.bak")
	if err := os.WriteFile(legacyBackup, []byte("legacy backup"), 0o600); err != nil {
		t.Fatalf("write legacy backup: %v", err)
	}
	applyBackups := filepath.Join(sourceRoot, "apply-backups")
	if err := os.MkdirAll(applyBackups, 0o700); err != nil {
		t.Fatalf("mkdir apply-backups: %v", err)
	}

	source, err := service.Inspect(context.Background(), sourceRoot)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	destination := filepath.Join(t.TempDir(), "work")
	if _, err := service.CreateWorkspace(context.Background(), source.ID, destination); err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	if _, err := os.Stat(filepath.Join(destination, DirBackups)); !os.IsNotExist(err) {
		t.Fatalf("the workspace inherited the backup directory (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(destination, "apply-backups")); !os.IsNotExist(err) {
		t.Fatalf("the workspace inherited the apply-backups directory (err=%v)", err)
	}
	// 来源目录的原文件必须完好：复制不是搬移。
	if _, err := os.Stat(foreignIndex); err != nil {
		t.Fatalf("the source index was removed: %v", err)
	}
	if _, err := os.Stat(legacyBackup); err != nil {
		t.Fatalf("the source backup was removed: %v", err)
	}
}

// TestWorkspaceBackupListingWorks 工作副本里没有 backups/ 时，备份列表
// 返回空列表而不是报错（解码失败会让整个功能不可用）。
func TestWorkspaceBackupListingWorks(t *testing.T) {
	service := newTestService(t)
	sourceRoot := copyFixture(t, "v1-hosts")
	source, err := service.Inspect(context.Background(), sourceRoot)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	workspace, err := service.CreateWorkspace(context.Background(), source.ID, filepath.Join(t.TempDir(), "work"))
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	backups, err := service.ListBackups(context.Background(), workspace.ID)
	if err != nil {
		t.Fatalf("list backups: %v", err)
	}
	if len(backups) != 0 {
		t.Fatalf("backups = %+v, want empty", backups)
	}
}
