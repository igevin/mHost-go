package desktop

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/igevin/mHost-go/internal/adblock"
)

// 广告屏蔽页面的呈现（#109，#147 清爽化）。
//
// 页面挂在 DNS 模式的二级入口上：顶级导航只放 Hosts / DNS 两种可并存的
// 模式（#93）。整页的顺序按「先说状态、再改配置」排：
//
//	状态卡（开着没、在不在拦、依赖 DNS 模式那句说明、开关与自动刷新）
//	→ 广告来源 → 白名单 → 拦截统计
//
// 通知由壳层统一展示（#92）：这里不画横幅，抓取失败之类的问题走
// Notifications()。
//
// #147 的三条规矩：
//   - 不问用户技术名词：应答方式与列表格式收进添加对话框的「高级选项」；
//   - 同一件事只说一遍：依赖 DNS 模式的说明只在 DNS 没开时出现一次；
//   - 与其它页面同一套惯例：pageColumn 容器、卡片、动作菜单、对话框。

// View 渲染广告屏蔽页面。
func (m *AdBlockModel) View(c *ui.Context) {
	m.Load()
	// 来源与白名单是无限增长的列表：页面内容必须放在滚动容器里，否则条目
	// 一多就撑破窗口（#147）。对话框挂在滚动容器外面，弹层不跟着滚。
	ui.Scroll(c).Fill().Children(func() {
		pageColumn(c).Children(func() {
			if m.Service == nil {
				m.unavailableCard(c)
				return
			}
			m.statusCard(c)
			m.sourcesCard(c)
			m.whitelistCard(c)
			m.customBlocksCard(c)
			m.domainCheckCard(c)
			m.statsCard(c)
			m.activityCard(c)
		})
	})
	m.addSourceDialog(c)
	m.removeSourceDialog(c)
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
		// 以为广告已经被挡住了。DNS 模式开着时这句话是纯噪音，不渲染。
		// 说了就要给出路：旁边直接给一个跳到 DNS 页的入口（#147 闭环）。
		if notice := m.DependencyNotice(); notice != "" {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, notice).FontSize(fontSecondary).
					TextColor(theme.Warning).Grow(1).MinWidth(0)
				if m.canOpenDNSMode() && ui.Button(c, "Open DNS Mode").Clicked() {
					m.OpenDNSMode()
				}
			})
		}
		if m.BusyLabel != "" {
			ui.Text(c, m.BusyLabel).FontSize(fontSecondary).TextColor(theme.TextMuted)
		}

		enabled := m.State.Enabled
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if ui.Checkbox(c, &enabled, "Block ads").Clicked() {
				m.SetEnabled(enabled)
			}
			ui.Text(c, "Blocking applies to domains looked up through this app.").
				FontSize(fontCaption).TextColor(theme.TextMuted).Grow(1).MinWidth(0)
			if m.State.Enabled {
				if m.IsPaused() {
					if ui.Button(c, "Resume Now").Disabled(m.BusyLabel != "").Clicked() {
						m.ResumePause()
					}
				} else {
					ui.MenuButton(c, "Pause…", func(menu *ui.Menu) {
						if menu.Item("Pause for 5 minutes").Chosen() {
							m.PauseFor(5 * time.Minute)
						}
						if menu.Item("Pause for 10 minutes").Chosen() {
							m.PauseFor(10 * time.Minute)
						}
						if menu.Item("Pause for 15 minutes").Chosen() {
							m.PauseFor(15 * time.Minute)
						}
						if menu.Item("Pause for 30 minutes").Chosen() {
							m.PauseFor(30 * time.Minute)
						}
					}).Disabled(m.BusyLabel != "")
				}
			}
		})

		cnameCloaking := m.CNAMECloaking
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if ui.Checkbox(c, &cnameCloaking, "Block CNAME cloaking").Clicked() {
				m.SetCNAMECloaking(cnameCloaking)
			}
			ui.Text(c, "Catches trackers disguised behind first-party CNAME aliases.").
				FontSize(fontCaption).TextColor(theme.TextMuted)
		})

		// 自动刷新：复选框 + 间隔输入框（没勾选时禁用），Enter 提交。
		// 关掉自动刷新就是取消勾选，不再有「间隔填 0」这个特例。
		auto := m.autoRefreshOn()
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if ui.Checkbox(c, &auto, "Refresh the sources automatically").Clicked() {
				m.SetAutoRefreshEnabled(auto)
			}
			input := ui.TextInput(c, &m.IntervalInput).Placeholder("hours").Width(72).Disabled(!auto)
			if input.Submitted() {
				m.CommitInterval()
			}
			ui.Text(c, "hours").FontSize(fontSecondary).TextColor(theme.TextMuted)
		})
		// 提交靠回车：下面这行说清楚现在生效的是什么，草稿没提交时提醒按
		// 回车（不在那一行里加元素）。
		ui.Text(c, adBlockAutoRefreshHint(m.State, m.IntervalInput)).
			FontSize(fontCaption).TextColor(theme.TextMuted)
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
			if ui.PrimaryButton(c, "Add a Source").Disabled(m.BusyLabel != "").Clicked() {
				m.OpenAddSource()
			}
		})
		if len(m.State.Sources) == 0 {
			ui.Text(c, "No sources yet. Add a list to start blocking.").
				FontSize(fontSecondary).TextColor(theme.TextMuted)
		}
		for _, source := range m.State.Sources {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, adBlockSourceLine(source)).FontSize(fontBody).Grow(1).MinWidth(0)
					// 只在与默认不同时才补一行：默认的应答方式与列表格式
					// 不该印在每一行下面。
					if detail := adBlockSourceDetail(source); detail != "" {
						ui.Text(c, detail).FontSize(fontCaption).TextColor(theme.TextMuted)
					}
				})
				toggle := "Pause"
				if !source.Enabled {
					toggle = "Resume"
				}
				if ui.Button(c, toggle).Disabled(m.BusyLabel != "").Clicked() {
					m.SetSourceEnabled(source.ID, !source.Enabled)
				}
				// 其余动作进菜单：与 Hosts / DNS 页的「Profile actions」同一
				// 套惯例，一行里不再平铺三个按钮。
				ui.MenuButton(c, "Source actions", func(menu *ui.Menu) {
					if menu.Item("Edit…").Disabled(m.BusyLabel != "").Chosen() {
						m.OpenEditSource(source.ID)
					}
					if menu.Item("Refresh").Disabled(m.BusyLabel != "").Chosen() {
						m.RefreshSource(source.ID)
					}
					menu.Separator()
					if menu.Item("Remove").Danger().Disabled(m.BusyLabel != "").Chosen() {
						m.RequestRemoveSource(source.ID)
					}
				}).Disabled(m.BusyLabel != "")
			})
		}
	})
}

