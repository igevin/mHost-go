package adblock

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// adblock.json 的格式必须与源项目（Rust 版 mHost）兼容：同一个文件两个
// 应用都能读。源项目的模型在 src-tauri/crates/mhost-core/src/models.rs：
//
//	AdBlockState  { enabled, sources, whitelist, auto_refresh_enabled,
//	                refresh_interval_hours }        —— 五个字段全部必填
//	AdBlockSource { source_id, name, url, enabled, response, format,
//	                last_fetched_at, last_error, rule_count, etag,
//	                rules_limit_override, last_refresh_duration_ms,
//	                last_refresh_failed_at }
//
// 两条容易被忽略、但踩了就会让另一个应用读不进来的规矩：
//
//  1. Option 字段**总是写出来**（没值就写 null）。源项目 issue #202 的
//     教训：skip_serializing_if 让前端拿到的值是 undefined，而前端类型写的是
//     `string | null`，`undefined !== null` 的判断让错误横幅永久误报。
//  2. Vec 字段没值时写 `[]` 而不是 `null`：Rust 侧 `null` 反序列化到 Vec
//     是错误。

// TestDefaultStateMatchesSourceProject 默认状态与源项目的
// AdBlockState::default() 一致。
func TestDefaultStateMatchesSourceProject(t *testing.T) {
	state := Default()
	if state.Enabled {
		t.Fatal("ad blocking must be opt-in: enabled should default to false")
	}
	if !state.AutoRefreshEnabled {
		t.Fatal("auto refresh should default to true (source project default)")
	}
	if state.RefreshIntervalHours != 24 {
		t.Fatalf("refresh interval = %d, want 24", state.RefreshIntervalHours)
	}
	if len(state.Sources) != 0 || len(state.Whitelist) != 0 {
		t.Fatalf("default state should be empty: %+v", state)
	}
}

