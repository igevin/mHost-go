// Package adblocksvc 把广告屏蔽接成界面能用的服务。
//
// 分工：
//
//   - internal/adblock：状态、缓存、抓取、解析、匹配引擎（都不含界面）；
//   - 这一层：把状态放在内存里、磁盘上、引擎里三处对齐，并给界面一组
//     「改完就生效」的操作；
//   - internal/desktop：页面与呈现。
//
// # 一把锁管状态
//
// `adblock.Refresher` 与 `adblock.CompileRules` 都**不加锁**（#125），调用
// 方负责串行化对同一个 State 的读写。这一层用 `mu` 把「读状态 → 改 → 写
// 回」整段包起来，界面渲染与后台刷新就不会互相覆盖。
//
// 抓取**不**在 `mu` 里：网络慢的时候界面还得能读状态。所以刷新是
// 「锁内拷一份 → 锁外抓取 → 锁内只把抓取结果那几栏写回去」，这样抓取
// 期间用户改的白名单、开关、来源列表都不会被覆盖。
package adblocksvc

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/igevin/mHost-go/internal/adblock"
)

// ErrSourceNotFound 表示来源不存在（被删了，或者 id 写错了）。
var ErrSourceNotFound = errors.New("ad block source not found")

// maxAutoRefreshHours 是自动刷新间隔的上限（一年）。
//
// 没有上限的话，足够大的小时数会让 time.Duration 溢出成负值，
// time.NewTimer(负值) 立刻触发 —— 自动刷新变成不停抓取的忙循环。源项目
// 里这个字段是 u32，手工编辑或旧文件都可能带来这种值。
const maxAutoRefreshHours = 8760

// defaultAutoRefreshIdle 是自动刷新被关掉时的复查间隔。
//
// 关掉的时候不该每毫秒轮询，但用户随时可能再打开：隔一会儿看一眼就够
// 了。
const defaultAutoRefreshIdle = time.Minute

// defaultAutoRefreshStartupDelay 是启动后首次到期巡检的延迟（#184）。
// 避开应用启动高峰，同时确保跨重启/休眠后已过期的来源能尽快补刷，
// 不再无条件等满一整轮（如 24 小时）。
const defaultAutoRefreshStartupDelay = 30 * time.Second

// defaultAutoRefreshCheckInterval 是自动刷新定期用墙钟检查到期来源的周期。
// 即使 macOS 休眠导致单调时钟暂停，唤醒后最多一个巡检周期就能发现过期来源。
const defaultAutoRefreshCheckInterval = 15 * time.Minute

// defaultAutoRefreshFailureBackoff 是自动刷新对失败来源的最小重试间隔，
// 避免断网或故障源在每次巡检时被反复轰炸（手动刷新不受此限制）。
const defaultAutoRefreshFailureBackoff = time.Hour

// defaultRefreshConcurrency 是 RefreshAll / 批量到期刷新时的最大并发抓取数。
const defaultRefreshConcurrency = 3

// SourceInput 是界面填进来的来源内容。
type SourceInput struct {
	Name               string
	URL                string
	Response           adblock.Response
	Format             adblock.Format
	RulesLimitOverride *int
}

// InvalidDomainEntry 记录批量添加中校验失败的单条输入及原因（#187）。
type InvalidDomainEntry struct {
	Input  string
	Reason string
}

// DomainBatchResult 汇总一次批量添加白名单或自定义屏蔽域名的处理结果（#187）。
type DomainBatchResult struct {
	Added   []string
	Skipped []string
	Invalid []InvalidDomainEntry
}

// Option 配置服务。
type Option func(*Service)

// WithClock 换时钟（测试用）。
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// WithIDGenerator 换来源 id 的生成方式（测试用）。
func WithIDGenerator(generate func() string) Option {
	return func(s *Service) { s.newID = generate }
}

// WithFetcher 换抓取器（测试用；生产用默认的 30 秒 / 64 MiB）。
func WithFetcher(fetcher *adblock.Fetcher) Option {
	return func(s *Service) { s.fetcher = fetcher }
}

// WithEngine 换一个引擎实例（测试用）。
func WithEngine(engine *adblock.Engine) Option {
	return func(s *Service) { s.engine = engine }
}

// WithAutoRefreshTick 覆盖「间隔小时数 → 实际等待时长」（测试用）。
func WithAutoRefreshTick(tick func(hours int) time.Duration) Option {
	return func(s *Service) { s.tick = tick }
}

// WithAutoRefreshIdle 覆盖自动刷新关掉时的复查间隔（测试用）。
func WithAutoRefreshIdle(idle time.Duration) Option {
	return func(s *Service) { s.idle = idle }
}

// WithAutoRefreshStartupDelay 覆盖启动后首次到期巡检的延迟（测试用）。
func WithAutoRefreshStartupDelay(delay time.Duration) Option {
	return func(s *Service) { s.startupDelay = delay }
}

// WithAutoRefreshCheckInterval 覆盖周期性到期巡检的间隔（测试用）。
func WithAutoRefreshCheckInterval(interval time.Duration) Option {
	return func(s *Service) { s.checkInterval = interval }
}

// WithAutoRefreshFailureBackoff 覆盖自动刷新对失败来源的退避时间（测试用）。
func WithAutoRefreshFailureBackoff(backoff time.Duration) Option {
	return func(s *Service) { s.failureBackoff = backoff }
}

// WithOnEffectiveChange 注册「裁决结果发生变化」后的通知回调（#183）。
//
// 回调总在所有内部锁之外执行，用于驱动 DNS 运行时刷新系统 DNS 缓存。
func WithOnEffectiveChange(fn func()) Option {
	return func(s *Service) { s.onEffectiveChange = fn }
}

// WithAsyncStartup 让服务在广告屏蔽已开启的冷启动场景下，于后台异步编译缓存规则，
// 不阻塞应用主窗口启动；调用方可在 DNS 服务启动前调用 WaitReady 确保无漏拦空窗（#189）。
func WithAsyncStartup() Option {
	return func(s *Service) { s.asyncStartup = true }
}

