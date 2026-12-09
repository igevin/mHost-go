package adblock

import (
	"fmt"
	"strings"

	"github.com/igevin/mHost-go/internal/hostsfile"
)

// blocklist 解析的三条规矩：
//
//  1. 格式由来源声明（hosts / domains），**落盘的值也只有这两个**。探测是
//     行为而不是第三个取值：声明的格式读不顺时才改用另一种并回写（见
//     ParseBlocklistDetecting）。它不是源项目 issue #213 修的那种静默嗅探
//     —— 两个解析器互斥，读不顺只会是「0 条规则」或「少读一大片」，前者是
//     硬失败，后者会报出少读了多少条；
//  2. 解析不了的行要**计数**，不能悄悄丢掉。计数到阈值就给用户一个可见的
//     警告（见 ParseWarning），「0 条规则 + 有错误行」在抓取层直接算失败
//     （见 refresher）。
//
// 缓存（adblock-cache/{id}.txt）永远是规范化的 hosts 文本（RenderCache），
// 与来源声明的格式无关 —— 源项目也是这么做的。这样读缓存只需要一个解析
// 器，两个应用共用一份缓存时读法一致。

// 解析警告的阈值，与源项目一致（PARSE_ERROR_WARN_MIN /
// PARSE_ERROR_WARN_RATIO_DEN）：失败行 ≥ 10，且失败行 > 保留规则数 / 20。
//
// 为什么两个条件：订阅里夹几行怪东西很常见（广告商故意塞垃圾行），失败
// 行少的时候不该打扰用户；失败行占比高才说明**格式可能选错了**。
const (
	ParseErrorWarnMin      = 10
	ParseErrorWarnRatioDen = 20
)

// ParseResult 是一次 blocklist 解析的结果。
type ParseResult struct {
	// Domains 是解析出的域名，已转小写，按出现顺序（可能有重复；去重是
	// 匹配引擎的事，规则数按解析出的行数算，与源项目一致）。
	Domains []string
	// ErrorCount 是解析失败的非注释行数。
	ErrorCount int
	// OtherFormatRules 是**另一种**格式的解析器能读出、而这次解析没有读出的
	// 规则数（差集：两边都读到的域名不算；只有 ParseBlocklistDetecting /
	// DetectFormat 会填）。
	//
	// 为什么需要它：混合列表（少数几行是另一种格式）会静默少拦规则 ——
	// 另一格式的行变成错误行，而错误行低于阈值时不会告警。被丢掉的那部分
	// 必须能让用户看见（#147 review）。
	OtherFormatRules int
}

// ParseBlocklist 按声明的格式解析 blocklist。
//
// 不认识的格式是错误，不猜：猜错就是「0 条规则 + 无提示」。
func ParseBlocklist(content string, format Format) (ParseResult, error) {
	switch format {
	case FormatHosts:
		return ParseHostsBlocklist(content), nil
	case FormatDomains:
		return ParseDomainsBlocklist(content), nil
	default:
		return ParseResult{}, fmt.Errorf("unknown blocklist format %q", format)
	}
}

// ParseBlocklistDetecting 按声明的格式解析；声明的格式读不顺（有错误行）时
// 探测另一种格式，读出的规则更多就改用它，并返回**实际用的格式**（#147）。
//
// 为什么可以探测：两个解析器**互斥** —— 裸域名行喂给 hosts 解析器是错误行
// （首字段不是 IP），hosts 行喂给 domains 解析器也是错误行（带空格）。所以
// 「读不顺」只会是「0 条规则」或「少读一大片」：前者照旧是硬失败（见
// refresher），后者由 OtherFormatRules 报出来。探测不会把读不出来的内容变成
// 「看起来正常」（源项目 issue #213 修的就是那种静默失败）。
//
// 返回的格式由调用方回写进来源：落盘的值只能是 hosts / domains。
//
// 代价：只有声明的格式读出了错误行时才会解析第二遍。
func ParseBlocklistDetecting(content string, declared Format) (ParseResult, Format, error) {
	parsed, err := ParseBlocklist(content, declared)
	if err != nil {
		return ParseResult{}, declared, err
	}
	if parsed.ErrorCount == 0 {
		return parsed, declared, nil
	}
	var other Format
	switch declared {
	case FormatHosts:
		other = FormatDomains
	case FormatDomains:
		other = FormatHosts
	default:
		return parsed, declared, nil
	}
	alternative, err := ParseBlocklist(content, other)
	if err != nil {
		return parsed, declared, nil
	}
	if len(alternative.Domains) > len(parsed.Domains) {
		// 声明的格式读不顺、另一种格式读得更多：改用它，少读的那部分报出来。
		alternative.OtherFormatRules = droppedRules(alternative.Domains, parsed.Domains)
		return alternative, other, nil
	}
	parsed.OtherFormatRules = droppedRules(parsed.Domains, alternative.Domains)
	return parsed, declared, nil
}

