package desktop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/alphaboot"
	"github.com/igevin/mHost-go/internal/app/appname"
	"github.com/igevin/mHost-go/internal/app/updatecheck"
	"github.com/igevin/mHost-go/internal/app/version"
	"github.com/igevin/mHost-go/internal/dnsrule"
	"github.com/igevin/mHost-go/internal/hostsfile"
)

// #35：Snapshots 页整合为 History（Apply 备份可恢复历史）。
// #37：Settings 收敛为 Data（无可修改设置，只读数据信息）。
// #93：顶级导航只留 Hosts / DNS 两种模式，History 与 System Hosts 降级成
// Hosts 的二级入口，Data 进应用级入口。

// AlphaModel 是 Hosts-only Alpha 的应用壳（#25/#26）：导航 +
// Hosts 主链路 + 快照/系统 Hosts/设置页 + 启动信息展示。
// 生命周期语义委托给内部 HostsWorkbenchModel（退出门禁、
// 写不可取消等沿用 #13 安全语义）。
type AlphaModel struct {
	Hosts *HostsWorkbenchModel
	// DNS 是 DNS 模式的 Profile 工作台（#71）。DNS 规则与 hosts 规则
	// 语义不同，分开成两个页面，用户不会以为同一条规则两边都生效。
	DNS *DNSWorkbenchModel

	Async    func(func()) // worker 侧执行（默认 goroutine）
	Dispatch func(func()) // 主线程合并（App 注入 window.Update）

	// AdBlock 是广告屏蔽页面（#109），DNS 模式的二级入口。
	AdBlock *AdBlockModel
	// adBlockLoaded 避免每帧都从服务读一遍快照。
	adBlockLoaded bool

	SelectedNav int
	Boot        *alphaboot.Result
	dnsLoaded   bool

	// 退出门禁：hosts 与 DNS 两侧的未保存草稿合并成一个选择框。
	// 两个选择框会让用户以为只处理了一边 —— 选了 hosts 的「保存并退出」
	// 之后，DNS 的规则就被静默丢掉了。
	quitPrompt      bool
	quitPromptHosts int
	quitPromptDNS   int
	// onSafeToQuit 是 App 注入的“可以安全退出了”回调。
	onSafeToQuit func()
	// dnsCancel 取消 DNS 侧的后台任务（规则监视、状态轮询）。
	dnsCancel context.CancelFunc
	// dnsStop 停掉状态轮询 goroutine。
	dnsStop chan struct{}
	// problem 是壳层自己的问题：跨页可见。只写在某一页的横幅里，用户
	// 停在别的页面时看到的就是“按了没反应”。
	problem     *app.UIError
	bannerShown bool
	// aboutOpen 是关于面板的开关。
	aboutOpen bool
	// overlapOpen 是跨模式重叠说明的开关。
	overlapOpen bool
	// noticeDetailsOpen 是统一通知位里“Details”的展开状态。
	noticeDetailsOpen bool
	// moreNotificationsOpen 是统一通知位里“N more”的展开状态。
	moreNotificationsOpen bool
	started               bool
	closed                atomic.Bool

	// 历史页（#35）：Apply 备份列表（懒加载，读盘在 worker 侧执行）
	historyLoaded  bool
	historyLoading bool
	history        []app.ApplyBackupRef
	historyErr     error

	// 恢复确认与执行（pendingRestore 非 nil 时展示确认对话框）
	pendingRestore *app.ApplyBackupRef
	restoring      bool
	restoreInfo    string
	restoreProblem *app.UIError

	// 系统 Hosts 页（懒加载；#37 只读浏览器：行号、管理块标记、跳转、复制）
	systemHostsLoaded  bool
	systemHostsLoading bool
	systemHosts        string
	systemHostsErr     error
	systemHostsReadAt  time.Time
	systemHostsViewer  *editor.State

	// 数据页（#37：Settings 收敛为 Data，展示数据目录/系统 hosts 路径/备份计数）
	backupCountLoaded  bool
	backupCountLoading bool
	backupCount        int
	backupCountErr     error

	// 主页面回执监听（#37：Apply/Rollback/Undo 后辅助页缓存失效）
	lastReceiptOp string

	// 复制按钮的短暂回执状态（#175）：点击后短暂显示 "Copied"，定时恢复。
	copyMu          sync.Mutex
	copiedKey       string
	copySeq         uint64
	copyTimer       *time.Timer
	copyFeedbackTTL time.Duration

	// 托盘发起的 DNS 操作待观察标记（#176）：后台操作失败时自动唤起主窗口
	// 并切到 DNS 页，让用户看到错误与「仍然接管」等出路；成功时保持静默。
	trayDNSActionPending bool

	// 更新检查（与原项目一致：仅检查 GitHub Releases 最新版并打开下载页）。
	UpdateChecker         UpdateChecker
	OpenURL               func(string)
	updateMu              sync.Mutex
	updateStatus          updateCheckStatus
	updateSilent          bool
	latestRelease         *updatecheck.LatestRelease
	updateErr             error
	updateNoticeDismissed bool
	updateSeq             uint64
	updateCancel          context.CancelFunc
	pendingOpenURL        string
}

const defaultCopyFeedbackTTL = 1800 * time.Millisecond

// NewAlphaModel 构造 Alpha 壳。picker 为目录选择器（导入导出用）；
// 生产传 &NativeDirectoryPicker{}，nil 时导入导出入口禁用。
func NewAlphaModel(boot *alphaboot.Result, picker app.DirectoryPicker) *AlphaModel {
	hosts := NewHostsWorkbenchModel(boot.Service)
	hosts.Admin = boot.Service
	hosts.Picker = picker
	hosts.Chromeless = true
	// 通知由壳层统一展示：页面自己不再画横幅。
	hosts.HostedByShell = true
	model := &AlphaModel{
		Hosts:    hosts,
		Boot:     boot,
		Async:    func(fn func()) { go fn() },
		Dispatch: func(fn func()) { fn() },
	}
	// 广告屏蔽：服务起不来时也要有页面，页面上说明原因 —— 入口藏起来
	// 用户就找不到开关，也不知道为什么。
	model.AdBlock = NewAdBlockModel(boot.AdBlock)
	// 后台任务与回到界面线程的通道必须和壳层一致：否则刷新跑完后会在
	// 后台线程直接写模型，界面线程同时在读 —— 真实的数据竞争
	// （AI Review）。
	model.AdBlock.Async = model.Async
	model.AdBlock.Dispatch = model.Dispatch
	model.AdBlock.DNSRunning = func() bool {
		return model.DNS != nil && model.DNS.Runtime != nil && model.DNS.Runtime.Running()
	}
	if boot.DNSRuntime != nil {
		model.AdBlock.LocalRuleMatch = func(domain string) (string, bool) {
			rules := boot.DNSRuntime.Rules()
			if rules == nil {
				return "", false
			}
			matched, ok := rules.Lookup(domain, dnsrule.FamilyAny)
			if !ok {
				return "", false
			}
			return matched.IP.String(), true
		}
	}
	if boot.AdBlock == nil {
		model.AdBlock.UnavailableReason = adBlockUnavailableReason(boot.Issues)
	} else {
		boot.AdBlock.SetOnPauseChange(func() {
			if model.closed.Load() || model.AdBlock == nil {
				return
			}
			model.AdBlock.dispatch(func() {
				model.AdBlock.Load()
			})
		})
	}

	if boot.DNS != nil {
		dns := NewDNSWorkbenchModel(boot.DNS)
		dns.Admin = boot.DNS
		dns.Picker = picker
		dns.HostedByShell = true
		if boot.DNSRuntime != nil {
			dns.Runtime = boot.DNSRuntime
		} else {
			// 运行时不可用：把原因带到状态卡上，别让用户对着一页
			// Profile 管理找开关。
			for _, issue := range boot.Issues {
				if issue.Code == "dns_runtime_unavailable" {
					dns.UnavailableReason = issue.Detail
					break
				}
			}
		}
		if boot.DNSRules != nil {
			// 保存 Profile 后立刻重载规则：不用等文件监视器发现变化。
			dns.OnProfileSaved = func() {
				if err := boot.DNSRules.Reload(); err != nil {
					problem := classifyUIError("reload_dns_rules", err)
					// 走 SetProblem：它会复位「仍然接管」入口，否则这个与接管
					// 无关的错误上会挂着一个会强制接管系统 DNS 的按钮（#157）。
					dns.SetProblem(problem)
					if dns.OnProblem != nil {
						dns.OnProblem(problem)
					}
				}
			}
		}
		// 运行期错误（proxy 猝死之类）走壳层横幅：用户可能停在 Hosts 页，
		// 只写在 DNS 页就等于没有提示。
		dns.OnProblem = func(problem *app.UIError) {
			model.problem = problem
		}
		model.DNS = dns
	}
	// DNS 页上要有广告屏蔽的状态与入口（#134）：必须等 DNS 页面建好之后
	// 再接。
	if model.DNS != nil {
		model.DNS.AdBlock = model.AdBlock
		model.DNS.OnOpenAdBlocking = func() { model.SelectedNav = navAdBlock }
		// 闭环（#147）：DNS 页能跳到广告屏蔽，反过来也要能跳回 DNS 页。
		// DNS 模式在这个构建里不可用时没有 DNS 页可跳 —— 跳过去只会看到
		// 「Coming soon」占位页，所以那时不接，按钮也不渲染。
		model.AdBlock.OnOpenDNS = func() { model.SelectedNav = navDNS }
	}
	return model
}

