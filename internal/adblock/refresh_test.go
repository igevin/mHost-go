package adblock

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 刷新一个来源的三条硬规矩：
//
//  1. 抓取失败**不清空缓存**：上一次的规则继续生效，失败原因写进
//     last_error，界面要能看见；
//  2. 解析不出规则就是失败（不是「0 条规则、看起来正常」）：格式选错、
//     上游返回空内容，都不能让广告屏蔽悄悄停摆；
//  3. 规则数超限**整份拒绝**，绝不截断 —— 截断出来的列表看着能用，其实
//     少拦了一大片，而且用户不知道。

// newRefreshFixture 准备一个带一个来源的状态。
func newRefreshFixture(t *testing.T, format Format) (*Store, *State) {
	t.Helper()
	store := NewStore(t.TempDir())
	state := Default()
	state.Sources = append(state.Sources, Source{
		ID:       testSourceID,
		Name:     "anti-AD",
		URL:      "https://example.com/list.txt",
		Enabled:  true,
		Response: ResponseZeroAddress,
		Format:   format,
	})
	return store, &state
}

func TestRefreshSuccessWritesCacheAndUpdatesTheRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte("# comment\n0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL

	refresher := NewRefresher(store, NewFetcher())
	if err := refresher.Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	cache, ok, err := store.ReadCache(testSourceID)
	if err != nil || !ok {
		t.Fatalf("cache: ok=%v err=%v", ok, err)
	}
	want := "0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com"
	if cache != want {
		t.Fatalf("cache = %q, want %q", cache, want)
	}

	source := state.Sources[0]
	if source.RuleCount != 2 {
		t.Fatalf("rule count = %d, want 2", source.RuleCount)
	}
	if source.LastFetchedAt == nil {
		t.Fatal("last fetched at must be set on success")
	}
	if source.LastError != nil {
		t.Fatalf("last error = %v, want nil on a clean parse", *source.LastError)
	}
	if source.ETag == nil || *source.ETag != `"v1"` {
		t.Fatalf("etag = %v", source.ETag)
	}
	if source.LastRefreshFailedAt != nil {
		t.Fatalf("last refresh failed at = %v, want nil after a success", *source.LastRefreshFailedAt)
	}
	if source.LastRefreshDurationMS == nil {
		t.Fatal("the refresh duration must be recorded")
	}
}

func TestRefreshFailureKeepsThePreviousCache(t *testing.T) {
	reachable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer reachable.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = reachable.URL
	refresher := NewRefresher(store, NewFetcher())
	if err := refresher.Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	firstFetchedAt := *state.Sources[0].LastFetchedAt

	// 换成一台不存在的服务器。
	state.Sources[0].URL = "http://127.0.0.1:1/list.txt"
	if err := refresher.Refresh(context.Background(), state, testSourceID); err == nil {
		t.Fatal("an unreachable source must be an error")
	}

	cache, ok, err := store.ReadCache(testSourceID)
	if err != nil || !ok {
		t.Fatalf("cache: ok=%v err=%v", ok, err)
	}
	if cache != "0.0.0.0 ads.example.com" {
		t.Fatalf("cache = %q, want the previous content", cache)
	}
	source := state.Sources[0]
	if source.LastError == nil || *source.LastError == "" {
		t.Fatal("last error must explain the failure")
	}
	if source.RuleCount != 1 {
		t.Fatalf("rule count = %d, want the previous count", source.RuleCount)
	}
	if source.LastFetchedAt == nil || !source.LastFetchedAt.Equal(firstFetchedAt) {
		t.Fatalf("last fetched at = %v, want the previous timestamp", source.LastFetchedAt)
	}
	if source.LastRefreshFailedAt == nil {
		t.Fatal("the failure timestamp must be recorded")
	}
}