// addSourceDialog 是「添加来源」对话框：表单不再常驻卡片里（#147）。
//
// 应答方式是有默认值的技术选项：收进「高级选项」，默认折叠，用户不展开就
// 不需要知道它存在。列表格式不再问用户 —— 服务端按内容自动探测（#147）。
func (m *AdBlockModel) addSourceDialog(c *ui.Context) {
	if !m.AddSourceOpen {
		return
	}
	open := true
	editing := m.EditingSourceID != ""
	dialogTitle := "Add a Source"
	dialogSubtitle := "Choose a popular list or paste the address of your own."
	submitLabel := "Add"
	if editing {
		dialogTitle = "Edit Source"
		dialogSubtitle = "Update the list name, address, or advanced limits."
		submitLabel = "Save"
	}
	ui.Modal(c, &open, func() {
		theme := c.Theme()
		ui.Column(c).Width(480).Gap(12).Padding(16).Children(func() {
			ui.Text(c, dialogTitle).FontSize(fontTitle).Bold()
			ui.Text(c, dialogSubtitle).
				FontSize(fontSecondary).TextColor(theme.TextMuted)
			name := ui.TextInput(c, &m.NewName).AutoFocus().Placeholder("Name")
			nameSubmitted := name.Submitted()
			if name.Changed() || nameSubmitted {
				m.addSourceNameTouched = true
			}
			if m.addSourceNameTouched && strings.TrimSpace(m.NewName) == "" {
				name.Error("Name is required")
				ui.Text(c, "Name is required").FontSize(fontCaption).TextColor(theme.Danger)
			}
			url := ui.TextInput(c, &m.NewURL).Placeholder("https://…")
			urlSubmitted := url.Submitted()
			if url.Changed() || urlSubmitted {
				m.addSourceURLTouched = true
			}
			if m.addSourceURLTouched && strings.TrimSpace(m.NewURL) == "" {
				url.Error("Paste the address of the list")
				ui.Text(c, "Paste the address of the list").FontSize(fontCaption).TextColor(theme.Danger)
			}
			submitted := nameSubmitted || urlSubmitted
			// 全局通知位在弹层之外：失败原因要在这个弹层里再说一遍。
			if m.addSourceProblem != "" {
				ui.Text(c, m.addSourceProblem).FontSize(fontSecondary).
					TextColor(theme.Warning).Grow(1).MinWidth(0)
			}

			ui.Collapsible(c, "Advanced", &m.advancedOpen, func() {
				ui.Text(c, "How blocked domains are answered").FontSize(fontCaption).TextColor(theme.TextMuted)
				ui.MenuButton(c, adBlockResponseLabel(m.NewResponse), func(menu *ui.Menu) {
					if menu.Item(adBlockResponseLabel(adblock.ResponseZeroAddress)).Chosen() {
						m.NewResponse = adblock.ResponseZeroAddress
					}
					if menu.Item(adBlockResponseLabel(adblock.ResponseNXDomain)).Chosen() {
						m.NewResponse = adblock.ResponseNXDomain
					}
				})
				ui.Text(c, "Maximum rules per list (leave empty for default 500,000; up to 2,000,000)").
					FontSize(fontCaption).TextColor(theme.TextMuted)
				limitInput := ui.TextInput(c, &m.NewRulesLimit).Placeholder("500000")
				if limitInput.Submitted() {
					submitted = true
				}
			})

			if !editing {
				ui.Text(c, "Popular lists").FontSize(fontSecondary).Bold()
				ui.Column(c).Gap(6).Children(func() {
					for _, preset := range adblock.PresetSources() {
						added := m.HasSourceURL(preset.URL)
						ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
								ui.Text(c, preset.Name).FontSize(fontBody).MinWidth(0)
								ui.Text(c, preset.Description).FontSize(fontCaption).TextColor(theme.TextMuted).MinWidth(0)
							})
							label := "Use"
							if added {
								label = "Added"
							}
							if ui.Button(c, label).Disabled(added || m.BusyLabel != "").Clicked() {
								m.AddPreset(preset)
							}
						})
					}
				})
			}

			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "Cancel").Clicked() {
					m.CancelAddSource()
				}
				if ui.PrimaryButton(c, submitLabel).Disabled(m.BusyLabel != "" || !m.canAddSource()).Clicked() {
					m.SaveSource()
				}
			})
			if submitted && m.canAddSource() {
				m.SaveSource()
			}
		})
	})
	if !open {
		m.CancelAddSource()
	}
}

