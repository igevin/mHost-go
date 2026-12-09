package adblock

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// adblock.json 的读写规矩（与项目里其他持久化一致）：
//
//   - 文件缺失 = 首次运行，读到默认状态，不报错；
//   - 写入走原子替换（临时文件 → rename → 读回验证），崩溃不留半截文件；
//   - 文件损坏时**改名保留**再回到默认状态，绝不静默覆盖用户配置
//     （源项目 PR #131 review finding 0.2）；
//   - 缓存路径由 source_id 拼出来，source_id 来自磁盘，**必须是 UUID**
//     —— #117 的教训：拼路径之前不校验，等于允许读到存储目录之外。

const testSourceID = "3f2504e0-4f89-41d3-9a0c-0305e82c3301"

// TestLoadWithoutFileIsFirstRun 没有 adblock.json = 首次运行。
func TestLoadWithoutFileIsFirstRun(t *testing.T) {
	store := NewStore(t.TempDir())
	state, issues, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("first run must not report issues: %+v", issues)
	}
	if state.Enabled || len(state.Sources) != 0 || len(state.Whitelist) != 0 {
		t.Fatalf("state = %+v, want the default", state)
	}
	if !state.AutoRefreshEnabled || state.RefreshIntervalHours != 24 {
		t.Fatalf("state = %+v, want the default", state)
	}
}

// TestSaveThenLoadRoundTrip 写入后读回一致。
func TestSaveThenLoadRoundTrip(t *testing.T) {
	store := NewStore(t.TempDir())
	state := Default()
	state.Enabled = true
	state.Whitelist = []string{"trusted.example.com"}
	state.Sources = append(state.Sources, Source{
		ID:        testSourceID,
		Name:      "anti-AD",
		URL:       "https://anti-ad.net/hosts.txt",
		Enabled:   true,
		Response:  ResponseNXDomain,
		Format:    FormatDomains,
		RuleCount: 42,
	})
	if err := store.Save(state); err != nil {
		t.Fatalf("save: %v", err)
	}
	restored, issues, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %+v", issues)
	}
	if !restored.Enabled || len(restored.Sources) != 1 || len(restored.Whitelist) != 1 {
		t.Fatalf("state = %+v", restored)
	}
	source := restored.Sources[0]
	if source.ID != testSourceID || source.Response != ResponseNXDomain || source.Format != FormatDomains {
		t.Fatalf("source = %+v", source)
	}
	if source.RuleCount != 42 {
		t.Fatalf("rule count = %d", source.RuleCount)
	}
	if restored.Whitelist[0] != "trusted.example.com" {
		t.Fatalf("whitelist = %+v", restored.Whitelist)
	}
}

// TestSaveLeavesNoTemporaryFiles 原子替换不能留下临时文件。
func TestSaveLeavesNoTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	if err := store.Save(Default()); err != nil {
		t.Fatalf("save: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() != StateFileName {
			t.Fatalf("unexpected leftover file: %s", entry.Name())
		}
	}
}

// TestSaveWritesEveryFieldTheOtherAppNeeds 写出来的文件必须带全源项目要求的
// 字段（否则另一个应用读不进来）。
func TestSaveWritesEveryFieldTheOtherAppNeeds(t *testing.T) {
	store := NewStore(t.TempDir())
	state := Default()
	state.Sources = append(state.Sources, Source{ID: testSourceID, Name: "n", URL: "https://example.com"})
	if err := store.Save(state); err != nil {
		t.Fatalf("save: %v", err)
	}
	data, err := os.ReadFile(store.StatePath())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"enabled", "sources", "whitelist", "auto_refresh_enabled", "refresh_interval_hours"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("field %q is missing: %s", key, data)
		}
	}
	var sources []map[string]json.RawMessage
	if err := json.Unmarshal(raw["sources"], &sources); err != nil {
		t.Fatalf("unmarshal sources: %v", err)
	}
	for _, key := range []string{
		"source_id", "name", "url", "enabled", "response", "format",
		"last_fetched_at", "last_error", "rule_count", "etag",
		"rules_limit_override", "last_refresh_duration_ms", "last_refresh_failed_at",
	} {
		if _, ok := sources[0][key]; !ok {
			t.Fatalf("source field %q is missing: %s", key, data)
		}
	}
}

