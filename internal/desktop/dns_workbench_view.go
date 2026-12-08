package desktop

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

// View 渲染 DNS 工作台。
//
// 信息架构沿用源项目：Profile 分模式管理。DNS 这一页只管 DNS 模式的
// Profile，hosts 模式的仍在 Hosts 页 —— 两边的规则语义不同，混在一
// 起会让用户以为同一条规则在两个地方都生效。
func (m *DNSWorkbenchModel) View(c *ui.Context) {
	theme := c.Theme()
	m.Editor.RenderFindBar = func(c *ui.Context, bar ui.Element, find *editor.FindBar) {
		m.findBar = find
		editor.DefaultFindBar(c, bar, find)
	}
	m.SyncFromEditor()
	m.updateDNSDiagnostics()
	// Cmd+N 新建、Cmd+S 保存（#95/#173）。DNS 页没有“应用”这一步：保存即
	// 生效（规则热加载），所以这里不绑 Cmd+Return。
	ui.Column(c).Fill().OnShortcut(ui.Cmd, ui.KeyN, func() {
		m.RequestCreateProfile()
	}).OnShortcut(ui.Cmd, ui.KeyS, func() {
		m.Save()
	}).Children(func() {
		// 通知由壳层统一展示时，页面自己不再画横幅。
		if !m.HostedByShell {
			if m.Problem != nil {
				problem := *m.Problem
				ui.Column(c).Gap(4).Padding(10, 20).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
					ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
						ui.Text(c, problem.Message).Bold().Grow(1).MinWidth(0)
						// 闸门挡住时给一条出路：用户确认后仍然接管（#157）。
						if m.ProblemCanForce && ui.Button(c, "Take Over Anyway").Disabled(m.busy()).Clicked() {
							m.StartDNSModeForce()
						}
						if problem.Detail != "" && ui.Button(c, "Copy Details").Clicked() {
							mygo.Clipboard.WriteText(problem.Detail)
						}
						if ui.Button(c, "Dismiss").Clicked() {
							m.Problem = nil
							m.ProblemCanForce = false
						}
					})
					if problem.Detail != "" {
						ui.Collapsible(c, "Technical details", &m.problemDetailsOpen, func() {
							ui.Text(c, problem.Detail).FontSize(fontCaption).TextColor(theme.TextMuted)
						})
					}
				})
			}
			if m.Info != "" {
				ui.Row(c).Gap(10).Padding(8, 20).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
					ui.Text(c, m.Info).FontSize(fontSecondary).Grow(1)
					if ui.Button(c, "Dismiss").Clicked() {
						m.Info = ""
					}
				})
			}
			m.importResultsPanel(c)
		}
		// 状态卡是页面第一视觉锚点，留出外边距让它成为一张“卡片”，
		// 而不是一条顶到窗口边缘的横栏。
		ui.Column(c).FillWidth().Padding(12, 16, 0, 16).Gap(10).Children(func() {
			m.statusCard(c)
			m.adBlockCard(c)
		})

		if m.Phase == DNSPhaseLoading && len(m.Profiles) == 0 {
			// 加载中不能显示“没有 profile”：DNS 不是默认页，用户每次
			// 首次点进来都会先看到那个错误结论（还会以为按钮坏了）。
			ui.Text(c, "Loading DNS profiles…").TextColor(theme.TextMuted)
			return
		}
		if len(m.Profiles) == 0 {
			m.dnsEmptyView(c)
			return
		}

		ui.Split(c, &m.SidebarWidth, func() {
			m.profileSidebar(c)
		}, func() {
			ui.Column(c).Grow(1).FillHeight().Padding(12, 16).Gap(10).Children(func() {
				if m.SelectedID == "" {
					ui.Text(c, "Choose a profile on the left.").TextColor(theme.TextMuted)
					return
				}
				m.profileHeader(c)
				m.toolbar(c)
				// 与 Hosts 工作台保持恒定树结构（#173）：诊断数在 0 与 N 间切换
				// 时不改变编辑器父节点身份，避免打字时丢失键盘焦点。
				editorShare := &m.ProblemsSplit
				if len(m.Editor.Diagnostics()) == 0 {
					m.problemsCollapsedSplit = 100
					editorShare = &m.problemsCollapsedSplit
				}
				ui.SplitVerticalPercent(c, editorShare, func() {
					m.editorSurface(c)
				}, func() {
					if len(m.Editor.Diagnostics()) > 0 {
						m.problemsPanel(c)
					}
				}).Grow(1).FillWidth()
			})
		}).Grow(1).FillWidth()
	})
	m.createProfileDialog(c)
	m.renameProfileDialog(c)
	m.deleteProfileDialog(c)
}

