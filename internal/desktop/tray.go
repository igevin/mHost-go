package desktop

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/igevin/mHost-go/internal/app/appname"
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

// 托盘状态与快捷操作（#176）。
//
// 纯逻辑与原生托盘调用解耦：状态摘要、Tooltip、菜单项构建与差量对比都不碰
// 原生 Cocoa API，可以在 Linux 上完整单测；只有在快照真正变化时才调用
// tray.SetMenu / tray.SetToolTip，避免每帧重建原生菜单。

// trayProfile 是托盘子菜单里的一条 Hosts Profile 摘要。
type trayProfile struct {
	ID     string
	Name   string
	Active bool
}

// traySnapshot 是托盘菜单渲染所需的不可变状态快照。
type traySnapshot struct {
	AppName string

	HostsActiveName string
	HostsDrifted    bool
	HostsBusy       bool
	HostsProfiles   []trayProfile

	DNSAvailable  bool
	DNSCollecting bool
	DNSState      dnsstatus.DisplayState
	DNSWarnings   bool
	DNSBusy       bool
	DNSAction     dnsstatus.Action

	AdBlockAvailable     bool
	AdBlockEnabled       bool
	AdBlockPaused        bool
	AdBlockPausedMinutes int
	AdBlockBusy          bool
}

// Equal 逐字段比较两份托盘快照，用于跳过无变化的原生菜单重建。
func (a traySnapshot) Equal(b traySnapshot) bool {
	return a.AppName == b.AppName &&
		a.HostsActiveName == b.HostsActiveName &&
		a.HostsDrifted == b.HostsDrifted &&
		a.HostsBusy == b.HostsBusy &&
		slices.Equal(a.HostsProfiles, b.HostsProfiles) &&
		a.DNSAvailable == b.DNSAvailable &&
		a.DNSCollecting == b.DNSCollecting &&
		a.DNSState == b.DNSState &&
		a.DNSWarnings == b.DNSWarnings &&
		a.DNSBusy == b.DNSBusy &&
		a.DNSAction == b.DNSAction &&
		a.AdBlockAvailable == b.AdBlockAvailable &&
		a.AdBlockEnabled == b.AdBlockEnabled &&
		a.AdBlockPaused == b.AdBlockPaused &&
		a.AdBlockPausedMinutes == b.AdBlockPausedMinutes &&
		a.AdBlockBusy == b.AdBlockBusy
}

// trayActions 是托盘菜单项触发的动作回调。
type trayActions struct {
	OpenWindow         func()
	OpenDNS            func()
	SwitchHostsProfile func(profileID string)
	StartDNS           func()
	StopDNS            func()
	RestoreDNS         func()
	ToggleAdBlock      func(enabled bool)
	PauseAdBlock       func(duration time.Duration)
	ResumeAdBlock      func()
}

// trayTarget 是原生 *mygo.Tray 的最小抽象，方便单测验证差量刷新。
type trayTarget interface {
	SetMenu(*mygo.Menu)
	SetToolTip(string)
}

// TrayProvider 是 AppModel 可选实现的托盘数据与动作提供者。
type TrayProvider interface {
	TraySnapshot() traySnapshot
	TrayActions(showWindow func()) trayActions
}

// trayController 负责把快照差量同步到原生托盘。
type trayController struct {
	target      trayTarget
	initialized bool
	last        traySnapshot
}

func newTrayController(target trayTarget) *trayController {
	return &trayController{target: target}
}

// Sync 仅在快照发生变化时重建托盘菜单与 Tooltip。
func (c *trayController) Sync(snap traySnapshot, actions trayActions) {
	if c == nil || c.target == nil {
		return
	}
	if c.initialized && c.last.Equal(snap) {
		return
	}
	c.last = snap
	c.last.HostsProfiles = slices.Clone(snap.HostsProfiles)
	c.initialized = true
	c.target.SetToolTip(trayToolTip(snap))
	c.target.SetMenu(mygo.NewMenu(buildTrayMenuItems(snap, actions)))
}

// trayToolTip 构造托盘图标悬停提示。
func trayToolTip(snap traySnapshot) string {
	name := snap.AppName
	if name == "" {
		name = appname.Name
	}
	parts := []string{name}
	hostsPart := "Hosts: None"
	if snap.HostsActiveName != "" {
		hostsPart = "Hosts: " + snap.HostsActiveName
		if snap.HostsDrifted {
			hostsPart += " (changed outside)"
		}
	}
	parts = append(parts, hostsPart)
	if snap.DNSAvailable {
		parts = append(parts, "DNS: "+trayDNSBrief(snap.DNSState, snap.DNSWarnings, snap.DNSCollecting))
	}
	return strings.Join(parts, " · ")
}

