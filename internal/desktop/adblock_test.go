package desktop

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/igevin/mHost-go/internal/adblock"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/adblocksvc"
	"github.com/igevin/mHost-go/internal/app/alphaboot"
	"github.com/igevin/mHost-go/internal/app/dnssvc"
	"github.com/igevin/mHost-go/internal/storage"
)

// 广告屏蔽页面（#109 PR-B）。
//
// 这一层只做两件事：把服务的状态翻译成用户能懂的话，以及把用户的操作
// 交给服务。规则、缓存、抓取都在服务里，页面不碰。

// newAdBlockModel 用临时目录里的真实服务建一个页面模型。
func newAdBlockModel(t *testing.T, dnsRunning bool) (*AdBlockModel, *adblocksvc.Service) {
	t.Helper()
	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	model := NewAdBlockModel(service)
	model.DNSRunning = func() bool { return dnsRunning }
	// 测试里同步跑：异步只会让断言变得不确定。
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }
	model.Load()
	return model, service
}

func TestAdBlockModelStartsFromTheServiceState(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	if model.State.Enabled || len(model.State.Sources) != 0 {
		t.Fatalf("state = %+v", model.State)
	}
	if model.Rules.Enabled || model.Stats.HitsZeroAddress != 0 {
		t.Fatalf("rules = %+v stats = %+v", model.Rules, model.Stats)
	}
	if model.NewResponse != adblock.ResponseZeroAddress || model.NewFormat != adblock.FormatHosts {
		t.Fatalf("defaults = %q / %q", model.NewResponse, model.NewFormat)
	}
}

func TestAdBlockModelToggleAndAutoRefresh(t *testing.T) {
	model, service := newAdBlockModel(t, true)

	model.SetEnabled(true)
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if !model.State.Enabled || !model.Rules.Enabled || !service.State().Enabled {
		t.Fatalf("state = %+v rules = %+v", model.State, model.Rules)
	}

	model.SetAutoRefresh(false, 6)
	if model.State.AutoRefreshEnabled || model.State.RefreshIntervalHours != 6 {
		t.Fatalf("state = %+v", model.State)
	}
	// 超限的间隔要被拒绝，并且让用户看见原因。
	model.SetAutoRefresh(true, 100000)
	if model.Problem == nil {
		t.Fatal("an interval beyond the limit must be reported")
	}
	if model.State.AutoRefreshEnabled || model.State.RefreshIntervalHours != 6 {
		t.Fatalf("state = %+v, want it unchanged after a rejected change", model.State)
	}
}

func TestAdBlockModelAddsAndValidatesSources(t *testing.T) {
	model, service := newAdBlockModel(t, true)

	model.NewName = "  Easy List "
	model.NewURL = " https://example.com/hosts "
	model.NewResponse = adblock.ResponseNXDomain
	model.NewFormat = adblock.FormatDomains
	model.AddSource()

	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if len(model.State.Sources) != 1 {
		t.Fatalf("sources = %+v", model.State.Sources)
	}
	source := model.State.Sources[0]
	if source.Name != "Easy List" || source.URL != "https://example.com/hosts" {
		t.Fatalf("source = %+v", source)
	}
	if source.Response != adblock.ResponseNXDomain || source.Format != adblock.FormatDomains {
		t.Fatalf("source = %+v", source)
	}
	// 提交成功后表单清空：连点两次不会加出两个一样的来源。
	if model.NewName != "" || model.NewURL != "" {
		t.Fatalf("form = %q / %q, want it cleared", model.NewName, model.NewURL)
	}

	model.NewName = "broken"
	model.NewURL = "ftp://example.com/hosts"
	model.AddSource()
	if model.Problem == nil || !strings.Contains(strings.ToLower(model.Problem.Message), "url") {
		t.Fatalf("problem = %+v, want it to mention the url", model.Problem)
	}
	if len(service.State().Sources) != 1 {
		t.Fatalf("sources = %+v, want the rejected source not added", service.State().Sources)
	}
	// 失败时表单留着：用户改一个字符就能重试。
	if model.NewURL != "ftp://example.com/hosts" {
		t.Fatalf("form url = %q, want it kept", model.NewURL)
	}
}

