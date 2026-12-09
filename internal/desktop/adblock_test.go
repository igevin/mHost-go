package desktop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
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
	// 既有单测普遍填入 https://example.com/hosts 等占位地址，关闭添加后自动
	// 联网抓取以保持离线确定性；默认自动刷新路径由专门的本地 httptest 测试覆盖。
	model.AutoRefreshOnAdd = false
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
	// DNS 模式没开（这里是 nil）时，依赖说明必须在；开着时不该重复出现。
	if model.DependencyNotice() == "" {
		t.Fatal("the dependency notice must be there while DNS mode is off")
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
			// 依赖 DNS 模式这件事全页只说一次（依赖说明那一行）：状态行
			// 只说「没在拦」，不再重复解释原因（#147）。
			name:       "on but dns mode is off",
			state:      adblock.State{Enabled: true},
			view:       adblock.View{Enabled: true, ZeroAddress: 10},
			dnsRunning: false,
			want:       "On, but nothing is being blocked",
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

// TestAdBlockDependencyNotice 依赖关系必须在界面上有一句明确的话（#109
// 验收标准），但只在 DNS 模式没开时说：开着时常驻这句是纯噪音（#147）。
func TestAdBlockDependencyNotice(t *testing.T) {
	if got := adBlockDependencyNotice(true); got != "" {
		t.Fatalf("notice = %q, want nothing while DNS mode is on", got)
	}
	got := adBlockDependencyNotice(false)
	if !strings.Contains(got, "DNS mode") || !strings.Contains(got, "Turn DNS mode on") {
		t.Fatalf("notice = %q, want it to say what to do", got)
	}
}

func TestAdBlockSourceLine(t *testing.T) {
	fetched := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	failure := "HTTP 500"
	note := adblock.WarningMessage("1 rules are written in the other format and were not read")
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
			// 解析提醒不是失败：规则已经生效，不能说成「刷新失败」让用户
			// 反复重试；提醒也不能把规则数与更新时间挤掉（#147 review）。
			name: "note",
			source: adblock.Source{
				Name: "Easy List", Enabled: true, LastError: &note,
				RuleCount: 12345, LastFetchedAt: &fetched,
			},
			want: []string{"Easy List", "Note:", "12,345 rules", "updated"},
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
			if testCase.name == "note" && strings.Contains(got, "Last refresh failed") {
				t.Fatalf("line = %q, want a note not reported as a failure", got)
			}
		})
	}
}

// TestAdBlockStatsHeadline 统计卡的主数字是「拦了多少次」：两种应答方式
// 的命中都算拦截，界面上不再出现 NXDOMAIN 这个概念（#147）。
func TestAdBlockStatsHeadline(t *testing.T) {
	stats := adblock.Stats{HitsZeroAddress: 1234, HitsNXDomain: 34, HitsWhitelist: 7, Misses: 89000}
	headline := adBlockStatsHeadline(stats)
	if !strings.Contains(headline, "1,268") {
		t.Fatalf("headline = %q, want every blocked lookup counted", headline)
	}
	if got := adBlockStatsHeadline(adblock.Stats{HitsNXDomain: 1}); !strings.Contains(got, "1 time") || strings.Contains(got, "1 times") {
		t.Fatalf("headline = %q, want the singular form", got)
	}
	detail := adBlockStatsDetail(stats)
	for _, want := range []string{"7", "89,000"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail = %q, want it to contain %q", detail, want)
		}
	}
	for _, text := range []string{headline, detail} {
		for _, banned := range []string{"no such domain", "nxdomain", "NXDOMAIN"} {
			if strings.Contains(strings.ToLower(text), strings.ToLower(banned)) {
				t.Fatalf("text %q leaks the response type %q", text, banned)
			}
		}
	}
}

// TestAdBlockSourceDetailShowsOnlyWhatIsNotTheDefault 默认的应答方式不该
// 印在每一个来源下面：只有与默认不同的那部分才值得说（#147）。
func TestAdBlockSourceDetailShowsOnlyWhatIsNotTheDefault(t *testing.T) {
	if got := adBlockSourceDetail(adblock.Source{
		Response: adblock.ResponseZeroAddress,
		Format:   adblock.FormatHosts,
	}); got != "" {
		t.Fatalf("detail = %q, want nothing for the defaults", got)
	}
	// 列表格式不再是用户要关心的概念：不管来源声明的是什么格式，都不说。
	for _, format := range []adblock.Format{adblock.FormatHosts, adblock.FormatDomains} {
		got := adBlockSourceDetail(adblock.Source{
			Response: adblock.ResponseZeroAddress,
			Format:   format,
		})
		if got != "" {
			t.Fatalf("detail = %q for format %q, want the format left out", got, format)
		}
	}
	// 隐藏菜单之后，用户仍然要能看出哪些来源不是默认应答方式。
	got := adBlockSourceDetail(adblock.Source{
		Response: adblock.ResponseNXDomain,
		Format:   adblock.FormatHosts,
	})
	if !strings.Contains(got, adBlockResponseLabel(adblock.ResponseNXDomain)) {
		t.Fatalf("detail = %q, want the non-default response visible", got)
	}
}

