package adblock

import (
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 拦截引擎的语义逐条对齐源项目（src-tauri/crates/mhost-dns/src/adblock.rs）：
//
//	白名单 → NXDOMAIN → 0.0.0.0 → 放行
//
// 这一层是查询路径：每一条查询都要过它，所以语义必须精确。

// rulesOf 是测试里拼规则的小帮手。
func rulesOf(zero, nxdomain, whitelist []string) Rules {
	return Rules{ZeroAddress: zero, NXDomain: nxdomain, Whitelist: whitelist}
}

// newEnabledEngine 建一个已启用、带规则的引擎。
func newEnabledEngine(rules Rules) *Engine {
	engine := NewEngine()
	engine.Apply(rules, true)
	return engine
}

// TestEmptyEngineLetsEverythingThrough 空引擎什么都不拦。
func TestEmptyEngineLetsEverythingThrough(t *testing.T) {
	engine := NewEngine()
	if action := engine.Check("anything.example.com"); action != ActionNone {
		t.Fatalf("action = %v, want none", action)
	}
	if engine.RuleCount() != 0 {
		t.Fatalf("rule count = %d", engine.RuleCount())
	}
}

// TestEngineSemantics 是核心语义表：每行一个场景。
func TestEngineSemantics(t *testing.T) {
	tests := []struct {
		name  string
		rules Rules
		query string
		want  Action
	}{
		{
			name:  "zero address exact hit",
			rules: rulesOf([]string{"ad.example.com"}, nil, nil),
			query: "ad.example.com",
			want:  ActionZeroAddress,
		},
		{
			name:  "nxdomain exact hit",
			rules: rulesOf(nil, []string{"tracker.example.com"}, nil),
			query: "tracker.example.com",
			want:  ActionNXDomain,
		},
		{
			name:  "suffix match: subdomain hits the parent rule",
			rules: rulesOf([]string{"example.com"}, nil, nil),
			query: "ad.example.com",
			want:  ActionZeroAddress,
		},
		{
			name:  "suffix match: deep subdomain",
			rules: rulesOf([]string{"example.com"}, nil, nil),
			query: "a.b.c.example.com",
			want:  ActionZeroAddress,
		},
		{
			name:  "suffix match must respect label boundaries",
			rules: rulesOf([]string{"example.com"}, nil, nil),
			query: "notexample.com",
			want:  ActionNone,
		},
		{
			name:  "different TLD is untouched",
			rules: rulesOf([]string{"example.com"}, nil, nil),
			query: "example.org",
			want:  ActionNone,
		},
		{
			name:  "TLD rule matches every subdomain",
			rules: rulesOf([]string{"com"}, nil, nil),
			query: "anything.anything.com",
			want:  ActionZeroAddress,
		},
		{
			name:  "whitelist exact hit wins over both block sets",
			rules: rulesOf([]string{"ad.example.com"}, []string{"ad.example.com"}, []string{"ad.example.com"}),
			query: "ad.example.com",
			want:  ActionNone,
		},
		{
			name:  "whitelist suffix hit wins over a more specific block rule",
			rules: rulesOf([]string{"ad.example.com"}, nil, []string{"example.com"}),
			query: "ad.example.com",
			want:  ActionNone,
		},
		{
			name:  "whitelist does not cover a sibling",
			rules: rulesOf([]string{"ad.example.com"}, nil, []string{"good.example.com"}),
			query: "ad.example.com",
			want:  ActionZeroAddress,
		},
		{
			name:  "nxdomain wins when a domain is in both block sets",
			rules: rulesOf([]string{"both.example.com"}, []string{"both.example.com"}, nil),
			query: "both.example.com",
			want:  ActionNXDomain,
		},
		{
			name:  "parent nxdomain beats a more specific zero address rule",
			rules: rulesOf([]string{"specific.ad.example.com"}, []string{"ad.example.com"}, nil),
			query: "specific.ad.example.com",
			want:  ActionNXDomain,
		},
		{
			name:  "zero address still applies where the nxdomain parent does not reach",
			rules: rulesOf([]string{"specific.ad.other.com"}, []string{"ad.example.com"}, nil),
			query: "specific.ad.other.com",
			want:  ActionZeroAddress,
		},
		{
			name:  "zero address parent with an nxdomain child",
			rules: rulesOf([]string{"example.com"}, []string{"ad.example.com"}, nil),
			query: "ad.example.com",
			want:  ActionNXDomain,
		},
		{
			name:  "each tier classifies its own domains",
			rules: rulesOf([]string{"za-only.example.com"}, []string{"nx-only.example.com"}, []string{"wl-only.example.com"}),
			query: "nx-only.example.com",
			want:  ActionNXDomain,
		},
		{
			name:  "query is matched case insensitively",
			rules: rulesOf([]string{"ad.example.com"}, nil, nil),
			query: "AD.Example.COM",
			want:  ActionZeroAddress,
		},
		{
			name:  "query with a trailing dot",
			rules: rulesOf([]string{"ad.example.com"}, nil, nil),
			query: "ad.example.com.",
			want:  ActionZeroAddress,
		},
		{
			name:  "rule with a trailing dot still matches",
			rules: rulesOf([]string{"ad.example.com."}, nil, nil),
			query: "ad.example.com",
			want:  ActionZeroAddress,
		},
		{
			name:  "uppercase rule still matches",
			rules: rulesOf([]string{"AD.Example.com"}, nil, nil),
			query: "ad.example.com",
			want:  ActionZeroAddress,
		},
		{
			name:  "empty query",
			rules: rulesOf([]string{"ad.example.com"}, nil, nil),
			query: "",
			want:  ActionNone,
		},
		{
			name:  "root query",
			rules: rulesOf([]string{"ad.example.com"}, nil, nil),
			query: ".",
			want:  ActionNone,
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			engine := newEnabledEngine(testCase.rules)
			if got := engine.Check(testCase.query); got != testCase.want {
				t.Fatalf("Check(%q) = %v, want %v", testCase.query, got, testCase.want)
			}
		})
	}
}