// Service 是广告屏蔽的服务。
type Service struct {
	store          *adblock.Store
	engine         *adblock.Engine
	refresher      *adblock.Refresher
	fetcher        *adblock.Fetcher
	now            func() time.Time
	newID          func() string
	tick           func(hours int) time.Duration
	idle           time.Duration
	startupDelay   time.Duration
	checkInterval  time.Duration
	failureBackoff time.Duration
	asyncStartup   bool

	// stateVersion 在状态、问题列表、自定义屏蔽或 CNAME 开关变化时单调递增，
	// 供 UI 跳过无变化时的每帧加锁深拷贝（#189）。
	stateVersion atomic.Uint64
	// rulesCompiled 标记来源缓存规则是否已经至少编译过一次（关闭态冷启动延后编译，#189）。
	rulesCompiled atomic.Bool
	// readyCh 在启用态异步冷启动编译完成后关闭；同步启动或关闭态启动时为 nil。
	readyCh   chan struct{}
	startupWg sync.WaitGroup

	// mu 保护 state、customBlocks、cnameCloaking、三份 issues 与临时暂停状态。
	mu              sync.Mutex
	state           adblock.State
	customBlocks    []string
	cnameCloaking   bool
	loadIssues      []adblock.Issue
	pausedUntil     time.Time
	pauseTimer      *time.Timer
	pauseGen        uint64
	pausedUntilNano atomic.Int64
	// blockIssues 是上一次全量编译里与来源、缓存有关的问题；whitelistIssues
	// 是白名单的问题。分开存：改白名单只重算白名单那一份，不重读缓存
	// （#138）。
	blockIssues     []adblock.Issue
	whitelistIssues []adblock.Issue
	// compileMu 串行化编译。编译在状态锁**之外**做（几十万条规则要几百
	// 毫秒，不能把界面读状态堵住），但必须串行。
	compileMu sync.Mutex
	// engineMu 串行化「读最新状态 → 写引擎」这一小段。
	//
	// 全量编译很长，中间用户可能切了开关、改了白名单（走增量路径，不等
	// 编译）。谁最后写引擎，谁读到的就必须是**最新**状态 —— 否则编译结束时
	// 那份旧快照会把用户刚做的改动盖掉（磁盘说已开启、引擎却是关的）。
	//
	// 锁序：compileMu → engineMu → mu。增量路径只拿 engineMu → mu。
	engineMu sync.Mutex
	// beforeEngineApply 在「读完最新状态、准备写引擎」的那一刻被调用（持有
	// engineMu）。只给测试用：把这段窗口撑开，才能确定性地验证「引擎内容
	// 永远等于最新状态」这条并发不变量。生产里是 nil。
	beforeEngineApply func()
	// compile 编译规则；测试可以换成能卡住的实现，验证编译期间状态锁是
	// 松的。
	compile func(store *adblock.Store, state adblock.State) (adblock.Rules, []adblock.Issue)
	// closed 用原子量而不是状态锁：退出清理不能被一次卡住的抓取拖住。
	closed atomic.Bool

	// refreshMu 串行化刷新：两个刷新同时写同一个缓存文件、同时改同一个
	// 来源记录，只会让「谁赢了」变得不可解释。
	refreshMu sync.Mutex

	// onEffectiveChange 在会改变当前 DNS 拦截裁决的操作完成后回调（#183）。
	// 单独一把 RWMutex 保护，调用时总在锁外，不与 mu/engineMu/compileMu 成环。
	onEffectiveChangeMu sync.RWMutex
	onEffectiveChange   func()

	// onPauseChange 在临时暂停自动到期或变更时回调（用于唤醒 UI/托盘刷新，#187）。
	onPauseChangeMu sync.RWMutex
	onPauseChange   func()

	autoMu     sync.Mutex
	autoCancel context.CancelFunc
	autoWg     sync.WaitGroup
	// settingsChanged 在自动刷新的设置变了的时候被通知（缓冲 1，非阻塞）。
	// 等待期间必须能被打断：否则用户把间隔从 24 小时改成 1 小时，实际还要
	// 等最多 24 小时才按新间隔抓取，看起来就像设置没生效。
	settingsChanged chan struct{}
}

// New 打开 dataDir 下的 adblock.json 与 adblock-cache/。
//
// 状态文件读不出来（权限等）时返回错误：广告屏蔽是可选功能，起不来时
// 应用照常可用，但界面必须能说出「为什么没有广告屏蔽」，不能拿一份默认
// 状态去覆盖用户的配置。
func New(dataDir string, options ...Option) (*Service, error) {
	service := &Service{
		store:           adblock.NewStore(dataDir),
		engine:          adblock.NewEngine(),
		now:             time.Now,
		newID:           newUUID,
		tick:            func(hours int) time.Duration { return time.Duration(hours) * time.Hour },
		idle:            defaultAutoRefreshIdle,
		startupDelay:    defaultAutoRefreshStartupDelay,
		checkInterval:   defaultAutoRefreshCheckInterval,
		failureBackoff:  defaultAutoRefreshFailureBackoff,
		settingsChanged: make(chan struct{}, 1),
	}
	for _, option := range options {
		option(service)
	}
	if service.fetcher == nil {
		service.fetcher = adblock.NewFetcher()
	}
	if service.compile == nil {
		service.compile = adblock.CompileRules
	}
	service.refresher = adblock.NewRefresherWithOptions(service.store, service.fetcher, adblock.RefresherOptions{
		Now: service.now,
	})

	// 上一次崩溃留下的临时文件先清掉（#125）：临时文件不是状态，清掉
	// 不影响任何配置。清不掉只是脏，不该拦住启动。
	var loadIssues []adblock.Issue
	if _, err := service.store.SweepTemporaries(); err != nil {
		loadIssues = append(loadIssues, adblock.Issue{
			Code:     "temporaries_not_swept",
			Severity: adblock.SeverityWarning,
			Message:  "leftover temporary files from a previous run could not be removed",
			Detail:   err.Error(),
		})
	}

	state, issues, err := service.store.Load()
	if err != nil {
		return nil, fmt.Errorf("load the ad block state: %w", err)
	}
	if state.RefreshIntervalHours > maxAutoRefreshHours {
		loadIssues = append(loadIssues, adblock.Issue{
			Code:     "refresh_interval_too_large",
			Severity: adblock.SeverityWarning,
			Message: fmt.Sprintf(
				"the automatic refresh interval is %d hours, which is longer than a year; it is treated as %d hours",
				state.RefreshIntervalHours, maxAutoRefreshHours,
			),
			Detail: "set the interval on the Ad Blocking page",
		})
	}
	customCfg, customIssues, err := service.store.LoadCustomConfig()
	if err != nil {
		loadIssues = append(loadIssues, adblock.Issue{
			Code:     "custom_blocks_unreadable",
			Severity: adblock.SeverityWarning,
			Message:  "The custom blocked domains list could not be read.",
			Detail:   err.Error(),
		})
	} else {
		loadIssues = append(loadIssues, customIssues...)
	}
	service.state = state
	service.customBlocks = customCfg.Domains
	service.cnameCloaking = customCfg.CNAMECloaking
	service.engine.SetCNAMECloaking(customCfg.CNAMECloaking)
	service.loadIssues = append(loadIssues, issues...)

	// 仅加载轻量白名单与自定义屏蔽；是否读取大缓存取决于总开关与启动模式（#189）：
	//  - 关闭态：跳过重读几十万条来源缓存，延迟到首次 SetEnabled(true) 时按需编译；
	//  - 开启态 + asyncStartup：后台异步编译，不阻塞主窗口，DNS 启动前通过 WaitReady 同步；
	//  - 开启态 + 同步模式（单测默认）：同步完成编译。
	whitelist, whitelistIssues := adblock.CompileWhitelist(state)
	service.whitelistIssues = whitelistIssues
	service.engine.Apply(adblock.Rules{
		CustomBlocks: customCfg.Domains,
		Whitelist:    whitelist,
	}, false)
	service.stateVersion.Store(1)

	if state.Enabled {
		if service.asyncStartup {
			ready := make(chan struct{})
			service.readyCh = ready
			service.startupWg.Add(1)
			go func() {
				defer service.startupWg.Done()
				defer close(ready)
				if service.closed.Load() {
					return
				}
				service.syncEngine()
			}()
		} else {
			service.syncEngine()
		}
	} else if len(state.Sources) == 0 {
		// 没有任何远程来源时无需延迟编译。
		service.rulesCompiled.Store(true)
	}
	return service, nil
}

