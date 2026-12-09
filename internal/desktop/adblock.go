package desktop

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/igevin/mHost-go/internal/adblock"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/adblocksvc"
)

// 广告屏蔽页面（#109）。
//
// 这一层只做两件事：把服务的状态翻译成用户能懂的话，把用户的操作交给
// 服务。规则、缓存、抓取都在 internal/adblock 与 internal/app/adblocksvc
// 里，页面不碰。
//
// 词汇：界面上说「广告来源」「白名单」「已拦截 N 次」，不说 blocklist、
// 快照、trie、引擎、缓存 —— 用户不需要知道这些，而且它们会让人以为
// 界面在说别的东西。

// AdBlockModel 是广告屏蔽页面。
type AdBlockModel struct {
	// Service 是广告屏蔽服务。为 nil 表示这台机器上读不出状态，页面必须
	// 显示原因而不是把开关藏起来（与 DNS 模式不可用同一规矩）。
	Service *adblocksvc.Service
	// UnavailableReason 是 Service 为 nil 时的技术原因。
	UnavailableReason string
	// DNSRunning 报告 DNS 模式是否在跑。
	//
	// 广告屏蔽依赖 DNS 模式：DNS 模式没开时规则不会生效。nil 视为没开。
	DNSRunning func() bool
	// LocalRuleMatch 查询某个域名是否被本地 DNS 规则覆盖（本地规则优先于广告屏蔽）。
	// 可选：nil 表示当前上下文无法检查本地 DNS 规则。
	LocalRuleMatch func(domain string) (address string, ok bool)
	// OnOpenDNS 打开 DNS 页面（#147 闭环）：DNS 页能跳到广告屏蔽，反过来
	// 也要能跳回去 —— 页面自己不知道导航怎么切，由壳层接上。
	OnOpenDNS func()
	// Async 在后台跑（刷新要联网，不能卡住界面）。
	Async func(func())
	// Dispatch 回到界面线程。
	Dispatch func(func())
	// AutoRefreshOnAdd 控制添加来源后是否自动触发一次后台抓取（默认开启，#185）。
	AutoRefreshOnAdd bool

	Problem *app.UIError
	// BusyLabel 是进行中的操作说明（空表示没有）。
	BusyLabel string

	// 表单。
	NewName        string
	NewURL         string
	NewResponse    adblock.Response
	NewFormat      adblock.Format
	NewRulesLimit  string
	WhitelistInput string
	// WhitelistFilter 是白名单列表的关键字筛选输入（#187）。
	WhitelistFilter string
	// CustomBlockInput 与 CustomBlocksOpen 管理自定义手动屏蔽域名（#187）。
	CustomBlockInput string
	CustomBlocksOpen bool
	// EditingSourceID 非空表示当前弹窗处于编辑已有来源模式，空表示添加新来源（#187）。
	EditingSourceID string
	// AddSourceOpen 表示「添加/编辑来源」对话框开着（#147/#187）：表单不再常驻
	// 卡片里，默认收起。
	AddSourceOpen bool
	// PendingRemoveSource 非空时展示删除来源的二次确认对话框（#175）。
	PendingRemoveSource string
	// advancedOpen 是添加对话框里「高级选项」的折叠状态。
	advancedOpen bool
	// addSourceNameTouched / addSourceURLTouched 避免刚打开添加对话框就标红（#175）。
	addSourceNameTouched bool
	addSourceURLTouched  bool
	// addSourceProblem 是添加对话框里的内联错误：全局通知位在弹层之外，
	// 弹层里要自己把原因摆出来。
	addSourceProblem string
	// IntervalInput 是自动刷新间隔的输入框（文本）。
	//
	// 它是**草稿**：`Load()` 每帧都会被调用，不能拿状态去覆盖用户正在
	// 输入的内容（AI Review：否则输入的 "6" 下一帧就被旧值冲掉，Apply
	// 永远读到旧值）。只在首次加载与成功提交之后才同步。
	IntervalInput string
	// intervalInitialized 表示输入框已经从状态同步过一次。
	intervalInitialized bool
	// CheckDomainInput 是域名裁决测试器的输入框（#186）。
	CheckDomainInput string
	// ActivityOpen 控制「Recent activity」折叠面板是否展开（默认收起，#186）。
	ActivityOpen bool
	// ActivityFilter 是近期活动列表的关键字过滤框（#186）。
	ActivityFilter string

	// closed 表示页面已经关闭：之后不再发起刷新，也不再把后台结果写回
	// 模型（窗口已经销毁了）。
	closed atomic.Bool
	// refreshCtx 是刷新用的上下文，Close 时取消。
	refreshCtx    context.Context
	refreshCancel context.CancelFunc

	// State / Rules / Stats / Issues / Activity / CustomBlocks / PausedUntil 是最近一次从服务读回来的快照。
	State               adblock.State
	Rules               adblock.View
	Stats               adblock.Stats
	Issues              []adblock.Issue
	Activity            []adblock.ActivityEvent
	CustomBlocks        []string
	CNAMECloaking       bool
	PausedUntil         time.Time
	lastService         *adblocksvc.Service
	stateLoaded         bool
	lastStateVersion    uint64
	activityLoaded      bool
	lastActivityVersion uint64
}

// NewAdBlockModel 构造页面。
func NewAdBlockModel(service *adblocksvc.Service) *AdBlockModel {
	refreshCtx, refreshCancel := context.WithCancel(context.Background())
	return &AdBlockModel{
		Service:          service,
		Async:            func(fn func()) { go fn() },
		Dispatch:         func(fn func()) { fn() },
		AutoRefreshOnAdd: true,
		NewResponse:      adblock.ResponseZeroAddress,
		// 格式不再是用户要选的：默认 hosts，读不顺时服务端会探测并回写。
		NewFormat:     adblock.FormatHosts,
		refreshCtx:    refreshCtx,
		refreshCancel: refreshCancel,
	}
}

