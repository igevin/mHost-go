package adblock

import (
	"strings"
	"testing"
)

// blocklist 的解析必须**不静默**：格式选错、行解析不了，都要有可见的
// 后果（源项目 issue #213：domains 格式的列表喂给 hosts 解析器，会得到
// 「0 条规则、没有任何报错」—— 广告屏蔽看起来开着，其实一条都没拦）。
//
// 格式由用户在添加来源时显式选择，这里不做运行时嗅探。

func TestParseHostsBlocklist(t *testing.T) {
	content := `# anti-AD hosts
0.0.0.0 ads.example.com
127.0.0.1 tracker.example.com
0.0.0.0 a.example.com b.example.com
0.0.0.0 inline.example.com # comment

::1 ipv6.example.com
`
	result := ParseHostsBlocklist(content)
	want := []string{
		"ads.example.com", "tracker.example.com",
		"a.example.com", "b.example.com",
		"inline.example.com", "ipv6.example.com",
	}
	if len(result.Domains) != len(want) {
		t.Fatalf("domains = %v, want %v", result.Domains, want)
	}
	for index, domain := range want {
		if result.Domains[index] != domain {
			t.Fatalf("domains = %v, want %v", result.Domains, want)
		}
	}
	if result.ErrorCount != 0 {
		t.Fatalf("error count = %d, want 0", result.ErrorCount)
	}
}

func TestParseHostsBlocklistCountsBadLines(t *testing.T) {
	content := `0.0.0.0 good.example.com
this is not a hosts line
999.1.1.1 bad-ip.example.com
0.0.0.0 not_a_domain
0.0.0.0 also-good.example.com
`
	result := ParseHostsBlocklist(content)
	if len(result.Domains) != 2 {
		t.Fatalf("domains = %v, want the two valid rules", result.Domains)
	}
	if result.ErrorCount != 3 {
		t.Fatalf("error count = %d, want 3 (malformed, invalid ip, invalid domain)", result.ErrorCount)
	}
}

func TestParseHostsBlocklistLowercasesDomains(t *testing.T) {
	result := ParseHostsBlocklist("0.0.0.0 MiXed.ExAmPlE.com\n")
	if len(result.Domains) != 1 || result.Domains[0] != "mixed.example.com" {
		t.Fatalf("domains = %v", result.Domains)
	}
}

func TestParseDomainsBlocklist(t *testing.T) {
	content := `# anti-AD domains
ads.example.com
tracker.example.com

inline.example.com # trailing comment
  spaced.example.com
`
	result := ParseDomainsBlocklist(content)
	want := []string{"ads.example.com", "tracker.example.com", "inline.example.com", "spaced.example.com"}
	if len(result.Domains) != len(want) {
		t.Fatalf("domains = %v, want %v", result.Domains, want)
	}
	for index, domain := range want {
		if result.Domains[index] != domain {
			t.Fatalf("domains = %v, want %v", result.Domains, want)
		}
	}
	if result.ErrorCount != 0 {
		t.Fatalf("error count = %d, want 0", result.ErrorCount)
	}
}

func TestParseDomainsBlocklistCountsBadLines(t *testing.T) {
	content := `good.example.com
*.wildcard.example.com
not a domain
https://example.com/path
bad..example.com
also-good.example.com
`
	result := ParseDomainsBlocklist(content)
	if len(result.Domains) != 2 {
		t.Fatalf("domains = %v, want the two valid domains", result.Domains)
	}
	if result.ErrorCount != 4 {
		t.Fatalf("error count = %d, want 4", result.ErrorCount)
	}
}

// TestWrongFormatIsVisible 格式选错时必须看得出来：hosts 解析器读 domains
// 列表 → 0 条规则 + 一堆错误行；反过来也一样。
func TestWrongFormatIsVisible(t *testing.T) {
	domainsList := "ads.example.com\ntracker.example.com\nbanner.example.com\n"
	asHosts := ParseHostsBlocklist(domainsList)
	if len(asHosts.Domains) != 0 {
		t.Fatalf("hosts parser on a domains list = %v, want no rules", asHosts.Domains)
	}
	if asHosts.ErrorCount != 3 {
		t.Fatalf("error count = %d, want every line to be counted", asHosts.ErrorCount)
	}
	if ParseWarning(asHosts) == "" {
		t.Fatal("a wrong format must produce a visible warning")
	}

	hostsList := "0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com\n"
	asDomains := ParseDomainsBlocklist(hostsList)
	if len(asDomains.Domains) != 0 {
		t.Fatalf("domains parser on a hosts list = %v, want no rules", asDomains.Domains)
	}
	if asDomains.ErrorCount != 2 {
		t.Fatalf("error count = %d, want every line to be counted", asDomains.ErrorCount)
	}
	if ParseWarning(asDomains) == "" {
		t.Fatal("a wrong format must produce a visible warning")
	}
}