// DirectoryPicker 让 App 给原生选择器挂父窗口（与存储 Workbench 同机制）。
func (m *AlphaModel) DirectoryPicker() app.DirectoryPicker { return m.Hosts.Picker }

func (m *AlphaModel) Title() string { return appname.Name }

// Start 在窗口就绪后自动加载 profile（Alpha 是产品形态，无手动 Load 按钮）。
func (m *AlphaModel) Start() {
	if m.started {
		return
	}
	m.started = true
	m.Hosts.Load()
	m.startDNS()
	// 预热 AdBlock 快照（#176）：托盘快照直接读内存态 m.AdBlock.State，不在每帧
	// 渲染路径里持服务锁做深拷贝。
	if m.AdBlock != nil && !m.adBlockLoaded {
		m.adBlockLoaded = true
		m.AdBlock.Load()
	}
	if m.UpdateChecker != nil {
		m.startUpdateCheck(true)
	}
}

// startDNS 启动 DNS 模式的后台部分：规则热加载、状态轮询与运行期
// 错误监听。
func (m *AlphaModel) startDNS() {
	if m.DNS == nil {
		return
	}
	if m.Boot != nil && m.Boot.DNSRules != nil {
		// 规则文件被外部改过时也要跟着变：轮询文件指纹。
		//
		// 回调在工作线程上跑：问题要经 dispatch 回到界面线程再写，不能
		// 直接改界面状态。ctx 随模型关闭取消，否则这个 goroutine 会在
		// 应用退出后一直轮询。
		ctx, cancel := context.WithCancel(context.Background())
		m.dnsCancel = cancel
		go func() {
			_ = m.Boot.DNSRules.Watch(ctx, dnsRulesWatchInterval, func(err error) {
				m.DNS.Dispatch(func() {
					problem := classifyUIError("reload_dns_rules", err)
					m.DNS.SetProblem(problem)
					// 规则热加载失败要全局可见：用户可能停在 Hosts 页，
					// 只写在 DNS 页就等于没有提示。同一个错误对象进两处，
					// 通知位会去重。
					if m.DNS.OnProblem != nil {
						m.DNS.OnProblem(problem)
					}
				})
			})
		}()
	}
	if m.DNS.Runtime == nil {
		return
	}
	m.DNS.watchRuntimeErrors()
	stop := make(chan struct{})
	m.dnsStop = stop
	go func() {
		ticker := time.NewTicker(dnsStatusInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if m.closed.Load() {
					return
				}
				m.DNS.RefreshStatus()
			case <-stop:
				return
			}
		}
	}()
	m.DNS.RefreshStatus()
}

// dnsRulesWatchInterval 是规则文件的轮询间隔。
const dnsRulesWatchInterval = 2 * time.Second

// dnsStatusInterval 是状态刷新间隔。
//
// 状态采集要跑系统命令，不能太密；也不能太疏，否则用户改了系统 DNS
// 之后界面迟迟不更新。
const dnsStatusInterval = 3 * time.Second

// RecoverOnStartup 收拾上一轮留下的残留接管（#70）。
//
// 实现 desktop.StartupRecoverer：应用启动时把上次没收干净的接管恢复
// 掉，再允许用户开启新的 DNS 会话。
func (m *AlphaModel) RecoverOnStartup(ctx context.Context) error {
	if m.DNS == nil || m.DNS.Runtime == nil {
		return nil
	}
	m.DNS.BeginStartupRecovery()
	defer m.DNS.EndStartupRecovery()
	return m.DNS.Runtime.RecoverLeftovers(ctx)
}

// ShutdownDNS 是退出清理的一步：恢复系统 DNS。
//
// 实现 desktop.DNSCleaner：退出时把系统 DNS 还回去，否则用户离开
// 应用后系统还在指着 127.0.0.1。
func (m *AlphaModel) ShutdownDNS(ctx context.Context) error {
	if m.DNS == nil || m.DNS.Runtime == nil {
		return nil
	}
	return m.DNS.Runtime.Shutdown(ctx)
}

// topNav 是顶级导航：只有 Hosts 与 DNS 两种模式。
//
// 两种模式可以同时生效（Hosts 写 /etc/hosts，DNS 接管系统 DNS），所以
// 各自带一个状态灯，而不是一个全局开关。History 与 System Hosts 是
// Hosts 的二级入口，Data 在应用级入口里 —— 顶级导航只放用户真正会切
// 换的模式。
func (m *AlphaModel) topNav(c *ui.Context) {
	theme := c.Theme()
	ui.Row(c).Gap(12).Padding(10, 20).AlignItems(ui.Center).Children(func() {
		ui.Text(c, appname.Name).FontSize(fontPageTitle).Bold()
		ui.Spacer(c)
		m.modeButton(c, navHosts, "Hosts", m.hostsLight(), theme)
		m.modeButton(c, navDNS, "DNS", m.dnsLight(), theme)
		// 跨模式重叠按需提示（#95）：有重叠才出现，点开才解释。不做
		// 常驻警告 —— 两种模式本来就以并存，重叠不是错误。
		if len(m.crossModeOverlap()) > 0 {
			if ui.Button(c, "Overlapping rules").Tooltip("Hosts and DNS both have rules for some domains — click to see which one wins").Clicked() {
				m.overlapOpen = true
			}
		}
		ui.Spacer(c)
		if m.busy() {
			ui.Text(c, "working…").FontSize(fontSecondary).TextColor(theme.TextMuted)
		}
		m.appMenuButton(c)
	})
}