// 界面不出现内部术语（#109 验收标准）：blocklist 源、快照、trie 之类。
func TestAdBlockTextHasNoInternalJargon(t *testing.T) {
	texts := []string{
		adBlockStatusLine(adblock.State{Enabled: true, Sources: []adblock.Source{{}}}, adblock.View{Enabled: true, ZeroAddress: 1}, true),
		adBlockDependencyNotice(false),
		adBlockSourceLine(adblock.Source{Name: "list", Enabled: true}),
		adBlockSourceDetail(adblock.Source{Response: adblock.ResponseNXDomain, Format: adblock.FormatHosts}),
		adBlockStatsHeadline(adblock.Stats{}),
		adBlockStatsDetail(adblock.Stats{}),
		adBlockResponseLabel(adblock.ResponseZeroAddress),
		adBlockResponseLabel(adblock.ResponseNXDomain),
		adBlockDecisionLine(adblock.Decision{Enabled: true, Action: adblock.ActionZeroAddress, Reason: adblock.ReasonZeroAddress, MatchedRule: "ads.example.com"}, "", false, true),
		adBlockDecisionLine(adblock.Decision{Enabled: true, Action: adblock.ActionNXDomain, Reason: adblock.ReasonNXDomain, MatchedRule: "ads.example.com"}, "", false, false),
		adBlockDecisionLine(adblock.Decision{Enabled: true, Action: adblock.ActionNone, Reason: adblock.ReasonWhitelist, MatchedRule: "example.com"}, "", false, true),
		adBlockDecisionLine(adblock.Decision{Enabled: true, Action: adblock.ActionNone, Reason: adblock.ReasonNoMatch}, "127.0.0.1", true, true),
		adBlockActivitySummary(adblock.ActivityEvent{Time: time.Now(), Domain: "pixel.ads.example.com", QueryType: "HTTPS", Action: adblock.ActionZeroAddress, Reason: adblock.ReasonZeroAddress, MatchedRule: "ads.example.com"}),
		adBlockActivitySummary(adblock.ActivityEvent{Time: time.Now(), Domain: "safe.example.com", QueryType: "A", Action: adblock.ActionNone, Reason: adblock.ReasonWhitelist, MatchedRule: "example.com"}),
		adBlockActivitySummary(adblock.ActivityEvent{Time: time.Now(), Domain: "metrics.example.com", QueryType: "A", Action: adblock.ActionZeroAddress, Reason: adblock.ReasonZeroAddress, MatchedRule: "adtech.net", CNAMETarget: "tracker.adtech.net"}),
		adBlockPausedStatusLine(10 * time.Minute),
		adBlockPausedStatusLine(30 * time.Second),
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
	if !strings.Contains(model.StatusLine(), "nothing is being blocked") {
		t.Fatalf("status = %q", model.StatusLine())
	}
	// 依赖 DNS 模式这件事只由依赖说明说：状态行不再重复（#147）。
	if strings.Contains(model.StatusLine(), "DNS mode") {
		t.Fatalf("status = %q, want the DNS dependency explained once, in the notice", model.StatusLine())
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

// TestAdBlockZeroIntervalIsRejected 界面上不再有「0 = 关掉自动刷新」这个
// 特例：开关是复选框的事，间隔只能是 1 小时以上的数（#147）。
func TestAdBlockZeroIntervalIsRejected(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	if !model.autoRefreshOn() {
		t.Fatalf("state = %+v, want automatic refresh on by default", model.State)
	}

	model.IntervalInput = "0"
	model.CommitInterval()
	if model.Problem == nil || !strings.Contains(model.Problem.Message, "at least 1 hour") {
		t.Fatalf("problem = %+v, want the interval floor explained", model.Problem)
	}
	if !model.State.AutoRefreshEnabled || model.State.RefreshIntervalHours != 24 {
		t.Fatalf("state = %+v, want it unchanged after a rejected interval", model.State)
	}

	// 负数同样拒绝。
	model.IntervalInput = "-3"
	model.CommitInterval()
	if model.Problem == nil || model.State.RefreshIntervalHours != 24 {
		t.Fatalf("problem = %+v state = %+v", model.Problem, model.State)
	}
}

// TestAdBlockCommitIntervalKeepsTheSwitchOff 提交间隔不会把用户关掉的自
// 动刷新悄悄打开：开关只由复选框决定（输入框在关着时是禁用的）。
func TestAdBlockCommitIntervalKeepsTheSwitchOff(t *testing.T) {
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
}

// TestAdBlockLegacyZeroIntervalStillTurnsOn 磁盘上可能留着旧版本写下的
// 「间隔 0 + 开关开着」：勾上复选框要恢复成一个真的间隔，否则勾了也不刷新。
func TestAdBlockLegacyZeroIntervalStillTurnsOn(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.SetAutoRefresh(true, 0)
	if model.autoRefreshOn() {
		t.Fatalf("state = %+v, want the checkbox unticked for a 0 interval", model.State)
	}

	model.SetAutoRefreshEnabled(true)
	if !model.State.AutoRefreshEnabled || model.State.RefreshIntervalHours != defaultAutoRefreshHours {
		t.Fatalf("state = %+v, want it back to %d hours", model.State, defaultAutoRefreshHours)
	}
	if model.IntervalInput != "24" {
		t.Fatalf("input = %q, want it to show the interval in effect", model.IntervalInput)
	}
}

// TestAdBlockAddSourceDialogClosesOnSuccess 添加来源收进对话框：成功后
// 对话框自己关掉，失败时留着让用户改（#147）。
func TestAdBlockAddSourceDialogClosesOnSuccess(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	if model.AddSourceOpen {
		t.Fatal("the add dialog must start closed")
	}

	model.OpenAddSource()
	if !model.AddSourceOpen {
		t.Fatal("the add dialog must open")
	}

	model.NewName = "broken"
	model.NewURL = "ftp://example.com/hosts"
	model.AddSource()
	if model.Problem == nil {
		t.Fatalf("problem = %+v, want the bad url reported", model.Problem)
	}
	if !model.AddSourceOpen {
		t.Fatal("the dialog must stay open after a rejected source")
	}

	model.NewName = "list"
	model.NewURL = "https://example.com/hosts"
	model.AddSource()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if model.AddSourceOpen {
		t.Fatal("the dialog must close once the source is added")
	}

	model.OpenAddSource()
	model.CancelAddSource()
	if model.AddSourceOpen {
		t.Fatal("cancel must close the dialog")
	}
}

// TestAdBlockAutoRefreshHint 去掉 Apply 之后，间隔只靠 Enter 提交：输入框
// 下面要说清楚「现在生效的是什么」，草稿与生效值不同时要提醒按回车
// （AI Review：不然改了数字不按回车，值永远不生效而界面毫无反馈）。
func TestAdBlockAutoRefreshHint(t *testing.T) {
	state := adblock.State{AutoRefreshEnabled: true, RefreshIntervalHours: 24}
	if got := adBlockAutoRefreshHint(state, "24"); !strings.Contains(got, "every 24 hours") {
		t.Fatalf("hint = %q, want the interval in effect", got)
	}
	draft := adBlockAutoRefreshHint(state, "6")
	if !strings.Contains(draft, "Enter") || !strings.Contains(draft, "6") || !strings.Contains(draft, "24") {
		t.Fatalf("hint = %q, want it to say the draft is not in effect yet", draft)
	}
	// 非数字草稿提交时也必定被拒：同样不能先邀请用户去按回车。
	got := adBlockAutoRefreshHint(state, "every day")
	if strings.Contains(got, "Enter") {
		t.Fatalf("hint = %q, want no invitation to submit a rejected interval", got)
	}
	if !strings.Contains(got, "not a number of hours") {
		t.Fatalf("hint = %q, want the reason explained", got)
	}
	// 0 与负数提交时必定被拒：提示行不能先邀请用户去按回车。
	for _, draft := range []string{"0", "-3"} {
		got := adBlockAutoRefreshHint(state, draft)
		if strings.Contains(got, "Enter") {
			t.Fatalf("hint = %q for draft %q, want no invitation to submit a rejected interval", got, draft)
		}
		if !strings.Contains(got, "at least 1 hour") {
			t.Fatalf("hint = %q for draft %q, want the reason explained", got, draft)
		}
	}
	if got := adBlockAutoRefreshHint(adblock.State{}, "24"); !strings.Contains(got, "off") {
		t.Fatalf("hint = %q, want it to say automatic refresh is off", got)
	}
}

// TestAdBlockAddSourceDialogKeepsTheFailureInline 全局通知位在弹层之外：
// 对话框里要自己把失败原因摆出来，并且空表单不能提交（AI Review）。
func TestAdBlockAddSourceDialogKeepsTheFailureInline(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.OpenAddSource()
	if model.addSourceProblem != "" {
		t.Fatalf("problem = %q, want a clean dialog", model.addSourceProblem)
	}
	if model.canAddSource() {
		t.Fatal("an empty form must not be addable")
	}

	model.NewName = "broken"
	model.NewURL = "ftp://example.com/hosts"
	model.AddSource()
	if model.addSourceProblem == "" || !strings.Contains(strings.ToLower(model.addSourceProblem), "url") {
		t.Fatalf("problem = %q, want the reason shown inside the dialog", model.addSourceProblem)
	}
	if !model.AddSourceOpen {
		t.Fatal("the dialog must stay open after a rejected source")
	}

	model.NewName = "list"
	model.NewURL = "https://example.com/hosts"
	model.AddSource()
	if model.addSourceProblem != "" {
		t.Fatalf("problem = %q, want it cleared after a successful add", model.addSourceProblem)
	}

	// 重新打开对话框时，上一次的失败原因不能留在里面。
	model.NewName = "broken"
	model.NewURL = "ftp://example.com/hosts"
	model.OpenAddSource()
	model.AddSource()
	if model.addSourceProblem == "" {
		t.Fatal("want the rejection recorded")
	}
	model.OpenAddSource()
	if model.addSourceProblem != "" {
		t.Fatalf("problem = %q, want a clean dialog when it is reopened", model.addSourceProblem)
	}
}

// TestAdBlockPageOffersTheDNSJump 闭环：DNS 页能跳到广告屏蔽，广告屏蔽页
// 在 DNS 没开时也要能一键跳回 DNS 页（#147）。
func TestAdBlockPageOffersTheDNSJump(t *testing.T) {
	model, _ := newAdBlockModel(t, false)
	// 壳层没接上时不能崩，也不能摆一个点不动的按钮。
	if model.canOpenDNSMode() {
		t.Fatal("without a shell hook there must be no jump button")
	}
	model.OpenDNSMode()

	opened := 0
	model.OnOpenDNS = func() { opened++ }
	if !model.canOpenDNSMode() {
		t.Fatal("the jump must be offered while DNS mode is off")
	}
	model.OpenDNSMode()
	if opened != 1 {
		t.Fatalf("opened = %d, want the jump to reach the shell", opened)
	}
}

// TestAdBlockPageDoesNotOfferTheDNSJumpWhileDNSIsOn DNS 模式开着时没有
// 什么可跳的：按钮只在依赖说明出现时出现（#147）。
func TestAdBlockPageDoesNotOfferTheDNSJumpWhileDNSIsOn(t *testing.T) {
	model, _ := newAdBlockModel(t, true)
	model.OnOpenDNS = func() {}
	if model.canOpenDNSMode() {
		t.Fatal("there is nothing to jump to while DNS mode is on")
	}
}

// TestShellWiresTheAdBlockDNSJump 壳层要把跳转接到导航上：页面自己不知道
// 导航怎么切（#147）。
func TestShellWiresTheAdBlockDNSJump(t *testing.T) {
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
	if model.AdBlock.OnOpenDNS == nil {
		t.Fatal("the shell must wire the DNS jump")
	}
	model.SelectedNav = navAdBlock
	model.AdBlock.OnOpenDNS()
	if model.SelectedNav != navDNS {
		t.Fatalf("selected nav = %d, want the DNS page", model.SelectedNav)
	}
}

// TestShellDoesNotOfferTheDNSJumpWithoutDNSMode DNS 模式在这个构建里不可用
// 时没有 DNS 页可跳：跳过去只会看到「Coming soon」占位页，既开不了也回不
// 来，所以壳层不能接这个跳转（#147 review）。
func TestShellDoesNotOfferTheDNSJumpWithoutDNSMode(t *testing.T) {
	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)
	hostsService, _ := newRealHostsService(t)
	model := NewAlphaModel(&alphaboot.Result{Service: hostsService, AdBlock: service}, nil)
	if model.DNS != nil {
		t.Fatal("this build is supposed to have no DNS mode")
	}
	if model.AdBlock.OnOpenDNS != nil {
		t.Fatal("there is no DNS page to jump to")
	}
	if model.AdBlock.canOpenDNSMode() {
		t.Fatal("the page must not offer a dead-end jump")
	}
}

// TestAdBlockViewHasNoRedundantControls 页面源码层面的护栏：自动刷新行
// 不再有 Apply 按钮与「0 turns off」文案，来源行不再平铺三个按钮，页面
// 容器走 pageColumn（#147 验收标准）。
func TestAdBlockViewHasNoRedundantControls(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the package directory")
	}
	source, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "adblock_view.go"))
	if err != nil {
		t.Fatalf("read adblock_view.go: %v", err)
	}
	text := string(source)
	for _, banned := range []string{
		`"Apply"`,
		"0 turns",
		"no such domain",
		"DNS mode is off",
		"Padding(14, 20)",
		"_ = theme",
		`ui.Button(c, "Refresh")`,
	} {
		if strings.Contains(text, banned) {
			t.Errorf("adblock_view.go still contains %q", banned)
		}
	}
	// 来源行只剩 Pause/Resume：Remove 只允许出现在白名单行里。
	if got := strings.Count(text, `ui.Button(c, "Remove")`); got != 1 {
		t.Errorf(`adblock_view.go has %d plain Remove buttons, want only the whitelist one`, got)
	}
	for _, want := range []string{"pageColumn(c)", "ui.Modal(", "ui.Collapsible(", `ui.MenuButton(c, "Source actions"`} {
		if !strings.Contains(text, want) {
			t.Errorf("adblock_view.go does not use %q", want)
		}
	}
	// 对话框里的输入框要有内联校验（与 Hosts / DNS 页的对话框同一套）。
	for _, want := range []string{".Error(", "canAddSource()"} {
		if !strings.Contains(text, want) {
			t.Errorf("adblock_view.go does not use %q", want)
		}
	}
	// 长列表不能撑破窗口：页面内容要放在滚动容器里，对话框挂在滚动容器
	// 外面（#147）。
	if !strings.Contains(text, "ui.Scroll(") {
		t.Error("adblock_view.go does not put the page inside a scroll container")
	}
	scroll := strings.Index(text, "ui.Scroll(")
	modal := strings.Index(text, "ui.Modal(")
	if scroll < 0 || modal < 0 || modal < scroll {
		t.Errorf("the add dialog must be rendered after (outside) the scroll container: scroll=%d modal=%d", scroll, modal)
	}
	// 列表格式不再问用户：格式菜单与格式文案都不许回到界面上（#147）。
	if strings.Contains(text, "adBlockFormatLabel(") {
		t.Error("adblock_view.go must not ask the user for a list format")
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

// TestAdBlockToggleKeepsAnUnappliedIntervalDraft 勾选/取消自动刷新不能冲掉
// 用户还没提交的间隔草稿（AI Review）。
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
	// 造一条问题：来源从没抓过（直接走服务添加，避免测试发起真实外网请求）。
	if _, err := service.AddSource(adblocksvc.SourceInput{
		Name: "list", URL: "https://example.com/hosts",
		Response: adblock.ResponseZeroAddress, Format: adblock.FormatHosts,
	}); err != nil {
		t.Fatalf("add source: %v", err)
	}
	adBlock.Load()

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

// —— 添加后自动抓取与预设来源（#185）——

func TestAdBlockModelAddSourceAutoRefreshesByDefault(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("[Adblock Plus 2.0]\n! Title: Local\n||ads.example.com^\n||tracker.example.com^\n"))
	}))
	defer server.Close()

	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)

	model := NewAdBlockModel(service)
	model.DNSRunning = func() bool { return true }
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }
	model.Load()

	if !model.AutoRefreshOnAdd {
		t.Fatal("AutoRefreshOnAdd must default to true")
	}

	model.OpenAddSource()
	model.NewName = "Local OISD"
	model.NewURL = server.URL + "/list.txt"
	model.AddSource()

	if model.AddSourceOpen {
		t.Fatal("dialog must close after adding source")
	}
	if model.Problem != nil {
		t.Fatalf("problem = %+v, want nil after auto-refresh succeeds", model.Problem)
	}
	if len(model.State.Sources) != 1 {
		t.Fatalf("sources = %+v, want 1", model.State.Sources)
	}
	source := model.State.Sources[0]
	if source.RuleCount != 2 || source.LastFetchedAt == nil {
		t.Fatalf("source = %+v, want 2 fetched rules immediately after add", source)
	}
	if source.Format != adblock.FormatDomains {
		t.Fatalf("format = %q, want %q detected and persisted", source.Format, adblock.FormatDomains)
	}
}