// TestParseWarningThreshold 警告阈值与源项目一致：失败行 ≥ 10 且失败行 >
// 保留规则数 / 20。低于阈值不打扰用户（订阅里夹几行怪东西很常见）。
func TestParseWarningThreshold(t *testing.T) {
	tests := []struct {
		name        string
		kept        int
		failed      int
		wantWarning bool
	}{
		{name: "clean", kept: 1000, failed: 0, wantWarning: false},
		{name: "a few bad lines", kept: 1000, failed: 3, wantWarning: false},
		{name: "nine bad lines", kept: 1000, failed: 9, wantWarning: false},
		{name: "ten bad lines among many rules", kept: 1000, failed: 10, wantWarning: false},
		{name: "ten bad lines among few rules", kept: 100, failed: 10, wantWarning: true},
		{name: "half the lines are bad", kept: 10, failed: 10, wantWarning: true},
		{name: "no rules at all", kept: 0, failed: 1, wantWarning: true},
		{name: "no rules and no errors", kept: 0, failed: 0, wantWarning: false},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			result := ParseResult{
				Domains:    make([]string, testCase.kept),
				ErrorCount: testCase.failed,
			}
			warning := ParseWarning(result)
			if testCase.wantWarning && warning == "" {
				t.Fatalf("kept=%d failed=%d: want a warning", testCase.kept, testCase.failed)
			}
			if !testCase.wantWarning && warning != "" {
				t.Fatalf("kept=%d failed=%d: want no warning, got %q", testCase.kept, testCase.failed, warning)
			}
			if warning != "" && !strings.Contains(warning, "format") {
				t.Fatalf("the warning should point at the format setting: %q", warning)
			}
		})
	}
}

// TestRenderCacheIsCanonicalHostsText 缓存写成规范化的 hosts 文本：源项目
// 也是这么写的（抓到的内容重新序列化成 `0.0.0.0 <域名>`），这样缓存文件
// 跟来源声明的格式无关，两个应用读同一个缓存用的是同一个解析器。
func TestRenderCacheIsCanonicalHostsText(t *testing.T) {
	got := RenderCache([]string{"ads.example.com", "tracker.example.com"})
	want := "0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com"
	if got != want {
		t.Fatalf("cache = %q, want %q", got, want)
	}
	if strings.HasSuffix(got, "\n") {
		t.Fatal("the cache must not end with a newline (byte-identical to the source project)")
	}
	if RenderCache(nil) != "" {
		t.Fatalf("empty cache = %q, want an empty string", RenderCache(nil))
	}
}

// TestCacheIsAlwaysParsedAsHosts 缓存永远是 hosts 文本：用声明的格式去读
// 缓存会读不出来 —— 所以引擎读缓存必须固定走 hosts 解析器。
func TestCacheIsAlwaysParsedAsHosts(t *testing.T) {
	cache := RenderCache([]string{"ads.example.com", "tracker.example.com"})
	result := ParseHostsBlocklist(cache)
	if len(result.Domains) != 2 || result.ErrorCount != 0 {
		t.Fatalf("domains = %v, errors = %d", result.Domains, result.ErrorCount)
	}
}

// TestParseBlocklistSelectsTheParser 格式决定解析器；不认识的格式是错误，
// 不猜。
func TestParseBlocklistSelectsTheParser(t *testing.T) {
	hosts := "0.0.0.0 ads.example.com\n"
	domains := "ads.example.com\n"
	if result, err := ParseBlocklist(hosts, FormatHosts); err != nil || len(result.Domains) != 1 {
		t.Fatalf("hosts: %v %v", result, err)
	}
	if result, err := ParseBlocklist(domains, FormatDomains); err != nil || len(result.Domains) != 1 {
		t.Fatalf("domains: %v %v", result, err)
	}
	if _, err := ParseBlocklist(hosts, Format("rpz")); err == nil {
		t.Fatal("an unknown format must be an error, not a guess")
	}
	if _, err := ParseBlocklist(hosts, Format("")); err == nil {
		t.Fatal("an empty format must be an error, not a guess")
	}
}

