package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	app "github.com/igevin/mHost-go/internal/app"
)

// 快照索引里的 id 会被拼进文件路径。索引来自磁盘，可能被篡改：拼路径
// 之前必须是 UUID，否则扫描会跳出存储根目录去读任意文件（#117）。
//
// 备份记录（validBackupRecord）与备份内容（BackupContent）早就守着这条
// 规矩，快照索引是唯一漏网之鱼。

// writeManifest 写一个最小的 manifest.json：没有它，Scan 会认为这个
// 目录不是存储目录直接报错。
func writeManifest(t *testing.T, root string) {
	t.Helper()
	manifest := Manifest{Version: 2, AppVersion: "0.4.2", UpdatedAt: time.Now().UTC()}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, FileManifest), data, 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

// writeSnapshotIndex 写一个快照索引文件。
func writeSnapshotIndex(t *testing.T, root string, index SnapshotIndex) {
	t.Helper()
	dir := filepath.Join(root, DirSnapshots)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir snapshots: %v", err)
	}
	data, err := json.Marshal(index)
	if err != nil {
		t.Fatalf("marshal index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), data, 0o600); err != nil {
		t.Fatalf("write index: %v", err)
	}
}

// writeSnapshotFile 写一个快照文件。
func writeSnapshotFile(t *testing.T, root, id string) {
	t.Helper()
	dir := filepath.Join(root, DirSnapshots)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir snapshots: %v", err)
	}
	snapshot := Snapshot{ID: id, Name: "baseline", Profiles: []Profile{}}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".json"), data, 0o600); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
}

// TestScanRejectsSnapshotIDsThatAreNotUUIDs 索引里的非法 id 不进扫描
// 路径，并且要有可读的 issue。
func TestScanRejectsSnapshotIDsThatAreNotUUIDs(t *testing.T) {
	cases := []struct {
		name string
		id   string
	}{
		{name: "path escape", id: "../../../../etc/passwd"},
		{name: "absolute path", id: "/etc/passwd"},
		{name: "path separator", id: "a/b"},
		{name: "empty", id: ""},
		{name: "not a uuid", id: "baseline"},
		{name: "wrong length", id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			root := t.TempDir()
			writeManifest(t, root)
			writeSnapshotIndex(t, root, SnapshotIndex{
				Version: 2,
				Snapshots: []SnapshotMeta{{
					ID:   testCase.id,
					Name: "baseline",
				}},
			})
			result, err := newTestStore().Scan(root)
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			if len(result.Snapshots) != 0 {
				t.Fatalf("an invalid id was scanned: %+v", result.Snapshots)
			}
			found := false
			for _, issue := range result.Issues {
				if issue.Code == "invalid_snapshot_id" {
					found = true
					if !strings.Contains(issue.Message, testCase.id) && testCase.id != "" {
						t.Fatalf("the issue does not name the bad id: %+v", issue)
					}
				}
			}
			if !found {
				t.Fatalf("no invalid_snapshot_id issue: %+v", result.Issues)
			}
		})
	}
}

// TestScanDoesNotReadOutsideTheStorageRoot 被篡改的索引不能让扫描读到
// 存储根目录之外的文件。
func TestScanDoesNotReadOutsideTheStorageRoot(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root)
	// 存储根目录外面放一个“快照文件”：合法 JSON，看起来像快照。
	outside := filepath.Join(filepath.Dir(root), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"id":"x","name":"outside"}`), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	defer os.Remove(outside)

	writeSnapshotIndex(t, root, SnapshotIndex{
		Version: 2,
		Snapshots: []SnapshotMeta{{
			ID:   "../outside",
			Name: "escape",
		}},
	})
	result, err := newTestStore().Scan(root)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	for _, snapshot := range result.Snapshots {
		if snapshot.Meta.Name == "outside" {
			t.Fatalf("the scan read a file outside the storage root: %+v", snapshot)
		}
	}
}

// TestScanAcceptsValidSnapshotUUIDs 合法 UUID 照常扫描（别把正常的也
// 拦掉）。
func TestScanAcceptsValidSnapshotUUIDs(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root)
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	writeSnapshotIndex(t, root, SnapshotIndex{
		Version: 2,
		Snapshots: []SnapshotMeta{{
			ID:           id,
			Name:         "baseline",
			ProfileCount: 1,
		}},
	})
	writeSnapshotFile(t, root, id)
	result, err := newTestStore().Scan(root)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(result.Snapshots) != 1 {
		t.Fatalf("snapshots = %+v issues = %+v", result.Snapshots, result.Issues)
	}
	if result.Snapshots[0].Meta.Name != "baseline" {
		t.Fatalf("snapshot = %+v", result.Snapshots[0])
	}
}

// TestInvalidSnapshotIDIsAnError 非法 id 是错误（不是警告）：索引被篡改
// 或损坏，用户需要知道。
func TestInvalidSnapshotIDIsAnError(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root)
	writeSnapshotIndex(t, root, SnapshotIndex{
		Version:   2,
		Snapshots: []SnapshotMeta{{ID: "../escape", Name: "escape"}},
	})
	result, err := newTestStore().Scan(root)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	for _, issue := range result.Issues {
		if issue.Code == "invalid_snapshot_id" {
			if issue.Severity != app.SeverityError {
				t.Fatalf("severity = %v, want error", issue.Severity)
			}
			return
		}
	}
	t.Fatalf("no invalid_snapshot_id issue: %+v", result.Issues)
}