// TestDisabledEngineLetsEverythingThrough 广告屏蔽关闭：什么都不拦，
// 计数器一个都不动。
func TestDisabledEngineLetsEverythingThrough(t *testing.T) {
	engine := NewEngine()
	engine.Apply(rulesOf([]string{"ad.example.com"}, []string{"tracker.example.com"}, []string{"good.example.com"}), false)
	for _, domain := range []string{"ad.example.com", "tracker.example.com", "good.example.com", "untouched.example.org"} {
		if action := engine.Check(domain); action != ActionNone {
			t.Fatalf("Check(%q) = %v, want none while disabled", domain, action)
		}
	}
	stats := engine.Stats()
	if stats != (Stats{}) {
		t.Fatalf("stats = %+v, want all zero while disabled", stats)
	}
	if engine.Enabled() {
		t.Fatal("Enabled() must report false")
	}
}

// TestApplyReplacesTheWholeRuleSet 重建是整块替换：旧规则一条都不剩。
func TestApplyReplacesTheWholeRuleSet(t *testing.T) {
	engine := newEnabledEngine(rulesOf([]string{"a.example.com"}, nil, nil))
	if engine.RuleCount() != 1 {
		t.Fatalf("rule count = %d", engine.RuleCount())
	}
	engine.Apply(Rules{}, true)
	if engine.RuleCount() != 0 {
		t.Fatalf("rule count = %d after an empty rebuild", engine.RuleCount())
	}
	if action := engine.Check("a.example.com"); action != ActionNone {
		t.Fatalf("action = %v after an empty rebuild", action)
	}
}

// TestApplyDropsInvalidRules 规则里的坏条目被丢掉，不影响其他条目
// （blocklist 解析与白名单校验都拦过一遍，这里是引擎自己的兜底）。
func TestApplyDropsInvalidRules(t *testing.T) {
	engine := newEnabledEngine(rulesOf(
		[]string{"good.example.com", "", ".leading.example.com", "empty..label.example.com", "*.wildcard.example.com"},
		nil,
		nil,
	))
	if got := engine.View().ZeroAddress; got != 1 {
		t.Fatalf("zero address rules = %d, want only the valid one", got)
	}
	if action := engine.Check("good.example.com"); action != ActionZeroAddress {
		t.Fatalf("action = %v", action)
	}
	if action := engine.Check("leading.example.com"); action != ActionNone {
		t.Fatalf("an invalid rule must not match: %v", action)
	}
}

// TestDuplicateRulesCollapse 重复的规则算一条（规则数是去重后的）。
func TestDuplicateRulesCollapse(t *testing.T) {
	engine := newEnabledEngine(rulesOf(
		[]string{"ad.example.com", "ad.example.com", "AD.example.com."},
		[]string{"tracker.example.com", "TRACKER.example.com"},
		[]string{"good.example.com", "good.example.com"},
	))
	view := engine.View()
	if view.ZeroAddress != 1 || view.NXDomain != 1 || view.Whitelist != 1 {
		t.Fatalf("view = %+v, want one rule per set", view)
	}
	if engine.RuleCount() != 3 {
		t.Fatalf("rule count = %d, want 3", engine.RuleCount())
	}
}

// TestCounterAccounting 四类计数器：每次裁决只推进一个。
func TestCounterAccounting(t *testing.T) {
	engine := newEnabledEngine(rulesOf(
		[]string{"ad.example.com"},
		[]string{"tracker.example.com"},
		[]string{"good.example.com"},
	))
	for i := 0; i < 2; i++ {
		engine.Check("ad.example.com")
		engine.Check("tracker.example.com")
	}
	for i := 0; i < 3; i++ {
		engine.Check("good.example.com")
		engine.Check("api.good.example.com")
		engine.Check("good.example.com")
	}
	for i := 0; i < 5; i++ {
		engine.Check("untouched.example.org")
	}
	stats := engine.Stats()
	want := Stats{HitsZeroAddress: 2, HitsNXDomain: 2, HitsWhitelist: 9, Misses: 5}
	if stats != want {
		t.Fatalf("stats = %+v, want %+v", stats, want)
	}
}

