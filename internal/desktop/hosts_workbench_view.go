package desktop

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/appname"
	"github.com/igevin/mHost-go/internal/elevate"
)

// activeProfileIcon 是侧栏里「这个 Profile 正在系统上生效」的状态点（#44）。
//
// 侧栏只承担列表概览：状态点说明概览，具体说明在右侧的标题行。
var activeProfileIcon = ui.MustParseSVG([]byte(
	`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><circle cx="8" cy="8" r="6"/></svg>`))

// unsavedProfileIcon 是侧栏里「这个 Profile 有未保存修改」的标记。
//
// 用菱形而不是圆点：圆点已经被「正在生效」占用了，同一个形状配不同
// 颜色，用户要靠记忆区分。形状不同就不用记。
var unsavedProfileIcon = ui.MustParseSVG([]byte(
	`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><path d="M8 2.5l5.5 5.5L8 13.5 2.5 8z"/></svg>`))

func (m *HostsWorkbenchModel) View(c *ui.Context) {
	theme := c.Theme()
	m.Editor.RenderFindBar = func(c *ui.Context, bar ui.Element, find *editor.FindBar) {
		m.findBar = find
		editor.DefaultFindBar(c, bar, find)
	}
	m.SyncFromEditor()
	m.updateHostsDiagnostics()
	// 快捷键（#95）：
	//   Cmd+S 保存、Cmd+Return 应用 —— 编辑器自己用的是 Cmd+F 查找、
	//   Cmd+Z 撤销等，不冲突；对话框与输入框有各自的焦点作用域。
	ui.Column(c).Fill().OnShortcut(ui.Cmd, ui.KeyN, func() {
		m.RequestCreateProfile()
	}).OnShortcut(ui.Cmd, ui.KeyS, func() {
		m.Save()
	}).OnShortcut(ui.Cmd, ui.KeyEnter, func() {
		m.StartApply()
	}).Children(func() {
		if !m.Chromeless {
			m.chromeHeader(c, theme)
		}

		// 通知由壳层统一展示时，页面自己不再画横幅：壳层一条、页面
		// 一条，堆在一起用户不知道该先看哪条。
		if !m.HostedByShell {
			if m.Problem != nil {
				problem := *m.Problem // 动作回调可能清空 Problem；当前帧使用快照渲染。
				ui.Column(c).Gap(4).Padding(10, 20).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
					ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
						ui.Text(c, hostsErrorLabel(problem)+problem.Message).Bold().Grow(1).MinWidth(0)
						if problem.Retryable && m.canRetryProblem() && ui.Button(c, "Retry").Disabled(m.busy()).Clicked() {
							m.RetryProblem()
						}
						if problem.Detail != "" && ui.Button(c, "Copy Details").Clicked() {
							mygo.Clipboard.WriteText(problem.Detail)
						}
						if ui.Button(c, "Dismiss").Clicked() {
							m.DismissProblem()
						}
					})
					if problem.Detail != "" {
						ui.Collapsible(c, "Technical details", &m.ProblemDetailsOpen, func() {
							ui.Text(c, problem.Detail).FontSize(fontCaption).TextColor(theme.TextMuted)
						})
					}
				})
			}
			if m.Info != "" {
				ui.Row(c).Gap(10).Padding(8, 20).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
					ui.Text(c, m.Info).FontSize(fontSecondary)
					if ui.Button(c, "Dismiss").Clicked() {
						m.Info = ""
					}
				})
			}
		}
		// 导入结果面板放在横幅下面、与 Profile 是否被选中无关：全部导入
		// 失败时往往一个 Profile 都没有，逐项原因恰恰是这时唯一的反馈。
		if !m.HostedByShell {
			m.importResultsPanel(c)
		}

		if len(m.Profiles) == 0 {
			m.hostsEmptyView(c)
			return
		}

		// 侧栏可以拖宽（#95）：Split 的分隔条能拖，聚焦后也能用方向键。
		ui.Split(c, &m.SidebarWidth, func() {
			m.profileSidebar(c)
		}, func() {
			ui.Column(c).Grow(1).FillHeight().Padding(12, 16).Gap(10).Children(func() {
				if m.SelectedID == "" {
					ui.Text(c, "Choose a profile on the left.").TextColor(theme.TextMuted)
				} else {
					m.profileHeader(c)
					m.toolbar(c)
					// 编辑器外面这层结构必须恒定：mygo 的元素身份由「父 id +
					// 子序号」决定，诊断数在 0 与 N 之间切换如果换一种树形
					// （没有问题时裸挂编辑器、有问题时多包一层 Split），
					// 编辑器的 id 会变、state 被 prune、键盘焦点被清空 ——
					// 打字时出现或消失一条报错就会打断输入。
					// 所以始终走同一个 SplitVerticalPercent，只让下面那格的占比
					// 与内容随诊断数变化：有问题时 problems 面板在自己的格子里
					// 滚动、不会随诊断条数撑高，分隔条可拖且拖动结果跨帧保留；
					// 没问题时那格收到底（占比 100），把空间留给编辑器。
					// 占比必须传常驻字段的指针：SplitVerticalPercent 把拖动结果
					// 写回它，每帧现造的局部变量会把用户拖出来的位置吃掉。
					editorShare := &m.ProblemsSplit
					if len(m.Editor.Diagnostics()) == 0 {
						m.problemsCollapsedSplit = 100
						editorShare = &m.problemsCollapsedSplit
					}
					ui.SplitVerticalPercent(c, editorShare, func() {
						m.editorOrPreview(c)
					}, func() {
						if len(m.Editor.Diagnostics()) > 0 {
							m.problemsPanel(c)
						}
					}).Grow(1).FillWidth()
					m.receiptArea(c)
				}
			})
		}).Grow(1).FillWidth()
	})
	m.createProfileDialog(c)
	m.renameProfileDialog(c)
	m.importPreviewDialog(c)
	m.quickApplyDialog(c)
	m.pendingQuitDialog(c)
	m.pendingDeleteDialog(c)
}