// withCompiler 换编译器（测试用：验证编译期间状态锁是松的）。
func withCompiler(compile func(store *adblock.Store, state adblock.State) (adblock.Rules, []adblock.Issue)) Option {
	return func(s *Service) { s.compile = compile }
}

// syncEngine 全量编译并换入引擎。
//
// 编译在状态锁之外做：锁内拷一份状态，锁外读缓存、建规则集，锁内只把
// 问题存回去（#138）。compileMu 保证串行，且后进来的编译读到的是更新的
// 状态 —— 最终生效的一定是最新状态。
func (s *Service) syncEngine() {
	s.compileMu.Lock()
	defer s.compileMu.Unlock()

	s.mu.Lock()
	state := cloneState(s.state)
	s.mu.Unlock()

	rules, issues := s.compile(s.store, state)
	blockIssues, _ := splitIssues(issues)

	// 编译期间状态可能又变了：开关、白名单与自定义屏蔽必须在**最新**状态上取，
	// 屏蔽规则用这次编译的结果（缓存是这次编译读的；期间来源变了会有下一次编译跟上）。
	s.engineMu.Lock()
	defer s.engineMu.Unlock()
	s.mu.Lock()
	current := s.state
	enabled := current.Enabled && s.pausedUntil.IsZero()
	custom := append([]string(nil), s.customBlocks...)
	whitelist, whitelistIssues := adblock.CompileWhitelist(current)
	s.blockIssues = blockIssues
	s.whitelistIssues = whitelistIssues
	s.mu.Unlock()

	rules.CustomBlocks = custom
	rules.Whitelist = whitelist
	s.runBeforeEngineApply()
	s.engine.Apply(rules, enabled)
	s.rulesCompiled.Store(true)
	s.stateVersion.Add(1)
}