// TestRefreshRejectsAnEmptyResult 一条规则都解析不出来 = 失败：缓存保持
// 原样，last_error 说清原因。上游返回空内容、格式选错都会走到这里。
func TestRefreshRejectsAnEmptyResult(t *testing.T) {
	tests := []struct {
		name        string
		format      Format
		body        string
		wantMessage string
	}{
		{name: "empty body", format: FormatHosts, body: "", wantMessage: "0 rules"},
		{name: "comments only", format: FormatHosts, body: "# nothing here\n", wantMessage: "0 rules"},
		// 格式声明错不再算失败（会探测并回写，见 TestRefreshDetectsTheFormatAndWritesItBack）；
		// 两种解析器都读不出来的内容照旧失败。
		{name: "unreadable", format: FormatHosts, body: "!! not a list !!\n", wantMessage: "0 rules"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(testCase.body))
			}))
			defer server.Close()

			store, state := newRefreshFixture(t, testCase.format)
			state.Sources[0].URL = server.URL
			// 先放一份已有的缓存，确认失败不会把它清掉。
			if err := store.WriteCache(testSourceID, []byte("0.0.0.0 previous.example.com")); err != nil {
				t.Fatalf("seed cache: %v", err)
			}
			refresher := NewRefresher(store, NewFetcher())
			err := refresher.Refresh(context.Background(), state, testSourceID)
			if err == nil {
				t.Fatal("an empty result must be a failure")
			}
			if !strings.Contains(err.Error(), testCase.wantMessage) {
				t.Fatalf("error = %v, want it to mention %q", err, testCase.wantMessage)
			}
			cache, _, _ := store.ReadCache(testSourceID)
			if cache != "0.0.0.0 previous.example.com" {
				t.Fatalf("cache = %q, want the previous content", cache)
			}
			if state.Sources[0].LastError == nil {
				t.Fatal("last error must be set")
			}
			if state.Sources[0].RuleCount != 0 {
				t.Fatalf("rule count = %d, want it untouched", state.Sources[0].RuleCount)
			}
		})
	}
}

// TestRefreshKeepsRulesWithAWarning 规则解析出来了、但失败行占比很高：
// 规则**生效**，last_error 带一条警告。
func TestRefreshKeepsRulesWithAWarning(t *testing.T) {
	var body strings.Builder
	for i := 0; i < 5; i++ {
		body.WriteString("0.0.0.0 good.example.com\n")
	}
	for i := 0; i < 20; i++ {
		body.WriteString("this line is garbage\n")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body.String()))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	if err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	source := state.Sources[0]
	if source.RuleCount != 5 {
		t.Fatalf("rule count = %d, want 5", source.RuleCount)
	}
	if source.LastError == nil || !strings.Contains(*source.LastError, "format") {
		t.Fatalf("last error = %v, want the format warning", source.LastError)
	}
	if source.LastFetchedAt == nil {
		t.Fatal("a warning is not a failure: last fetched at must be set")
	}
}

// TestRefreshRejectsAnOverLimitList 超过规则上限整份拒绝，绝不截断。
func TestRefreshRejectsAnOverLimitList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var body strings.Builder
		for i := 0; i < 10; i++ {
			body.WriteString("0.0.0.0 ad.example.com\n")
		}
		_, _ = w.Write([]byte(body.String()))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	if err := store.WriteCache(testSourceID, []byte("0.0.0.0 previous.example.com")); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	refresher := NewRefresherWithOptions(store, NewFetcher(), RefresherOptions{MaxRules: 5})
	err := refresher.Refresh(context.Background(), state, testSourceID)
	if err == nil {
		t.Fatal("an over-limit list must be rejected")
	}
	if !strings.Contains(err.Error(), "limit") {
		t.Fatalf("error = %v, want it to mention the limit", err)
	}
	cache, _, _ := store.ReadCache(testSourceID)
	if cache != "0.0.0.0 previous.example.com" {
		t.Fatalf("cache = %q, want the previous content (never truncated)", cache)
	}
}

// TestRefreshHonoursThePerSourceLimitOverride 来源自己的
// rules_limit_override 优先于全局默认值（源项目 issue #207 的字段）。
func TestRefreshHonoursThePerSourceLimitOverride(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var body strings.Builder
		for i := 0; i < 10; i++ {
			body.WriteString("0.0.0.0 ad.example.com\n")
		}
		_, _ = w.Write([]byte(body.String()))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	limit := 20
	state.Sources[0].RulesLimitOverride = &limit
	refresher := NewRefresherWithOptions(store, NewFetcher(), RefresherOptions{MaxRules: 5})
	if err := refresher.Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("the per-source override must win: %v", err)
	}
	if state.Sources[0].RuleCount != 10 {
		t.Fatalf("rule count = %d", state.Sources[0].RuleCount)
	}
}