// Close 停掉进行中的刷新，并让之后的后台结果不再写回模型。
//
// 不做这两件事的话，用户在刷新途中退出应用，后台 goroutine 会继续联网
// 抓取（最长 30 秒），再把结果 dispatch 回已经销毁的窗口（AI Review）。
func (m *AdBlockModel) Close() {
	m.closed.Store(true)
	if m.refreshCancel != nil {
		m.refreshCancel()
	}
}

// Load 从服务读回快照。
//
// 稳态渲染帧（StateVersion 与 ActivityVersion 均未变化）只做无锁原子读
// （View/Stats/CNAMECloaking/PausedUntil），跳过加锁深拷贝 State/Issues/
// CustomBlocks/Activity（#189）。
func (m *AdBlockModel) Load() {
	if m.Service == nil {
		m.State = adblock.State{}
		m.Rules = adblock.View{}
		m.Stats = adblock.Stats{}
		m.Issues = nil
		m.Activity = nil
		m.CustomBlocks = nil
		m.CNAMECloaking = false
		m.PausedUntil = time.Time{}
		m.lastService = nil
		m.stateLoaded = false
		m.lastStateVersion = 0
		m.activityLoaded = false
		m.lastActivityVersion = 0
		return
	}
	serviceChanged := m.lastService != m.Service
	if stateVersion := m.Service.StateVersion(); !m.stateLoaded || serviceChanged || stateVersion != m.lastStateVersion {
		m.State = m.Service.State()
		m.Issues = m.Service.Issues()
		m.CustomBlocks = m.Service.CustomBlocks()
		m.lastStateVersion = stateVersion
		m.stateLoaded = true
	}
	m.Rules = m.Service.View()
	m.Stats = m.Service.Stats()
	m.CNAMECloaking = m.Service.CNAMECloaking()
	if until, paused := m.Service.PausedUntil(); paused {
		m.PausedUntil = until
	} else {
		m.PausedUntil = time.Time{}
	}
	if activityVersion := m.Service.ActivityVersion(); !m.activityLoaded || serviceChanged || activityVersion != m.lastActivityVersion {
		m.Activity = m.Service.RecentActivity()
		m.lastActivityVersion = activityVersion
		m.activityLoaded = true
	}
	m.lastService = m.Service
	if !m.intervalInitialized {
		m.IntervalInput = fmt.Sprintf("%d", m.State.RefreshIntervalHours)
		m.intervalInitialized = true
	}
}

// dnsRunning 报告 DNS 模式是否在跑。
func (m *AdBlockModel) dnsRunning() bool {
	return m.DNSRunning != nil && m.DNSRunning()
}

// StatusLine 是状态卡上的一句话。
func (m *AdBlockModel) StatusLine() string {
	if m.Service == nil {
		return "Ad blocking is unavailable"
	}
	if remaining, paused := m.PauseRemaining(); paused {
		return adBlockPausedStatusLine(remaining)
	}
	return adBlockStatusLine(m.State, m.Rules, m.dnsRunning())
}

// IsPaused 报告广告屏蔽当前是否处于临时暂停态（#187）。
func (m *AdBlockModel) IsPaused() bool {
	_, paused := m.PauseRemaining()
	return paused
}

// PauseRemaining 返回临时暂停剩余时长（若未暂停则返回 0, false）。
func (m *AdBlockModel) PauseRemaining() (time.Duration, bool) {
	if m.Service == nil || !m.State.Enabled {
		return 0, false
	}
	until, paused := m.Service.PausedUntil()
	if !paused {
		return 0, false
	}
	remaining := time.Until(until)
	if remaining < 0 {
		remaining = 0
	}
	return remaining, true
}

// PauseFor 临时暂停广告屏蔽指定时长（#187）。
func (m *AdBlockModel) PauseFor(duration time.Duration) {
	m.mutate("Ad blocking could not be paused", func() error {
		return m.Service.PauseFor(duration)
	})
}

// ResumePause 手动提前结束临时暂停（#187）。
func (m *AdBlockModel) ResumePause() {
	if m.Service == nil {
		return
	}
	m.Service.Resume()
	m.Problem = nil
	m.Load()
}

// DependencyNotice 是「广告屏蔽依赖 DNS 模式」那句说明。
func (m *AdBlockModel) DependencyNotice() string {
	return adBlockDependencyNotice(m.dnsRunning())
}

// canOpenDNSMode 报告界面上该不该给「去开 DNS 模式」的入口：DNS 模式没开
// 时才需要（开着时依赖说明根本不渲染）。
func (m *AdBlockModel) canOpenDNSMode() bool {
	return !m.dnsRunning() && m.OnOpenDNS != nil
}

// OpenDNSMode 跳到 DNS 页面。
func (m *AdBlockModel) OpenDNSMode() {
	if m.OnOpenDNS != nil {
		m.OnOpenDNS()
	}
}

// SetEnabled 开或关广告屏蔽。
func (m *AdBlockModel) SetEnabled(enabled bool) {
	m.mutate("Ad blocking could not be changed", func() error { return m.Service.SetEnabled(enabled) })
}

// SetCNAMECloaking 开或关 CNAME 伪装检测（#188）。
func (m *AdBlockModel) SetCNAMECloaking(enabled bool) {
	m.mutate("CNAME cloaking could not be changed", func() error { return m.Service.SetCNAMECloaking(enabled) })
}

// SetAutoRefresh 设置自动刷新开关与间隔（小时）。
func (m *AdBlockModel) SetAutoRefresh(enabled bool, intervalHours int) {
	m.mutate("The automatic refresh could not be changed", func() error {
		return m.Service.SetAutoRefresh(enabled, intervalHours)
	})
}

