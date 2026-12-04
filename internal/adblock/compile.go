package adblock

import (
	"fmt"
	"strings"
)

// CompileRules 按状态与来源缓存编译出引擎要的三套规则。
//
// 只读：状态文件与缓存都不会被它改动。
//
// 与 Refresher 一样**不加锁**：调用方负责串行化对同一个 State 的读写。
//
// 规则来源：每个**启用**的来源的缓存（`adblock-cache/{id}.txt`，规范化的
// hosts 文本）解析出的域名，按来源的 `Response` 分到 0.0.0.0 或 NXDOMAIN
// 两套规则里。白名单来自状态，规范化后使用。
//
// 开关关闭时不装屏蔽规则（省内存：几十万条规则留在内存里没有意义），白名单
// 照常编译 —— 白名单是用户配置，不该因为关着就丢。引擎的开关与规则在
// `Apply` 里一起换，所以「关着」与「没有规则」不会分叉。
//
// 需要用户知道的事都作为 Issue 返回，一条都不静默：
//
//   - 来源 id 不是 UUID（error）：它的缓存路径拼不出来；
//   - 来源没有缓存（warning）：从没抓过，或者缓存被删了 —— 这个来源现在
//     一条规则都没有；
//   - 缓存里一条规则都没有（warning）：刷新不会写出这样的缓存，多半是
//     被手工清空或被别的程序改写；
//   - 缓存里有解析不了的行（warning）：缓存本该是规范化文本，出现坏行说明
//     有人手工改过它；
//   - 来源的应答类型不认识（error）：按「继续拦」兜底成 zero_address；
//   - 白名单条目非法（warning）：其余条目照常生效。
func CompileRules(store *Store, state State) (Rules, []Issue) {
	if store == nil {
		return Rules{}, []Issue{{
			Code:     "no_store",
			Severity: SeverityError,
			Message:  "ad blocking has no storage directory; no rules were loaded",
		}}
	}
	var issues []Issue
	rules := Rules{}

	for _, source := range state.Sources {
		if !source.Enabled {
			continue
		}
		if strings.TrimSpace(source.URL) == "" {
			issues = append(issues, Issue{
				Code:     "source_without_url",
				Severity: SeverityWarning,
				Message:  fmt.Sprintf("source %q has no URL; it can never be fetched and blocks nothing", source.Name),
				Detail:   "edit the source and give it a blocklist URL, or remove it",
			})
		}
		if !isUUID(source.ID) {
			issues = append(issues, Issue{
				Code:     "invalid_source_id",
				Severity: SeverityError,
				Message: fmt.Sprintf(
					"source %q has an id that is not a UUID (%q); its rules are not loaded",
					source.Name, source.ID,
				),
				Detail: "remove and re-add the source on the Ad Blocking page",
			})
			continue
		}
		cache, ok, err := store.ReadCache(source.ID)
		if err != nil {
			issues = append(issues, Issue{
				Code:     "cache_unreadable",
				Severity: SeverityError,
				Message:  fmt.Sprintf("source %q: its cached rules could not be read: %v", source.Name, err),
				Detail:   "refresh the source to fetch them again",
			})
			continue
		}
		if !ok {
			issues = append(issues, Issue{
				Code:     "source_without_cache",
				Severity: SeverityWarning,
				Message:  fmt.Sprintf("source %q has no cached rules yet; it blocks nothing until it is fetched", source.Name),
				Detail:   "refresh the source on the Ad Blocking page",
			})
			continue
		}
		// 缓存永远是规范化的 hosts 文本，与来源声明的格式无关；用专用的
		// 读取器（语义与 hosts 解析器一致，但不为每行建 Rule 结构 —— 见
		// cache_reader.go 的实测数据）。
		parsed := parseCanonicalCache(cache)
		if parsed.ErrorCount > 0 {
			issues = append(issues, Issue{
				Code:     "cache_parse_errors",
				Severity: SeverityWarning,
				Message: fmt.Sprintf(
					"source %q: %d lines in its cache could not be parsed (%d rules kept); the cache file was probably edited by hand",
					source.Name, parsed.ErrorCount, len(parsed.Domains),
				),
				Detail: "refresh the source to rewrite the cache",
			})
		}
		if len(parsed.Domains) == 0 {
			// 缓存存在但一条规则都没有：刷新不会写出这样的缓存（0 条规则
			// 会被判失败），所以它要么是手工清空的，要么是别的程序写的。
			// 静默当成「这个来源没有规则」会让用户以为屏蔽还在。
			issues = append(issues, Issue{
				Code:     "source_without_rules",
				Severity: SeverityWarning,
				Message:  fmt.Sprintf("source %q has a cache file with no rules in it; it blocks nothing", source.Name),
				Detail:   "refresh the source to fetch its rules again",
			})
		}

		// 应答类型不认识：报出来并按「继续拦」兜底。开关关着时也要报 ——
		// 配置的问题不该等到用户打开开关才显形。
		response := source.Response
		if response != ResponseZeroAddress && response != ResponseNXDomain {
			issues = append(issues, Issue{
				Code:     "unknown_response",
				Severity: SeverityError,
				Message: fmt.Sprintf(
					"source %q uses an unknown response %q; its rules are loaded as %q",
					source.Name, source.Response, ResponseZeroAddress,
				),
				Detail: "the file was probably written by a newer version of the app",
			})
			response = ResponseZeroAddress
		}

		// 开关关着时不装屏蔽规则（省内存）。
		if !state.Enabled {
			continue
		}
		if response == ResponseNXDomain {
			rules.NXDomain = append(rules.NXDomain, parsed.Domains...)
		} else {
			rules.ZeroAddress = append(rules.ZeroAddress, parsed.Domains...)
		}
	}

	whitelist, whitelistIssues := NormalizeWhitelist(state.Whitelist)
	rules.Whitelist = whitelist
	issues = append(issues, whitelistIssues...)
	return rules, issues
}

// Sync 按状态重建引擎：编译规则并原子换入（规则与开关一起生效）。
//
// 这是调用方唯一需要用的入口 —— 分成「编译」和「换入」两步自己拼，容易
// 漏掉开关或者换两次。返回编译时发现的问题。
func (e *Engine) Sync(store *Store, state State) []Issue {
	rules, issues := CompileRules(store, state)
	e.Apply(rules, state.Enabled)
	return issues
}