// whitelistCard 是白名单：这些域名永远放行，支持批量粘贴添加与关键字筛选（#187）。
func (m *AdBlockModel) whitelistCard(c *ui.Context) {
	theme := c.Theme()
	card(c).Children(func() {
		ui.Text(c, "Whitelist").FontSize(fontCardTitle).Bold()
		ui.Text(c, "Domains on the whitelist are never blocked, even when a source lists them. Separate multiple domains with commas or new lines.").
			FontSize(fontSecondary).TextColor(theme.TextMuted)
		if len(m.State.Whitelist) > 0 || m.WhitelistFilter != "" {
			ui.TextInput(c, &m.WhitelistFilter).Placeholder("Filter whitelist…")
		}
		filtered := m.FilteredWhitelist()
		if len(m.State.Whitelist) == 0 {
			ui.Text(c, "The whitelist is empty.").FontSize(fontSecondary).TextColor(theme.TextMuted)
		} else if len(filtered) == 0 {
			ui.Text(c, "No whitelist entries match this filter.").FontSize(fontSecondary).TextColor(theme.TextMuted)
		}
		for _, domain := range filtered {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, domain).FontSize(fontBody).Grow(1).MinWidth(0)
				if ui.Button(c, "Remove").Disabled(m.BusyLabel != "").Clicked() {
					m.RemoveWhitelist(domain)
				}
			})
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			input := ui.TextInput(c, &m.WhitelistInput).Placeholder("example.com, cdn.example.com").Grow(1)
			canAdd := m.BusyLabel == "" && strings.TrimSpace(m.WhitelistInput) != ""
			if ui.Button(c, "Add").Disabled(!canAdd).Clicked() || (input.Submitted() && canAdd) {
				m.AddWhitelist()
			}
		})
	})
}