// WaitReady 等待启用态异步冷启动的首次规则编译完成（#189）。
// 关闭态启动或同步启动时立即返回 nil；若 ctx 取消或超时则返回 ctx.Err()。
func (s *Service) WaitReady(ctx context.Context) error {
	if s == nil || s.readyCh == nil {
		return nil
	}
	select {
	case <-s.readyCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// StateVersion 无锁返回状态/问题列表的单调递增版本号，供 UI 按需同步快照（#189）。
func (s *Service) StateVersion() uint64 {
	if s == nil {
		return 0
	}
	return s.stateVersion.Load()
}

// runBeforeEngineApply 跑测试钩子（生产里什么都不做）。
func (s *Service) runBeforeEngineApply() {
	if s.beforeEngineApply != nil {
		s.beforeEngineApply()
	}
}

// applyEnabled 把引擎的开关对齐到最新状态（兼顾临时暂停态）。
func (s *Service) applyEnabled() {
	s.engineMu.Lock()
	defer s.engineMu.Unlock()
	s.mu.Lock()
	enabled := s.state.Enabled && s.pausedUntil.IsZero()
	s.mu.Unlock()
	s.runBeforeEngineApply()
	s.engine.SetEnabled(enabled)
}

// splitIssues 把编译问题拆成「与来源、缓存有关」和「白名单」两份。
//
// 白名单问题由 CompileWhitelist 单独算得出来；这里按问题码分，而不是按
// 顺序切 —— 顺序会随编译器的实现变化而悄悄错位。
func splitIssues(issues []adblock.Issue) (block, whitelist []adblock.Issue) {
	for _, issue := range issues {
		if issue.Code == "invalid_whitelist_entry" {
			whitelist = append(whitelist, issue)
			continue
		}
		block = append(block, issue)
	}
	return block, whitelist
}

// Directory 返回状态与缓存所在的目录。
func (s *Service) Directory() string { return s.store.Directory() }

// Engine 返回广告屏蔽引擎。
//
// 引擎内部是原子快照，DNS server 直接持有它：规则与开关变化会立刻在查询
// 路径上生效，不需要重启 DNS 模式，也不需要通知 server。
func (s *Service) Engine() *adblock.Engine { return s.engine }

// View 返回引擎当前的规则数与开关（界面展示用）。
func (s *Service) View() adblock.View { return s.engine.View() }

// Stats 返回拦截统计。
func (s *Service) Stats() adblock.Stats { return s.engine.Stats() }

// Explain 只读评估某个域名在当前开关与规则下的裁决结果，不修改统计计数与活动日志（#186）。
func (s *Service) Explain(domain string) adblock.Decision {
	return s.engine.Explain(domain)
}

// RecentActivity 返回最近记录的拦截与白名单放行事件（最新在前，#186）。
func (s *Service) RecentActivity() []adblock.ActivityEvent {
	return s.engine.RecentActivity()
}

// ClearActivity 清空内存中的近期活动记录（#186）。
func (s *Service) ClearActivity() {
	s.engine.ClearActivity()
}

// ActivityVersion 返回近期活动日志的版本号，供 UI 按需刷新快照。
func (s *Service) ActivityVersion() uint64 {
	return s.engine.ActivityVersion()
}

// State 返回状态的一份拷贝。调用方改了它不会影响服务。
func (s *Service) State() adblock.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneState(s.state)
}

// Issues 返回需要界面展示的问题：读状态时发现的（文件损坏、非法 id、
// 不认识的枚举）与加载规则时发现的（没有缓存、缓存为空、白名单条目非法、
// 来源没有 URL）。两边不重复（#125）。
func (s *Service) Issues() []adblock.Issue {
	s.mu.Lock()
	defer s.mu.Unlock()
	issues := make([]adblock.Issue, 0, len(s.loadIssues)+len(s.blockIssues)+len(s.whitelistIssues))
	issues = append(issues, s.loadIssues...)
	issues = append(issues, s.blockIssues...)
	issues = append(issues, s.whitelistIssues...)
	return issues
}

// SetOnEffectiveChange 设置（或清除）「裁决结果发生变化」后的通知回调（#183）。
//
// 回调总在所有内部锁之外执行，用于驱动 DNS 运行时刷新系统 DNS 缓存。
func (s *Service) SetOnEffectiveChange(fn func()) {
	s.onEffectiveChangeMu.Lock()
	s.onEffectiveChange = fn
	s.onEffectiveChangeMu.Unlock()
}

// SetOnPauseChange 设置临时暂停到期自动恢复时的通知回调（用于唤醒 UI/托盘，#187）。
func (s *Service) SetOnPauseChange(fn func()) {
	s.onPauseChangeMu.Lock()
	s.onPauseChange = fn
	s.onPauseChangeMu.Unlock()
}

// notifyEffectiveChange 在锁外触发有效变更回调。
func (s *Service) notifyEffectiveChange() {
	s.onEffectiveChangeMu.RLock()
	fn := s.onEffectiveChange
	s.onEffectiveChangeMu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (s *Service) notifyPauseChange() {
	s.onPauseChangeMu.RLock()
	fn := s.onPauseChange
	s.onPauseChangeMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// PausedUntil 无锁返回当前是否处于临时暂停状态以及预计恢复时间（#187）。
func (s *Service) PausedUntil() (time.Time, bool) {
	nano := s.pausedUntilNano.Load()
	if nano == 0 {
		return time.Time{}, false
	}
	return time.Unix(0, nano), true
}

// PauseFor 临时暂停广告屏蔽指定时长（仅内存生效，不把 adblock.json 改为关闭，#187）。
// 到期后自动恢复引擎并刷新系统 DNS 缓存。
func (s *Service) PauseFor(duration time.Duration) error {
	if duration <= 0 {
		return errors.New("pause duration must be positive")
	}
	if s.closed.Load() {
		return errors.New("the ad block service is closed")
	}
	s.mu.Lock()
	if !s.state.Enabled {
		s.mu.Unlock()
		return errors.New("ad blocking is already off")
	}
	wasEffective := s.pausedUntil.IsZero()
	if s.pauseTimer != nil {
		s.pauseTimer.Stop()
	}
	s.pauseGen++
	gen := s.pauseGen
	until := s.now().Add(duration)
	s.pausedUntil = until
	s.pausedUntilNano.Store(until.UnixNano())
	s.pauseTimer = time.AfterFunc(duration, func() {
		s.resumeFromTimer(gen)
	})
	s.mu.Unlock()

	s.applyEnabled()
	if wasEffective {
		s.notifyEffectiveChange()
	}
	return nil
}

// Resume 手动提前结束临时暂停并立即恢复广告屏蔽（#187）。
func (s *Service) Resume() {
	s.mu.Lock()
	if s.pausedUntil.IsZero() {
		s.mu.Unlock()
		return
	}
	s.stopPauseLocked()
	shouldNotify := s.state.Enabled
	s.mu.Unlock()

	s.applyEnabled()
	if shouldNotify {
		s.notifyEffectiveChange()
	}
}

func (s *Service) resumeFromTimer(gen uint64) {
	if s.closed.Load() {
		return
	}
	s.mu.Lock()
	if s.pauseGen != gen || s.pausedUntil.IsZero() {
		s.mu.Unlock()
		return
	}
	s.stopPauseLocked()
	shouldNotify := s.state.Enabled
	s.mu.Unlock()

	s.applyEnabled()
	if shouldNotify {
		s.notifyEffectiveChange()
	}
	s.notifyPauseChange()
}

func (s *Service) stopPauseLocked() {
	if s.pauseTimer != nil {
		s.pauseTimer.Stop()
		s.pauseTimer = nil
	}
	s.pauseGen++
	s.pausedUntil = time.Time{}
	s.pausedUntilNano.Store(0)
}

// SetEnabled 开或关广告屏蔽。
//
// 走增量路径：只换引擎的开关，规则原样沿用（不重读缓存、不重建规则集，
// #138）。开关是用户最常点的按钮，规则可能有几十万条。
func (s *Service) SetEnabled(enabled bool) error {
	wasEnabled := false
	if err := s.commitState(func(state *adblock.State) error {
		wasEnabled = state.Enabled
		state.Enabled = enabled
		return nil
	}); err != nil {
		return err
	}
	s.mu.Lock()
	wasPaused := !s.pausedUntil.IsZero()
	if wasPaused {
		s.stopPauseLocked()
	}
	s.mu.Unlock()

	if enabled && !s.rulesCompiled.Load() {
		// 关闭态冷启动跳过了来源缓存读取：首次开启时按需全量编译一次（#189）。
		s.syncEngine()
	} else {
		s.applyEnabled()
	}
	wasEffective := wasEnabled && !wasPaused
	if wasEffective != enabled {
		s.notifyEffectiveChange()
	}
	return nil
}

// SetAutoRefresh 设置自动刷新开关与间隔（小时）。间隔 0 表示不自动刷新。
func (s *Service) SetAutoRefresh(enabled bool, intervalHours int) error {
	if intervalHours < 0 {
		return fmt.Errorf("the refresh interval cannot be negative, got %d", intervalHours)
	}
	if intervalHours > maxAutoRefreshHours {
		return fmt.Errorf(
			"the refresh interval cannot be longer than %d hours (a year), got %d",
			maxAutoRefreshHours, intervalHours,
		)
	}
	if err := s.commit(func(state *adblock.State) error {
		state.AutoRefreshEnabled = enabled
		state.RefreshIntervalHours = intervalHours
		return nil
	}); err != nil {
		return err
	}
	// 让后台循环重新计时：旧的那次等待可能还很长（最多一年）。
	s.notifySettingsChanged()
	return nil
}

// notifySettingsChanged 通知后台循环「设置变了」。非阻塞：通道里已经有一
// 个通知就够了。
func (s *Service) notifySettingsChanged() {
	select {
	case s.settingsChanged <- struct{}{}:
	default:
	}
}

// autoRefreshActive 报告自动刷新现在是不是开着且有间隔。
func (s *Service) autoRefreshActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.AutoRefreshEnabled && s.state.RefreshIntervalHours > 0
}

// AddSource 添加一个来源。新来源默认启用。
func (s *Service) AddSource(input SourceInput) (adblock.Source, error) {
	normalized, err := normalizeSourceInput(input)
	if err != nil {
		return adblock.Source{}, err
	}
	var created adblock.Source
	err = s.commit(func(state *adblock.State) error {
		created = adblock.Source{
			ID:                 s.newID(),
			Name:               normalized.Name,
			URL:                normalized.URL,
			Enabled:            true,
			Response:           normalized.Response,
			Format:             normalized.Format,
			RulesLimitOverride: cloneIntPtr(normalized.RulesLimitOverride),
		}
		state.Sources = append(state.Sources, created)
		return nil
	})
	if err != nil {
		return adblock.Source{}, err
	}
	return created, nil
}

// UpdateSource 改一个来源的名称、地址、应答方式与格式。
//
// 地址或格式变了，旧缓存里的规则就不再是这个来源的规则了 —— 留着它，
// 用户会以为新列表已经在拦。
//
// **先删缓存、再改状态。** 反过来（先落盘新地址、再删缓存）在删失败时会
// 留下「新地址 + 旧规则」这种自相矛盾的状态：用户以为换了列表，拦的还是
// 旧的。删不掉就整个更新不做 —— 来源仍然指向旧地址，旧规则仍然属于它。
func (s *Service) UpdateSource(sourceID string, input SourceInput) error {
	normalized, err := normalizeSourceInput(input)
	if err != nil {
		return err
	}

	s.mu.Lock()
	index := indexOfSource(&s.state, sourceID)
	if index < 0 {
		s.mu.Unlock()
		return ErrSourceNotFound
	}
	current := s.state.Sources[index]
	s.mu.Unlock()

	dropCache := current.URL != normalized.URL || current.Format != normalized.Format
	if dropCache {
		if err := s.store.DeleteCache(sourceID); err != nil {
			return fmt.Errorf(
				"the old cache of this source could not be removed, so the source was left unchanged: %w",
				err,
			)
		}
	}

	effectiveChanged := false
	if err := s.commit(func(state *adblock.State) error {
		index := indexOfSource(state, sourceID)
		if index < 0 {
			return ErrSourceNotFound
		}
		source := &state.Sources[index]
		if state.Enabled && source.Enabled &&
			(source.URL != normalized.URL || source.Format != normalized.Format || source.Response != normalized.Response) {
			effectiveChanged = true
		}
		source.Name = normalized.Name
		source.URL = normalized.URL
		source.Response = normalized.Response
		source.Format = normalized.Format
		source.RulesLimitOverride = cloneIntPtr(normalized.RulesLimitOverride)
		return nil
	}); err != nil {
		if !dropCache {
			return err
		}
		// 缓存已经删了、状态没改成：引擎要跟磁盘一致（旧规则不能继续在
		// 引擎里冒充「当前来源的规则」），并按**最新**状态判断是否需要刷系统缓存。
		s.syncEngine()
		s.mu.Lock()
		stillActive := s.state.Enabled
		if idx := indexOfSource(&s.state, sourceID); idx >= 0 {
			stillActive = stillActive && s.state.Sources[idx].Enabled
		} else {
			stillActive = false
		}
		s.mu.Unlock()
		if stillActive {
			s.notifyEffectiveChange()
		}
		return fmt.Errorf("the old cache was removed but the source could not be updated: %w", err)
	}
	if effectiveChanged {
		s.notifyEffectiveChange()
	}
	return nil
}

// SetSourceEnabled 启用或停用一个来源。
func (s *Service) SetSourceEnabled(sourceID string, enabled bool) error {
	effectiveChanged := false
	if err := s.commit(func(state *adblock.State) error {
		index := indexOfSource(state, sourceID)
		if index < 0 {
			return ErrSourceNotFound
		}
		if state.Sources[index].Enabled != enabled {
			effectiveChanged = state.Enabled
			state.Sources[index].Enabled = enabled
		}
		return nil
	}); err != nil {
		return err
	}
	if effectiveChanged {
		s.notifyEffectiveChange()
	}
	return nil
}

// RemoveSource 删除一个来源，连同它的缓存。
func (s *Service) RemoveSource(sourceID string) error {
	effectiveChanged := false
	err := s.commit(func(state *adblock.State) error {
		index := indexOfSource(state, sourceID)
		if index < 0 {
			return ErrSourceNotFound
		}
		effectiveChanged = state.Enabled && state.Sources[index].Enabled
		state.Sources = append(state.Sources[:index], state.Sources[index+1:]...)
		return nil
	})
	if err != nil {
		return err
	}
	if effectiveChanged {
		s.notifyEffectiveChange()
	}
	if err := s.store.DeleteCache(sourceID); err != nil {
		return fmt.Errorf("the source was removed but its cache file could not be deleted: %w", err)
	}
	return nil
}

// AddWhitelist 把一个域名加进白名单。
func (s *Service) AddWhitelist(raw string) error {
	domain, err := adblock.NormalizeDomain(raw)
	if err != nil {
		return fmt.Errorf("invalid whitelist entry: %w", err)
	}
	effectiveChanged := false
	if err := s.commitState(func(state *adblock.State) error {
		for _, existing := range state.Whitelist {
			if existing == domain {
				return fmt.Errorf("%q is already in the whitelist", domain)
			}
		}
		effectiveChanged = state.Enabled
		state.Whitelist = append(state.Whitelist, domain)
		return nil
	}); err != nil {
		return err
	}
	s.applyWhitelist()
	if effectiveChanged {
		s.notifyEffectiveChange()
	}
	return nil
}

// applyWhitelist 只重算白名单：编译白名单、换进引擎、更新白名单那一份
// 问题。不读缓存（#138）。
func (s *Service) applyWhitelist() {
	s.engineMu.Lock()
	defer s.engineMu.Unlock()

	s.mu.Lock()
	state := s.state
	s.mu.Unlock()

	whitelist, issues := adblock.CompileWhitelist(state)
	s.runBeforeEngineApply()
	s.engine.SetWhitelist(whitelist)

	s.mu.Lock()
	s.whitelistIssues = issues
	s.mu.Unlock()
	s.stateVersion.Add(1)
}

// AddWhitelistBatch 解析多行/逗号/空白分隔的域名并批量加入白名单（#187）。
// 合法新条目一次原子落盘并刷新白名单引擎；重复条目记入 Skipped，非法条目记入 Invalid。
func (s *Service) AddWhitelistBatch(raw string) (DomainBatchResult, error) {
	tokens := splitDomainBatchTokens(raw)
	if len(tokens) == 0 {
		return DomainBatchResult{}, errors.New("invalid whitelist entry: domain is empty")
	}

	var result DomainBatchResult
	effectiveChanged := false
	err := s.commitState(func(state *adblock.State) error {
		existing := make(map[string]struct{}, len(state.Whitelist))
		for _, item := range state.Whitelist {
			existing[item] = struct{}{}
		}
		for _, token := range tokens {
			domain, normErr := adblock.NormalizeDomain(token)
			if normErr != nil {
				result.Invalid = append(result.Invalid, InvalidDomainEntry{
					Input:  token,
					Reason: normErr.Error(),
				})
				continue
			}
			if _, dup := existing[domain]; dup {
				result.Skipped = append(result.Skipped, domain)
				continue
			}
			existing[domain] = struct{}{}
			state.Whitelist = append(state.Whitelist, domain)
			result.Added = append(result.Added, domain)
		}
		if len(result.Added) == 0 {
			// 没有需要落盘的变更：用哨兵错误跳过无谓写盘。
			return errNoopBatch
		}
		effectiveChanged = state.Enabled && s.pausedUntil.IsZero()
		return nil
	})
	if err != nil && !errors.Is(err, errNoopBatch) {
		return result, err
	}
	if len(result.Added) > 0 {
		s.applyWhitelist()
		if effectiveChanged {
			s.notifyEffectiveChange()
		}
	}
	return result, nil
}

var errNoopBatch = errors.New("no batch changes to persist")

// CNAMECloaking 无锁返回当前是否开启 CNAME 伪装检测（#188）。
func (s *Service) CNAMECloaking() bool {
	return s.engine.CNAMECloaking()
}

// SetCNAMECloaking 开关 CNAME 伪装检测并落盘到独立侧车文件（#188）。
func (s *Service) SetCNAMECloaking(enabled bool) error {
	s.mu.Lock()
	changed := s.cnameCloaking != enabled
	if err := s.store.SaveCustomConfig(adblock.CustomConfig{
		Domains:       s.customBlocks,
		CNAMECloaking: enabled,
	}); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("save CNAME cloaking setting: %w", err)
	}
	s.cnameCloaking = enabled
	effective := changed && s.state.Enabled && s.pausedUntil.IsZero()
	s.mu.Unlock()

	s.engine.SetCNAMECloaking(enabled)
	s.stateVersion.Add(1)
	if effective {
		s.notifyEffectiveChange()
	}
	return nil
}

// CustomBlocks 返回自定义手动屏蔽域名列表的拷贝（#187）。
func (s *Service) CustomBlocks() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.customBlocks))
	copy(out, s.customBlocks)
	return out
}

