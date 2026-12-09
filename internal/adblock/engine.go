package adblock

import (
	"strings"
	"sync/atomic"
)

// 拦截引擎：域名进来，出去一个动作。
//
// # 匹配语义（与源项目逐条对齐）
//
//		白名单 → NXDOMAIN → 0.0.0.0 → 放行
//
//	  - **后缀匹配**：规则里的域名覆盖它的子域名（`example.com` 拦
//	    `ad.example.com`），但必须按标签边界（`example.com` 不拦
//	    `notexample.com`）；只写一个 TLD（`com`）会拦下所有 `*.com`；
//	  - **白名单优先**：命中即放行，不计为拦截；
//	  - **NXDOMAIN 优先于 0.0.0.0**：父级 NXDOMAIN 规则先于更具体的 0.0.0.0
//	    规则命中（Pi-hole 语义）；
//	  - **开关关闭时什么都不做**：连计数器都不动。
//
// # 为什么用扁平集合而不是反转域 trie
//
// 源项目用反转域 trie（issue #199 sub-task A：10 万条规则时内存从约 50MB
// 降到 5–10MB）。本项目用「扁平集合 + 逐级去掉最左标签」的后缀遍历，
// 语义完全一样，实测 50 万条规则：
//
//	扁平集合：构建 67ms / 28MB，单次匹配约 93ns
//	反转域 trie：构建 294ms / 73MB，单次匹配约 67ns
//
// 差别的原因：Go 这边集合里存的是解析缓存时已经分配好的字符串（不复制），
// 而 trie 每个标签都要新建节点（50 万条规则约 130 万个节点）。匹配耗时
// 两者都在百纳秒级，相对一次 DNS 查询（毫秒级）可以忽略。
//
// # 热加载是原子的
//
// 规则集与开关打包成一个不可变快照，`Apply` 换的是**一个指针**。并发查询
// 要么看到完整的一套旧规则，要么看到完整的一套新规则，不会出现「开关
// 已经换了、规则还是旧的」这种半新半旧的组合（源项目 issue #132 的 0→N
// 泄漏就是分步换入造成的）。
type Action uint8

const (
	// ActionNone 是放行：白名单命中、规则没命中、或者广告屏蔽关着。
	ActionNone Action = iota
	// ActionZeroAddress 是回一个 0.0.0.0 的 A 记录。
	ActionZeroAddress
	// ActionNXDomain 是回 NXDOMAIN。
	ActionNXDomain
)

// String 返回动作的可读名字。
func (a Action) String() string {
	switch a {
	case ActionNone:
		return "none"
	case ActionZeroAddress:
		return "zero_address"
	case ActionNXDomain:
		return "nxdomain"
	}
	return "unknown"
}

// Rules 是引擎要的三套规则。列表里的域名可以重复、可以大小写混着、带尾点，
// 引擎会规范化并去重；非法条目直接丢掉（解析与白名单校验都拦过一遍，这里
// 是引擎自己的兜底）。
type Rules struct {
	// ZeroAddress 是「回 0.0.0.0」的来源解析出的域名。
	ZeroAddress []string
	// NXDomain 是「回 NXDOMAIN」的来源解析出的域名。
	NXDomain []string
	// CustomBlocks 是用户手动添加的自定义屏蔽域名（按 0.0.0.0 语义拦截，#187）。
	CustomBlocks []string
	// Whitelist 是白名单域名。
	Whitelist []string
}

// View 是引擎当前发布的那一套规则与开关，一次原子读出。
//
// 界面要显示「规则数 / 白名单数 / 开关状态」，它们必须是同一时刻的值：
// 分开读会读到半新半旧的组合。
type View struct {
	Enabled     bool
	ZeroAddress int
	NXDomain    int
	Whitelist   int
	// Pruned 是构建当前快照时被剪枝掉的冗余子域及被 NXDOMAIN 覆盖的条数（#189）。
	Pruned int
}