// SetAutoRefreshEnabled 只切自动刷新的开关。
//
// 间隔是 0 的时候打开开关什么也不会发生（旧版本写下的状态：间隔 0 就是
// 不自动刷新），所以打开时把间隔恢复成 24 小时；否则复选框勾着、实际不
// 刷新，用户会以为它在自动跑（AI Review）。
func (m *AdBlockModel) SetAutoRefreshEnabled(enabled bool) {
	previous := m.State.RefreshIntervalHours
	hours := previous
	if enabled && hours == 0 {
		hours = defaultAutoRefreshHours
	}
	m.SetAutoRefresh(enabled, hours)
	// 只在生效的间隔真的变了时才回写输入框：否则用户改了一半的草稿
	// 会被一次勾选冲掉（AI Review）。
	if m.Problem == nil && m.State.RefreshIntervalHours != previous {
		m.IntervalInput = fmt.Sprintf("%d", m.State.RefreshIntervalHours)
	}
}

// CommitInterval 把输入框里的小时数应用成自动刷新间隔（Enter 提交）。
//
// 开关是复选框的事：这里只改间隔，不会把用户关掉的自动刷新打开。间隔也
// 不再有「0 = 关掉」这个特例（#147）—— 0 与负数直接拒绝，并告诉用户想要
// 关掉就取消勾选。
func (m *AdBlockModel) CommitInterval() {
	text := strings.TrimSpace(m.IntervalInput)
	hours, err := strconv.Atoi(text)
	if err != nil {
		m.Problem = &app.UIError{
			Kind:    app.ErrorWrite,
			Message: "The automatic refresh could not be changed: " + text + " is not a number of hours",
		}
		return
	}
	if hours < 1 {
		m.Problem = &app.UIError{
			Kind: app.ErrorWrite,
			Message: "The automatic refresh could not be changed: the interval must be at least 1 hour — " +
				"uncheck automatic refresh to turn it off",
		}
		return
	}
	m.SetAutoRefresh(m.autoRefreshOn(), hours)
}

// autoRefreshOn 报告界面上「自动刷新」复选框该显示成什么。
func (m *AdBlockModel) autoRefreshOn() bool {
	return m.State.AutoRefreshEnabled && m.State.RefreshIntervalHours > 0
}

// OpenAddSource 打开「添加来源」对话框，并清掉上一次的失败原因。
func (m *AdBlockModel) OpenAddSource() {
	if m.EditingSourceID != "" {
		// 从编辑模式切回添加模式时清空表单，避免把旧来源内容带进新建弹层。
		m.EditingSourceID = ""
		m.NewName = ""
		m.NewURL = ""
		m.NewResponse = adblock.ResponseZeroAddress
		m.NewFormat = adblock.FormatHosts
		m.NewRulesLimit = ""
		m.advancedOpen = false
	}
	m.AddSourceOpen = true
	m.addSourceProblem = ""
	m.addSourceNameTouched = false
	m.addSourceURLTouched = false
}

// OpenEditSource 打开「编辑来源」对话框并回填当前来源字段（#187）。
func (m *AdBlockModel) OpenEditSource(sourceID string) {
	for _, source := range m.State.Sources {
		if source.ID != sourceID {
			continue
		}
		m.EditingSourceID = source.ID
		m.NewName = source.Name
		m.NewURL = source.URL
		m.NewResponse = source.Response
		m.NewFormat = source.Format
		if source.RulesLimitOverride != nil {
			m.NewRulesLimit = strconv.Itoa(*source.RulesLimitOverride)
		} else {
			m.NewRulesLimit = ""
		}
		m.advancedOpen = source.Response != adblock.ResponseZeroAddress || source.RulesLimitOverride != nil
		m.AddSourceOpen = true
		m.addSourceProblem = ""
		m.addSourceNameTouched = false
		m.addSourceURLTouched = false
		return
	}
}

// CancelAddSource 关掉对话框；编辑模式取消时复位表单，添加模式保留草稿方便下次继续填。
func (m *AdBlockModel) CancelAddSource() {
	m.AddSourceOpen = false
	m.addSourceNameTouched = false
	m.addSourceURLTouched = false
	m.addSourceProblem = ""
	if m.EditingSourceID != "" {
		m.EditingSourceID = ""
		m.NewName = ""
		m.NewURL = ""
		m.NewResponse = adblock.ResponseZeroAddress
		m.NewFormat = adblock.FormatHosts
		m.NewRulesLimit = ""
		m.advancedOpen = false
	}
}

// canAddSource 报告表单是否填齐了：缺名称或地址时「Add/Save」不可点，点了也
// 只会得到一条弹层之外的报错。
func (m *AdBlockModel) canAddSource() bool {
	return strings.TrimSpace(m.NewName) != "" && strings.TrimSpace(m.NewURL) != ""
}

// HasSourceURL 报告当前来源列表里是否已经包含相同的地址（忽略首尾空白，
// 协议与主机名不区分大小写，路径保持区分大小写）。
func (m *AdBlockModel) HasSourceURL(rawURL string) bool {
	return m.HasOtherSourceURL("", rawURL)
}

// HasOtherSourceURL 报告除 excludeID 外是否存在相同地址的来源（编辑去重用）。
func (m *AdBlockModel) HasOtherSourceURL(excludeID, rawURL string) bool {
	target := canonicalSourceURL(rawURL)
	if target == "" {
		return false
	}
	for _, source := range m.State.Sources {
		if excludeID != "" && source.ID == excludeID {
			continue
		}
		if canonicalSourceURL(source.URL) == target {
			return true
		}
	}
	return false
}

func canonicalSourceURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return trimmed
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	return parsed.String()
}

func parseRulesLimitInput(raw string) (*int, error) {
	cleaned := strings.TrimSpace(strings.ReplaceAll(raw, ",", ""))
	if cleaned == "" {
		return nil, nil
	}
	value, err := strconv.Atoi(cleaned)
	if err != nil {
		return nil, fmt.Errorf("rules limit %q is not a whole number", strings.TrimSpace(raw))
	}
	if value < 1 {
		return nil, fmt.Errorf("rules limit must be at least 1")
	}
	if value > adblock.AbsoluteMaxRulesPerSource {
		return nil, fmt.Errorf("rules limit cannot exceed %s", formatCount(adblock.AbsoluteMaxRulesPerSource))
	}
	return &value, nil
}

