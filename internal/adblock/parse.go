package adblock

import (
	"fmt"
	"strings"

	"github.com/igevin/mHost-go/internal/hostsfile"
)

// blocklist 解析的两条规矩：
//
//  1. 格式由来源显式声明（hosts / domains），**不做运行时嗅探**。嗅探会
//     产生「0 条规则但没有报错」的静默失败（源项目 issue #213）；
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

// ParseHostsBlocklist 解析经典 hosts 语法的 blocklist：
//
//	0.0.0.0 ads.example.com
//	127.0.0.1 tracker.example.com other.example.com # 行内注释
//
// 逐行语义与 internal/hostsfile 完全一致（同一套 parseLine）：注释行、空白
// 行、行内注释、多个域名一行、非法 IP 与非法域名的分类都一样。hosts 解析器
// 只管「这一行是不是一条合法规则」，行首的 IP 是 0.0.0.0 还是 127.0.0.1 不
// 影响结果 —— 命中后怎么应答由来源的 Response 决定。
func ParseHostsBlocklist(content string) ParseResult {
	parsed := hostsfile.ParseRules(content)
	domains := make([]string, 0, len(parsed.Rules))
	for _, rule := range parsed.Rules {
		if !rule.Enabled {
			continue
		}
		for _, domain := range rule.Domains {
			domains = append(domains, strings.ToLower(domain))
		}
	}
	return ParseResult{Domains: domains, ErrorCount: len(parsed.Errors)}
}

// ParseDomainsBlocklist 解析「一行一个裸域名」的 blocklist（anti-AD 的
// domains 版、oisd、Peter Lowe 的列表等）。
//
// 先去掉行内注释（`#` 之后的部分；`#` 不是合法域名字符，截掉是安全的），
// 再走 NormalizeDomain 校验：非法行计数，不静默保留。
func ParseDomainsBlocklist(content string) ParseResult {
	var domains []string
	errorCount := 0
	for _, line := range strings.Split(content, "\n") {
		candidate := line
		if sharp := strings.IndexByte(candidate, '#'); sharp >= 0 {
			candidate = candidate[:sharp]
		}
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		domain, err := NormalizeDomain(candidate)
		if err != nil {
			errorCount++
			continue
		}
		domains = append(domains, domain)
	}
	return ParseResult{Domains: domains, ErrorCount: errorCount}
}

// ParseWarning 判断一次解析是否值得给用户一个警告，返回警告文字（没有
// 警告时返回空字符串）。
//
// 警告是给界面放进来源的 last_error 的：规则**已经生效**，这条只是提醒
// 「可能格式选错了」。
//
// 除了源项目的阈值（失败行 ≥ 10 且占比够高），还有一条：**一条规则都没
// 解析出来、却有解析失败的行**。这种情况永远不是「订阅里夹了几行垃圾」，
// 它就是格式选错了（domains 列表喂给 hosts 解析器的典型症状）。抓取层对
// 这种情况本来就会直接判失败（见 refresher），这里再兜一层，是为了让任何
// 拿到 ParseResult 的调用方都不至于把它当成正常结果。
func ParseWarning(result ParseResult) string {
	nothingParsed := len(result.Domains) == 0 && result.ErrorCount > 0
	aboveThreshold := result.ErrorCount >= ParseErrorWarnMin &&
		result.ErrorCount > len(result.Domains)/ParseErrorWarnRatioDen
	if !nothingParsed && !aboveThreshold {
		return ""
	}
	return fmt.Sprintf(
		"%d lines failed to parse (%d rules kept); if this looks wrong, check the source format setting (hosts vs domains)",
		result.ErrorCount, len(result.Domains),
	)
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
