package adblocksvc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/igevin/mHost-go/internal/adblock"
)

// 这一层把 adblock 包接成界面能用的服务：状态在内存里、磁盘上、引擎里
// 三处保持一致，并按 #125 的约定用一把锁串行化对同一个 State 的读写。

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// newService 建一个服务，目录里什么都没有（首次运行）。
func newService(t *testing.T, opts ...Option) *Service {
	t.Helper()
	service, err := New(t.TempDir(), opts...)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	t.Cleanup(func() { service.Close() })
	return service
}

func statePath(dir string) string { return filepath.Join(dir, adblock.StateFileName) }

func readStateFile(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(statePath(dir))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	return document
}

func findIssue(issues []adblock.Issue, code string) *adblock.Issue {
	for index := range issues {
		if issues[index].Code == code {
			return &issues[index]
		}
	}
	return nil
}

func TestNewStartsFromTheDefaultState(t *testing.T) {
	service := newService(t)

	state := service.State()
	if state.Enabled || len(state.Sources) != 0 || len(state.Whitelist) != 0 {
		t.Fatalf("state = %+v, want the default (off, empty)", state)
	}
	if issues := service.Issues(); len(issues) != 0 {
		t.Fatalf("issues = %+v, want none", issues)
	}
	if view := service.View(); view.Enabled || view.ZeroAddress != 0 {
		t.Fatalf("view = %+v", view)
	}
	// 首次运行不该顺手写一个 adblock.json 出来：没改过就不落盘。
	if _, err := os.Stat(statePath(service.Directory())); !os.IsNotExist(err) {
		t.Fatalf("stat state file = %v, want it not to exist yet", err)
	}
}

func TestNewSweepsLeftoverTemporaries(t *testing.T) {
	dir := t.TempDir()
	leftover := filepath.Join(dir, ".adblock.json.tmp-123456")
	if err := os.WriteFile(leftover, []byte("half written"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	service, err := New(dir)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	t.Cleanup(func() { service.Close() })

	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatalf("the leftover temporary survived: %v", err)
	}
}

func TestNewReportsACorruptStateFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(statePath(dir), []byte("[]"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	service, err := New(dir)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	t.Cleanup(func() { service.Close() })

	issue := findIssue(service.Issues(), "corrupt_state")
	if issue == nil || issue.Severity != adblock.SeverityError {
		t.Fatalf("issues = %+v, want a corrupt_state error", service.Issues())
	}
	if service.State().Enabled {
		t.Fatalf("state = %+v, want the default", service.State())
	}
}

func TestNewFailsWhenTheStateCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	// adblock.json 是个目录：读不出来，而且不是「不存在」。
	if err := os.Mkdir(statePath(dir), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, err := New(dir); err == nil {
		t.Fatal("New must fail when the state file cannot be read")
	}
}

func TestSetEnabledPersistsAndApplies(t *testing.T) {
	service := newService(t)

	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("set enabled: %v", err)
	}
	if !service.State().Enabled || !service.View().Enabled {
		t.Fatalf("state = %+v, view = %+v", service.State(), service.View())
	}
	if enabled, _ := readStateFile(t, service.Directory())["enabled"].(bool); !enabled {
		t.Fatalf("the file does not say enabled: %+v", readStateFile(t, service.Directory()))
	}

	// 重新起一个服务：磁盘上的状态要能读回来。
	reopened, err := New(service.Directory())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { reopened.Close() })
	if !reopened.State().Enabled {
		t.Fatalf("the enabled flag did not survive a restart: %+v", reopened.State())
	}
}

func TestSetEnabledKeepsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	document := `{
  "enabled": false,
  "sources": [
    {"source_id": "11111111-1111-4111-8111-111111111111", "name": "list", "url": "https://example.com/hosts",
     "enabled": true, "response": "zero_address", "format": "hosts", "rule_count": 0,
     "future_source_key": {"a": 1}}
  ],
  "whitelist": [],
  "auto_refresh_enabled": true,
  "refresh_interval_hours": 24,
  "future_state_key": [1, 2, 3]
}`
	if err := os.WriteFile(statePath(dir), []byte(document), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	service, err := New(dir)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	t.Cleanup(func() { service.Close() })

	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("set enabled: %v", err)
	}
	written := readStateFile(t, dir)
	if _, ok := written["future_state_key"]; !ok {
		t.Fatalf("the unknown state field was dropped: %+v", written)
	}
	sources, _ := written["sources"].([]any)
	if len(sources) != 1 {
		t.Fatalf("sources = %+v", written["sources"])
	}
	if _, ok := sources[0].(map[string]any)["future_source_key"]; !ok {
		t.Fatalf("the unknown source field was dropped: %+v", sources[0])
	}
}

// TestCommitKeepsTheStateWhenTheFileCannotBeWritten 落盘失败时内存状态不能
// 变：界面上「改了」而磁盘上没改，下一次启动就回到旧值，那比直接报错更糟。
func TestCommitKeepsTheStateWhenTheFileCannotBeWritten(t *testing.T) {
	service := newService(t)
	// 把状态文件换成一个目录：写入是「临时文件 + rename」，rename 到一个
	// 已存在的目录上必然失败。
	if err := os.Remove(statePath(service.Directory())); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove: %v", err)
	}
	if err := os.Mkdir(statePath(service.Directory()), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := service.SetEnabled(true); err == nil {
		t.Fatal("SetEnabled must fail when the state cannot be written")
	}
	if service.State().Enabled {
		t.Fatalf("state = %+v, want it unchanged", service.State())
	}
	if service.View().Enabled {
		t.Fatalf("view = %+v, want the engine unchanged too", service.View())
	}
}

func TestAddSourceValidatesBeforeTouchingAnything(t *testing.T) {
	cases := []struct {
		name  string
		input SourceInput
		want  string
	}{
		{"empty name", SourceInput{URL: "https://example.com/hosts", Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts}, "name"},
		{"empty url", SourceInput{Name: "list", Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts}, "url"},
		{"no scheme", SourceInput{Name: "list", URL: "example.com/hosts", Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts}, "scheme"},
		{"bad scheme", SourceInput{Name: "list", URL: "ftp://example.com/hosts", Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts}, "scheme"},
		{"unknown response", SourceInput{Name: "list", URL: "https://example.com/hosts", Response: adblock.Response("sinkhole"), Format: adblock.FormatHosts}, "response"},
		{"unknown format", SourceInput{Name: "list", URL: "https://example.com/hosts", Response: adblock.ResponseZeroAddress, Format: adblock.Format("yaml")}, "format"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			service := newService(t)
			if _, err := service.AddSource(testCase.input); err == nil {
				t.Fatal("AddSource must reject this input")
			} else if !strings.Contains(strings.ToLower(err.Error()), testCase.want) {
				t.Fatalf("error = %v, want it to mention %q", err, testCase.want)
			}
			if len(service.State().Sources) != 0 {
				t.Fatalf("state = %+v, want no source", service.State())
			}
			if _, err := os.Stat(statePath(service.Directory())); !os.IsNotExist(err) {
				t.Fatalf("a rejected source must not write the state file: %v", err)
			}
		})
	}
}

func TestAddSourceGeneratesAUUIDAndPersists(t *testing.T) {
	service := newService(t)

	source, err := service.AddSource(SourceInput{
		Name: "  Easy List  ", URL: " https://example.com/hosts ",
		Response: adblock.ResponseNXDomain, Format: adblock.FormatDomains,
	})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if !uuidPattern.MatchString(source.ID) {
		t.Fatalf("id = %q, want a UUID", source.ID)
	}
	if source.Name != "Easy List" || source.URL != "https://example.com/hosts" {
		t.Fatalf("source = %+v, want trimmed name and url", source)
	}
	if !source.Enabled {
		t.Fatalf("a new source must start enabled: %+v", source)
	}
	if got := service.State().Sources; len(got) != 1 || got[0].ID != source.ID {
		t.Fatalf("state sources = %+v", got)
	}
	// 还没抓过：编译时必须报「没有缓存」，否则用户以为它已经在拦了。
	if issue := findIssue(service.Issues(), "source_without_cache"); issue == nil {
		t.Fatalf("issues = %+v, want source_without_cache", service.Issues())
	}
}