// busy 报告应用当前是否有任何后台操作正在进行（#172）：覆盖 Hosts、DNS、
// AdBlock 与 History 恢复，避免只在 Hosts 忙时才在顶栏提示。
func (m *AlphaModel) busy() bool {
	if m.Hosts != nil && m.Hosts.busy() {
		return true
	}
	if m.DNS != nil && m.DNS.busy() {
		return true
	}
	if m.AdBlock != nil && m.AdBlock.BusyLabel != "" {
		return true
	}
	return m.restoring
}

// crossModeOverlap 找出两种模式都管着的域名。
//
// 取的是**正在生效**的 Hosts Profile 与**启用中**的 DNS Profile：
// 没生效的东西不会跟人抢解析。
func (m *AlphaModel) crossModeOverlap() []string {
	if m.Hosts == nil || m.DNS == nil {
		return nil
	}
	hostsContent := ""
	if draft := m.Hosts.drafts[m.Hosts.Applied.ProfileID]; draft != nil {
		hostsContent = draft.content
	}
	if hostsContent == "" {
		return nil
	}
	var patterns []dnsrule.Pattern
	for _, profile := range m.DNS.Profiles {
		if !profile.Enabled {
			continue
		}
		draft := m.DNS.drafts[profile.ID]
		if draft == nil {
			continue
		}
		patterns = append(patterns, dnsPatterns(draft.content)...)
	}
	if len(patterns) == 0 {
		return nil
	}
	return overlapBetween(hostsDomains(hostsContent), patterns)
}

// overlapDialog 解释两种模式重叠时谁优先。
func (m *AlphaModel) overlapDialog(c *ui.Context) {
	if !m.overlapOpen {
		return
	}
	overlapping := m.crossModeOverlap()
	open := true
	ui.Modal(c, &open, func() {
		theme := c.Theme()
		ui.Column(c).Width(420).Gap(10).Padding(16).Children(func() {
			ui.Text(c, "Hosts and DNS both have rules").FontSize(fontCardTitle).Bold()
			ui.Text(c, overlapExplanation(overlapping)).FontSize(fontSecondary).TextColor(theme.TextMuted)
			ui.Text(c, "Both modes can stay on. Only these domains are decided by the Hosts rule.").
				FontSize(fontCaption).TextColor(theme.TextMuted)
			if ui.Button(c, "Close").Clicked() {
				m.overlapOpen = false
			}
		})
	})
	if !open {
		m.overlapOpen = false
	}
}

// modeButton 是一个模式按钮：图标 + 名字 + 状态灯。
//
// 图标给模式一个可记忆的形状（Hosts 是条目列表、DNS 是地球），状态灯
// 放大到能一眼看清 —— 9pt 的小点在视网膜屏上几乎看不见。
func (m *AlphaModel) modeButton(c *ui.Context, index int, label string, light lightState, theme *ui.Theme) {
	selected := m.selectedMode() == index
	item := ui.ButtonBase(c).Padding(6, 12).Radius(theme.Radius)
	if selected {
		item.Background(selectedBackground(theme))
	}
	if item.Clicked() {
		m.SelectedNav = index
	}
	item.Children(func() {
		ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
			if icon := modeNavIcon(index); icon != nil {
				ui.Icon(c, icon).FontSize(iconLarge).TextColor(theme.TextMuted)
			}
			text := ui.Text(c, label).FontSize(fontBody)
			if selected {
				text.Bold()
			}
			if light != lightNone {
				statusDot(c, lightColor(light, theme), iconStatus)
			}
		})
	})
}

// modeNavIcon 返回模式的导航图标。
func modeNavIcon(index int) *ui.SVG {
	switch index {
	case navHosts:
		return hostsNavIcon
	case navDNS:
		return dnsNavIcon
	default:
		return nil
	}
}

// hostsLight 是 Hosts 模式的状态灯。
func (m *AlphaModel) hostsLight() lightState {
	return hostsLightState(m.Hosts.Applied)
}

// dnsLight 是 DNS 模式的状态灯。
func (m *AlphaModel) dnsLight() lightState {
	if m.DNS == nil || m.DNS.Runtime == nil {
		return lightNone
	}
	return dnsLightState(m.DNS.dnsStatusView())
}

// selectedMode 返回当前所在的模式页（History、System Hosts 算 Hosts 的
// 二级入口；Data 属于应用级页面，不归属任何模式，避免误高亮 Hosts 或显示
// Hosts 的二级导航，#172）。
func (m *AlphaModel) selectedMode() int {
	switch m.SelectedNav {
	case navDNS, navAdBlock:
		return navDNS
	case navHosts, navHistory, navSystemHosts:
		return navHosts
	case navData:
		return navData
	default:
		return navHosts
	}
}

// secondaryEntry 是某个模式的二级入口。
type secondaryEntry struct {
	index int
	label string
}

// modeSecondaryEntries 返回某个模式的二级入口。
//
// History 与 System Hosts 不是和 Hosts / DNS 并列的模式，只是 Hosts 的
// 附属视图，放在二级入口里，顶级导航才留得下两种模式各自的状态。
//
// DNS 目前没有二级入口：以后要加 Rules / Ad Blocking 时挂在这里就行，
// 但没有内容的占位入口不显示 —— 空按钮只会让人多点一次发现是空的。
func modeSecondaryEntries(mode int) []secondaryEntry {
	switch mode {
	case navHosts:
		return []secondaryEntry{
			{index: navHistory, label: "History"},
			{index: navSystemHosts, label: "System Hosts"},
		}
	case navDNS:
		return []secondaryEntry{
			{index: navAdBlock, label: "Ad Blocking"},
		}
	default:
		return nil
	}
}

// secondaryEntryLight 返回二级入口的状态灯；没有灯的入口返回 false。
//
// Ad Blocking 带灯：它是一个功能，不是一个附属视图 —— 只靠文字用户不会
// 注意到它开着没有（#134）。
func (m *AlphaModel) secondaryEntryLight(index int) (lightState, bool) {
	if index == navAdBlock && m.AdBlock != nil {
		return m.AdBlock.lightState(), true
	}
	return lightNone, false
}

// secondaryNav 渲染当前模式的二级入口。
func (m *AlphaModel) secondaryNav(c *ui.Context) {
	entries := modeSecondaryEntries(m.selectedMode())
	if len(entries) == 0 {
		return
	}
	ui.Row(c).Gap(8).Padding(2, 20, 0, 20).Children(func() {
		for _, entry := range entries {
			selected := m.SelectedNav == entry.index
			item := ui.ButtonBase(c).Padding(4, 8).Radius(c.Theme().Radius)
			if selected {
				item.Background(selectedBackground(c.Theme()))
			}
			if item.Clicked() {
				m.SelectedNav = entry.index
			}
			item.Children(func() {
				if light, ok := m.secondaryEntryLight(entry.index); ok {
					statusDot(c, lightColor(light, c.Theme()), iconSmall)
				}
				text := ui.Text(c, entry.label).FontSize(fontSecondary)
				if selected {
					text.Bold()
				}
			})
		}
	})
}

// appMenuButton 是应用级入口：数据目录、版本与关于。
//
// macOS 的应用菜单里已经有原生的 About 面板（MyGo 的 RoleAppMenu 自带），
// 不重复画一个一模一样的；这里的关于面板只补两件原生面板没有的东西：
// 应用图标与“未公证”的说明。
func (m *AlphaModel) appMenuButton(c *ui.Context) {
	ui.MenuButton(c, "Settings", func(menu *ui.Menu) {
		if menu.Item("Data…").Chosen() {
			m.SelectedNav = navData
		}
		menu.Separator()
		menu.Item("Version " + version.Version).Disabled(true)
		if menu.Item("Check for Updates…").Chosen() {
			m.aboutOpen = true
			m.CheckForUpdates()
		}
		if menu.Item("About mHost-go…").Chosen() {
			m.aboutOpen = true
			if m.UpdateChecker != nil && m.updateStatus == updateStatusIdle {
				m.CheckForUpdates()
			}
		}
	})
}