// statusCard 是 DNS 模式的状态卡。
//
// 状态不是“一个开关”：系统 DNS 可能被用户改掉了、proxy 可能已经退出、
// 上一轮可能留下没收干净的接管 —— 这些情况下界面如果说“运行中”，用户
// 会以为规则生效着。
//
// 顶部只给三种稳定状态（关闭 / 运行中 / 需要处理），具体是什么情况放在
// 下面一行；警告与运行状态分开表达，采集失败时明说“可能已过期”。
func (m *DNSWorkbenchModel) statusCard(c *ui.Context) {
	if m.Runtime == nil {
		m.unavailableCard(c)
		return
	}
	theme := c.Theme()
	view := m.dnsStatusView()
	panel := card(c)
	if view.State == dnsstatus.DisplayAttention {
		// 需要注意时边框换成警告色：卡片是页面第一视觉锚点，异常要
		// 在锚点上就能看见，不能埋在卡里的一行小字里。
		panel = panel.BorderColor(theme.Warning)
	}
	panel.Children(func() {
		// Hero 行：状态灯 + 大字标题 + 主操作按钮（#174）。用户打开页面第一眼
		// 就能同时看清状态并直接开启/关闭/恢复，不再把主操作沉到卡片最底。
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			statusDot(c, lightColor(dnsLightState(view), theme), iconLarge)
			ui.Text(c, view.Title).FontSize(fontTitle).Bold().Grow(1).MinWidth(0).SingleLine().Ellipsis("…")
			if view.Progress != "" {
				ui.Text(c, view.Progress).FontSize(fontSecondary).TextColor(theme.TextMuted)
			}
			for _, action := range view.Actions {
				switch action {
				case dnsstatus.ActionStart:
					if ui.PrimaryButton(c, "Turn On").Disabled(m.busy()).Clicked() {
						m.StartDNSMode()
					}
				case dnsstatus.ActionStop:
					if ui.Button(c, "Turn Off").Disabled(m.busy()).Clicked() {
						m.StopDNSMode()
					}
				case dnsstatus.ActionRestore:
					if ui.Button(c, "Restore System DNS").Disabled(m.busy()).Clicked() {
						m.RestoreSystemDNS()
					}
				}
			}
			// 状态正常时不摆“刷新”按钮：那是开发时的动作。采集失败时
			// 才给一个重试入口。
			if view.ShowRetry && ui.Button(c, "Try Again").Disabled(m.busy()).Clicked() {
				m.RefreshStatus()
			}
		})
		if view.Reason != "" {
			ui.Text(c, view.Reason).FontSize(fontBody).Grow(1).MinWidth(0)
		}
		if view.Detail != "" {
			ui.Text(c, view.Detail).FontSize(fontSecondary).TextColor(theme.TextMuted)
		}
		for _, warning := range view.Warnings {
			ui.Text(c, warning).FontSize(fontSecondary).TextColor(theme.Warning)
		}
		if view.Stale {
			ui.Text(c, "The status shown may be out of date: "+view.StaleText).FontSize(fontSecondary).TextColor(theme.Warning)
		}
		// 上游要看得见：上游空着的话，规则之外的域名全都不通，用户
		// 只能从界面上知道这件事。
		if len(m.Status.UpstreamServers) > 0 {
			label := "Upstream DNS: " + dnsstatus.DescribeServers(m.Status.UpstreamServers)
			if source := dnsstatus.DescribeUpstreamTier(m.Status.UpstreamTier); source != "" {
				label += " (from " + source + ")"
			}
			ui.Text(c, label).FontSize(fontSecondary).TextColor(theme.TextMuted)
		}
		// 公共兜底是低频选项（#174）：正常态折叠收纳以节省纵向空间，开启时在
		// 折叠标题里回显状态；上游真正缺失/不可达时自动浮出。
		if m.upstreamNeedsAttention() {
			m.publicFallbackRow(c)
		} else {
			ui.Collapsible(c, upstreamOptionsLabel(m.publicFallback), &m.upstreamOptionsOpen, func() {
				m.publicFallbackRow(c)
			})
		}
	})
}

