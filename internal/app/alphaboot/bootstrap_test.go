package alphaboot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/igevin/mHost-go/internal/storage"
)

// copyFixture 把 fixtures/storage/<name> 复制到临时目录（v1 迁移写盘需要）。
func copyFixture(t *testing.T, name string) string {
	t.Helper()
	return copyFixtureInto(t, name, t.TempDir())
}

// copyFixtureInto 把 fixtures/storage/<name> 复制到指定目录。
func copyFixtureInto(t *testing.T, name, dst string) string {
	t.Helper()
	src := filepath.Join("..", "..", "..", "fixtures", "storage", name)
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dst, err)
	}
	copyTree(t, src, dst, entries)
	return dst
}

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

func copyTree(t *testing.T, src, dst string, entries []os.DirEntry) {
	for _, entry := range entries {
		from := filepath.Join(src, entry.Name())
		to := filepath.Join(dst, entry.Name())
		if entry.IsDir() {
			if err := os.MkdirAll(to, 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			sub, err := os.ReadDir(from)
			if err != nil {
				t.Fatalf("read dir: %v", err)
			}
			copyTree(t, from, to, sub)
			continue
		}
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatalf("read file: %v", err)
		}
		if err := os.WriteFile(to, data, 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}
	}
}

func tempHostsPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(path, []byte("127.0.0.1 keep.me\n"), 0o644); err != nil {
		t.Fatalf("write hosts: %v", err)
	}
	return path
}