// TestRefreshNeverExceedsTheAbsoluteLimit 来源自己的 override 也不能突破
// 绝对上限。
func TestRefreshNeverExceedsTheAbsoluteLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var body strings.Builder
		for i := 0; i < 10; i++ {
			body.WriteString("0.0.0.0 ad.example.com\n")
		}
		_, _ = w.Write([]byte(body.String()))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	absurd := 10_000_000
	state.Sources[0].RulesLimitOverride = &absurd
	refresher := NewRefresherWithOptions(store, NewFetcher(), RefresherOptions{MaxRules: 5, AbsoluteMaxRules: 8})
	if err := refresher.Refresh(context.Background(), state, testSourceID); err == nil {
		t.Fatal("the absolute limit must win over the per-source override")
	}
}

// TestRefreshUnknownSource 刷新一个不存在的来源是错误，不是静默成功。
func TestRefreshUnknownSource(t *testing.T) {
	store, state := newRefreshFixture(t, FormatHosts)
	if err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, "missing"); err == nil {
		t.Fatal("refreshing an unknown source must fail")
	}
}

// TestRefreshRejectsAnInvalidSourceID 非 UUID 的来源 id 不能拼缓存路径。
func TestRefreshRejectsAnInvalidSourceID(t *testing.T) {
	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].ID = "../../etc/passwd"
	if err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, "../../etc/passwd"); err == nil {
		t.Fatal("a non-UUID source id must not be refreshed")
	}
}

// TestRefreshRecordsTheDurationOnFailure 失败也要记下耗时：界面要能显示
// 「上次刷新花了 30 秒然后超时」。
func TestRefreshRecordsTheDurationOnFailure(t *testing.T) {
	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = "http://127.0.0.1:1/list.txt"
	if err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, testSourceID); err == nil {
		t.Fatal("expected a failure")
	}
	if state.Sources[0].LastRefreshDurationMS == nil {
		t.Fatal("the duration must be recorded on failure too")
	}
}

// TestRefreshDomainsFormat 两种格式都能刷新。
func TestRefreshDomainsFormat(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ads.example.com\ntracker.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatDomains)
	state.Sources[0].URL = server.URL
	if err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	cache, _, _ := store.ReadCache(testSourceID)
	if cache != "0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com" {
		t.Fatalf("cache = %q: the cache is always canonical hosts text", cache)
	}
	if state.Sources[0].RuleCount != 2 {
		t.Fatalf("rule count = %d", state.Sources[0].RuleCount)
	}
}

// TestRefreshRejectsAnUnknownFormat 状态里带着我们不认识的格式（Load 会兜底
// 成 hosts，但直接传进来的状态不该猜）：刷新必须失败并说明原因。
func TestRefreshRejectsAnUnknownFormat(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, Format("rpz"))
	state.Sources[0].URL = server.URL
	err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, testSourceID)
	if err == nil || !strings.Contains(err.Error(), "format") {
		t.Fatalf("error = %v, want it to mention the format", err)
	}
}

// TestRefreshAllRefreshesEnabledSources 批量刷新：只刷启用的来源，一个失败
// 不影响其他来源。
func TestRefreshAllRefreshesEnabledSources(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer good.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = good.URL
	broken := Source{
		ID:       "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		Name:     "broken",
		URL:      "http://127.0.0.1:1/list.txt",
		Enabled:  true,
		Response: ResponseZeroAddress,
		Format:   FormatHosts,
	}
	disabled := Source{
		ID:       "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
		Name:     "disabled",
		URL:      good.URL,
		Enabled:  false,
		Response: ResponseZeroAddress,
		Format:   FormatHosts,
	}
	state.Sources = append(state.Sources, broken, disabled)

	results := NewRefresher(store, NewFetcher()).RefreshAll(context.Background(), state)
	if len(results) != 2 {
		t.Fatalf("results = %+v, want one per enabled source", results)
	}
	byID := map[string]RefreshResult{}
	for _, result := range results {
		byID[result.SourceID] = result
	}
	if result, ok := byID[testSourceID]; !ok || result.Err != nil {
		t.Fatalf("the reachable source should have succeeded: %+v", byID)
	}
	if result, ok := byID[broken.ID]; !ok || result.Err == nil {
		t.Fatalf("the unreachable source should have failed: %+v", byID)
	}
	if _, ok := byID[disabled.ID]; ok {
		t.Fatal("a disabled source must not be refreshed")
	}
	if _, ok, _ := store.ReadCache(disabled.ID); ok {
		t.Fatal("a disabled source must not get a cache file")
	}
}