func TestAdBlockModelTogglesAndRemovesSources(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.NewName = "list"
	model.NewURL = "https://example.com/hosts"
	model.AddSource()
	id := model.State.Sources[0].ID

	model.SetSourceEnabled(id, false)
	if model.State.Sources[0].Enabled {
		t.Fatalf("source = %+v, want disabled", model.State.Sources[0])
	}
	model.RemoveSource(id)
	if len(model.State.Sources) != 0 {
		t.Fatalf("sources = %+v", model.State.Sources)
	}
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}

	// 不存在的来源：报错而不是静默。
	model.RemoveSource("11111111-1111-4111-8111-111111111111")
	if model.Problem == nil {
		t.Fatal("removing an unknown source must be reported")
	}
}

func TestAdBlockModelWhitelist(t *testing.T) {
	model, _ := newAdBlockModel(t, true)

	model.WhitelistInput = "  Example.COM. "
	model.AddWhitelist()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if got := model.State.Whitelist; len(got) != 1 || got[0] != "example.com" {
		t.Fatalf("whitelist = %+v", got)
	}
	if model.WhitelistInput != "" {
		t.Fatalf("input = %q, want it cleared", model.WhitelistInput)
	}

	model.WhitelistInput = "*.example.com"
	model.AddWhitelist()
	if model.Problem == nil || !strings.Contains(model.Problem.Message, "wildcard") {
		t.Fatalf("problem = %+v, want the wildcard explained", model.Problem)
	}
	if len(model.State.Whitelist) != 1 {
		t.Fatalf("whitelist = %+v", model.State.Whitelist)
	}
	// 失败时输入留着：用户改一个字符就能重试。
	if model.WhitelistInput != "*.example.com" {
		t.Fatalf("input = %q, want it kept after a rejected entry", model.WhitelistInput)
	}

	model.RemoveWhitelist("EXAMPLE.com")
	if model.Problem != nil || len(model.State.Whitelist) != 0 {
		t.Fatalf("problem = %+v whitelist = %+v", model.Problem, model.State.Whitelist)
	}
}

func TestAdBlockModelRefreshReportsFailureAndKeepsTheOldRules(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.NewName = "list"
	// 端口 1 上没有人监听：抓取立刻失败。
	model.NewURL = "http://127.0.0.1:1/hosts"
	model.AddSource()
	id := model.State.Sources[0].ID

	model.RefreshSource(id)
	if model.Problem == nil {
		t.Fatal("a failed refresh must be reported")
	}
	if model.BusyLabel != "" {
		t.Fatalf("busy label = %q, want it cleared", model.BusyLabel)
	}
	source := model.State.Sources[0]
	if source.LastError == nil {
		t.Fatalf("source = %+v, want the failure recorded", source)
	}
	// 失败原因要进统一通知位（#92），不另起横幅。
	found := false
	for _, item := range model.Notifications() {
		if item.Scope == "Ad Blocking" && strings.Contains(item.Message, "list") {
			found = true
		}
	}
	if !found {
		t.Fatalf("notifications = %+v, want the source failure visible", model.Notifications())
	}
}

func TestAdBlockModelRefreshAllMarksProgressAndClearsIt(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.NewName = "list"
	model.NewURL = "http://127.0.0.1:1/hosts"
	model.AddSource()

	// 异步执行时，界面要能看出「正在刷新」而不是像卡死。
	//
	// 后台线程的更新通过 Dispatch 交回测试线程再执行 —— 生产里 Dispatch
	// 是 window.Update，测试里如果让它在 worker 线程内联执行，就会和这里
	// 读 BusyLabel 撞成数据竞争。
	updates := make(chan func(), 4)
	model.Async = func(fn func()) { go fn() }
	model.Dispatch = func(fn func()) { updates <- fn }

	model.RefreshAll()
	if model.BusyLabel == "" {
		t.Fatal("a refresh in progress must show progress")
	}

	select {
	case update := <-updates:
		update()
	case <-time.After(3 * time.Second):
		t.Fatal("the background refresh never reported back")
	}
	if model.BusyLabel != "" {
		t.Fatalf("busy label = %q, want it cleared", model.BusyLabel)
	}
}