// TestParseHostsBlocklistIgnoresDisabledRules 被注释掉的规则不算规则。
func TestParseHostsBlocklistIgnoresDisabledRules(t *testing.T) {
	result := ParseHostsBlocklist("# 0.0.0.0 commented.example.com\n0.0.0.0 live.example.com\n")
	if len(result.Domains) != 1 || result.Domains[0] != "live.example.com" {
		t.Fatalf("domains = %v", result.Domains)
	}
}

// —— 抓取侧与读回侧的域名校验必须同一口径（#139）——

// TestParseHostsBlocklistRejectsOverLongLabels 抓取侧以前只查字符集与标签
// 形态、不查长度：超长标签被写进缓存，读回时被判坏行整行丢掉 —— 规则
// 静默消失（#139）。
func TestParseHostsBlocklistRejectsOverLongLabels(t *testing.T) {
	input := "0.0.0.0 " + strings.Repeat("a", 64) + ".example.com\n0.0.0.0 normal.example.com\n"
	result := ParseHostsBlocklist(input)
	if result.ErrorCount != 1 {
		t.Fatalf("error count = %d, want 1", result.ErrorCount)
	}
	if len(result.Domains) != 1 || result.Domains[0] != "normal.example.com" {
		t.Fatalf("domains = %v, want only the valid one", result.Domains)
	}
}

// TestParseHostsBlocklistRejectsOverLongDomains 整体超过 253 字符同样算坏行。
func TestParseHostsBlocklistRejectsOverLongDomains(t *testing.T) {
	label := strings.Repeat("a", 60)
	domain := strings.Join([]string{label, label, label, label, "example.com"}, ".")
	if len(domain) <= MaxDomainLength {
		t.Fatalf("test setup: domain length = %d, want more than %d", len(domain), MaxDomainLength)
	}
	result := ParseHostsBlocklist("0.0.0.0 " + domain + "\n")
	if result.ErrorCount != 1 || len(result.Domains) != 0 {
		t.Fatalf("result = %+v, want one bad line and no domains", result)
	}
}

// TestParseHostsBlocklistDropsTheWholeLineWithABadDomain 一行里任何一个域名
// 非法，整行算错、不产出域名 —— 与缓存读取器一致。
func TestParseHostsBlocklistDropsTheWholeLineWithABadDomain(t *testing.T) {
	input := "0.0.0.0 good.example.com " + strings.Repeat("b", 64) + ".example.com\n"
	result := ParseHostsBlocklist(input)
	if result.ErrorCount != 1 || len(result.Domains) != 0 {
		t.Fatalf("result = %+v, want one bad line and no domains", result)
	}
}

// TestFetchedRulesAlwaysSurviveTheCacheRoundTrip 抓取解析出的每一条规则，写进
// 缓存再读回来必须一字不差 —— 这是「抓到了但没拦住」这类问题的总闸门。
func TestFetchedRulesAlwaysSurviveTheCacheRoundTrip(t *testing.T) {
	inputs := []string{
		"0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.com\n",
		"0.0.0.0 a.example.com b.example.com\n",
		"127.0.0.1 MiXed.ExAmPlE.com\n",
		"0.0.0.0 xn--bcher-kva.example.com\n",
		"0.0.0.0 " + strings.Repeat("a", 64) + ".example.com\n0.0.0.0 ok.example.com\n",
		"ads.example.com\ntracker.example.com\n",
		"banner.example.com\n" + strings.Repeat("c", 64) + ".example.com\n",
	}
	for _, input := range inputs {
		for _, format := range []Format{FormatHosts, FormatDomains} {
			parsed, err := ParseBlocklist(input, format)
			if err != nil {
				t.Fatalf("ParseBlocklist(%q, %q): %v", input, format, err)
			}
			readBack := parseCanonicalCache(RenderCache(parsed.Domains))
			if readBack.ErrorCount != 0 {
				t.Fatalf("input %q (%s): %d lines could not be read back", input, format, readBack.ErrorCount)
			}
			if len(readBack.Domains) != len(parsed.Domains) {
				t.Fatalf("input %q (%s): wrote %d rules, read back %d", input, format, len(parsed.Domains), len(readBack.Domains))
			}
			for index := range parsed.Domains {
				if readBack.Domains[index] != parsed.Domains[index] {
					t.Fatalf("input %q (%s): rule %d = %q, want %q", input, format, index, readBack.Domains[index], parsed.Domains[index])
				}
			}
		}
	}
}

