package desktop

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/igevin/mHost-go/internal/adblock"
	app "github.com/igevin/mHost-go/internal/app"
)

// 广告屏蔽页面的呈现（#109）。
//
// 页面挂在 DNS 模式的二级入口上：顶级导航只放 Hosts / DNS 两种可并存的
// 模式（#93）。整页的顺序按「先说状态、再改配置」排：
//
//	状态卡（开着没、在不在拦、依赖 DNS 模式那句说明、开关与自动刷新）
//	→ 广告来源 → 白名单 → 拦截统计
//
// 通知由壳层统一展示（#92）：这里不画横幅，抓取失败之类的问题走
// Notifications()。

// View 渲染广告屏蔽页面。
func (m *AdBlockModel) View(c *ui.Context) {
	m.Load()
	theme := c.Theme()
	ui.Column(c).Fill().Gap(12).Padding(14, 20).Children(func() {
		if m.Service == nil {
			m.unavailableCard(c)
			return
		}
		m.statusCard(c)
		m.sourcesCard(c)
		m.whitelistCard(c)
		m.statsCard(c)
		_ = theme
	})
}

// statusCard 是状态卡：现在是什么状态、为什么，以及总开关。
func (m *AdBlockModel) statusCard(c *ui.Context) {
	theme := c.Theme()
	card(c).Children(func() {
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			statusDot(c, lightColor(m.lightState(), theme), iconLarge)
			ui.Text(c, m.StatusLine()).FontSize(fontTitle).Bold().Grow(1).MinWidth(0)
		})
		// 依赖关系必须写明白：DNS 模式没开时广告屏蔽不生效，用户不该
		// 以为广告已经被挡住了。
		ui.Text(c, m.DependencyNotice()).FontSize(fontSecondary).
			TextColor(dependencyColor(m.dnsRunning(), theme)).Grow(1).MinWidth(0)
		if m.BusyLabel != "" {
			ui.Text(c, m.BusyLabel).FontSize(fontSecondary).TextColor(theme.TextMuted)
		}

		enabled := m.State.Enabled
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if ui.Checkbox(c, &enabled, "Block ads").Clicked() {
				m.SetEnabled(enabled)
			}
			ui.Text(c, "Blocking applies to domains looked up through this app.").
				FontSize(fontCaption).TextColor(theme.TextMuted)
		})

		auto := m.autoRefreshOn()
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if ui.Checkbox(c, &auto, "Refresh the sources automatically").Clicked() {
				m.SetAutoRefreshEnabled(auto)
			}
			ui.Text(c, "every").FontSize(fontSecondary).TextColor(theme.TextMuted)
			ui.TextInput(c, &m.IntervalInput).Placeholder("hours").Width(72)
			if ui.Button(c, "Apply").Disabled(m.BusyLabel != "").Clicked() {
				m.CommitInterval()
			}
			ui.Text(c, "hours (0 turns automatic refresh off)").
				FontSize(fontCaption).TextColor(theme.TextMuted)
		})
	})
}

// sourcesCard 是广告来源管理。
func (m *AdBlockModel) sourcesCard(c *ui.Context) {
	theme := c.Theme()
	card(c).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "Ad sources").FontSize(fontCardTitle).Bold().Grow(1)
			if ui.Button(c, "Refresh All").Disabled(m.BusyLabel != "" || len(m.State.Sources) == 0).Clicked() {
				m.RefreshAll()
			}
		})
		if len(m.State.Sources) == 0 {
			ui.Text(c, "No sources yet. Add a list to start blocking.").
				FontSize(fontSecondary).TextColor(theme.TextMuted)
		}
		for _, source := range m.State.Sources {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, adBlockSourceLine(source)).FontSize(fontBody).Grow(1).MinWidth(0)
				toggle := "Pause"
				if !source.Enabled {
					toggle = "Resume"
				}
				if ui.Button(c, toggle).Disabled(m.BusyLabel != "").Clicked() {
					m.SetSourceEnabled(source.ID, !source.Enabled)
				}
				if ui.Button(c, "Refresh").Disabled(m.BusyLabel != "").Clicked() {
					m.RefreshSource(source.ID)
				}
				if ui.Button(c, "Remove").Disabled(m.BusyLabel != "").Clicked() {
					m.RemoveSource(source.ID)
				}
			})
			ui.Text(c, adBlockResponseLabel(source.Response)+" · "+adBlockFormatLabel(source.Format)).
				FontSize(fontCaption).TextColor(theme.TextMuted)
		}

		ui.Text(c, "Add a source").FontSize(fontBody).Bold()
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c, &m.NewName).Placeholder("Name").Grow(1)
			ui.TextInput(c, &m.NewURL).Placeholder("https://…").Grow(2)
		})
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.MenuButton(c, adBlockResponseLabel(m.NewResponse), func(menu *ui.Menu) {
				if menu.Item(adBlockResponseLabel(adblock.ResponseZeroAddress)).Chosen() {
					m.NewResponse = adblock.ResponseZeroAddress
				}
				if menu.Item(adBlockResponseLabel(adblock.ResponseNXDomain)).Chosen() {
					m.NewResponse = adblock.ResponseNXDomain
				}
			})
			ui.MenuButton(c, adBlockFormatLabel(m.NewFormat), func(menu *ui.Menu) {
				if menu.Item(adBlockFormatLabel(adblock.FormatHosts)).Chosen() {
					m.NewFormat = adblock.FormatHosts
				}
				if menu.Item(adBlockFormatLabel(adblock.FormatDomains)).Chosen() {
					m.NewFormat = adblock.FormatDomains
				}
			})
			if ui.PrimaryButton(c, "Add").Disabled(m.BusyLabel != "").Clicked() {
				m.AddSource()
			}
		})
	})
}