// TestWhitelistHitIsNotAMiss 白名单命中不能算未命中。
func TestWhitelistHitIsNotAMiss(t *testing.T) {
	engine := newEnabledEngine(rulesOf(nil, nil, []string{"safe.example.com"}))
	for i := 0; i < 10; i++ {
		engine.Check("safe.example.com")
	}
	stats := engine.Stats()
	if stats.HitsWhitelist != 10 || stats.Misses != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	if stats.HitsZeroAddress != 0 || stats.HitsNXDomain != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

// TestNoBlockRulesMeansNoMiss 开着但一条屏蔽规则都没有：不算未命中。
//
// 「没有规则」时的「没匹配上」是空答案，不是「本该拦却没拦」的信号。
func TestNoBlockRulesMeansNoMiss(t *testing.T) {
	engine := newEnabledEngine(rulesOf(nil, nil, nil))
	for i := 0; i < 5; i++ {
		engine.Check("anything.example.com")
	}
	if stats := engine.Stats(); stats != (Stats{}) {
		t.Fatalf("stats = %+v, want all zero", stats)
	}
}

// TestCountersAreSafeUnderConcurrency 计数器在并发查询下不能丢数
// （配合 -race 一起跑）。
func TestCountersAreSafeUnderConcurrency(t *testing.T) {
	engine := newEnabledEngine(rulesOf([]string{"ad.example.com"}, []string{"tracker.example.com"}, []string{"good.example.com"}))
	const workers = 8
	const perWorker = 500
	var wait sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for i := 0; i < perWorker; i++ {
				engine.Check("ad.example.com")
				engine.Check("tracker.example.com")
				engine.Check("good.example.com")
				engine.Check("untouched.example.org")
				_ = engine.Stats()
				_ = engine.View()
			}
		}()
	}
	wait.Wait()
	stats := engine.Stats()
	total := stats.HitsZeroAddress + stats.HitsNXDomain + stats.HitsWhitelist + stats.Misses
	if total != workers*perWorker*4 {
		t.Fatalf("total = %d, want %d (every check advances exactly one counter)", total, workers*perWorker*4)
	}
	if stats.HitsZeroAddress != workers*perWorker || stats.HitsNXDomain != workers*perWorker {
		t.Fatalf("stats = %+v", stats)
	}
	if stats.HitsWhitelist != workers*perWorker || stats.Misses != workers*perWorker {
		t.Fatalf("stats = %+v", stats)
	}
}

// TestApplyIsAtomic 热加载是原子的：并发读者看到的要么是完整的一套旧
// 规则，要么是完整的一套新规则，绝不混搭。
//
// 判定方式：`View()` 一次读出「开关 + 三套规则的条数」。如果实现是分几步
// 换入的（先换规则再换开关，或者三套规则各换一次），读者就会读到旧规则
// 数与新规则数的组合 —— 源项目 issue #132 的 0→N 泄漏就是这么来的。
//
// 这个测试必须**有界**：实现坏掉时要立刻失败，而不是空转到超时（曾经
// 出现过「读者出错后提前返回、读数永远到不了阈值、主循环死等」的情况）。
func TestApplyIsAtomic(t *testing.T) {
	first := View{Enabled: true, ZeroAddress: 2, NXDomain: 3, Whitelist: 1}
	second := View{Enabled: false, ZeroAddress: 5, NXDomain: 7, Whitelist: 11}
	firstRules := rulesOf(
		[]string{"a1.example.com", "a2.example.com"},
		[]string{"n1.example.com", "n2.example.com", "n3.example.com"},
		[]string{"w1.example.com"},
	)
	secondRules := rulesOf(
		[]string{"b1.example.com", "b2.example.com", "b3.example.com", "b4.example.com", "b5.example.com"},
		[]string{"m1.example.com", "m2.example.com", "m3.example.com", "m4.example.com", "m5.example.com", "m6.example.com", "m7.example.com"},
		[]string{"x1.example.com", "x2.example.com", "x3.example.com", "x4.example.com", "x5.example.com", "x6.example.com", "x7.example.com", "x8.example.com", "x9.example.com", "x10.example.com", "x11.example.com"},
	)

	engine := NewEngine()
	engine.Apply(firstRules, true)

	var stop atomic.Bool
	var mixed atomic.Int64
	var reads atomic.Int64
	var wait sync.WaitGroup

	// 写者：在两套规则之间来回换。
	wait.Add(1)
	go func() {
		defer wait.Done()
		for i := 0; !stop.Load(); i++ {
			if i%2 == 0 {
				engine.Apply(secondRules, false)
			} else {
				engine.Apply(firstRules, true)
			}
		}
	}()

	// 读者：每次读出的 View 必须是两套之一；出错就记数并继续（不提前退出，
	// 免得主循环等不到读数）。
	for reader := 0; reader < 4; reader++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for !stop.Load() {
				view := engine.View()
				reads.Add(1)
				if view != first && view != second {
					mixed.Add(1)
				}
				// 顺带查一个域名：动作也必须是两套规则之一给出的。
				action := engine.Check("a1.example.com")
				if action != ActionZeroAddress && action != ActionNone {
					mixed.Add(1)
				}
			}
		}()
	}

	// 有界等待：读够次数或者超时都停。
	deadline := time.Now().Add(2 * time.Second)
	for reads.Load() < 20000 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	stop.Store(true)
	wait.Wait()

	if mixed.Load() != 0 {
		t.Fatalf("saw %d mixed views or actions in %d reads", mixed.Load(), reads.Load())
	}
	if reads.Load() == 0 {
		t.Fatal("the readers never ran")
	}
}