// droppedRules 数出 other 里**不在** kept 里的域名个数。
//
// 「少读」必须是差集而不是 other 的总数：同一个域名同时以 hosts 行和裸域名
// 行出现时，它其实已经被读到了，不该报成「没读」（#147 review）。
func droppedRules(kept, other []string) int {
	if len(other) == 0 {
		return 0
	}
	present := make(map[string]struct{}, len(kept))
	for _, domain := range kept {
		present[domain] = struct{}{}
	}
	dropped := 0
	for _, domain := range other {
		if _, ok := present[domain]; !ok {
			dropped++
		}
	}
	return dropped
}

// DetectFormat 在 hosts 与 domains 两个解析器之间无条件挑一个，并返回它的
// 解析结果（#147）。
//
// **抓取路径不用它**，用的是 ParseBlocklistDetecting（先按声明的格式解析，
// 读不顺才试另一种）。两者的选法不同：这里是无条件比（规则多的胜出；打平
// 时错误行少的胜出；再打平固定选 hosts），那里是「另一种读出的规则**严格
// 更多**才换，打平保留声明的格式」。留着这个函数是因为它把「整份内容用两
// 个解析器各读一遍」的探测语义写在一处，测试也用它钉住确定性；生产代码请
// 用 ParseBlocklistDetecting。
//
// 代价：整份内容会被解析两遍，两份结果短暂同时在内存里（上限 50 万条、
// 绝对上限 200 万条）。
func DetectFormat(content string) (Format, ParseResult) {
	asHosts := ParseHostsBlocklist(content)
	asDomains := ParseDomainsBlocklist(content)
	// 落选的那个解析器读出、而胜出的这个没读到的规则数要报出来：混合列表会
	// 静默少拦。
	asHosts.OtherFormatRules = droppedRules(asHosts.Domains, asDomains.Domains)
	asDomains.OtherFormatRules = droppedRules(asDomains.Domains, asHosts.Domains)
	switch {
	case len(asDomains.Domains) > len(asHosts.Domains):
		return FormatDomains, asDomains
	case len(asHosts.Domains) > len(asDomains.Domains):
		return FormatHosts, asHosts
	case asDomains.ErrorCount < asHosts.ErrorCount:
		return FormatDomains, asDomains
	default:
		return FormatHosts, asHosts
	}
}

// ParseHostsBlocklist 解析经典 hosts 语法的 blocklist：
//
//	0.0.0.0 ads.example.com
//	127.0.0.1 tracker.example.com other.example.com # 行内注释
//
// 逐行语义与 internal/hostsfile 完全一致（同一套 parseLine）：注释行、空白
// 行、行内注释、多个域名一行、非法 IP 与非法域名的分类都一样。hosts 解析器
// 只管「这一行是不是一条合法规则」，行首的 IP 是 0.0.0.0 还是 127.0.0.1 不
// 影响结果 —— 命中后怎么应答由来源的 Response 决定。
//
// **域名再过一遍 NormalizeDomain**：hosts 解析器只查字符集与标签形态，不查
// 长度；读缓存的 parseCanonicalCache 按 RFC 1123 查（标签 ≤ 63、整体 ≤ 253）。
// 两侧口径不一致时，超长域名会被写进缓存、读回时整行丢掉 —— 界面上写着
// 「N rules」，实际少拦一条（#139）。这里统一成读回侧的口径：非法域名所在
// 的**整行**算一个错误、不产出域名（与缓存读取器一致）。
func ParseHostsBlocklist(content string) ParseResult {
	parsed := hostsfile.ParseRules(content)
	domains := make([]string, 0, len(parsed.Rules))
	errorCount := len(parsed.Errors)
	for _, rule := range parsed.Rules {
		if !rule.Enabled {
			continue
		}
		normalized := make([]string, 0, len(rule.Domains))
		valid := true
		for _, domain := range rule.Domains {
			checked, err := NormalizeDomain(domain)
			if err != nil {
				valid = false
				break
			}
			normalized = append(normalized, checked)
		}
		if !valid {
			errorCount++
			continue
		}
		domains = append(domains, normalized...)
	}
	return ParseResult{Domains: domains, ErrorCount: errorCount}
}