func TestAdBlockModelAddPresetAndRejectDuplicateURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("||ads.example.com^\n"))
	}))
	defer server.Close()

	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)

	model := NewAdBlockModel(service)
	model.DNSRunning = func() bool { return true }
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }
	model.Load()

	preset := adblock.PresetSource{
		Name:        "Sample Preset",
		URL:         server.URL + "/preset.txt",
		Description: "Compact ads and trackers",
		Format:      adblock.FormatDomains,
		Response:    adblock.ResponseZeroAddress,
	}
	model.OpenAddSource()
	model.AddPreset(preset)

	if model.AddSourceOpen {
		t.Fatal("dialog must close after adding preset")
	}
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if !model.HasSourceURL(preset.URL) {
		t.Fatal("HasSourceURL must return true for an added preset")
	}
	if len(model.State.Sources) != 1 || model.State.Sources[0].RuleCount != 1 {
		t.Fatalf("sources = %+v, want 1 fetched preset source", model.State.Sources)
	}

	// 重复添加同一个 URL（无论走预设还是手工表单）都应拒绝并给出内联提示。
	model.OpenAddSource()
	model.AddPreset(preset)
	if !model.AddSourceOpen || model.addSourceProblem == "" {
		t.Fatalf("duplicate preset: open=%v problem=%q, want inline duplicate error", model.AddSourceOpen, model.addSourceProblem)
	}
	if len(model.State.Sources) != 1 {
		t.Fatalf("sources = %+v, want duplicate rejected", model.State.Sources)
	}

	model.NewName = "Custom duplicate"
	model.NewURL = preset.URL
	model.AddSource()
	if !model.AddSourceOpen || model.addSourceProblem == "" {
		t.Fatalf("duplicate manual add: open=%v problem=%q, want inline duplicate error", model.AddSourceOpen, model.addSourceProblem)
	}
	if len(model.State.Sources) != 1 {
		t.Fatalf("sources = %+v, want duplicate rejected", model.State.Sources)
	}
}