// TestCheckSeesAConsistentSnapshot 单次 Check 内部只读一次快照：规则与
// 开关一起读，不会出现「开着但规则还是旧的」这种半新半旧的组合。
func TestCheckSeesAConsistentSnapshot(t *testing.T) {
	// 第一套：拦 a.example.com；第二套：什么都不拦且关闭。
	blocking := rulesOf([]string{"a.example.com"}, nil, nil)
	engine := NewEngine()
	engine.Apply(blocking, true)

	var stop atomic.Bool
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		for !stop.Load() {
			engine.Apply(blocking, true)
			engine.Apply(Rules{}, false)
		}
	}()
	for reader := 0; reader < 4; reader++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for !stop.Load() {
				// 两种合法结果：拦（第一套）或放行（第二套）。
				if action := engine.Check("a.example.com"); action != ActionZeroAddress && action != ActionNone {
					t.Errorf("unexpected action %v", action)
					return
				}
			}
		}()
	}
	// 让读写都跑一会儿。
	for i := 0; i < 200000; i++ {
		_ = engine.Check("a.example.com")
	}
	stop.Store(true)
	wait.Wait()
}

// TestActionString 动作有可读的名字（界面与日志用）。
func TestActionString(t *testing.T) {
	tests := []struct {
		action Action
		want   string
	}{
		{action: ActionNone, want: "none"},
		{action: ActionZeroAddress, want: "zero_address"},
		{action: ActionNXDomain, want: "nxdomain"},
		{action: Action(99), want: "unknown"},
	}
	for _, testCase := range tests {
		if got := testCase.action.String(); got != testCase.want {
			t.Fatalf("Action(%d).String() = %q, want %q", testCase.action, got, testCase.want)
		}
	}
}

// —— 增量换入（#138）——

// TestEngineSetEnabledKeepsTheRules 切开关不重建规则集：屏蔽规则与白名单
// 原样沿用，裁决与全量 Apply 完全一样。
func TestEngineSetEnabledKeepsTheRules(t *testing.T) {
	rules := Rules{
		ZeroAddress: []string{"ads.example.com", "tracker.example.net"},
		NXDomain:    []string{"banner.example.org"},
		Whitelist:   []string{"ads.example.com"},
	}
	queries := []string{"ads.example.com", "sub.ads.example.com", "banner.example.org", "other.example.com", ""}

	incremental := NewEngine()
	incremental.Apply(rules, false)
	incremental.SetEnabled(true)
	full := NewEngine()
	full.Apply(rules, true)

	for _, query := range queries {
		if got, want := incremental.Check(query), full.Check(query); got != want {
			t.Fatalf("query %q: incremental = %v, full = %v", query, got, want)
		}
	}
	if incremental.View() != full.View() {
		t.Fatalf("view = %+v, want %+v", incremental.View(), full.View())
	}
	if incremental.Stats() != full.Stats() {
		t.Fatalf("stats = %+v, want %+v", incremental.Stats(), full.Stats())
	}

	// 关掉再打开，规则一条都不能少。
	incremental.SetEnabled(false)
	if incremental.Check("tracker.example.net") != ActionNone {
		t.Fatal("a disabled engine must let everything through")
	}
	incremental.SetEnabled(true)
	if incremental.Check("tracker.example.net") != ActionZeroAddress {
		t.Fatal("re-enabling must not lose the rules")
	}
}

// TestEngineSetWhitelistMatchesFullApply 换白名单不重建屏蔽规则：与全量
// Apply 的裁决、计数器、View 完全一致（差分断言）。
func TestEngineSetWhitelistMatchesFullApply(t *testing.T) {
	rules := Rules{
		ZeroAddress: []string{"ads.example.com", "tracker.example.net", "a.b.example.com"},
		NXDomain:    []string{"banner.example.org", "ads.example.com"},
	}
	whitelists := [][]string{
		nil,
		{"ads.example.com"},
		{"example.com"},
		{"tracker.example.net", "banner.example.org"},
		{"ADS.Example.COM."},
		{"not-a-rule.example"},
	}
	queries := []string{
		"ads.example.com", "sub.ads.example.com", "tracker.example.net", "banner.example.org",
		"a.b.example.com", "b.example.com", "example.com", "other.example", "", ".",
	}
	for _, whitelist := range whitelists {
		incremental := NewEngine()
		incremental.Apply(rules, true)
		incremental.SetWhitelist(whitelist)
		full := NewEngine()
		full.Apply(Rules{ZeroAddress: rules.ZeroAddress, NXDomain: rules.NXDomain, Whitelist: whitelist}, true)

		for _, query := range queries {
			if got, want := incremental.Check(query), full.Check(query); got != want {
				t.Fatalf("whitelist %v, query %q: incremental = %v, full = %v", whitelist, query, got, want)
			}
		}
		if incremental.View() != full.View() {
			t.Fatalf("whitelist %v: view = %+v, want %+v", whitelist, incremental.View(), full.View())
		}
		if incremental.Stats() != full.Stats() {
			t.Fatalf("whitelist %v: stats = %+v, want %+v", whitelist, incremental.Stats(), full.Stats())
		}
	}
}