// TestSaveFailureKeepsThePreviousFile 写入失败时，原文件一个字节都不动，
// 也不留临时文件。
//
// 让失败发生在**建临时文件**那一步：把存储目录设成只读。这样目标文件还在，
// 可以逐字节比对 —— 之前那版测试是先把目标换成目录来让 rename 失败，原文件
// 早就不存在了，名字里承诺的事其实没验。
//
// root 不受权限位约束，这种情况下跳过。
func TestSaveFailureKeepsThePreviousFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: a read-only directory does not stop root")
	}
	dir := t.TempDir()
	store := NewStore(dir)
	first := Default()
	first.Enabled = true
	first.Whitelist = []string{"trusted.example.com"}
	if err := store.Save(first); err != nil {
		t.Fatalf("save: %v", err)
	}
	original, err := os.ReadFile(store.StatePath())
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	second := Default()
	second.Whitelist = []string{"other.example.com"}
	if err := store.Save(second); err == nil {
		t.Fatal("saving into a read-only directory must fail")
	}

	current, err := os.ReadFile(store.StatePath())
	if err != nil {
		t.Fatalf("read after the failed save: %v", err)
	}
	if string(current) != string(original) {
		t.Fatalf("the failed save changed the file:\n%s\nwant:\n%s", current, original)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() != StateFileName {
			t.Fatalf("a failed save left %q behind", entry.Name())
		}
	}
}

// TestSaveFailureLeavesNoTemporaryFiles rename 失败时也不能留临时文件：把
// 目标路径换成一个非空目录，rename 就会失败。
func TestSaveFailureLeavesNoTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	if err := os.Mkdir(store.StatePath(), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(store.StatePath(), "blocker"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}

	if err := store.Save(Default()); err == nil {
		t.Fatal("saving over a non-empty directory must fail")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() != StateFileName {
			t.Fatalf("a failed save left %q behind", entry.Name())
		}
	}
}

// TestLoadKeepsACorruptFileAside 文件损坏：改名保留 + 回到默认状态，
// 原文件一个字节都不丢。
func TestLoadKeepsACorruptFileAside(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	const corrupt = `{"enabled": true, "sources": [`
	if err := os.WriteFile(store.StatePath(), []byte(corrupt), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	state, issues, err := store.Load()
	if err != nil {
		t.Fatalf("a corrupt file must not be a hard error: %v", err)
	}
	if state.Enabled || len(state.Sources) != 0 {
		t.Fatalf("state = %+v, want the default", state)
	}
	if len(issues) != 1 {
		t.Fatalf("issues = %+v, want exactly one", issues)
	}
	if issues[0].Severity != SeverityError {
		t.Fatalf("issue severity = %q, want error: the user lost their configuration", issues[0].Severity)
	}
	if !strings.Contains(issues[0].Message, "corrupted") {
		t.Fatalf("the issue does not say the file is corrupted: %+v", issues[0])
	}
	if !strings.Contains(issues[0].Message, StateFileName+".corrupt-") {
		t.Fatalf("the issue does not name the backup file: %+v", issues[0])
	}

	// 规范路径上不能再有那个坏文件（否则下次保存会静默覆盖它）。
	if _, err := os.Stat(store.StatePath()); !os.IsNotExist(err) {
		t.Fatalf("the corrupt file is still at the canonical path (err=%v)", err)
	}
	// 备份文件带着原始字节。
	backups := corruptBackups(t, dir)
	if len(backups) != 1 {
		t.Fatalf("backups = %v, want exactly one", backups)
	}
	data, err := os.ReadFile(backups[0])
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if string(data) != corrupt {
		t.Fatalf("backup = %q, want the original bytes", data)
	}
}

// TestLoadDoesNotClobberAnExistingBackup 连续两次损坏不能互相覆盖：上一份
// 备份也是用户的配置，不能被这一次顶掉。
func TestLoadDoesNotClobberAnExistingBackup(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	for _, content := range []string{`{"first":`, `{"second":`} {
		if err := os.WriteFile(store.StatePath(), []byte(content), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		if _, _, err := store.Load(); err != nil {
			t.Fatalf("load: %v", err)
		}
	}
	backups := corruptBackups(t, dir)
	if len(backups) != 2 {
		t.Fatalf("backups = %v, want two distinct files", backups)
	}
	contents := map[string]bool{}
	for _, path := range backups {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read backup: %v", err)
		}
		contents[string(data)] = true
	}
	if !contents[`{"first":`] || !contents[`{"second":`] {
		t.Fatalf("both corruptions must be preserved, got %v", contents)
	}
}

// TestLoadTreatsNullAsCorrupt `null` 不是合法状态（Rust 侧反序列化到结构体
// 会报错）：必须按损坏处理，不能当成「全零状态」悄悄写回去。
func TestLoadTreatsNullAsCorrupt(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "null", content: "null"},
		{name: "array", content: "[]"},
		{name: "string", content: `"enabled"`},
		{name: "number", content: "42"},
		{name: "empty file", content: ""},
		{name: "wrong field type", content: `{"enabled": "yes"}`},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			dir := t.TempDir()
			store := NewStore(dir)
			if err := os.WriteFile(store.StatePath(), []byte(testCase.content), 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
			state, issues, err := store.Load()
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if len(issues) != 1 || issues[0].Code != "corrupt_state" {
				t.Fatalf("issues = %+v, want one corrupt_state issue", issues)
			}
			// 回到默认状态，而不是零值状态。
			if !state.AutoRefreshEnabled || state.RefreshIntervalHours != 24 {
				t.Fatalf("state = %+v, want the default (not the zero value)", state)
			}
			if len(corruptBackups(t, dir)) != 1 {
				t.Fatal("the unreadable file must be kept aside")
			}
		})
	}
}