func TestAdBlockAddSourceDialogRendersPresetsAndAddedState(t *testing.T) {
	model, service := newAdBlockModel(t, true)
	presets := adblock.PresetSources()
	if len(presets) == 0 {
		t.Fatal("PresetSources() must not be empty")
	}
	if _, err := service.AddSource(adblocksvc.SourceInput{
		Name:     presets[0].Name,
		URL:      presets[0].URL,
		Response: presets[0].Response,
		Format:   presets[0].Format,
	}); err != nil {
		t.Fatalf("seed preset: %v", err)
	}
	model.Load()
	model.OpenAddSource()

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("Popular lists") {
		t.Fatalf("Add Source dialog missing Popular lists section: %q", tester.Texts())
	}
	for _, preset := range presets {
		if !tester.HasText(preset.Name) {
			t.Fatalf("Add Source dialog missing preset %q: %q", preset.Name, tester.Texts())
		}
	}
	if !tester.HasText("Added") {
		t.Fatalf("Add Source dialog missing Added badge for existing preset: %q", tester.Texts())
	}
	if !tester.HasText("Use") {
		t.Fatalf("Add Source dialog missing Use button for unadded presets: %q", tester.Texts())
	}
}

// —— 环形拦截日志、一键加白与域名测试器（#186）——