// TestEngineIncrementalSwapsAreAtomic 增量换入与全量换入并发时，查询永远看
// 到一套完整的规则与开关（要么旧的、要么新的）。
func TestEngineIncrementalSwapsAreAtomic(t *testing.T) {
	engine := NewEngine()
	engine.Apply(Rules{ZeroAddress: []string{"ads.example.com"}}, true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for index := 0; index < 2000; index++ {
			engine.SetEnabled(index%2 == 0)
			engine.SetWhitelist([]string{"ads.example.com"})
		}
	}()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-done:
			return
		case <-deadline:
			t.Fatal("the incremental swaps did not finish in time")
		default:
		}
		view := engine.View()
		if view.ZeroAddress != 1 {
			t.Fatalf("zero address rules = %d, want 1 at every moment", view.ZeroAddress)
		}
	}
}

// —— 裁决解释与环形拦截日志（#186）——

func TestEngineExplainMatchesCheckAndDoesNotMutateStatsOrActivity(t *testing.T) {
	tests := []struct {
		name        string
		enabled     bool
		rules       Rules
		query       string
		wantAction  Action
		wantReason  Reason
		wantRule    string
		wantDomain  string
		wantEnabled bool
	}{
		{
			name:        "disabled engine reports disabled without matching rules",
			enabled:     false,
			rules:       rulesOf([]string{"ads.example.com"}, nil, []string{"ads.example.com"}),
			query:       "pixel.ads.example.com",
			wantAction:  ActionNone,
			wantReason:  ReasonDisabled,
			wantRule:    "",
			wantDomain:  "pixel.ads.example.com",
			wantEnabled: false,
		},
		{
			name:        "whitelist parent rule beats block rule",
			enabled:     true,
			rules:       rulesOf([]string{"ads.example.com"}, []string{"pixel.ads.example.com"}, []string{"example.com"}),
			query:       "Pixel.Ads.Example.COM.",
			wantAction:  ActionNone,
			wantReason:  ReasonWhitelist,
			wantRule:    "example.com",
			wantDomain:  "pixel.ads.example.com",
			wantEnabled: true,
		},
		{
			name:        "parent nxdomain rule overrides child zero address rule",
			enabled:     true,
			rules:       rulesOf([]string{"pixel.ads.example.com"}, []string{"ads.example.com"}, nil),
			query:       "pixel.ads.example.com",
			wantAction:  ActionNXDomain,
			wantReason:  ReasonNXDomain,
			wantRule:    "ads.example.com",
			wantDomain:  "pixel.ads.example.com",
			wantEnabled: true,
		},
		{
			name:        "zero address suffix match reports matched parent rule",
			enabled:     true,
			rules:       rulesOf([]string{"ads.example.com"}, nil, nil),
			query:       "a.b.ads.example.com",
			wantAction:  ActionZeroAddress,
			wantReason:  ReasonZeroAddress,
			wantRule:    "ads.example.com",
			wantDomain:  "a.b.ads.example.com",
			wantEnabled: true,
		},
		{
			name:        "label boundary respected",
			enabled:     true,
			rules:       rulesOf([]string{"example.com"}, nil, nil),
			query:       "notexample.com",
			wantAction:  ActionNone,
			wantReason:  ReasonNoMatch,
			wantRule:    "",
			wantDomain:  "notexample.com",
			wantEnabled: true,
		},
		{
			name:        "enabled with empty block rules reports no match",
			enabled:     true,
			rules:       rulesOf(nil, nil, nil),
			query:       "example.com",
			wantAction:  ActionNone,
			wantReason:  ReasonNoMatch,
			wantRule:    "",
			wantDomain:  "example.com",
			wantEnabled: true,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			engine := NewEngine()
			engine.Apply(testCase.rules, testCase.enabled)

			got := engine.Explain(testCase.query)
			if got.Action != testCase.wantAction ||
				got.Reason != testCase.wantReason ||
				got.MatchedRule != testCase.wantRule ||
				got.Domain != testCase.wantDomain ||
				got.Enabled != testCase.wantEnabled {
				t.Fatalf("Explain(%q) = %+v, want action=%v reason=%v rule=%q domain=%q enabled=%v",
					testCase.query, got, testCase.wantAction, testCase.wantReason, testCase.wantRule, testCase.wantDomain, testCase.wantEnabled)
			}
			// Explain 是只读查询：绝对不能动计数器或活动日志。
			if stats := engine.Stats(); stats != (Stats{}) {
				t.Fatalf("Explain mutated stats: %+v", stats)
			}
			if events := engine.RecentActivity(); len(events) != 0 {
				t.Fatalf("Explain mutated activity log: %+v", events)
			}

			// CheckDecision 的裁决结论必须与 Explain 完全一致。
			checked := engine.CheckDecision(testCase.query)
			if checked != got {
				t.Fatalf("CheckDecision(%q) = %+v, want %+v", testCase.query, checked, got)
			}
		})
	}
}