// customBlocksCard 是可折叠的自定义手动屏蔽域名卡片（#187）。
func (m *AdBlockModel) customBlocksCard(c *ui.Context) {
	theme := c.Theme()
	header := "Custom blocked domains"
	if len(m.CustomBlocks) > 0 {
		header = fmt.Sprintf("Custom blocked domains (%s)", formatCount(len(m.CustomBlocks)))
	}
	card(c).Children(func() {
		ui.Collapsible(c, header, &m.CustomBlocksOpen, func() {
			ui.Text(c, "Block specific domains manually without subscribing to a list. Separate multiple domains with commas or new lines.").
				FontSize(fontSecondary).TextColor(theme.TextMuted)
			if len(m.CustomBlocks) == 0 {
				ui.Text(c, "No custom blocked domains yet.").FontSize(fontSecondary).TextColor(theme.TextMuted)
			}
			for _, domain := range m.CustomBlocks {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, domain).FontSize(fontBody).Grow(1).MinWidth(0)
					if ui.Button(c, "Unblock").Disabled(m.BusyLabel != "").Clicked() {
						m.RemoveCustomBlock(domain)
					}
				})
			}
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				input := ui.TextInput(c, &m.CustomBlockInput).Placeholder("ads.example.com, tracker.example.net").Grow(1)
				canBlock := m.BusyLabel == "" && strings.TrimSpace(m.CustomBlockInput) != ""
				if ui.Button(c, "Block").Disabled(!canBlock).Clicked() || (input.Submitted() && canBlock) {
					m.AddCustomBlocks()
				}
			})
		})
	})
}

// removeSourceDialog 是删除广告来源前的二次确认对话框（#175）。
func (m *AdBlockModel) removeSourceDialog(c *ui.Context) {
	if m.PendingRemoveSource == "" {
		return
	}
	open := true
	name := m.sourceName(m.PendingRemoveSource)
	message := fmt.Sprintf("Remove %q? Its blocked domains will stop taking effect.", name)
	switch ui.AlertDialog(c, &open, "Remove source", message, "Remove Source", "Cancel") {
	case 0:
		m.ConfirmRemoveSource()
	case 1:
		m.CancelRemoveSource()
	default:
		if !open {
			m.CancelRemoveSource()
		}
	}
}