// upstreamOptionsLabel 返回折叠区标题：公共兜底已开启时在标题上回显状态，
// 避免收起后用户以为设置丢了。
func upstreamOptionsLabel(publicFallback bool) string {
	if publicFallback {
		return "Upstream options · Public fallback on"
	}
	return "Upstream options"
}

// upstreamNeedsAttention 报告当前是否存在上游缺失/不可达问题：这时直接露出
// 公共 DNS 兜底开关，用户不必再展开折叠区。UpstreamNote 只是「沿用旧上游」
// 的提醒，不代表上游不可用，不触发自动展开。
func (m *DNSWorkbenchModel) upstreamNeedsAttention() bool {
	return len(m.Status.UpstreamUnreachable) > 0 ||
		m.Status.UpstreamError != "" ||
		m.Verdict.State == dnsstatus.StateNoUpstream ||
		m.Verdict.State == dnsstatus.StateUpstreamUnreachable
}

// publicFallbackRow 渲染「公共 DNS 兜底」复选框。
func (m *DNSWorkbenchModel) publicFallbackRow(c *ui.Context) {
	theme := c.Theme()
	fallback := m.publicFallback
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		if ui.Checkbox(c, &fallback, "Use public DNS when no other DNS server is found").Clicked() {
			m.TogglePublicFallback(fallback)
		}
		ui.Text(c, "Public DNS is used only as a last resort.").FontSize(fontCaption).TextColor(theme.TextMuted)
	})
}

// adBlockCard 是 DNS 页上的广告屏蔽入口（#134/#174）。
//
// 广告屏蔽依赖 DNS 模式，入口放在 DNS 页的状态卡下面：保持单行紧凑状态条，
// 既一眼看清状态并直达管理页，又把纵向空间留给下方的规则编辑器。
func (m *DNSWorkbenchModel) adBlockCard(c *ui.Context) {
	if m.AdBlock == nil {
		return
	}
	theme := c.Theme()
	m.AdBlock.Load()
	ui.Row(c).FillWidth().Gap(10).Padding(8, 12).AlignItems(ui.Center).
		Radius(theme.Radius).Background(cardBackground(theme)).BorderWidth(1).BorderColor(theme.Border).
		Children(func() {
			statusDot(c, lightColor(m.AdBlock.lightState(), theme), iconStatus)
			ui.Text(c, "Ad Blocking").FontSize(fontSection).Bold().SingleLine()
			ui.Text(c, m.AdBlock.StatusLine()).FontSize(fontSecondary).
				TextColor(theme.TextMuted).Grow(1).MinWidth(0).SingleLine().Ellipsis("…")
			if ui.Button(c, "Manage Ad Blocking").Clicked() && m.OnOpenAdBlocking != nil {
				m.OnOpenAdBlocking()
			}
		})
}

// unavailableCard 是“此构建没有 DNS 模式”的状态卡。
//
// 运行时不可用时（提权 helper 没打进包里，或 go run 起的开发构建），
// 必须明说原因与出路。静默不渲染的结果就是用户找不到开关，也不知道
// 为什么 —— 这是真机验收发现的第一个问题。
func (m *DNSWorkbenchModel) unavailableCard(c *ui.Context) {
	theme := c.Theme()
	card(c).Children(func() {
		ui.Text(c, "DNS mode is unavailable in this build").FontSize(fontCardTitle).Bold()
		ui.Text(c, "Turning DNS mode on needs the privileged helper bundled inside the app (Contents/Resources/bin/mhost-dns-proxy). A build started with go run does not have it.").
			FontSize(fontSecondary).TextColor(theme.TextMuted)
		ui.Text(c, "Use the packaged app from a release DMG, or build one with scripts/build-darwin-arm64.sh. Managing DNS profiles works either way.").
			FontSize(fontSecondary).TextColor(theme.TextMuted)
		if m.UnavailableReason != "" {
			ui.Text(c, m.UnavailableReason).FontSize(fontCaption).TextColor(theme.TextMuted)
		}
	})
}