// TestVerifyCacheRoundTripRejectsRulesTheReaderWouldDrop 刷新器写缓存前的自检：
// 写出去读不回来的规则必须让刷新失败，而不是写进去然后悄悄少拦。
func TestVerifyCacheRoundTripRejectsRulesTheReaderWouldDrop(t *testing.T) {
	err := verifyCacheRoundTrip([]string{"ads.example.com", strings.Repeat("a", 64) + ".example.com"})
	if err == nil {
		t.Fatal("a rule the cache reader would drop must fail the refresh")
	}
	if err := verifyCacheRoundTrip([]string{"ads.example.com", "tracker.example.com"}); err != nil {
		t.Fatalf("valid rules must pass: %v", err)
	}
	// 条数一样但内容不一样也不行：缓存读回来的必须就是写进去的那一条。
	if err := verifyCacheRoundTrip([]string{"ADS.example.com"}); err == nil {
		t.Fatal("a rule that reads back differently must fail the check")
	}
}

// TestParseBlocklistDetectingFallsBackToTheOtherFormat 声明的格式读不顺
// （有错误行）时才探测：读出的规则更多就改用另一种格式，并把实际用的格式
// 返回给调用方回写（#147 review：auto 不能落盘，落盘值只能是 hosts /
// domains）。
func TestParseBlocklistDetectingFallsBackToTheOtherFormat(t *testing.T) {
	// 纯列表：声明的格式读得动，不探测，结果与显式解析一致。
	result, used, err := ParseBlocklistDetecting("0.0.0.0 ads.example.com\n", FormatHosts)
	if err != nil || used != FormatHosts || len(result.Domains) != 1 || result.ErrorCount != 0 {
		t.Fatalf("clean hosts list: %+v used=%q err=%v", result, used, err)
	}
	result, used, err = ParseBlocklistDetecting("ads.example.com\n", FormatDomains)
	if err != nil || used != FormatDomains || len(result.Domains) != 1 {
		t.Fatalf("clean domains list: %+v used=%q err=%v", result, used, err)
	}

	// 声明错了：0 条规则 + 一堆错误行 → 探测改用另一种格式。
	result, used, err = ParseBlocklistDetecting("ads.example.com\ntracker.example.com\n", FormatHosts)
	if err != nil || used != FormatDomains || len(result.Domains) != 2 {
		t.Fatalf("declared hosts on a domains list: %+v used=%q err=%v", result, used, err)
	}
	result, used, err = ParseBlocklistDetecting("0.0.0.0 ads.example.com\n", FormatDomains)
	if err != nil || used != FormatHosts || len(result.Domains) != 1 {
		t.Fatalf("declared domains on a hosts list: %+v used=%q err=%v", result, used, err)
	}

	// 混合列表、大头是另一种格式：改用读得更多的那个，并报出少读的部分。
	result, used, err = ParseBlocklistDetecting(
		"0.0.0.0 a.example.com\nb.example.com\nc.example.com\n", FormatHosts)
	if err != nil || used != FormatDomains || len(result.Domains) != 2 {
		t.Fatalf("mixed list: %+v used=%q err=%v", result, used, err)
	}
	if result.OtherFormatRules != 1 {
		t.Fatalf("other format rules = %d, want the dropped hosts line counted", result.OtherFormatRules)
	}
	if ParseWarning(result) == "" {
		t.Fatal("a mixed list that drops a readable rule must warn")
	}

	// 两种都读不出来：0 条规则 + 错误行，照旧算失败，不会静默通过。
	result, _, err = ParseBlocklistDetecting("!! not a list !!\n", FormatHosts)
	if err != nil {
		t.Fatalf("unreadable content must not be an error here: %v", err)
	}
	if len(result.Domains) != 0 || result.ErrorCount == 0 {
		t.Fatalf("unreadable content = %+v, want 0 rules and counted errors", result)
	}
	if ParseWarning(result) == "" {
		t.Fatal("an unreadable list must still produce a visible warning")
	}

	// 不认识的格式照旧报错，不猜。
	if _, _, err := ParseBlocklistDetecting("0.0.0.0 ads.example.com\n", Format("rpz")); err == nil {
		t.Fatal("an unknown format must be an error")
	}
}

