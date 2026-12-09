package dnsserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/igevin/mHost-go/internal/adblock"
	"github.com/igevin/mHost-go/internal/dnscache"
	"github.com/igevin/mHost-go/internal/dnsrule"
)

// ErrOverloaded 表示并发查询超过上限。超限时快速失败，不排队。
var ErrOverloaded = errors.New("too many concurrent DNS queries")

// defaultTimeout 是单次上游查询的默认超时。
const defaultTimeout = 3 * time.Second

// defaultRuleTTL 是规则应答的默认 TTL。
const defaultRuleTTL uint32 = 60

// defaultNegativeTTL 是否定应答的默认缓存时间。
const defaultNegativeTTL = 30 * time.Second

// defaultMaxTTL 是单条应答的最长缓存时间。
const defaultMaxTTL = time.Hour

// defaultMaxCacheEntries 是默认缓存的最大条目数。桌面端长时间运行，
// 条目数不能无上限地长。
const defaultMaxCacheEntries = 4096

// Engine 是 DNS 查询的处理内核：先看规则，规则不命中才转发上游，
// 上游的应答进缓存。
//
// 规则集可以热替换：SetRules 换上新规则集，版本变化时整块缓存作废。
type Engine struct {
	mu       sync.RWMutex
	rules    *dnsrule.RuleSet
	cache    *dnscache.Cache
	upstream Upstream
	slots    chan struct{}
	timeout  time.Duration
	ruleTTL  uint32
	// adBlock 是广告屏蔽引擎的槽位（原子指针，不参与 mu）。
	adBlock adBlockHolder
}

// EngineOptions 是引擎的配置。
type EngineOptions struct {
	// Rules 是初始规则集，可以为空。
	Rules *dnsrule.RuleSet
	// Cache 是应答缓存，可以为空（不缓存）。
	Cache *dnscache.Cache
	// Upstream 是上游，没有上游时所有非规则查询都会失败。
	Upstream Upstream
	// Timeout 是单次上游查询超时，0 表示用默认值。
	Timeout time.Duration
	// MaxConcurrent 是并发上游查询上限，0 表示用默认值。
	MaxConcurrent int
	// RuleTTL 是规则应答的 TTL，0 表示用默认值。
	RuleTTL uint32
	// AdBlock 是广告屏蔽引擎，为空表示不接广告屏蔽。
	//
	// 启动时就带上，省得服务已经跑起来、规则还没装进去的那段空窗里漏拦。
	AdBlock *adblock.Engine
}

// defaultMaxConcurrent 是并发上游查询的默认上限。
const defaultMaxConcurrent = 256

// NewEngine 创建引擎。
func NewEngine(options EngineOptions) *Engine {
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	maxConcurrent := options.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = defaultMaxConcurrent
	}
	ruleTTL := options.RuleTTL
	if ruleTTL == 0 {
		ruleTTL = defaultRuleTTL
	}
	cache := options.Cache
	if cache == nil {
		cache = dnscache.New(dnscache.Options{
			NegativeTTL: defaultNegativeTTL,
			MaxTTL:      defaultMaxTTL,
			MaxEntries:  defaultMaxCacheEntries,
		})
	}
	engine := &Engine{
		rules:    options.Rules,
		cache:    cache,
		upstream: options.Upstream,
		slots:    make(chan struct{}, maxConcurrent),
		timeout:  timeout,
		ruleTTL:  ruleTTL,
	}
	engine.SetAdBlock(options.AdBlock)
	return engine
}

// SetRules 热替换规则集。版本变化说明规则内容变了，缓存里的旧应答
// 必须作废：那些应答是按旧规则或旧上游状态得出的。
func (e *Engine) SetRules(rules *dnsrule.RuleSet) {
	e.mu.Lock()
	previous := e.rules
	e.rules = rules
	e.mu.Unlock()

	if previous != nil && rules != nil && previous.Version == rules.Version {
		return
	}
	e.cache.Clear()
}

// SetUpstream 热替换上游。系统 DNS 变了（切 Wi-Fi、DHCP 续租、用户手动
// 改 DNS）就要换上游。
//
// 换上游后缓存里的旧应答必须作废：那些应答是按旧上游得出的，旧上游可能
// 已经失效或指向别的地址。
func (e *Engine) SetUpstream(upstream Upstream) {
	e.mu.Lock()
	e.upstream = upstream
	e.mu.Unlock()
	e.cache.Clear()
}

// Rules 返回当前规则集。
func (e *Engine) Rules() *dnsrule.RuleSet {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.rules
}

// Cache 返回引擎用的应答缓存。
func (e *Engine) Cache() *dnscache.Cache {
	return e.cache
}