// ParseDomainsBlocklist 解析「一行一个域名」的 blocklist（裸域名列表如
// anti-AD domains / Peter Lowe，以及主流 Adblock DNS 语法如 OISD / HaGeZi /
// AdGuard DNS Filter 的 `||example.com^` 与 `!` 注释，#185）。
//
// 兼容与安全边界：
//   - 注释行：`#`、`!` 开头与 `[Adblock ...]` 元数据头忽略不计错；
//   - 纯域名 Adblock 规则：`||domain^`（及无范围收窄的 `||domain^$important`）
//     语义上与本引擎的标签边界后缀匹配完全一致；
//   - 本源例外规则：`@@||domain^` 按标签边界后缀剔除本列表内该域名及其所有
//     子域（因为缓存格式与原版 mHost 互通，仅存屏蔽域名列表，故若同列表存在
//     其父域屏蔽规则，子域放行需通过用户白名单配置）；
//   - 浏览器级规则：元素隐藏（`##` / `#@#` / `#?#` / `#$#` / `#%#`）、路径规则
//     （`||example.com/ad.js`）、条件修饰符（`$third-party` / `$domain=...` 等）、
//     正则与通配符一律不截断吸收，计入 ErrorCount 以便超阈值时告警。
func ParseDomainsBlocklist(content string) ParseResult {
	var domains []string
	var exceptions map[string]struct{}
	errorCount := 0
	for _, line := range strings.Split(content, "\n") {
		candidate := strings.TrimSpace(line)
		if candidate == "" {
			continue
		}
		if candidate[0] == '#' || candidate[0] == '!' || isAdblockHeaderLine(candidate) {
			continue
		}
		// 元素隐藏规则（example.com##.ad 等）必须在剥离行内注释前拦截：
		// 直接按 '#' 截断会把整个站点域名误解析为封禁规则。
		if isCosmeticRule(candidate) {
			errorCount++
			continue
		}
		if idx := inlineHashCommentIndex(candidate); idx >= 0 {
			candidate = strings.TrimSpace(candidate[:idx])
			if candidate == "" {
				continue
			}
		}

		if strings.HasPrefix(candidate, "@@") {
			domain, ok := parseAdblockDomainRule(candidate[2:])
			if !ok {
				errorCount++
				continue
			}
			if exceptions == nil {
				exceptions = make(map[string]struct{})
			}
			exceptions[domain] = struct{}{}
			continue
		}
		if strings.HasPrefix(candidate, "||") {
			domain, ok := parseAdblockDomainRule(candidate)
			if !ok {
				errorCount++
				continue
			}
			domains = append(domains, domain)
			continue
		}

		domain, err := NormalizeDomain(candidate)
		if err != nil {
			errorCount++
			continue
		}
		domains = append(domains, domain)
	}
	if len(exceptions) > 0 && len(domains) > 0 {
		filtered := domains[:0]
		for _, domain := range domains {
			if matchesDomainSuffixSet(domain, exceptions) {
				continue
			}
			filtered = append(filtered, domain)
		}
		domains = filtered
	}
	return ParseResult{Domains: domains, ErrorCount: errorCount}
}

// matchesDomainSuffixSet 判断 domain 自身或其任意父域（按标签边界）是否在集合中。
func matchesDomainSuffixSet(domain string, set map[string]struct{}) bool {
	for {
		if _, ok := set[domain]; ok {
			return true
		}
		dot := strings.IndexByte(domain, '.')
		if dot < 0 {
			return false
		}
		domain = domain[dot+1:]
		if domain == "" {
			return false
		}
	}
}

// isAdblockHeaderLine 判断是否为 `[Adblock Plus 2.0]` 这类列表头部声明。
func isAdblockHeaderLine(line string) bool {
	if len(line) < 9 || line[0] != '[' || line[len(line)-1] != ']' {
		return false
	}
	return strings.HasPrefix(strings.ToLower(line[1:len(line)-1]), "adblock")
}

// isCosmeticRule 判断是否为浏览器元素隐藏 / 脚本注入类规则。
func isCosmeticRule(line string) bool {
	return strings.Contains(line, "##") ||
		strings.Contains(line, "#@#") ||
		strings.Contains(line, "#?#") ||
		strings.Contains(line, "#$#") ||
		strings.Contains(line, "#%#")
}

// inlineHashCommentIndex 找到跟在空白后面的 '#' 行内注释起始位置。
func inlineHashCommentIndex(line string) int {
	for i := 1; i < len(line); i++ {
		if line[i] == '#' && (line[i-1] == ' ' || line[i-1] == '\t') {
			return i
		}
	}
	return -1
}