func TestAdBlockModelCheckDomainResult(t *testing.T) {
	model, service := newAdBlockModel(t, true)
	service.Engine().Apply(adblock.Rules{
		ZeroAddress: []string{"ads.example.com"},
		NXDomain:    []string{"tracker.example.net"},
		Whitelist:   []string{"safe.ads.example.com"},
	}, true)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	model.Load()

	// 空输入不输出结论。
	model.CheckDomainInput = "   "
	if got := model.CheckDomainResult(); got != "" {
		t.Fatalf("empty input result = %q, want empty", got)
	}

	// 非法域名给出可读提示。
	model.CheckDomainInput = "*.ads.example.com"
	if got := model.CheckDomainResult(); !strings.Contains(strings.ToLower(got), "valid domain") {
		t.Fatalf("invalid input result = %q, want validation guidance", got)
	}

	// 命中 0.0.0.0 父级规则。
	model.CheckDomainInput = "pixel.ads.example.com"
	got := model.CheckDomainResult()
	if !strings.Contains(got, "Blocked") || !strings.Contains(got, "ads.example.com") {
		t.Fatalf("zero_address result = %q, want matched parent rule", got)
	}
	if candidate, ok := model.CheckDomainAllowCandidate(); !ok || candidate != "pixel.ads.example.com" {
		t.Fatalf("allow candidate = (%q, %v), want (pixel.ads.example.com, true)", candidate, ok)
	}

	// 命中 NXDOMAIN 规则。
	model.CheckDomainInput = "sub.tracker.example.net"
	got = model.CheckDomainResult()
	if !strings.Contains(got, "Blocked") || !strings.Contains(got, "tracker.example.net") {
		t.Fatalf("nxdomain result = %q, want matched parent rule", got)
	}

	// 命中白名单。
	model.CheckDomainInput = "cdn.safe.ads.example.com"
	got = model.CheckDomainResult()
	if !strings.Contains(got, "Allowed by whitelist") || !strings.Contains(got, "safe.ads.example.com") {
		t.Fatalf("whitelist result = %q, want whitelist rule", got)
	}
	if _, ok := model.CheckDomainAllowCandidate(); ok {
		t.Fatal("whitelisted domain must not offer Allow candidate")
	}

	// 未命中。
	model.CheckDomainInput = "clean.example.org"
	got = model.CheckDomainResult()
	if !strings.Contains(got, "Not blocked") {
		t.Fatalf("miss result = %q, want Not blocked", got)
	}

	// 命中本地 DNS 规则时优先放行并说明。
	model.LocalRuleMatch = func(domain string) (string, bool) {
		if domain == "pixel.ads.example.com" {
			return "127.0.0.1", true
		}
		return "", false
	}
	model.CheckDomainInput = "pixel.ads.example.com"
	got = model.CheckDomainResult()
	if !strings.Contains(got, "local DNS rule") || !strings.Contains(got, "127.0.0.1") {
		t.Fatalf("local rule result = %q, want local DNS rule precedence", got)
	}
	if _, ok := model.CheckDomainAllowCandidate(); ok {
		t.Fatal("domain covered by local DNS rule must not offer Allow candidate")
	}
	model.LocalRuleMatch = nil

	// DNS 模式关闭时仍显示命中规则，但诚实说明生效前提。
	model.DNSRunning = func() bool { return false }
	model.CheckDomainInput = "pixel.ads.example.com"
	got = model.CheckDomainResult()
	if !strings.Contains(got, "ads.example.com") || !strings.Contains(got, "DNS mode") {
		t.Fatalf("dns off result = %q, want matched rule and DNS mode caveat", got)
	}

	// 广告屏蔽总开关关闭时反映关闭状态。
	if err := service.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	model.Load()
	got = model.CheckDomainResult()
	if !strings.Contains(strings.ToLower(got), "off") {
		t.Fatalf("disabled result = %q, want off notice", got)
	}
}