// TestStateJSONHasEveryFieldSourceProjectRequires 序列化结果必须带上源项目
// 要求的全部字段，空列表写成 []、没值的可空字段写成 null。
func TestStateJSONHasEveryFieldSourceProjectRequires(t *testing.T) {
	data, err := json.Marshal(Default())
	if err != nil {
		t.Fatalf("marshal: %v", err)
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
	if string(raw["sources"]) != "[]" {
		t.Fatalf("sources = %s, want [] (null breaks the source project's reader)", raw["sources"])
	}
	if string(raw["whitelist"]) != "[]" {
		t.Fatalf("whitelist = %s, want [] (null breaks the source project's reader)", raw["whitelist"])
	}
}

// TestSourceOptionalFieldsAreAlwaysEmitted 可空字段没值时也要写出来
// （null），不能整个键消失 —— 源项目 issue #202 的契约。
func TestSourceOptionalFieldsAreAlwaysEmitted(t *testing.T) {
	source := Source{
		ID:       "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		Name:     "anti-AD",
		URL:      "https://example.com/hosts.txt",
		Enabled:  true,
		Response: ResponseZeroAddress,
		Format:   FormatHosts,
	}
	data, err := json.Marshal(source)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{
		"last_fetched_at", "last_error", "etag",
		"rules_limit_override", "last_refresh_duration_ms", "last_refresh_failed_at",
	} {
		value, ok := raw[key]
		if !ok {
			t.Fatalf("optional field %q was dropped: %s", key, data)
		}
		if string(value) != "null" {
			t.Fatalf("optional field %q = %s, want null", key, value)
		}
	}
	if string(raw["source_id"]) != `"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"` {
		t.Fatalf("source_id = %s", raw["source_id"])
	}
	if string(raw["response"]) != `"zero_address"` {
		t.Fatalf("response = %s, want zero_address", raw["response"])
	}
	if string(raw["format"]) != `"hosts"` {
		t.Fatalf("format = %s, want hosts", raw["format"])
	}
}

// TestStateReadsSourceProjectDocument 源项目写出来的文件（含它自己的扩展
// 字段）能被完整读进来。
func TestStateReadsSourceProjectDocument(t *testing.T) {
	const document = `{
  "enabled": true,
  "sources": [
    {
      "source_id": "3f2504e0-4f89-41d3-9a0c-0305e82c3301",
      "name": "anti-AD",
      "url": "https://anti-ad.net/hosts.txt",
      "enabled": true,
      "response": "nxdomain",
      "format": "domains",
      "last_fetched_at": "2026-11-01T08:00:00Z",
      "last_error": null,
      "rule_count": 42,
      "etag": "\"abc123\"",
      "rules_limit_override": 800000,
      "last_refresh_duration_ms": 1500,
      "last_refresh_failed_at": null
    }
  ],
  "whitelist": ["trusted.example.com"],
  "auto_refresh_enabled": false,
  "refresh_interval_hours": 12
}`
	var state State
	if err := json.Unmarshal([]byte(document), &state); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !state.Enabled || state.AutoRefreshEnabled || state.RefreshIntervalHours != 12 {
		t.Fatalf("state = %+v", state)
	}
	if len(state.Sources) != 1 {
		t.Fatalf("sources = %+v", state.Sources)
	}
	source := state.Sources[0]
	if source.ID != "3f2504e0-4f89-41d3-9a0c-0305e82c3301" || source.Name != "anti-AD" {
		t.Fatalf("source = %+v", source)
	}
	if source.Response != ResponseNXDomain || source.Format != FormatDomains {
		t.Fatalf("enums = %q / %q", source.Response, source.Format)
	}
	if source.RuleCount != 42 {
		t.Fatalf("rule count = %d", source.RuleCount)
	}
	if source.ETag == nil || *source.ETag != `"abc123"` {
		t.Fatalf("etag = %v", source.ETag)
	}
	if source.RulesLimitOverride == nil || *source.RulesLimitOverride != 800000 {
		t.Fatalf("rules limit override = %v", source.RulesLimitOverride)
	}
	if source.LastRefreshDurationMS == nil || *source.LastRefreshDurationMS != 1500 {
		t.Fatalf("duration = %v", source.LastRefreshDurationMS)
	}
	if source.LastFetchedAt == nil || !source.LastFetchedAt.Equal(time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("last fetched at = %v", source.LastFetchedAt)
	}
	if source.LastError != nil || source.LastRefreshFailedAt != nil {
		t.Fatalf("nulls should decode to nil: %+v", source)
	}
	if len(state.Whitelist) != 1 || state.Whitelist[0] != "trusted.example.com" {
		t.Fatalf("whitelist = %+v", state.Whitelist)
	}
}

// TestUnknownFieldsSurviveARoundTrip 另一个应用（可能是更新的版本）写进来
// 的、我们不认识的字段，读进来再写出去时不能丢 —— 两个应用共用一个文件，
// 轮流保存不该让对方的数据消失。
func TestUnknownFieldsSurviveARoundTrip(t *testing.T) {
	const document = `{
  "enabled": true,
  "sources": [
    {
      "source_id": "3f2504e0-4f89-41d3-9a0c-0305e82c3301",
      "name": "anti-AD",
      "url": "https://anti-ad.net/hosts.txt",
      "enabled": true,
      "response": "zero_address",
      "format": "hosts",
      "last_fetched_at": null,
      "last_error": null,
      "rule_count": 0,
      "future_source_field": {"nested": [1, 2, 3]}
    }
  ],
  "whitelist": [],
  "auto_refresh_enabled": true,
  "refresh_interval_hours": 24,
  "future_state_field": "keep me"
}`
	var state State
	if err := json.Unmarshal([]byte(document), &state); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal written: %v", err)
	}
	if string(raw["future_state_field"]) != `"keep me"` {
		t.Fatalf("unknown state field was dropped: %s", data)
	}
	var sources []map[string]json.RawMessage
	if err := json.Unmarshal(raw["sources"], &sources); err != nil {
		t.Fatalf("unmarshal sources: %v", err)
	}
	if len(sources) != 1 {
		t.Fatalf("sources = %s", raw["sources"])
	}
	if string(sources[0]["future_source_field"]) != `{"nested":[1,2,3]}` {
		t.Fatalf("unknown source field was dropped: %s", raw["sources"])
	}
	// 已知字段不能被未知字段顶掉。
	if string(sources[0]["name"]) != `"anti-AD"` {
		t.Fatalf("known field was overwritten: %s", raw["sources"])
	}
}