func TestEngineActivityRingCapacityOrderAndClear(t *testing.T) {
	engine := NewEngineWithActivityCapacity(3)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	for i := 1; i <= 5; i++ {
		engine.RecordActivity(ActivityEvent{
			Time:        base.Add(time.Duration(i) * time.Second),
			Domain:      "ad" + string(rune('0'+i)) + ".example.com",
			QueryType:   "A",
			Action:      ActionZeroAddress,
			Reason:      ReasonZeroAddress,
			MatchedRule: "example.com",
		})
	}

	events := engine.RecentActivity()
	if len(events) != 3 {
		t.Fatalf("len(events) = %d, want 3 (ring capacity)", len(events))
	}
	wantDomains := []string{"ad5.example.com", "ad4.example.com", "ad3.example.com"}
	for i, want := range wantDomains {
		if events[i].Domain != want {
			t.Fatalf("events[%d].Domain = %q, want %q (newest first)", i, events[i].Domain, want)
		}
	}

	// 返回的是副本：修改它不能污染内部环形缓冲区。
	events[0].Domain = "mutated.example.com"
	if again := engine.RecentActivity(); again[0].Domain != "ad5.example.com" {
		t.Fatalf("internal ring mutated: %q", again[0].Domain)
	}

	// 清空立即生效，且后续写入仍然正常。
	engine.ClearActivity()
	if afterClear := engine.RecentActivity(); len(afterClear) != 0 {
		t.Fatalf("len(events) after clear = %d, want 0", len(afterClear))
	}
	engine.RecordActivity(ActivityEvent{
		Domain:      "fresh.example.com",
		QueryType:   "HTTPS",
		Action:      ActionNXDomain,
		Reason:      ReasonNXDomain,
		MatchedRule: "fresh.example.com",
	})
	afterWrite := engine.RecentActivity()
	if len(afterWrite) != 1 || afterWrite[0].Domain != "fresh.example.com" || afterWrite[0].Time.IsZero() {
		t.Fatalf("after write = %+v, want 1 event with auto-filled timestamp", afterWrite)
	}
}

func TestEngineDefaultActivityCapacityIsBounded(t *testing.T) {
	engine := NewEngine()
	for i := 0; i < DefaultActivityCapacity+50; i++ {
		engine.RecordActivity(ActivityEvent{
			Domain:      "ads.example.com",
			QueryType:   "A",
			Action:      ActionZeroAddress,
			Reason:      ReasonZeroAddress,
			MatchedRule: "ads.example.com",
		})
	}
	if got := len(engine.RecentActivity()); got != DefaultActivityCapacity {
		t.Fatalf("len(RecentActivity) = %d, want %d", got, DefaultActivityCapacity)
	}
}

func TestEngineActivityRingConcurrentAccess(t *testing.T) {
	engine := NewEngineWithActivityCapacity(32)
	engine.Apply(rulesOf([]string{"ads.example.com"}, nil, nil), true)

	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				decision := engine.CheckDecision("sub.ads.example.com")
				engine.RecordActivity(ActivityEvent{
					Domain:      decision.Domain,
					QueryType:   "A",
					Action:      decision.Action,
					Reason:      decision.Reason,
					MatchedRule: decision.MatchedRule,
				})
				_ = engine.Explain("sub.ads.example.com")
				if i%10 == 0 {
					_ = engine.RecentActivity()
				}
				if i%50 == 0 {
					engine.ClearActivity()
				}
			}
		}()
	}
	wg.Wait()
	if got := len(engine.RecentActivity()); got > 32 {
		t.Fatalf("len(RecentActivity) = %d, exceeds capacity 32", got)
	}
}