// AddCustomBlockBatch 批量添加自定义手动屏蔽域名，写入独立侧车文件并同步引擎（#187）。
func (s *Service) AddCustomBlockBatch(raw string) (DomainBatchResult, error) {
	tokens := splitDomainBatchTokens(raw)
	if len(tokens) == 0 {
		return DomainBatchResult{}, errors.New("invalid blocked domain: domain is empty")
	}

	var result DomainBatchResult
	s.mu.Lock()
	next := make([]string, len(s.customBlocks))
	copy(next, s.customBlocks)
	existing := make(map[string]struct{}, len(next))
	for _, item := range next {
		existing[item] = struct{}{}
	}
	for _, token := range tokens {
		domain, normErr := adblock.NormalizeDomain(token)
		if normErr != nil {
			result.Invalid = append(result.Invalid, InvalidDomainEntry{
				Input:  token,
				Reason: normErr.Error(),
			})
			continue
		}
		if _, dup := existing[domain]; dup {
			result.Skipped = append(result.Skipped, domain)
			continue
		}
		existing[domain] = struct{}{}
		next = append(next, domain)
		result.Added = append(result.Added, domain)
	}
	if len(result.Added) == 0 {
		s.mu.Unlock()
		return result, nil
	}
	if err := s.store.SaveCustomConfig(adblock.CustomConfig{
		Domains:       next,
		CNAMECloaking: s.cnameCloaking,
	}); err != nil {
		s.mu.Unlock()
		return DomainBatchResult{}, fmt.Errorf("save custom blocked domains: %w", err)
	}
	s.customBlocks = next
	effectiveChanged := s.state.Enabled && s.pausedUntil.IsZero()
	s.mu.Unlock()

	s.applyCustomBlocks()
	s.stateVersion.Add(1)
	if effectiveChanged {
		s.notifyEffectiveChange()
	}
	return result, nil
}