// whitelistCard 是白名单：这些域名永远放行。
func (m *AdBlockModel) whitelistCard(c *ui.Context) {
	theme := c.Theme()
	card(c).Children(func() {
		ui.Text(c, "Whitelist").FontSize(fontCardTitle).Bold()
		ui.Text(c, "Domains on the whitelist are never blocked, even when a source lists them.").
			FontSize(fontSecondary).TextColor(theme.TextMuted)
		if len(m.State.Whitelist) == 0 {
			ui.Text(c, "The whitelist is empty.").FontSize(fontSecondary).TextColor(theme.TextMuted)
		}
		for _, domain := range m.State.Whitelist {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, domain).FontSize(fontBody).Grow(1).MinWidth(0)
				if ui.Button(c, "Remove").Disabled(m.BusyLabel != "").Clicked() {
					m.RemoveWhitelist(domain)
				}
			})
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c, &m.WhitelistInput).Placeholder("example.com").Grow(1)
			if ui.Button(c, "Add").Disabled(m.BusyLabel != "").Clicked() {
				m.AddWhitelist()
			}
		})
	})
}

// statsCard 是拦截统计。
func (m *AdBlockModel) statsCard(c *ui.Context) {
	theme := c.Theme()
	card(c).Children(func() {
		ui.Text(c, "Blocking so far").FontSize(fontCardTitle).Bold()
		ui.Text(c, adBlockStatsLine(m.Stats)).FontSize(fontBody).Grow(1).MinWidth(0)
		ui.Text(c, "Counts start over when the app restarts.").
			FontSize(fontCaption).TextColor(theme.TextMuted)
	})
}

// unavailableCard 是「广告屏蔽不可用」的说明卡。
//
// 不可用时必须明说原因与出路：静默不渲染的结果就是用户找不到开关，也
// 不知道为什么（与 DNS 模式不可用同一规矩）。
func (m *AdBlockModel) unavailableCard(c *ui.Context) {
	theme := c.Theme()
	card(c).Children(func() {
		ui.Text(c, "Ad blocking is unavailable").FontSize(fontCardTitle).Bold()
		ui.Text(c, "The ad blocking settings could not be read, so nothing is being blocked. Your settings were left untouched.").
			FontSize(fontSecondary).TextColor(theme.TextMuted)
		if m.UnavailableReason != "" {
			ui.Text(c, m.UnavailableReason).FontSize(fontCaption).TextColor(theme.TextMuted)
		}
	})
}

// lightState 是状态灯：开着且真的在拦才是绿色。
func (m *AdBlockModel) lightState() lightState {
	if m.Service == nil || !m.State.Enabled {
		return lightMuted
	}
	if !m.dnsRunning() || m.Rules.ZeroAddress+m.Rules.NXDomain == 0 {
		return lightWarning
	}
	return lightHealthy
}

// dependencyColor 依赖提示的颜色：DNS 模式没开时用警告色。
func dependencyColor(dnsRunning bool, theme *ui.Theme) ui.Color {
	if dnsRunning {
		return theme.TextMuted
	}
	return theme.Warning
}

// CommitInterval 把输入框里的小时数应用成自动刷新间隔。
func (m *AdBlockModel) CommitInterval() {
	hours, err := strconv.Atoi(strings.TrimSpace(m.IntervalInput))
	if err != nil {
		m.Problem = &app.UIError{
			Kind:    app.ErrorWrite,
			Message: "The automatic refresh could not be changed: " + strings.TrimSpace(m.IntervalInput) + " is not a number of hours",
		}
		return
	}
	// 间隔与开关是两件事：Apply 只改间隔，不会把用户关掉的自动刷新重新
	// 打开（AI Review）；间隔 0 例外 —— 0 就是不自动刷新。
	m.SetAutoRefresh(m.State.AutoRefreshEnabled && hours > 0, hours)
	if m.Problem == nil && hours > 0 && !m.State.AutoRefreshEnabled {
		// 说清楚：间隔改了，但自动刷新还关着。
		m.Info = fmt.Sprintf("Automatic refresh is off. Turn it on to refresh every %d hours.", hours)
	}
}
