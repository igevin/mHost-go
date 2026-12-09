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
// 开关关闭时**照样**装屏蔽规则：这样打开开关不需要重读缓存（#138）。关着
// 的时候引擎的 `Check` 第一步就放行，规则留在内存里只是占内存（50 万条约
// 28MB），换来的是「切开关不卡」。引擎的开关与规则在 `Apply` 里一起换，
// 所以「关着」与「没有规则」不会分叉。
//
// 需要用户知道的事都作为 Issue 返回，一条都不静默。
//
// **只报「加载规则时才发现」的问题**；结构性问题（来源 id 不是 UUID、枚举
// 不认识、负数、文件损坏）由 `Store.Load` 报。两边都报会让界面对同一个
// 来源显示两条一样的警告 —— 白名单的非法条目也是这个口径。
//
//   - 来源没有缓存（warning）：从没抓过，或者缓存被删了 —— 这个来源现在
//     一条规则都没有；
//   - 缓存里一条规则都没有（warning）：刷新不会写出这样的缓存，多半是
//     被手工清空或被别的程序改写；
//   - 缓存里有解析不了的行（warning）：缓存本该是规范化文本，而且刷新器写
//     之前会自检「写出去读得回来」，出现坏行说明它被手工改过或被别的程序
//     改写过；
//   - 缓存里一条规则都没有（warning）：刷新不会写出这样的缓存；
//   - 来源没有 URL（warning）：它永远抓不到东西（已有的缓存规则照常加载）；
//   - 白名单条目非法（warning）：其余条目照常生效。
func CompileRules(store *Store, state State) (Rules, []Issue) {
	rules, issues := CompileBlockRules(store, state)
	whitelist, whitelistIssues := CompileWhitelist(state)
	rules.Whitelist = whitelist
	return rules, append(issues, whitelistIssues...)
}

// CompileBlockRules 只编译屏蔽规则与来源相关的问题（要读缓存）。
//
// 与 CompileWhitelist 分开，是为了让「改白名单」这类不碰屏蔽规则的改动
// 不必重读全部缓存（#138）：白名单增删只走 CompileWhitelist + 引擎的
// `SetWhitelist`。
func CompileBlockRules(store *Store, state State) (Rules, []Issue) {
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
		// 没有 URL 是配置问题，与启用与否无关：停用的来源也要报，否则用户
		// 打开它的时候才发现它永远抓不到东西。
		if strings.TrimSpace(source.URL) == "" {
			issues = append(issues, Issue{
				Code:     "source_without_url",
				Severity: SeverityWarning,
				Message:  fmt.Sprintf("source %q has no URL, so it can never be refreshed", source.Name),
				Detail:   "its cached rules (if any) still apply; edit the source to give it a blocklist URL, or remove it",
			})
		}
		if !source.Enabled {
			continue
		}
		if !isUUID(source.ID) {
			// 结构性问题由 Load 报（`invalid_source_id`）。这里只管行为：不读
			// 它的缓存 —— id 拼不出路径（#117）。不重复报，是为了让界面不会对
			// 同一个来源显示两条一样的警告。
			continue
		}
		cacheBytes, ok, err := store.readCacheBytes(source.ID)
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
		// 缓存永远是规范化的 hosts 文本，与来源声明的格式无关；直接从原始字节
		// 紧凑拷贝纯域名进 arena，彻底释放 "0.0.0.0 " 前缀与换行符内存（#189）。
		parsed := parseCanonicalCacheBytes(cacheBytes)
		if parsed.ErrorCount > 0 {
			issues = append(issues, Issue{
				Code:     "cache_parse_errors",
				Severity: SeverityWarning,
				Message: fmt.Sprintf(
					"source %q: %d lines in its cache could not be parsed (%d rules kept); the cache file was changed by hand or by another program",
					source.Name, parsed.ErrorCount, len(parsed.Domains),
				),
				Detail: "this app only ever writes rules it can read back, so these lines were not written by a refresh; refresh the source to rewrite the cache",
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

		// 应答类型不认识：按「继续拦」兜底。Load 会把它报出来并改成
		// zero_address；这里再兜一次，是为了让直接传进来的状态也不会漏拦。
		response := source.Response
		if response != ResponseZeroAddress && response != ResponseNXDomain {
			response = ResponseZeroAddress
		}

		if response == ResponseNXDomain {
			rules.NXDomain = append(rules.NXDomain, parsed.Domains...)
		} else {
			rules.ZeroAddress = append(rules.ZeroAddress, parsed.Domains...)
		}
	}

	return rules, issues
}

// CompileWhitelist 只编译白名单：不需要存储目录，不读任何缓存。
func CompileWhitelist(state State) ([]string, []Issue) {
	return NormalizeWhitelist(state.Whitelist)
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