// applyCustomBlocks 增量更新引擎里的自定义屏蔽集合，不重读来源缓存（#187）。
func (s *Service) applyCustomBlocks() {
	s.engineMu.Lock()
	defer s.engineMu.Unlock()

	s.mu.Lock()
	custom := append([]string(nil), s.customBlocks...)
	s.mu.Unlock()

	s.runBeforeEngineApply()
	s.engine.SetCustomBlocks(custom)
}

// RemoveCustomBlock 从自定义手动屏蔽列表中移除一个域名（#187）。
func (s *Service) RemoveCustomBlock(raw string) error {
	domain, err := adblock.NormalizeDomain(raw)
	if err != nil {
		return fmt.Errorf("invalid blocked domain: %w", err)
	}
	s.mu.Lock()
	idx := -1
	for i, existing := range s.customBlocks {
		if existing == domain {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return fmt.Errorf("%q is not in the custom blocked list", domain)
	}
	next := make([]string, 0, len(s.customBlocks)-1)
	next = append(next, s.customBlocks[:idx]...)
	next = append(next, s.customBlocks[idx+1:]...)
	if err := s.store.SaveCustomConfig(adblock.CustomConfig{
		Domains:       next,
		CNAMECloaking: s.cnameCloaking,
	}); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("save custom blocked domains: %w", err)
	}
	s.customBlocks = next
	effectiveChanged := s.state.Enabled && s.pausedUntil.IsZero()
	s.mu.Unlock()

	s.applyCustomBlocks()
	s.stateVersion.Add(1)
	if effectiveChanged {
		s.notifyEffectiveChange()
	}
	return nil
}

func splitDomainBatchTokens(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == ';' || r == ' ' || r == '\t'
	})
}

// RemoveWhitelist 把一个域名从白名单里去掉。
func (s *Service) RemoveWhitelist(raw string) error {
	domain, err := adblock.NormalizeDomain(raw)
	if err != nil {
		return fmt.Errorf("invalid whitelist entry: %w", err)
	}
	effectiveChanged := false
	if err := s.commitState(func(state *adblock.State) error {
		for index, existing := range state.Whitelist {
			if existing == domain {
				effectiveChanged = state.Enabled
				state.Whitelist = append(state.Whitelist[:index], state.Whitelist[index+1:]...)
				return nil
			}
		}
		return fmt.Errorf("%q is not in the whitelist", domain)
	}); err != nil {
		return err
	}
	s.applyWhitelist()
	if effectiveChanged {
		s.notifyEffectiveChange()
	}
	return nil
}

// Refresh 刷新一个来源。
//
// 失败时旧规则继续生效（adblock.Refresher 的约定），失败原因写进来源
// 记录并作为错误返回 —— 界面必须能说出「为什么没更新」。
func (s *Service) Refresh(ctx context.Context, sourceID string) error {
	// 串行化刷新，但不持有状态锁：抓取慢的时候界面还得能读状态。
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	if s.closed.Load() {
		return errors.New("the ad block service is closed")
	}
	s.mu.Lock()
	if indexOfSource(&s.state, sourceID) < 0 {
		s.mu.Unlock()
		return ErrSourceNotFound
	}
	working := cloneState(s.state)
	s.mu.Unlock()

	// 发起时这个来源长什么样：写回之前要核对它有没有被改过或删掉。
	var startedWith adblock.Source
	if source := working.FindSource(sourceID); source != nil {
		startedWith = *source
	}

	refreshOutcome, refreshErr := s.refresher.RefreshWithOutcome(ctx, &working, sourceID)

	outcome, saveErr, rulesChanged := s.applyRefreshResultWithChange(sourceID, startedWith, working, refreshErr == nil && !refreshOutcome.NotModified)
	// 引擎跟磁盘走：缓存已经写好了，存不下状态也不能让规则和缓存对不上。
	// 编译在状态锁之外做（#138）：几十万条规则要几百毫秒，不能把界面读
	// 状态堵住。
	s.syncEngine()
	if rulesChanged {
		s.notifyEffectiveChange()
	}
	if outcome != nil {
		return outcome
	}
	if refreshErr != nil {
		return refreshErr
	}
	if saveErr != nil {
		return fmt.Errorf("the rules were fetched but the state could not be saved: %w", saveErr)
	}
	return nil
}

// applyRefreshResult 在锁内把抓取结果写回状态（保留既有签名供单测直调）。
func (s *Service) applyRefreshResult(sourceID string, startedWith adblock.Source, working adblock.State) (outcome error, saveErr error) {
	outcome, saveErr, _ = s.applyRefreshResultWithChange(sourceID, startedWith, working, false)
	return outcome, saveErr
}

// applyRefreshResultWithChange 在锁内把抓取结果写回状态，并报告本次刷新是否
// 改变了当前启用中的屏蔽规则（用于触发系统 DNS 缓存刷新）。
//
// 返回三个值：outcome 是这次刷新要报给调用方的（来源被删、被改）；
// saveErr 是「规则抓到了但状态存不下」；rulesChanged 表示生效中的屏蔽规则
// 发生了实际变化（写入了新缓存或丢弃了旧缓存）。
func (s *Service) applyRefreshResultWithChange(sourceID string, startedWith adblock.Source, working adblock.State, cacheUpdated bool) (outcome error, saveErr error, rulesChanged bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	index := indexOfSource(&s.state, sourceID)
	if index < 0 {
		// 抓取期间来源被删了：刚写进去的缓存没人清理，会留下孤儿文件。
		// 删掉它，并当作失败处理。
		if err := s.store.DeleteCache(sourceID); err != nil {
			return fmt.Errorf("%w: it was removed while it was being refreshed (and its cache could not be deleted: %v)", ErrSourceNotFound, err), nil, false
		}
		return fmt.Errorf("%w: it was removed while it was being refreshed", ErrSourceNotFound), nil, false
	}
	fetched := working.FindSource(sourceID)
	if current := s.state.Sources[index]; current.URL != startedWith.URL || formatChangedBySomeoneElse(current, startedWith, fetched) {
		// 抓取期间用户换了地址或格式：抓到的规则属于旧来源，不能冒充新
		// 来源的规则生效 —— 否则用户以为换到了新列表，拦的还是旧列表，
		// 而界面上显示「刚刚抓取成功」。
		if err := s.store.DeleteCache(sourceID); err != nil {
			return fmt.Errorf("the source was changed while it was being refreshed, and the fetched rules could not be discarded: %w", err), nil, false
		}
		message := "the source was changed while it was being refreshed; the fetched rules were discarded"
		failedAt := s.now().UTC()
		next := cloneState(s.state)
		next.Sources[index].LastError = &message
		next.Sources[index].LastRefreshFailedAt = &failedAt
		// 缓存已经删了：上一次成功抓取的规则数与时间没有对应物，留着会让
		// 界面同时显示「N 条规则」和「还没有缓存」两条互相矛盾的信息。
		next.Sources[index].RuleCount = 0
		next.Sources[index].LastFetchedAt = nil
		if err := s.store.Save(next); err == nil {
			s.state = next
			s.stateVersion.Add(1)
		}
		return errors.New(message), nil, s.state.Enabled && current.Enabled
	}

	next := cloneState(s.state)
	activeTarget := false
	if fetched != nil {
		// 只写回「抓取结果」那几栏：抓取期间用户可能改了名称、地址、
		// 开关或应答方式，那些不该被一次抓取覆盖。
		target := &next.Sources[indexOfSource(&next, sourceID)]
		activeTarget = next.Enabled && target.Enabled
		target.LastFetchedAt = fetched.LastFetchedAt
		target.LastError = fetched.LastError
		target.RuleCount = fetched.RuleCount
		target.ETag = fetched.ETag
		target.LastRefreshDurationMS = fetched.LastRefreshDurationMS
		target.LastRefreshFailedAt = fetched.LastRefreshFailedAt
		// 探测改写了格式（声明的格式读不顺）：要落盘，否则下次启动又读不出来。
		// 落盘的值只能是 hosts / domains —— 两个应用共用这份文件。
		if fetched.Format != "" {
			target.Format = fetched.Format
		}
	}
	if err := s.store.Save(next); err != nil {
		return nil, err, cacheUpdated && activeTarget
	}
	s.state = next
	s.stateVersion.Add(1)
	return nil, nil, cacheUpdated && activeTarget
}