// SaveSource 提交当前添加或编辑来源表单（#187）。
func (m *AdBlockModel) SaveSource() {
	if m.EditingSourceID != "" {
		m.updateEditingSource()
		return
	}
	m.AddSource()
}

// AddSource 按表单添加一个来源。成功后清空表单、关掉对话框并自动后台抓取，
// 失败时留着让用户改，并把原因摆进对话框里（#185）。
func (m *AdBlockModel) AddSource() {
	if m.Service == nil {
		return
	}
	if m.HasSourceURL(m.NewURL) {
		m.addSourceProblem = "This list has already been added."
		return
	}
	limitOverride, err := parseRulesLimitInput(m.NewRulesLimit)
	if err != nil {
		m.addSourceProblem = err.Error()
		return
	}
	created, err := m.Service.AddSource(adblocksvc.SourceInput{
		Name:               m.NewName,
		URL:                m.NewURL,
		Response:           m.NewResponse,
		Format:             m.NewFormat,
		RulesLimitOverride: limitOverride,
	})
	m.finish("The source could not be added", err)
	if err != nil {
		if m.Problem != nil {
			m.addSourceProblem = m.Problem.Message
		}
		return
	}
	m.addSourceProblem = ""
	m.addSourceNameTouched = false
	m.addSourceURLTouched = false
	m.NewName = ""
	m.NewURL = ""
	m.NewRulesLimit = ""
	m.AddSourceOpen = false
	if m.AutoRefreshOnAdd {
		m.RefreshSource(created.ID)
	}
}

func (m *AdBlockModel) updateEditingSource() {
	if m.Service == nil || m.EditingSourceID == "" {
		return
	}
	id := m.EditingSourceID
	if m.HasOtherSourceURL(id, m.NewURL) {
		m.addSourceProblem = "This list has already been added."
		return
	}
	limitOverride, err := parseRulesLimitInput(m.NewRulesLimit)
	if err != nil {
		m.addSourceProblem = err.Error()
		return
	}
	prevURL := ""
	for _, source := range m.State.Sources {
		if source.ID == id {
			prevURL = source.URL
			break
		}
	}
	urlChanged := canonicalSourceURL(prevURL) != canonicalSourceURL(m.NewURL)
	err = m.Service.UpdateSource(id, adblocksvc.SourceInput{
		Name:               m.NewName,
		URL:                m.NewURL,
		Response:           m.NewResponse,
		Format:             m.NewFormat,
		RulesLimitOverride: limitOverride,
	})
	m.finish("The source could not be updated", err)
	if err != nil {
		if m.Problem != nil {
			m.addSourceProblem = m.Problem.Message
		}
		return
	}
	m.addSourceProblem = ""
	m.addSourceNameTouched = false
	m.addSourceURLTouched = false
	m.EditingSourceID = ""
	m.NewName = ""
	m.NewURL = ""
	m.NewResponse = adblock.ResponseZeroAddress
	m.NewFormat = adblock.FormatHosts
	m.NewRulesLimit = ""
	m.advancedOpen = false
	m.AddSourceOpen = false
	if urlChanged && m.AutoRefreshOnAdd {
		m.RefreshSource(id)
	}
}

// AddPreset 一键添加一个内置精选来源，并在成功后自动后台抓取（#185）。
func (m *AdBlockModel) AddPreset(preset adblock.PresetSource) {
	if m.Service == nil || m.BusyLabel != "" {
		return
	}
	if m.HasSourceURL(preset.URL) {
		m.addSourceProblem = "This list has already been added."
		return
	}
	created, err := m.Service.AddSource(adblocksvc.SourceInput{
		Name:     preset.Name,
		URL:      preset.URL,
		Response: preset.Response,
		Format:   preset.Format,
	})
	m.finish("The source could not be added", err)
	if err != nil {
		if m.Problem != nil {
			m.addSourceProblem = m.Problem.Message
		}
		return
	}
	m.addSourceProblem = ""
	m.addSourceNameTouched = false
	m.addSourceURLTouched = false
	m.AddSourceOpen = false
	if m.AutoRefreshOnAdd {
		m.RefreshSource(created.ID)
	}
}

// RequestRemoveSource 把指定来源置为待确认删除目标（#175）。
func (m *AdBlockModel) RequestRemoveSource(sourceID string) {
	if m.BusyLabel != "" || sourceID == "" {
		return
	}
	m.PendingRemoveSource = sourceID
}

// CancelRemoveSource 取消删除来源。
func (m *AdBlockModel) CancelRemoveSource() {
	m.PendingRemoveSource = ""
}

// ConfirmRemoveSource 确认删除待删来源。
func (m *AdBlockModel) ConfirmRemoveSource() {
	if m.PendingRemoveSource == "" || m.BusyLabel != "" {
		return
	}
	id := m.PendingRemoveSource
	m.PendingRemoveSource = ""
	m.RemoveSource(id)
}

// sourceName 返回来源 ID 对应的展示名称，找不到时退回 ID。
func (m *AdBlockModel) sourceName(sourceID string) string {
	for _, source := range m.State.Sources {
		if source.ID == sourceID {
			return source.Name
		}
	}
	return sourceID
}

// SetSourceEnabled 启用或停用一个来源。
func (m *AdBlockModel) SetSourceEnabled(sourceID string, enabled bool) {
	m.mutate("The source could not be changed", func() error {
		return m.Service.SetSourceEnabled(sourceID, enabled)
	})
}