// aboutDialog 是关于面板：图标、版本与签名说明。
func (m *AlphaModel) aboutDialog(c *ui.Context) {
	if !m.aboutOpen {
		return
	}
	open := true
	ui.Modal(c, &open, func() {
		theme := c.Theme()
		ui.Column(c).Width(360).Gap(10).Padding(16).AlignItems(ui.Center).Children(func() {
			if logo := appLogo(); logo != nil {
				ui.Image(c, logo).Width(96).Height(96)
			}
			ui.Text(c, appname.Name).FontSize(fontTitle).Bold()
			ui.Text(c, "Version "+version.Version).FontSize(fontSecondary).TextColor(theme.TextMuted)
			ui.Text(c, "Hosts and local DNS for macOS. This build is ad-hoc signed and not notarized: macOS will ask you to allow the first launch.").
				FontSize(fontCaption).TextColor(theme.TextMuted)
			m.aboutUpdateSection(c)
		})
	})
	if !open {
		m.aboutOpen = false
	}
}

func (m *AlphaModel) View(c *ui.Context) {
	theme := c.Theme()
	m.flushPendingOpenURL(c)
	// #37：主页面 Apply/Rollback/Undo 完成后，辅助页缓存同步失效。
	m.invalidateOnNewReceipt()
	// 全局导航快捷键（#175）：Cmd+1 Hosts / Cmd+2 DNS / Cmd+, Data。
	// 有弹层打开时不切走底层页面，避免打断当前确认流。
	ui.Column(c).Fill().
		OnShortcut(ui.Cmd, ui.Key1, func() {
			if !m.hasModalOpen() {
				m.SelectedNav = navHosts
			}
		}).
		OnShortcut(ui.Cmd, ui.Key2, func() {
			if !m.hasModalOpen() {
				m.SelectedNav = navDNS
			}
		}).
		OnShortcut(ui.Cmd, ui.KeyComma, func() {
			if !m.hasModalOpen() {
				m.SelectedNav = navData
			}
		}).
		Children(func() {
			ui.Row(c).Gap(12).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
				m.topNav(c)
			})
			m.notificationSlot(c)
			m.secondaryNav(c)
			switch m.SelectedNav {
			case navDNS:
				m.dnsView(c)
			case navAdBlock:
				m.adBlockView(c)
			case navHistory:
				m.historyView(c)
			case navSystemHosts:
				m.systemHostsView(c)
			case navData:
				m.dataView(c)
			default:
				m.Hosts.View(c)
			}
			// #37 review：退出选择框挂在 workbench 的 View 里，非 Hosts 页
			// 按 Cmd-Q 被拦截时由壳层补渲染，避免"无反应、无提示"。
			if m.SelectedNav != navHosts {
				m.Hosts.pendingQuitDialog(c)
			}
			// 退出门禁的选择框由壳层渲染：任何页面按 Cmd-Q 都要能看到它，
			// 提示只写在某一页的横幅里等于没有提示。
			m.quitDialog(c)
		})
	m.aboutDialog(c)
	m.overlapDialog(c)
}

// dnsView 渲染 DNS 模式的 Profile 页。首次进入时才加载列表：DNS 页
// 不是默认页，没必要在启动时多读一遍磁盘。
// adBlockUnavailableReason 从启动 issue 里找出广告屏蔽不可用的原因。
func adBlockUnavailableReason(issues []app.StorageIssue) string {
	for _, issue := range issues {
		if issue.Code == "adblock_unavailable" {
			return issue.Detail
		}
	}
	return ""
}

// adBlockView 是广告屏蔽页面（DNS 模式的二级入口）。
func (m *AlphaModel) adBlockView(c *ui.Context) {
	if m.AdBlock == nil {
		m.comingSoonView(c, "Ad Blocking")
		return
	}
	if !m.adBlockLoaded {
		m.adBlockLoaded = true
		m.AdBlock.Load()
	}
	m.AdBlock.View(c)
}

func (m *AlphaModel) dnsView(c *ui.Context) {
	if m.DNS == nil {
		m.comingSoonView(c, "DNS")
		return
	}
	if !m.dnsLoaded {
		m.dnsLoaded = true
		m.DNS.Load()
	}
	m.DNS.View(c)
}

// quitDialog 是退出前的未保存草稿选择框。
//
// hosts 与 DNS 的草稿合成一个框：两边都有草稿时提示要说得清，否则
// 用户会以为只处理了一边。
func (m *AlphaModel) quitDialog(c *ui.Context) {
	if !m.quitPrompt {
		return
	}
	open := true
	message := m.quitPromptMessage()
	switch ui.AlertDialog(c, &open, "Unsaved changes", message, "Cancel", "Save All", "Quit Without Saving") {
	case 1:
		m.quitPrompt = false
		m.saveAllAndQuit()
	case 2:
		m.quitPrompt = false
		m.quitNow()
	default:
		if !open {
			m.quitPrompt = false
		}
	}
}

// quitPromptMessage 组装退出提示的文案。
func (m *AlphaModel) quitPromptMessage() string {
	switch {
	case m.quitPromptHosts > 0 && m.quitPromptDNS > 0:
		return fmt.Sprintf("You have %d unsaved hosts profile(s) and %d unsaved DNS profile(s). Save them before quitting?",
			m.quitPromptHosts, m.quitPromptDNS)
	case m.quitPromptDNS > 0:
		return fmt.Sprintf("You have %d unsaved DNS profile(s). Save them before quitting?", m.quitPromptDNS)
	default:
		return fmt.Sprintf("You have %d unsaved profile(s). Save them before quitting?", m.quitPromptHosts)
	}
}

// saveAllAndQuit 保存两侧的草稿后退出。任一侧失败都保持应用打开并把
// 原因呈现在壳层横幅上。
func (m *AlphaModel) saveAllAndQuit() {
	if m.DNS != nil && m.quitPromptDNS > 0 {
		m.DNS.SaveAllAsync(func(err error) {
			if err != nil {
				m.setShellProblem("Could not save the DNS profiles; the app will stay open.", err)
				return
			}
			m.Hosts.SaveAllAndQuit()
		})
		return
	}
	m.Hosts.SaveAllAndQuit()
}

// setShellProblem 在壳层横幅上显示一个问题。
func (m *AlphaModel) setShellProblem(message string, err error) {
	detail := ""
	if err != nil {
		detail = err.Error()
	}
	m.problem = &app.UIError{Kind: app.ErrorWrite, Message: message, Detail: detail}
}

// quitNow 结束退出流程。
func (m *AlphaModel) quitNow() {
	if m.onSafeToQuit != nil {
		m.onSafeToQuit()
	}
}