func TestUpdateAndToggleSource(t *testing.T) {
	service := newService(t)
	source, err := service.AddSource(SourceInput{
		Name: "list", URL: "https://example.com/hosts",
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	})
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	if err := service.UpdateSource(source.ID, SourceInput{
		Name: "renamed", URL: "https://example.com/other",
		Response: adblock.ResponseNXDomain, Format: adblock.FormatDomains,
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	updated := service.State().Sources[0]
	if updated.Name != "renamed" || updated.Response != adblock.ResponseNXDomain || updated.Format != adblock.FormatDomains {
		t.Fatalf("source = %+v", updated)
	}

	if err := service.SetSourceEnabled(source.ID, false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if service.State().Sources[0].Enabled {
		t.Fatalf("source = %+v, want disabled", service.State().Sources[0])
	}

	if err := service.UpdateSource("22222222-2222-4222-8222-222222222222", SourceInput{
		Name: "ghost", URL: "https://example.com/hosts",
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	}); !errors.Is(err, ErrSourceNotFound) {
		t.Fatalf("update unknown = %v, want ErrSourceNotFound", err)
	}
	if err := service.SetSourceEnabled("nope", false); !errors.Is(err, ErrSourceNotFound) {
		t.Fatalf("toggle unknown = %v, want ErrSourceNotFound", err)
	}
}

// blocklistServer 起一个假的 blocklist 服务器。
func blocklistServer(t *testing.T, body *atomic.Value) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		content, _ := body.Load().(string)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(content))
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

func addSourceFor(t *testing.T, service *Service, url string) adblock.Source {
	t.Helper()
	source, err := service.AddSource(SourceInput{
		Name: "list", URL: url,
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	return source
}

func TestRefreshLoadsRulesAndRecordsMetadata(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.net\n")
	server, _ := blocklistServer(t, &body)
	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	source := addSourceFor(t, service, server.URL+"/hosts")

	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	if action := service.Engine().Check("ads.example.com"); action != adblock.ActionZeroAddress {
		t.Fatalf("action = %v, want zero_address", action)
	}
	if action := service.Engine().Check("sub.ads.example.com"); action != adblock.ActionZeroAddress {
		t.Fatalf("subdomain action = %v, want zero_address", action)
	}
	if action := service.Engine().Check("clean.example.org"); action != adblock.ActionNone {
		t.Fatalf("unrelated domain action = %v, want none", action)
	}
	updated := service.State().Sources[0]
	if updated.RuleCount != 2 || updated.LastFetchedAt == nil || updated.LastError != nil {
		t.Fatalf("source = %+v", updated)
	}
	if issue := findIssue(service.Issues(), "source_without_cache"); issue != nil {
		t.Fatalf("issues = %+v, want the cache warning gone", service.Issues())
	}
	cache := filepath.Join(service.Directory(), "adblock-cache", source.ID+".txt")
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("cache file: %v", err)
	}
}

func TestRefreshFailureKeepsTheOldRules(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, _ := blocklistServer(t, &body)
	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	source := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	fetched := service.State().Sources[0]

	body.Store("boom")
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gone", http.StatusInternalServerError)
	})

	err := service.Refresh(context.Background(), source.ID)
	if err == nil {
		t.Fatal("a failed refresh must return an error")
	}
	// 旧的规则继续生效。
	if action := service.Engine().Check("ads.example.com"); action != adblock.ActionZeroAddress {
		t.Fatalf("action = %v, want the previous rules to stay in effect", action)
	}
	after := service.State().Sources[0]
	if after.LastError == nil || !strings.Contains(*after.LastError, "500") {
		t.Fatalf("source = %+v, want the failure recorded", after)
	}
	if after.LastRefreshFailedAt == nil {
		t.Fatalf("source = %+v, want a failure time", after)
	}
	if after.RuleCount != fetched.RuleCount || after.LastFetchedAt == nil ||
		!after.LastFetchedAt.Equal(*fetched.LastFetchedAt) {
		t.Fatalf("a failure must not touch the last successful fetch: before = %+v, after = %+v", fetched, after)
	}
}

func TestRefreshRejectsAnEmptyList(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, _ := blocklistServer(t, &body)
	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	source := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("first refresh: %v", err)
	}

	// 「0 条规则」不是成功：格式选错或上游给空内容，屏蔽会悄悄停摆。
	body.Store("# nothing here\n")
	if err := service.Refresh(context.Background(), source.ID); err == nil {
		t.Fatal("an empty list must be a failure")
	}
	if action := service.Engine().Check("ads.example.com"); action != adblock.ActionZeroAddress {
		t.Fatalf("action = %v, want the previous rules to stay", action)
	}
}

func TestRefreshOfAnUnknownSourceFails(t *testing.T) {
	service := newService(t)
	err := service.Refresh(context.Background(), "11111111-1111-4111-8111-111111111111")
	if !errors.Is(err, ErrSourceNotFound) {
		t.Fatalf("refresh unknown = %v, want ErrSourceNotFound", err)
	}
}

// blockingServer 起一个「先卡住、等放行」的 blocklist 服务器，并用 started
// 告诉测试「抓取真的开始了」。用信号而不是 sleep：sleep 会让测试在快的
// 机器上侥幸通过、在慢的机器上偶发失败。
func blockingServer(t *testing.T) (url string, started <-chan struct{}, release func()) {
	t.Helper()
	startedChannel := make(chan struct{})
	releaseChannel := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(startedChannel) })
		<-releaseChannel
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	t.Cleanup(server.Close)
	return server.URL + "/hosts", startedChannel, func() { close(releaseChannel) }
}

func TestRefreshDoesNotHoldTheStateLockWhileFetching(t *testing.T) {
	url, started, release := blockingServer(t)
	service := newService(t)
	source := addSourceFor(t, service, url)

	done := make(chan error, 1)
	go func() { done <- service.Refresh(context.Background(), source.ID) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		release()
		t.Fatal("the refresh never reached the server")
	}

	// 抓取还卡着的时候，界面照样能读状态。读状态如果也要等抓取，界面
	// 会在每次刷新时冻住。
	stateRead := make(chan adblock.State, 1)
	go func() { stateRead <- service.State() }()
	select {
	case <-stateRead:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("State() blocked while a refresh was fetching")
	}

	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("refresh: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the refresh did not finish after the server responded")
	}
}

func TestRefreshKeepsConcurrentConfigChanges(t *testing.T) {
	url, started, release := blockingServer(t)
	service := newService(t)
	source := addSourceFor(t, service, url)

	done := make(chan error, 1)
	go func() { done <- service.Refresh(context.Background(), source.ID) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		release()
		t.Fatal("the refresh never reached the server")
	}
	// 抓取进行中改配置：这次改动不能被刷新写回时覆盖掉。
	if err := service.AddWhitelist("keep.example.com"); err != nil {
		release()
		t.Fatalf("add whitelist: %v", err)
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("refresh: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the refresh did not finish after the server responded")
	}

	state := service.State()
	if len(state.Whitelist) != 1 || state.Whitelist[0] != "keep.example.com" {
		t.Fatalf("the concurrent whitelist change was lost: %+v", state.Whitelist)
	}
	if state.Sources[0].RuleCount != 1 {
		t.Fatalf("the refresh result was lost: %+v", state.Sources[0])
	}
	if service.Engine().Check("keep.example.com") != adblock.ActionNone {
		t.Fatalf("the whitelist must apply")
	}
}

// TestRefreshDiscardsRulesWhenTheSourceChangedDuringTheFetch 抓取期间用户把
// 来源换成了另一个地址：抓到的规则属于旧地址，不能冒充新来源的规则生效
// （AI Review：否则用户以为换到了新列表，拦的还是旧列表，而界面显示「刚
// 抓取成功」）。旧的「N 条规则 / 上次抓取时间」也要一起清掉 —— 缓存都不在
// 了，界面不能同时显示「N 条规则」和「还没有缓存」。
func TestRefreshDiscardsRulesWhenTheSourceChangedDuringTheFetch(t *testing.T) {
	var requests atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			// 第一次立刻返回：让来源先有一条成功记录。
			_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
			return
		}
		once.Do(func() { close(started) })
		<-release
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	t.Cleanup(server.Close)

	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	source := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if service.State().Sources[0].RuleCount != 1 {
		t.Fatalf("source = %+v, want a successful fetch first", service.State().Sources[0])
	}

	done := make(chan error, 1)
	go func() { done <- service.Refresh(context.Background(), source.ID) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("the second refresh never reached the server")
	}
	if err := service.UpdateSource(source.ID, SourceInput{
		Name: "list", URL: server.URL + "/other",
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	}); err != nil {
		close(release)
		t.Fatalf("update: %v", err)
	}
	close(release)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the refresh must report that its rules were discarded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the refresh did not finish after the server responded")
	}

	if action := service.Engine().Check("ads.example.com"); action != adblock.ActionNone {
		t.Fatalf("action = %v, want the stale rules discarded", action)
	}
	cache := filepath.Join(service.Directory(), "adblock-cache", source.ID+".txt")
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("the cache written for the old URL survived: %v", err)
	}
	after := service.State().Sources[0]
	if after.RuleCount != 0 || after.LastFetchedAt != nil {
		t.Fatalf("source = %+v, want the stale success record cleared", after)
	}
	if after.LastError == nil || !strings.Contains(*after.LastError, "changed") {
		t.Fatalf("source = %+v, want the reason recorded", after)
	}
	if issue := findIssue(service.Issues(), "source_without_cache"); issue == nil {
		t.Fatalf("issues = %+v, want source_without_cache", service.Issues())
	}
}

// TestUpdateSourceKeepsTheSourceWhenTheOldCacheCannotBeRemoved 旧缓存删不掉
// 时整个更新不做：来源仍然指向旧地址，旧规则仍然属于它。反过来（先落盘
// 新地址、再删缓存）会留下「新地址 + 旧规则」—— 用户以为换了列表，拦的
// 还是旧的（AI Review）。
func TestUpdateSourceKeepsTheSourceWhenTheOldCacheCannotBeRemoved(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, _ := blocklistServer(t, &body)
	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	source := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	// 把缓存文件换成一个非空目录：os.Remove 删不掉它。
	cache := filepath.Join(service.Directory(), "adblock-cache", source.ID+".txt")
	if err := os.Remove(cache); err != nil {
		t.Fatalf("remove cache: %v", err)
	}
	if err := os.Mkdir(cache, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cache, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	err := service.UpdateSource(source.ID, SourceInput{
		Name: "renamed", URL: server.URL + "/other",
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	})
	if err == nil {
		t.Fatal("UpdateSource must report that the old cache could not be removed")
	}
	if !strings.Contains(err.Error(), "left unchanged") {
		t.Fatalf("error = %v, want it to say the source was left unchanged", err)
	}
	after := service.State().Sources[0]
	if after.URL != server.URL+"/hosts" || after.Name != "list" {
		t.Fatalf("source = %+v, want it unchanged", after)
	}
}

// TestRefreshDiscardsRulesWhenTheSourceWasRemovedDuringTheFetch 抓取期间来源
// 被删掉：写进去的缓存没人清理，会留下永远占着磁盘的孤儿文件。
func TestRefreshDiscardsRulesWhenTheSourceWasRemovedDuringTheFetch(t *testing.T) {
	url, started, release := blockingServer(t)
	service := newService(t)
	source := addSourceFor(t, service, url)

	done := make(chan error, 1)
	go func() { done <- service.Refresh(context.Background(), source.ID) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		release()
		t.Fatal("the refresh never reached the server")
	}
	if err := service.RemoveSource(source.ID); err != nil {
		release()
		t.Fatalf("remove: %v", err)
	}
	release()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the refresh must report that the source is gone")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the refresh did not finish after the server responded")
	}

	cache := filepath.Join(service.Directory(), "adblock-cache", source.ID+".txt")
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("an orphan cache file was left behind: %v", err)
	}
	if len(service.State().Sources) != 0 {
		t.Fatalf("sources = %+v", service.State().Sources)
	}
}