// Stats 是四个计数器（与源项目一致）：每次裁决只推进其中一个。
//
// 计数器是累积的，从进程启动算起，没有「清零」这回事 —— 界面自己算差值。
type Stats struct {
	// HitsZeroAddress 是命中 0.0.0.0 来源的次数。
	HitsZeroAddress uint64
	// HitsNXDomain 是命中 NXDOMAIN 来源的次数。
	HitsNXDomain uint64
	// HitsWhitelist 是命中白名单（放行）的次数。
	HitsWhitelist uint64
	// Misses 是开关开着、既没命中规则也没命中白名单的次数。
	Misses uint64
}

// ruleSet 是一个规范化、去重、剪枝并紧凑存储的域名集合（#189）。
type ruleSet struct {
	domains map[string]struct{}
	pruned  int
}

func newRuleSet(domains []string) *ruleSet {
	return newPrunedRuleSet(domains, nil)
}

// newPrunedRuleSet 构建规则集：
//  1. 规范化并去重；
//  2. 若指定 shadowedBy（如 nxdomain 覆盖 zeroAddr），先剪掉被其精确或父域覆盖的条目；
//  3. 按标签边界剪掉集合内部已被父域覆盖的冗余子域；
//  4. 将最终存活的纯域名紧密写入单块连续字符串 arena，彻底释放原始缓存的大字符串底层内存（#189）。
func newPrunedRuleSet(domains []string, shadowedBy *ruleSet) *ruleSet {
	if len(domains) == 0 {
		return &ruleSet{domains: make(map[string]struct{})}
	}
	return compactAndPrune(domains, shadowedBy)
}

func compactAndPrune(domains []string, shadowedBy *ruleSet) *ruleSet {
	raw := make(map[string]struct{}, len(domains))
	// dotMask 的第 k 位表示集合中存在含 k 个 '.' 的域名（k >= 63 归入 63），
	// 剪枝阶段可 O(1) 跳过不可能存在更短父域的条目（#189）。
	var dotMask uint64
	for _, domain := range domains {
		canonical, dots, ok := canonicalRuleDomainWithDots(domain)
		if !ok {
			continue
		}
		raw[canonical] = struct{}{}
		if dots > 63 {
			dots = 63
		}
		dotMask |= uint64(1) << dots
	}
	if len(raw) == 0 {
		return &ruleSet{domains: raw}
	}

	pruned := 0
	hasShadow := shadowedBy != nil && shadowedBy.len() > 0
	// 若集合里只有一种点号深度（例如全都是 3 个点）且无 shadowedBy，不可能存在父子覆盖。
	canHaveInternalParent := dotMask&(dotMask-1) != 0 || dotMask&(uint64(1)<<63) != 0
	if hasShadow || canHaveInternalParent {
		for domain := range raw {
			if hasShadow && shadowedBy.matches(domain) {
				delete(raw, domain)
				pruned++
				continue
			}
			if canHaveInternalParent && hasStrictAncestorMasked(raw, domain, dotMask) {
				delete(raw, domain)
				pruned++
			}
		}
	}
	if len(raw) == 0 {
		return &ruleSet{domains: raw, pruned: pruned}
	}

	// 若有条目被剪枝，或输入存在显著重复（如去重掉 >10%），将存活域名重新紧密写入
	// 连续 arena 并重建紧凑 map，释放被剪掉/去重掉的字符串与多余哈希桶；
	// 否则直接复用 raw（parseCanonicalCacheBytes 已将其紧密写入纯域名 arena）。
	dropped := len(domains) - len(raw)
	if pruned == 0 && dropped*10 < len(domains) {
		return &ruleSet{domains: raw, pruned: 0}
	}

	totalBytes := 0
	for domain := range raw {
		totalBytes += len(domain)
	}
	var arena strings.Builder
	arena.Grow(totalBytes)
	offsets := make([]int, 0, len(raw)+1)
	offsets = append(offsets, 0)
	for domain := range raw {
		arena.WriteString(domain)
		offsets = append(offsets, arena.Len())
	}
	packed := arena.String()
	compact := make(map[string]struct{}, len(raw))
	for i := 0; i < len(offsets)-1; i++ {
		compact[packed[offsets[i]:offsets[i+1]]] = struct{}{}
	}
	return &ruleSet{domains: compact, pruned: pruned}
}

func countDots(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			n++
		}
	}
	return n
}