// formatChangedBySomeoneElse 报告来源的格式是不是被**这次刷新以外**的人改
// 过的。
//
// 格式会被刷新自己改写（#147：声明的格式读不顺时探测并回写），所以「格式
// 变了」不等于「用户改了来源」—— 混为一谈会让重叠的刷新互相判定成「来源
// 被改过」，进而删掉缓存、把规则数清零，广告屏蔽静默失效。今天 Refresh 全
// 程持有 refreshMu，两次刷新不会重叠；这里把判定写对，是为了以后出现不串
// 行的刷新路径时不踩坑。
func formatChangedBySomeoneElse(current, startedWith adblock.Source, fetched *adblock.Source) bool {
	if current.Format == startedWith.Format {
		return false
	}
	// 现在的格式正是这次刷新实际用的那个：回写生效了，不是别人改的。
	return fetched == nil || current.Format != fetched.Format
}

// RefreshAll 并发刷新所有启用的来源（有界并发，结束后合并一次引擎重建）。
// 上下文取消后不再派发剩余来源（#184）。
func (s *Service) RefreshAll(ctx context.Context) []adblock.RefreshResult {
	s.mu.Lock()
	var ids []string
	for _, source := range s.state.Sources {
		if source.Enabled {
			ids = append(ids, source.ID)
		}
	}
	s.mu.Unlock()
	return s.refreshSources(ctx, ids)
}

// refreshSources 有界并发刷新指定来源集合，并合并为单次引擎重建与单次有效变更通知。
func (s *Service) refreshSources(ctx context.Context, ids []string) []adblock.RefreshResult {
	if len(ids) == 0 || ctx.Err() != nil {
		return nil
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	if s.closed.Load() {
		closedErr := errors.New("the ad block service is closed")
		results := make([]adblock.RefreshResult, len(ids))
		for i, id := range ids {
			results[i] = adblock.RefreshResult{SourceID: id, Err: closedErr}
		}
		return results
	}

	// 按调用顺序去重，避免同一批里两个 worker 同时写同一个来源的缓存文件。
	uniqueIDs := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}

	// 锁内一次拍出各来源起始快照：抓取在锁外并发执行，写回时用起始快照核对并发修改。
	type refreshTask struct {
		id          string
		startedWith adblock.Source
		found       bool
	}
	tasks := make([]refreshTask, len(uniqueIDs))
	s.mu.Lock()
	for i, id := range uniqueIDs {
		if source := s.state.FindSource(id); source != nil {
			tasks[i] = refreshTask{id: id, startedWith: *source, found: true}
		} else {
			tasks[i] = refreshTask{id: id}
		}
	}
	s.mu.Unlock()

	results := make([]adblock.RefreshResult, len(tasks))
	executed := make([]bool, len(tasks))
	var anyExecuted atomic.Bool
	var anyRulesChanged atomic.Bool

	sem := make(chan struct{}, defaultRefreshConcurrency)
	var wg sync.WaitGroup

	for i, task := range tasks {
		if ctx.Err() != nil {
			break
		}
		executed[i] = true
		if !task.found {
			results[i] = adblock.RefreshResult{SourceID: task.id, Err: ErrSourceNotFound}
			continue
		}
		select {
		case sem <- struct{}{}:
			if ctx.Err() != nil {
				<-sem
				executed[i] = false
				goto waitDone
			}
		case <-ctx.Done():
			executed[i] = false
			goto waitDone
		}
		anyExecuted.Store(true)
		wg.Add(1)
		go func(index int, t refreshTask) {
			defer wg.Done()
			defer func() { <-sem }()

			working := adblock.State{Sources: []adblock.Source{t.startedWith}}
			refreshOutcome, refreshErr := s.refresher.RefreshWithOutcome(ctx, &working, t.id)
			outcome, saveErr, rulesChanged := s.applyRefreshResultWithChange(
				t.id, t.startedWith, working, refreshErr == nil && !refreshOutcome.NotModified,
			)
			if rulesChanged {
				anyRulesChanged.Store(true)
			}
			var finalErr error
			switch {
			case outcome != nil:
				finalErr = outcome
			case refreshErr != nil:
				finalErr = refreshErr
			case saveErr != nil:
				finalErr = fmt.Errorf("the rules were fetched but the state could not be saved: %w", saveErr)
			}
			results[index] = adblock.RefreshResult{SourceID: t.id, Err: finalErr}
		}(i, task)
	}

waitDone:
	wg.Wait()

	if anyExecuted.Load() {
		s.syncEngine()
		if anyRulesChanged.Load() {
			s.notifyEffectiveChange()
		}
	}

	out := make([]adblock.RefreshResult, 0, len(tasks))
	for i := range tasks {
		if executed[i] {
			out = append(out, results[i])
		}
	}
	return out
}

// dueSourceIDs 用墙钟时间找出当前已到期的启用来源（#184）。
//
// 失败来源在退避期内暂跳过，避免离线或故障源在每次巡检时反复尝试；
// 手动 Refresh / RefreshAll 不走此过滤。
func (s *Service) dueSourceIDs(now time.Time, interval time.Duration) []string {
	backoff := minPositiveDuration(s.failureBackoff, interval)
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, source := range s.state.Sources {
		if !source.Enabled {
			continue
		}
		if source.LastRefreshFailedAt != nil {
			if sinceFailure := now.Sub(*source.LastRefreshFailedAt); sinceFailure >= 0 && sinceFailure < backoff {
				continue
			}
		}
		if source.LastFetchedAt == nil || now.Sub(*source.LastFetchedAt) >= interval || !s.store.HasCache(source.ID) {
			ids = append(ids, source.ID)
		}
	}
	return ids
}