func TestEngineWhitelistFloodDoesNotEvictBlockedActivity(t *testing.T) {
	engine := NewEngineWithActivityCapacity(10)
	v0 := engine.ActivityVersion()

	// 先记录 4 条拦截事件。
	for i := 0; i < 4; i++ {
		engine.RecordActivity(ActivityEvent{
			Domain:      "ad" + string(rune('1'+i)) + ".example.com",
			QueryType:   "A",
			Action:      ActionZeroAddress,
			Reason:      ReasonZeroAddress,
			MatchedRule: "example.com",
		})
	}
	vAfterBlocks := engine.ActivityVersion()
	if vAfterBlocks <= v0 {
		t.Fatalf("ActivityVersion did not advance: %d -> %d", v0, vAfterBlocks)
	}

	// 再灌入 50 条白名单放行事件：白名单最多占 capacity/5 (=2) 槽位，
	// 4 条拦截记录必须全部保留，且总条数不超过容量 10。
	for i := 0; i < 50; i++ {
		engine.RecordActivity(ActivityEvent{
			Domain:      "safe.example.org",
			QueryType:   "A",
			Action:      ActionNone,
			Reason:      ReasonWhitelist,
			MatchedRule: "example.org",
		})
	}

	events := engine.RecentActivity()
	if len(events) > 10 {
		t.Fatalf("len(events) = %d, exceeds capacity 10", len(events))
	}
	blockedCount := 0
	allowedCount := 0
	for _, ev := range events {
		if ev.Reason == ReasonWhitelist {
			allowedCount++
		} else {
			blockedCount++
		}
	}
	if blockedCount != 4 {
		t.Fatalf("blockedCount = %d, want all 4 blocked events preserved (events=%+v)", blockedCount, events)
	}
	if allowedCount != 2 {
		t.Fatalf("allowedCount = %d, want capped at 2 (10/5)", allowedCount)
	}

	// 读快照不改变版本号；Clear 会推进版本号。
	vBeforeRead := engine.ActivityVersion()
	_ = engine.RecentActivity()
	if engine.ActivityVersion() != vBeforeRead {
		t.Fatal("RecentActivity must not change ActivityVersion")
	}
	engine.ClearActivity()
	if engine.ActivityVersion() <= vBeforeRead {
		t.Fatal("ClearActivity must advance ActivityVersion")
	}
}

// —— CNAME 伪装检测（#188）——

func TestEngineCheckCNAMEChainSemanticsAndToggle(t *testing.T) {
	engine := NewEngine()
	if !engine.CNAMECloaking() {
		t.Fatal("CNAME cloaking detection must be enabled by default")
	}
	engine.Apply(Rules{
		ZeroAddress: []string{"adtech.net"},
		NXDomain:    []string{"hardblock.org"},
		Whitelist:   []string{"allowed-cdn.net", "safe.adtech.net"},
	}, true)

	// 多跳 CNAME 链：第 2 跳命中 0.0.0.0 父级规则。
	dec, target := engine.CheckCNAMEChain([]string{"edge.site.net.", "tracker.adtech.net."})
	if dec.Action != ActionZeroAddress || dec.Reason != ReasonZeroAddress || dec.MatchedRule != "adtech.net" || target != "tracker.adtech.net" {
		t.Fatalf("multi-hop zero_address = (%+v, %q), want zero_address/adtech.net/tracker.adtech.net", dec, target)
	}

	// 多跳中既有 0.0.0.0 又有 NXDOMAIN：NXDOMAIN 优先。
	dec, target = engine.CheckCNAMEChain([]string{"tracker.adtech.net", "pixel.hardblock.org"})
	if dec.Action != ActionNXDomain || dec.Reason != ReasonNXDomain || dec.MatchedRule != "hardblock.org" || target != "pixel.hardblock.org" {
		t.Fatalf("nxdomain priority = (%+v, %q), want nxdomain/hardblock.org", dec, target)
	}

	// 单跳同时命中屏蔽规则与白名单：该跳由白名单豁免，不误杀。
	dec, target = engine.CheckCNAMEChain([]string{"edge.site.net", "safe.adtech.net"})
	if dec.Action != ActionNone || dec.Reason != ReasonWhitelist || dec.MatchedRule != "safe.adtech.net" || target != "safe.adtech.net" {
		t.Fatalf("whitelisted hop = (%+v, %q), want whitelist allow", dec, target)
	}

	// 逐跳独立裁决：中间一跳在白名单中，不能替后续无关的追踪跳开绿灯（PR #195 review）。
	dec, target = engine.CheckCNAMEChain([]string{"edge.allowed-cdn.net", "tracker.adtech.net"})
	if dec.Action != ActionZeroAddress || dec.MatchedRule != "adtech.net" || target != "tracker.adtech.net" {
		t.Fatalf("whitelisted intermediate + blocked tracker = (%+v, %q), want blocked tracker.adtech.net", dec, target)
	}

	// 全部不命中时放行，且不额外污染 misses 计数器。
	beforeStats := engine.Stats()
	dec, target = engine.CheckCNAMEChain([]string{"cdn.safe.example.com"})
	if dec.Action != ActionNone || dec.Reason != ReasonNoMatch || target != "" {
		t.Fatalf("no match = (%+v, %q), want ActionNone/ReasonNoMatch", dec, target)
	}
	if afterStats := engine.Stats(); afterStats.Misses != beforeStats.Misses {
		t.Fatalf("CheckCNAMEChain miss mutated misses: %d -> %d", beforeStats.Misses, afterStats.Misses)
	}

	// 关闭 CNAME 伪装开关后不再拦截。
	engine.SetCNAMECloaking(false)
	if engine.CNAMECloaking() {
		t.Fatal("CNAMECloaking() must report false after SetCNAMECloaking(false)")
	}
	dec, target = engine.CheckCNAMEChain([]string{"tracker.adtech.net"})
	if dec.Action != ActionNone || target != "" {
		t.Fatalf("disabled CNAME cloaking = (%+v, %q), want ActionNone", dec, target)
	}
}