// hasStrictAncestorMasked 判断 domain 的任意严格父域是否在集合中；利用 dotMask 跳过
// 集合中根本不存在的层级，避免无谓哈希查找。
func hasStrictAncestorMasked(set map[string]struct{}, domain string, dotMask uint64) bool {
	if len(set) == 0 {
		return false
	}
	dots := countDots(domain)
	if dots == 0 {
		return false
	}
	if dots <= 63 && dotMask&((uint64(1)<<dots)-1) == 0 {
		return false
	}
	for {
		dot := strings.IndexByte(domain, '.')
		if dot < 0 {
			return false
		}
		domain = domain[dot+1:]
		dots--
		if domain == "" {
			return false
		}
		if dots < 63 && dotMask&(uint64(1)<<dots) == 0 {
			continue
		}
		if _, ok := set[domain]; ok {
			return true
		}
	}
}

func (s *ruleSet) len() int {
	if s == nil {
		return 0
	}
	return len(s.domains)
}

// matches 判断域名是否命中集合里的某条规则（它自己或它的任意后缀）。
//
// 逐级去掉最左标签：`a.b.example.com` → `b.example.com` → `example.com`
// → `com`。按标签边界切分，所以 `example.com` 不会命中 `notexample.com`。
func (s *ruleSet) matches(domain string) bool {
	_, ok := s.matchRule(domain)
	return ok
}

// matchRule 返回命中的具体规则域名（自身或父域后缀）与是否命中。
func (s *ruleSet) matchRule(domain string) (string, bool) {
	if s == nil || len(s.domains) == 0 {
		return "", false
	}
	for {
		if _, ok := s.domains[domain]; ok {
			return domain, true
		}
		dot := strings.IndexByte(domain, '.')
		if dot < 0 {
			return "", false
		}
		domain = domain[dot+1:]
		if domain == "" {
			return "", false
		}
	}
}

// snapshot 是引擎发布的不可变快照：规则集与开关一起换。
type snapshot struct {
	enabled     bool
	zeroAddr    *ruleSet
	nxdomain    *ruleSet
	customBlock *ruleSet
	whitelist   *ruleSet
	blockRules  int
}

// Engine 是拦截引擎。并发安全：查询路径无锁（原子读快照 + 原子计数器）。
type Engine struct {
	current atomic.Pointer[snapshot]

	hitsZeroAddress atomic.Uint64
	hitsNXDomain    atomic.Uint64
	hitsWhitelist   atomic.Uint64
	misses          atomic.Uint64

	cnameCloaking atomic.Bool
	activity      *activityRing
}

// NewEngine 创建一个空引擎：没有规则、开关关闭，附带默认容量的内存活动日志。
func NewEngine() *Engine {
	return NewEngineWithActivityCapacity(DefaultActivityCapacity)
}

// NewEngineWithActivityCapacity 创建一个指定环形活动日志容量的空引擎。
// capacity <= 0 时回退为 DefaultActivityCapacity。
func NewEngineWithActivityCapacity(capacity int) *Engine {
	engine := &Engine{
		activity: newActivityRing(capacity),
	}
	engine.cnameCloaking.Store(true)
	engine.current.Store(&snapshot{
		zeroAddr:    newRuleSet(nil),
		nxdomain:    newRuleSet(nil),
		customBlock: newRuleSet(nil),
		whitelist:   newRuleSet(nil),
	})
	return engine
}

// SetCNAMECloaking 设置是否开启 CNAME 伪装检测与拦截（#188）。
func (e *Engine) SetCNAMECloaking(enabled bool) {
	if e == nil {
		return
	}
	e.cnameCloaking.Store(enabled)
}

// CNAMECloaking 无锁返回当前是否开启 CNAME 伪装检测（#188）。
func (e *Engine) CNAMECloaking() bool {
	if e == nil {
		return false
	}
	return e.cnameCloaking.Load()
}