// quickApplyDialog 是“纯新增”的确认框。
//
// 只在纯新增时出现：有删除、有修改、有冲突或者换 Profile 时仍然走
// 预览界面，让用户看清改动。确认框里的这次确认就是唯一一次打断。
func (m *HostsWorkbenchModel) quickApplyDialog(c *ui.Context) {
	if m.pendingQuickApply == nil {
		return
	}
	open := true
	message := m.pendingQuickApplySummary
	if message == "" {
		message = "Apply these changes to the system hosts file?"
	}
	switch ui.AlertDialog(c, &open, "Apply changes", message, "Apply", "Cancel") {
	case 0:
		m.ConfirmQuickApply()
	case 1:
		m.CancelQuickApply()
	default:
		if !open {
			m.CancelQuickApply()
		}
	}
}

// importPreviewDialog 是 #36 的导入确认框：先摆出实际会被导入的文件
// 清单、数量、目标目录和同名处理策略，用户确认后才真的导入。
func (m *HostsWorkbenchModel) importPreviewDialog(c *ui.Context) {
	if len(m.PendingImportFiles) == 0 {
		return
	}
	open := true
	ui.Modal(c, &open, func() {
		theme := c.Theme()
		ui.Column(c).Width(420).Gap(12).Padding(16).Children(func() {
			ui.Text(c, "Import Profiles").FontSize(fontTitle).Bold()
			ui.Text(c, fmt.Sprintf("%d .hosts file(s) will be imported from this folder:", len(m.PendingImportFiles))).FontSize(fontSecondary).TextColor(theme.TextMuted)
			ui.Text(c, m.PendingImportDir).FontSize(fontCaption).TextColor(theme.TextMuted)
			ui.Scroll(c).MaxHeight(200).FillWidth().Children(func() {
				for _, path := range m.PendingImportFiles {
					ui.Text(c, filepath.Base(path)).FontSize(fontSecondary)
				}
			})
			ui.Text(c, "Existing profiles are never overwritten: a file whose name matches one is imported with a suffix like \"(imported)\".").FontSize(fontCaption).TextColor(theme.TextMuted)
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "Cancel").Clicked() {
					m.CancelImport()
				}
				if ui.PrimaryButton(c, fmt.Sprintf("Import %d file(s)", len(m.PendingImportFiles))).Clicked() {
					m.ConfirmImport()
				}
			})
		})
	})
	if !open {
		m.CancelImport()
	}
}

// importResultsPanel 展示上一批导入的逐项结果：成功、跳过与失败原因，
// 而不是只给一个总数或最后一条错误（#36）。
func (m *HostsWorkbenchModel) importResultsPanel(c *ui.Context) {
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
				ui.Text(c, importResultText(result)).FontSize(fontSecondary).TextColor(theme.TextMuted)
			}
		})
	})
}