// TestAutoRefreshIntervalIsBounded 间隔没有上限的话，足够大的小时数会让
// time.Duration 溢出成负值 —— time.NewTimer(负值) 立刻触发，自动刷新变成
// 不停抓取的忙循环（AI Review）。
func TestAutoRefreshIntervalIsBounded(t *testing.T) {
	if err := newService(t).SetAutoRefresh(true, maxAutoRefreshHours+1); err == nil {
		t.Fatal("an interval beyond the maximum must be rejected")
	}

	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, hits := blocklistServer(t, &body)
	// 磁盘上的间隔是手工写进去的天文数字：读进来之后自动刷新必须被夹住，
	// 不能变成忙循环。
	dir := t.TempDir()
	document := `{
  "enabled": true,
  "sources": [],
  "whitelist": [],
  "auto_refresh_enabled": true,
  "refresh_interval_hours": 8000000
}`
	if err := os.WriteFile(statePath(dir), []byte(document), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	// 不注入 tick：默认换算是 hours * time.Hour，8,000,000 小时会溢出成
	// 负值 —— 那正是要防的忙循环。
	service, err := New(dir)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	t.Cleanup(service.Close)
	if issue := findIssue(service.Issues(), "refresh_interval_too_large"); issue == nil {
		t.Fatalf("issues = %+v, want the oversized interval reported", service.Issues())
	}
	addSourceFor(t, service, server.URL+"/hosts")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service.StartAutoRefresh(ctx)
	time.Sleep(200 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("hits = %d, want no fetch: the interval must stay clamped", hits.Load())
	}
}

func TestRefreshAllSkipsDisabledSources(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, hits := blocklistServer(t, &body)
	service := newService(t)
	enabled := addSourceFor(t, service, server.URL+"/hosts")
	disabled := addSourceFor(t, service, server.URL+"/other")
	if err := service.SetSourceEnabled(disabled.ID, false); err != nil {
		t.Fatalf("disable: %v", err)
	}

	results := service.RefreshAll(context.Background())
	if len(results) != 1 || results[0].SourceID != enabled.ID || results[0].Err != nil {
		t.Fatalf("results = %+v", results)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want only the enabled source fetched", hits.Load())
	}
}

func TestRemoveSourceDeletesItsCache(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, _ := blocklistServer(t, &body)
	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	source := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	if err := service.RemoveSource(source.ID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(service.State().Sources) != 0 {
		t.Fatalf("sources = %+v", service.State().Sources)
	}
	cache := filepath.Join(service.Directory(), "adblock-cache", source.ID+".txt")
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("the cache file survived the removal: %v", err)
	}
	if action := service.Engine().Check("ads.example.com"); action != adblock.ActionNone {
		t.Fatalf("action = %v, want nothing blocked after the removal", action)
	}
	if err := service.RemoveSource(source.ID); !errors.Is(err, ErrSourceNotFound) {
		t.Fatalf("remove twice = %v, want ErrSourceNotFound", err)
	}
}

// TestUpdateSourceDropsTheStaleCache 换了地址或格式，旧缓存里的规则就不再是
// 这个来源的规则了 —— 留着它，用户会以为新列表已经在拦。
func TestUpdateSourceDropsTheStaleCache(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, _ := blocklistServer(t, &body)
	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	source := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if action := service.Engine().Check("ads.example.com"); action != adblock.ActionZeroAddress {
		t.Fatalf("action = %v, want the rules loaded", action)
	}

	if err := service.UpdateSource(source.ID, SourceInput{
		Name: "list", URL: server.URL + "/other",
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if action := service.Engine().Check("ads.example.com"); action != adblock.ActionNone {
		t.Fatalf("action = %v, want the stale rules gone", action)
	}
	if issue := findIssue(service.Issues(), "source_without_cache"); issue == nil {
		t.Fatalf("issues = %+v, want source_without_cache", service.Issues())
	}
	cache := filepath.Join(service.Directory(), "adblock-cache", source.ID+".txt")
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("the stale cache survived: %v", err)
	}

	// 只改名称不动缓存：规则还是这个来源的规则。
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh again: %v", err)
	}
	if err := service.UpdateSource(source.ID, SourceInput{
		Name: "renamed", URL: server.URL + "/other",
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if action := service.Engine().Check("ads.example.com"); action != adblock.ActionZeroAddress {
		t.Fatalf("action = %v, want a rename to keep the rules", action)
	}
}

func TestWhitelistAddAndRemove(t *testing.T) {
	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}

	if err := service.AddWhitelist("  Example.COM. "); err != nil {
		t.Fatalf("add: %v", err)
	}
	if got := service.State().Whitelist; len(got) != 1 || got[0] != "example.com" {
		t.Fatalf("whitelist = %+v", got)
	}
	if err := service.AddWhitelist("example.com"); err == nil {
		t.Fatal("a duplicate must be rejected")
	}
	if err := service.AddWhitelist("*.example.com"); err == nil {
		t.Fatal("a wildcard must be rejected")
	} else if !strings.Contains(err.Error(), "wildcard") {
		t.Fatalf("error = %v, want it to explain the wildcard", err)
	}
	if err := service.AddWhitelist("https://example.com/ads"); err == nil {
		t.Fatal("a URL must be rejected")
	}

	if err := service.RemoveWhitelist("EXAMPLE.com"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(service.State().Whitelist) != 0 {
		t.Fatalf("whitelist = %+v", service.State().Whitelist)
	}
	if err := service.RemoveWhitelist("example.com"); err == nil {
		t.Fatal("removing something that is not there must fail")
	}
}

func TestWhitelistWinsOverBlockRules(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, _ := blocklistServer(t, &body)
	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	source := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := service.AddWhitelist("ads.example.com"); err != nil {
		t.Fatalf("add whitelist: %v", err)
	}
	if action := service.Engine().Check("ads.example.com"); action != adblock.ActionNone {
		t.Fatalf("action = %v, want the whitelist to win", action)
	}
}

func TestSetAutoRefreshValidatesAndPersists(t *testing.T) {
	service := newService(t)

	if err := service.SetAutoRefresh(true, 12); err != nil {
		t.Fatalf("set: %v", err)
	}
	state := service.State()
	if !state.AutoRefreshEnabled || state.RefreshIntervalHours != 12 {
		t.Fatalf("state = %+v", state)
	}
	if err := service.SetAutoRefresh(true, -1); err == nil {
		t.Fatal("a negative interval must be rejected")
	}
	if err := service.SetAutoRefresh(true, 0); err != nil {
		t.Fatalf("0 means never: %v", err)
	}
	if service.State().RefreshIntervalHours != 0 {
		t.Fatalf("state = %+v", service.State())
	}
}

func TestAutoRefreshTicksAndStops(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, hits := blocklistServer(t, &body)
	service := newService(t, WithAutoRefreshTick(func(int) time.Duration { return 20 * time.Millisecond }))
	addSourceFor(t, service, server.URL+"/hosts")
	if err := service.SetAutoRefresh(true, 1); err != nil {
		t.Fatalf("set auto refresh: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service.StartAutoRefresh(ctx)

	// 等规则真的装进来，而不是等「服务器被访问过」：命中计数在处理请求
	// 的第一行就加了，那时状态还没写回。
	deadline := time.Now().Add(3 * time.Second)
	for service.State().Sources[0].RuleCount != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := service.State().Sources[0].RuleCount; got != 1 {
		t.Fatalf("rule count = %d, want the automatic refresh to have fetched (hits = %d)", got, hits.Load())
	}
	if hits.Load() == 0 {
		t.Fatal("the automatic refresh never reached the server")
	}

	cancel()
	time.Sleep(100 * time.Millisecond)
	settled := hits.Load()
	time.Sleep(200 * time.Millisecond)
	if hits.Load() != settled {
		t.Fatalf("the automatic refresh kept running after cancel: %d -> %d", settled, hits.Load())
	}
}

// TestAutoRefreshPicksUpAnIntervalChange 改了间隔要立刻重新计时，而不是把
// 旧的那次等待睡完（AI Review：24 小时改成 1 小时，实际还要等最多 24
// 小时，看起来就像设置没生效）。
func TestAutoRefreshPicksUpAnIntervalChange(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, hits := blocklistServer(t, &body)
	service := newService(t, WithAutoRefreshTick(func(hours int) time.Duration {
		if hours >= 24 {
			return 10 * time.Second
		}
		return 20 * time.Millisecond
	}))
	addSourceFor(t, service, server.URL+"/hosts")
	if err := service.SetAutoRefresh(true, 24); err != nil {
		t.Fatalf("set auto refresh: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service.StartAutoRefresh(ctx)
	time.Sleep(100 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("hits = %d, want the long interval not to have fired yet", hits.Load())
	}

	if err := service.SetAutoRefresh(true, 1); err != nil {
		t.Fatalf("change interval: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for service.State().Sources[0].RuleCount != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := service.State().Sources[0].RuleCount; got != 1 {
		t.Fatalf("rule count = %d, want the new interval to be picked up without waiting out the old one", got)
	}
}

func TestAutoRefreshStaysOffWhenDisabled(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, hits := blocklistServer(t, &body)
	service := newService(t, WithAutoRefreshTick(func(int) time.Duration { return 10 * time.Millisecond }))
	addSourceFor(t, service, server.URL+"/hosts")

	cases := []struct {
		name    string
		enabled bool
		hours   int
	}{
		{"switch off", false, 1},
		{"interval zero", true, 0},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if err := service.SetAutoRefresh(testCase.enabled, testCase.hours); err != nil {
				t.Fatalf("set: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			service.StartAutoRefresh(ctx)
			time.Sleep(150 * time.Millisecond)
			if hits.Load() != 0 {
				t.Fatalf("hits = %d, want no automatic fetch", hits.Load())
			}
		})
	}
}

func TestStatsFollowTheEngine(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, _ := blocklistServer(t, &body)
	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	source := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	service.Engine().Check("ads.example.com")
	service.Engine().Check("ads.example.com")
	service.Engine().Check("clean.example.org")

	stats := service.Stats()
	if stats.HitsZeroAddress != 2 || stats.Misses != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestConcurrentUseIsSerialized(t *testing.T) {
	service := newService(t)
	var group sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		group.Add(1)
		go func(worker int) {
			defer group.Done()
			for round := 0; round < 20; round++ {
				if err := service.SetEnabled(round%2 == 0); err != nil {
					t.Errorf("set enabled: %v", err)
					return
				}
				if err := service.AddWhitelist(fmt.Sprintf("host-%d-%d.example.com", worker, round)); err != nil {
					t.Errorf("add whitelist: %v", err)
					return
				}
				_ = service.State()
				_ = service.Issues()
				_ = service.Stats()
			}
		}(worker)
	}
	group.Wait()

	// 磁盘上的白名单必须和内存里的一致：锁没包住「读 → 改 → 写」就会丢
	// 条目。
	written := readStateFile(t, service.Directory())
	list, _ := written["whitelist"].([]any)
	if len(list) != len(service.State().Whitelist) {
		t.Fatalf("disk has %d entries, memory has %d", len(list), len(service.State().Whitelist))
	}
}

func TestCloseStopsTheAutoRefresh(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	server, hits := blocklistServer(t, &body)
	service, err := New(t.TempDir(), WithAutoRefreshTick(func(int) time.Duration { return 10 * time.Millisecond }))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	source := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.SetAutoRefresh(true, 1); err != nil {
		t.Fatalf("set: %v", err)
	}
	service.StartAutoRefresh(context.Background())
	service.Close()
	if err := service.Refresh(context.Background(), source.ID); err == nil {
		t.Fatal("a refresh after Close must fail")
	}
	time.Sleep(80 * time.Millisecond)
	settled := hits.Load()
	time.Sleep(150 * time.Millisecond)
	if hits.Load() != settled {
		t.Fatalf("the automatic refresh kept running after Close: %d -> %d", settled, hits.Load())
	}
}

// —— 增量同步与锁外编译（#138）——

// newServiceWithRules 建一个带缓存规则的服务（一个来源，N 条规则）。
func newServiceWithRules(t *testing.T, ruleCount int, opts ...Option) (*Service, string) {
	t.Helper()
	directory := t.TempDir()
	var builder strings.Builder
	for index := 0; index < ruleCount; index++ {
		fmt.Fprintf(&builder, "0.0.0.0 ads%d.example.com\n", index)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(builder.String()))
	}))
	t.Cleanup(server.Close)

	service, err := New(directory, opts...)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	t.Cleanup(func() { service.Close() })
	source, err := service.AddSource(SourceInput{
		Name:     "probe",
		URL:      server.URL,
		Response: adblock.ResponseZeroAddress,
		Format:   adblock.FormatHosts,
	})
	if err != nil {
		t.Fatalf("add source: %v", err)
	}
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	return service, source.ID
}

// TestWhitelistChangeDoesNotReadTheCaches 改白名单不能重读缓存：把缓存文件
// 删掉再改白名单，引擎里的规则一条都不能少，也不能冒出「没有缓存」的
// 问题（#138）。
func TestWhitelistChangeDoesNotReadTheCaches(t *testing.T) {
	service, sourceID := newServiceWithRules(t, 3)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	before := service.View()

	cachePath, err := adblock.NewStore(service.Directory()).CachePath(sourceID)
	if err != nil {
		t.Fatalf("cache path: %v", err)
	}
	if err := os.Remove(cachePath); err != nil {
		t.Fatalf("remove cache: %v", err)
	}

	if err := service.AddWhitelist("ads1.example.com"); err != nil {
		t.Fatalf("add whitelist: %v", err)
	}
	if err := service.RemoveWhitelist("ads1.example.com"); err != nil {
		t.Fatalf("remove whitelist: %v", err)
	}

	after := service.View()
	if after.ZeroAddress != before.ZeroAddress {
		t.Fatalf("zero address rules = %d, want %d: 改白名单不能重读缓存", after.ZeroAddress, before.ZeroAddress)
	}
	for _, issue := range service.Issues() {
		if issue.Code == "source_without_cache" || issue.Code == "source_without_rules" {
			t.Fatalf("issue = %+v, want no cache-related issue: 改白名单没有读缓存", issue)
		}
	}
}

// TestTogglingDoesNotReadTheCaches 切开关同样不能重读缓存。
func TestTogglingDoesNotReadTheCaches(t *testing.T) {
	service, sourceID := newServiceWithRules(t, 3)
	before := service.View()
	cachePath, err := adblock.NewStore(service.Directory()).CachePath(sourceID)
	if err != nil {
		t.Fatalf("cache path: %v", err)
	}
	if err := os.Remove(cachePath); err != nil {
		t.Fatalf("remove cache: %v", err)
	}

	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if err := service.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable again: %v", err)
	}
	if after := service.View(); after.ZeroAddress != before.ZeroAddress {
		t.Fatalf("zero address rules = %d, want %d: 切开关不能重读缓存", after.ZeroAddress, before.ZeroAddress)
	}
	if service.Engine().Check("ads1.example.com") != adblock.ActionZeroAddress {
		t.Fatal("the rules must still be in the engine after toggling")
	}
}

// TestStateIsReadableWhileTheEngineIsBeingRebuilt 编译在状态锁之外做：编译
// 卡住的时候界面照样能读状态（#138：自动刷新期间界面不卡）。
func TestStateIsReadableWhileTheEngineIsBeingRebuilt(t *testing.T) {
	compiling := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })

	// 只有被测的那次编译才卡住：构造服务时的首次同步不能卡。
	var block atomic.Bool
	service, sourceID := newServiceWithRules(t, 2, withCompiler(func(store *adblock.Store, state adblock.State) (adblock.Rules, []adblock.Issue) {
		if block.Load() {
			select {
			case compiling <- struct{}{}:
			default:
			}
			<-release
		}
		return adblock.CompileRules(store, state)
	}))

	block.Store(true)
	done := make(chan error, 1)
	go func() {
		done <- service.SetSourceEnabled(sourceID, false)
	}()
	select {
	case <-compiling:
	case <-time.After(2 * time.Second):
		t.Fatal("the compiler was never called")
	}

	read := make(chan struct{})
	go func() {
		_ = service.State()
		_ = service.Issues()
		close(read)
	}()
	select {
	case <-read:
	case <-time.After(2 * time.Second):
		t.Fatal("State()/Issues() blocked while the engine was being rebuilt")
	}

	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("set source enabled: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the operation did not finish after the compiler was released")
	}
}

// —— 增量改动不能被进行中的全量编译覆盖（#143 Review 🔴）——

// blockingCompiler 造一个「第 N 次调用会卡住」的编译器。
func blockingCompiler(blockOnCall int) (compile func(*adblock.Store, adblock.State) (adblock.Rules, []adblock.Issue), compiling chan struct{}, release func()) {
	compiling = make(chan struct{}, 1)
	released := make(chan struct{})
	var once sync.Once
	var calls atomic.Int32
	compile = func(store *adblock.Store, state adblock.State) (adblock.Rules, []adblock.Issue) {
		if int(calls.Add(1)) == blockOnCall {
			select {
			case compiling <- struct{}{}:
			default:
			}
			<-released
		}
		return adblock.CompileRules(store, state)
	}
	release = func() { once.Do(func() { close(released) }) }
	return compile, compiling, release
}

// TestTogglingSurvivesACompileInFlight 编译期间用户打开开关：编译结束后引擎
// 必须还是开的。旧实现会把编译开始时那份旧快照（关）换进去，磁盘显示已
// 开启、引擎却是关的。
func TestTogglingSurvivesACompileInFlight(t *testing.T) {
	compile, compiling, release := blockingCompiler(3)
	t.Cleanup(release)
	service, sourceID := newServiceWithRules(t, 2, withCompiler(compile))

	// 第 3 次编译 = 这次全量同步（加来源 1 次 + 刷新 1 次；关闭态空构造不再多余编译，#189）。
	// 用「来源保持启用」触发全量同步：规则不会因此消失。
	full := make(chan error, 1)
	go func() { full <- service.SetSourceEnabled(sourceID, true) }()
	select {
	case <-compiling:
	case <-time.After(2 * time.Second):
		t.Fatal("the compiler was never called")
	}

	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}

	release()
	select {
	case err := <-full:
		if err != nil {
			t.Fatalf("set source enabled: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the full sync did not finish")
	}

	if !service.Engine().Enabled() {
		t.Fatal("the engine must stay enabled: 编译期间的开关改动不能被旧快照覆盖")
	}
	if service.Engine().Check("ads1.example.com") != adblock.ActionZeroAddress {
		t.Fatal("the rules must still block after the compile")
	}
}

// TestWhitelistChangeSurvivesACompileInFlight 编译期间加的白名单同样不能被
// 编译结束时的旧白名单盖掉。
func TestWhitelistChangeSurvivesACompileInFlight(t *testing.T) {
	compile, compiling, release := blockingCompiler(3)
	t.Cleanup(release)
	service, sourceID := newServiceWithRules(t, 2, withCompiler(compile))
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}

	full := make(chan error, 1)
	go func() { full <- service.SetSourceEnabled(sourceID, true) }()
	select {
	case <-compiling:
	case <-time.After(2 * time.Second):
		t.Fatal("the compiler was never called")
	}

	if err := service.AddWhitelist("ads1.example.com"); err != nil {
		t.Fatalf("add whitelist: %v", err)
	}

	release()
	select {
	case err := <-full:
		if err != nil {
			t.Fatalf("set source enabled: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the full sync did not finish")
	}

	if got := service.Engine().View().Whitelist; got != 1 {
		t.Fatalf("whitelist in the engine = %d, want 1: 编译期间的改动不能被覆盖", got)
	}
	if service.Engine().Check("ads1.example.com") != adblock.ActionNone {
		t.Fatal("the whitelisted domain must not be blocked")
	}
}

// TestConcurrentTogglesLeaveTheEngineMatchingTheDisk 并发切开关之后，引擎与
// 落盘状态必须一致（#143 Review 🟡）。
func TestConcurrentTogglesLeaveTheEngineMatchingTheDisk(t *testing.T) {
	service, _ := newServiceWithRules(t, 2)
	var group sync.WaitGroup
	for index := 0; index < 16; index++ {
		group.Add(1)
		go func(even bool) {
			defer group.Done()
			for round := 0; round < 20; round++ {
				if err := service.SetEnabled(even); err != nil {
					t.Errorf("set enabled: %v", err)
					return
				}
			}
		}(index%2 == 0)
	}
	group.Wait()

	if service.Engine().Enabled() != service.State().Enabled {
		t.Fatalf("engine enabled = %v, state enabled = %v: 引擎必须跟磁盘一致",
			service.Engine().Enabled(), service.State().Enabled)
	}
}

// pauseFirstEngineApply 让「读完状态 → 写引擎」这段窗口在第一次调用时卡住，
// 并把每次调用都记到通道里：测试据此判断「另一次调用有没有在窗口里挤进
// 来」。
func pauseFirstEngineApply(t *testing.T, service *Service) (calls <-chan struct{}, release func()) {
	t.Helper()
	signals := make(chan struct{}, 16)
	released := make(chan struct{})
	var releaseOnce sync.Once
	var blockOnce sync.Once
	service.beforeEngineApply = func() {
		select {
		case signals <- struct{}{}:
		default:
		}
		blockOnce.Do(func() { <-released })
	}
	t.Cleanup(func() { releaseOnce.Do(func() { close(released) }) })
	return signals, func() { releaseOnce.Do(func() { close(released) }) }
}

// TestEngineUpdatesAreSerializedAndUseTheLatestState 引擎更新必须串行，且每次
// 写引擎用的都是**最新**状态：把「读完状态 → 写引擎」之间的窗口撑开，让
// 另一次调用在窗口里把状态改掉（#143 Review 🔴/🟡）。
func TestEngineUpdatesAreSerializedAndUseTheLatestState(t *testing.T) {
	service, _ := newServiceWithRules(t, 2)
	calls, release := pauseFirstEngineApply(t, service)

	first := make(chan error, 1)
	go func() { first <- service.SetEnabled(true) }()
	select {
	case <-calls:
	case <-time.After(2 * time.Second):
		t.Fatal("the engine update did not go through the serialized path")
	}

	// 窗口里另一次调用把状态改成 false。
	second := make(chan error, 1)
	go func() { second <- service.SetEnabled(false) }()
	waitFor(t, func() bool { return !service.State().Enabled }, "the second call never committed its state")

	// 第一次调用还没写引擎：第二次调用**不能**挤到写引擎那一步。
	select {
	case <-calls:
		t.Fatal("the second update reached the engine while the first one was still in flight: 引擎更新没有串行化")
	case <-time.After(500 * time.Millisecond):
	}

	release()
	for _, done := range []chan error{first, second} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("set enabled: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("an engine update never finished")
		}
	}

	if service.Engine().Enabled() != service.State().Enabled {
		t.Fatalf("engine enabled = %v, state enabled = %v: 引擎必须跟最新状态一致",
			service.Engine().Enabled(), service.State().Enabled)
	}
	if service.Engine().Enabled() {
		t.Fatal("the later change (off) must win")
	}
}