// Resolve 处理一次查询，返回应答报文。
func (e *Engine) Resolve(ctx context.Context, query []byte) ([]byte, error) {
	parsed, err := parseQuery(query)
	if err != nil {
		return nil, err
	}
	if parsed.Header.Response {
		return nil, fmt.Errorf("not a DNS query")
	}

	// 本地规则排在最前面：它是用户逐条手写的明确意图，广告屏蔽是批量
	// 过滤 —— 批量过滤不能盖住明确意图（#155）。一条本地规则相当于
	// 「带地址的白名单」，广告屏蔽对这个域名不再生效。
	//
	// 规则也优先于缓存：规则随时可能被改，缓存里的旧应答不能压在规则上面。
	answer, answered, localRuleChecked, hasLocalRule, err := e.answerFromRules(parsed)
	if answered {
		if err != nil {
			return nil, err
		}
		return answer, nil
	}

	// 广告屏蔽排在缓存之前：开了就立刻生效（见 adblock.go）。
	answer, blocked, bypassCNAME, err := e.answerFromAdBlock(parsed, localRuleChecked, hasLocalRule)
	if blocked {
		if err != nil {
			return nil, err
		}
		return answer, nil
	}

	key := cacheKey(parsed)
	if cached, remaining, ok := e.cache.GetWithTTL(key); ok {
		// 即使该域名是在开启屏蔽前缓存的，只要 CNAME 链指向黑名单，开启屏蔽后
		// 必须立刻拦截，不能泄露旧缓存（#188）。
		if blockedResp, hit, err := e.answerFromAdBlockCNAME(parsed, cached, bypassCNAME); hit {
			if err != nil {
				return nil, err
			}
			return blockedResp, nil
		}
		// 回包时把 TTL 改成剩余时间：缓存里的 TTL 是上游给的值，
		// 原样回给客户端等于让客户端再多缓存一个完整周期。
		adjusted, err := rewriteTTLs(cached, remaining)
		if err != nil {
			return nil, fmt.Errorf("rewrite cached TTL: %w", err)
		}
		return withID(adjusted, parsed.Header.ID)
	}

	response, err := e.exchangeUpstream(ctx, query)
	if err != nil {
		return nil, err
	}
	if err := validateUpstreamResponse(query, response); err != nil {
		return nil, err
	}
	// 上游应答进缓存前检查 CNAME 伪装：命中拦截时不写入缓存，确保关闭屏蔽或
	// 把原域名加入白名单后立即可正常解析（#188）。
	if blockedResp, hit, err := e.answerFromAdBlockCNAME(parsed, response, bypassCNAME); hit {
		if err != nil {
			return nil, err
		}
		return blockedResp, nil
	}
	e.storeInCache(key, response)
	return withID(response, parsed.Header.ID)
}

// validateUpstreamResponse 校验上游应答是不是这次查询的应答。
//
// 上游回错包（ID 不对、QR 位不对、问题段是别的域名）不能当成正常应答
// 缓存并分发给所有客户端：缓存里的应答会被当成“这个域名的正确结果”
// 用上一小时。校验不过就当上游失败。
func validateUpstreamResponse(query []byte, response []byte) error {
	expected, err := parseWireQuery(query)
	if err != nil {
		return fmt.Errorf("parse query for validation: %w", err)
	}
	id, isResponse, question, err := parseResponseQuestion(response)
	if err != nil {
		return fmt.Errorf("parse upstream response: %w", err)
	}
	if !isResponse {
		return fmt.Errorf("upstream response is not a response")
	}
	if id != expected.Header.ID {
		return fmt.Errorf("upstream response id %d does not match the query id %d", id, expected.Header.ID)
	}
	if !strings.EqualFold(question.Name.String(), expected.Question.Name.String()) {
		return fmt.Errorf("upstream response is for %q, not %q", question.Name.String(), expected.Question.Name.String())
	}
	if question.Type != expected.Question.Type || question.Class != expected.Question.Class {
		return fmt.Errorf("upstream response question %s/%s does not match the query %s/%s",
			question.Type, question.Class, expected.Question.Type, expected.Question.Class)
	}
	return nil
}

// answerFromRules 按规则作答。没命中目标地址族规则时 answered=false；
// 同时单趟返回是否已检查本地规则及该域名是否命中任意地址族本地规则，
// 供广告屏蔽阶段复用，避免 A/AAAA 热路径重复扫描规则集。
func (e *Engine) answerFromRules(parsed parsedQuery) (answer []byte, answered bool, checked bool, hasAny bool, err error) {
	family, supported := familyForType(parsed.Question.Type)
	if !supported {
		return nil, false, false, false, nil
	}
	rules := e.Rules()
	if rules == nil {
		return nil, false, true, false, nil
	}
	rule, ok, matchedAny := rules.LookupWithAny(parsed.Question.Name.String(), family)
	if !ok {
		return nil, false, true, matchedAny, nil
	}
	answer, err = synthesizeRuleAnswer(parsed, rule, e.ruleTTL)
	if err != nil {
		return nil, true, true, true, fmt.Errorf("build rule answer: %w", err)
	}
	return answer, true, true, true, nil
}

// exchangeUpstream 转发查询到上游。并发超过上限时立刻失败，不排队。
func (e *Engine) exchangeUpstream(ctx context.Context, query []byte) ([]byte, error) {
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	default:
		return nil, ErrOverloaded
	}
	if e.upstream == nil {
		return nil, fmt.Errorf("no upstream configured")
	}
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	return e.upstream.Exchange(ctx, query)
}

// storeInCache 按应答的 TTL 缓存；否定应答走单独的短 TTL。
func (e *Engine) storeInCache(key dnscache.Key, response []byte) {
	ttl, negative := responseTTL(response)
	if ttl <= 0 {
		return
	}
	if negative {
		e.cache.PutNegative(key, response, ttl)
		return
	}
	e.cache.Put(key, response, ttl)
}

// responseTTL 从应答报文里取 TTL，并判断是不是否定应答。
//
// 只有 NXDOMAIN 与 NODATA 算否定应答：SERVFAIL、REFUSED 这些是上游出
// 问题了，缓存下来会把一次瞬时故障放大成持续故障。截断（TC=1）的应答
// 表达的是“还有更多内容”，也不该进缓存。
func responseTTL(response []byte) (time.Duration, bool) {
	rcode, truncated, answers, minimumTTL, ok := parseResponseInfo(response)
	if !ok {
		return 0, false
	}
	if truncated {
		return 0, false
	}
	switch rcode {
	case rcodeSuccess:
		if answers == 0 {
			// NOERROR 但没有答案（NODATA）跟否定应答一样，不值得缓存很久。
			return time.Minute, true
		}
	case rcodeNameError:
		return time.Minute, true
	default:
		return 0, false
	}
	return time.Duration(minimumTTL) * time.Second, false
}