// TestRefreshStopsWhenTheContextIsCancelled 上下文取消后不再继续刷新剩下的
// 来源。
func TestRefreshStopsWhenTheContextIsCancelled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	state.Sources = append(state.Sources, Source{
		ID:       "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		Name:     "second",
		URL:      server.URL,
		Enabled:  true,
		Response: ResponseZeroAddress,
		Format:   FormatHosts,
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	results := NewRefresher(store, NewFetcher()).RefreshAll(ctx, state)
	if len(results) != 0 {
		t.Fatalf("results = %+v, want none after cancellation", results)
	}
}

// TestRefresherDoesNotPersistState 刷新只改内存里的状态与缓存；adblock.json
// 由调用方决定什么时候写（界面改配置与后台刷新不该互相覆盖）。
func TestRefresherDoesNotPersistState(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	if err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if _, err := os.Stat(store.StatePath()); err == nil {
		t.Fatal("the refresher must not write adblock.json")
	} else if !os.IsNotExist(err) {
		t.Fatalf("stat: %v", err)
	}
	// 状态确实在内存里更新了，调用方保存后能读回来。
	if err := store.Save(*state); err != nil {
		t.Fatalf("save: %v", err)
	}
	restored, _, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if restored.Sources[0].RuleCount != 1 {
		t.Fatalf("rule count = %d", restored.Sources[0].RuleCount)
	}
}

// TestRefreshUsesTheInjectedClock 时间从注入的时钟来，测试不依赖真实时间。
func TestRefreshUsesTheInjectedClock(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	fixed := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	refresher := NewRefresherWithOptions(store, NewFetcher(), RefresherOptions{Now: func() time.Time { return fixed }})
	if err := refresher.Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if !state.Sources[0].LastFetchedAt.Equal(fixed) {
		t.Fatalf("last fetched at = %v, want %v", state.Sources[0].LastFetchedAt, fixed)
	}
}

// TestRefreshUsesTheETagAndKeepsTheRulesOn304 自动刷新真正跑起来之后，每次
// 到期都把整份列表（可达数十 MiB）重下一遍是浪费：ETag 存了却不用等于给
// 用户「已经支持增量更新」的错觉（AI Review #130）。
func TestRefreshUsesTheETagAndKeepsTheRulesOn304(t *testing.T) {
	var conditional atomic.Int64
	var bodies atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			conditional.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		bodies.Add(1)
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	refresher := NewRefresher(store, NewFetcher())

	if err := refresher.Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	cacheBefore, _, err := store.ReadCache(testSourceID)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	fetchedBefore := *state.Sources[0].LastFetchedAt
	// 第二次必须发条件请求；把上一次的时间往前拨一点，好在 304 之后看出
	// 它被更新了。
	state.Sources[0].LastFetchedAt = &fetchedBefore
	earlier := fetchedBefore.Add(-time.Hour)
	state.Sources[0].LastFetchedAt = &earlier
	state.Sources[0].LastError = &[]string{"stale warning"}[0]

	if err := refresher.Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("second refresh (304): %v", err)
	}

	if conditional.Load() != 1 || bodies.Load() != 1 {
		t.Fatalf("conditional = %d, bodies = %d, want one of each", conditional.Load(), bodies.Load())
	}
	cacheAfter, ok, err := store.ReadCache(testSourceID)
	if err != nil || !ok {
		t.Fatalf("cache after: ok=%v err=%v", ok, err)
	}
	if cacheAfter != cacheBefore {
		t.Fatalf("cache = %q, want it untouched on 304", cacheAfter)
	}
	source := state.Sources[0]
	if source.RuleCount != 2 {
		t.Fatalf("rule count = %d, want it kept", source.RuleCount)
	}
	if source.LastError != nil {
		t.Fatalf("last error = %v, want a 304 to clear it", *source.LastError)
	}
	if source.LastRefreshFailedAt != nil {
		t.Fatalf("last refresh failed at = %v, want nil", *source.LastRefreshFailedAt)
	}
	if source.LastFetchedAt == nil || !source.LastFetchedAt.After(earlier) {
		t.Fatalf("last fetched at = %v, want it updated by the successful check", source.LastFetchedAt)
	}
}