// importResultText 把单条导入结果渲染成一行可读的说明。
func importResultText(result app.ProfileImportResult) string {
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

func (m *HostsWorkbenchModel) createProfileDialog(c *ui.Context) {
	if !m.PendingCreate {
		return
	}
	open := true
	ui.Modal(c, &open, func() {
		ui.Column(c).Width(360).Gap(12).Padding(16).Children(func() {
			ui.Text(c, "New Profile").FontSize(fontTitle).Bold()
			ui.Text(c, "Choose a name for this hosts profile.").FontSize(fontSecondary).TextColor(c.Theme().TextMuted)
			name := ui.TextInput(c, &m.createName).AutoFocus().Placeholder("Profile name")
			if name.Changed() || name.Submitted() {
				m.createNameTouched = true
			}
			empty := strings.TrimSpace(m.createName) == ""
			if m.createNameTouched && empty {
				name.Error("Name is required")
				ui.Text(c, "Name is required").FontSize(fontCaption).TextColor(c.Theme().Danger)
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

func (m *HostsWorkbenchModel) renameProfileDialog(c *ui.Context) {
	if m.PendingRename == "" {
		return
	}
	open := true
	ui.Modal(c, &open, func() {
		ui.Column(c).Width(360).Gap(12).Padding(16).Children(func() {
			ui.Text(c, "Rename Profile").FontSize(fontTitle).Bold()
			ui.Text(c, "Rules and system hosts content stay unchanged.").FontSize(fontSecondary).TextColor(c.Theme().TextMuted)
			name := ui.TextInput(c, &m.renameName).AutoFocus().Placeholder("Profile name")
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

func (m *HostsWorkbenchModel) pendingQuitDialog(c *ui.Context) {
	if !m.PendingQuit || m.busy() {
		return
	}
	open := true
	message := fmt.Sprintf("You have %d unsaved profile(s). Save them before quitting?", m.unsavedDraftCount())
	switch ui.AlertDialog(c, &open, "Unsaved changes", message, "Cancel", "Save All", "Quit Without Saving") {
	case 1:
		m.SaveAllAndQuit()
	case 2:
		m.QuitWithoutSaving()
	default:
		if !open {
			m.CancelQuit()
		}
	}
}

func (m *HostsWorkbenchModel) pendingDeleteDialog(c *ui.Context) {
	if m.PendingDelete == "" {
		return
	}
	open := true
	name := m.PendingDelete
	if profile := m.profileByID(m.PendingDelete); profile != nil {
		name = profile.Name
	}
	message := fmt.Sprintf("Delete profile %q? This cannot be undone.", name)
	switch ui.AlertDialog(c, &open, "Delete profile", message, "Delete", "Cancel") {
	case 0:
		m.ConfirmDelete()
	case 1:
		m.CancelDelete()
	default:
		if !open {
			m.CancelDelete()
		}
	}
}

func (m *HostsWorkbenchModel) chromeHeader(c *ui.Context, theme *ui.Theme) {
	ui.Row(c).Gap(12).Padding(16, 20).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
		ui.Column(c).Grow(1).Gap(3).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, appname.Name).FontSize(fontPageTitle).Bold()
				ui.Badge(c, "Phase 2 · Hosts Rewrite Workbench")
				if m.DemoMode {
					ui.Badge(c, "Demo service · no /etc/hosts writes")
				}
			})
			ui.Text(c, "Edit hosts profiles and apply them to the system hosts file").FontSize(fontSecondary).TextColor(theme.TextMuted)
		})
		if ui.Button(c, "Reload Profiles").Disabled(m.busy()).Clicked() {
			m.Load()
		}
	})
}

func (m *HostsWorkbenchModel) hostsEmptyView(c *ui.Context) {
	theme := c.Theme()
	ui.Column(c).Grow(1).Center().Gap(12).Padding(32).Children(func() {
		if m.QuitRequested {
			ui.Text(c, "Quit is waiting for the current operation to reach a safe boundary.").Bold()
			if ui.Button(c, "Cancel Quit").Clicked() {
				m.CancelQuit()
			}
		}
		if m.Phase == HostsPhaseLoading {
			ui.Spinner(c)
			ui.Text(c, "Loading profiles…").FontSize(fontTitle).Bold()
		} else if m.DemoMode {
			ui.Text(c, "Hosts rewrite workbench").FontSize(fontPageTitle).Bold()
			ui.Text(c, "No profile is loaded until you start the demo.").TextColor(theme.TextMuted)
			ui.Text(c, "Nothing touches /etc/hosts; the changes are simulated in memory.").FontSize(fontSecondary).TextColor(theme.TextMuted)
			if ui.PrimaryButton(c, "Load Demo Profiles").Disabled(m.busy()).Clicked() {
				m.Load()
			}
		} else {
			// 空态是产品第一眼：放应用图标（#93），logo 不进顶栏。
			if logo := appLogo(); logo != nil {
				ui.Image(c, logo).Width(72).Height(72)
			}
			ui.Text(c, "No profiles").FontSize(fontPageTitle).Bold()
			// 空态没有侧栏，导入入口必须在这里也露出来——否则全新
			// 安装时唯一的批量入口够不着（#36）。
			ui.Text(c, "Create a profile, or import .hosts files from a folder.").FontSize(fontSecondary).TextColor(theme.TextMuted)
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if m.Admin != nil && ui.PrimaryButton(c, "＋ New Profile").Disabled(m.busy()).Clicked() {
					m.RequestCreateProfile()
				}
				if m.Admin != nil && m.Picker != nil && ui.Button(c, "Import Folder…").Disabled(m.busy()).Clicked() {
					m.ImportFromDirectory()
				}
			})
		}
	})
}

func (m *HostsWorkbenchModel) profileSidebar(c *ui.Context) {
	theme := c.Theme()
	profiles := m.filteredProfiles()
	// 方向键只在侧栏有焦点时生效（OnShortcut 绑在焦点子树上）：编辑器
	// 里的上下键还得用来移动光标。外层 ui.Split 已有分隔条，这里不再画底边。
	ui.Column(c).Width(230).FillHeight().Padding(10, 12).Gap(6).
		OnShortcut(ui.Modifiers(0), ui.KeyDown, func() {
			m.selectProfileByOffset(1)
		}).OnShortcut(ui.Modifiers(0), ui.KeyUp, func() {
		m.selectProfileByOffset(-1)
	}).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "PROFILES").FontSize(fontCaption).TextColor(theme.TextMuted).Grow(1)
			if m.Admin != nil && ui.Button(c, "＋ New").Disabled(m.busy()).Clicked() {
				m.RequestCreateProfile()
			}
		})
		// 文案点明目录粒度：导入的是"整个文件夹里的 .hosts 文件"，
		// 选完会先列出清单再确认（#36）。
		if m.Admin != nil && m.Picker != nil && ui.Button(c, "Import Folder…").Disabled(m.busy()).Clicked() {
			m.ImportFromDirectory()
		}
		if len(m.Profiles) > 0 {
			ui.TextInput(c, &m.SearchQuery).Placeholder("Search profiles")
		}
		// 列表放进滚动容器（#172）：Profile 数量增多时不撑破侧栏，顶部操作与
		// 底部状态行留在滚动容器外面。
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
		ui.Text(c, m.activeStatusText()).FontSize(fontCaption).TextColor(theme.TextMuted).MinWidth(0).SingleLine().Ellipsis("…")
	})
}