func trayDNSBrief(state dnsstatus.DisplayState, warnings, collecting bool) string {
	if collecting {
		return "Checking"
	}
	switch state {
	case dnsstatus.DisplayRunning:
		if warnings {
			return "On (warnings)"
		}
		return "On"
	case dnsstatus.DisplayAttention:
		return "Attention"
	default:
		return "Off"
	}
}

func trayDNSSummary(state dnsstatus.DisplayState, warnings, collecting bool) string {
	if collecting {
		return "DNS Mode: Checking…"
	}
	switch state {
	case dnsstatus.DisplayRunning:
		if warnings {
			return "DNS Mode: On (warnings)"
		}
		return "DNS Mode: On"
	case dnsstatus.DisplayAttention:
		return "DNS Mode: Needs attention"
	default:
		return "DNS Mode: Off"
	}
}

func trayHostsSummary(activeName string, drifted bool) string {
	if activeName == "" {
		return "Hosts: No profile in use"
	}
	if drifted {
		return "Hosts: " + activeName + " (changed outside)"
	}
	return "Hosts: " + activeName
}

func trayAdBlockSummary(snap traySnapshot) string {
	if !snap.AdBlockEnabled {
		return "Ad Blocking: Off"
	}
	if snap.AdBlockPaused {
		if snap.AdBlockPausedMinutes > 0 {
			return fmt.Sprintf("Ad Blocking: Paused (%d min left)", snap.AdBlockPausedMinutes)
		}
		return "Ad Blocking: Paused"
	}
	if !snap.DNSAvailable || snap.DNSState != dnsstatus.DisplayRunning {
		return "Ad Blocking: On (waiting for DNS Mode)"
	}
	return "Ad Blocking: On"
}