func TestAdBlockModelRecentActivityFilterAllowAndClear(t *testing.T) {
	model, service := newAdBlockModel(t, true)
	flushed := 0
	service.SetOnEffectiveChange(func() { flushed++ })
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	flushed = 0

	now := time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC)
	service.Engine().RecordActivity(adblock.ActivityEvent{
		Time:        now,
		Domain:      "pixel.ads.example.com",
		QueryType:   "A",
		Action:      adblock.ActionZeroAddress,
		Reason:      adblock.ReasonZeroAddress,
		MatchedRule: "ads.example.com",
	})
	service.Engine().RecordActivity(adblock.ActivityEvent{
		Time:        now.Add(time.Second),
		Domain:      "metrics.tracker.net",
		QueryType:   "HTTPS",
		Action:      adblock.ActionNXDomain,
		Reason:      adblock.ReasonNXDomain,
		MatchedRule: "tracker.net",
	})
	model.Load()

	if len(model.Activity) != 2 {
		t.Fatalf("Activity = %+v, want 2 entries", model.Activity)
	}
	// 按关键词过滤（支持匹配查询域名或父级规则域名）。
	model.ActivityFilter = "TRACKER"
	filtered := model.FilteredActivity()
	if len(filtered) != 1 || filtered[0].Domain != "metrics.tracker.net" {
		t.Fatalf("filtered = %+v, want metrics.tracker.net", filtered)
	}
	model.ActivityFilter = ""

	// 一键加入白名单并触发有效变更通知（系统 DNS 缓存刷新）。
	if model.IsDomainWhitelisted("pixel.ads.example.com") {
		t.Fatal("domain must not be whitelisted before AllowDomain")
	}
	model.AllowDomain("pixel.ads.example.com")
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if !model.IsDomainWhitelisted("pixel.ads.example.com") {
		t.Fatal("domain must be marked whitelisted after AllowDomain")
	}
	if flushed != 1 {
		t.Fatalf("effective change callbacks = %d, want 1", flushed)
	}
	// 子域也应识别为已被父级白名单覆盖。
	if !model.IsDomainWhitelisted("sub.pixel.ads.example.com") {
		t.Fatal("subdomain of whitelisted domain must report IsDomainWhitelisted=true")
	}

	// 清空日志立即生效。
	model.ClearActivity()
	if len(model.Activity) != 0 || len(service.RecentActivity()) != 0 {
		t.Fatalf("activity after ClearActivity = %+v / %+v, want empty", model.Activity, service.RecentActivity())
	}
}

func TestAdBlockViewRendersDomainTesterAndCollapsibleActivity(t *testing.T) {
	model, service := newAdBlockModel(t, true)
	service.Engine().Apply(adblock.Rules{
		ZeroAddress: []string{"ads.example.com"},
	}, true)
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	service.Engine().RecordActivity(adblock.ActivityEvent{
		Time:        time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC),
		Domain:      "pixel.ads.example.com",
		QueryType:   "HTTPS",
		Action:      adblock.ActionZeroAddress,
		Reason:      adblock.ReasonZeroAddress,
		MatchedRule: "ads.example.com",
	})
	model.CheckDomainInput = "pixel.ads.example.com"
	model.Load()

	// 默认收起 Recent activity，页面保持克制，但域名测试器直接可见。
	if model.ActivityOpen {
		t.Fatal("Recent activity panel must start collapsed by default")
	}
	tester := ui.NewTester(model.View, 1120, 1200)
	tester.Frame()
	if !tester.HasText("Check a domain") {
		t.Fatalf("View missing Check a domain card: %q", tester.Texts())
	}
	if !tester.HasText("ads.example.com") {
		t.Fatalf("View missing domain check verdict: %q", tester.Texts())
	}
	if !tester.HasText("Recent activity (1)") {
		t.Fatalf("View missing Recent activity collapsible header: %q", tester.Texts())
	}

	// 展开后可见记录、Clear 与 Allow 按钮。
	model.ActivityOpen = true
	tester.Frame()
	if !tester.HasText("pixel.ads.example.com") {
		t.Fatalf("Expanded activity panel missing domain: %q", tester.Texts())
	}
	if !tester.HasText("Allow") || !tester.HasText("Clear") {
		t.Fatalf("Expanded activity panel missing Allow/Clear controls: %q", tester.Texts())
	}

	// 允许后按钮变为 Allowed。
	model.AllowDomain("pixel.ads.example.com")
	tester.Frame()
	if !tester.HasText("Allowed") {
		t.Fatalf("Expanded activity panel missing Allowed state after whitelisting: %q", tester.Texts())
	}

	// 启用过滤时标题同步展示匹配条数与总数（PR #193 review）。
	service.Engine().RecordActivity(adblock.ActivityEvent{
		Time:        time.Date(2026, 12, 9, 15, 1, 0, 0, time.UTC),
		Domain:      "metrics.tracker.net",
		QueryType:   "A",
		Action:      adblock.ActionNXDomain,
		Reason:      adblock.ReasonNXDomain,
		MatchedRule: "tracker.net",
	})
	model.ActivityFilter = "tracker"
	tester.Frame()
	if !tester.HasText("Recent activity (1 of 2)") {
		t.Fatalf("Filtered activity header mismatch: %q", tester.Texts())
	}
}