// TestDetectFormatIsDeterministic 探测结果必须确定：同样的内容每次都选同一
// 个解析器，否则同一份列表两次刷新会得到不同的规则数。
func TestDetectFormatIsDeterministic(t *testing.T) {
	// 混合内容：hosts 解析器读出 1 条规则 + 1 个错误行，domains 解析器也是
	// 1 条 + 1 个错误行 —— 打平时固定选 hosts。
	mixed := "0.0.0.0 ads.example.com\ntracker.example.com\n"
	format, result := DetectFormat(mixed)
	if format != FormatHosts {
		t.Fatalf("format = %q, want the documented tie-break (hosts)", format)
	}
	if len(result.Domains) != 1 || result.ErrorCount != 1 {
		t.Fatalf("result = %+v, want the mixed list parsed by the hosts parser", result)
	}
	for i := 0; i < 5; i++ {
		again, _ := DetectFormat(mixed)
		if again != format {
			t.Fatalf("detection is not deterministic: %q then %q", format, again)
		}
	}
	// 规则多的那个解析器胜出。
	if got, _ := DetectFormat("ads.example.com\ntracker.example.com\n0.0.0.0 banner.example.com\n"); got != FormatDomains {
		t.Fatalf("format = %q, want the parser that reads more rules", got)
	}
}

// TestDetectFormatReportsWhatTheOtherParserCouldRead 混合列表（少数几行是
// 另一种格式）会静默少拦规则：探测按规则数选一个解析器，另一格式的行就变成
// 错误行，而错误行低于阈值时不会告警。被丢掉的那部分必须报出来（#147
// review）。
func TestDetectFormatReportsWhatTheOtherParserCouldRead(t *testing.T) {
	mixed := "0.0.0.0 a.example.com\n0.0.0.0 b.example.com\nc.example.com\n"
	format, result := DetectFormat(mixed)
	if format != FormatHosts {
		t.Fatalf("format = %q, want the parser that reads more rules", format)
	}
	if len(result.Domains) != 2 {
		t.Fatalf("domains = %v, want the two hosts lines", result.Domains)
	}
	if result.OtherFormatRules != 1 {
		t.Fatalf("other format rules = %d, want the dropped bare domain counted", result.OtherFormatRules)
	}
	warning := ParseWarning(result)
	if warning == "" {
		t.Fatal("a list that silently drops a readable rule must warn")
	}
	if !strings.Contains(warning, "1 rule is written") {
		t.Fatalf("warning = %q, want it to say how many rules were not read, in the singular", warning)
	}

	// 纯列表不因为这个字段报警。
	_, pure := DetectFormat("0.0.0.0 a.example.com\n")
	if pure.OtherFormatRules != 0 {
		t.Fatalf("other format rules = %d, want 0 for a pure hosts list", pure.OtherFormatRules)
	}
	if ParseWarning(pure) != "" {
		t.Fatalf("warning = %q, want none for a clean list", ParseWarning(pure))
	}
	_, pureDomains := DetectFormat("a.example.com\nb.example.com\n")
	if pureDomains.OtherFormatRules != 0 {
		t.Fatalf("other format rules = %d, want 0 for a pure domains list", pureDomains.OtherFormatRules)
	}
}

// TestDroppedRulesCountsOnlyWhatWasReallyMissed 同一个域名同时以 hosts 行和
// 裸域名行出现时，它其实已经被读到了，不该报成「没读」（#147 review）。
func TestDroppedRulesCountsOnlyWhatWasReallyMissed(t *testing.T) {
	content := "0.0.0.0 a.example.com\na.example.com\n"
	result, used, err := ParseBlocklistDetecting(content, FormatHosts)
	if err != nil || used != FormatHosts {
		t.Fatalf("used = %q err = %v, want the declared format kept", used, err)
	}
	if result.OtherFormatRules != 0 {
		t.Fatalf("other format rules = %d, want 0 — the domain was already read", result.OtherFormatRules)
	}
	if ParseWarning(result) != "" {
		t.Fatalf("warning = %q, want none", ParseWarning(result))
	}
}

// —— Adblock DNS 语法（||domain^、! 注释、[Adblock Plus] 头）与预设源（#185）——