func (m *HostsWorkbenchModel) profileListRow(c *ui.Context, profile app.HostsProfile) {
	theme := c.Theme()
	selected := profile.ID == m.SelectedID
	active := profile.ID != "" && profile.ID == m.Applied.ProfileID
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
			if active {
				// 侧栏只做概览：一个点说明这个 Profile 正在系统上生效，
				// 选中态背景说明的是“正在编辑”，不是“已应用到系统”。
				ui.Icon(c, activeProfileIcon).FontSize(iconMark).TextColor(theme.Success).Label("In use on this system")
			}
			name := ui.Text(c, profile.Name).Grow(1).MinWidth(0).SingleLine().Ellipsis("…")
			if selected {
				// 选中不能只靠背景色（#95）：加粗是一个不靠颜色的线索，
				// 提示文字里也说明当前选中的是哪一个。
				name.Bold()
			}
			// 未保存修改用标记而不是 badge：标题行已经用一句话说了状态，
			// 侧栏再挂一个 badge 就是同一件事说两遍。
			if draft := m.drafts[profile.ID]; draft != nil && draft.content != draft.savedContent {
				ui.Icon(c, unsavedProfileIcon).FontSize(iconMark).TextColor(theme.Warning).Label("Unsaved changes")
			}
		})
	})
}