// —— 编辑来源、规则上限覆盖、临时暂停与批量白名单/自定义屏蔽（#187）——

func TestAdBlockModelEditSourceAndRulesLimitAutoRefreshesOnURLChange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1":
			_, _ = w.Write([]byte("0.0.0.0 old-ad.example.com\n"))
		case "/v2":
			_, _ = w.Write([]byte("0.0.0.0 new-ad1.example.com\n0.0.0.0 new-ad2.example.com\n"))
		}
	}))
	defer server.Close()

	service, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(service.Close)

	model := NewAdBlockModel(service)
	model.DNSRunning = func() bool { return true }
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }
	model.Load()

	// 先添加一个来源（自动抓取 /v1）。
	model.OpenAddSource()
	model.NewName = "Initial"
	model.NewURL = server.URL + "/v1"
	model.AddSource()
	if len(model.State.Sources) != 1 || model.State.Sources[0].RuleCount != 1 {
		t.Fatalf("initial source = %+v, want 1 rule", model.State.Sources)
	}
	id := model.State.Sources[0].ID

	// 打开编辑对话框并校验非法上限被内联拦截。
	model.OpenEditSource(id)
	if !model.AddSourceOpen || model.EditingSourceID != id {
		t.Fatalf("edit dialog state = (%v, %q), want open for %q", model.AddSourceOpen, model.EditingSourceID, id)
	}
	model.NewRulesLimit = "3000000"
	model.SaveSource()
	if !model.AddSourceOpen || model.addSourceProblem == "" {
		t.Fatalf("invalid limit should stay open with inline error: open=%v problem=%q", model.AddSourceOpen, model.addSourceProblem)
	}

	// 修改名称、URL、应答方式与合法上限：保存后因 URL 变化自动重新抓取 /v2。
	model.NewName = "Updated List"
	model.NewURL = server.URL + "/v2"
	model.NewResponse = adblock.ResponseNXDomain
	model.NewRulesLimit = "900000"
	model.SaveSource()
	if model.AddSourceOpen || model.EditingSourceID != "" {
		t.Fatalf("dialog must close after successful edit: open=%v editing=%q problem=%q", model.AddSourceOpen, model.EditingSourceID, model.addSourceProblem)
	}
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	got := model.State.Sources[0]
	if got.Name != "Updated List" || got.Response != adblock.ResponseNXDomain ||
		got.RulesLimitOverride == nil || *got.RulesLimitOverride != 900_000 || got.RuleCount != 2 {
		t.Fatalf("updated source = %+v, want Updated List / nxdomain / 900000 / 2 rules", got)
	}
	if detail := adBlockSourceDetail(got); !strings.Contains(detail, "900,000") {
		t.Fatalf("source detail = %q, want custom limit shown", detail)
	}
}

func TestAdBlockModelTemporaryPauseStatusAndResume(t *testing.T) {
	model, service := newAdBlockModel(t, true)
	service.Engine().Apply(adblock.Rules{ZeroAddress: []string{"ads.example.com"}}, true)
	model.SetEnabled(true)

	model.PauseFor(10 * time.Minute)
	if model.Problem != nil {
		t.Fatalf("PauseFor problem = %+v", model.Problem)
	}
	if !model.IsPaused() {
		t.Fatal("model must report IsPaused() = true")
	}
	if status := model.StatusLine(); !strings.Contains(status, "Paused") || !strings.Contains(status, "min") {
		t.Fatalf("paused status = %q, want Paused with remaining minutes", status)
	}
	if model.lightState() != lightWarning {
		t.Fatalf("lightState while paused = %v, want lightWarning", model.lightState())
	}

	model.ResumePause()
	if model.IsPaused() {
		t.Fatal("model must not be paused after ResumePause")
	}
	if !service.Engine().Enabled() {
		t.Fatal("engine must be enabled after ResumePause")
	}
}

func TestAdBlockModelBatchWhitelistFilterAndCustomBlocks(t *testing.T) {
	model, service := newAdBlockModel(t, true)
	model.SetEnabled(true)

	// 批量粘贴白名单（含合法、重复与非法条目）。
	model.WhitelistInput = "alpha.example.com, beta.example.com\ngamma.example.com\n*.bad.example.com"
	model.AddWhitelist()
	if len(model.State.Whitelist) != 3 {
		t.Fatalf("whitelist = %v, want 3 valid entries added", model.State.Whitelist)
	}
	if model.Problem == nil || !strings.Contains(model.Problem.Message, "*.bad.example.com") {
		t.Fatalf("problem = %+v, want invalid entry reported", model.Problem)
	}
	// 非法条目保留在输入框中方便用户修正。
	if model.WhitelistInput != "*.bad.example.com" {
		t.Fatalf("WhitelistInput = %q, want only invalid token retained", model.WhitelistInput)
	}

	// 白名单关键字筛选。
	model.WhitelistFilter = "BETA"
	if filtered := model.FilteredWhitelist(); len(filtered) != 1 || filtered[0] != "beta.example.com" {
		t.Fatalf("FilteredWhitelist = %v, want [beta.example.com]", filtered)
	}
	model.WhitelistFilter = ""

	// 自定义手动屏蔽域名。
	model.CustomBlockInput = "custom-ad.example.com, extra.tracker.test"
	model.AddCustomBlocks()
	if model.Problem != nil {
		t.Fatalf("AddCustomBlocks problem = %+v", model.Problem)
	}
	if len(model.CustomBlocks) != 2 {
		t.Fatalf("CustomBlocks = %v, want 2", model.CustomBlocks)
	}
	if got := service.Engine().Check("sub.custom-ad.example.com"); got != adblock.ActionZeroAddress {
		t.Fatalf("Check custom blocked = %v, want zero_address", got)
	}
	model.RemoveCustomBlock("custom-ad.example.com")
	if len(model.CustomBlocks) != 1 {
		t.Fatalf("CustomBlocks after remove = %v, want 1", model.CustomBlocks)
	}
}