// RemoveSource 删除一个来源。
func (m *AdBlockModel) RemoveSource(sourceID string) {
	m.mutate("The source could not be removed", func() error { return m.Service.RemoveSource(sourceID) })
}

// AddWhitelist 把输入框里的一个或多个域名（支持换行/逗号/空格批量粘贴）加进白名单（#187）。
func (m *AdBlockModel) AddWhitelist() {
	if m.Service == nil {
		return
	}
	result, err := m.Service.AddWhitelistBatch(m.WhitelistInput)
	if err != nil {
		m.finish("The whitelist could not be changed", err)
		return
	}
	if len(result.Invalid) > 0 {
		badInputs := make([]string, 0, len(result.Invalid))
		reasons := make([]string, 0, len(result.Invalid))
		for _, item := range result.Invalid {
			badInputs = append(badInputs, item.Input)
			reasons = append(reasons, fmt.Sprintf("%s (%s)", item.Input, item.Reason))
		}
		// 仅保留非法条目在输入框中方便修正（全部无效且只有一条时保持原样）。
		if len(result.Added) > 0 || len(result.Skipped) > 0 || len(result.Invalid) > 1 {
			m.WhitelistInput = strings.Join(badInputs, ", ")
		}
		headline := "The whitelist could not be changed"
		msg := strings.Join(reasons, "; ")
		if len(result.Added) > 0 {
			headline = fmt.Sprintf("Added %d whitelist %s, skipped %d invalid",
				len(result.Added), domainNoun(len(result.Added)), len(result.Invalid))
		}
		m.finish(headline, fmt.Errorf("%s", msg))
		return
	}
	if len(result.Added) == 0 && len(result.Skipped) > 0 {
		m.finish("The whitelist could not be changed", fmt.Errorf("%q is already in the whitelist", result.Skipped[0]))
		return
	}
	m.WhitelistInput = ""
	m.finish("", nil)
}

// FilteredWhitelist 返回按关键词过滤后的白名单域名列表（#187）。
func (m *AdBlockModel) FilteredWhitelist() []string {
	needle := strings.ToLower(strings.TrimSpace(m.WhitelistFilter))
	if needle == "" {
		return m.State.Whitelist
	}
	out := make([]string, 0, len(m.State.Whitelist))
	for _, domain := range m.State.Whitelist {
		if strings.Contains(strings.ToLower(domain), needle) {
			out = append(out, domain)
		}
	}
	return out
}

// AddCustomBlocks 批量添加自定义手动屏蔽域名（#187）。
func (m *AdBlockModel) AddCustomBlocks() {
	if m.Service == nil {
		return
	}
	result, err := m.Service.AddCustomBlockBatch(m.CustomBlockInput)
	if err != nil {
		m.finish("Custom blocked domains could not be changed", err)
		return
	}
	if len(result.Invalid) > 0 {
		badInputs := make([]string, 0, len(result.Invalid))
		reasons := make([]string, 0, len(result.Invalid))
		for _, item := range result.Invalid {
			badInputs = append(badInputs, item.Input)
			reasons = append(reasons, fmt.Sprintf("%s (%s)", item.Input, item.Reason))
		}
		if len(result.Added) > 0 || len(result.Skipped) > 0 || len(result.Invalid) > 1 {
			m.CustomBlockInput = strings.Join(badInputs, ", ")
		}
		headline := "Custom blocked domains could not be changed"
		msg := strings.Join(reasons, "; ")
		if len(result.Added) > 0 {
			headline = fmt.Sprintf("Blocked %d %s, skipped %d invalid",
				len(result.Added), domainNoun(len(result.Added)), len(result.Invalid))
		}
		m.finish(headline, fmt.Errorf("%s", msg))
		return
	}
	if len(result.Added) == 0 && len(result.Skipped) > 0 {
		m.finish("Custom blocked domains could not be changed", fmt.Errorf("%q is already blocked", result.Skipped[0]))
		return
	}
	m.CustomBlockInput = ""
	m.finish("", nil)
}

func domainNoun(n int) string {
	if n == 1 {
		return "domain"
	}
	return "domains"
}

// RemoveCustomBlock 从自定义手动屏蔽列表中移除一个域名（#187）。
func (m *AdBlockModel) RemoveCustomBlock(domain string) {
	m.mutate("Custom blocked domains could not be changed", func() error {
		return m.Service.RemoveCustomBlock(domain)
	})
}

// RemoveWhitelist 把一个域名从白名单里去掉。
func (m *AdBlockModel) RemoveWhitelist(domain string) {
	m.mutate("The whitelist could not be changed", func() error { return m.Service.RemoveWhitelist(domain) })
}

// AllowDomain 把一个被拦截域名一键加入白名单（#186）。
func (m *AdBlockModel) AllowDomain(domain string) {
	if m.Service == nil {
		return
	}
	if m.IsDomainWhitelisted(domain) {
		return
	}
	m.mutate("The whitelist could not be changed", func() error { return m.Service.AddWhitelist(domain) })
}

// IsDomainWhitelisted 报告该域名是否已被当前白名单（精确或父域）覆盖。
func (m *AdBlockModel) IsDomainWhitelisted(domain string) bool {
	return domainCoveredByWhitelist(domain, m.State.Whitelist)
}

// ClearActivity 清空近期活动日志（#186）。
func (m *AdBlockModel) ClearActivity() {
	if m.Service == nil {
		return
	}
	m.Service.ClearActivity()
	m.Activity = nil
	m.lastActivityVersion = m.Service.ActivityVersion()
	m.activityLoaded = true
}

// FilteredActivity 返回按关键词过滤后的近期活动（匹配查询域名、CNAME 目标或命中规则域名）。
func (m *AdBlockModel) FilteredActivity() []adblock.ActivityEvent {
	needle := strings.ToLower(strings.TrimSpace(m.ActivityFilter))
	if needle == "" {
		return m.Activity
	}
	filtered := make([]adblock.ActivityEvent, 0, len(m.Activity))
	for _, event := range m.Activity {
		if strings.Contains(strings.ToLower(event.Domain), needle) ||
			strings.Contains(strings.ToLower(event.CNAMETarget), needle) ||
			strings.Contains(strings.ToLower(event.MatchedRule), needle) {
			filtered = append(filtered, event)
		}
	}
	return filtered
}

