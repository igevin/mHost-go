package adblock

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"
)

// 规则数上限。源项目的口径（issue #207）：
//
//	默认每个来源 50 万条；来源可以单独放宽（rules_limit_override），但
//	绝对上限是 200 万条。
//
// **超限整份拒绝，绝不截断**：截断出来的列表看着能用，其实少拦了一大片，
// 而且用户不知道。宁可让这个来源保持上一次的内容、界面上说清「规则太多」，
// 也不能悄悄给一份残缺的规则。
const (
	// DefaultMaxRulesPerSource 是每个来源的默认规则数上限。
	DefaultMaxRulesPerSource = 500_000
	// AbsoluteMaxRulesPerSource 是绝对上限，来源自己的 override 也不能突破。
	AbsoluteMaxRulesPerSource = 2_000_000
)

// RefresherOptions 是刷新器的可调参数。零值字段用默认值。
type RefresherOptions struct {
	// MaxRules 是每个来源的默认规则数上限；零值用 DefaultMaxRulesPerSource。
	MaxRules int
	// AbsoluteMaxRules 是绝对上限；零值用 AbsoluteMaxRulesPerSource。
	AbsoluteMaxRules int
	// Now 是时钟（测试里可以换）；nil 用 time.Now。
	Now func() time.Time
	// VerifyRules 是写缓存之前的自检；nil 用默认实现（写出去必须读得回来，
	// 见 verifyCacheRoundTrip）。
	//
	// 平时用不到：解析出的域名已经过了与读回侧同一套校验。自检是最后一道
	// 闸门 —— 哪天 RenderCache 或两侧解析器的口径又走岔了，宁可这次刷新失败
	// （旧规则继续生效），也不能写一份自己读不回来的缓存。测试用它来验证
	// 这道闸门真的在写之前生效。
	VerifyRules func(domains []string) error
}

// Refresher 刷新来源：抓取 → 解析 → 校验 → 写缓存 → 更新来源记录。
//
// 它**只**改两样东西：缓存文件（adblock-cache/{id}.txt）和调用方传进来的
// State 里的那条来源记录。adblock.json 由调用方决定什么时候写 —— 界面改
// 配置与后台刷新不该互相覆盖。
//
// # 并发约定
//
// 这个类型**不加锁**。调用方负责串行化对同一个 State 的读写：界面在渲染
// 状态、后台在刷新来源，两者同时动同一个 State 就是数据竞争。接线时用
// 一把锁把「读状态 → 刷新 → 写回状态」包起来。
type Refresher struct {
	store   *Store
	fetcher *Fetcher
	options RefresherOptions

	// lastModMu 保护进程内按「sourceID + URL」记录的 Last-Modified 头（#184）。
	// 不写入 adblock.json，确保与原版 mHost 的 JSON schema 100% 兼容。
	lastModMu    sync.Mutex
	lastModified map[string]string
}

// NewRefresher 用默认参数创建刷新器。
func NewRefresher(store *Store, fetcher *Fetcher) *Refresher {
	return NewRefresherWithOptions(store, fetcher, RefresherOptions{})
}