func TestAdBlockModelUnavailableShowsTheReason(t *testing.T) {
	model := NewAdBlockModel(nil)
	model.UnavailableReason = "adblock.json: permission denied"
	model.Load()

	if model.Service != nil {
		t.Fatalf("service = %+v", model.Service)
	}
	// 不可用时不能静默：状态行与通知都要说得出原因。
	if !strings.Contains(model.StatusLine(), "unavailable") {
		t.Fatalf("status = %q", model.StatusLine())
	}
	if model.DependencyNotice() == "" {
		t.Fatal("the dependency notice must always be there")
	}
	items := model.Notifications()
	if len(items) == 0 || !strings.Contains(items[0].Detail, "permission denied") {
		t.Fatalf("notifications = %+v", items)
	}
}

// —— 纯函数：把状态翻译成用户能懂的话 ——

func TestAdBlockStatusLine(t *testing.T) {
	cases := []struct {
		name       string
		state      adblock.State
		view       adblock.View
		dnsRunning bool
		want       string
	}{
		{
			name:  "off",
			state: adblock.State{Enabled: false},
			want:  "Off",
		},
		{
			name:       "on but dns mode is off",
			state:      adblock.State{Enabled: true},
			view:       adblock.View{Enabled: true, ZeroAddress: 10},
			dnsRunning: false,
			want:       "On, but DNS mode is off, so nothing is being blocked",
		},
		{
			name:       "on without rules",
			state:      adblock.State{Enabled: true, Sources: []adblock.Source{{Enabled: true}, {Enabled: true}}},
			view:       adblock.View{Enabled: true},
			dnsRunning: true,
			want:       "On, but no rules are loaded",
		},
		{
			name:       "on",
			state:      adblock.State{Enabled: true, Sources: []adblock.Source{{Enabled: true}, {Enabled: true}}},
			view:       adblock.View{Enabled: true, ZeroAddress: 1200, NXDomain: 300},
			dnsRunning: true,
			want:       "On · 1,500 rules from 2 sources",
		},
		{
			// 暂停的来源一条都不拦：说「from 2 sources」会骗人。
			name:       "paused sources are not counted",
			state:      adblock.State{Enabled: true, Sources: []adblock.Source{{Enabled: true}, {Enabled: false}}},
			view:       adblock.View{Enabled: true, ZeroAddress: 1500},
			dnsRunning: true,
			want:       "On · 1,500 rules from 1 source",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := adBlockStatusLine(testCase.state, testCase.view, testCase.dnsRunning)
			if got != testCase.want {
				t.Fatalf("status = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestAdBlockDependencyNotice(t *testing.T) {
	// 依赖关系必须在界面上有一句明确的话（#109 验收标准）。
	if got := adBlockDependencyNotice(true); !strings.Contains(got, "DNS mode") {
		t.Fatalf("notice = %q", got)
	}
	if got := adBlockDependencyNotice(false); !strings.Contains(got, "DNS mode") || !strings.Contains(got, "Turn DNS mode on") {
		t.Fatalf("notice = %q, want it to say what to do", got)
	}
}

func TestAdBlockSourceLine(t *testing.T) {
	fetched := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	failure := "HTTP 500"
	cases := []struct {
		name   string
		source adblock.Source
		want   []string
	}{
		{
			name:   "never fetched",
			source: adblock.Source{Name: "Easy List", Enabled: true},
			want:   []string{"Easy List", "not fetched yet"},
		},
		{
			name:   "fetched",
			source: adblock.Source{Name: "Easy List", Enabled: true, RuleCount: 12345, LastFetchedAt: &fetched},
			want:   []string{"Easy List", "12,345 rules"},
		},
		{
			name:   "failed",
			source: adblock.Source{Name: "Easy List", Enabled: true, LastError: &failure},
			want:   []string{"Easy List", "HTTP 500"},
		},
		{
			name:   "disabled",
			source: adblock.Source{Name: "Easy List", Enabled: false},
			want:   []string{"Easy List", "Paused"},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := adBlockSourceLine(testCase.source)
			for _, want := range testCase.want {
				if !strings.Contains(got, want) {
					t.Fatalf("line = %q, want it to contain %q", got, want)
				}
			}
		})
	}
}

func TestAdBlockStatsLine(t *testing.T) {
	line := adBlockStatsLine(adblock.Stats{HitsZeroAddress: 1234, HitsNXDomain: 34, HitsWhitelist: 7, Misses: 89000})
	for _, want := range []string{"1,234", "34", "7", "89,000"} {
		if !strings.Contains(line, want) {
			t.Fatalf("line = %q, want it to contain %q", line, want)
		}
	}
}

// 界面不出现内部术语（#109 验收标准）：blocklist 源、快照、trie 之类。
func TestAdBlockTextHasNoInternalJargon(t *testing.T) {
	texts := []string{
		adBlockStatusLine(adblock.State{Enabled: true, Sources: []adblock.Source{{}}}, adblock.View{Enabled: true, ZeroAddress: 1}, true),
		adBlockDependencyNotice(false),
		adBlockSourceLine(adblock.Source{Name: "list", Enabled: true}),
		adBlockStatsLine(adblock.Stats{}),
		adBlockResponseLabel(adblock.ResponseZeroAddress),
		adBlockResponseLabel(adblock.ResponseNXDomain),
		adBlockFormatLabel(adblock.FormatHosts),
		adBlockFormatLabel(adblock.FormatDomains),
	}
	banned := []string{"blocklist", "snapshot", "trie", "rule set", "ruleset", "adblock.json", "engine", "cache"}
	for _, text := range texts {
		lower := strings.ToLower(text)
		for _, word := range banned {
			if strings.Contains(lower, word) {
				t.Fatalf("text %q leaks the internal term %q", text, word)
			}
		}
	}
}

func TestAdBlockNotificationsCarrySeverityAndScope(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.NewName = "list"
	model.NewURL = "https://example.com/hosts"
	model.AddSource()

	items := model.Notifications()
	if len(items) == 0 {
		t.Fatal("a source that was never fetched must raise a notification")
	}
	for _, item := range items {
		if item.Scope != "Ad Blocking" {
			t.Fatalf("notification = %+v, want the page scope", item)
		}
		if item.Severity != SeverityWarning && item.Severity != SeverityError {
			t.Fatalf("notification = %+v, want a warning or an error", item)
		}
	}
}

func TestAdBlockModelProblemBecomesANotification(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.Problem = &app.UIError{Message: "Ad blocking is unavailable", Detail: "adblock.json: permission denied"}

	items := model.Notifications()
	if len(items) == 0 || items[0].Message != "Ad blocking is unavailable" {
		t.Fatalf("notifications = %+v", items)
	}
	if items[0].Severity != SeverityError {
		t.Fatalf("notification = %+v, want an error", items[0])
	}
}

func TestAdBlockModelKeepsWorkingWithoutADNSRuntime(t *testing.T) {
	// DNS 模式在这个构建里不可用：广告屏蔽页面照样能管来源与白名单，
	// 只是要说清楚「不会生效」。
	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	model := NewAdBlockModel(service)
	model.DNSRunning = nil
	model.Load()
	model.SetEnabled(true)
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if !strings.Contains(model.StatusLine(), "DNS mode is off") {
		t.Fatalf("status = %q", model.StatusLine())
	}
	if !strings.Contains(model.DependencyNotice(), "Turn DNS mode on") {
		t.Fatalf("notice = %q", model.DependencyNotice())
	}
}

var _ = context.Background // 保留 context 依赖（刷新操作用）

// TestAdBlockIntervalInputIsADraft 间隔输入框是草稿：渲染每帧都会调
// Load()，不能拿状态去覆盖用户正在输入的内容（AI Review：否则输入的 "6"
// 下一帧就被旧值冲掉，Apply 永远读到旧值）。
func TestAdBlockIntervalInputIsADraft(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	if model.IntervalInput != "24" {
		t.Fatalf("input = %q, want it initialized from the state", model.IntervalInput)
	}

	model.IntervalInput = "6"
	model.Load()
	model.Load()
	if model.IntervalInput != "6" {
		t.Fatalf("input = %q, want the draft kept across frames", model.IntervalInput)
	}

	model.CommitInterval()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if model.State.RefreshIntervalHours != 6 {
		t.Fatalf("state = %+v, want 6 hours", model.State)
	}
}

func TestAdBlockCommitIntervalRejectsNonNumbers(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.IntervalInput = "every day"
	model.CommitInterval()
	if model.Problem == nil || !strings.Contains(model.Problem.Message, "not a number") {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if model.State.RefreshIntervalHours != 24 {
		t.Fatalf("state = %+v, want it unchanged", model.State)
	}
}

// TestAdBlockZeroIntervalTurnsAutomaticRefreshOff 间隔 0 就是不自动刷新：
// 这时复选框不能还勾着，否则用户以为它在自动跑（AI Review）。
func TestAdBlockZeroIntervalTurnsAutomaticRefreshOff(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	if !model.autoRefreshOn() {
		t.Fatalf("state = %+v, want automatic refresh on by default", model.State)
	}

	model.IntervalInput = "0"
	model.CommitInterval()
	if model.State.AutoRefreshEnabled || model.State.RefreshIntervalHours != 0 {
		t.Fatalf("state = %+v, want automatic refresh off", model.State)
	}
	if model.autoRefreshOn() {
		t.Fatal("the checkbox must not stay ticked with an interval of 0")
	}

	// 间隔是 0 的时候打开开关：恢复成 24 小时，否则勾了也没用。
	model.SetAutoRefreshEnabled(true)
	if !model.State.AutoRefreshEnabled || model.State.RefreshIntervalHours != defaultAutoRefreshHours {
		t.Fatalf("state = %+v, want it back to %d hours", model.State, defaultAutoRefreshHours)
	}
	// 输入框要跟着实际生效的值走：不能还显示 0。
	if model.IntervalInput != "24" {
		t.Fatalf("input = %q, want it to show the interval in effect", model.IntervalInput)
	}
}

// TestAdBlockApplyDoesNotTurnAutomaticRefreshBackOn Apply 只改间隔，不能把
// 用户关掉的自动刷新悄悄打开（AI Review）。
func TestAdBlockApplyDoesNotTurnAutomaticRefreshBackOn(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.SetAutoRefreshEnabled(false)
	if model.State.AutoRefreshEnabled {
		t.Fatalf("state = %+v, want automatic refresh off", model.State)
	}

	model.IntervalInput = "12"
	model.CommitInterval()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if model.State.AutoRefreshEnabled {
		t.Fatalf("state = %+v, want the switch to stay off", model.State)
	}
	if model.State.RefreshIntervalHours != 12 {
		t.Fatalf("state = %+v, want the interval applied", model.State)
	}
	// 界面上要说清楚：间隔改了，但自动刷新还关着。
	if !strings.Contains(model.Info, "off") {
		t.Fatalf("info = %q, want it to say automatic refresh is still off", model.Info)
	}
}

// TestAdBlockModelCloseStopsPendingRefreshes 页面关闭后：不再发起刷新，
// 后台结果也不再写回模型（窗口已经销毁了）。不做这两件事的话，用户在
// 刷新途中退出，后台 goroutine 会继续抓取（最长 30 秒）再 dispatch 回销毁
// 的窗口（AI Review）。
func TestAdBlockModelCloseStopsPendingRefreshes(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.NewName = "list"
	model.NewURL = "http://127.0.0.1:1/hosts"
	model.AddSource()
	id := model.State.Sources[0].ID

	updates := make(chan func(), 4)
	model.Async = func(fn func()) { go fn() }
	model.Dispatch = func(fn func()) { updates <- fn }
	model.RefreshAll()
	model.Close()

	// 关闭之后不再接受新的刷新：进度说明不该再冒出来。
	model.BusyLabel = ""
	model.RefreshSource(id)
	model.RefreshAll()
	if model.BusyLabel != "" {
		t.Fatalf("busy label = %q, want no new refresh after Close", model.BusyLabel)
	}

	select {
	case <-updates:
		t.Fatal("a closed page must not hand results back to the window")
	case <-time.After(time.Second):
	}
	if model.Problem != nil {
		t.Fatalf("problem = %+v, want nothing applied after Close", model.Problem)
	}
	if model.State.Sources[0].LastError != nil {
		t.Fatalf("source = %+v, want no result applied after Close", model.State.Sources[0])
	}
}

// TestAdBlockSuccessClearsTheStaleInfo 成功之后不能留着上一次的提示：
// 「自动刷新还关着」那句话会在用户随后打开开关之后继续留在通知位里，
// 说着与事实相反的话（AI Review）。
func TestAdBlockSuccessClearsTheStaleInfo(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.SetAutoRefreshEnabled(false)
	model.IntervalInput = "12"
	model.CommitInterval()
	if !strings.Contains(model.Info, "off") {
		t.Fatalf("info = %q, want the hint about automatic refresh being off", model.Info)
	}

	model.SetAutoRefreshEnabled(true)
	if model.Info != "" {
		t.Fatalf("info = %q, want it cleared once automatic refresh is on", model.Info)
	}
}

// TestAdBlockToggleKeepsAnUnappliedIntervalDraft 勾选/取消自动刷新不能冲掉
// 用户还没点 Apply 的间隔草稿（AI Review）。
func TestAdBlockToggleKeepsAnUnappliedIntervalDraft(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.IntervalInput = "6"
	model.SetAutoRefreshEnabled(false)
	if model.IntervalInput != "6" {
		t.Fatalf("input = %q, want the draft kept", model.IntervalInput)
	}
	if model.State.RefreshIntervalHours != 24 {
		t.Fatalf("state = %+v, want the draft not applied", model.State)
	}
}

// —— 壳层接线：DNS 的二级入口 ——

func TestAdBlockingIsASecondaryEntryOfDNSMode(t *testing.T) {
	entries := modeSecondaryEntries(navDNS)
	if len(entries) != 1 || entries[0].index != navAdBlock || entries[0].label != "Ad Blocking" {
		t.Fatalf("entries = %+v, want the Ad Blocking entry", entries)
	}
	// 顶级导航仍然只有 Hosts / DNS 两种模式。
	if got := modeSecondaryEntries(navHosts); len(got) != 2 {
		t.Fatalf("hosts entries = %+v", got)
	}
}

func TestAdBlockingBelongsToDNSMode(t *testing.T) {
	model := &AlphaModel{SelectedNav: navAdBlock}
	if model.selectedMode() != navDNS {
		t.Fatalf("selected mode = %d, want DNS", model.selectedMode())
	}
}

func TestShellNotificationsIncludeAdBlockingOnlyOnItsPage(t *testing.T) {
	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	adBlock := NewAdBlockModel(service)
	adBlock.Load()
	// 造一条问题：来源从没抓过。
	adBlock.NewName = "list"
	adBlock.NewURL = "https://example.com/hosts"
	adBlock.AddSource()

	model := &AlphaModel{AdBlock: adBlock, Boot: &alphaboot.Result{}}
	model.SelectedNav = navDNS
	if items := model.shellNotifications(); len(items) != 0 {
		t.Fatalf("notifications on the DNS page = %+v, want none", items)
	}
	model.SelectedNav = navAdBlock
	items := model.shellNotifications()
	if len(items) == 0 {
		t.Fatal("the Ad Blocking page must raise its own notifications")
	}
	for _, item := range items {
		if item.Scope != "Ad Blocking" {
			t.Fatalf("notification = %+v, want the page scope", item)
		}
	}
}

// TestShellWiresAdBlockThreads 回到界面线程的通道必须和壳层一致：否则
// 刷新跑完后会在后台线程直接写模型，界面线程同时在读 —— 真实的数据竞争
// （AI Review）。
//
// Async 不单独断言：页面自带的默认实现（go fn()）与壳层的默认实现等价，
// 真正不能省的是 Dispatch —— 后台任务写模型之前必须回到界面线程。
func TestShellWiresAdBlockThreads(t *testing.T) {
	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	hostsService, _ := newRealHostsService(t)
	model := NewAlphaModel(&alphaboot.Result{Service: hostsService, AdBlock: service}, nil)

	if model.AdBlock.Dispatch == nil {
		t.Fatal("the ad block page must have a dispatch channel")
	}
	dispatched := 0
	model.SetDispatch(func(fn func()) { dispatched++; fn() })
	model.AdBlock.Dispatch(func() {})
	if dispatched != 1 {
		t.Fatalf("dispatched = %d, want SetDispatch to reach the ad block page", dispatched)
	}
}

func TestNewAlphaModelWiresAdBlockAndItsReason(t *testing.T) {
	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	hostsService, _ := newRealHostsService(t)
	model := NewAlphaModel(&alphaboot.Result{Service: hostsService, AdBlock: service}, nil)
	if model.AdBlock == nil || model.AdBlock.Service != service {
		t.Fatalf("ad block = %+v", model.AdBlock)
	}

	// 服务不可用时，壳层要把原因交给页面，而不是把入口藏起来。
	unavailable := NewAlphaModel(&alphaboot.Result{
		Service: hostsService,
		Issues: []app.StorageIssue{{
			Code: "adblock_unavailable", Severity: app.SeverityWarning,
			Message: "Ad blocking is unavailable", Detail: "adblock.json: permission denied",
		}},
	}, nil)
	if unavailable.AdBlock == nil || unavailable.AdBlock.Service != nil {
		t.Fatalf("ad block = %+v", unavailable.AdBlock)
	}
	if !strings.Contains(unavailable.AdBlock.UnavailableReason, "permission denied") {
		t.Fatalf("reason = %q", unavailable.AdBlock.UnavailableReason)
	}
	if entries := modeSecondaryEntries(navDNS); len(entries) != 1 {
		t.Fatalf("the entry must stay visible when ad blocking is unavailable: %+v", entries)
	}
}

// —— 入口可发现性（#134）——

func TestAdBlockLightState(t *testing.T) {
	cases := []struct {
		name       string
		service    bool
		enabled    bool
		rules      int
		dnsRunning bool
		want       lightState
	}{
		{name: "unavailable", service: false, want: lightMuted},
		{name: "off", service: true, enabled: false, want: lightMuted},
		{name: "on but DNS mode is off", service: true, enabled: true, rules: 10, want: lightWarning},
		{name: "on without rules", service: true, enabled: true, rules: 0, dnsRunning: true, want: lightWarning},
		{name: "blocking", service: true, enabled: true, rules: 10, dnsRunning: true, want: lightHealthy},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			model := NewAdBlockModel(nil)
			if testCase.service {
				service, err := adblocksvc.New(t.TempDir())
				if err != nil {
					t.Fatalf("new service: %v", err)
				}
				t.Cleanup(service.Close)
				model = NewAdBlockModel(service)
				model.DNSRunning = func() bool { return testCase.dnsRunning }
				if testCase.enabled {
					model.SetEnabled(true)
				}
				model.Rules = adblock.View{Enabled: testCase.enabled, ZeroAddress: testCase.rules}
			}
			if got := model.lightState(); got != testCase.want {
				t.Fatalf("light = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestAdBlockingSecondaryEntryHasAStatusLight(t *testing.T) {
	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	model := &AlphaModel{AdBlock: NewAdBlockModel(service), Boot: &alphaboot.Result{}}

	light, ok := model.secondaryEntryLight(navAdBlock)
	if !ok {
		t.Fatal("the Ad Blocking entry must carry a status light")
	}
	if light != model.AdBlock.lightState() {
		t.Fatalf("light = %v, want it to follow the page state", light)
	}
	if _, ok := model.secondaryEntryLight(navHistory); ok {
		t.Fatal("History must not get a light")
	}
}

// TestDNSModelOffersTheAdBlockingEntry DNS 页上要有广告屏蔽的状态与入口：
// 藏在二级导航的小字按钮里，用户找不到（真机反馈 #134）。
func TestDNSModelOffersTheAdBlockingEntry(t *testing.T) {
	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	hostsService, _ := newRealHostsService(t)
	dnsService := dnssvc.New(t.TempDir(), storage.NewOSVolume())
	model := NewAlphaModel(&alphaboot.Result{
		Service: hostsService,
		DNS:     dnsService,
		AdBlock: service,
	}, nil)

	if model.DNS == nil {
		t.Fatal("the DNS page is missing")
	}
	if model.DNS.AdBlock == nil || model.DNS.AdBlock != model.AdBlock {
		t.Fatalf("the DNS page must know the ad blocking page: %+v", model.DNS.AdBlock)
	}
	if model.DNS.OnOpenAdBlocking == nil {
		t.Fatal("the DNS page must be able to open Ad Blocking")
	}
	model.SelectedNav = navDNS
	model.DNS.OnOpenAdBlocking()
	if model.SelectedNav != navAdBlock {
		t.Fatalf("selected nav = %d, want the Ad Blocking page", model.SelectedNav)
	}
}