// parseAdblockDomainRule 解析纯域名级 Adblock DNS 规则：`||example.com^`
// 或 `||example.com^$important`。带路径、通配符或条件修饰符的规则一律拒绝。
func parseAdblockDomainRule(raw string) (string, bool) {
	if !strings.HasPrefix(raw, "||") {
		return "", false
	}
	rest := raw[2:]
	caret := strings.IndexByte(rest, '^')
	if caret <= 0 {
		return "", false
	}
	domainPart := rest[:caret]
	tail := strings.TrimSpace(rest[caret+1:])
	if tail != "" && !strings.EqualFold(tail, "$important") {
		return "", false
	}
	domain, err := NormalizeDomain(domainPart)
	if err != nil {
		return "", false
	}
	return domain, true
}

// ParseWarning 判断一次解析是否值得给用户一个警告，返回警告文字（没有
// 警告时返回空字符串）。
//
// 警告是给界面放进来源的 last_error 的：规则**已经生效**，这条只是提醒。
//
// 三种情况会给警告：
//
//  1. 源项目的阈值（失败行 ≥ 10 且占比够高）；
//  2. **一条规则都没解析出来、却有解析失败的行**。这种情况永远不是「订阅
//     里夹了几行垃圾」，它就是格式不对。抓取层对这种情况本来就会直接判
//     失败（见 refresher），这里再兜一层，是为了让任何拿到 ParseResult 的
//     调用方都不至于把它当成正常结果；
//  3. **另一种格式的解析器本来能读出规则，而这次没读**（混合列表）。这
//     些行不是垃圾，是用户想拦的域名 —— 错误行数量可能远低于阈值，但不能
//     因为「少」就悄悄少拦。
func ParseWarning(result ParseResult) string {
	nothingParsed := len(result.Domains) == 0 && result.ErrorCount > 0
	aboveThreshold := result.ErrorCount >= ParseErrorWarnMin &&
		result.ErrorCount > len(result.Domains)/ParseErrorWarnRatioDen
	mixed := result.OtherFormatRules > 0
	if !nothingParsed && !aboveThreshold && !mixed {
		return ""
	}
	var parts []string
	if mixed {
		if result.OtherFormatRules == 1 {
			parts = append(parts,
				"1 rule is written in the other format (hosts file vs one domain per line) and was not read")
		} else {
			parts = append(parts, fmt.Sprintf(
				"%d rules are written in the other format (hosts file vs one domain per line) and were not read",
				result.OtherFormatRules,
			))
		}
	}
	if nothingParsed || aboveThreshold {
		parts = append(parts, fmt.Sprintf(
			"%d lines failed to parse (%d rules kept); the list may mix formats (hosts file vs one domain per line) or use a syntax this app cannot read",
			result.ErrorCount, len(result.Domains),
		))
	}
	return strings.Join(parts, "; ")
}

// verifyCacheRoundTrip 自检：这些域名写进缓存之后，读回来必须一字不差。
//
// 抓取侧与读回侧是两套解析器，任何一侧的口径变了都可能造成「抓到了、写了
// 缓存、读回来少几条」的静默丢失。刷新器在写缓存**之前**过这一关：过不了
// 就让这次刷新失败（缓存保持原样），而不是写一份自己读不回来的缓存。
func verifyCacheRoundTrip(domains []string) error {
	if len(domains) == 0 {
		return nil
	}
	readBack := parseCanonicalCache(RenderCache(domains))
	if readBack.ErrorCount > 0 {
		return fmt.Errorf(
			"the rules could not be written to the cache in a form this app can read back: %d of %d lines would be dropped",
			readBack.ErrorCount, len(domains),
		)
	}
	if len(readBack.Domains) != len(domains) {
		return fmt.Errorf(
			"the rules could not be written to the cache in a form this app can read back: wrote %d rules, would read %d",
			len(domains), len(readBack.Domains),
		)
	}
	for index := range domains {
		if readBack.Domains[index] != domains[index] {
			return fmt.Errorf(
				"the rules could not be written to the cache in a form this app can read back: rule %d would read back as %q",
				index, readBack.Domains[index],
			)
		}
	}
	return nil
}

// RenderCache 把域名列表写成规范化的 hosts 文本（缓存文件的全部内容）。
//
// 字节上与源项目一致：每行 `0.0.0.0 <域名>`，行间用 \n 分隔，**结尾没有
// 换行**。两个应用共用一个存储目录时，同一个缓存文件两边读出来的规则一样。
func RenderCache(domains []string) string {
	if len(domains) == 0 {
		return ""
	}
	var builder strings.Builder
	for index, domain := range domains {
		if index > 0 {
			builder.WriteString("\n")
		}
		builder.WriteString("0.0.0.0 ")
		builder.WriteString(domain)
	}
	return builder.String()
}