// Apply 原子地换入一套规则与开关状态。
//
// 这是唯一的发布点：规则与开关在同一次指针交换里生效。调用方不需要、也不
// 应该分两步换（先换规则再换开关会留下一个「开着但规则是旧的」窗口）。
func (e *Engine) Apply(rules Rules, enabled bool) {
	nxdomain := newPrunedRuleSet(rules.NXDomain, nil)
	zeroAddr := newPrunedRuleSet(rules.ZeroAddress, nxdomain)
	customBlock := newPrunedRuleSet(rules.CustomBlocks, nil)
	whitelist := newPrunedRuleSet(rules.Whitelist, nil)
	next := &snapshot{
		enabled:     enabled,
		zeroAddr:    zeroAddr,
		nxdomain:    nxdomain,
		customBlock: customBlock,
		whitelist:   whitelist,
		blockRules:  zeroAddr.len() + nxdomain.len() + customBlock.len(),
	}
	e.current.Store(next)
}

// SetEnabled 只换开关：屏蔽规则与白名单原样沿用（不重读缓存、不重建规则
// 集）。
//
// 开关是用户最常点的按钮，规则可能有几十万条 —— 切一次开关重建一遍规则集
// 会让界面顿一下（#138）。这里换的仍然是一个不可变快照：规则集指针直接
// 复用，所以「开关与规则一起生效」的不变量不变。
func (e *Engine) SetEnabled(enabled bool) {
	for {
		current := e.current.Load()
		if current == nil {
			return
		}
		if current.enabled == enabled {
			return
		}
		next := &snapshot{
			enabled:     enabled,
			zeroAddr:    current.zeroAddr,
			nxdomain:    current.nxdomain,
			customBlock: current.customBlock,
			whitelist:   current.whitelist,
			blockRules:  current.blockRules,
		}
		if e.current.CompareAndSwap(current, next) {
			return
		}
	}
}

// SetWhitelist 只换白名单：屏蔽规则原样沿用（不重读缓存、不重建规则集）。
//
// 白名单是个位数到几百条的量级，换它不需要动几十万条屏蔽规则（#138）。
// 传入的域名会照常规范化、去重、丢掉非法条目 —— 与 Apply 同一套口径。
func (e *Engine) SetWhitelist(domains []string) {
	whitelist := newRuleSet(domains)
	for {
		current := e.current.Load()
		if current == nil {
			return
		}
		next := &snapshot{
			enabled:     current.enabled,
			zeroAddr:    current.zeroAddr,
			nxdomain:    current.nxdomain,
			customBlock: current.customBlock,
			whitelist:   whitelist,
			blockRules:  current.blockRules,
		}
		if e.current.CompareAndSwap(current, next) {
			return
		}
	}
}

// SetCustomBlocks 只换自定义屏蔽域名集合：来源屏蔽规则与白名单原样沿用
// （不重读缓存、不重建几十万条来源规则，与 SetWhitelist 保持同一增量语义，#187）。
func (e *Engine) SetCustomBlocks(domains []string) {
	customBlock := newRuleSet(domains)
	for {
		current := e.current.Load()
		if current == nil {
			return
		}
		next := &snapshot{
			enabled:     current.enabled,
			zeroAddr:    current.zeroAddr,
			nxdomain:    current.nxdomain,
			customBlock: customBlock,
			whitelist:   current.whitelist,
			blockRules:  current.zeroAddr.len() + current.nxdomain.len() + customBlock.len(),
		}
		if e.current.CompareAndSwap(current, next) {
			return
		}
	}
}

// Check 裁决一个域名。
//
// 域名会被规范化（转小写、去掉结尾的点），所以调用方不用先处理。
//
// 开关关闭时立刻返回放行，连白名单都不查、计数器都不动 —— 关闭是常态，
// 这条路径必须便宜。
func (e *Engine) Check(domain string) Action {
	snap := e.current.Load()
	if snap == nil || !snap.enabled {
		return ActionNone
	}
	return e.checkSnapshot(snap, domain).Action
}

// CheckDecision 裁决一个域名并返回完整裁决明细（含命中的具体父级规则），
// 同时按与 Check 完全一致的口径推进统计计数器。
func (e *Engine) CheckDecision(domain string) Decision {
	snap := e.current.Load()
	if snap == nil || !snap.enabled {
		return Decision{
			Domain:  canonicalQueryName(domain),
			Action:  ActionNone,
			Reason:  ReasonDisabled,
			Enabled: false,
		}
	}
	return e.checkSnapshot(snap, domain)
}