// shellNotifications 收集候选通知：全局的 + 当前页面的。
//
// 当前页面的通知只在该页显示：用户在 Hosts 页看到的必须是 Hosts 页的事，
// 切到 DNS 页它不跟着跑，回来还在（页面的状态没被清掉）。
func (m *AlphaModel) shellNotifications() []Notification {
	var items []Notification
	if m.problem != nil {
		items = append(items, Notification{
			ID:       "shell.problem",
			Key:      problemKey(m.problem),
			Severity: severityForProblem(m.problem),
			Message:  m.problem.Message,
			Detail:   m.problem.Detail,
			Dismiss:  func() { m.problem = nil },
		})
	}
	if notice := m.bootNotice(); notice != nil {
		items = append(items, *notice)
	}
	if notice := m.updateNotification(); notice != nil {
		items = append(items, *notice)
	}
	switch m.SelectedNav {
	case navHosts:
		if m.Hosts != nil {
			items = append(items, m.Hosts.Notifications()...)
		}
	case navDNS:
		if m.DNS != nil {
			items = append(items, m.DNS.Notifications()...)
		}
	case navAdBlock:
		if m.AdBlock != nil {
			items = append(items, m.AdBlock.Notifications()...)
		}
	case navHistory:
		items = append(items, m.historyNotifications()...)
	}
	return items
}

// historyNotifications 暴露 History 页的恢复结果与列表读取错误，走壳层统一
// 通知槽（#172），与 Hosts / DNS / AdBlock 保持一致的严重度与交互。
func (m *AlphaModel) historyNotifications() []Notification {
	var items []Notification
	if m.restoreProblem != nil {
		detail := m.restoreProblem.Detail
		const safetyNote = "The system hosts file was not changed unless stated above. A safety backup is created before every restore; press Refresh and try again."
		if detail != "" {
			detail += "\n" + safetyNote
		} else {
			detail = safetyNote
		}
		items = append(items, Notification{
			ID:       "history.restore_problem",
			Key:      problemKey(m.restoreProblem),
			Scope:    "History",
			Severity: severityForProblem(m.restoreProblem),
			Message:  "Restore failed: " + m.restoreProblem.Message,
			Detail:   detail,
			Dismiss:  func() { m.restoreProblem = nil },
		})
	}
	if m.historyErr != nil {
		items = append(items, Notification{
			ID:        "history.load_error",
			Scope:     "History",
			Severity:  SeverityError,
			Message:   "Cannot list apply backups: " + m.historyErr.Error(),
			Detail:    m.historyErr.Error(),
			Retryable: true,
			Retry: func() {
				if m.historyLoading || m.restoring {
					return
				}
				m.historyLoaded = false
				m.LoadHistory(context.Background())
			},
		})
	}
	if m.restoreInfo != "" {
		items = append(items, Notification{
			ID:       "history.restore_info",
			Scope:    "History",
			Severity: SeverityNotice,
			Message:  m.restoreInfo,
			Dismiss:  func() { m.restoreInfo = "" },
		})
	}
	return items
}

// notificationSlot 是统一通知展示位。
//
// 同一时刻最多一条全宽通知：其余的收在“N more”里，用户要看得到
// 还有几条、也能展开看。严重度用文字标出来，不只靠颜色。
func (m *AlphaModel) notificationSlot(c *ui.Context) {
	items := dedupeNotifications(m.shellNotifications())
	if len(items) == 0 {
		return
	}
	top, ok := pickNotification(items)
	if !ok {
		return
	}
	theme := c.Theme()
	color := theme.TextMuted
	switch top.Severity {
	case SeverityError:
		color = theme.Danger
	case SeverityWarning:
		color = theme.Warning
	}
	// 通知是一张浮在内容上方的卡片：左边一条严重度色条 + 文字标签，
	// 严重度不只靠颜色表达。
	ui.Column(c).FillWidth().Padding(8, 20, 4, 20).Children(func() {
		card(c).BorderWidth(0, 0, 0, 3).BorderColor(color).Children(func() {
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, top.Severity.Label()).Bold().FontSize(fontSecondary).TextColor(color)
				if scope := notificationScopeLabel(top); scope != "" {
					ui.Badge(c, scope)
				}
				ui.Text(c, top.Message).Grow(1).MinWidth(0)
				if top.Retryable && top.Retry != nil && ui.Button(c, "Retry").Clicked() {
					top.Retry()
				}
				if top.ActionLabel != "" && top.Action != nil && ui.Button(c, top.ActionLabel).Clicked() {
					top.Action()
				}
				if top.Detail != "" && ui.Button(c, m.copyButtonLabel("notice.details", "Copy Details")).Clicked() {
					mygo.Clipboard.WriteText(top.Detail)
					m.markCopied("notice.details")
				}
				if top.Dismiss != nil && ui.Button(c, "Dismiss").Clicked() {
					top.Dismiss()
				}
			})
			if top.Detail != "" {
				ui.Collapsible(c, "Details", &m.noticeDetailsOpen, func() {
					ui.Text(c, top.Detail).FontSize(fontCaption).TextColor(theme.TextMuted)
				})
			}
			if rest := otherNotifications(items, top); len(rest) > 0 {
				ui.Collapsible(c, fmt.Sprintf("%d more", len(rest)), &m.moreNotificationsOpen, func() {
					for _, item := range rest {
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(c, notificationLine(item)).FontSize(fontSecondary).TextColor(theme.TextMuted).Grow(1).MinWidth(0)
							// 折叠起来的通知也要有出路：只给最上面那条渲染动作
							// 的话，一条更早的全局错误会把「仍然接管」挤掉（#157）。
							if item.ActionLabel != "" && item.Action != nil && ui.Button(c, item.ActionLabel).Clicked() {
								item.Action()
							}
						})
					}
				})
			}
		})
	})
}

// otherNotifications 取出除已展示那条之外的通知。
func otherNotifications(items []Notification, top Notification) []Notification {
	rest := make([]Notification, 0, len(items)-1)
	for _, item := range items {
		if item.ID == top.ID && item.Message == top.Message {
			continue
		}
		rest = append(rest, item)
	}
	return rest
}

// bootNotice 是启动时的一次性提示（数据迁移、导入旧目录）。
//
// 保持一次性：用户关掉就不再出现。
func (m *AlphaModel) bootNotice() *Notification {
	if m.Boot == nil || m.bannerShown {
		return nil
	}
	migrationDone := m.Boot.Migration != nil
	imported := m.Boot.ImportedFrom != ""
	if !migrationDone && !imported && len(m.Boot.Issues) == 0 {
		return nil
	}
	var message string
	var detail []string
	switch {
	case migrationDone:
		message = "Data upgraded from v1 to v2 on this launch."
		detail = append(detail, receiptSummaryLine(*m.Boot.Migration))
	case imported:
		message = fmt.Sprintf("Existing data imported from %s.", m.Boot.ImportedFrom)
	}
	if imported && migrationDone {
		detail = append(detail, fmt.Sprintf("Existing data imported from %s.", m.Boot.ImportedFrom))
	}
	for _, issue := range m.Boot.Issues {
		detail = append(detail, fmt.Sprintf("%s: %s", issue.Code, issue.Message))
	}
	if message == "" {
		message = "The startup reported issues."
	}
	severity := SeverityNotice
	if len(m.Boot.Issues) > 0 {
		severity = SeverityWarning
	}
	return &Notification{
		ID:       "shell.boot",
		Severity: severity,
		Message:  message,
		Detail:   strings.Join(detail, "\n"),
		Dismiss:  func() { m.bannerShown = true },
	}
}

func receiptSummaryLine(receipt app.WriteReceipt) string {
	written, skipped, failed := 0, 0, 0
	for _, result := range receipt.Results {
		switch result.Status {
		case app.WriteWritten, app.WriteUnchanged:
			written++
		case app.WriteSkipped:
			skipped++
		case app.WriteFailed:
			failed++
		}
	}
	return fmt.Sprintf("Migration receipt · %d written · %d skipped · %d failed", written, skipped, failed)
}