// CheckDomainResult 评估 CheckDomainInput 并返回面向用户的裁决说明（#186）。
// 输入为空时返回空串。
func (m *AdBlockModel) CheckDomainResult() string {
	trimmed := strings.TrimSpace(m.CheckDomainInput)
	if trimmed == "" {
		return ""
	}
	if m.Service == nil {
		return "Ad blocking is unavailable."
	}
	domain, err := adblock.NormalizeDomain(trimmed)
	if err != nil {
		return "Enter a valid domain name (for example, ads.example.com)."
	}
	decision := m.Service.Explain(domain)
	var localAddr string
	var hasLocalRule bool
	if m.LocalRuleMatch != nil {
		localAddr, hasLocalRule = m.LocalRuleMatch(domain)
	}
	return adBlockDecisionLine(decision, localAddr, hasLocalRule, m.dnsRunning())
}

// CheckDomainAllowCandidate 在当前测试的域名正被广告屏蔽拦截且尚未在白名单时，
// 返回规范化域名与 true，供界面提供快捷 Allow 入口。
func (m *AdBlockModel) CheckDomainAllowCandidate() (string, bool) {
	if m.Service == nil {
		return "", false
	}
	domain, err := adblock.NormalizeDomain(strings.TrimSpace(m.CheckDomainInput))
	if err != nil {
		return "", false
	}
	if m.LocalRuleMatch != nil {
		if _, ok := m.LocalRuleMatch(domain); ok {
			return "", false
		}
	}
	decision := m.Service.Explain(domain)
	if !decision.Enabled || decision.Action == adblock.ActionNone {
		return "", false
	}
	if m.IsDomainWhitelisted(domain) {
		return "", false
	}
	return domain, true
}

// RefreshSource 刷新一个来源。联网操作放后台，界面显示进度。
func (m *AdBlockModel) RefreshSource(sourceID string) {
	if m.Service == nil || m.closed.Load() {
		return
	}
	m.beginRefresh("Refreshing the source…")
	m.Async(func() {
		err := m.Service.Refresh(m.refreshCtx, sourceID)
		m.dispatch(func() {
			m.finish("The source could not be refreshed", err)
			m.endRefresh()
		})
	})
}

// RefreshAll 刷新所有启用的来源。
func (m *AdBlockModel) RefreshAll() {
	if m.Service == nil || m.closed.Load() {
		return
	}
	m.beginRefresh("Refreshing the sources…")
	m.Async(func() {
		results := m.Service.RefreshAll(m.refreshCtx)
		var failures []string
		for _, result := range results {
			if result.Err != nil {
				failures = append(failures, result.Err.Error())
			}
		}
		m.dispatch(func() {
			if len(failures) > 0 {
				m.finish("Some sources could not be refreshed", fmt.Errorf("%s", strings.Join(failures, "\n")))
			} else {
				m.finish("", nil)
			}
			m.endRefresh()
		})
	})
}

// mutate 执行一次会改配置的操作。
func (m *AdBlockModel) mutate(headline string, operation func() error) {
	if m.Service == nil {
		return
	}
	m.finish(headline, operation())
}

// finish 记下结果并刷新快照。
func (m *AdBlockModel) finish(headline string, err error) {
	if err != nil {
		m.Problem = adBlockProblem(headline, err)
	} else {
		// 成功就清掉上一次的提示：否则上一次的报错会一直留在通知位里，
		// 说着与事实相反的话。
		m.Problem = nil
	}
	m.Load()
}

// beginRefresh / endRefresh 管理进度说明。
func (m *AdBlockModel) beginRefresh(label string) {
	m.BusyLabel = label
	m.Problem = nil
}

func (m *AdBlockModel) endRefresh() {
	m.BusyLabel = ""
}

func (m *AdBlockModel) dispatch(fn func()) {
	if m.closed.Load() {
		return
	}
	if m.Dispatch != nil {
		m.Dispatch(fn)
		return
	}
	fn()
}

// adBlockProblem 把服务的错误翻译成界面问题。
//
// 原因直接写进 Message：校验类错误（「地址没有协议」「域名里有通配符」）
// 的原因就是用户要看的，藏进可展开的 Detail 里等于没告诉他。Detail 保留
// 完整文本。
func adBlockProblem(headline string, err error) *app.UIError {
	if err == nil {
		return nil
	}
	reason := err.Error()
	if index := strings.IndexByte(reason, '\n'); index >= 0 {
		reason = reason[:index]
	}
	return &app.UIError{
		Kind:    app.ErrorWrite,
		Message: headline + ": " + reason,
		Detail:  err.Error(),
		Cause:   err,
	}
}

// Notifications 暴露页面当前的通知，交给壳层统一展示（#92）。
//
// 抓取失败、解析出 0 条规则这类问题走统一通知位，页面不另起横幅。
func (m *AdBlockModel) Notifications() []Notification {
	var items []Notification
	if m.Service == nil {
		items = append(items, Notification{
			ID:       "adblock.unavailable",
			Scope:    "Ad Blocking",
			Severity: SeverityError,
			Message:  "Ad blocking is unavailable",
			Detail:   m.UnavailableReason,
		})
		return items
	}
	if m.Problem != nil {
		items = append(items, Notification{
			ID:       "adblock.problem",
			Key:      problemKey(m.Problem),
			Scope:    "Ad Blocking",
			Severity: severityForProblem(m.Problem),
			Message:  m.Problem.Message,
			Detail:   m.Problem.Detail,
			Dismiss:  func() { m.Problem = nil },
		})
	}
	for index, issue := range m.Issues {
		items = append(items, Notification{
			ID:       fmt.Sprintf("adblock.issue.%d", index),
			Key:      issue.Code + "\n" + issue.Message,
			Scope:    "Ad Blocking",
			Severity: adBlockIssueSeverity(issue.Severity),
			Message:  issue.Message,
			Detail:   issue.Detail,
		})
	}
	return items
}