// activeStatusText 是侧栏底部的一句话概览：现在系统上生效的是哪个
// Profile。
func (m *HostsWorkbenchModel) activeStatusText() string {
	if m.Applied.ProfileID == "" {
		return "No profile is in use"
	}
	return "In use: " + m.Applied.ProfileName
}

func (m *HostsWorkbenchModel) profileHeader(c *ui.Context) {
	theme := c.Theme()
	profile := m.selectedProfile()
	applied := m.SelectedID != "" && m.Applied.ProfileID == m.SelectedID
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if profile != nil {
					ui.Text(c, profile.Name).FontSize(fontPageTitle).Bold().Grow(1).MinWidth(0).SingleLine().Ellipsis("…")
				}
			})
			// 状态用一句话说清：内容存没存、现在生效的是哪一版。
			// 以前这里挂的是 Saved / Unsaved / Active 一串 badge，同一件
			// 事说好几遍，用户要自己拼出结论。
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, hostsProfileSummary(!m.Modified(), applied)).FontSize(fontSecondary).TextColor(theme.TextMuted)
				if profile != nil {
					ui.Text(c, fmt.Sprintf("%d rules", profile.RuleCount)).FontSize(fontSecondary).TextColor(theme.TextMuted).SingleLine()
				}
				if profile != nil && profile.Protected {
					ui.Badge(c, "Read only")
				}
			})
			// 系统 hosts 被外部改动过：按需出现的一句话提示，不常驻。
			if notice := hostsDriftNotice(m.Applied.Drifted); notice != "" {
				ui.Text(c, notice).FontSize(fontSecondary).TextColor(theme.Warning)
			}
		})
		if m.Admin != nil && profile != nil {
			m.profileActionsMenu(c, profile)
		}
	})
}

func (m *HostsWorkbenchModel) profileActionsMenu(c *ui.Context, profile *app.HostsProfile) {
	ui.MenuButton(c, "Profile actions", func(menu *ui.Menu) {
		if menu.Item("Rename…").Disabled(m.busy() || profile.Protected).Chosen() {
			m.RequestRenameProfile()
		}
		if menu.Item("Duplicate").Disabled(m.busy()).Chosen() {
			m.DuplicateSelected()
		}
		// 这里没有单独的启用/停用开关：停用的 Profile 也能直接 Apply，
		// Apply 会先把它启用。摆一个存储态开关在界面上，用户反而要
		// 先想清楚“启用”和“生效”是不是一回事。
		for _, entry := range m.ExportMenuEntries() {
			exportItem := menu.Item(entry.Title).Disabled(m.busy() || m.Picker == nil)
			exportItem.Subtitle(entry.Subtitle)
			if exportItem.Chosen() {
				entry.Action()
			}
		}
		menu.Separator()
		if menu.Item("Delete").Danger().Disabled(m.busy() || profile.Protected).Chosen() {
			m.RequestDelete(profile.ID)
		}
	}).Disabled(m.busy())
}

func (m *HostsWorkbenchModel) toolbar(c *ui.Context) {
	theme := c.Theme()
	ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
		// Save 与 Apply 的区别要说清楚：Save 只存盘，Apply 还要写系统。
		if ui.Button(c, "Save").Tooltip("Save the profile without touching the system hosts file").Disabled(m.busy() || !m.Modified()).Clicked() {
			m.Save()
		}
		if m.busy() {
			ui.Text(c, m.busyStatusText()).FontSize(fontCaption).TextColor(theme.TextMuted)
		} else if !m.Modified() {
			ui.Text(c, "Everything is saved").FontSize(fontCaption).TextColor(theme.TextMuted)
		} else {
			ui.Text(c, "Unsaved changes · Apply saves them first").FontSize(fontCaption).TextColor(theme.TextMuted)
		}
		ui.Spacer(c)
		if m.Staged == nil {
			if ui.PrimaryButton(c, "Apply…").Tooltip("Save the profile and write it to the system hosts file").Disabled(m.busy() || m.SelectedID == "").Clicked() {
				m.StartApply()
			}
		} else {
			// 预览态的 Cancel/Apply/Update 统一放在预览面板，工具栏只保留
			// 状态说明，避免同一动作两套文案并行出现。
			if reason := m.ApplyBlockedReason(); reason != "" {
				ui.Text(c, reason).FontSize(fontCaption).TextColor(theme.TextMuted)
			} else {
				ui.Text(c, "Review the changes below, then apply").FontSize(fontCaption).TextColor(theme.TextMuted)
			}
		}
	})
}