// comingSoonView 是某个模式在此构建不可用时的占位页。
func (m *AlphaModel) comingSoonView(c *ui.Context, name string) {
	theme := c.Theme()
	ui.Column(c).Fill().Center().Gap(8).Padding(32).Children(func() {
		ui.Text(c, name).FontSize(fontPageTitle).Bold()
		ui.Text(c, "This mode is not available in this build.").TextColor(theme.TextMuted)
		ui.Text(c, "Hosts mode works as usual.").FontSize(fontSecondary).TextColor(theme.TextMuted)
	})
}

// LoadHistory 读取 Apply 备份历史（#35）。磁盘读取在 worker 侧执行，
// 结果合并回主线程。
func (m *AlphaModel) LoadHistory(ctx context.Context) {
	if m.historyLoaded || m.historyLoading || m.Hosts.Service == nil {
		return
	}
	m.historyLoading = true
	m.Async(func() {
		backups, err := m.Hosts.Service.ListApplyBackups(ctx)
		m.Dispatch(func() {
			if m.closed.Load() {
				return
			}
			m.historyLoading = false
			m.historyLoaded = true
			m.history = backups
			if err != nil {
				m.history = nil
				m.historyErr = err
				return
			}
			m.historyErr = nil
		})
	})
}

// RequestRestore 把指定备份置为待确认恢复目标；未知 ID 忽略。
func (m *AlphaModel) RequestRestore(backupID string) {
	if m.restoring {
		return
	}
	for i := range m.history {
		if m.history[i].ID == backupID {
			target := m.history[i]
			m.pendingRestore = &target
			m.restoreProblem = nil
			return
		}
	}
}

func (m *AlphaModel) CancelRestore() { m.pendingRestore = nil }

// ConfirmRestore 执行恢复：与最近回执的 Undo This Apply 同一服务语义
// （Service.Rollback，含管理员授权、写前安全备份、原子写、读回验证）。
// 成功后刷新 Active 状态、System Hosts 与备份计数缓存，并重新加载历史。
func (m *AlphaModel) ConfirmRestore() {
	if m.pendingRestore == nil || m.restoring || m.Hosts.Service == nil {
		return
	}
	target := *m.pendingRestore
	m.pendingRestore = nil
	m.restoring = true
	m.restoreInfo = ""
	m.restoreProblem = nil
	m.Async(func() {
		_, err := m.Hosts.Service.Rollback(context.Background(), target.ID)
		m.Dispatch(func() {
			if m.closed.Load() {
				return
			}
			m.restoring = false
			// 无论成败都刷新历史：写前安全备份已生成并补标结果。
			m.historyLoaded = false
			if err != nil {
				var uiErr *app.UIError
				if errors.As(err, &uiErr) {
					m.restoreProblem = uiErr
				} else {
					m.restoreProblem = &app.UIError{Kind: app.ErrorInternal, Message: err.Error()}
				}
				return
			}
			m.restoreInfo = fmt.Sprintf("Restored backup from %s · %s",
				target.CreatedAt.Format("2006-01-02 15:04"), historyProfileLabel(target))
			m.systemHostsLoaded = false
			m.backupCountLoaded = false
			m.Hosts.ReloadApplied()
		})
	})
}

// historyProfileLabel 给无归属（恢复到无 Active profile）的备份一个
// 可读的占位名。
func historyProfileLabel(ref app.ApplyBackupRef) string {
	if ref.ProfileName == "" {
		return "no active profile"
	}
	return ref.ProfileName
}

// backupResultLabel 把结果标记映射为历史页可读文案。
func backupResultLabel(result string) string {
	switch result {
	case app.BackupResultApplied:
		return "Applied"
	case app.BackupResultFailed:
		return "Failed"
	case app.BackupResultCanceled:
		return "Canceled"
	default:
		return "Result unknown"
	}
}

func (m *AlphaModel) historyView(c *ui.Context) {
	theme := c.Theme()
	m.LoadHistory(context.Background())
	pageColumn(c).Children(func() {
		// 标题、Refresh 与各种状态说明都留在滚动容器外面：列表一长，刷新
		// 入口不能跟着滚出视野（#151）。只有会无限增长的备份列表进滚动容器。
		pageHeader(c, "History", func() {
			if ui.Button(c, "Refresh").Disabled(m.historyLoading || m.restoring).Clicked() {
				m.historyLoaded = false
				m.LoadHistory(context.Background())
			}
		})

		if m.restoring {
			ui.Text(c, "Restoring… administrator authorization may be required.").TextColor(theme.TextMuted)
		}

		ui.Text(c, "Apply backups").FontSize(fontSection).Bold()
		if m.historyLoading && !m.historyLoaded {
			ui.Text(c, "Loading…").TextColor(theme.TextMuted)
		}
		if m.historyLoaded && len(m.history) == 0 && m.historyErr == nil {
			ui.Text(c, "No apply backups yet.").TextColor(theme.TextMuted)
		}
		// #93：旧存储快照不混进产品的恢复列表 —— 它是开发 Workbench 的
		// 东西，跟 Apply 备份不是一回事，放在一起用户会以为能在这里
		// 恢复它。
		ui.Scroll(c).Fill().Children(func() {
			ui.Column(c).FillWidth().Children(func() {
				for i := range m.history {
					m.historyRow(c, &m.history[i])
				}
			})
		})
	})
	// 确认弹层挂在页面容器外面：不跟着列表滚。
	m.restoreConfirmDialog(c)
}

// historyRow 渲染一条备份记录：时间、Profile、结果、可恢复性、恢复入口。
// 安全备份（#35 review）带明确标记，避免与 Apply 备份的归属展示混淆。
func (m *AlphaModel) historyRow(c *ui.Context, backup *app.ApplyBackupRef) {
	theme := c.Theme()
	ui.Row(c).FillWidth().Gap(10).Padding(8, 4).AlignItems(ui.Center).
		BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
		ui.Text(c, backup.CreatedAt.Format("2006-01-02 15:04")).SingleLine()
		ui.Text(c, historyProfileLabel(*backup)).SingleLine().Grow(1)
		if backup.Kind == app.BackupKindSafety {
			ui.Text(c, "Safety backup").FontSize(fontSecondary).TextColor(theme.TextMuted)
		}
		ui.Text(c, backupResultLabel(backup.Result)).FontSize(fontSecondary).TextColor(theme.TextMuted)
		if !backup.Available {
			ui.Text(c, "backup file missing").FontSize(fontSecondary).TextColor(theme.TextMuted)
			return
		}
		if ui.Button(c, "Restore…").Disabled(m.restoring).Clicked() {
			m.RequestRestore(backup.ID)
		}
	})
}

// restoreConfirmDialog 恢复前确认：来源时间、原 Profile 与系统影响。
func (m *AlphaModel) restoreConfirmDialog(c *ui.Context) {
	if m.pendingRestore == nil {
		return
	}
	open := true
	target := *m.pendingRestore
	message := fmt.Sprintf("Restore the backup from %s (profile: %s)?\nThis modifies the system hosts file. A safety backup of the current state is created first.",
		target.CreatedAt.Format("2006-01-02 15:04"), historyProfileLabel(target))
	switch ui.AlertDialog(c, &open, "Restore backup", message, "Restore", "Cancel") {
	case 0:
		m.ConfirmRestore()
	case 1:
		m.CancelRestore()
	default:
		if !open {
			m.CancelRestore()
		}
	}
}