func (e *Engine) checkSnapshot(snap *snapshot, domain string) Decision {
	decision := evaluateSnapshot(snap, domain)
	switch decision.Reason {
	case ReasonWhitelist:
		e.hitsWhitelist.Add(1)
	case ReasonNXDomain:
		e.hitsNXDomain.Add(1)
	case ReasonZeroAddress:
		e.hitsZeroAddress.Add(1)
	case ReasonNoMatch:
		// 开着但一条屏蔽规则都没有：不算未命中。「没有规则」时的「没匹配上」
		// 是空答案，不是「本该拦却没拦」的信号。
		if snap.blockRules > 0 {
			e.misses.Add(1)
		}
	}
	return decision
}

// Explain 只读评估一个域名在当前开关与规则下的裁决结果及命中的具体规则，
// 不修改任何统计计数器或活动日志（#186）。
func (e *Engine) Explain(domain string) Decision {
	snap := e.current.Load()
	return evaluateSnapshot(snap, domain)
}

// CheckCNAMEChain 对上游 DNS 应答里提取出的 CNAME 目标链做广告屏蔽检查（#188）。
//
// 逐跳独立裁决（与 AdGuard / Pi-hole CNAME 检测口径一致）：
//  1. 广告屏蔽关闭、CNAME 伪装检测关闭、或没有屏蔽规则时直接放行；
//  2. 每一跳先查白名单：该跳命中白名单则放行该跳（例如放行 safe.adtech.net 时不误杀），
//     但不会替链上其他无关的追踪跳（如后续跳向 tracker.adtech.net）开绿灯；
//  3. 未被白名单豁免的各跳中，NXDOMAIN 规则优先于 0.0.0.0 / 自定义屏蔽规则；
//  4. 仅在真正拦截时推进拦截计数器，未命中不额外推进 misses（原 QNAME 查询已计过一次）。
func (e *Engine) CheckCNAMEChain(targets []string) (Decision, string) {
	if e == nil || len(targets) == 0 || !e.cnameCloaking.Load() {
		return Decision{Action: ActionNone, Reason: ReasonNoMatch}, ""
	}
	snap := e.current.Load()
	if snap == nil || !snap.enabled {
		return Decision{Action: ActionNone, Reason: ReasonDisabled, Enabled: false}, ""
	}
	if snap.blockRules == 0 {
		return Decision{Action: ActionNone, Reason: ReasonNoMatch, Enabled: true}, ""
	}

	var zeroMatch Decision
	zeroTarget := ""
	var whitelistMatch Decision
	whitelistTarget := ""

	for _, raw := range targets {
		name := canonicalQueryName(raw)
		if name == "" {
			continue
		}
		// 逐跳白名单优先：命中白名单的这一跳不参与拦截。
		if rule, ok := snap.whitelist.matchRule(name); ok {
			if whitelistTarget == "" {
				whitelistTarget = name
				whitelistMatch = Decision{
					Domain:      name,
					Action:      ActionNone,
					Reason:      ReasonWhitelist,
					MatchedRule: rule,
					Enabled:     true,
				}
			}
			continue
		}
		if rule, ok := snap.nxdomain.matchRule(name); ok {
			e.hitsNXDomain.Add(1)
			return Decision{
				Domain:      name,
				Action:      ActionNXDomain,
				Reason:      ReasonNXDomain,
				MatchedRule: rule,
				Enabled:     true,
			}, name
		}
		if zeroTarget == "" {
			if rule, ok := snap.zeroAddr.matchRule(name); ok {
				zeroTarget = name
				zeroMatch = Decision{
					Domain:      name,
					Action:      ActionZeroAddress,
					Reason:      ReasonZeroAddress,
					MatchedRule: rule,
					Enabled:     true,
				}
			} else if rule, ok := snap.customBlock.matchRule(name); ok {
				zeroTarget = name
				zeroMatch = Decision{
					Domain:      name,
					Action:      ActionZeroAddress,
					Reason:      ReasonZeroAddress,
					MatchedRule: rule,
					Enabled:     true,
				}
			}
		}
	}
	if zeroTarget != "" {
		e.hitsZeroAddress.Add(1)
		return zeroMatch, zeroTarget
	}
	if whitelistTarget != "" {
		return whitelistMatch, whitelistTarget
	}
	return Decision{Action: ActionNone, Reason: ReasonNoMatch, Enabled: true}, ""
}