// updateDNSDiagnostics 按编辑器版本刷新行内诊断。
func (m *DNSWorkbenchModel) updateDNSDiagnostics() {
	version := m.Editor.Buffer.Version()
	if version == m.diagnosticVersion {
		return
	}
	m.Editor.SetDiagnostics(version, DNSDiagnostics(m.Editor.Buffer))
	m.diagnosticVersion = version
}

// dnsEmptyView 是没有 DNS Profile 时的空态：给出下一步动作，而不是
// 一句“什么都没有”。
func (m *DNSWorkbenchModel) dnsEmptyView(c *ui.Context) {
	theme := c.Theme()
	ui.Column(c).Fill().Center().Gap(10).Padding(32).Children(func() {
		// 空态是产品第一眼：放应用图标（#93），logo 不进顶栏。
		if logo := appLogo(); logo != nil {
			ui.Image(c, logo).Width(72).Height(72)
		}
		ui.Text(c, "No DNS profiles yet").FontSize(fontPageTitle).Bold()
		ui.Text(c, "A DNS profile maps domains to IP addresses; the local DNS server answers those domains directly.").
			FontSize(fontSecondary).TextColor(theme.TextMuted)
		ui.Text(c, "Example: 1.2.3.4 intranet.example.com   (.example.com matches subdomains, *.example.com matches subdomains only)").
			FontSize(fontCaption).TextColor(theme.TextMuted)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if m.Admin != nil && ui.PrimaryButton(c, "Create the first profile").Disabled(m.busy()).Clicked() {
				m.RequestCreateProfile()
			}
			if m.Admin != nil && m.Picker != nil && ui.Button(c, "Import Folder…").Disabled(m.busy()).Clicked() {
				m.ImportFromDirectory()
			}
		})
	})
}

// profileSidebar 是左侧的 Profile 列表。
func (m *DNSWorkbenchModel) profileSidebar(c *ui.Context) {
	theme := c.Theme()
	profiles := m.filteredProfiles()
	// 方向键只在侧栏有焦点时生效（OnShortcut 绑在焦点子树上）。
	ui.Column(c).Width(230).FillHeight().Padding(10, 12).Gap(6).
		OnShortcut(ui.Modifiers(0), ui.KeyDown, func() {
			m.selectProfileByOffset(1)
		}).OnShortcut(ui.Modifiers(0), ui.KeyUp, func() {
		m.selectProfileByOffset(-1)
	}).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "DNS PROFILES").FontSize(fontCaption).TextColor(theme.TextMuted).Grow(1)
			if m.Admin != nil && ui.Button(c, "＋ New").Disabled(m.busy()).Clicked() {
				m.RequestCreateProfile()
			}
		})
		if m.Admin != nil && m.Picker != nil && ui.Button(c, "Import Folder…").Disabled(m.busy()).Clicked() {
			m.ImportFromDirectory()
		}
		if len(m.Profiles) > 0 {
			ui.TextInput(c, &m.SearchQuery).Placeholder("Search profiles")
		}
		// 列表放进滚动容器（#172）：Profile 增多时不撑破侧栏，顶部操作与底部
		// 说明留在滚动容器之外。
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Gap(4).Children(func() {
				if len(profiles) == 0 && m.SearchQuery != "" {
					ui.Text(c, "No profiles match").FontSize(fontSecondary).TextColor(theme.TextMuted)
				}
				for _, profile := range profiles {
					m.profileListRow(c, profile)
				}
			})
		})
		ui.Text(c, "Profiles are stored in the data directory; the DNS server reads them from there.").
			FontSize(fontCaption).TextColor(theme.TextMuted).MinWidth(0)
	})
}