// TestRefreshSkipsTheConditionalRequestWithoutACache 缓存不在了就必须完整
// 抓一遍：304 没有 body，条件请求会让规则凭空消失。
func TestRefreshSkipsTheConditionalRequestWithoutACache(t *testing.T) {
	var conditional atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			conditional.Add(1)
		}
		w.Header().Set("ETag", `"v2"`)
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	// 记录里有 ETag（上次成功抓取留下的），但缓存被人删了。
	etag := `"v1"`
	state.Sources[0].ETag = &etag
	state.Sources[0].RuleCount = 2

	refresher := NewRefresher(store, NewFetcher())
	if err := refresher.Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if conditional.Load() != 0 {
		t.Fatalf("conditional requests = %d, want none without a cache", conditional.Load())
	}
	if state.Sources[0].RuleCount != 1 {
		t.Fatalf("rule count = %d, want the fresh list", state.Sources[0].RuleCount)
	}
	cache, ok, err := store.ReadCache(testSourceID)
	if err != nil || !ok || cache != "0.0.0.0 ads.example.com" {
		t.Fatalf("cache = %q ok=%v err=%v", cache, ok, err)
	}
}

// TestRuleCountMatchesTheRulesInTheEngine 抓取 N 条，引擎里就必须有 N 条：
// 界面上写着「N rules」却少拦一条，是最不该出现的情况（#139）。
func TestRuleCountMatchesTheRulesInTheEngine(t *testing.T) {
	// 一条超长标签 + 两条正常域名：超长那条必须在校验时就出局，而不是
	// 写进缓存之后被读回侧丢掉。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 " + strings.Repeat("a", 64) + ".example.com\n" +
			"0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	refresher := NewRefresher(store, NewFetcher())

	if err := refresher.Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("Refresh(): %v", err)
	}
	if state.Sources[0].RuleCount != 2 {
		t.Fatalf("rule count = %d, want 2 (the over-long line must not be counted)", state.Sources[0].RuleCount)
	}

	state.Enabled = true
	rules, issues := CompileRules(store, *state)
	for _, issue := range issues {
		if issue.Code == "cache_parse_errors" {
			t.Fatalf("the cache we just wrote must not report parse errors: %+v", issue)
		}
	}
	if len(rules.ZeroAddress) != state.Sources[0].RuleCount {
		t.Fatalf("engine rules = %d, want the %d the source reports", len(rules.ZeroAddress), state.Sources[0].RuleCount)
	}
}

// TestRefreshRefusesToWriteRulesItCannotReadBack 写缓存前的自检必须真的在写
// 之前生效：过不了就失败，旧缓存与旧规则数原封不动（#139）。
func TestRefreshRefusesToWriteRulesItCannotReadBack(t *testing.T) {
	store, state := newRefreshFixture(t, FormatHosts)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer first.Close()
	state.Sources[0].URL = first.URL
	if err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	previousCache, _, err := store.ReadCache(testSourceID)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}

	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com\n"))
	}))
	defer second.Close()
	state.Sources[0].URL = second.URL
	refresher := NewRefresherWithOptions(store, NewFetcher(), RefresherOptions{
		VerifyRules: func([]string) error { return errors.New("would not read back") },
	})
	if err := refresher.Refresh(context.Background(), state, testSourceID); err == nil {
		t.Fatal("the refresh must fail when the rules could not be read back")
	}

	cache, _, err := store.ReadCache(testSourceID)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	if cache != previousCache {
		t.Fatalf("cache = %q, want the previous one kept", cache)
	}
	source := state.Sources[0]
	if source.RuleCount != 1 {
		t.Fatalf("rule count = %d, want the previous 1", source.RuleCount)
	}
	if source.LastError == nil || !strings.Contains(*source.LastError, "would not read back") {
		t.Fatalf("last error = %v, want the reason recorded", source.LastError)
	}
}

// TestRefreshDetectsTheFormatAndWritesItBack 声明的格式读不出规则时探测另一
// 种格式，并把实际用的格式回写进来源（#147：用户不需要选格式；auto 不能
// 落盘，落盘值只能是 hosts / domains）。
func TestRefreshDetectsTheFormatAndWritesItBack(t *testing.T) {
	cases := []struct {
		name       string
		declared   Format
		body       string
		wantFormat Format
	}{
		{"domains list declared as hosts", FormatHosts, "ads.example.com\ntracker.example.com\n", FormatDomains},
		{"hosts list declared as domains", FormatDomains, "0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com\n", FormatHosts},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(testCase.body))
			}))
			defer server.Close()

			store, state := newRefreshFixture(t, testCase.declared)
			state.Sources[0].URL = server.URL
			if err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, testSourceID); err != nil {
				t.Fatalf("refresh: %v", err)
			}
			cache, ok, err := store.ReadCache(testSourceID)
			if err != nil || !ok {
				t.Fatalf("cache: ok=%v err=%v", ok, err)
			}
			if cache != "0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com" {
				t.Fatalf("cache = %q: the cache is always canonical hosts text", cache)
			}
			if state.Sources[0].RuleCount != 2 {
				t.Fatalf("rule count = %d", state.Sources[0].RuleCount)
			}
			if state.Sources[0].Format != testCase.wantFormat {
				t.Fatalf("format = %q, want it written back as %q", state.Sources[0].Format, testCase.wantFormat)
			}
		})
	}
}