// NewRefresherWithOptions 用指定参数创建刷新器。
func NewRefresherWithOptions(store *Store, fetcher *Fetcher, options RefresherOptions) *Refresher {
	if options.MaxRules <= 0 {
		options.MaxRules = DefaultMaxRulesPerSource
	}
	if options.AbsoluteMaxRules <= 0 {
		options.AbsoluteMaxRules = AbsoluteMaxRulesPerSource
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.VerifyRules == nil {
		options.VerifyRules = verifyCacheRoundTrip
	}
	return &Refresher{
		store:        store,
		fetcher:      fetcher,
		options:      options,
		lastModified: make(map[string]string),
	}
}

// RefreshResult 是一次刷新的结果（RefreshAll 用）。
type RefreshResult struct {
	SourceID string
	Err      error
}

// RefreshOutcome 描述一次成功刷新的细节。
type RefreshOutcome struct {
	// NotModified 表示上游返回了 304，缓存内容未发生变化。
	NotModified bool
}

// Refresh 刷新一个来源。
//
// 成功时：缓存写成规范化的 hosts 文本，来源记录更新
// （last_fetched_at / rule_count / etag / last_error / 耗时）。
//
// 失败时：**缓存保持原样**（上一次的规则继续生效），来源记录只写
// last_error、失败时间与耗时 —— last_fetched_at 和 rule_count 反映的是
// 「上一次成功」，失败不该改它们。
//
// 失败原因分三类，界面上都要能看见：
//
//   - 抓不到（网络、HTTP 状态码、超时、大小超限、不是 UTF-8）；
//   - 解析不出规则（格式选错、上游返回空内容）—— 「0 条规则」不是成功，
//     否则广告屏蔽会悄悄停摆；
//   - 规则数超限（整份拒绝，不截断）。
func (r *Refresher) Refresh(ctx context.Context, state *State, sourceID string) error {
	_, err := r.RefreshWithOutcome(ctx, state, sourceID)
	return err
}

// RefreshWithOutcome 刷新一个来源并返回是否命中 304 Not Modified。
func (r *Refresher) RefreshWithOutcome(ctx context.Context, state *State, sourceID string) (RefreshOutcome, error) {
	source := state.FindSource(sourceID)
	if source == nil {
		return RefreshOutcome{}, fmt.Errorf("ad block source not found: %s", sourceID)
	}
	started := time.Now()
	outcome, err := r.refresh(ctx, source)
	duration := time.Since(started).Milliseconds()

	source.LastRefreshDurationMS = &duration
	if err != nil {
		message := err.Error()
		failedAt := r.options.Now().UTC()
		source.LastError = &message
		source.LastRefreshFailedAt = &failedAt
		return RefreshOutcome{}, err
	}
	return outcome, nil
}

// refresh 是 Refresh 的主体：成功路径更新记录，失败路径不动缓存。
func (r *Refresher) refresh(ctx context.Context, source *Source) (RefreshOutcome, error) {
	// 缓存路径由来源 id 拼出来，id 来自磁盘 —— 先确认它是 UUID（#117）。
	cachePath, err := r.store.CachePath(source.ID)
	if err != nil {
		return RefreshOutcome{}, err
	}
	if source.Format != FormatHosts && source.Format != FormatDomains {
		return RefreshOutcome{}, fmt.Errorf("source %q has an unknown blocklist format %q; re-add it with a supported format", source.Name, source.Format)
	}

	// 有 ETag 或 Last-Modified 且缓存还在才发条件请求：缓存不在了必须完整抓一遍，
	// 304 没有 body，条件请求会让规则凭空消失。
	etag := ""
	ifModifiedSince := ""
	if cacheExists(cachePath) {
		if source.ETag != nil {
			etag = *source.ETag
		}
		if etag == "" {
			ifModifiedSince = r.getLastModified(source.ID, source.URL)
		}
	}

	fetched, err := r.fetcher.FetchWithConditions(ctx, source.URL, etag, ifModifiedSince)
	if err != nil {
		return RefreshOutcome{}, err
	}
	if fetched.NotModified {
		// 内容没变：缓存与规则数照旧，只把「上次成功」的时间更新到这次
		// 检查，并清掉失败记录。304 是成功，不是失败。
		source.LastError = nil
		checkedAt := r.options.Now().UTC()
		source.LastFetchedAt = &checkedAt
		source.LastRefreshFailedAt = nil
		if fetched.ETag != "" {
			updated := fetched.ETag
			source.ETag = &updated
		}
		if fetched.LastModified != "" {
			r.setLastModified(source.ID, source.URL, fetched.LastModified)
		}
		return RefreshOutcome{NotModified: true}, nil
	}

	// 声明的格式读不顺时才探测另一种，并回写实际用的格式（#147）：落盘的
	// 值只能是 hosts / domains，探测结果要落进来源里。
	parsed, usedFormat, err := ParseBlocklistDetecting(string(fetched.Body), source.Format)
	if err != nil {
		return RefreshOutcome{}, err
	}
	if err := r.checkRuleLimit(source, len(parsed.Domains)); err != nil {
		return RefreshOutcome{}, err
	}
	// 一条规则都解析不出来就是失败：上游返回空内容、格式选错都会走到这里。
	// 把空结果写进缓存，等于让广告屏蔽悄悄停摆。
	if len(parsed.Domains) == 0 {
		if parsed.ErrorCount > 0 {
			return RefreshOutcome{}, fmt.Errorf(
				"parsed 0 rules but %d lines failed to parse — the list is not in a format this app can read (hosts file or one domain per line)",
				parsed.ErrorCount,
			)
		}
		return RefreshOutcome{}, fmt.Errorf("the source returned no rules (0 rules parsed); the previous rules are still in use")
	}

	// 写之前自检：写出去读不回来的规则宁可让这次刷新失败，也不能写进去
	// 然后悄悄少拦（#139）。
	if err := r.options.VerifyRules(parsed.Domains); err != nil {
		return RefreshOutcome{}, err
	}

	if err := r.store.WriteCache(source.ID, []byte(RenderCache(parsed.Domains))); err != nil {
		return RefreshOutcome{}, err
	}

	// 探测改写了格式：回写进来源，下次（以及别的应用）读到的就是实际用的
	// 那个格式。
	source.Format = usedFormat
	// 成功：更新记录。规则是生效的，解析警告也写进 last_error（它只是
	// 提醒，不是失败，所以 last_fetched_at 照常更新）；提醒带 WarningPrefix，
	// 界面才不会把它说成「刷新失败」。
	warning := ParseWarning(parsed)
	source.LastError = nil
	if warning != "" {
		message := WarningMessage(warning)
		source.LastError = &message
	}
	fetchedAt := r.options.Now().UTC()
	source.LastFetchedAt = &fetchedAt
	source.RuleCount = len(parsed.Domains)
	source.ETag = nil
	if fetched.ETag != "" {
		etag := fetched.ETag
		source.ETag = &etag
	}
	r.setLastModified(source.ID, source.URL, fetched.LastModified)
	source.LastRefreshFailedAt = nil
	return RefreshOutcome{}, nil
}

func lastModifiedKey(sourceID, rawURL string) string {
	return sourceID + "\x00" + rawURL
}

func (r *Refresher) getLastModified(sourceID, rawURL string) string {
	r.lastModMu.Lock()
	defer r.lastModMu.Unlock()
	return r.lastModified[lastModifiedKey(sourceID, rawURL)]
}

func (r *Refresher) setLastModified(sourceID, rawURL, value string) {
	r.lastModMu.Lock()
	defer r.lastModMu.Unlock()
	key := lastModifiedKey(sourceID, rawURL)
	if value == "" {
		delete(r.lastModified, key)
		return
	}
	r.lastModified[key] = value
}

func cacheExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// checkRuleLimit 校验规则数：来源自己的 override 优先，但不能突破绝对
// 上限。
func (r *Refresher) checkRuleLimit(source *Source, ruleCount int) error {
	limit := r.options.MaxRules
	if source.RulesLimitOverride != nil && *source.RulesLimitOverride > 0 {
		limit = *source.RulesLimitOverride
	}
	if limit > r.options.AbsoluteMaxRules {
		limit = r.options.AbsoluteMaxRules
	}
	if ruleCount > limit {
		return fmt.Errorf("source produced %d rules (limit: %d); the list was rejected whole, not truncated", ruleCount, limit)
	}
	return nil
}

// RefreshAll 依次刷新所有启用的来源。
//
// 顺序执行而不是并发：来源数量是个位数（用户不会订阅几十个列表），并发
// 只会让「谁先写完」变得不确定，而失败时的状态记录要能解释清楚。上下文
// 取消后不再继续。
func (r *Refresher) RefreshAll(ctx context.Context, state *State) []RefreshResult {
	var results []RefreshResult
	for index := range state.Sources {
		if ctx.Err() != nil {
			break
		}
		source := state.Sources[index]
		if !source.Enabled {
			continue
		}
		err := r.Refresh(ctx, state, source.ID)
		results = append(results, RefreshResult{SourceID: source.ID, Err: err})
	}
	return results
}