// profileListRow 渲染一条 Profile。
func (m *DNSWorkbenchModel) profileListRow(c *ui.Context, profile app.DNSProfile) {
	theme := c.Theme()
	selected := profile.ID == m.SelectedID
	tooltip := profile.Name
	if selected {
		tooltip = profile.Name + " · selected"
	}
	item := ui.ButtonBase(c).FillWidth().Padding(8, 10).Radius(theme.Radius).Tooltip(tooltip)
	if selected {
		item.Background(selectedBackground(theme))
	}
	if item.Disabled(m.busy()).Clicked() {
		m.SelectProfile(profile.ID)
	}
	item.Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if profile.Enabled {
				// 与 Hosts 页一致的语言：绿点 = 正在参与应答。
				ui.Icon(c, activeProfileIcon).FontSize(iconMark).TextColor(theme.Success).Label("Its rules are in use")
			}
			name := ui.Text(c, profile.Name).Grow(1).MinWidth(0).SingleLine().Ellipsis("…")
			if selected {
				name.Bold()
			}
			if draft := m.drafts[profile.ID]; draft != nil && draft.content != draft.savedContent {
				ui.Icon(c, unsavedProfileIcon).FontSize(iconMark).TextColor(theme.Warning).Label("Unsaved changes")
			}
		})
		ui.Text(c, fmt.Sprintf("%d rule(s)", profile.RuleCount)).FontSize(fontCaption).TextColor(theme.TextMuted)
	})
}

// profileHeader 是右侧的 Profile 标题行。
//
// 状态用一句话说清：内容存没存、这个 Profile 的规则是不是在用。不用
// badge 堆“enabled / unsaved changes”——用户要自己拼出结论。
func (m *DNSWorkbenchModel) profileHeader(c *ui.Context) {
	theme := c.Theme()
	profile := m.selectedProfile()
	if profile == nil {
		return
	}
	ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, profile.Name).FontSize(fontTitle).Bold().Grow(1).MinWidth(0).SingleLine().Ellipsis("…")
			ui.Text(c, dnsProfileSummary(!m.Modified(), profile.Enabled)).FontSize(fontSecondary).TextColor(theme.TextMuted)
		})
		if m.Admin != nil {
			// DNS 模式支持多个 Profile 并行生效，启停是高频操作：直接外置在
			// 标题行上（#174），措辞沿用用户语言「Use this profile」。
			inUse := profile.Enabled
			if ui.Checkbox(c, &inUse, "Use this profile").
				Tooltip("Its rules are answered while DNS mode is on").
				Disabled(m.busy()).Clicked() {
				m.ToggleProfileEnabled()
			}
			m.profileActionsMenu(c, profile)
		}
	})
}

// profileActionsMenu 是 Profile 的管理操作菜单。
//
// 与 Hosts 页同一套菜单与措辞：两页各写一套，用户要学两遍。
func (m *DNSWorkbenchModel) profileActionsMenu(c *ui.Context, profile *app.DNSProfile) {
	ui.MenuButton(c, "Profile actions", func(menu *ui.Menu) {
		if menu.Item("Rename…").Disabled(m.busy()).Chosen() {
			m.RequestRenameProfile()
		}
		if menu.Item("Duplicate").Disabled(m.busy()).Chosen() {
			m.DuplicateProfile()
		}
		if m.Picker != nil {
			if menu.Item("Export…").Disabled(m.busy()).Chosen() {
				m.ExportProfile()
			}
		}
		menu.Separator()
		if menu.Item("Delete").Danger().Disabled(m.busy()).Chosen() {
			m.RequestDeleteProfile()
		}
	}).Disabled(m.busy())
}

// dnsSaveTooltip 根据当前 Profile 是否参与应答，给出与实际行为一致的 Save 提示（#172）。
func dnsSaveTooltip(enabled bool) string {
	if enabled {
		return "Save the rules and reload them into the local DNS server"
	}
	return "Save the rules to disk (this profile is not in use yet)"
}

// dnsUnsavedHint 说明 DNS 草稿保存后的生效预期（#172）。
func dnsUnsavedHint(enabled bool) string {
	if enabled {
		return "Unsaved changes · save them to put them in effect"
	}
	return "Unsaved changes · save to keep your edits"
}