// TestRefreshStillFailsOnUnreadableLists 探测不能把「读不出规则」变成「看起来
// 正常」：两种解析器都读不出来时照旧是失败（与源项目 #213 的区别就在这里）。
func TestRefreshStillFailsOnUnreadableLists(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("!! not a list !!\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, testSourceID)
	if err == nil {
		t.Fatal("an unreadable list must fail the refresh")
	}
	if !strings.Contains(err.Error(), "0 rules") {
		t.Fatalf("error = %v, want it to say no rules were parsed", err)
	}
}

// TestRefreshWarnsAboutMixedLists 混合列表照旧能刷新，但少读的那几行必须写进
// last_error，用户才知道自己少拦了规则（#147 review）。
func TestRefreshWarnsAboutMixedLists(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 a.example.com\n0.0.0.0 b.example.com\nc.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	if err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if state.Sources[0].RuleCount != 2 {
		t.Fatalf("rule count = %d", state.Sources[0].RuleCount)
	}
	lastError := state.Sources[0].LastError
	if lastError == nil || !strings.Contains(*lastError, "not read") {
		t.Fatalf("last error = %v, want the dropped rules reported", lastError)
	}
}

// TestRefreshMarksWarningsAsNotes 解析警告不是失败：规则已经生效。写进
// last_error 的提醒要带标记，界面才不会把它渲染成「Last refresh failed」
// （#147 review）。
func TestRefreshMarksWarningsAsNotes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 a.example.com\n0.0.0.0 b.example.com\nc.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	if err := NewRefresher(store, NewFetcher()).Refresh(context.Background(), state, testSourceID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	lastError := state.Sources[0].LastError
	if lastError == nil || !IsWarning(*lastError) {
		t.Fatalf("last error = %v, want it marked as a note", lastError)
	}
	// 真正的失败不能被当成提醒。
	if IsWarning("HTTP 500") {
		t.Fatal("a real failure must not be reported as a note")
	}
}

// TestRefreshUsesLastModifiedWhenNoETag 上游不提供 ETag 仅提供 Last-Modified
// 时，后续刷新使用 If-Modified-Since，304 保留缓存与规则数（#184）。
func TestRefreshUsesLastModifiedWhenNoETag(t *testing.T) {
	const lastMod = "Wed, 21 Oct 2026 07:28:00 GMT"
	var conditional atomic.Int64
	var bodies atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-Modified-Since") == lastMod {
			conditional.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		bodies.Add(1)
		w.Header().Set("Last-Modified", lastMod)
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()

	store, state := newRefreshFixture(t, FormatHosts)
	state.Sources[0].URL = server.URL
	refresher := NewRefresher(store, NewFetcher())

	first, err := refresher.RefreshWithOutcome(context.Background(), state, testSourceID)
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if first.NotModified {
		t.Fatal("first refresh must not be NotModified")
	}

	second, err := refresher.RefreshWithOutcome(context.Background(), state, testSourceID)
	if err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if !second.NotModified {
		t.Fatal("second refresh must hit 304 via If-Modified-Since")
	}
	if conditional.Load() != 1 || bodies.Load() != 1 {
		t.Fatalf("conditional = %d, bodies = %d, want 1 each", conditional.Load(), bodies.Load())
	}

	// 缓存被删时不能发 If-Modified-Since，必须完整重新抓取。
	if err := store.DeleteCache(testSourceID); err != nil {
		t.Fatalf("delete cache: %v", err)
	}
	third, err := refresher.RefreshWithOutcome(context.Background(), state, testSourceID)
	if err != nil {
		t.Fatalf("third refresh: %v", err)
	}
	if third.NotModified {
		t.Fatal("refresh without cache must fetch full body")
	}
	if bodies.Load() != 2 {
		t.Fatalf("bodies = %d, want 2", bodies.Load())
	}
}