func TestParseAdblockDNSSyntax(t *testing.T) {
	content := `[Adblock Plus 2.0]
! Title: OISD Sample
! Last modified: 2026-12-09
!
||ads.example.com^
||TRACKER.Example.com^$important
||drop-me.example.com^
||sub.drop-me.example.com^
||notdrop-me.example.com^
@@||drop-me.example.com^
bare.example.com # inline comment
`
	result := ParseDomainsBlocklist(content)
	want := []string{"ads.example.com", "tracker.example.com", "notdrop-me.example.com", "bare.example.com"}
	if result.ErrorCount != 0 {
		t.Fatalf("error count = %d, want 0 (domains = %v)", result.ErrorCount, result.Domains)
	}
	if len(result.Domains) != len(want) {
		t.Fatalf("domains = %v, want %v", result.Domains, want)
	}
	for i, domain := range want {
		if result.Domains[i] != domain {
			t.Fatalf("domains = %v, want %v", result.Domains, want)
		}
	}

	// 默认声明 hosts 时，ParseBlocklistDetecting 应自动切到 domains 并保证缓存往返一致。
	detected, used, err := ParseBlocklistDetecting(content, FormatHosts)
	if err != nil {
		t.Fatalf("ParseBlocklistDetecting: %v", err)
	}
	if used != FormatDomains {
		t.Fatalf("used format = %q, want %q", used, FormatDomains)
	}
	if len(detected.Domains) != len(want) || detected.ErrorCount != 0 {
		t.Fatalf("detected = %+v", detected)
	}
	if err := verifyCacheRoundTrip(detected.Domains); err != nil {
		t.Fatalf("verifyCacheRoundTrip: %v", err)
	}
}

func TestParseAdblockDNSRejectsUnsupportedBrowserRules(t *testing.T) {
	// 浏览器级规则（元素隐藏、路径、条件修饰符、正则、通配符）绝不能被截断
	// 成整域封禁，必须计数为错误行以便在占比过高时告警（#185）。
	content := `! browser rules sample
||good.example.com^
example.com##.ad-banner
example.com#@#.ad-banner
example.com#?#.ad-banner
||path.example.com/ads.js
||cond.example.com^$third-party
||scoped.example.com^$domain=news.example.org
||typed.example.com^$dnstype=A
/^ad[0-9]+\.example\.com$/
||*.wildcard.example.com^
@@||cond-allow.example.com^$third-party
`
	result := ParseDomainsBlocklist(content)
	if len(result.Domains) != 1 || result.Domains[0] != "good.example.com" {
		t.Fatalf("domains = %v, want only [good.example.com]", result.Domains)
	}
	if result.ErrorCount != 10 {
		t.Fatalf("error count = %d, want 10 unsupported browser rules counted", result.ErrorCount)
	}
	if ParseWarning(result) == "" {
		t.Fatal("a list dominated by unsupported browser rules must produce a warning")
	}
}

func TestPresetSourcesAreValid(t *testing.T) {
	presets := PresetSources()
	if len(presets) == 0 {
		t.Fatal("PresetSources() must not be empty")
	}
	seenURL := make(map[string]bool, len(presets))
	banned := []string{"blocklist", "snapshot", "trie", "ruleset", "rule set", "adblock.json", "engine", "cache"}
	for _, preset := range presets {
		if strings.TrimSpace(preset.Name) == "" {
			t.Fatalf("preset has empty name: %+v", preset)
		}
		if strings.TrimSpace(preset.Description) == "" {
			t.Fatalf("preset %q has empty description", preset.Name)
		}
		if err := ValidateSourceURL(preset.URL); err != nil {
			t.Fatalf("preset %q invalid URL %q: %v", preset.Name, preset.URL, err)
		}
		if !strings.HasPrefix(preset.URL, "https://") {
			t.Fatalf("preset %q URL %q must use https://", preset.Name, preset.URL)
		}
		if seenURL[preset.URL] {
			t.Fatalf("duplicate preset URL %q", preset.URL)
		}
		seenURL[preset.URL] = true
		if preset.Format != FormatHosts && preset.Format != FormatDomains {
			t.Fatalf("preset %q invalid format %q", preset.Name, preset.Format)
		}
		if preset.Response != ResponseZeroAddress && preset.Response != ResponseNXDomain {
			t.Fatalf("preset %q invalid response %q", preset.Name, preset.Response)
		}
		lowerDesc := strings.ToLower(preset.Description)
		for _, word := range banned {
			if strings.Contains(lowerDesc, word) {
				t.Fatalf("preset %q description %q contains internal jargon %q", preset.Name, preset.Description, word)
			}
		}
	}
}