// TestLoadReportsAnInvalidSourceID 来源 id 会被拼进缓存路径，而它来自磁盘：
// 非 UUID 的 id 必须报出来，且**不能**用来拼路径（#117 的教训）。
func TestLoadReportsAnInvalidSourceID(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	document := `{
  "enabled": true,
  "sources": [
    {"source_id": "../../../../etc/passwd", "name": "escape", "url": "https://example.com",
     "enabled": true, "response": "zero_address", "format": "hosts", "rule_count": 0}
  ],
  "whitelist": [],
  "auto_refresh_enabled": true,
  "refresh_interval_hours": 24
}`
	if err := os.WriteFile(store.StatePath(), []byte(document), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	state, issues, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	// 条目本身要留着：它是用户的配置，不能因为 id 非法就悄悄删掉。
	if len(state.Sources) != 1 {
		t.Fatalf("sources = %+v, want the entry to be kept", state.Sources)
	}
	if len(issues) != 1 || issues[0].Code != "invalid_source_id" || issues[0].Severity != SeverityError {
		t.Fatalf("issues = %+v, want one invalid_source_id error", issues)
	}
	if !strings.Contains(issues[0].Message, "../../../../etc/passwd") {
		t.Fatalf("the issue does not name the bad id: %+v", issues[0])
	}
	// 但任何拼路径的操作都必须拒绝。
	if _, err := store.CachePath("../../../../etc/passwd"); err == nil {
		t.Fatal("a non-UUID source id must not be turned into a path")
	}
	if _, _, err := store.ReadCache("../../../../etc/passwd"); err == nil {
		t.Fatal("reading a cache for a non-UUID source id must fail")
	}
	if err := store.WriteCache("../../../../etc/passwd", []byte("x")); err == nil {
		t.Fatal("writing a cache for a non-UUID source id must fail")
	}
	if err := store.DeleteCache("../../../../etc/passwd"); err == nil {
		t.Fatal("deleting a cache for a non-UUID source id must fail")
	}
}

// TestLoadReportsUnknownEnumValues 另一个应用（可能是更新的版本）写了我们
// 不认识的 response / format：必须报出来，不能悄悄按默认值处理。
func TestLoadReportsUnknownEnumValues(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	document := `{
  "enabled": true,
  "sources": [
    {"source_id": "` + testSourceID + `", "name": "n", "url": "https://example.com",
     "enabled": true, "response": "sinkhole", "format": "rpz", "rule_count": 0}
  ],
  "whitelist": [],
  "auto_refresh_enabled": true,
  "refresh_interval_hours": 24
}`
	if err := os.WriteFile(store.StatePath(), []byte(document), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	state, issues, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(state.Sources) != 1 {
		t.Fatalf("sources = %+v", state.Sources)
	}
	// 兜底值：response 未知时仍然要能拦（zero_address 是「继续拦」的默认值）。
	if state.Sources[0].Response != ResponseZeroAddress {
		t.Fatalf("response = %q, want the blocking default", state.Sources[0].Response)
	}
	if state.Sources[0].Format != FormatHosts {
		t.Fatalf("format = %q, want the source project's default", state.Sources[0].Format)
	}
	if len(issues) != 2 {
		t.Fatalf("issues = %+v, want one per unknown enum", issues)
	}
	for _, issue := range issues {
		if issue.Severity != SeverityError {
			t.Fatalf("issue = %+v, want error severity", issue)
		}
	}
}

// TestLoadKeepsInvalidWhitelistEntriesAsWritten 白名单里的非法条目：Load
// **原样保留**（不写回就不该丢用户配置），也**不报** —— 报的是
// CompileRules / Sync（它才是决定引擎行为的那一次），两处都报会让界面显示
// 重复的警告。
func TestLoadKeepsInvalidWhitelistEntriesAsWritten(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	document := `{
  "enabled": true,
  "sources": [],
  "whitelist": ["trusted.example.com", "*.wildcard.example.com", "ADS.Example.com."],
  "auto_refresh_enabled": true,
  "refresh_interval_hours": 24
}`
	if err := os.WriteFile(store.StatePath(), []byte(document), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	state, issues, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(state.Whitelist) != 3 {
		t.Fatalf("whitelist = %+v, want the entries kept as written", state.Whitelist)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %+v, want none: CompileRules reports whitelist problems", issues)
	}

	// 真正报问题的地方：编译规则时。
	rules, compileIssues := CompileRules(store, state)
	if len(rules.Whitelist) != 2 {
		t.Fatalf("whitelist = %v, want the two valid entries (normalized)", rules.Whitelist)
	}
	if rules.Whitelist[0] != "trusted.example.com" || rules.Whitelist[1] != "ads.example.com" {
		t.Fatalf("whitelist = %v", rules.Whitelist)
	}
	if len(compileIssues) != 1 || compileIssues[0].Code != "invalid_whitelist_entry" {
		t.Fatalf("issues = %+v, want one invalid_whitelist_entry", compileIssues)
	}
	if compileIssues[0].Severity != SeverityWarning {
		t.Fatalf("severity = %q, want warning", compileIssues[0].Severity)
	}
}

// TestCacheRoundTrip 缓存的写、读、删。
func TestCacheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)

	if _, ok, err := store.ReadCache(testSourceID); err != nil || ok {
		t.Fatalf("read before write: ok=%v err=%v", ok, err)
	}
	content := []byte("0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com")
	if err := store.WriteCache(testSourceID, content); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, ok, err := store.ReadCache(testSourceID)
	if err != nil || !ok {
		t.Fatalf("read: ok=%v err=%v", ok, err)
	}
	if got != string(content) {
		t.Fatalf("cache = %q, want %q", got, content)
	}
	if err := store.DeleteCache(testSourceID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok, err := store.ReadCache(testSourceID); err != nil || ok {
		t.Fatalf("read after delete: ok=%v err=%v", ok, err)
	}
	// 再删一次是幂等的。
	if err := store.DeleteCache(testSourceID); err != nil {
		t.Fatalf("delete again: %v", err)
	}
}

// TestCachePathLayout 缓存文件在 adblock-cache/{source_id}.txt，与源项目
// 的布局一致（两边共用一个存储目录时能互相看到对方的缓存）。
func TestCachePathLayout(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	path, err := store.CachePath(testSourceID)
	if err != nil {
		t.Fatalf("cache path: %v", err)
	}
	want := filepath.Join(dir, CacheDirName, testSourceID+".txt")
	if path != want {
		t.Fatalf("cache path = %q, want %q", path, want)
	}
}

// TestCachePathRejectsNonUUIDIDs 拼缓存路径之前必须是 UUID。
func TestCachePathRejectsNonUUIDIDs(t *testing.T) {
	store := NewStore(t.TempDir())
	tests := []struct {
		name   string
		id     string
		wantOK bool
	}{
		{name: "path escape", id: "../../etc/passwd"},
		{name: "absolute", id: "/etc/passwd"},
		{name: "separator", id: "a/b"},
		{name: "backslash", id: `a\b`},
		{name: "empty", id: ""},
		{name: "not a uuid", id: "anti-ad"},
		{name: "wrong length", id: "3f2504e0-4f89-41d3-9a0c-0305e82c330"},
		{name: "wrong characters", id: "3f2504e0-4f89-41d3-9a0c-0305e82c330z"},
		{name: "uppercase is still a uuid", id: "3F2504E0-4F89-41D3-9A0C-0305E82C3301", wantOK: true},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := store.CachePath(testCase.id)
			if testCase.wantOK {
				if err != nil {
					t.Fatalf("CachePath(%q): %v", testCase.id, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("CachePath(%q) must fail", testCase.id)
			}
		})
	}
}

// TestSaveIsAtomicForCacheToo 缓存写入同样不能留临时文件。
func TestSaveIsAtomicForCacheToo(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	if err := store.WriteCache(testSourceID, []byte("0.0.0.0 a.example.com")); err != nil {
		t.Fatalf("write: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, CacheDirName))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != testSourceID+".txt" {
		t.Fatalf("cache dir = %v, want only the cache file", entries)
	}
}

// TestSaveOverwritesThePreviousState 重复保存是整份替换，不留旧字段。
func TestSaveOverwritesThePreviousState(t *testing.T) {
	store := NewStore(t.TempDir())
	first := Default()
	first.Enabled = true
	first.Whitelist = []string{"a.example.com"}
	if err := store.Save(first); err != nil {
		t.Fatalf("save: %v", err)
	}
	second := Default()
	if err := store.Save(second); err != nil {
		t.Fatalf("save: %v", err)
	}
	restored, _, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if restored.Enabled || len(restored.Whitelist) != 0 {
		t.Fatalf("state = %+v, want the second save to fully replace the first", restored)
	}
}

// TestSaveAllowsAnInvalidSourceID 状态里带着非法来源 id 时照样能写盘。
//
// 写盘不危险 —— 危险的是拿它拼路径，而拼路径的地方都先过 isUUID。这里
// 拒绝的话用户会陷入死局：Load 保留了坏条目（不能静默删配置），Save 又不
// 让写，连「关掉广告屏蔽」都做不到。坏条目由 Load 报出来。
func TestSaveAllowsAnInvalidSourceID(t *testing.T) {
	store := NewStore(t.TempDir())
	state := Default()
	state.Sources = append(state.Sources, Source{ID: "../escape", Name: "n", URL: "https://example.com"})
	if err := store.Save(state); err != nil {
		t.Fatalf("save: %v", err)
	}
	restored, issues, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(restored.Sources) != 1 || restored.Sources[0].ID != "../escape" {
		t.Fatalf("sources = %+v, want the entry kept", restored.Sources)
	}
	if len(issues) != 1 || issues[0].Code != "invalid_source_id" {
		t.Fatalf("issues = %+v, want the id to be reported", issues)
	}
	// 边界在路径层：这个 id 永远拼不出路径。
	if _, err := store.CachePath("../escape"); err == nil {
		t.Fatal("a non-UUID source id must never be turned into a path")
	}
	// 存储目录外没有多出任何文件。
	if _, err := os.Stat(filepath.Join(filepath.Dir(store.Directory()), "escape.txt")); err == nil {
		t.Fatal("saving must not write outside the storage directory")
	}
}

// TestSaveNormalizesTimestampsToUTC 写出去的时间是 RFC 3339 的 UTC 形式，
// 与源项目（chrono 的 DateTime<Utc>）一致。
func TestSaveNormalizesTimestampsToUTC(t *testing.T) {
	store := NewStore(t.TempDir())
	state := Default()
	state.Sources = append(state.Sources, Source{ID: testSourceID, Name: "n", URL: "https://example.com"})
	zone := time.FixedZone("UTC+8", 8*3600)
	fetched := time.Date(2026, 11, 1, 16, 0, 0, 0, zone)
	state.Sources[0].LastFetchedAt = &fetched
	if err := store.Save(state); err != nil {
		t.Fatalf("save: %v", err)
	}
	data, err := os.ReadFile(store.StatePath())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(data), `"2026-11-01T08:00:00Z"`) {
		t.Fatalf("timestamp is not UTC RFC 3339: %s", data)
	}
}

// corruptBackups 列出目录里的损坏备份文件。
func corruptBackups(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	var paths []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), StateFileName+".corrupt-") {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	return paths
}

// TestLoadRejectsANullSourceEntry 来源列表里出现 `null` 或非对象：整份文件
// 按损坏处理（与源项目的 serde 一致），而不是解成一个零值来源。
func TestLoadRejectsANullSourceEntry(t *testing.T) {
	tests := []struct {
		name     string
		document string
	}{
		{
			name: "null source",
			document: `{"enabled": true, "sources": [null], "whitelist": [],
			             "auto_refresh_enabled": true, "refresh_interval_hours": 24}`,
		},
		{
			name: "source is a string",
			document: `{"enabled": true, "sources": ["ads"], "whitelist": [],
			             "auto_refresh_enabled": true, "refresh_interval_hours": 24}`,
		},
		{
			name: "source is a number",
			document: `{"enabled": true, "sources": [42], "whitelist": [],
			             "auto_refresh_enabled": true, "refresh_interval_hours": 24}`,
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			dir := t.TempDir()
			store := NewStore(dir)
			if err := os.WriteFile(store.StatePath(), []byte(testCase.document), 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
			state, issues, err := store.Load()
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if len(issues) != 1 || issues[0].Code != "corrupt_state" {
				t.Fatalf("issues = %+v, want one corrupt_state issue", issues)
			}
			if len(state.Sources) != 0 || state.Enabled {
				t.Fatalf("state = %+v, want the default", state)
			}
			if len(corruptBackups(t, dir)) != 1 {
				t.Fatal("the corrupt file must be kept aside")
			}
		})
	}
}

// TestUnmarshalRejectsNull 状态与来源的 UnmarshalJSON 都拒绝非对象：直接
// json.Unmarshal 一个 `null` 不能静默得到零值。
func TestUnmarshalRejectsNull(t *testing.T) {
	var state State
	if err := json.Unmarshal([]byte("null"), &state); err == nil {
		t.Fatalf("unmarshalling null into a state must fail, got %+v", state)
	}
	var source Source
	if err := json.Unmarshal([]byte("null"), &source); err == nil {
		t.Fatalf("unmarshalling null into a source must fail, got %+v", source)
	}
	if err := json.Unmarshal([]byte("[]"), &state); err == nil {
		t.Fatalf("unmarshalling an array into a state must fail, got %+v", state)
	}
}

// TestLoadReportsNegativeNumbers 负数的刷新间隔与规则数：源项目的 u32 /
// usize 会判为损坏；这里夹到 0 并报出来（坏值可见、又不丢整份配置）。
func TestLoadReportsNegativeNumbers(t *testing.T) {
	store := NewStore(t.TempDir())
	document := `{
  "enabled": true,
  "sources": [
    {"source_id": "` + testSourceID + `", "name": "n", "url": "https://example.com",
     "enabled": true, "response": "zero_address", "format": "hosts", "rule_count": -1}
  ],
  "whitelist": [],
  "auto_refresh_enabled": true,
  "refresh_interval_hours": -5
}`
	if err := os.WriteFile(store.StatePath(), []byte(document), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	state, issues, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if state.RefreshIntervalHours != 0 {
		t.Fatalf("refresh interval = %d, want it clamped to 0", state.RefreshIntervalHours)
	}
	if state.Sources[0].RuleCount != 0 {
		t.Fatalf("rule count = %d, want it clamped to 0", state.Sources[0].RuleCount)
	}
	if len(issues) != 2 {
		t.Fatalf("issues = %+v, want one per negative number", issues)
	}
	for _, issue := range issues {
		if issue.Severity != SeverityWarning {
			t.Fatalf("issue = %+v, want warning", issue)
		}
	}
	// 夹到 0 之后存回去不会写出负数。
	if err := store.Save(state); err != nil {
		t.Fatalf("save: %v", err)
	}
	data, err := os.ReadFile(store.StatePath())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(string(data), "-5") || strings.Contains(string(data), "-1") {
		t.Fatalf("a negative number survived the round trip: %s", data)
	}
}

// TestLoadDoesNotReportASourceWithoutAURL URL 为空的来源：Load **不报** ——
// 它影响的是「加载规则」，由 CompileRules / Sync 报（与白名单同一口径，
// 避免界面显示重复的警告）。
func TestLoadDoesNotReportASourceWithoutAURL(t *testing.T) {
	store := NewStore(t.TempDir())
	document := `{
  "enabled": true,
  "sources": [
    {"source_id": "` + testSourceID + `", "name": "no url", "url": "",
     "enabled": true, "response": "zero_address", "format": "hosts", "rule_count": 0}
  ],
  "whitelist": [],
  "auto_refresh_enabled": true,
  "refresh_interval_hours": 24
}`
	if err := os.WriteFile(store.StatePath(), []byte(document), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	state, issues, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %+v, want none: CompileRules reports it", issues)
	}
	if len(state.Sources) != 1 || state.Sources[0].URL != "" {
		t.Fatalf("sources = %+v, want the entry kept as written", state.Sources)
	}
}

// TestSweepTemporaries 崩溃残留的临时文件在启动时清掉；别的文件一个都不动。
func TestSweepTemporaries(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	if err := store.Save(Default()); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := store.WriteCache(testSourceID, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}

	// 模拟两次崩溃：状态目录与缓存目录各留一个临时文件。
	stateTemporary := filepath.Join(dir, "."+StateFileName+".tmp-123456")
	cacheTemporary := filepath.Join(dir, CacheDirName, "."+testSourceID+CacheFileExtension+".tmp-789")
	for _, path := range []string{stateTemporary, cacheTemporary} {
		if err := os.WriteFile(path, []byte("half written"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", path, err)
		}
	}
	// 别的文件不能动：损坏备份、缓存、用户自己的文件。
	keep := []string{
		filepath.Join(dir, StateFileName+".corrupt-20260101000000000000"),
		filepath.Join(dir, CacheDirName, testSourceID+CacheFileExtension),
		filepath.Join(dir, "notes.md"),
	}
	for _, path := range keep {
		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", path, err)
		}
	}

	removed, err := store.SweepTemporaries()
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	for _, path := range []string{stateTemporary, cacheTemporary} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s survived the sweep (err=%v)", path, err)
		}
	}
	for _, path := range append(keep, store.StatePath()) {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s was removed by the sweep: %v", path, err)
		}
	}

	// 再扫一次是幂等的。
	if removed, err := store.SweepTemporaries(); err != nil || removed != 0 {
		t.Fatalf("second sweep: removed=%d err=%v", removed, err)
	}
}