// LoadSystemHosts 读系统 hosts（只读视图）。读文件在 worker 侧执行；
// 成功后填充只读浏览器并标记管理块（#37）。
func (m *AlphaModel) LoadSystemHosts(ctx context.Context) {
	if m.systemHostsLoaded || m.systemHostsLoading || m.Hosts.Admin == nil {
		return
	}
	m.systemHostsLoading = true
	m.Async(func() {
		content, err := m.Hosts.Admin.SystemHostsContent(ctx)
		m.Dispatch(func() {
			if m.closed.Load() {
				return
			}
			m.systemHostsLoading = false
			m.systemHosts, m.systemHostsErr, m.systemHostsLoaded = content, err, true
			if err != nil {
				return
			}
			m.systemHostsReadAt = time.Now()
			m.presentSystemHosts()
		})
	})
}

// RefreshSystemHosts 手动重读系统 hosts（#37：外部修改后的刷新入口）。
func (m *AlphaModel) RefreshSystemHosts() {
	if m.systemHostsLoading {
		return
	}
	m.systemHostsLoaded = false
	m.LoadSystemHosts(context.Background())
}

// invalidateOnNewReceipt 在主页面写操作完成（回执 OperationID 变化）后
// 失效辅助页缓存（#37）：System Hosts、备份计数与历史。每次 View 调用。
func (m *AlphaModel) invalidateOnNewReceipt() {
	if m.Hosts.Receipt == nil {
		return
	}
	op := m.Hosts.Receipt.OperationID
	if op == "" || op == m.lastReceiptOp {
		return
	}
	m.lastReceiptOp = op
	m.systemHostsLoaded = false
	m.backupCountLoaded = false
	m.historyLoaded = false
}

// systemHostsViewerState 惰性构造只读浏览器：等宽字体、行号、可选中
// 复制，Cmd+F 查找条（MyGo editor 内建）。
func (m *AlphaModel) systemHostsViewerState() *editor.State {
	if m.systemHostsViewer == nil {
		m.systemHostsViewer = &editor.State{
			Buffer:          editor.NewBuffer(""),
			Label:           "System hosts",
			ReadOnly:        true,
			KeepScrollbars:  true,
			LineNumbers:     editor.LineNumbersOn,
			NoScrollPastEnd: true,
			RenderFindBar: func(c *ui.Context, bar ui.Element, find *editor.FindBar) {
				editor.DefaultFindBar(c, bar, find)
			},
		}
	}
	return m.systemHostsViewer
}

// presentSystemHosts 把读到的系统 hosts 装进只读浏览器，并用 Info 级
// 诊断标记管理块（下划线 + 悬停说明 + 滚动条标记，即 MyGo 现有的
// 高亮机制）。
func (m *AlphaModel) presentSystemHosts() {
	viewer := m.systemHostsViewerState()
	viewer.Buffer.Set(m.systemHosts)
	var marks []editor.Diagnostic
	if start, end, ok := hostsfile.ExtractManagedBlockBytes(m.systemHosts); ok {
		marks = append(marks, editor.Diagnostic{
			Start: start, End: end,
			Severity: editor.SeverityInfo,
			Message:  "Written by mHost",
			Source:   "mHost",
		})
	}
	viewer.SetDiagnostics(viewer.Buffer.Version(), marks)
}

func (m *AlphaModel) systemHostsView(c *ui.Context) {
	theme := c.Theme()
	m.LoadSystemHosts(context.Background())
	pageColumn(c).Children(func() {
		pageHeader(c, "System Hosts · read only", func() {
			if ui.Button(c, "Refresh").Disabled(m.systemHostsLoading).Clicked() {
				m.RefreshSystemHosts()
			}
			if m.systemHostsLoaded && m.systemHostsErr == nil && m.systemHosts != "" {
				if ui.Button(c, m.copyButtonLabel("system_hosts.all", "Copy All")).Clicked() {
					c.WriteClipboard(m.systemHosts)
					m.markCopied("system_hosts.all")
				}
			}
		})
		if m.systemHostsLoading && !m.systemHostsLoaded {
			ui.Text(c, "Loading…").TextColor(theme.TextMuted)
		}
		if m.systemHostsErr != nil {
			// 读取失败不拿旧内容冒充最新：只展示错误与上次成功读取时间。
			ui.Text(c, "Cannot read the system hosts file: "+m.systemHostsErr.Error()).TextColor(theme.TextMuted)
			if !m.systemHostsReadAt.IsZero() {
				ui.Text(c, "Last successful read: "+m.systemHostsReadAt.Format("2006-01-02 15:04")).
					FontSize(fontSecondary).TextColor(theme.TextMuted)
			}
			return
		}
		if !m.systemHostsLoaded {
			return
		}
		if blockLine := managedBlockBounds(m.systemHosts); blockLine >= 0 {
			ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, fmt.Sprintf("The part mHost wrote starts at line %d", blockLine+1)).FontSize(fontSecondary).TextColor(theme.TextMuted)
				if ui.Button(c, "Jump to the mHost section").Clicked() {
					m.systemHostsViewerState().GoTo(editor.Pos{Line: blockLine})
				}
			})
		} else {
			ui.Text(c, "mHost has not written to the system hosts file yet.").FontSize(fontSecondary).TextColor(theme.TextMuted)
		}
		if m.systemHostsLoading {
			ui.Text(c, "Refreshing…").FontSize(fontSecondary).TextColor(theme.TextMuted)
		}
		editor.View(c, m.systemHostsViewerState()).Grow(1).FillWidth()
	})
}

// managedBlockBounds 返回管理块起始行号（0-based），无块返回 -1。
func managedBlockBounds(content string) int {
	for i, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == hostsfile.ManagedStart {
			return i
		}
	}
	return -1
}

// LoadBackupCount 数据页展示 apply 备份数量。读盘在 worker 侧执行；
// 失败保留旧计数并展示错误（#37：不把旧计数伪装成最新）。
func (m *AlphaModel) LoadBackupCount(ctx context.Context) {
	if m.backupCountLoaded || m.backupCountLoading || m.Hosts.Service == nil {
		return
	}
	m.backupCountLoading = true
	m.Async(func() {
		backups, err := m.Hosts.Service.ListApplyBackups(ctx)
		m.Dispatch(func() {
			if m.closed.Load() {
				return
			}
			m.backupCountLoading = false
			m.backupCountLoaded = true
			if err != nil {
				m.backupCountErr = err
				return
			}
			m.backupCountErr = nil
			m.backupCount = len(backups)
		})
	})
}

// dataView 是 Settings 的收敛形态（#37）：无可修改设置，只读展示
// 数据目录、系统 hosts 路径与 Apply 备份计数，路径可复制。
func (m *AlphaModel) dataView(c *ui.Context) {
	theme := c.Theme()
	m.LoadBackupCount(context.Background())
	pageColumn(c).Children(func() {
		pageHeader(c, "Data", nil)
		if m.Boot != nil {
			m.dataPathRow(c, "Data directory", m.Boot.DataDir, true)
			m.dataPathRow(c, "System hosts", m.Boot.HostsPath, false)
			// #66：数据目录是本应用独占的，不再与源项目 mHost 共用。
			ui.Text(c, "This app owns its data directory; the original mHost app keeps using its own.").FontSize(fontCaption).TextColor(theme.TextMuted)
		}
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			// 失败不把旧计数伪装成最新：计数不可用时不再展示数字。
			label := fmt.Sprintf("Apply backups: %d", m.backupCount)
			if m.backupCountErr != nil {
				label = "Apply backups: unavailable"
			} else if m.backupCountLoading && !m.backupCountLoaded {
				label = "Apply backups: loading…"
			}
			ui.Text(c, label).SingleLine().Grow(1)
			if m.backupCountErr != nil {
				ui.Text(c, "count unavailable: "+m.backupCountErr.Error()).FontSize(fontSecondary).TextColor(theme.TextMuted)
			}
			if ui.Button(c, "Refresh").Disabled(m.backupCountLoading).Clicked() {
				m.backupCountLoaded = false
				m.LoadBackupCount(context.Background())
			}
		})
	})
}