// TestStateRoundTrip 完整状态写出去再读回来必须一致。
func TestStateRoundTrip(t *testing.T) {
	fetched := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	failed := time.Date(2026, 11, 2, 9, 30, 0, 0, time.UTC)
	limit := 800000
	duration := int64(1500)
	etag := `"abc"`
	lastError := "network error"
	state := State{
		Enabled: true,
		Sources: []Source{{
			ID:                    "3f2504e0-4f89-41d3-9a0c-0305e82c3301",
			Name:                  "anti-AD",
			URL:                   "https://anti-ad.net/hosts.txt",
			Enabled:               true,
			Response:              ResponseNXDomain,
			Format:                FormatDomains,
			LastFetchedAt:         &fetched,
			LastError:             &lastError,
			RuleCount:             42,
			ETag:                  &etag,
			RulesLimitOverride:    &limit,
			LastRefreshDurationMS: &duration,
			LastRefreshFailedAt:   &failed,
		}},
		Whitelist:            []string{"trusted.example.com"},
		AutoRefreshEnabled:   true,
		RefreshIntervalHours: 6,
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var restored State
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(restored.Sources) != 1 {
		t.Fatalf("sources = %+v", restored.Sources)
	}
	got, want := restored.Sources[0], state.Sources[0]
	if got.ID != want.ID || got.Name != want.Name || got.URL != want.URL || got.Enabled != want.Enabled {
		t.Fatalf("source = %+v", got)
	}
	if got.Response != want.Response || got.Format != want.Format || got.RuleCount != want.RuleCount {
		t.Fatalf("source = %+v", got)
	}
	if !got.LastFetchedAt.Equal(*want.LastFetchedAt) || !got.LastRefreshFailedAt.Equal(*want.LastRefreshFailedAt) {
		t.Fatalf("timestamps = %v / %v", got.LastFetchedAt, got.LastRefreshFailedAt)
	}
	if *got.LastError != *want.LastError || *got.ETag != *want.ETag {
		t.Fatalf("strings = %+v", got)
	}
	if *got.RulesLimitOverride != *want.RulesLimitOverride || *got.LastRefreshDurationMS != *want.LastRefreshDurationMS {
		t.Fatalf("numbers = %+v", got)
	}
	if restored.Enabled != state.Enabled || restored.AutoRefreshEnabled != state.AutoRefreshEnabled {
		t.Fatalf("state = %+v", restored)
	}
	if restored.RefreshIntervalHours != state.RefreshIntervalHours {
		t.Fatalf("interval = %d", restored.RefreshIntervalHours)
	}
	if len(restored.Whitelist) != 1 || restored.Whitelist[0] != "trusted.example.com" {
		t.Fatalf("whitelist = %+v", restored.Whitelist)
	}
}

// TestKnownFieldOrderIsStable 序列化结果的字段顺序稳定（已知字段在前、
// 按结构体顺序），未知字段追加在后面 —— 文件要能被人读、也要能 diff。
func TestKnownFieldOrderIsStable(t *testing.T) {
	data, err := json.Marshal(Default())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(data)
	order := []string{"enabled", "sources", "whitelist", "auto_refresh_enabled", "refresh_interval_hours"}
	last := -1
	for _, key := range order {
		index := strings.Index(text, `"`+key+`"`)
		if index < 0 {
			t.Fatalf("field %q missing: %s", key, text)
		}
		if index < last {
			t.Fatalf("field %q is out of order: %s", key, text)
		}
		last = index
	}
}