func (m *HostsWorkbenchModel) busyStatusText() string {
	if m.BusyLabel != "" {
		return m.BusyLabel
	}
	switch m.Phase {
	case HostsPhaseLoading:
		return "Loading…"
	case HostsPhasePreviewing:
		return "Preparing preview…"
	case HostsPhaseApplying:
		return "Working…"
	default:
		return "Working…"
	}
}

func (m *HostsWorkbenchModel) editorOrPreview(c *ui.Context) {
	if m.Staged == nil {
		m.editorSurface(c)
		return
	}
	// 预览与编辑同屏：发现问题可直接在左侧修复，再统一更新预览。
	ui.SplitPercent(c, &m.PreviewSplit, func() {
		m.editorSurface(c)
	}, func() {
		m.stagedPreview(c)
	}).Grow(1).FillWidth()
}

func (m *HostsWorkbenchModel) editorSurface(c *ui.Context) {
	theme := c.Theme()
	editor.View(c, m.Editor).Grow(1).FillWidth()
	position := m.Editor.CursorPos()
	ui.Row(c).Gap(16).Padding(6, 0).BorderWidth(1, 0, 0, 0).BorderColor(theme.Border).Children(func() {
		ui.Text(c, fmt.Sprintf("Ln %d, Col %d", position.Line+1, position.Col+1)).FontSize(fontSecondary).TextColor(theme.TextMuted)
		ui.Text(c, fmt.Sprintf("%d lines", m.Editor.Buffer.LineCount())).FontSize(fontSecondary).TextColor(theme.TextMuted)
		ui.Text(c, fmt.Sprintf("%d diagnostics", len(m.Editor.Diagnostics()))).FontSize(fontSecondary).TextColor(theme.TextMuted)
		ui.Text(c, "Cmd-F find · your edits update the preview").FontSize(fontSecondary).TextColor(theme.TextMuted)
	})
}

func (m *HostsWorkbenchModel) stagedPreview(c *ui.Context) {
	theme := c.Theme()
	plan := m.Staged
	ui.Column(c).Grow(1).FillWidth().Gap(8).Padding(10).BorderWidth(1).BorderColor(theme.Border).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "Apply preview").FontSize(fontCardTitle).Bold().Grow(1)
			if m.PlanStale || m.PreviewNeedsUpdate {
				ui.Badge(c, "Update needed")
			}
		})
		ui.Text(c, m.previewTargetText()).FontSize(fontSecondary).TextColor(theme.TextMuted)
		ui.Text(c, fmt.Sprintf("From %d lines to %d lines · a backup is created before writing.", lineCount(plan.CurrentBlock), lineCount(plan.MergedBlock))).FontSize(fontSecondary).TextColor(theme.TextMuted)
		if m.PlanStale || m.PreviewNeedsUpdate {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "The preview no longer matches your edits or the choices below.").FontSize(fontSecondary).TextColor(theme.TextMuted).Grow(1)
				if ui.Button(c, "Update Preview").Disabled(m.busy()).Clicked() {
					m.UpdatePreview()
				}
			})
		}
		if len(plan.Blockers) != 0 {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, fmt.Sprintf("%d parse error(s) must be fixed before applying.", len(plan.Blockers))).FontSize(fontSecondary).TextColor(theme.TextMuted).Grow(1)
				if ui.Button(c, "Go to Problem").Clicked() {
					m.GoToFirstProblem()
				}
			})
			for _, blocker := range plan.Blockers {
				ui.Text(c, blocker.Message).FontSize(fontSecondary).TextColor(theme.TextMuted)
			}
		}
		if len(plan.Conflicts) != 0 {
			ui.Text(c, "Choose one IP to keep for each domain, then update the preview.").FontSize(fontSecondary).TextColor(theme.TextMuted)
			m.conflictBulkRow(c, plan.Conflicts)
			for _, conflict := range plan.Conflicts {
				m.conflictRow(c, conflict)
			}
		}
		diff := editor.DiffState{
			Old:          editor.NewBuffer(plan.CurrentBlock),
			New:          editor.NewBuffer(plan.MergedBlock),
			ContextLines: 3,
		}
		editor.DiffView(c, &diff).Grow(1).FillWidth()
		if reason := m.ApplyBlockedReason(); reason != "" && !m.PlanStale && !m.PreviewNeedsUpdate {
			ui.Text(c, reason).FontSize(fontCaption).TextColor(theme.TextMuted)
		}
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "Back to Editing keeps the current system block unchanged.").FontSize(fontCaption).TextColor(theme.TextMuted).Grow(1)
			if ui.Button(c, "Back to Editing").Disabled(m.busy()).Clicked() {
				m.CancelStaged()
			}
			if ui.PrimaryButton(c, "Apply Changes").Disabled(m.ApplyBlockedReason() != "").Clicked() {
				m.Apply()
			}
		})
	})
}