// —— 冗余子域剪枝与紧凑内存（#189）——

func TestEnginePrunesRedundantSubdomainsAndShadowedZeroAddress(t *testing.T) {
	engine := newEnabledEngine(Rules{
		NXDomain: []string{
			"tracker.net",
			"a.tracker.net",
			"b.a.tracker.net",
			"nottracker.net", // 标签边界不同：不能被 tracker.net 剪掉
		},
		ZeroAddress: []string{
			"ads.com",
			"pixel.ads.com",
			"deep.pixel.ads.com",
			"tracker.net",     // 被同域 NXDOMAIN 覆盖
			"sub.tracker.net", // 被父域 NXDOMAIN 覆盖
			"notads.com",      // 标签边界不同：不能被 ads.com 剪掉
		},
		Whitelist: []string{
			"safe.com",
			"sub.safe.com",
		},
	})

	view := engine.View()
	if view.NXDomain != 2 {
		t.Fatalf("view.NXDomain = %d, want 2 (tracker.net, nottracker.net)", view.NXDomain)
	}
	if view.ZeroAddress != 2 {
		t.Fatalf("view.ZeroAddress = %d, want 2 (ads.com, notads.com)", view.ZeroAddress)
	}
	if view.Whitelist != 1 {
		t.Fatalf("view.Whitelist = %d, want 1 (safe.com)", view.Whitelist)
	}
	if view.Pruned != 7 {
		t.Fatalf("view.Pruned = %d, want 7 redundant entries pruned", view.Pruned)
	}

	// 验证标签边界与裁决完全准确。
	cases := []struct {
		query string
		want  Action
	}{
		{"b.a.tracker.net", ActionNXDomain},
		{"nottracker.net", ActionNXDomain},
		{"sub.tracker.net", ActionNXDomain},
		{"deep.pixel.ads.com", ActionZeroAddress},
		{"notads.com", ActionZeroAddress},
		{"sub.safe.com", ActionNone},
		{"other.org", ActionNone},
	}
	for _, tc := range cases {
		if got := engine.Check(tc.query); got != tc.want {
			t.Fatalf("Check(%q) = %v, want %v", tc.query, got, tc.want)
		}
	}
}

// TestEnginePruningDifferentialMatchesReferenceOracle 差分测试：在随机生成的
// 重叠父子域名集合上，验证剪枝+紧凑 Arena 引擎与未剪枝朴素参考实现在所有查询上
// 裁决 100% 一致（#189）。
func TestEnginePruningDifferentialMatchesReferenceOracle(t *testing.T) {
	rng := rand.New(rand.NewSource(189))
	bases := []string{"example.com", "notexample.com", "tracker.net", "ads.io", "cdn.org"}
	prefixes := []string{"", "a.", "b.", "x.a.", "y.b.", "sub.x.a.", "deep.sub.x.a."}

	allCandidates := make([]string, 0, len(bases)*len(prefixes))
	for _, b := range bases {
		for _, p := range prefixes {
			allCandidates = append(allCandidates, p+b)
		}
	}

	naiveMatches := func(list []string, query string) bool {
		q := canonicalQueryName(query)
		for _, raw := range list {
			rule, ok := canonicalRuleDomain(raw)
			if !ok {
				continue
			}
			if q == rule || strings.HasSuffix(q, "."+rule) {
				return true
			}
		}
		return false
	}

	naiveEval := func(rules Rules, query string) (Action, Reason) {
		if naiveMatches(rules.Whitelist, query) {
			return ActionNone, ReasonWhitelist
		}
		if len(rules.NXDomain) == 0 && len(rules.ZeroAddress) == 0 && len(rules.CustomBlocks) == 0 {
			return ActionNone, ReasonNoMatch
		}
		if naiveMatches(rules.NXDomain, query) {
			return ActionNXDomain, ReasonNXDomain
		}
		if naiveMatches(rules.ZeroAddress, query) || naiveMatches(rules.CustomBlocks, query) {
			return ActionZeroAddress, ReasonZeroAddress
		}
		return ActionNone, ReasonNoMatch
	}

	pickSubset := func(maxN int) []string {
		n := rng.Intn(maxN + 1)
		out := make([]string, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, allCandidates[rng.Intn(len(allCandidates))])
		}
		return out
	}

	for round := 0; round < 60; round++ {
		rules := Rules{
			ZeroAddress:  pickSubset(18),
			NXDomain:     pickSubset(12),
			CustomBlocks: pickSubset(6),
			Whitelist:    pickSubset(6),
		}
		engine := newEnabledEngine(rules)
		for _, query := range allCandidates {
			wantAction, wantReason := naiveEval(rules, query)
			got := engine.Explain(query)
			if got.Action != wantAction || got.Reason != wantReason {
				t.Fatalf("round %d query %q: engine=(%v, %v, rule=%q) != naive=(%v, %v); rules=%+v",
					round, query, got.Action, got.Reason, got.MatchedRule, wantAction, wantReason, rules)
			}
		}
	}
}