// CanonicalQueryDomain 把 DNS 报文里的域名规范化为小写且无尾点的展示形式。
func CanonicalQueryDomain(domain string) string {
	return canonicalQueryName(domain)
}

func evaluateSnapshot(snap *snapshot, domain string) Decision {
	name := canonicalQueryName(domain)
	if snap == nil || !snap.enabled {
		return Decision{
			Domain:  name,
			Action:  ActionNone,
			Reason:  ReasonDisabled,
			Enabled: false,
		}
	}
	// 白名单优先：命中即放行。
	if rule, ok := snap.whitelist.matchRule(name); ok {
		return Decision{
			Domain:      name,
			Action:      ActionNone,
			Reason:      ReasonWhitelist,
			MatchedRule: rule,
			Enabled:     true,
		}
	}
	if snap.blockRules == 0 {
		return Decision{
			Domain:  name,
			Action:  ActionNone,
			Reason:  ReasonNoMatch,
			Enabled: true,
		}
	}
	// NXDOMAIN 先查：父级 NXDOMAIN 规则要能盖住更具体的 0.0.0.0 规则。
	if rule, ok := snap.nxdomain.matchRule(name); ok {
		return Decision{
			Domain:      name,
			Action:      ActionNXDomain,
			Reason:      ReasonNXDomain,
			MatchedRule: rule,
			Enabled:     true,
		}
	}
	if rule, ok := snap.zeroAddr.matchRule(name); ok {
		return Decision{
			Domain:      name,
			Action:      ActionZeroAddress,
			Reason:      ReasonZeroAddress,
			MatchedRule: rule,
			Enabled:     true,
		}
	}
	if rule, ok := snap.customBlock.matchRule(name); ok {
		return Decision{
			Domain:      name,
			Action:      ActionZeroAddress,
			Reason:      ReasonZeroAddress,
			MatchedRule: rule,
			Enabled:     true,
		}
	}
	return Decision{
		Domain:  name,
		Action:  ActionNone,
		Reason:  ReasonNoMatch,
		Enabled: true,
	}
}

// RecordActivity 把一次查询路径上的拦截或白名单命中写入内存环形日志（#186）。
func (e *Engine) RecordActivity(event ActivityEvent) {
	if e == nil || e.activity == nil {
		return
	}
	e.activity.record(event)
}

// RecentActivity 返回内存环形日志中的最近记录（最新在前）。
func (e *Engine) RecentActivity() []ActivityEvent {
	if e == nil || e.activity == nil {
		return nil
	}
	return e.activity.snapshot()
}

// ClearActivity 立即清空内存环形日志。
func (e *Engine) ClearActivity() {
	if e == nil || e.activity == nil {
		return
	}
	e.activity.clear()
}

// ActivityVersion 返回活动日志的单调递增版本号，用于 UI 避免每帧重复拷贝切片。
func (e *Engine) ActivityVersion() uint64 {
	if e == nil || e.activity == nil {
		return 0
	}
	return e.activity.currentVersion()
}

// View 返回当前发布的规则条数与开关状态（一次原子读）。
func (e *Engine) View() View {
	snap := e.current.Load()
	if snap == nil {
		return View{}
	}
	return View{
		Enabled:     snap.enabled,
		ZeroAddress: snap.zeroAddr.len() + snap.customBlock.len(),
		NXDomain:    snap.nxdomain.len(),
		Whitelist:   snap.whitelist.len(),
		Pruned:      snap.zeroAddr.pruned + snap.nxdomain.pruned + snap.customBlock.pruned + snap.whitelist.pruned,
	}
}

// Enabled 返回开关状态。
func (e *Engine) Enabled() bool { return e.View().Enabled }