// refreshDue 仅刷新已到期的启用来源。
func (s *Service) refreshDue(ctx context.Context) {
	s.mu.Lock()
	enabled := s.state.AutoRefreshEnabled
	hours := s.state.RefreshIntervalHours
	s.mu.Unlock()
	if !enabled || hours <= 0 {
		return
	}
	interval := s.tick(clampAutoRefreshHours(hours))
	ids := s.dueSourceIDs(s.now(), interval)
	if len(ids) == 0 {
		return
	}
	s.refreshSources(ctx, ids)
}

func minPositiveDuration(a, b time.Duration) time.Duration {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a < b {
		return a
	}
	return b
}

// StartAutoRefresh 启动后台自动刷新。重复调用或 Close 之后调用均为空操作。
//
// 自动刷新被关掉时不会退出循环，只是隔一会儿再看一眼设置：用户随时
// 可能再打开它。
func (s *Service) StartAutoRefresh(ctx context.Context) {
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	if s.closed.Load() || s.autoCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	s.autoCancel = cancel
	s.autoWg.Add(1)
	go func() {
		defer s.autoWg.Done()
		s.autoRefreshLoop(ctx)
	}()
}

// Close 停掉后台刷新与临时暂停计时器并等待后台刷新退出。可以重复调用。
func (s *Service) Close() {
	s.closed.Store(true)

	s.mu.Lock()
	s.stopPauseLocked()
	s.mu.Unlock()

	s.autoMu.Lock()
	cancel := s.autoCancel
	s.autoCancel = nil
	s.autoMu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.autoWg.Wait()
	s.startupWg.Wait()
}

func (s *Service) autoRefreshLoop(ctx context.Context) {
	initial := true
	for {
		s.mu.Lock()
		enabled := s.state.AutoRefreshEnabled
		hours := s.state.RefreshIntervalHours
		s.mu.Unlock()

		wait := s.idle
		if enabled && hours > 0 {
			interval := s.tick(clampAutoRefreshHours(hours))
			if initial {
				wait = minPositiveDuration(s.startupDelay, interval)
			} else {
				wait = minPositiveDuration(s.checkInterval, interval)
			}
		} else {
			initial = true
		}
		timer := time.NewTimer(wait)
		interrupted := false
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.settingsChanged:
			// 设置变了：重新读一遍、重新按新间隔评估，不立即硬抓。
			interrupted = true
			initial = true
		case <-timer.C:
		}
		timer.Stop()
		if interrupted {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		initial = false
		// 到期时再确认一次：等待期间用户可能已经把它关掉了。
		if s.autoRefreshActive() {
			s.refreshDue(ctx)
		}
	}
}

// commitState 在锁内做「拷贝 → 改 → 落盘 → 换入」，**不同步引擎**。
//
// 落盘失败时内存状态不变：界面上「改了」而磁盘上没改，下一次启动就回到
// 旧值，那比直接报错更糟。
//
// 引擎由调用方决定怎么同步：改屏蔽规则的走 commit（全量编译），改开关、
// 白名单的走增量路径（#138）。
func (s *Service) commitState(mutate func(*adblock.State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneState(s.state)
	if err := mutate(&next); err != nil {
		return err
	}
	if err := s.store.Save(next); err != nil {
		return fmt.Errorf("save the ad block state: %w", err)
	}
	s.state = next
	s.stateVersion.Add(1)
	return nil
}

// commit 改状态并全量同步引擎（改了来源、缓存会变）。
func (s *Service) commit(mutate func(*adblock.State) error) error {
	if err := s.commitState(mutate); err != nil {
		return err
	}
	s.syncEngine()
	return nil
}

// normalizeSourceInput 校验界面填进来的来源内容。
func normalizeSourceInput(input SourceInput) (SourceInput, error) {
	normalized := SourceInput{
		Name:               strings.TrimSpace(input.Name),
		URL:                strings.TrimSpace(input.URL),
		Response:           input.Response,
		Format:             input.Format,
		RulesLimitOverride: cloneIntPtr(input.RulesLimitOverride),
	}
	if normalized.RulesLimitOverride != nil {
		limit := *normalized.RulesLimitOverride
		if limit < 1 {
			return SourceInput{}, fmt.Errorf("the rules limit must be at least 1, got %d", limit)
		}
		if limit > adblock.AbsoluteMaxRulesPerSource {
			return SourceInput{}, fmt.Errorf(
				"the rules limit cannot exceed %d, got %d",
				adblock.AbsoluteMaxRulesPerSource, limit,
			)
		}
	}
	if normalized.Name == "" {
		return SourceInput{}, errors.New("the source name is empty")
	}
	if err := adblock.ValidateSourceURL(normalized.URL); err != nil {
		return SourceInput{}, fmt.Errorf("invalid source url: %w", err)
	}
	switch normalized.Response {
	case adblock.ResponseZeroAddress, adblock.ResponseNXDomain:
	default:
		return SourceInput{}, fmt.Errorf(
			"unknown response %q; use %q or %q",
			normalized.Response, adblock.ResponseZeroAddress, adblock.ResponseNXDomain,
		)
	}
	switch normalized.Format {
	case adblock.FormatHosts, adblock.FormatDomains:
	default:
		return SourceInput{}, fmt.Errorf(
			"unknown format %q; use %q or %q",
			normalized.Format, adblock.FormatHosts, adblock.FormatDomains,
		)
	}
	return normalized, nil
}

// clampAutoRefreshHours 把小时数夹进 [1, maxAutoRefreshHours]：下界防住
// 「0 小时 = 不停抓取」，上界防住 time.Duration 溢出。
func clampAutoRefreshHours(hours int) int {
	if hours < 1 {
		return 1
	}
	if hours > maxAutoRefreshHours {
		return maxAutoRefreshHours
	}
	return hours
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func indexOfSource(state *adblock.State, sourceID string) int {
	for index := range state.Sources {
		if state.Sources[index].ID == sourceID {
			return index
		}
	}
	return -1
}

// cloneState 拷贝状态。
//
// 切片要新建：调用方（以及刷新器）会改元素。指针字段是共享的，但它们只
// 会被整体替换，不会被就地改写。未知的 JSON 字段（extra）随结构体一起
// 拷贝，存回去时原样保留。
func cloneState(state adblock.State) adblock.State {
	cloned := state
	cloned.Sources = make([]adblock.Source, len(state.Sources))
	copy(cloned.Sources, state.Sources)
	cloned.Whitelist = make([]string, len(state.Whitelist))
	copy(cloned.Whitelist, state.Whitelist)
	return cloned
}

// newUUID 生成一个 v4 UUID。
func newUUID() string {
	var buffer [16]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		// crypto/rand 读不出来是环境出了大问题；用一个时间戳兜底总比 panic
		// 掉整个应用好，来源 id 不需要保密。
		return fmt.Sprintf("%016x-0000-4000-8000-000000000000", time.Now().UnixNano())
	}
	buffer[6] = (buffer[6] & 0x0f) | 0x40
	buffer[8] = (buffer[8] & 0x3f) | 0x80
	return fmt.Sprintf(
		"%x-%x-%x-%x-%x",
		buffer[0:4], buffer[4:6], buffer[6:8], buffer[8:10], buffer[10:16],
	)
}