// dataPathRow 展示一条长路径：单行截断 + 复制入口（#37）。
//
// 数据目录还给一个「在 Finder 中打开」：路径再长，Finder 里也能一眼
// 看到里面装了什么（#95）。
func (m *AlphaModel) dataPathRow(c *ui.Context, label, path string, revealable bool) {
	ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label+":").SingleLine()
		ui.Text(c, path).SingleLine().Grow(1)
		copyKey := "data." + label
		if path != "" && ui.Button(c, m.copyButtonLabel(copyKey, "Copy")).Clicked() {
			c.WriteClipboard(path)
			m.markCopied(copyKey)
		}
		if revealable && path != "" && ui.Button(c, "Show in Finder").Clicked() {
			if err := revealInFinder(path); err != nil {
				m.setShellProblem("Could not open the data directory in Finder.", err)
			}
		}
	})
}

// 生命周期与 App 接线：全部委托给 Hosts 主链路。
// RequestQuit 把退出请求转给 Hosts 主链路，并在 DNS 侧有未保存草稿时
// 弹选择框。
//
// 两侧的门禁要分开处理：hosts 侧有草稿时由 hosts 自己的对话框接手；
// hosts 侧干净、但 DNS 侧有草稿时，这里弹自己的选择框。直接 return
// false 而不给出路会把应用变成退不出去。
func (m *AlphaModel) RequestQuit() bool {
	// 编辑器里的改动是一帧一帧折回草稿的：用户敲完最后一个字符立刻按
	// Cmd-Q，那一笔可能还没折进去。先同步一次，别把刚输入的内容丢掉。
	m.Hosts.SyncFromEditor()
	if m.DNS != nil {
		m.DNS.SyncFromEditor()
	}
	// hosts 正在写系统 hosts：等它写完（hosts 自己的门禁会等）。
	if m.Hosts.Phase == HostsPhaseApplying {
		return m.Hosts.RequestQuit()
	}
	hostsCount := m.Hosts.unsavedDraftCount()
	dnsCount := 0
	if m.DNS != nil {
		dnsCount = m.DNS.UnsavedDraftCount()
	}
	if hostsCount > 0 || dnsCount > 0 {
		m.quitPrompt = true
		m.quitPromptHosts = hostsCount
		m.quitPromptDNS = dnsCount
		return false
	}
	return m.Hosts.RequestQuit()
}

// CancelQuit 取消退出请求。
func (m *AlphaModel) CancelQuit() {
	m.Hosts.CancelQuit()
	m.quitPrompt = false
}

// markCopied 记录最近一次复制操作并定时恢复按钮文案（#175）。
func (m *AlphaModel) markCopied(key string) {
	m.copyMu.Lock()
	m.copiedKey = key
	m.copySeq++
	seq := m.copySeq
	if m.copyTimer != nil {
		m.copyTimer.Stop()
	}
	ttl := m.copyFeedbackTTL
	if ttl <= 0 {
		ttl = defaultCopyFeedbackTTL
	}
	dispatch := m.Dispatch
	m.copyTimer = time.AfterFunc(ttl, func() {
		if m.closed.Load() {
			return
		}
		clear := func() {
			if m.closed.Load() {
				return
			}
			m.copyMu.Lock()
			if m.copySeq == seq {
				m.copiedKey = ""
			}
			m.copyMu.Unlock()
		}
		if dispatch != nil {
			dispatch(clear)
		} else {
			clear()
		}
	})
	m.copyMu.Unlock()
}

// copyButtonLabel 返回复制按钮文案：刚刚复制过的按钮短暂显示 "Copied"。
func (m *AlphaModel) copyButtonLabel(key, fallback string) string {
	m.copyMu.Lock()
	copied := m.copiedKey == key
	m.copyMu.Unlock()
	if copied {
		return "Copied"
	}
	return fallback
}

// hasModalOpen 报告当前是否有任何对话框打开，用于阻止全局导航快捷键误切页（#175）。
func (m *AlphaModel) hasModalOpen() bool {
	if m.quitPrompt || m.aboutOpen || m.overlapOpen || m.pendingRestore != nil {
		return true
	}
	if m.Hosts != nil && (m.Hosts.PendingCreate || m.Hosts.PendingRename != "" ||
		m.Hosts.PendingDelete != "" || m.Hosts.PendingQuit ||
		m.Hosts.pendingQuickApply != nil || len(m.Hosts.PendingImportFiles) > 0) {
		return true
	}
	if m.DNS != nil && (m.DNS.PendingCreate || m.DNS.PendingRename != "" || m.DNS.PendingDelete != "") {
		return true
	}
	if m.AdBlock != nil && (m.AdBlock.AddSourceOpen || m.AdBlock.PendingRemoveSource != "") {
		return true
	}
	return false
}

func (m *AlphaModel) Close() error {
	m.closed.Store(true)
	m.cancelUpdateCheck()
	m.copyMu.Lock()
	if m.copyTimer != nil {
		m.copyTimer.Stop()
		m.copyTimer = nil
	}
	m.copyMu.Unlock()
	if m.dnsCancel != nil {
		m.dnsCancel()
	}
	if m.dnsStop != nil {
		close(m.dnsStop)
	}
	if m.DNS != nil {
		_ = m.DNS.Close()
	}
	// 广告屏蔽的后台刷新也要停：否则退出过程中它可能正在抓取并往
	// adblock.json / adblock-cache/ 写文件。
	if m.Boot != nil && m.Boot.AdBlock != nil {
		m.Boot.AdBlock.Close()
	}
	// 页面自己也关：取消进行中的刷新，并让后台结果不再写回已销毁的窗口。
	if m.AdBlock != nil {
		m.AdBlock.Close()
	}
	return m.Hosts.Close()
}
func (m *AlphaModel) SetDispatch(fn func(func())) {
	m.Dispatch = fn
	m.Hosts.SetDispatch(fn)
	if m.DNS != nil {
		m.DNS.SetDispatch(fn)
	}
	if m.AdBlock != nil {
		m.AdBlock.Dispatch = fn
	}
}

// SetOnSafeToQuit 记录“可以安全退出”的回调。
//
// hosts 侧拿到的不是回调本身，而是壳层的合并门禁：hosts 的任何退出
// 路径（含 apply 写入结束后）都要先过一遍，否则 DNS 侧的未保存草稿
// 会被静默丢弃。
func (m *AlphaModel) SetOnSafeToQuit(fn func()) {
	m.onSafeToQuit = fn
	m.Hosts.SetOnSafeToQuit(m.gateSafeQuit)
}

// gateSafeQuit 是退出前的最后一道门：DNS 侧还有未保存草稿时弹选择框。
func (m *AlphaModel) gateSafeQuit() {
	if m.DNS != nil && m.DNS.HasUnsavedDrafts() {
		m.quitPrompt = true
		m.quitPromptHosts = m.Hosts.unsavedDraftCount()
		m.quitPromptDNS = m.DNS.UnsavedDraftCount()
		return
	}
	m.quitNow()
}

// SetProblem 设置问题提示。
//
// 壳层横幅跨页可见：DNS 模式的问题如果只显示在 DNS 页，用户停在 Hosts
// 页时看到的就是“出了事但没有任何提示”。
func (m *AlphaModel) SetProblem(p *app.UIError) {
	m.problem = p
}