// domainCheckCard 是域名裁决测试器：输入任意域名即时显示当前裁决与命中规则（#186）。
func (m *AdBlockModel) domainCheckCard(c *ui.Context) {
	theme := c.Theme()
	card(c).Children(func() {
		ui.Text(c, "Check a domain").FontSize(fontCardTitle).Bold()
		ui.Text(c, "See whether a domain would be blocked or allowed with your current settings.").
			FontSize(fontSecondary).TextColor(theme.TextMuted)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c, &m.CheckDomainInput).Placeholder("ads.example.com").Grow(1)
			if candidate, ok := m.CheckDomainAllowCandidate(); ok {
				if ui.Button(c, "Allow").Disabled(m.BusyLabel != "").Clicked() {
					m.AllowDomain(candidate)
				}
			}
		})
		if result := m.CheckDomainResult(); result != "" {
			ui.Text(c, result).FontSize(fontSecondary).Grow(1).MinWidth(0)
		}
	})
}

// maxVisibleActivityRows 控制单次渲染展示的活动记录条数上限，保持页面流畅。
const maxVisibleActivityRows = 50

// activityCard 是可折叠的近期拦截与放行记录面板，支持过滤、清空与一键加白（#186）。
func (m *AdBlockModel) activityCard(c *ui.Context) {
	theme := c.Theme()
	filtered := m.FilteredActivity()
	hasFilter := strings.TrimSpace(m.ActivityFilter) != ""
	card(c).Children(func() {
		ui.Collapsible(c, adBlockActivityHeader(len(filtered), len(m.Activity), hasFilter), &m.ActivityOpen, func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c, &m.ActivityFilter).Placeholder("Filter domains…").Grow(1)
				if ui.Button(c, "Clear").Disabled(len(m.Activity) == 0).Clicked() {
					m.ClearActivity()
				}
			})
			if len(m.Activity) == 0 {
				ui.Text(c, "No recent blocks or whitelist matches yet.").
					FontSize(fontSecondary).TextColor(theme.TextMuted)
				return
			}
			if len(filtered) == 0 {
				ui.Text(c, "No activity matches this filter.").
					FontSize(fontSecondary).TextColor(theme.TextMuted)
				return
			}
			visible := filtered
			if len(visible) > maxVisibleActivityRows {
				visible = visible[:maxVisibleActivityRows]
			}
			for _, event := range visible {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(c, event.Domain).FontSize(fontBody).Grow(1).MinWidth(0)
						ui.Text(c, adBlockActivitySummary(event)).FontSize(fontCaption).TextColor(theme.TextMuted)
					})
					if event.Action != adblock.ActionNone {
						if m.IsDomainWhitelisted(event.Domain) {
							ui.Button(c, "Allowed").Disabled(true)
						} else if ui.Button(c, "Allow").Disabled(m.BusyLabel != "").Clicked() {
							m.AllowDomain(event.Domain)
						}
					}
				})
			}
			if len(filtered) > len(visible) {
				ui.Text(c, fmt.Sprintf("Showing the latest %d of %s matching entries.", len(visible), formatCount(len(filtered)))).
					FontSize(fontCaption).TextColor(theme.TextMuted)
			}
		})
	})
}

// statsCard 是拦截统计：主数字是「拦了多少次」，放行的数只做补充。
func (m *AdBlockModel) statsCard(c *ui.Context) {
	theme := c.Theme()
	card(c).Children(func() {
		ui.Text(c, "Blocking so far").FontSize(fontCardTitle).Bold()
		ui.Text(c, adBlockStatsHeadline(m.Stats)).FontSize(fontTitle).Bold().Grow(1).MinWidth(0)
		ui.Text(c, adBlockStatsDetail(m.Stats)).FontSize(fontSecondary).TextColor(theme.TextMuted)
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

// lightState 是状态灯：开着且真的在拦才是绿色；临时暂停时显示琥珀色提醒。
func (m *AdBlockModel) lightState() lightState {
	if m.Service == nil || !m.State.Enabled {
		return lightMuted
	}
	if m.IsPaused() {
		return lightWarning
	}
	if !m.dnsRunning() || m.Rules.ZeroAddress+m.Rules.NXDomain == 0 {
		return lightWarning
	}
	return lightHealthy
}