func TestPrepareMigratesV1Data(t *testing.T) {
	dataDir := copyFixture(t, "v1-full")
	hostsPath := tempHostsPath(t)

	result, err := Prepare(context.Background(), Options{DataDir: dataDir, HostsPath: hostsPath})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if result.DataDir != dataDir || result.HostsPath != hostsPath {
		t.Fatalf("result = %+v", result)
	}
	if result.Migration == nil {
		t.Fatal("expected migration receipt for v1 data")
	}
	if result.Service == nil {
		t.Fatal("service missing")
	}

	// v1 fixture 的 hosts profile 迁移后可见
	profiles, err := result.Service.ListProfiles(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(profiles) == 0 {
		t.Fatal("expected migrated hosts profiles")
	}

	// 迁移后立刻 Apply：apply 备份目录与存储层 backups/ 不冲突（索引格式不同）
	plan, err := result.Service.PreviewApply(context.Background(), profiles[0].ID, nil)
	if err != nil {
		t.Fatalf("preview after migration: %v", err)
	}
	if _, err := result.Service.Apply(context.Background(), plan.ID, nil); err != nil {
		t.Fatalf("apply after migration: %v", err)
	}

	// 数据目录已升级 v2
	manifest, err := os.ReadFile(filepath.Join(dataDir, storage.FileManifest))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if !contains(string(manifest), "\"version\": 2") {
		t.Fatalf("manifest not upgraded: %s", manifest)
	}
}

func TestPrepareCreatesDefaultProfileWhenEmpty(t *testing.T) {
	dataDir := t.TempDir()
	hostsPath := tempHostsPath(t)

	result, err := Prepare(context.Background(), Options{DataDir: dataDir, HostsPath: hostsPath})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if result.Migration != nil {
		t.Fatal("empty dir should not migrate")
	}
	profiles, err := result.Service.ListProfiles(context.Background())
	if err != nil || len(profiles) != 1 {
		t.Fatalf("profiles = %v err=%v", profiles, err)
	}
	if profiles[0].Name != "默认" || profiles[0].RuleCount != 1 {
		t.Fatalf("default profile = %+v", profiles[0])
	}

	// 再次启动不重复创建
	result2, err := Prepare(context.Background(), Options{DataDir: dataDir, HostsPath: hostsPath})
	if err != nil {
		t.Fatalf("prepare 2: %v", err)
	}
	profiles2, _ := result2.Service.ListProfiles(context.Background())
	if len(profiles2) != 1 {
		t.Fatalf("default profile duplicated: %d", len(profiles2))
	}
}

func TestPrepareKeepsExistingV2Profiles(t *testing.T) {
	dataDir := copyFixture(t, "v2-full")
	hostsPath := tempHostsPath(t)

	result, err := Prepare(context.Background(), Options{DataDir: dataDir, HostsPath: hostsPath})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if result.Migration != nil {
		t.Fatal("v2 data should not migrate")
	}
	profiles, err := result.Service.ListProfiles(context.Background())
	if err != nil || len(profiles) == 0 {
		t.Fatalf("profiles = %v err=%v", profiles, err)
	}
	for _, profile := range profiles {
		if profile.Name == "默认" {
			t.Fatal("default profile should not be added when profiles exist")
		}
	}
}

func contains(text, sub string) bool {
	return len(sub) == 0 || (len(text) >= len(sub) && index(text, sub) >= 0)
}

func index(text, sub string) int {
	for i := 0; i+len(sub) <= len(text); i++ {
		if text[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// #66：mHost-go 必须用自己的数据目录，不能与源项目 mHost 共用
// （~/Library/Application Support/mHost）。
func TestPrepareUsesAppOwnDataDirByDefault(t *testing.T) {
	base := isolateConfigDir(t)
	hostsPath := tempHostsPath(t)

	result, err := Prepare(context.Background(), Options{HostsPath: hostsPath})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	want := filepath.Join(base, "mHost-go")
	if result.DataDir != want {
		t.Fatalf("data dir = %q, want %q", result.DataDir, want)
	}
}

// #66：历史共享目录里的数据在首次启动时复制过来，源目录保持原样。
func TestPrepareImportsLegacySharedDir(t *testing.T) {
	base := isolateConfigDir(t)
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v1-full", legacy)
	hostsPath := tempHostsPath(t)

	result, err := Prepare(context.Background(), Options{HostsPath: hostsPath})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if result.ImportedFrom != legacy {
		t.Fatalf("imported from = %q, want %q", result.ImportedFrom, legacy)
	}
	if result.DataDir != filepath.Join(base, "mHost-go") {
		t.Fatalf("data dir = %q", result.DataDir)
	}
	// 导入的是 v1 数据：本次启动完成 v1→v2 迁移
	if result.Migration == nil {
		t.Fatal("expected migration after importing v1 data")
	}
	profiles, err := result.Service.ListProfiles(context.Background())
	if err != nil || len(profiles) == 0 {
		t.Fatalf("profiles = %v err=%v", profiles, err)
	}

	// 共享目录原样保留：源应用仍能读它自己的 v1 数据
	manifest, err := os.ReadFile(filepath.Join(legacy, storage.FileManifest))
	if err != nil {
		t.Fatalf("read legacy manifest: %v", err)
	}
	if !contains(string(manifest), "\"version\": 1") {
		t.Fatalf("legacy manifest was modified: %s", manifest)
	}
}

// #66：导入只做一次，第二次启动不再重复导入。
func TestPrepareImportsLegacySharedDirOnlyOnce(t *testing.T) {
	base := isolateConfigDir(t)
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v1-full", legacy)
	hostsPath := tempHostsPath(t)

	if _, err := Prepare(context.Background(), Options{HostsPath: hostsPath}); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	result, err := Prepare(context.Background(), Options{HostsPath: hostsPath})
	if err != nil {
		t.Fatalf("prepare 2: %v", err)
	}
	if result.ImportedFrom != "" {
		t.Fatalf("imported from = %q, want empty on the second launch", result.ImportedFrom)
	}
	if result.Migration != nil {
		t.Fatal("already migrated data must not migrate again")
	}
}

// #66：显式指定数据目录时不碰共享目录（用户的显式选择优先）。
func TestPrepareSkipsImportWhenDataDirOverridden(t *testing.T) {
	base := isolateConfigDir(t)
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v1-full", legacy)
	dataDir := t.TempDir()
	hostsPath := tempHostsPath(t)

	result, err := Prepare(context.Background(), Options{DataDir: dataDir, HostsPath: hostsPath})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if result.ImportedFrom != "" {
		t.Fatalf("imported from = %q, want empty", result.ImportedFrom)
	}
	if result.DataDir != dataDir {
		t.Fatalf("data dir = %q, want %q", result.DataDir, dataDir)
	}
}

// #66：共享目录里没有 manifest 时不导入（不是存储目录）。
func TestPrepareSkipsImportWhenLegacyHasNoManifest(t *testing.T) {
	base := isolateConfigDir(t)
	legacy := filepath.Join(base, "mHost")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	hostsPath := tempHostsPath(t)

	result, err := Prepare(context.Background(), Options{HostsPath: hostsPath})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if result.ImportedFrom != "" {
		t.Fatalf("imported from = %q, want empty", result.ImportedFrom)
	}
}

// #66：自己的目录里已经有数据时不导入（不能覆盖用户现有数据）。
func TestPrepareSkipsImportWhenOwnDirHasData(t *testing.T) {
	base := isolateConfigDir(t)
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v1-full", legacy)
	own := filepath.Join(base, "mHost-go")
	copyFixtureInto(t, "v2-full", own)
	hostsPath := tempHostsPath(t)

	result, err := Prepare(context.Background(), Options{HostsPath: hostsPath})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if result.ImportedFrom != "" {
		t.Fatalf("imported from = %q, want empty", result.ImportedFrom)
	}
	if result.Migration != nil {
		t.Fatal("own v2 data must not migrate")
	}
}

// #66：导入失败要可见，不能静默丢数据，也不能让应用起不来。
func TestImportLegacyDataReportsFailure(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v1-full", legacy)
	target := filepath.Join(base, "mHost-go")

	store := storage.NewStore(storage.NewFaultyVolume(storage.NewOSVolume(), storage.Faults{
		FailCopy: func(string, string) bool { return true },
	}))
	imported, issues := importLegacyData(store, []string{legacy}, target)
	if imported != "" {
		t.Fatalf("imported = %q, want empty on failure", imported)
	}
	if len(issues) == 0 {
		t.Fatal("expected an issue when the import fails")
	}
	if issues[0].Code != "legacy_import_failed" {
		t.Fatalf("issue code = %q", issues[0].Code)
	}
}

// #66 review：pending 重试时如果目标目录里已经有数据（包括用户
// 在失败那轮里新建的 profile），不能直接删掉——先挪到备份目录。
func TestImportLegacyDataBacksUpExistingDataBeforeReplacing(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v2-full", legacy)
	target := filepath.Join(base, "mHost-go")
	copyFixtureInto(t, "v2-full", target)
	// 用户在失败那轮里新建的 profile
	userProfile := filepath.Join(target, "profiles", "hosts", "44444444-4444-4444-8444-444444444444.json")
	if err := os.WriteFile(userProfile, []byte(`{"id":"44444444-4444-4444-8444-444444444444","name":"mine","rules":[]}`), 0o600); err != nil {
		t.Fatalf("write user profile: %v", err)
	}
	// 上一轮导入失败，等着重试
	if err := writeImportState(target, legacy, importStatusPending); err != nil {
		t.Fatalf("write state: %v", err)
	}

	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != legacy {
		t.Fatalf("imported = %q, want %q", imported, legacy)
	}
	if len(issues) == 0 || issues[0].Code != "legacy_import_backup" {
		t.Fatalf("issues = %v, want a backup notice", issues)
	}
	// 导入的内容已经就位
	if _, err := os.Stat(filepath.Join(target, storage.FileManifest)); err != nil {
		t.Fatalf("manifest missing after import: %v", err)
	}
	// 用户自己的 profile 没被删掉，在备份目录里
	backup := issues[0].Path
	if backup == "" {
		t.Fatal("backup path missing from the issue")
	}
	if _, err := os.Stat(filepath.Join(backup, "profiles", "hosts", "44444444-4444-4444-8444-444444444444.json")); err != nil {
		t.Fatalf("user profile not preserved in the backup: %v", err)
	}
}

// #66 review：共享目录读不出来时，提示的原因得是真实原因，不能说
// 「没有 manifest.json」。
func TestImportLegacyDataReportsUnreadableDir(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	// 路径存在但不是目录
	if err := os.WriteFile(legacy, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write legacy file: %v", err)
	}
	target := filepath.Join(base, "mHost-go")

	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != "" {
		t.Fatalf("imported = %q, want empty", imported)
	}
	if len(issues) == 0 || issues[0].Code != "legacy_unreadable" {
		t.Fatalf("issues = %v, want an unreadable notice", issues)
	}
}

// #66：导入中途失败不能留下半个数据目录（半个目录里有 manifest，
// 下一次启动就再也不会导入了），并且下次启动还能重试。
func TestImportLegacyDataKeepsTargetIntactOnFailure(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v1-full", legacy)
	target := filepath.Join(base, "mHost-go")

	faulty := storage.NewStore(storage.NewFaultyVolume(storage.NewOSVolume(), storage.Faults{
		FailCopy: func(string, string) bool { return true },
	}))
	if _, issues := importLegacyData(faulty, []string{legacy}, target); len(issues) == 0 {
		t.Fatal("expected an issue when the import fails")
	}
	// 失败的导入不能把数据留在数据目录里（只留重试状态）
	if _, err := os.Stat(filepath.Join(target, storage.FileManifest)); err == nil {
		t.Fatal("failed import left a manifest in the data directory")
	}
	if got := readImportStates(target)[legacy]; got != importStatusPending {
		t.Fatalf("import state = %q, want %q", got, importStatusPending)
	}

	// 下一次启动（复制正常）仍能导入成功
	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != legacy {
		t.Fatalf("imported = %q, want %q", imported, legacy)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %v", issues)
	}
	if _, err := os.Stat(filepath.Join(target, storage.FileManifest)); err != nil {
		t.Fatalf("manifest missing after retry: %v", err)
	}
}

// #66 review：共享目录里有文件但不是存储目录时，必须让用户看见，
// 否则他只会以为数据丢了；提示只出现一次，不在每次启动时刷屏。
func TestImportLegacyDataReportsNonStorageDir(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "profiles.json"), []byte("{}"), 0o600); err != nil {
		t.Fatalf("write profiles: %v", err)
	}
	target := filepath.Join(base, "mHost-go")

	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != "" {
		t.Fatalf("imported = %q, want empty", imported)
	}
	if len(issues) == 0 {
		t.Fatal("expected an issue when the legacy directory is not a storage directory")
	}
	if issues[0].Code != "legacy_not_storage" {
		t.Fatalf("issue code = %q", issues[0].Code)
	}

	// 第二次不再提示
	_, issues = importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if len(issues) != 0 {
		t.Fatalf("issues = %v, want none on the second launch", issues)
	}
}

// #66 review：导入成功之后，下一次启动不能再提示「没有导入」——
// 用户明明已经导入过了，横幅说没导入是错的。
func TestImportLegacyDataStaysSilentAfterSuccessfulImport(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v1-full", legacy)
	target := filepath.Join(base, "mHost-go")

	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != legacy {
		t.Fatalf("imported = %q, want %q", imported, legacy)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %v", issues)
	}

	// 第二次启动：既不重复导入，也不提示「没有导入」
	imported, issues = importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != "" {
		t.Fatalf("imported = %q, want empty on the second launch", imported)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %v, want none on the second launch", issues)
	}
}

// #66 review：共享目录有数据、但自己的目录已经有数据时，跳过要
// 可见；提示只出现一次，不在每次启动时刷屏。
func TestImportLegacyDataReportsSkipOnce(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v1-full", legacy)
	target := filepath.Join(base, "mHost-go")
	copyFixtureInto(t, "v2-full", target)

	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != "" {
		t.Fatalf("imported = %q, want empty", imported)
	}
	if len(issues) == 0 {
		t.Fatal("expected an issue when the import is skipped")
	}
	if issues[0].Code != "legacy_import_skipped" {
		t.Fatalf("issue code = %q", issues[0].Code)
	}

	// 第二次不再提示
	_, issues = importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if len(issues) != 0 {
		t.Fatalf("issues = %v, want none on the second launch", issues)
	}
}

// #66 review：来源目录自己就不是自己认得的存储目录时，不该把它
// 搬进数据目录（否则用户只能手动删目录才能恢复），也不该每次启动
// 都重试一遍。
func TestImportLegacyDataRejectsUnusableSource(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	// manifest 在，但版本不是本应用支持的（v1/v2）
	if err := os.WriteFile(filepath.Join(legacy, storage.FileManifest), []byte("{\n  \"version\": 3,\n  \"app_version\": \"9.9.9\",\n  \"updated_at\": \"2024-03-15T08:30:00Z\"\n}\n"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	target := filepath.Join(base, "mHost-go")

	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != "" {
		t.Fatalf("imported = %q, want empty", imported)
	}
	if len(issues) == 0 {
		t.Fatal("expected an issue when the source is not usable")
	}
	if issues[0].Code != "legacy_unusable" {
		t.Fatalf("issue code = %q", issues[0].Code)
	}
	if _, err := os.Stat(filepath.Join(target, storage.FileManifest)); err == nil {
		t.Fatal("unusable source must not be copied into the data directory")
	}
	// 不可用是终态：不再重试，也不再刷屏
	if got := readImportStates(target)[legacy]; got != importStatusRejected {
		t.Fatalf("import state = %q, want %q", got, importStatusRejected)
	}
	_, issues = importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if len(issues) != 0 {
		t.Fatalf("issues = %v, want none on the second launch", issues)
	}
}

// #66 review：导入只搬本应用认识的条目。来源目录里的备份目录
// （索引格式未必一致）留在原地，搬进来会让后续写入解码失败。
func TestImportLegacyDataCopiesOnlyKnownEntries(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v2-full", legacy)
	// 来源目录里的备份目录：本应用不认它们的索引格式
	if err := os.MkdirAll(filepath.Join(legacy, "backups"), 0o700); err != nil {
		t.Fatalf("mkdir backups: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "backups", "index.json"), []byte(`{"legacy":"format"}`), 0o600); err != nil {
		t.Fatalf("write backup index: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(legacy, "apply-backups"), 0o700); err != nil {
		t.Fatalf("mkdir apply-backups: %v", err)
	}
	target := filepath.Join(base, "mHost-go")

	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != legacy {
		t.Fatalf("imported = %q, want %q", imported, legacy)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %v", issues)
	}
	for _, dir := range []string{"backups", "apply-backups"} {
		if _, err := os.Stat(filepath.Join(target, dir)); err == nil {
			t.Fatalf("%s must not be copied into the data directory", dir)
		}
	}
	// 认识的数据要在
	if _, err := os.Stat(filepath.Join(target, storage.FileManifest)); err != nil {
		t.Fatalf("manifest missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, storage.DirProfiles)); err != nil {
		t.Fatalf("profiles missing: %v", err)
	}
}

// #66 review：导入会替换整个数据目录，别把别的来源目录已有的
// 结论一起删掉——否则它们的提示每次启动都会重来一遍。
func TestImportLegacyDataKeepsOtherSourceStates(t *testing.T) {
	base := t.TempDir()
	broken := filepath.Join(base, "mHost")
	if err := os.MkdirAll(broken, 0o700); err != nil {
		t.Fatalf("mkdir broken: %v", err)
	}
	if err := os.WriteFile(filepath.Join(broken, storage.FileManifest), []byte("{\n  \"version\": 3,\n  \"app_version\": \"9.9.9\",\n  \"updated_at\": \"2024-03-15T08:30:00Z\"\n}\n"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	good := filepath.Join(base, "mHost-data")
	copyFixtureInto(t, "v2-full", good)
	target := filepath.Join(base, "mHost-go")

	// 第一次启动：坏候选被判为终态（提示一次），好候选导入成功
	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{broken, good}, target)
	if imported != good {
		t.Fatalf("imported = %q, want %q", imported, good)
	}
	found := false
	for _, issue := range issues {
		if issue.Code == "legacy_unusable" {
			found = true
		}
	}
	if !found {
		t.Fatalf("issues = %v, want a notice about the unusable candidate", issues)
	}
	if got := readImportStates(target)[broken]; got != importStatusRejected {
		t.Fatalf("state = %q, want %q", got, importStatusRejected)
	}

	// 第二次启动：坏候选已经被记为终态，不再提示
	imported, issues = importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{broken, good}, target)
	if imported != "" {
		t.Fatalf("imported = %q, want empty on the second launch", imported)
	}
	for _, issue := range issues {
		if issue.Code == "legacy_unusable" {
			t.Fatalf("unusable candidate warned again: %v", issue)
		}
	}
	// 坏候选的结论没被替换数据目录的动作抹掉
	if got := readImportStates(target)[broken]; got != importStatusRejected {
		t.Fatalf("state = %q, want %q", got, importStatusRejected)
	}
	if got := readImportStates(target)[good]; got != importStatusImported {
		t.Fatalf("state = %q, want %q", got, importStatusImported)
	}
}

// #66 review：备份路径上各来源的结论不能丢（备份会把数据目录改名
// 走，那时状态就读不到了）。
func TestImportLegacyDataKeepsStatesWhenBackingUp(t *testing.T) {
	base := t.TempDir()
	broken := filepath.Join(base, "mHost")
	if err := os.MkdirAll(broken, 0o700); err != nil {
		t.Fatalf("mkdir broken: %v", err)
	}
	if err := os.WriteFile(filepath.Join(broken, storage.FileManifest), []byte("{\n  \"version\": 3,\n  \"app_version\": \"9.9.9\",\n  \"updated_at\": \"2024-03-15T08:30:00Z\"\n}\n"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	good := filepath.Join(base, "mHost-data")
	copyFixtureInto(t, "v2-full", good)
	target := filepath.Join(base, "mHost-go")

	// 第一轮：坏候选被判终态，好候选导入失败（模拟复制失败）
	faulty := storage.NewStore(storage.NewFaultyVolume(storage.NewOSVolume(), storage.Faults{
		FailCopy: func(string, string) bool { return true },
	}))
	if _, issues := importLegacyData(faulty, []string{broken, good}, target); len(issues) == 0 {
		t.Fatal("expected issues from the failed import")
	}
	if got := readImportStates(target)[broken]; got != importStatusRejected {
		t.Fatalf("state = %q, want %q", got, importStatusRejected)
	}
	if got := readImportStates(target)[good]; got != importStatusPending {
		t.Fatalf("state = %q, want %q", got, importStatusPending)
	}

	// 第二轮：好候选重试成功（此时目标目录里已有数据 → 走备份路径）
	// 失败那轮之后应用照常启动，在数据目录里写了 manifest 与 profile
	if err := os.WriteFile(filepath.Join(target, storage.FileManifest), []byte("{\n  \"version\": 2\n}\n"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	profileDir := filepath.Join(target, storage.DirProfiles, "hosts")
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		t.Fatalf("mkdir profiles: %v", err)
	}
	if err := os.WriteFile(filepath.Join(profileDir, "mine.json"), []byte("{}"), 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
	if _, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{broken, good}, target); len(issues) == 0 {
		t.Fatal("expected a backup notice")
	}
	// 坏候选的结论没丢
	if got := readImportStates(target)[broken]; got != importStatusRejected {
		t.Fatalf("state = %q, want %q", got, importStatusRejected)
	}
}

// 备份装不回去时必须把备份路径告诉用户，否则数据在哪没人知道。
func TestRestoreBackupReportsFailure(t *testing.T) {
	base := t.TempDir()
	backup := filepath.Join(base, "data.backup-20260101-000000")
	if err := os.MkdirAll(backup, 0o700); err != nil {
		t.Fatalf("mkdir backup: %v", err)
	}
	target := filepath.Join(base, "data")
	// 目标位置被文件占着，目录挪不回去
	if err := os.WriteFile(target, []byte("occupied"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}

	if err := restoreBackup(backup, target); err == nil {
		t.Fatal("expected an error when the backup cannot be restored")
	}
	if _, err := os.Stat(filepath.Join(backup, "keep")); err == nil {
		t.Fatal("backup should stay in place when the restore fails")
	}
}

// #66 review：.DS_Store 之类的系统残留不算用户数据——在 Finder 里
// 进过目录就永久跳过导入，用户的数据就再也迁不过来。
func TestImportLegacyDataIgnoresSystemLeftovers(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v2-full", legacy)
	target := filepath.Join(base, "mHost-go")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	if err := os.WriteFile(filepath.Join(target, ".DS_Store"), []byte("junk"), 0o600); err != nil {
		t.Fatalf("write ds_store: %v", err)
	}

	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != legacy {
		t.Fatalf("imported = %q, want %q (issues=%v)", imported, legacy, issues)
	}
	if _, err := os.Stat(filepath.Join(target, storage.FileManifest)); err != nil {
		t.Fatalf("manifest missing after import: %v", err)
	}
}

// #66 review：来源目录读不成存储目录时，要区分「版本读不了」（终态）
// 与「读/解析失败」（可能是瞬时的，要重试）。
func TestImportLegacyDataRetriesParseFailure(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	// manifest 是坏的 JSON：源应用正在写文件时可能就是这个状态
	if err := os.WriteFile(filepath.Join(legacy, storage.FileManifest), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	target := filepath.Join(base, "mHost-go")

	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != "" {
		t.Fatalf("imported = %q, want empty", imported)
	}
	if len(issues) == 0 {
		t.Fatal("expected an issue for the unreadable source")
	}
	// 解析失败按可重试处理：下次启动还会再试
	if got := readImportStates(target)[legacy]; got != importStatusPending {
		t.Fatalf("import state = %q, want %q", got, importStatusPending)
	}
}

// #66 review：读不出来的历史目录，提示也只出现一次。
func TestImportLegacyDataReportsUnreadableDirOnce(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	if err := os.WriteFile(legacy, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write legacy file: %v", err)
	}
	target := filepath.Join(base, "mHost-go")

	_, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if len(issues) == 0 || issues[0].Code != "legacy_unreadable" {
		t.Fatalf("issues = %v, want an unreadable notice", issues)
	}
	_, issues = importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if len(issues) != 0 {
		t.Fatalf("issues = %v, want none on the second launch", issues)
	}
}

// #66 review：备份之后失败，必须把备份装回去——否则用户的 profile
// 滞留在备份目录里，提示又不指向备份，用户看着就是数据没了。
func TestImportLegacyDataRestoresBackupWhenCopyFails(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v2-full", legacy)
	target := filepath.Join(base, "mHost-go")
	if err := os.MkdirAll(filepath.Join(target, storage.DirProfiles, "hosts"), 0o700); err != nil {
		t.Fatalf("mkdir profiles: %v", err)
	}
	if err := os.WriteFile(filepath.Join(target, storage.FileManifest), []byte("{\n  \"version\": 2\n}\n"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	userProfile := filepath.Join(target, storage.DirProfiles, "hosts", "mine.json")
	if err := os.WriteFile(userProfile, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
	// 上一轮导入失败，等着重试
	if err := writeImportState(target, legacy, importStatusPending); err != nil {
		t.Fatalf("write state: %v", err)
	}

	// 复制失败（备份已经建立）
	faulty := storage.NewStore(storage.NewFaultyVolume(storage.NewOSVolume(), storage.Faults{
		FailCopy: func(string, string) bool { return true },
	}))
	if _, issues := importLegacyData(faulty, []string{legacy}, target); len(issues) == 0 {
		t.Fatal("expected an issue for the failed import")
	}
	// 用户的数据还在数据目录里
	if _, err := os.Stat(userProfile); err != nil {
		t.Fatalf("user profile lost after the failed import: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, storage.FileManifest)); err != nil {
		t.Fatalf("manifest lost after the failed import: %v", err)
	}
}

// #66 review：读不出来的历史目录是可重试的（权限恢复后还能导入），
// 只是提示不重复刷屏。
func TestImportLegacyDataRetriesUnreadableDir(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	if err := os.WriteFile(legacy, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write legacy file: %v", err)
	}
	target := filepath.Join(base, "mHost-go")

	importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	state := readImportStates(target)[legacy]
	if state != importStatusUnreadable {
		t.Fatalf("import state = %q, want %q", state, importStatusUnreadable)
	}
	if importStateTerminal(state) {
		t.Fatalf("state %q must stay retryable", state)
	}
}

// #66 review：一个候选失败不能把后面的候选饿死——Linux 上
// ~/.config/mHost 复制失败时，~/.local/share/mHost 里的真数据仍要能导入。
func TestImportLegacyDataContinuesAfterFailingCandidate(t *testing.T) {
	base := t.TempDir()
	broken := filepath.Join(base, "mHost")
	copyFixtureInto(t, "v2-full", broken)
	good := filepath.Join(base, "mHost-data")
	copyFixtureInto(t, "v2-full", good)
	target := filepath.Join(base, "mHost-go")

	// 只让第一个候选的复制失败
	faulty := storage.NewStore(storage.NewFaultyVolume(storage.NewOSVolume(), storage.Faults{
		FailCopy: func(dst, src string) bool {
			return strings.HasPrefix(src, broken+string(os.PathSeparator))
		},
	}))
	imported, issues := importLegacyData(faulty, []string{broken, good}, target)
	if imported != good {
		t.Fatalf("imported = %q, want %q (issues=%v)", imported, good, issues)
	}
	if _, err := os.Stat(filepath.Join(target, storage.FileManifest)); err != nil {
		t.Fatalf("manifest missing after import: %v", err)
	}
	found := false
	for _, issue := range issues {
		if issue.Code == "legacy_import_failed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("issues = %v, want a notice about the failing candidate", issues)
	}
}

// #66 review：历史目录当时没有 manifest（源应用还没写），之后补上了
// 仍要能导入——提示只出现一次，不影响重试。
func TestImportLegacyDataRetriesNonStorageDirAfterManifestAppears(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, "mHost")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "profiles.json"), []byte("{}"), 0o600); err != nil {
		t.Fatalf("write profiles: %v", err)
	}
	target := filepath.Join(base, "mHost-go")

	_, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if len(issues) == 0 || issues[0].Code != "legacy_not_storage" {
		t.Fatalf("issues = %v, want a not-storage notice", issues)
	}
	// 第二次不再提示
	_, issues = importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if len(issues) != 0 {
		t.Fatalf("issues = %v, want none on the second launch", issues)
	}

	// 源应用后来补上了 manifest：这时应该能导入
	copyFixtureInto(t, "v2-full", legacy)
	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{legacy}, target)
	if imported != legacy {
		t.Fatalf("imported = %q, want %q (issues=%v)", imported, legacy, issues)
	}
}

// #66 review：用不了的候选不能一直挡着后面的候选（Linux 上
// ~/.config/mHost 坏了，~/.local/share/mHost 里的数据仍要能导入）。
func TestImportLegacyDataSkipsUnusableCandidate(t *testing.T) {
	base := t.TempDir()
	broken := filepath.Join(base, "mHost")
	if err := os.MkdirAll(broken, 0o700); err != nil {
		t.Fatalf("mkdir broken: %v", err)
	}
	if err := os.WriteFile(filepath.Join(broken, storage.FileManifest), []byte("{\n  \"version\": 3,\n  \"app_version\": \"9.9.9\",\n  \"updated_at\": \"2024-03-15T08:30:00Z\"\n}\n"), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	good := filepath.Join(base, "mHost-data")
	copyFixtureInto(t, "v2-full", good)
	target := filepath.Join(base, "mHost-go")

	imported, issues := importLegacyData(storage.NewStore(storage.NewOSVolume()), []string{broken, good}, target)
	if imported != good {
		t.Fatalf("imported = %q, want %q", imported, good)
	}
	if _, err := os.Stat(filepath.Join(target, storage.FileManifest)); err != nil {
		t.Fatalf("manifest missing after import: %v", err)
	}
	// 坏候选的提示也要有：用户得知道那个目录里的数据没被用上
	found := false
	for _, issue := range issues {
		if issue.Code == "legacy_unusable" {
			found = true
		}
	}
	if !found {
		t.Fatalf("issues = %v, want a notice about the unusable candidate", issues)
	}
}