// toolbar 是 Profile 的操作区。
func (m *DNSWorkbenchModel) toolbar(c *ui.Context) {
	theme := c.Theme()
	profile := m.selectedProfile()
	enabled := profile != nil && profile.Enabled
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		if ui.Button(c, "Save").Tooltip(dnsSaveTooltip(enabled)).Disabled(m.busy() || !m.Modified()).Clicked() {
			m.Save()
		}
		if m.busy() {
			ui.Text(c, m.BusyLabel).FontSize(fontCaption).TextColor(theme.TextMuted)
		} else if !m.Modified() {
			ui.Text(c, "Everything is saved").FontSize(fontCaption).TextColor(theme.TextMuted)
		} else {
			ui.Text(c, dnsUnsavedHint(enabled)).FontSize(fontCaption).TextColor(theme.TextMuted)
		}
	})
}

// importResultsPanel 展示上一批导入的逐项结果。
func (m *DNSWorkbenchModel) importResultsPanel(c *ui.Context) {
	if len(m.ImportResults) == 0 {
		return
	}
	theme := c.Theme()
	ui.Column(c).Gap(4).Padding(8).BorderWidth(1).BorderColor(theme.Border).Children(func() {
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Text(c, fmt.Sprintf("Import results (%d)", len(m.ImportResults))).FontSize(fontSecondary).Bold().Grow(1)
			if ui.Button(c, "Dismiss").Clicked() {
				m.ImportResults = nil
			}
		})
		ui.Scroll(c).MaxHeight(160).FillWidth().Children(func() {
			for _, result := range m.ImportResults {
				ui.Text(c, dnsImportResultText(result)).FontSize(fontSecondary).TextColor(theme.TextMuted)
			}
		})
	})
}

// dnsImportResultText 把单条导入结果渲染成一行可读的说明。
func dnsImportResultText(result app.ProfileImportResult) string {
	name := filepath.Base(result.Path)
	switch result.Status {
	case app.ProfileImportImported:
		if result.Renamed {
			return fmt.Sprintf("✓ %s → %s (renamed to avoid a name conflict)", name, result.Name)
		}
		return fmt.Sprintf("✓ %s → %s", name, result.Name)
	case app.ProfileImportSkipped:
		return fmt.Sprintf("%s · skipped · %s", name, result.Reason)
	default:
		return fmt.Sprintf("%s · failed · %s", name, result.Reason)
	}
}

// createProfileDialog 是新建 Profile 的对话框。
func (m *DNSWorkbenchModel) createProfileDialog(c *ui.Context) {
	if !m.PendingCreate {
		return
	}
	open := true
	ui.Modal(c, &open, func() {
		theme := c.Theme()
		ui.Column(c).Width(360).Gap(12).Padding(16).Children(func() {
			ui.Text(c, "New DNS Profile").FontSize(fontTitle).Bold()
			ui.Text(c, "The profile starts from a template; edit the rules on the right.").FontSize(fontSecondary).TextColor(theme.TextMuted)
			name := ui.TextInput(c, &m.createName).AutoFocus().Placeholder("Profile name")
			if name.Changed() || name.Submitted() {
				m.createNameTouched = true
			}
			empty := strings.TrimSpace(m.createName) == ""
			if m.createNameTouched && empty {
				name.Error("Name is required")
				ui.Text(c, "Name is required").FontSize(fontCaption).TextColor(theme.Danger)
			}
			if name.Submitted() && !empty {
				m.ConfirmCreateProfile()
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "Cancel").Clicked() {
					m.CancelCreateProfile()
				}
				if ui.PrimaryButton(c, "Create").Disabled(empty).Clicked() {
					m.ConfirmCreateProfile()
				}
			})
		})
	})
	if !open {
		m.CancelCreateProfile()
	}
}

// renameProfileDialog 是重命名 Profile 的对话框。
func (m *DNSWorkbenchModel) renameProfileDialog(c *ui.Context) {
	if m.PendingRename == "" {
		return
	}
	open := true
	ui.Modal(c, &open, func() {
		ui.Column(c).Width(360).Gap(12).Padding(16).Children(func() {
			ui.Text(c, "Rename Profile").FontSize(fontTitle).Bold()
			name := ui.TextInput(c, &m.renameName).AutoFocus()
			if name.Changed() || name.Submitted() {
				m.renameNameTouched = true
			}
			empty := strings.TrimSpace(m.renameName) == ""
			if m.renameNameTouched && empty {
				name.Error("Name is required")
				ui.Text(c, "Name is required").FontSize(fontCaption).TextColor(c.Theme().Danger)
			}
			if name.Submitted() && !empty {
				m.ConfirmRenameProfile()
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "Cancel").Clicked() {
					m.CancelRenameProfile()
				}
				if ui.PrimaryButton(c, "Rename").Disabled(empty).Clicked() {
					m.ConfirmRenameProfile()
				}
			})
		})
	})
	if !open {
		m.CancelRenameProfile()
	}
}