// RuleCount 返回三套规则的总数（白名单也算：它影响裁决）。
func (e *Engine) RuleCount() int {
	view := e.View()
	return view.ZeroAddress + view.NXDomain + view.Whitelist
}

// Stats 返回四个计数器的当前值。
func (e *Engine) Stats() Stats {
	return Stats{
		HitsZeroAddress: e.hitsZeroAddress.Load(),
		HitsNXDomain:    e.hitsNXDomain.Load(),
		HitsWhitelist:   e.hitsWhitelist.Load(),
		Misses:          e.misses.Load(),
	}
}

// canonicalRuleDomain 规范化一条规则里的域名：转小写、去首尾空白、去尾点，
// 然后按 RFC 1123 校验（与白名单、domains 格式的规则同一套口径）；非法
// 条目返回 ok=false。
//
// 规则来自解析过的 blocklist 与校验过的白名单，本来就都是合法域名；引擎
// 这里再查一遍，是为了让「引擎里只可能有合法域名」这条不依赖调用方
// （状态文件可以被手工改，缓存文件也可以被手工改）。
//
// 全程不分配内存（输入已经规范时），所以几十万条规则重建也很快。
// canonicalRuleDomainWithDots 单趟校验已经规范化的小写域名并同时统计 '.' 数量；
// 若存在空白、大写或尾点则回退到 canonicalRuleDomain 完整规范化路径（#189）。
func canonicalRuleDomainWithDots(domain string) (string, int, bool) {
	if len(domain) == 0 || len(domain) > MaxDomainLength || domain[len(domain)-1] == '.' {
		canonical, ok := canonicalRuleDomain(domain)
		if !ok {
			return "", 0, false
		}
		return canonical, countDots(canonical), true
	}
	labelLen := 0
	dots := 0
	hasNonNumeric := false
	var lastByte byte
	for i := 0; i < len(domain); i++ {
		c := domain[i]
		if c == '.' {
			if labelLen == 0 || labelLen > maxLabelLength || lastByte == '-' {
				canonical, ok := canonicalRuleDomain(domain)
				if !ok {
					return "", 0, false
				}
				return canonical, countDots(canonical), true
			}
			dots++
			labelLen = 0
			lastByte = 0
			continue
		}
		if labelLen == 0 && c == '-' {
			return "", 0, false
		}
		switch {
		case c >= 'a' && c <= 'z':
			hasNonNumeric = true
		case c == '-':
			hasNonNumeric = true
		case c >= '0' && c <= '9':
		default:
			canonical, ok := canonicalRuleDomain(domain)
			if !ok {
				return "", 0, false
			}
			return canonical, countDots(canonical), true
		}
		labelLen++
		lastByte = c
	}
	if !hasNonNumeric || labelLen == 0 || labelLen > maxLabelLength || lastByte == '-' {
		return "", 0, false
	}
	return domain, dots, true
}

func canonicalRuleDomain(domain string) (string, bool) {
	name := strings.ToLower(strings.TrimSpace(domain))
	name = strings.TrimSuffix(name, ".")
	if checkDomain(name) != nil {
		return "", false
	}
	return name, true
}

// canonicalQueryName 规范化查询里的域名：转小写、去首尾空白、去尾点。
//
// 查询里的域名来自网络，可能是任意形状；匹配语义只认标签边界，所以这里
// 只需要去掉尾点（`ad.example.com.` 与 `ad.example.com` 是同一个域名）并
// 转小写。
//
// **不做合法性校验、也不提前返回**：空域名与根域名（`.`）匹配不到任何规则
// （规则里不可能有空域名），它们就是普通的「未命中」，要照常计入 misses。
// 差分测试抓到过这个差别：提前返回会让 misses 比源项目少一个。
//
// 与源项目的两处有意差别（源项目的引擎假定调用方已经规范化）：
//
//   - 转小写：源项目不转，`ADS.example.com` 在那边匹配不上 `ads.example.com`；
//   - 去尾点：源项目的 server 会先 trim 掉尾点，引擎自己不做。
//
// 两处都是「更宽容」，不会让本该拦的域名漏过去。
func canonicalQueryName(domain string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
}