// buildTrayMenuItems 按当前状态构建托盘菜单项列表。
func buildTrayMenuItems(snap traySnapshot, actions trayActions) []*mygo.MenuItem {
	items := []*mygo.MenuItem{
		{Label: trayHostsSummary(snap.HostsActiveName, snap.HostsDrifted), Disabled: true},
	}
	if snap.DNSAvailable {
		items = append(items, &mygo.MenuItem{
			Label:    trayDNSSummary(snap.DNSState, snap.DNSWarnings, snap.DNSCollecting),
			Disabled: true,
		})
	}
	if snap.AdBlockAvailable {
		items = append(items, &mygo.MenuItem{Label: trayAdBlockSummary(snap), Disabled: true})
	}

	var quickItems []*mygo.MenuItem
	if len(snap.HostsProfiles) > 0 {
		sub := make([]*mygo.MenuItem, 0, len(snap.HostsProfiles))
		for _, p := range snap.HostsProfiles {
			profileID := p.ID
			sub = append(sub, &mygo.MenuItem{
				Label:    p.Name,
				Type:     mygo.MenuItemRadio,
				Checked:  p.Active,
				Disabled: snap.HostsBusy,
				Click: func(*mygo.MenuItem, *mygo.Window) {
					if actions.SwitchHostsProfile != nil {
						actions.SwitchHostsProfile(profileID)
					}
				},
			})
		}
		quickItems = append(quickItems, &mygo.MenuItem{
			Label:   "Switch Hosts Profile",
			Submenu: sub,
		})
	}

	if snap.DNSAvailable {
		switch snap.DNSAction {
		case dnsstatus.ActionStart:
			quickItems = append(quickItems, &mygo.MenuItem{
				Label:    "Turn On DNS Mode",
				Disabled: snap.DNSBusy,
				Click: func(*mygo.MenuItem, *mygo.Window) {
					if actions.StartDNS != nil {
						actions.StartDNS()
					}
				},
			})
		case dnsstatus.ActionStop:
			quickItems = append(quickItems, &mygo.MenuItem{
				Label:    "Turn Off DNS Mode",
				Disabled: snap.DNSBusy,
				Click: func(*mygo.MenuItem, *mygo.Window) {
					if actions.StopDNS != nil {
						actions.StopDNS()
					}
				},
			})
		case dnsstatus.ActionRestore:
			quickItems = append(quickItems, &mygo.MenuItem{
				Label:    "Restore System DNS",
				Disabled: snap.DNSBusy,
				Click: func(*mygo.MenuItem, *mygo.Window) {
					if actions.RestoreDNS != nil {
						actions.RestoreDNS()
					}
				},
			})
		default:
			if snap.DNSState == dnsstatus.DisplayAttention {
				quickItems = append(quickItems, &mygo.MenuItem{
					Label: "Open DNS Mode…",
					Click: func(*mygo.MenuItem, *mygo.Window) {
						if actions.OpenDNS != nil {
							actions.OpenDNS()
						}
					},
				})
			}
		}
	}

	if snap.AdBlockAvailable {
		targetEnabled := !snap.AdBlockEnabled
		quickItems = append(quickItems, &mygo.MenuItem{
			Label:    "Block Ads",
			Type:     mygo.MenuItemCheckbox,
			Checked:  snap.AdBlockEnabled,
			Disabled: snap.AdBlockBusy,
			Click: func(*mygo.MenuItem, *mygo.Window) {
				if actions.ToggleAdBlock != nil {
					actions.ToggleAdBlock(targetEnabled)
				}
			},
		})
		if snap.AdBlockEnabled {
			if snap.AdBlockPaused {
				quickItems = append(quickItems, &mygo.MenuItem{
					Label:    "Resume Ad Blocking",
					Disabled: snap.AdBlockBusy,
					Click: func(*mygo.MenuItem, *mygo.Window) {
						if actions.ResumeAdBlock != nil {
							actions.ResumeAdBlock()
						}
					},
				})
			} else {
				durations := []struct {
					label    string
					duration time.Duration
				}{
					{"For 5 minutes", 5 * time.Minute},
					{"For 10 minutes", 10 * time.Minute},
					{"For 15 minutes", 15 * time.Minute},
					{"For 30 minutes", 30 * time.Minute},
				}
				sub := make([]*mygo.MenuItem, 0, len(durations))
				for _, opt := range durations {
					d := opt.duration
					sub = append(sub, &mygo.MenuItem{
						Label:    opt.label,
						Disabled: snap.AdBlockBusy,
						Click: func(*mygo.MenuItem, *mygo.Window) {
							if actions.PauseAdBlock != nil {
								actions.PauseAdBlock(d)
							}
						},
					})
				}
				quickItems = append(quickItems, &mygo.MenuItem{
					Label:    "Pause Ad Blocking",
					Disabled: snap.AdBlockBusy,
					Submenu:  sub,
				})
			}
		}
	}

	if len(quickItems) > 0 {
		items = append(items, mygo.Separator())
		items = append(items, quickItems...)
	}

	openLabel := trayOpenLabel()
	if snap.AppName != "" {
		openLabel = "Open " + snap.AppName
	}
	items = append(items,
		mygo.Separator(),
		&mygo.MenuItem{
			Label: openLabel,
			Click: func(*mygo.MenuItem, *mygo.Window) {
				if actions.OpenWindow != nil {
					actions.OpenWindow()
				}
			},
		},
		mygo.Separator(),
		&mygo.MenuItem{Role: mygo.RoleQuit},
	)
	return items
}

// primaryDNSAction 从状态卡动作列表里挑出托盘展示的主动作。
func primaryDNSAction(actions []dnsstatus.Action) dnsstatus.Action {
	for _, action := range actions {
		switch action {
		case dnsstatus.ActionRestore, dnsstatus.ActionStop, dnsstatus.ActionStart:
			return action
		}
	}
	return ""
}

// TraySnapshot 汇总 AlphaModel 当前的托盘状态快照（#176）。
func (m *AlphaModel) TraySnapshot() traySnapshot {
	snap := traySnapshot{AppName: m.Title()}
	if m.Hosts != nil {
		snap.HostsActiveName = m.Hosts.Applied.ProfileName
		snap.HostsDrifted = m.Hosts.Applied.Drifted
		snap.HostsBusy = m.Hosts.busy()
		if len(m.Hosts.Profiles) > 0 {
			snap.HostsProfiles = make([]trayProfile, 0, len(m.Hosts.Profiles))
			for _, profile := range m.Hosts.Profiles {
				snap.HostsProfiles = append(snap.HostsProfiles, trayProfile{
					ID:     profile.ID,
					Name:   profile.Name,
					Active: profile.ID != "" && profile.ID == m.Hosts.Applied.ProfileID,
				})
			}
		}
	}
	if m.DNS != nil && m.DNS.Runtime != nil {
		view := m.DNS.dnsStatusView()
		snap.DNSAvailable = true
		snap.DNSCollecting = view.Collecting
		snap.DNSState = view.State
		snap.DNSWarnings = len(view.Warnings) > 0
		snap.DNSBusy = m.DNS.busy()
		snap.DNSAction = primaryDNSAction(view.Actions)
	}
	if m.AdBlock != nil && m.AdBlock.Service != nil {
		// 直接读模型里缓存的快照与无锁暂停时间戳，不在渲染路径上
		// 持服务锁深拷贝，避免与后台写盘竞争阻塞 UI 线程。
		snap.AdBlockAvailable = true
		snap.AdBlockEnabled = m.AdBlock.State.Enabled
		snap.AdBlockBusy = m.AdBlock.BusyLabel != ""
		if remaining, paused := m.AdBlock.PauseRemaining(); paused {
			snap.AdBlockPaused = true
			snap.AdBlockPausedMinutes = pauseRemainingMinutes(remaining)
		}
	}
	return snap
}