// TestSweepTemporariesWithoutDirectories 目录不存在时不算错。
func TestSweepTemporariesWithoutDirectories(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "missing"))
	removed, err := store.SweepTemporaries()
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if removed != 0 {
		t.Fatalf("removed = %d, want 0", removed)
	}
}

// TestSweepTemporariesLeavesOtherComponentsAlone 清扫必须只删本包自己的
// 临时文件：别的组件的临时文件（internal/storage 的 `.tmp-<hex>`）、损坏
// 备份、缓存、用户文件都不能动。
//
// 宽判定（「隐藏文件 + 含 .tmp-」）会把别人**正在写**的临时文件删掉，那次
// 写入就会失败。
func TestSweepTemporariesLeavesOtherComponentsAlone(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	if err := store.Save(Default()); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := store.WriteCache(testSourceID, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}

	foreign := []string{
		filepath.Join(dir, ".tmp-9f2c1a"),                                                // internal/storage 的原子写临时文件
		filepath.Join(dir, ".tmp-9f2c1a.txt"),                                            // 别的组件的 .txt 临时文件（不是 UUID 干）
		filepath.Join(dir, "."+StateFileName+".tmp-abc"),                                 // 本包的：应该删
		filepath.Join(dir, CacheDirName, "."+testSourceID+CacheFileExtension+".tmp-abc"), // 本包的：应该删
		filepath.Join(dir, StateFileName+".corrupt-20260101000000000000"),
		filepath.Join(dir, "notes.md"),
	}
	for _, path := range foreign {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", path, err)
		}
	}

	removed, err := store.SweepTemporaries()
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if removed != 2 {
		t.Fatalf("removed = %d, want only the two adblock temporaries", removed)
	}
	for _, path := range foreign {
		_, err := os.Stat(path)
		ours := strings.HasPrefix(filepath.Base(path), "."+StateFileName+".tmp-") ||
			strings.Contains(path, CacheDirName+string(filepath.Separator)+"."+testSourceID)
		if ours {
			if !os.IsNotExist(err) {
				t.Fatalf("%s should have been swept (err=%v)", path, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s must survive the sweep: %v", path, err)
		}
	}
}

// TestStoreCustomBlocksRoundTrip 自定义屏蔽域名存在独立侧车文件中，
// 不修改 adblock.json 的字段结构，保持与原版 mHost 完全兼容（#187）。
func TestStoreCustomBlocksRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)

	// 缺失文件视为首次使用，返回空切片且无错误。
	initial, issues, err := store.LoadCustomBlocks()
	if err != nil || len(issues) != 0 || len(initial) != 0 {
		t.Fatalf("initial = (%v, %+v, %v), want empty", initial, issues, err)
	}

	if err := store.SaveCustomBlocks([]string{"ads.example.com", "tracker.example.net"}); err != nil {
		t.Fatalf("save custom blocks: %v", err)
	}
	// 不应触发创建或改动 adblock.json。
	if _, err := os.Stat(store.StatePath()); !os.IsNotExist(err) {
		t.Fatalf("SaveCustomBlocks must not touch adblock.json (stat err=%v)", err)
	}

	loaded, issues, err := store.LoadCustomBlocks()
	if err != nil || len(issues) != 0 {
		t.Fatalf("load custom blocks: issues=%+v err=%v", issues, err)
	}
	if len(loaded) != 2 || loaded[0] != "ads.example.com" || loaded[1] != "tracker.example.net" {
		t.Fatalf("loaded = %v, want [ads.example.com tracker.example.net]", loaded)
	}

	// 损坏的自定义文件返回 warning 且不阻止主服务启动。
	if err := os.WriteFile(store.CustomBlocksPath(), []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("corrupt custom file: %v", err)
	}
	corruptLoaded, corruptIssues, err := store.LoadCustomBlocks()
	if err != nil {
		t.Fatalf("corrupt custom file must not fail startup: %v", err)
	}
	if len(corruptLoaded) != 0 || len(corruptIssues) == 0 {
		t.Fatalf("corrupt load = (%v, %+v), want empty + warning issue", corruptLoaded, corruptIssues)
	}
}