// TestWhitelistUpdatesAreSerialized 白名单的引擎更新同样要串行。
func TestWhitelistUpdatesAreSerialized(t *testing.T) {
	service, _ := newServiceWithRules(t, 2)
	calls, release := pauseFirstEngineApply(t, service)

	first := make(chan error, 1)
	go func() { first <- service.AddWhitelist("ads1.example.com") }()
	select {
	case <-calls:
	case <-time.After(2 * time.Second):
		t.Fatal("the whitelist update did not go through the serialized path")
	}

	second := make(chan error, 1)
	go func() { second <- service.RemoveWhitelist("ads1.example.com") }()
	waitFor(t, func() bool { return len(service.State().Whitelist) == 0 }, "the second call never committed its state")

	select {
	case <-calls:
		t.Fatal("the second whitelist update reached the engine while the first was still in flight")
	case <-time.After(500 * time.Millisecond):
	}

	release()
	for _, done := range []chan error{first, second} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("whitelist update: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("a whitelist update never finished")
		}
	}

	if got := service.Engine().View().Whitelist; got != 0 {
		t.Fatalf("whitelist in the engine = %d, want 0 (the later removal must win)", got)
	}
}

// waitFor 有界地等一个条件成立。
func waitFor(t *testing.T, condition func() bool, message string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for !condition() {
		select {
		case <-deadline:
			t.Fatal(message)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// TestRefreshWritesTheDetectedFormatBack 声明的格式读不顺时探测另一种格式，
// 并把实际用的格式**落盘**（#147）：状态文件里的 format 只能是 hosts /
// domains —— 本仓库自己的 internal/storage 模型以及
// 源项目都硬性要求这一点，写进别的值会让整份文件读不回来。
func TestRefreshWritesTheDetectedFormatBack(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ads.example.com\ntracker.example.com\n"))
	}))
	defer server.Close()

	service := newService(t)
	source, err := service.AddSource(SourceInput{
		Name: "list", URL: server.URL,
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got := service.State().Sources[0]; got.Format != adblock.FormatDomains || got.RuleCount != 2 {
		t.Fatalf("source = %+v, want the detected format and 2 rules", got)
	}

	// 落盘的值也在共有值域里。
	document := readStateFile(t, service.Directory())
	sources, _ := document["sources"].([]any)
	if len(sources) != 1 {
		t.Fatalf("state file sources = %v", document["sources"])
	}
	entry, _ := sources[0].(map[string]any)
	if entry["format"] != string(adblock.FormatDomains) {
		t.Fatalf("persisted format = %v, want %q", entry["format"], adblock.FormatDomains)
	}
}

// TestApplyRefreshResultToleratesAFormatWrittenBackByARefresh 格式会被刷新
// 自己改写（探测回写）。「刷新期间来源被改了」的守卫不能把它当成用户改
// 来源 —— 那会删掉缓存、把规则数清零，广告屏蔽静默失效（#147 review）。
//
// 今天 Refresh 全程持有 refreshMu，两次刷新不会重叠；这条测试直接钉住守卫
// 的判定，免得以后出现不串行的刷新路径时踩坑。
func TestApplyRefreshResultToleratesAFormatWrittenBackByARefresh(t *testing.T) {
	service := newService(t)
	source, err := service.AddSource(SourceInput{
		Name: "list", URL: "https://example.com/list",
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := adblock.NewStore(service.Directory()).WriteCache(source.ID, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	startedWith := service.State().Sources[0] // format = hosts

	// 先落地的一次刷新把格式写成了 domains。
	first := cloneState(service.State())
	first.FindSource(source.ID).Format = adblock.FormatDomains
	first.FindSource(source.ID).RuleCount = 2
	if outcome, saveErr := service.applyRefreshResult(source.ID, startedWith, first); outcome != nil || saveErr != nil {
		t.Fatalf("first refresh: outcome=%v saveErr=%v", outcome, saveErr)
	}

	// 后落地的那次刷新开始时看到的还是 hosts。
	second := cloneState(service.State())
	second.FindSource(source.ID).Format = adblock.FormatDomains
	second.FindSource(source.ID).RuleCount = 2
	outcome, saveErr := service.applyRefreshResult(source.ID, startedWith, second)
	if outcome != nil || saveErr != nil {
		t.Fatalf("a concurrent refresh must not look like a user edit: outcome=%v saveErr=%v", outcome, saveErr)
	}
	if got := service.State().Sources[0]; got.RuleCount != 2 || got.Format != adblock.FormatDomains {
		t.Fatalf("source = %+v, want the rules kept", got)
	}
	if _, ok, err := adblock.NewStore(service.Directory()).ReadCache(source.ID); err != nil || !ok {
		t.Fatalf("cache: ok=%v err=%v, want it kept", ok, err)
	}

	// 别人真的改了格式（这次刷新开始时是 hosts、用的也是 hosts，而状态已经
	// 被改成 domains）：仍然要判定为「来源被改过」。
	edited := service.State().Sources[0]
	edited.Format = adblock.FormatHosts
	third := cloneState(service.State())
	third.FindSource(source.ID).Format = adblock.FormatHosts
	outcome, _ = service.applyRefreshResult(source.ID, edited, third)
	if outcome == nil {
		t.Fatal("a real edit by someone else must still be caught")
	}
}

// —— 有效变更通知回调（#183：联动系统 DNS 缓存刷新）——

func TestOnEffectiveChangeCallback(t *testing.T) {
	var body atomic.Value
	body.Store("0.0.0.0 ads.example.com\n")
	var etag atomic.Value
	etag.Store(`"v1"`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		currentTag := etag.Load().(string)
		if r.Header.Get("If-None-Match") == currentTag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", currentTag)
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	defer server.Close()

	var notifications atomic.Int32
	service := newService(t, WithOnEffectiveChange(func() {
		notifications.Add(1)
	}))
	source := addSourceFor(t, service, server.URL+"/hosts")

	// 关闭态下的各种改动不会影响当前 DNS 裁决，不应无谓触发缓存刷新。
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh while disabled: %v", err)
	}
	if err := service.AddWhitelist("safe.example.com"); err != nil {
		t.Fatalf("add whitelist while disabled: %v", err)
	}
	if err := service.RemoveWhitelist("safe.example.com"); err != nil {
		t.Fatalf("remove whitelist while disabled: %v", err)
	}
	if err := service.SetSourceEnabled(source.ID, false); err != nil {
		t.Fatalf("pause source while disabled: %v", err)
	}
	if err := service.SetSourceEnabled(source.ID, true); err != nil {
		t.Fatalf("resume source while disabled: %v", err)
	}
	if got := notifications.Load(); got != 0 {
		t.Fatalf("notifications while disabled = %d, want 0", got)
	}

	// 开启开关：关 → 开 必须触发；重复设为 true 不再触发。
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if got := notifications.Load(); got != 1 {
		t.Fatalf("notifications after enable = %d, want 1", got)
	}
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable again: %v", err)
	}
	if got := notifications.Load(); got != 1 {
		t.Fatalf("notifications after redundant enable = %d, want 1", got)
	}

	// 开启态下白名单增删触发。
	if err := service.AddWhitelist("allow.example.com"); err != nil {
		t.Fatalf("add whitelist: %v", err)
	}
	if err := service.RemoveWhitelist("allow.example.com"); err != nil {
		t.Fatalf("remove whitelist: %v", err)
	}
	if got := notifications.Load(); got != 3 {
		t.Fatalf("notifications after whitelist add/remove = %d, want 3", got)
	}

	// 开启态下 304 Not Modified 没有改变规则，不应触发；内容变化后刷新应触发。
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh 304: %v", err)
	}
	if got := notifications.Load(); got != 3 {
		t.Fatalf("notifications after 304 refresh = %d, want 3", got)
	}
	body.Store("0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com\n")
	etag.Store(`"v2"`)
	if err := service.Refresh(context.Background(), source.ID); err != nil {
		t.Fatalf("refresh v2: %v", err)
	}
	if got := notifications.Load(); got != 4 {
		t.Fatalf("notifications after updated refresh = %d, want 4", got)
	}

	// 仅改来源名称不改变拦截语义，不应触发；改应答类型应触发。
	if err := service.UpdateSource(source.ID, SourceInput{
		Name:     "renamed",
		URL:      server.URL + "/hosts",
		Response: adblock.ResponseZeroAddress,
		Format:   adblock.FormatHosts,
	}); err != nil {
		t.Fatalf("rename source: %v", err)
	}
	if got := notifications.Load(); got != 4 {
		t.Fatalf("notifications after rename = %d, want 4", got)
	}
	if err := service.UpdateSource(source.ID, SourceInput{
		Name:     "renamed",
		URL:      server.URL + "/hosts",
		Response: adblock.ResponseNXDomain,
		Format:   adblock.FormatHosts,
	}); err != nil {
		t.Fatalf("change response: %v", err)
	}
	if got := notifications.Load(); got != 5 {
		t.Fatalf("notifications after response change = %d, want 5", got)
	}

	// 暂停来源触发，重复暂停不触发；删除已停用来源不触发。
	if err := service.SetSourceEnabled(source.ID, false); err != nil {
		t.Fatalf("pause source: %v", err)
	}
	if err := service.SetSourceEnabled(source.ID, false); err != nil {
		t.Fatalf("pause source again: %v", err)
	}
	if got := notifications.Load(); got != 6 {
		t.Fatalf("notifications after pause = %d, want 6", got)
	}
	if err := service.RemoveSource(source.ID); err != nil {
		t.Fatalf("remove paused source: %v", err)
	}
	if got := notifications.Load(); got != 6 {
		t.Fatalf("notifications after removing paused source = %d, want 6", got)
	}

	// 删除启用中的来源应触发。
	activeSource := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.Refresh(context.Background(), activeSource.ID); err != nil {
		t.Fatalf("refresh active source: %v", err)
	}
	beforeRemove := notifications.Load()
	if err := service.RemoveSource(activeSource.ID); err != nil {
		t.Fatalf("remove active source: %v", err)
	}
	if got := notifications.Load(); got != beforeRemove+1 {
		t.Fatalf("notifications after removing active source = %d, want %d", got, beforeRemove+1)
	}

	// 支持运行后通过 SetOnEffectiveChange 替换/接线回调（alphaboot 组装顺序）。
	var replaced atomic.Int32
	service.SetOnEffectiveChange(func() { replaced.Add(1) })
	if err := service.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if got := replaced.Load(); got != 1 {
		t.Fatalf("replaced callback calls = %d, want 1", got)
	}
}

// —— 基于 LastFetchedAt 的到期调度、失败退避与并发 RefreshAll（#184）——

func TestAutoRefreshChecksLastFetchedAtOnStartupAndAfterClockJump(t *testing.T) {
	var hitsStale, hitsFresh atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stale":
			hitsStale.Add(1)
		case "/fresh":
			hitsFresh.Add(1)
		}
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()

	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	currentTime := base
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return currentTime
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		currentTime = currentTime.Add(d)
		clockMu.Unlock()
	}

	dir := t.TempDir()
	store := adblock.NewStore(dir)
	staleTime := base.Add(-25 * time.Hour)
	freshTime := base.Add(-1 * time.Hour)
	seed := adblock.Default()
	seed.AutoRefreshEnabled = true
	seed.RefreshIntervalHours = 24
	seed.Sources = []adblock.Source{
		{
			ID:            "11111111-1111-4111-8111-111111111111",
			Name:          "stale",
			URL:           server.URL + "/stale",
			Enabled:       true,
			Response:      adblock.ResponseZeroAddress,
			Format:        adblock.FormatHosts,
			LastFetchedAt: &staleTime,
			RuleCount:     1,
		},
		{
			ID:            "22222222-2222-4222-8222-222222222222",
			Name:          "fresh",
			URL:           server.URL + "/fresh",
			Enabled:       true,
			Response:      adblock.ResponseZeroAddress,
			Format:        adblock.FormatHosts,
			LastFetchedAt: &freshTime,
			RuleCount:     1,
		},
	}
	if err := store.Save(seed); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	if err := store.WriteCache("22222222-2222-4222-8222-222222222222", []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("seed fresh cache: %v", err)
	}

	service, err := New(dir,
		WithClock(nowFn),
		WithAutoRefreshStartupDelay(20*time.Millisecond),
		WithAutoRefreshCheckInterval(25*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(func() { service.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service.StartAutoRefresh(ctx)

	// 启动延迟后应自动补刷已过期的 stale，但不刷仍新鲜且有缓存的 fresh。
	waitFor(t, func() bool { return hitsStale.Load() >= 1 }, "stale source was not refreshed after startup delay")
	time.Sleep(80 * time.Millisecond)
	if got := hitsFresh.Load(); got != 0 {
		t.Fatalf("fresh source hits = %d, want 0 while within interval and cached", got)
	}

	// 即使 fresh 的 LastFetchedAt 仍新鲜，若缓存文件丢失也应视为到期自动补刷。
	if err := store.DeleteCache("22222222-2222-4222-8222-222222222222"); err != nil {
		t.Fatalf("delete fresh cache: %v", err)
	}
	// 等两个来源本次刷新都落盘（LastFetchedAt == base）再推进墙钟，避免在
	// Refresher 写入 LastFetchedAt 之前就把时钟拨快 25 小时。
	waitFor(t, func() bool {
		if hitsFresh.Load() < 1 {
			return false
		}
		st := service.State()
		s1 := st.FindSource("11111111-1111-4111-8111-111111111111")
		s2 := st.FindSource("22222222-2222-4222-8222-222222222222")
		return s1 != nil && s1.LastFetchedAt != nil && s1.LastFetchedAt.Equal(base) &&
			s2 != nil && s2.LastFetchedAt != nil && s2.LastFetchedAt.Equal(base)
	}, "fresh source with missing cache was not refetched and persisted")

	// 模拟休眠/跨天：墙钟推进 25 小时，两个来源都到期，下一次巡检应全部刷新。
	advanceClock(25 * time.Hour)
	waitFor(t, func() bool { return hitsFresh.Load() >= 2 && hitsStale.Load() >= 2 }, "sources were not refreshed after wall-clock jump")
}

func TestAutoRefreshBacksOffFailedSources(t *testing.T) {
	var hits atomic.Int32
	var shouldFail atomic.Bool
	shouldFail.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		if shouldFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()

	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	currentTime := base
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return currentTime
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		currentTime = currentTime.Add(d)
		clockMu.Unlock()
	}

	service := newService(t,
		WithClock(nowFn),
		WithAutoRefreshStartupDelay(15*time.Millisecond),
		WithAutoRefreshCheckInterval(20*time.Millisecond),
		WithAutoRefreshFailureBackoff(time.Hour),
	)
	source := addSourceFor(t, service, server.URL+"/hosts")
	if err := service.SetAutoRefresh(true, 24); err != nil {
		t.Fatalf("set auto refresh: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service.StartAutoRefresh(ctx)

	// 首次自动刷新失败后，在 1 小时退避期内不应被反复重试。
	waitFor(t, func() bool { return hits.Load() == 1 && service.State().Sources[0].LastRefreshFailedAt != nil }, "initial auto refresh did not fail as expected")
	time.Sleep(100 * time.Millisecond)
	if got := hits.Load(); got != 1 {
		t.Fatalf("hits during failure backoff = %d, want 1", got)
	}

	// 手动刷新不受自动刷新退避限制。
	if err := service.Refresh(context.Background(), source.ID); err == nil {
		t.Fatal("manual refresh should still attempt and observe HTTP 500")
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("hits after manual refresh = %d, want 2", got)
	}

	// 恢复服务器并推进时钟超过退避期，自动刷新应再次尝试并成功。
	shouldFail.Store(false)
	advanceClock(61 * time.Minute)
	waitFor(t, func() bool { return service.State().Sources[0].RuleCount == 1 }, "source did not recover after backoff elapsed")
}

func TestRefreshAllRunsConcurrentlyAndCompilesOnce(t *testing.T) {
	const count = 3
	arrived := make(chan struct{}, count)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-release
		_, _ = fmt.Fprintf(w, "0.0.0.0 %s.example.com\n", strings.TrimPrefix(r.URL.Path, "/"))
	}))
	defer server.Close()

	var compiles atomic.Int32
	var trackCompiles atomic.Bool
	service := newService(t, withCompiler(func(store *adblock.Store, state adblock.State) (adblock.Rules, []adblock.Issue) {
		if trackCompiles.Load() {
			compiles.Add(1)
		}
		return adblock.CompileRules(store, state)
	}))
	for i := 0; i < count; i++ {
		addSourceFor(t, service, fmt.Sprintf("%s/s%d", server.URL, i))
	}
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	trackCompiles.Store(true)

	done := make(chan []adblock.RefreshResult, 1)
	go func() {
		done <- service.RefreshAll(context.Background())
	}()

	// 3 个请求必须能同时到达服务器（若串行则只会到 1 个并超时）。
	for i := 0; i < count; i++ {
		select {
		case <-arrived:
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d/%d refresh requests ran concurrently", i, count)
		}
	}
	releaseOnce.Do(func() { close(release) })

	var results []adblock.RefreshResult
	select {
	case results = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("RefreshAll did not finish")
	}
	if len(results) != count {
		t.Fatalf("results = %d, want %d", len(results), count)
	}
	for _, res := range results {
		if res.Err != nil {
			t.Fatalf("source %s failed: %v", res.SourceID, res.Err)
		}
	}
	if got := compiles.Load(); got != 1 {
		t.Fatalf("compiles during RefreshAll = %d, want 1 merged compile", got)
	}
	if got := service.View().ZeroAddress; got != count {
		t.Fatalf("engine rules = %d, want %d", got, count)
	}
}

// —— 域名裁决解释与环形活动日志（#186）——

func TestServiceExplainAndActivity(t *testing.T) {
	service, _ := newServiceWithRules(t, 2)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}

	// Explain 返回命中的具体规则，且不污染统计计数。
	decision := service.Explain("pixel.ads1.example.com.")
	if decision.Action != adblock.ActionZeroAddress ||
		decision.Reason != adblock.ReasonZeroAddress ||
		decision.MatchedRule != "ads1.example.com" ||
		!decision.Enabled {
		t.Fatalf("Explain = %+v, want zero_address matched ads1.example.com", decision)
	}
	if stats := service.Stats(); stats != (adblock.Stats{}) {
		t.Fatalf("Explain mutated stats: %+v", stats)
	}

	// 加白名单后，Explain 立即反映白名单放行。
	if err := service.AddWhitelist("ads1.example.com"); err != nil {
		t.Fatalf("add whitelist: %v", err)
	}
	afterAllow := service.Explain("pixel.ads1.example.com")
	if afterAllow.Action != adblock.ActionNone ||
		afterAllow.Reason != adblock.ReasonWhitelist ||
		afterAllow.MatchedRule != "ads1.example.com" {
		t.Fatalf("Explain after whitelist = %+v, want whitelist", afterAllow)
	}

	// 关闭开关后，Explain 反映已关闭。
	if err := service.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	whenOff := service.Explain("ads2.example.com")
	if whenOff.Enabled || whenOff.Reason != adblock.ReasonDisabled {
		t.Fatalf("Explain while off = %+v, want disabled", whenOff)
	}

	// 活动日志透传引擎环形缓冲并支持清空。
	service.Engine().RecordActivity(adblock.ActivityEvent{
		Domain:      "ads2.example.com",
		QueryType:   "A",
		Action:      adblock.ActionZeroAddress,
		Reason:      adblock.ReasonZeroAddress,
		MatchedRule: "ads2.example.com",
	})
	if events := service.RecentActivity(); len(events) != 1 || events[0].Domain != "ads2.example.com" {
		t.Fatalf("RecentActivity = %+v, want 1 event", events)
	}
	service.ClearActivity()
	if events := service.RecentActivity(); len(events) != 0 {
		t.Fatalf("RecentActivity after clear = %+v, want empty", events)
	}
}

// —— 编辑来源上限覆盖、临时暂停、批量白名单与自定义屏蔽域名（#187）——

func TestServiceRulesLimitOverrideValidationAndPersistence(t *testing.T) {
	service := newService(t)
	limit := 800_000
	source, err := service.AddSource(SourceInput{
		Name:               "Large List",
		URL:                "https://example.com/large.txt",
		Response:           adblock.ResponseZeroAddress,
		Format:             adblock.FormatHosts,
		RulesLimitOverride: &limit,
	})
	if err != nil {
		t.Fatalf("AddSource with override: %v", err)
	}
	if source.RulesLimitOverride == nil || *source.RulesLimitOverride != 800_000 {
		t.Fatalf("created override = %v, want 800000", source.RulesLimitOverride)
	}

	// 非法上限（0 / 负数 / 超过 200 万绝对上限）必须被拒绝。
	for _, bad := range []int{0, -100, adblock.AbsoluteMaxRulesPerSource + 1} {
		v := bad
		if err := service.UpdateSource(source.ID, SourceInput{
			Name:               "Large List",
			URL:                "https://example.com/large.txt",
			Response:           adblock.ResponseZeroAddress,
			Format:             adblock.FormatHosts,
			RulesLimitOverride: &v,
		}); err == nil {
			t.Fatalf("UpdateSource accepted invalid limit %d", bad)
		}
	}

	// 更新为新的合法上限并落盘。
	updatedLimit := 1_200_000
	if err := service.UpdateSource(source.ID, SourceInput{
		Name:               "Renamed List",
		URL:                "https://example.com/large.txt",
		Response:           adblock.ResponseNXDomain,
		Format:             adblock.FormatHosts,
		RulesLimitOverride: &updatedLimit,
	}); err != nil {
		t.Fatalf("UpdateSource valid override: %v", err)
	}
	got := service.State().Sources[0]
	if got.Name != "Renamed List" || got.Response != adblock.ResponseNXDomain ||
		got.RulesLimitOverride == nil || *got.RulesLimitOverride != 1_200_000 {
		t.Fatalf("updated source = %+v, want updated name/response/limit", got)
	}

	// 清空为 nil 恢复默认上限。
	if err := service.UpdateSource(source.ID, SourceInput{
		Name:     "Renamed List",
		URL:      "https://example.com/large.txt",
		Response: adblock.ResponseNXDomain,
		Format:   adblock.FormatHosts,
	}); err != nil {
		t.Fatalf("UpdateSource clear override: %v", err)
	}
	if got := service.State().Sources[0].RulesLimitOverride; got != nil {
		t.Fatalf("cleared override = %v, want nil", *got)
	}
}

func TestServiceTemporaryPauseAutoResumesAndDoesNotPersistOff(t *testing.T) {
	service, _ := newServiceWithRules(t, 1)
	var flushes atomic.Int32
	var pauseExpired atomic.Int32
	service.SetOnEffectiveChange(func() { flushes.Add(1) })
	service.SetOnPauseChange(func() { pauseExpired.Add(1) })

	// 关闭态不允许暂停。
	if err := service.PauseFor(time.Minute); err == nil {
		t.Fatal("PauseFor while disabled must fail")
	}

	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	flushes.Store(0)

	// 暂停 60ms：引擎立即停止拦截，但磁盘 adblock.json 保持 enabled=true。
	if err := service.PauseFor(60 * time.Millisecond); err != nil {
		t.Fatalf("PauseFor: %v", err)
	}
	if _, paused := service.PausedUntil(); !paused {
		t.Fatal("PausedUntil must report paused=true")
	}
	if service.Engine().Enabled() {
		t.Fatal("engine must be disabled while temporarily paused")
	}
	if !service.State().Enabled {
		t.Fatal("persisted state.Enabled must stay true during temporary pause")
	}
	if got := flushes.Load(); got != 1 {
		t.Fatalf("flushes after PauseFor = %d, want 1", got)
	}

	// 暂停期间即使发生全量引擎重建（如后台刷新完成），也不能提前把引擎打开。
	service.syncEngine()
	if service.Engine().Enabled() {
		t.Fatal("syncEngine must keep engine disabled while temporarily paused")
	}

	// 到期自动恢复：引擎重新启用、刷新系统缓存并触发 UI/托盘刷新回调。
	waitFor(t, func() bool {
		_, paused := service.PausedUntil()
		return !paused && service.Engine().Enabled() && flushes.Load() >= 2 && pauseExpired.Load() >= 1
	}, "temporary pause did not auto-resume and notify UI")

	// 手动提前 Resume 立即恢复。
	if err := service.PauseFor(10 * time.Minute); err != nil {
		t.Fatalf("PauseFor 10m: %v", err)
	}
	if service.Engine().Enabled() {
		t.Fatal("engine must be disabled after second PauseFor")
	}
	service.Resume()
	if _, paused := service.PausedUntil(); paused {
		t.Fatal("PausedUntil must report false after Resume")
	}
	if !service.Engine().Enabled() {
		t.Fatal("engine must be enabled immediately after Resume")
	}

	// 暂停期间关闭总开关应取消暂停并持久关闭。
	if err := service.PauseFor(10 * time.Minute); err != nil {
		t.Fatalf("PauseFor before disable: %v", err)
	}
	if err := service.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, paused := service.PausedUntil(); paused {
		t.Fatal("SetEnabled(false) must cancel temporary pause")
	}
	if service.State().Enabled || service.Engine().Enabled() {
		t.Fatal("both state and engine must be off after SetEnabled(false)")
	}
}

func TestServiceAddWhitelistBatchParsesMultipleAndReportsInvalid(t *testing.T) {
	service := newService(t)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	flushes := 0
	service.SetOnEffectiveChange(func() { flushes++ })

	// 混合分隔符（换行、逗号、空格）+ 重复 + 非法条目：合法的批量一次落盘，非法的逐条报告。
	result, err := service.AddWhitelistBatch("Alpha.Example.COM., beta.example.com\ngamma.example.com, alpha.example.com\n*.bad.example.com")
	if err != nil {
		t.Fatalf("partial batch save error: %v", err)
	}
	if len(result.Added) != 3 {
		t.Fatalf("Added = %v, want 3 entries", result.Added)
	}
	if len(result.Skipped) != 1 || result.Skipped[0] != "alpha.example.com" {
		t.Fatalf("Skipped = %v, want [alpha.example.com]", result.Skipped)
	}
	if len(result.Invalid) != 1 || result.Invalid[0].Input != "*.bad.example.com" {
		t.Fatalf("Invalid = %+v, want [*.bad.example.com]", result.Invalid)
	}
	if flushes != 1 {
		t.Fatalf("effective change callbacks = %d, want 1 atomic notification", flushes)
	}
	if got := len(service.State().Whitelist); got != 3 {
		t.Fatalf("whitelist len = %d, want 3", got)
	}
}

func TestServiceCustomBlockedDomainsPersistAndRespectWhitelist(t *testing.T) {
	dir := t.TempDir()
	service, err := New(dir)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	flushes := 0
	service.SetOnEffectiveChange(func() { flushes++ })

	res, err := service.AddCustomBlockBatch("custom-ad.example.com, tracker.local.test\n*.bad.com")
	if err != nil {
		t.Fatalf("AddCustomBlockBatch: %v", err)
	}
	if len(res.Added) != 2 || len(res.Invalid) != 1 {
		t.Fatalf("batch result = %+v", res)
	}
	if flushes != 1 {
		t.Fatalf("flushes = %d, want 1", flushes)
	}
	if got := service.Engine().Check("sub.custom-ad.example.com"); got != adblock.ActionZeroAddress {
		t.Fatalf("Check custom block = %v, want zero_address", got)
	}
	// 白名单仍然优先于自定义屏蔽域名。
	if err := service.AddWhitelist("safe.custom-ad.example.com"); err != nil {
		t.Fatalf("add whitelist: %v", err)
	}
	if got := service.Engine().Check("safe.custom-ad.example.com"); got != adblock.ActionNone {
		t.Fatalf("Check whitelisted custom block = %v, want ActionNone", got)
	}

	// 重启后自定义屏蔽域名依然生效，且 adblock.json 未包含非标准字段。
	service.Close()
	restarted, err := New(dir)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	defer restarted.Close()
	if got := restarted.CustomBlocks(); len(got) != 2 {
		t.Fatalf("restarted custom blocks = %v, want 2", got)
	}
	if got := restarted.Engine().Check("sub.custom-ad.example.com"); got != adblock.ActionZeroAddress {
		t.Fatalf("restarted Check = %v, want zero_address", got)
	}
	if err := restarted.RemoveCustomBlock("custom-ad.example.com"); err != nil {
		t.Fatalf("RemoveCustomBlock: %v", err)
	}
	if got := restarted.Engine().Check("sub.custom-ad.example.com"); got != adblock.ActionNone {
		t.Fatalf("Check after RemoveCustomBlock = %v, want ActionNone", got)
	}
}

// —— CNAME 伪装独立开关与持久化（#188）——

func TestServiceCNAMECloakingTogglePersistsAndNotifiesOnEffectiveChange(t *testing.T) {
	dir := t.TempDir()
	service, err := New(dir)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if !service.CNAMECloaking() || !service.Engine().CNAMECloaking() {
		t.Fatal("CNAMECloaking must default to true")
	}

	var flushes atomic.Int32
	service.SetOnEffectiveChange(func() { flushes.Add(1) })
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	flushes.Store(0)

	if err := service.SetCNAMECloaking(false); err != nil {
		t.Fatalf("SetCNAMECloaking(false): %v", err)
	}
	if service.CNAMECloaking() || service.Engine().CNAMECloaking() {
		t.Fatal("CNAMECloaking must be false after disabling")
	}
	if got := flushes.Load(); got != 1 {
		t.Fatalf("effective change callbacks = %d, want 1", got)
	}

	// 重启后保持关闭状态，且与自定义屏蔽域名共存。
	service.Close()
	restarted, err := New(dir)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	defer restarted.Close()
	if restarted.CNAMECloaking() || restarted.Engine().CNAMECloaking() {
		t.Fatal("restarted service must preserve CNAMECloaking=false")
	}
}

// —— 懒加载、异步冷启动与状态版本号（#189）——

func TestDisabledStartupSkipsCacheCompileUntilFirstEnable(t *testing.T) {
	dir := t.TempDir()
	store := adblock.NewStore(dir)
	sourceID := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(sourceID, []byte("0.0.0.0 ads.example.com")); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	seed := adblock.Default()
	seed.Enabled = false
	seed.Sources = []adblock.Source{{
		ID:       sourceID,
		Name:     "big",
		URL:      "https://example.com/hosts",
		Enabled:  true,
		Response: adblock.ResponseZeroAddress,
		Format:   adblock.FormatHosts,
	}}
	if err := store.Save(seed); err != nil {
		t.Fatalf("save seed: %v", err)
	}

	var compiles atomic.Int32
	service, err := New(dir, withCompiler(func(st *adblock.Store, state adblock.State) (adblock.Rules, []adblock.Issue) {
		compiles.Add(1)
		return adblock.CompileRules(st, state)
	}))
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	defer service.Close()

	// 关闭态冷启动不应读取缓存或编译规则。
	if got := compiles.Load(); got != 0 {
		t.Fatalf("compiles on disabled startup = %d, want 0", got)
	}
	if err := service.WaitReady(context.Background()); err != nil {
		t.Fatalf("WaitReady on disabled startup: %v", err)
	}

	// 首次开启时按需编译一次并立即生效。
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if got := compiles.Load(); got != 1 {
		t.Fatalf("compiles after first enable = %d, want 1", got)
	}
	if got := service.Engine().Check("ads.example.com"); got != adblock.ActionZeroAddress {
		t.Fatalf("Check after first enable = %v, want zero_address", got)
	}

	// 后续开关切换走增量路径，不再重读缓存。
	if err := service.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	if got := compiles.Load(); got != 1 {
		t.Fatalf("compiles after subsequent toggles = %d, want 1", got)
	}
}

func TestEnabledAsyncStartupDoesNotBlockNewAndWaitReadySynchronizes(t *testing.T) {
	dir := t.TempDir()
	store := adblock.NewStore(dir)
	sourceID := "22222222-2222-4222-8222-222222222222"
	if err := store.WriteCache(sourceID, []byte("0.0.0.0 tracker.example.com")); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	seed := adblock.Default()
	seed.Enabled = true
	seed.Sources = []adblock.Source{{
		ID:       sourceID,
		Name:     "big",
		URL:      "https://example.com/hosts",
		Enabled:  true,
		Response: adblock.ResponseZeroAddress,
		Format:   adblock.FormatHosts,
	}}
	if err := store.Save(seed); err != nil {
		t.Fatalf("save seed: %v", err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })

	service, err := New(dir, WithAsyncStartup(), withCompiler(func(st *adblock.Store, state adblock.State) (adblock.Rules, []adblock.Issue) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return adblock.CompileRules(st, state)
	}))
	if err != nil {
		t.Fatalf("new async: %v", err)
	}
	defer service.Close()

	// New 必须在后台编译完成之前立刻返回（不阻塞主窗口启动）。
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("async startup compile did not start")
	}

	// 未完成前 WaitReady 带超时的 ctx 应返回 DeadlineExceeded。
	shortCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := service.WaitReady(shortCtx); err == nil {
		t.Fatal("WaitReady returned nil before async compile finished")
	}

	// 放行后 WaitReady 立即返回且引擎已就绪（无 DNS 漏拦空窗）。
	releaseOnce.Do(func() { close(release) })
	if err := service.WaitReady(context.Background()); err != nil {
		t.Fatalf("WaitReady after release: %v", err)
	}
	if got := service.Engine().Check("tracker.example.com"); got != adblock.ActionZeroAddress {
		t.Fatalf("Check after WaitReady = %v, want zero_address", got)
	}
}

func TestServiceStateVersionAdvancesOnlyOnMutations(t *testing.T) {
	service := newService(t)
	v0 := service.StateVersion()
	_ = service.State()
	_ = service.Issues()
	_ = service.View()
	_ = service.Stats()
	if service.StateVersion() != v0 {
		t.Fatalf("read operations must not advance StateVersion: %d -> %d", v0, service.StateVersion())
	}

	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	v1 := service.StateVersion()
	if v1 <= v0 {
		t.Fatalf("SetEnabled did not advance StateVersion: %d -> %d", v0, v1)
	}
	if err := service.AddWhitelist("safe.example.com"); err != nil {
		t.Fatalf("add whitelist: %v", err)
	}
	v2 := service.StateVersion()
	if v2 <= v1 {
		t.Fatalf("AddWhitelist did not advance StateVersion: %d -> %d", v1, v2)
	}
	if _, err := service.AddCustomBlockBatch("bad.example.com"); err != nil {
		t.Fatalf("add custom block: %v", err)
	}
	v3 := service.StateVersion()
	if v3 <= v2 {
		t.Fatalf("AddCustomBlockBatch did not advance StateVersion: %d -> %d", v2, v3)
	}
}