// RevealIfTrayDNSActionFailed 在托盘发起的 DNS 操作结束后检查结果（#176）：
// 成功时静默完成；失败时唤起主窗口并切到 DNS 页，避免用户看到「点了没反应」。
func (m *AlphaModel) RevealIfTrayDNSActionFailed(showWindow func()) {
	if !m.trayDNSActionPending || m.DNS == nil || m.DNS.busy() {
		return
	}
	m.trayDNSActionPending = false
	if m.DNS.Problem == nil {
		return
	}
	m.SelectedNav = navDNS
	if showWindow != nil {
		showWindow()
	}
}

// TrayActions 返回托盘菜单绑定的安全动作集（#176）。
//
// 所有会改动模型状态的动作都经 m.Dispatch（即 window.Update）执行：既保证
// 在 UI 主线程内修改状态，也在窗口已位于前台时立即触发界面重绘与托盘同步。
func (m *AlphaModel) TrayActions(showWindow func()) trayActions {
	reveal := func() {
		if showWindow != nil {
			showWindow()
		}
	}
	runOnUI := func(fn func()) {
		if m.Dispatch != nil {
			m.Dispatch(fn)
			return
		}
		fn()
	}
	return trayActions{
		OpenWindow: reveal,
		OpenDNS: func() {
			runOnUI(func() {
				m.SelectedNav = navDNS
				reveal()
			})
		},
		SwitchHostsProfile: func(profileID string) {
			if profileID == "" {
				return
			}
			runOnUI(func() {
				if m.Hosts == nil {
					return
				}
				// 切走之前先折回编辑器未同步的改动，避免丢失刚输入的字符。
				m.Hosts.SyncFromEditor()
				m.SelectedNav = navHosts
				// 已经是当前生效且未漂移、未修改的 Profile：唤起窗口选中即可，
				// 不无谓触发 Apply / 授权弹框。
				if profileID == m.Hosts.Applied.ProfileID && !m.Hosts.Applied.Drifted {
					draft := m.Hosts.drafts[profileID]
					if draft == nil || draft.content == draft.savedContent {
						m.Hosts.SelectProfile(profileID)
						reveal()
						return
					}
				}
				// 始终沿用现有风险分流与预览/确认安全语义，唤起主窗口让用户确认。
				m.Hosts.SelectAndStartApply(profileID)
				reveal()
			})
		},
		StartDNS: func() {
			runOnUI(func() {
				if m.DNS != nil && m.DNS.Runtime != nil {
					m.trayDNSActionPending = true
					m.DNS.StartDNSMode()
					m.RevealIfTrayDNSActionFailed(showWindow)
				}
			})
		},
		StopDNS: func() {
			runOnUI(func() {
				if m.DNS != nil && m.DNS.Runtime != nil {
					m.trayDNSActionPending = true
					m.DNS.StopDNSMode()
					m.RevealIfTrayDNSActionFailed(showWindow)
				}
			})
		},
		RestoreDNS: func() {
			runOnUI(func() {
				if m.DNS != nil && m.DNS.Runtime != nil {
					m.trayDNSActionPending = true
					m.DNS.RestoreSystemDNS()
					m.RevealIfTrayDNSActionFailed(showWindow)
				}
			})
		},
		ToggleAdBlock: func(enabled bool) {
			runOnUI(func() {
				if m.AdBlock != nil && m.AdBlock.Service != nil {
					m.AdBlock.SetEnabled(enabled)
				}
			})
		},
		PauseAdBlock: func(duration time.Duration) {
			runOnUI(func() {
				if m.AdBlock != nil && m.AdBlock.Service != nil {
					m.AdBlock.PauseFor(duration)
				}
			})
		},
		ResumeAdBlock: func() {
			runOnUI(func() {
				if m.AdBlock != nil && m.AdBlock.Service != nil {
					m.AdBlock.ResumePause()
				}
			})
		},
	}
}