func (m *HostsWorkbenchModel) previewTargetText() string {
	if m.DemoMode {
		return "Preview target: simulated /etc/hosts"
	}
	return "System target: /etc/hosts"
}

func (m *HostsWorkbenchModel) conflictRow(c *ui.Context, conflict app.Conflict) {
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, fmt.Sprintf("%s · lines %v", conflict.Domain, conflict.Lines)).FontSize(fontSecondary).Grow(1).MinWidth(0).SingleLine()
		for _, ip := range conflict.IPs {
			label := "Keep " + ip
			if m.Resolutions[conflict.Domain] == ip {
				label = "✓ " + label
			}
			if ui.Button(c, label).Disabled(m.busy()).Clicked() {
				m.ChooseResolution(conflict.Domain, ip)
			}
		}
	})
}

// conflictBulkRow 是冲突的批量选择：一次把所有冲突都按同一个 IP 定下来。
//
// 冲突往往来自同一个源（比如 Profile 里写的是 10.0.0.1、系统里是
// 192.168.1.1），逐个挑很折磨人。批量选择用的还是同一份 resolutions
// 契约：批量只是替用户把同一个决定填到所有相关冲突上。
func (m *HostsWorkbenchModel) conflictBulkRow(c *ui.Context, conflicts []app.Conflict) {
	ips := conflictIPs(conflicts)
	if len(ips) < 2 {
		return
	}
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "Keep the same IP everywhere:").FontSize(fontCaption).TextColor(c.Theme().TextMuted)
		for _, ip := range ips {
			if ui.Button(c, ip).Disabled(m.busy()).Clicked() {
				m.ChooseResolutionForAll(ip)
			}
		}
	})
}

// conflictIPs 收集所有冲突里出现过的 IP（去重，保持出现顺序）。
func conflictIPs(conflicts []app.Conflict) []string {
	var ips []string
	seen := map[string]bool{}
	for _, conflict := range conflicts {
		for _, ip := range conflict.IPs {
			if seen[ip] {
				continue
			}
			seen[ip] = true
			ips = append(ips, ip)
		}
	}
	return ips
}

func (m *HostsWorkbenchModel) problemsPanel(c *ui.Context) {
	diagnostics := m.Editor.Diagnostics()
	ui.Column(c).Fill().Gap(4).Padding(8).BorderWidth(1, 0, 0, 0).BorderColor(c.Theme().Border).Children(func() {
		ui.Text(c, fmt.Sprintf("Problems (%d)", len(diagnostics))).FontSize(fontSecondary).Bold()
		ui.Scroll(c).Fill().Children(func() {
			for _, diagnostic := range diagnostics {
				pos := m.Editor.Buffer.Pos(diagnostic.Start)
				label := fmt.Sprintf("Line %d: %s", pos.Line+1, diagnostic.Message)
				if ui.Button(c, label).Clicked() {
					m.Editor.GoTo(editor.Pos{Line: pos.Line})
				}
			}
		})
	})
}

func (m *HostsWorkbenchModel) receiptArea(c *ui.Context) {
	receipt := m.Receipt
	if receipt == nil {
		return
	}
	theme := c.Theme()
	// 回执是“刚才那次写入的结果”，用卡片与编辑器分区：它是结果反馈，
	// 不是编辑区的一部分。
	card(c).Children(func() {
		ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
			statusDot(c, receiptColor(receipt, theme), iconMark)
			ui.Text(c, applyReceiptSummary(*receipt)).Bold().Grow(1)
			if receipt.RollbackRef != nil && ui.Button(c, "Undo This Apply").Disabled(m.busy()).Clicked() {
				m.Rollback(receipt.RollbackRef.ID)
			}
			if ui.Button(c, "Dismiss").Clicked() {
				m.DismissReceipt()
			}
		})
		ui.Collapsible(c, "Details", &m.ReceiptDetailsOpen, func() {
			for _, result := range receipt.Results {
				ui.Text(c, receiptResultText(result)).FontSize(fontSecondary).TextColor(theme.TextMuted)
			}
		})
	})
}