func TestStoreCustomConfigPersistsCNAMECloakingWithoutTouchingAdBlockJSON(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)

	// 首次加载：CNAMECloaking 默认开启。
	cfg, issues, err := store.LoadCustomConfig()
	if err != nil || len(issues) != 0 || !cfg.CNAMECloaking || len(cfg.Domains) != 0 {
		t.Fatalf("initial config = (%+v, %+v, %v), want CNAMECloaking=true and empty domains", cfg, issues, err)
	}

	// 关闭 CNAMECloaking 并保留自定义域名。
	if err := store.SaveCustomConfig(CustomConfig{
		Domains:       []string{"ads.example.com"},
		CNAMECloaking: false,
	}); err != nil {
		t.Fatalf("save custom config: %v", err)
	}
	if _, err := os.Stat(store.StatePath()); !os.IsNotExist(err) {
		t.Fatalf("SaveCustomConfig must not touch adblock.json (err=%v)", err)
	}

	loaded, issues, err := store.LoadCustomConfig()
	if err != nil || len(issues) != 0 {
		t.Fatalf("reload custom config: issues=%+v err=%v", issues, err)
	}
	if loaded.CNAMECloaking || len(loaded.Domains) != 1 || loaded.Domains[0] != "ads.example.com" {
		t.Fatalf("loaded = %+v, want CNAMECloaking=false and [ads.example.com]", loaded)
	}
}

func TestWriteFileAtomicLargePayloadStreamingReadback(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)

	// 构造超过 128KB 的缓存内容，跨越多个 32KB 流式校验块。
	var b strings.Builder
	for i := 0; i < 6000; i++ {
		b.WriteString("0.0.0.0 ad-entry.subdomain.example.com\n")
	}
	payload := []byte(b.String())
	if err := store.WriteCache(testSourceID, payload); err != nil {
		t.Fatalf("WriteCache large payload: %v", err)
	}
	got, ok, err := store.ReadCache(testSourceID)
	if err != nil || !ok || got != b.String() {
		t.Fatalf("ReadCache mismatch: ok=%v err=%v len=%d want=%d", ok, err, len(got), len(payload))
	}
}