func TestAdBlockViewRendersEditMenuPauseAndCustomBlocks(t *testing.T) {
	model, service := newAdBlockModel(t, true)
	source, err := service.AddSource(adblocksvc.SourceInput{
		Name:     "EasyList",
		URL:      "https://example.com/list.txt",
		Response: adblock.ResponseZeroAddress,
		Format:   adblock.FormatHosts,
	})
	if err != nil {
		t.Fatalf("add source: %v", err)
	}
	model.SetEnabled(true)
	model.Load()

	tester := ui.NewTester(model.View, 1120, 1200)
	tester.Frame()
	if !tester.HasText("Pause…") {
		t.Fatalf("View missing Pause… menu when enabled: %q", tester.Texts())
	}
	if !tester.HasText("Custom blocked domains") {
		t.Fatalf("View missing Custom blocked domains section: %q", tester.Texts())
	}

	// 通过 Source actions 菜单点开 Edit… 对话框。
	if err := tester.Click("Source actions"); err != nil {
		t.Fatalf("click Source actions: %v", err)
	}
	if err := tester.ChooseMenuItem("Edit…"); err != nil {
		t.Fatalf("choose Edit…: %v", err)
	}
	tester.Frame()
	if model.EditingSourceID != source.ID || !tester.HasText("Edit Source") || !tester.HasText("Save") {
		t.Fatalf("Edit Source dialog did not open properly: editing=%q texts=%q", model.EditingSourceID, tester.Texts())
	}
	model.CancelAddSource()

	// 暂停态渲染 Resume Now 按钮。
	model.PauseFor(10 * time.Minute)
	tester.Frame()
	if !tester.HasText("Resume Now") {
		t.Fatalf("View missing Resume Now button while paused: %q", tester.Texts())
	}
}

// —— CNAME 伪装开关与活动日志展示（#188）——

func TestAdBlockModelCNAMECloakingToggleAndActivitySummary(t *testing.T) {
	model, service := newAdBlockModel(t, true)
	if !model.CNAMECloaking {
		t.Fatal("CNAMECloaking must start enabled")
	}
	model.SetCNAMECloaking(false)
	if model.Problem != nil || model.CNAMECloaking || service.CNAMECloaking() {
		t.Fatalf("after disable: problem=%+v model=%v service=%v", model.Problem, model.CNAMECloaking, service.CNAMECloaking())
	}
	model.SetCNAMECloaking(true)
	if !model.CNAMECloaking || !service.CNAMECloaking() {
		t.Fatal("SetCNAMECloaking(true) did not re-enable")
	}

	// CNAME 拦截事件在摘要中标明 CNAME 目标，且支持按 CNAME 目标关键字筛选。
	event := adblock.ActivityEvent{
		Time:        time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC),
		Domain:      "metrics.example.com",
		QueryType:   "A",
		Action:      adblock.ActionZeroAddress,
		Reason:      adblock.ReasonZeroAddress,
		MatchedRule: "adtech.net",
		CNAMETarget: "tracker.adtech.net",
	}
	summary := adBlockActivitySummary(event)
	if !strings.Contains(summary, "CNAME tracker.adtech.net") || !strings.Contains(summary, "adtech.net") {
		t.Fatalf("summary = %q, want CNAME target and matched rule", summary)
	}
	service.Engine().RecordActivity(event)
	model.Load()
	model.ActivityFilter = "tracker.adtech"
	filtered := model.FilteredActivity()
	if len(filtered) != 1 || filtered[0].Domain != "metrics.example.com" {
		t.Fatalf("filtered by CNAME target = %+v, want metrics.example.com", filtered)
	}

	// 页面渲染包含 CNAME 伪装开关。
	tester := ui.NewTester(model.View, 1120, 1200)
	tester.Frame()
	if !tester.HasText("Block CNAME cloaking") {
		t.Fatalf("View missing Block CNAME cloaking toggle: %q", tester.Texts())
	}
}

// —— 稳态渲染帧零深拷贝（#189）——

func TestAdBlockModelLoadSkipsRedundantStateCopies(t *testing.T) {
	model, service := newAdBlockModel(t, true)
	if _, err := service.AddSource(adblocksvc.SourceInput{
		Name:     "EasyList",
		URL:      "https://example.com/list.txt",
		Response: adblock.ResponseZeroAddress,
		Format:   adblock.FormatHosts,
	}); err != nil {
		t.Fatalf("add source: %v", err)
	}
	if err := service.AddWhitelist("safe.example.com"); err != nil {
		t.Fatalf("add whitelist: %v", err)
	}
	// 首次加载预热快照与版本号。
	model.Load()

	// 稳态重复调用 Load() 不应再触发 State()/Issues()/CustomBlocks() 拷贝（0 次堆分配）。
	allocs := testing.AllocsPerRun(50, func() {
		model.Load()
	})
	if allocs != 0 {
		t.Fatalf("steady-state Load() allocs/run = %.1f, want 0 (must skip redundant State/Issues deep copies)", allocs)
	}

	// 状态变化后版本号递增，下一次 Load() 必须立即同步新状态。
	if err := service.AddWhitelist("second.example.com"); err != nil {
		t.Fatalf("add second whitelist: %v", err)
	}
	model.Load()
	if len(model.State.Whitelist) != 2 {
		t.Fatalf("whitelist after state change = %v, want 2 entries synced", model.State.Whitelist)
	}
}