// deleteProfileDialog 是删除 Profile 的确认框。
func (m *DNSWorkbenchModel) deleteProfileDialog(c *ui.Context) {
	if m.PendingDelete == "" {
		return
	}
	open := true
	target := m.PendingDelete
	switch ui.AlertDialog(c, &open, "Delete profile", fmt.Sprintf("Delete %q? The rules are removed from the data directory.", m.profileName(target)), "Delete", "Cancel") {
	case 0:
		m.ConfirmDeleteProfile()
	case 1:
		m.CancelDeleteProfile()
	default:
		if !open {
			m.CancelDeleteProfile()
		}
	}
}

// editorSurface 渲染 DNS 规则编辑器与底部状态栏（#173）。
func (m *DNSWorkbenchModel) editorSurface(c *ui.Context) {
	theme := c.Theme()
	editor.View(c, m.Editor).Grow(1).FillWidth()
	position := m.Editor.CursorPos()
	ui.Row(c).Gap(16).Padding(6, 0).BorderWidth(1, 0, 0, 0).BorderColor(theme.Border).Children(func() {
		ui.Text(c, fmt.Sprintf("Ln %d, Col %d", position.Line+1, position.Col+1)).FontSize(fontSecondary).TextColor(theme.TextMuted)
		ui.Text(c, fmt.Sprintf("%d lines", m.Editor.Buffer.LineCount())).FontSize(fontSecondary).TextColor(theme.TextMuted)
		ui.Text(c, fmt.Sprintf("%d diagnostics", len(m.Editor.Diagnostics()))).FontSize(fontSecondary).TextColor(theme.TextMuted)
		ui.Text(c, "Cmd-F find · Cmd-S save").FontSize(fontSecondary).TextColor(theme.TextMuted)
	})
}

// problemsPanel 渲染 DNS 规则的行内诊断列表，点击可直接跳转到对应行（#173）。
func (m *DNSWorkbenchModel) problemsPanel(c *ui.Context) {
	diagnostics := m.Editor.Diagnostics()
	ui.Column(c).Fill().Gap(4).Padding(8).BorderWidth(1, 0, 0, 0).BorderColor(c.Theme().Border).Children(func() {
		ui.Text(c, fmt.Sprintf("Problems (%d)", len(diagnostics))).FontSize(fontSecondary).Bold()
		ui.Scroll(c).Fill().Children(func() {
			ui.Column(c).FillWidth().Gap(4).Children(func() {
				for _, diagnostic := range diagnostics {
					pos := m.Editor.Buffer.Pos(diagnostic.Start)
					label := fmt.Sprintf("Line %d: %s", pos.Line+1, diagnostic.Message)
					if ui.Button(c, label).Clicked() {
						m.Editor.GoTo(editor.Pos{Line: pos.Line})
					}
				}
			})
		})
	})
}

// selectProfileByOffset 按偏移切换选中的 Profile（方向键导航，#95/#173）。
//
// 只在当前过滤后的列表里移动：到头就停住，不循环 —— 循环会让用户以为列表
// 到底了。
func (m *DNSWorkbenchModel) selectProfileByOffset(offset int) {
	if m.busy() {
		return
	}
	profiles := m.filteredProfiles()
	if len(profiles) == 0 {
		return
	}
	index := -1
	for i, profile := range profiles {
		if profile.ID == m.SelectedID {
			index = i
			break
		}
	}
	if index < 0 {
		m.SelectProfile(profiles[0].ID)
		return
	}
	next := index + offset
	if next < 0 {
		next = 0
	}
	if next >= len(profiles) {
		next = len(profiles) - 1
	}
	m.SelectProfile(profiles[next].ID)
}

// RequestQuit 报告可以安全退出。
func (m *DNSWorkbenchModel) RequestQuit() bool { return true }

// CancelQuit 取消退出请求。
func (m *DNSWorkbenchModel) CancelQuit() {}