func adBlockIssueSeverity(severity adblock.Severity) Severity {
	if severity == adblock.SeverityError {
		return SeverityError
	}
	return SeverityWarning
}

// —— 纯函数：把状态翻译成用户能懂的话 ——

// defaultAutoRefreshHours 是打开自动刷新开关却发现间隔为 0 时用的间隔。
const defaultAutoRefreshHours = 24

// adBlockStatusLine 是状态卡上的一句话。
//
// 「开着」不等于「在拦」：DNS 模式没开时规则不会生效；一个来源都没有
// 规则时也没有东西可拦。这两种情况都要说清楚，不能只显示「已开启」。
func adBlockStatusLine(state adblock.State, view adblock.View, dnsRunning bool) string {
	if !state.Enabled {
		return "Off"
	}
	if !dnsRunning {
		// 原因（依赖 DNS 模式）由依赖说明那一行说，全页只说一次（#147）。
		return "On, but nothing is being blocked"
	}
	rules := view.ZeroAddress + view.NXDomain
	if rules == 0 {
		return "On, but no rules are loaded"
	}
	// 只数启用的来源：暂停的来源一条都不拦，说「from 3 sources」会骗人
	// （AI Review）。
	active := 0
	for _, source := range state.Sources {
		if source.Enabled {
			active++
		}
	}
	if active == 0 {
		noun := "rules"
		if rules == 1 {
			noun = "rule"
		}
		return fmt.Sprintf("On · %s custom %s", formatCount(rules), noun)
	}
	noun := "sources"
	if active == 1 {
		noun = "source"
	}
	return fmt.Sprintf("On · %s rules from %d %s", formatCount(rules), active, noun)
}

// adBlockPausedStatusLine 生成临时暂停时的状态行（#187）。
func adBlockPausedStatusLine(remaining time.Duration) string {
	minutes := pauseRemainingMinutes(remaining)
	if minutes <= 1 {
		return "Paused · resumes in less than 1 min"
	}
	return fmt.Sprintf("Paused · resumes in %d min", minutes)
}

func pauseRemainingMinutes(remaining time.Duration) int {
	if remaining <= 0 {
		return 0
	}
	return int(math.Ceil(remaining.Minutes()))
}

// adBlockDependencyNotice 说明广告屏蔽依赖 DNS 模式。
//
// DNS 模式没开时必须写明白：用户开了广告屏蔽却没开 DNS 模式，界面上要
// 直接说，而不是让他以为广告已经被挡住了。DNS 模式开着时常驻这句是纯
// 噪音（#147），所以那时返回空字符串，页面不渲染这一行。
func adBlockDependencyNotice(dnsRunning bool) string {
	if dnsRunning {
		return ""
	}
	return "Ad blocking only works while DNS mode is on. Turn DNS mode on for it to take effect."
}

// adBlockSourceLine 是一个来源的一行说明。
func adBlockSourceLine(source adblock.Source) string {
	parts := []string{source.Name}
	if !source.Enabled {
		parts = append(parts, "Paused")
		return strings.Join(parts, " · ")
	}
	note := ""
	if source.LastError != nil && *source.LastError != "" {
		if !adblock.IsWarning(*source.LastError) {
			// 真的失败了：规则没更新，这一行只说失败。
			parts = append(parts, "Last refresh failed: "+*source.LastError)
			return strings.Join(parts, " · ")
		}
		// 解析提醒不是失败：规则已经生效，不能说成「刷新失败」让用户反复
		// 重试（#147 review）。提醒与规则数、更新时间并列 —— 只印提醒会让
		// 用户看不到这个来源实际生效的规则数。
		note = *source.LastError
	}
	if source.LastFetchedAt == nil {
		parts = append(parts, "not fetched yet")
	} else {
		parts = append(parts, formatCount(source.RuleCount)+" rules")
		parts = append(parts, "updated "+source.LastFetchedAt.Local().Format("2006-01-02 15:04"))
	}
	if note != "" {
		parts = append(parts, note)
	}
	return strings.Join(parts, " · ")
}

// adBlockAutoRefreshHint 说明自动刷新现在生效的是什么。
//
// 去掉 Apply 按钮之后，间隔只靠 Enter 提交：输入框里的草稿与生效值不同
// 时必须说清楚，否则用户改了数字不按回车，值永远不生效而界面毫无反馈。
func adBlockAutoRefreshHint(state adblock.State, draft string) string {
	if !state.AutoRefreshEnabled || state.RefreshIntervalHours < 1 {
		return "Automatic refresh is off. Sources are only refreshed when you ask."
	}
	effective := fmt.Sprintf("every %d hours", state.RefreshIntervalHours)
	hours, err := strconv.Atoi(strings.TrimSpace(draft))
	switch {
	case err != nil:
		// 非数字提交时也必定被拒：同样不要先邀请用户去按回车。
		return "Sources are refreshed " + effective + ". The hours you typed are not a number of hours."
	case hours < 1:
		// 0 与负数提交时必定被拒：不要先邀请用户去按回车。
		return "Sources are refreshed " + effective +
			". The interval must be at least 1 hour — uncheck automatic refresh to turn it off."
	case hours != state.RefreshIntervalHours:
		return fmt.Sprintf("Sources are refreshed %s. Press Enter to change it to %d hours.", effective, hours)
	default:
		return "Sources are refreshed " + effective + "."
	}
}