// receiptColor 给回执一个结果色：失败红、成功绿、其余灰。
//
// 摘要文字已经说了结果，颜色只是让人不读字也能分个大概 —— 成功与失败
// 不能只靠颜色区分，所以文字仍然是主表达。
func receiptColor(receipt *app.ApplyReceipt, theme *ui.Theme) ui.Color {
	for _, result := range receipt.Results {
		if result.Status == app.WriteFailed {
			return theme.Danger
		}
	}
	for _, result := range receipt.Results {
		if result.ReadbackVerified {
			return theme.Success
		}
	}
	return theme.TextMuted
}

func receiptResultText(result app.ApplyResult) string {
	entity := map[string]string{
		"backup":        "Backup",
		"managed_block": "System Hosts",
		"verification":  "Verified after writing",
	}[result.Entity]
	if entity == "" {
		entity = result.Entity
	}
	status := map[app.WriteStatus]string{
		app.WriteWritten:   "written",
		app.WriteUnchanged: "unchanged",
		app.WriteSkipped:   "skipped",
		app.WriteFailed:    "failed",
	}[result.Status]
	if status == "" {
		status = string(result.Status)
	}
	parts := []string{entity, status}
	if result.ReadbackVerified {
		parts = append(parts, "verified")
	}
	if result.Issue != nil && result.Issue.Message != "" {
		parts = append(parts, result.Issue.Message)
	}
	return strings.Join(parts, " · ")
}

func (m *HostsWorkbenchModel) updateHostsDiagnostics() {
	version := m.Editor.Buffer.Version()
	if version == m.diagnosticVersion {
		return
	}
	m.Editor.SetDiagnostics(version, HostsDiagnostics(m.Editor.Buffer))
	m.diagnosticVersion = version
}

func (m *HostsWorkbenchModel) selectedProfile() *app.HostsProfile {
	for i := range m.Profiles {
		if m.Profiles[i].ID == m.SelectedID {
			return &m.Profiles[i]
		}
	}
	return nil
}

func (m *HostsWorkbenchModel) profileByID(id string) *app.HostsProfile {
	for i := range m.Profiles {
		if m.Profiles[i].ID == id {
			return &m.Profiles[i]
		}
	}
	return nil
}

func lineCount(text string) int {
	count := 1
	for _, r := range text {
		if r == '\n' {
			count++
		}
	}
	return count
}

func hostsErrorLabel(problem app.UIError) string {
	switch problem.Kind {
	case app.ErrorWrite:
		return "Write error: "
	case app.ErrorReadback:
		return "Verification error: "
	case app.ErrorValidation:
		return "Validation error: "
	case app.ErrorStale:
		return "Stale operation: "
	case app.ErrorPermission:
		message := strings.ToLower(problem.Message)
		if errors.Is(problem.Cause, elevate.ErrCanceled) || (!problem.Retryable && strings.Contains(message, "authorization was canceled")) {
			return "Notice: "
		}
		if strings.Contains(message, "authorization") {
			return "Authorization: "
		}
		return "Permission error: "
	case app.ErrorBackup:
		return "Backup/restore error: "
	case app.ErrorInternal:
		return "Internal error: "
	case app.ErrorCanceled:
		return "Notice: "
	default:
		return "Error: "
	}
}

func applyReceiptSummary(receipt app.ApplyReceipt) string {
	failed := 0
	verified := 0
	issues := map[string]bool{}
	for _, result := range receipt.Results {
		if result.Status == app.WriteFailed {
			failed++
		}
		if result.ReadbackVerified {
			verified++
		}
		if result.Issue != nil {
			issues[result.Issue.Code] = true
		}
	}
	switch {
	case issues["authorization_canceled"]:
		return "Apply canceled · System hosts unchanged"
	case issues["authorization_failed"]:
		return "Authorization failed · System hosts unchanged"
	case issues["readback_mismatch"]:
		// 读回失败后的恢复结果取决于 writer 的具体分支；摘要不替服务断言。
		return "Apply failed · Verification did not pass"
	case failed > 0:
		// Apply 写失败/备份失败都会保留原块；具体步骤放 Details。
		return "Apply failed · System hosts unchanged"
	case verified > 0:
		return "Applied successfully · Verified"
	case len(receipt.Results) > 0:
		return "Apply finished · verification not completed"
	default:
		return "Apply finished"
	}
}
