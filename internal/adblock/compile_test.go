package adblock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 状态 + 缓存 → 引擎规则：这一层决定「界面上看到的配置」与「引擎里实际生效
// 的规则」是不是一回事。

// stateWithSources 建一个带来源的状态。
//
// 没写 URL 的来源补一个默认地址：URL 为空本身是一条要被报出来的问题
// （见 TestCompileRulesReportsASourceWithoutURL），这里别让无关的告警盖住
// 每个用例真正要测的东西。
func stateWithSources(t *testing.T, sources ...Source) State {
	t.Helper()
	state := Default()
	state.Enabled = true
	for _, source := range sources {
		if source.URL == "" {
			source.URL = "https://example.com/list.txt"
		}
		state.Sources = append(state.Sources, source)
	}
	return state
}

func TestCompileRulesGroupsSourcesByResponse(t *testing.T) {
	store := NewStore(t.TempDir())
	zeroID := "11111111-1111-4111-8111-111111111111"
	nxID := "22222222-2222-4222-8222-222222222222"
	if err := store.WriteCache(zeroID, []byte("0.0.0.0 ads.example.com\n0.0.0.0 banner.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	if err := store.WriteCache(nxID, []byte("0.0.0.0 tracker.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t,
		Source{ID: zeroID, Name: "zero", Enabled: true, Response: ResponseZeroAddress, Format: FormatHosts},
		Source{ID: nxID, Name: "nx", Enabled: true, Response: ResponseNXDomain, Format: FormatDomains},
	)
	state.Whitelist = []string{"Trusted.Example.com", "*.bad.example.com"}

	rules, issues := CompileRules(store, state)
	if len(issues) != 1 || issues[0].Code != "invalid_whitelist_entry" {
		t.Fatalf("issues = %+v, want only the whitelist warning", issues)
	}
	if len(rules.ZeroAddress) != 2 || len(rules.NXDomain) != 1 {
		t.Fatalf("rules = %+v", rules)
	}
	if rules.NXDomain[0] != "tracker.example.com" {
		t.Fatalf("nxdomain rules = %v", rules.NXDomain)
	}
	if len(rules.Whitelist) != 1 || rules.Whitelist[0] != "trusted.example.com" {
		t.Fatalf("whitelist = %v, want the normalized valid entry", rules.Whitelist)
	}
}

// TestCompileRulesWithoutTheMasterSwitch 广告屏蔽关着时不装屏蔽规则
// （省内存），白名单照常编译 —— 白名单是用户配置，不该因为关着就丢。
func TestCompileRulesWithoutTheMasterSwitch(t *testing.T) {
	store := NewStore(t.TempDir())
	id := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(id, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t, Source{ID: id, Name: "zero", Enabled: true, Response: ResponseZeroAddress})
	state.Enabled = false
	state.Whitelist = []string{"trusted.example.com"}

	rules, issues := CompileRules(store, state)
	if len(issues) != 0 {
		t.Fatalf("issues = %+v", issues)
	}
	// 关着也照样编译屏蔽规则（#138）：这样打开开关不需要重读缓存。关着
	// 的时候引擎第一步就放行，规则只是留在内存里。
	if len(rules.ZeroAddress) != 1 {
		t.Fatalf("block rules must still be compiled while disabled: %+v", rules)
	}
	if len(rules.Whitelist) != 1 {
		t.Fatalf("whitelist = %v", rules.Whitelist)
	}

	engine := NewEngine()
	engine.Apply(rules, state.Enabled)
	if action := engine.Check("ads.example.com"); action != ActionNone {
		t.Fatalf("action = %v, want none while disabled", action)
	}
}

// TestCompileRulesSkipsDisabledSources 停用的来源不参与编译。
func TestCompileRulesSkipsDisabledSources(t *testing.T) {
	store := NewStore(t.TempDir())
	id := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(id, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t, Source{ID: id, Name: "zero", Enabled: false, Response: ResponseZeroAddress})

	rules, issues := CompileRules(store, state)
	if len(issues) != 0 {
		t.Fatalf("a disabled source must not raise issues: %+v", issues)
	}
	if len(rules.ZeroAddress) != 0 {
		t.Fatalf("rules = %+v", rules)
	}
}

// TestCompileRulesReportsASourceWithoutCache 从没抓过的来源：报出来，其余
// 来源照常编译。
func TestCompileRulesReportsASourceWithoutCache(t *testing.T) {
	store := NewStore(t.TempDir())
	cached := "11111111-1111-4111-8111-111111111111"
	missing := "22222222-2222-4222-8222-222222222222"
	if err := store.WriteCache(cached, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t,
		Source{ID: cached, Name: "cached", Enabled: true, Response: ResponseZeroAddress},
		Source{ID: missing, Name: "never fetched", Enabled: true, Response: ResponseZeroAddress},
	)

	rules, issues := CompileRules(store, state)
	if len(rules.ZeroAddress) != 1 {
		t.Fatalf("rules = %+v", rules)
	}
	if len(issues) != 1 || issues[0].Code != "source_without_cache" {
		t.Fatalf("issues = %+v, want one source_without_cache", issues)
	}
	if issues[0].Severity != SeverityWarning {
		t.Fatalf("severity = %q, want warning", issues[0].Severity)
	}
	if !strings.Contains(issues[0].Message, "never fetched") {
		t.Fatalf("the issue does not name the source: %+v", issues[0])
	}
}

// TestCompileRulesSkipsAnInvalidSourceID 非 UUID 的来源 id：不读它的缓存
// （#117 的教训：拼路径之前必须是 UUID）。**不报** —— 结构性问题由 Load 报，
// 两边都报会让界面显示两条一样的警告。
func TestCompileRulesSkipsAnInvalidSourceID(t *testing.T) {
	store := NewStore(t.TempDir())
	state := stateWithSources(t, Source{
		ID:       "../../etc/passwd",
		Name:     "escape",
		Enabled:  true,
		Response: ResponseZeroAddress,
	})
	rules, issues := CompileRules(store, state)
	if len(rules.ZeroAddress) != 0 {
		t.Fatalf("rules = %+v", rules)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %+v, want none: Load reports structural problems", issues)
	}
}

// TestCompileRulesFallsBackToBlockingForAnUnknownResponse 不认识的应答类型：
// 按「继续拦」兜底（zero_address），**不报**（Load 报）。
func TestCompileRulesFallsBackToBlockingForAnUnknownResponse(t *testing.T) {
	store := NewStore(t.TempDir())
	id := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(id, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t, Source{ID: id, Name: "weird", Enabled: true, Response: Response("sinkhole")})

	rules, issues := CompileRules(store, state)
	if len(rules.ZeroAddress) != 1 {
		t.Fatalf("rules = %+v, want the fallback to still block", rules)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %+v, want none: Load reports unknown enums", issues)
	}
}

// TestCompileRulesFallsBackWhileDisabled 开关关着时兜底行为一样：不装屏蔽
// 规则，也不报结构性问题。
func TestCompileRulesFallsBackWhileDisabled(t *testing.T) {
	store := NewStore(t.TempDir())
	id := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(id, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t, Source{ID: id, Name: "weird", Enabled: true, Response: Response("sinkhole")})
	state.Enabled = false

	rules, issues := CompileRules(store, state)
	// 不认识的应答方式按「继续拦」兜底，关着也照样编译（#138）。
	if len(rules.ZeroAddress) != 1 {
		t.Fatalf("block rules must still be compiled while disabled: %+v", rules)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %+v", issues)
	}
}

// TestCompileRulesReportsAHandEditedCache 缓存被手工改坏：解析不了的行要
// 报出来（缓存本该是规范化文本，出现坏行说明有人动过它）。
func TestCompileRulesReportsAHandEditedCache(t *testing.T) {
	store := NewStore(t.TempDir())
	id := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(id, []byte("0.0.0.0 ads.example.com\nthis is not a hosts line")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t, Source{ID: id, Name: "edited", Enabled: true, Response: ResponseZeroAddress})

	rules, issues := CompileRules(store, state)
	if len(rules.ZeroAddress) != 1 {
		t.Fatalf("rules = %+v", rules)
	}
	if len(issues) != 1 || issues[0].Code != "cache_parse_errors" {
		t.Fatalf("issues = %+v", issues)
	}
	if issues[0].Severity != SeverityWarning {
		t.Fatalf("severity = %q, want warning", issues[0].Severity)
	}
}

// TestCompileRulesNeverWritesAnything 编译是只读的：状态文件与缓存都不能
// 被它改动。
func TestCompileRulesNeverWritesAnything(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	id := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(id, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t, Source{ID: id, Name: "zero", Enabled: true, Response: ResponseZeroAddress})

	before := snapshotDir(t, dir)
	if _, _ = CompileRules(store, state); true {
	}
	if after := snapshotDir(t, dir); after != before {
		t.Fatalf("compiling changed the storage directory:\nbefore %v\nafter  %v", before, after)
	}
}

// TestEngineSyncAppliesStateAtomically Sync 一步完成「编译 + 换入 + 开关」。
func TestEngineSyncAppliesStateAtomically(t *testing.T) {
	store := NewStore(t.TempDir())
	id := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(id, []byte("0.0.0.0 ads.example.com\n0.0.0.0 banner.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t, Source{ID: id, Name: "zero", Enabled: true, Response: ResponseZeroAddress})
	state.Whitelist = []string{"trusted.example.com"}

	engine := NewEngine()
	issues := engine.Sync(store, state)
	if len(issues) != 0 {
		t.Fatalf("issues = %+v", issues)
	}
	view := engine.View()
	if !view.Enabled || view.ZeroAddress != 2 || view.Whitelist != 1 {
		t.Fatalf("view = %+v", view)
	}
	if action := engine.Check("ads.example.com"); action != ActionZeroAddress {
		t.Fatalf("action = %v", action)
	}
	if action := engine.Check("trusted.example.com"); action != ActionNone {
		t.Fatalf("whitelisted domain = %v", action)
	}

	// 关掉：规则与开关一起换。
	state.Enabled = false
	if issues := engine.Sync(store, state); len(issues) != 0 {
		t.Fatalf("issues = %+v", issues)
	}
	if engine.Enabled() {
		t.Fatal("the engine must be disabled")
	}
	// 规则留在引擎里（切开关不重读缓存，#138），但关着就是什么都不拦。
	if engine.View().ZeroAddress != 2 {
		t.Fatalf("view = %+v, want the rules kept while disabled", engine.View())
	}
	if action := engine.Check("ads.example.com"); action != ActionNone {
		t.Fatalf("action = %v while disabled", action)
	}

	// 打开开关走增量路径：规则原样沿用，裁决立刻恢复。
	engine.SetEnabled(true)
	if action := engine.Check("ads.example.com"); action != ActionZeroAddress {
		t.Fatalf("action = %v after re-enabling", action)
	}
}

// snapshotDir 列出目录里的文件与内容摘要，用来确认「什么都没改」。
func snapshotDir(t *testing.T, dir string) string {
	t.Helper()
	var builder strings.Builder
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		builder.WriteString(relative)
		if info.IsDir() {
			builder.WriteString("/\n")
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		builder.WriteString(":" + string(data) + "\n")
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return builder.String()
}

// TestCompileRulesReportsAnEmptyCache 缓存文件在、但里面一条规则都没有：
// 报出来（刷新不会写出这样的缓存，多半是被手工清空或被别的程序改写）。
func TestCompileRulesReportsAnEmptyCache(t *testing.T) {
	store := NewStore(t.TempDir())
	id := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(id, []byte("")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t, Source{ID: id, Name: "emptied", Enabled: true, Response: ResponseZeroAddress})

	rules, issues := CompileRules(store, state)
	if len(rules.ZeroAddress) != 0 {
		t.Fatalf("rules = %+v", rules)
	}
	if len(issues) != 1 || issues[0].Code != "source_without_rules" || issues[0].Severity != SeverityWarning {
		t.Fatalf("issues = %+v, want one source_without_rules warning", issues)
	}
}

// TestCompileRulesWithoutAStore 没有存储目录时报错，而不是空指针崩溃。
func TestCompileRulesWithoutAStore(t *testing.T) {
	state := Default()
	state.Sources = append(state.Sources, Source{ID: "11111111-1111-4111-8111-111111111111", Name: "n", Enabled: true})
	rules, issues := CompileRules(nil, state)
	if len(rules.ZeroAddress) != 0 || len(rules.NXDomain) != 0 {
		t.Fatalf("rules = %+v", rules)
	}
	if len(issues) != 1 || issues[0].Code != "no_store" || issues[0].Severity != SeverityError {
		t.Fatalf("issues = %+v", issues)
	}
}

// TestCompileRulesReportsASourceWithoutURL 编译时也要报空 URL（界面可能只
// 拿到 Sync 的结果，不一定拿到 Load 的）。
func TestCompileRulesReportsASourceWithoutURL(t *testing.T) {
	store := NewStore(t.TempDir())
	id := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(id, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state := stateWithSources(t, Source{ID: id, Name: "no url", Enabled: true, Response: ResponseZeroAddress})
	state.Sources[0].URL = ""

	rules, issues := CompileRules(store, state)
	if len(rules.ZeroAddress) != 1 {
		t.Fatalf("rules = %+v: an empty URL must not stop the cached rules from loading", rules)
	}
	if len(issues) != 1 || issues[0].Code != "source_without_url" {
		t.Fatalf("issues = %+v", issues)
	}
	// 文案不能说「blocks nothing」：带缓存的来源其实还在拦。
	if strings.Contains(issues[0].Message, "blocks nothing") {
		t.Fatalf("the message claims the source blocks nothing, but its cached rules apply: %+v", issues[0])
	}
	if !strings.Contains(issues[0].Message, "never be refreshed") {
		t.Fatalf("message = %q, want it to say the source cannot be refreshed", issues[0].Message)
	}
}

// TestCompileRulesReportsAnEmptyURLOnADisabledSource 停用的来源缺 URL 也要
// 报：这是配置问题，与启用与否无关 —— 否则用户打开它的时候才发现它永远
// 抓不到东西。
func TestCompileRulesReportsAnEmptyURLOnADisabledSource(t *testing.T) {
	store := NewStore(t.TempDir())
	state := stateWithSources(t, Source{ID: "11111111-1111-4111-8111-111111111111", Name: "off", Enabled: false})
	state.Sources[0].URL = ""

	rules, issues := CompileRules(store, state)
	if len(rules.ZeroAddress) != 0 || len(rules.NXDomain) != 0 {
		t.Fatalf("rules = %+v", rules)
	}
	if len(issues) != 1 || issues[0].Code != "source_without_url" {
		t.Fatalf("issues = %+v, want one source_without_url", issues)
	}
}

// TestLoadAndCompileRulesDoNotDuplicateIssues 同一个问题不会被报两次：
// 结构性问题归 Load，加载规则时发现的问题归 CompileRules / Sync。界面把
// 两边的 issues 一起显示时，同一个来源不该出现两条一样的警告。
func TestLoadAndCompileRulesDoNotDuplicateIssues(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	document := `{
  "enabled": true,
  "sources": [
    {"source_id": "../../etc/passwd", "name": "bad id", "url": "",
     "enabled": true, "response": "zero_address", "format": "hosts", "rule_count": 0},
    {"source_id": "11111111-1111-4111-8111-111111111111", "name": "no cache", "url": "",
     "enabled": true, "response": "sinkhole", "format": "hosts", "rule_count": -3}
  ],
  "whitelist": ["*.wildcard.example.com"],
  "auto_refresh_enabled": true,
  "refresh_interval_hours": -5
}`
	if err := os.WriteFile(store.StatePath(), []byte(document), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	state, loadIssues, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	_, compileIssues := CompileRules(store, state)

	// 判重按「问题码 + 消息」：两个来源都缺 URL 是两条**不同**的警告，不是
	// 重复；同一条警告在 Load 与 CompileRules 各出现一次才算重复。
	seen := map[string]int{}
	codes := map[string]int{}
	for _, issue := range append(append([]Issue{}, loadIssues...), compileIssues...) {
		seen[issue.Code+"\n"+issue.Message]++
		codes[issue.Code]++
	}
	for key, count := range seen {
		if count > 1 {
			t.Fatalf("the same issue was reported %d times: %s\n(load = %+v\ncompile = %+v)", count, key, loadIssues, compileIssues)
		}
	}
	// 每个问题都有人报：不能因为去重而漏报。
	for _, code := range []string{
		"invalid_source_id", "unknown_response", "negative_rule_count", "negative_refresh_interval",
		"source_without_url", "source_without_cache", "invalid_whitelist_entry",
	} {
		if codes[code] == 0 {
			t.Fatalf("nobody reported %q (load = %+v, compile = %+v)", code, loadIssues, compileIssues)
		}
	}
}

// TestCacheParseErrorIssueSaysWhoChangedTheCache 坏行只可能来自缓存被改过：
// 刷新器写之前会自检，不会写出自己读不回来的行。文案要说清这一点，否则
// 排查方向会被带偏（#139）。
func TestCacheParseErrorIssueSaysWhoChangedTheCache(t *testing.T) {
	store := NewStore(t.TempDir())
	state := Default()
	state.Enabled = true
	state.Sources = append(state.Sources, Source{
		ID:       testSourceID,
		Name:     "probe",
		URL:      "https://example.com/list.txt",
		Enabled:  true,
		Response: ResponseZeroAddress,
		Format:   FormatHosts,
	})
	if err := store.WriteCache(testSourceID, []byte("0.0.0.0 ok.example.com\n0.0.0.0 bad..example.com\n")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	_, issues := CompileRules(store, state)
	var found *Issue
	for index := range issues {
		if issues[index].Code == "cache_parse_errors" {
			found = &issues[index]
		}
	}
	if found == nil {
		t.Fatalf("issues = %+v, want a cache_parse_errors issue", issues)
	}
	if !strings.Contains(found.Message, "by hand or by another program") {
		t.Fatalf("message = %q, want it to name who could have changed the cache", found.Message)
	}
	if !strings.Contains(found.Detail, "not written by a refresh") {
		t.Fatalf("detail = %q, want it to say a refresh never writes such lines", found.Detail)
	}
}

// TestCompileBlockRulesAndWhitelistSplit 拆成两个入口之后，合起来必须与
// CompileRules 完全一致（#138：改白名单只编译白名单，不重读缓存）。
func TestCompileBlockRulesAndWhitelistSplit(t *testing.T) {
	store := NewStore(t.TempDir())
	state := Default()
	state.Enabled = true
	state.Sources = append(state.Sources, Source{
		ID:       testSourceID,
		Name:     "probe",
		URL:      "https://example.com/list.txt",
		Enabled:  true,
		Response: ResponseZeroAddress,
		Format:   FormatHosts,
	})
	if err := store.WriteCache(testSourceID, []byte("0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.net")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	state.Whitelist = []string{"ads.example.com", "not a domain", "tracker.example.net"}

	wantRules, wantIssues := CompileRules(store, state)

	blockRules, blockIssues := CompileBlockRules(store, state)
	whitelist, whitelistIssues := CompileWhitelist(state)
	if len(blockRules.ZeroAddress) != len(wantRules.ZeroAddress) {
		t.Fatalf("zero address = %v, want %v", blockRules.ZeroAddress, wantRules.ZeroAddress)
	}
	if len(whitelist) != len(wantRules.Whitelist) {
		t.Fatalf("whitelist = %v, want %v", whitelist, wantRules.Whitelist)
	}
	combined := append(append([]Issue{}, blockIssues...), whitelistIssues...)
	if len(combined) != len(wantIssues) {
		t.Fatalf("issues = %+v, want %+v", combined, wantIssues)
	}
	for index := range wantIssues {
		if combined[index].Code != wantIssues[index].Code || combined[index].Message != wantIssues[index].Message {
			t.Fatalf("issue %d = %+v, want %+v", index, combined[index], wantIssues[index])
		}
	}
}

// TestCompileBlockRulesLoadsRulesEvenWhenDisabled 关着的时候也把屏蔽规则编译
// 出来：这样打开开关不需要重读缓存（#138）。内存换「切开关不卡」。
func TestCompileBlockRulesLoadsRulesEvenWhenDisabled(t *testing.T) {
	store := NewStore(t.TempDir())
	state := Default()
	state.Sources = append(state.Sources, Source{
		ID:       testSourceID,
		Name:     "probe",
		URL:      "https://example.com/list.txt",
		Enabled:  true,
		Response: ResponseZeroAddress,
		Format:   FormatHosts,
	})
	if err := store.WriteCache(testSourceID, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	rules, _ := CompileBlockRules(store, state)
	if len(rules.ZeroAddress) != 1 {
		t.Fatalf("zero address = %v, want the rules loaded even while disabled", rules.ZeroAddress)
	}
}