// adBlockSourceDetail 只说与默认不同的那部分：默认的应答方式不该印在每一
// 个来源下面（#147）。
//
// 菜单收起来之后，用户仍然要能看出哪些来源不是默认应答方式 —— 不然一个
// 用 NXDOMAIN 的来源在界面上和别的没有任何区别。列表格式不再是用户要关心
// 的概念（添加时自动探测），所以不管来源声明的是什么格式都不说。
func adBlockSourceDetail(source adblock.Source) string {
	var parts []string
	if source.Response != adblock.ResponseZeroAddress {
		parts = append(parts, adBlockResponseLabel(source.Response))
	}
	if source.RulesLimitOverride != nil && *source.RulesLimitOverride > 0 {
		parts = append(parts, fmt.Sprintf("Limit: %s rules", formatCount(*source.RulesLimitOverride)))
	}
	return strings.Join(parts, " · ")
}

// adBlockStatsHeadline 是统计卡的主数字：拦了多少次。
//
// 两种应答方式的命中都是「拦住了」，合并成一个数；界面上不出现
// NXDOMAIN 这个概念（#147）。
func adBlockStatsHeadline(stats adblock.Stats) string {
	blocked := int(stats.HitsZeroAddress + stats.HitsNXDomain)
	noun := "times"
	if blocked == 1 {
		noun = "time"
	}
	return fmt.Sprintf("Blocked %s %s", formatCount(blocked), noun)
}

// adBlockStatsDetail 是统计卡的次要信息：放行了多少。
func adBlockStatsDetail(stats adblock.Stats) string {
	return fmt.Sprintf(
		"%s allowed by the whitelist · %s looked up and allowed",
		formatCount(int(stats.HitsWhitelist)),
		formatCount(int(stats.Misses)),
	)
}

// adBlockResponseLabel 是应答方式的用户说法。
func adBlockResponseLabel(response adblock.Response) string {
	switch response {
	case adblock.ResponseNXDomain:
		return "Report no such domain"
	default:
		return "Answer with an empty address"
	}
}

// domainCoveredByWhitelist 判断 domain 是否与白名单条目完全相同或是其子域（按标签边界）。
func domainCoveredByWhitelist(domain string, whitelist []string) bool {
	name := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if name == "" || len(whitelist) == 0 {
		return false
	}
	for _, raw := range whitelist {
		entry := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
		if entry == "" {
			continue
		}
		if name == entry || strings.HasSuffix(name, "."+entry) {
			return true
		}
	}
	return false
}

// adBlockDecisionLine 把域名裁决结果翻译成用户能懂的一句话（#186）。
func adBlockDecisionLine(decision adblock.Decision, localAddr string, hasLocalRule bool, dnsRunning bool) string {
	if !decision.Enabled {
		return "Ad blocking is off — not blocked."
	}
	if hasLocalRule {
		if localAddr != "" {
			return fmt.Sprintf("Not blocked — matched by a local DNS rule (%s).", localAddr)
		}
		return "Not blocked — matched by a local DNS rule."
	}
	suffix := ""
	if !dnsRunning {
		suffix = " Takes effect when DNS mode is on."
	}
	switch decision.Reason {
	case adblock.ReasonWhitelist:
		return fmt.Sprintf("Allowed by whitelist entry %q.", decision.MatchedRule)
	case adblock.ReasonZeroAddress:
		return fmt.Sprintf("Blocked by rule %q (%s).%s", decision.MatchedRule, adBlockResponseLabel(adblock.ResponseZeroAddress), suffix)
	case adblock.ReasonNXDomain:
		return fmt.Sprintf("Blocked by rule %q (%s).%s", decision.MatchedRule, adBlockResponseLabel(adblock.ResponseNXDomain), suffix)
	default:
		return "Not blocked."
	}
}

// adBlockActivityHeader 生成近期活动折叠标题；启用过滤时同步展示匹配条数。
func adBlockActivityHeader(filteredCount, totalCount int, hasFilter bool) string {
	if totalCount <= 0 {
		return "Recent activity"
	}
	if hasFilter {
		return fmt.Sprintf("Recent activity (%s of %s)", formatCount(filteredCount), formatCount(totalCount))
	}
	return fmt.Sprintf("Recent activity (%s)", formatCount(totalCount))
}

// adBlockActivitySummary 生成一条活动记录的次要说明行（时间、记录类型、CNAME 目标与命中规则）。
func adBlockActivitySummary(event adblock.ActivityEvent) string {
	stamp := event.Time.Local().Format("15:04:05")
	qtype := event.QueryType
	if qtype == "" {
		qtype = "DNS"
	}
	parts := []string{stamp, qtype}
	if event.CNAMETarget != "" {
		parts = append(parts, "CNAME "+event.CNAMETarget)
	}
	switch event.Reason {
	case adblock.ReasonWhitelist:
		if event.MatchedRule != "" {
			parts = append(parts, fmt.Sprintf("Allowed by whitelist (%s)", event.MatchedRule))
		} else {
			parts = append(parts, "Allowed by whitelist")
		}
	case adblock.ReasonZeroAddress, adblock.ReasonNXDomain:
		compareTarget := event.Domain
		if event.CNAMETarget != "" {
			compareTarget = event.CNAMETarget
		}
		if event.MatchedRule != "" && event.MatchedRule != compareTarget {
			parts = append(parts, "Blocked by rule "+event.MatchedRule)
		} else {
			parts = append(parts, "Blocked")
		}
	}
	return strings.Join(parts, " · ")
}

// formatCount 给数字加千分位。
func formatCount(value int) string {
	digits := fmt.Sprintf("%d", value)
	if value < 0 {
		digits = digits[1:]
	}
	var builder strings.Builder
	for index, digit := range digits {
		if index > 0 && (len(digits)-index)%3 == 0 {
			builder.WriteByte(',')
		}
		builder.WriteRune(digit)
	}
	if value < 0 {
		return "-" + builder.String()
	}
	return builder.String()
}
