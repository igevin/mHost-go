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
	m.SyncFromEditor()
	m.updateDNSDiagnostics()
	ui.Column(c).Fill().Children(func() {
		if m.Problem != nil {
			problem := *m.Problem
			ui.Column(c).Gap(4).Padding(10, 20).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
				ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
					ui.Text(c, problem.Message).Bold().Grow(1).MinWidth(0)
					if problem.Detail != "" && ui.Button(c, "Copy Details").Clicked() {
						mygo.Clipboard.WriteText(problem.Detail)
					}
					if ui.Button(c, "Dismiss").Clicked() {
						m.Problem = nil
					}
				})
				if problem.Detail != "" {
					ui.Collapsible(c, "Technical details", &m.problemDetailsOpen, func() {
						ui.Text(c, problem.Detail).FontSize(11).TextColor(theme.TextMuted)
					})
				}
			})
		}
		if m.Info != "" {
			ui.Row(c).Gap(10).Padding(8, 20).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
				ui.Text(c, m.Info).FontSize(12).Grow(1)
				if ui.Button(c, "Dismiss").Clicked() {
					m.Info = ""
				}
			})
		}
		m.importResultsPanel(c)
		m.statusCard(c)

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

		ui.Row(c).Grow(1).FillWidth().Children(func() {
			m.profileSidebar(c)
			ui.Column(c).Grow(1).FillHeight().Padding(12, 16).Gap(10).Children(func() {
				if m.SelectedID == "" {
					ui.Text(c, "Choose a profile on the left.").TextColor(theme.TextMuted)
					return
				}
				m.profileHeader(c)
				m.toolbar(c)
				editor.View(c, m.Editor).Grow(1).FillWidth()
			})
		})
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
func (m *DNSWorkbenchModel) statusCard(c *ui.Context) {
	if m.Runtime == nil {
		m.unavailableCard(c)
		return
	}
	theme := c.Theme()
	verdict := m.Verdict
	border := theme.Border
	if verdict.Warning {
		border = theme.Warning
	}
	ui.Column(c).Gap(6).Padding(10).BorderWidth(1).BorderColor(border).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, verdict.Title).Bold().Grow(1).MinWidth(0)
			if m.busy() {
				ui.Text(c, m.BusyLabel).FontSize(12).TextColor(theme.TextMuted)
			}
		})
		if verdict.Detail != "" {
			ui.Text(c, verdict.Detail).FontSize(12).TextColor(theme.TextMuted)
		}
		if notice := encryptedDNSNotice(m.Status.Encrypted); notice != "" {
			ui.Text(c, notice).FontSize(12).TextColor(theme.Warning)
		}
		// 上游要看得见：上游空着的话，规则之外的域名全都不通，用户
		// 只能从界面上知道这件事。
		if len(m.Status.UpstreamServers) > 0 {
			label := "Upstream DNS: " + dnsstatus.DescribeServers(m.Status.UpstreamServers)
			if source := dnsstatus.DescribeUpstreamTier(m.Status.UpstreamTier); source != "" {
				label += " (from " + source + ")"
			}
			ui.Text(c, label).FontSize(12).TextColor(theme.TextMuted)
		}
		if m.Status.UpstreamError != "" {
			ui.Text(c, m.Status.UpstreamError).FontSize(12).TextColor(theme.Warning)
		}
		// 公共兜底默认关着：公共 DNS 会绕过用户自己的 DNS 选择，要用
		// 得用户自己勾。
		fallback := m.publicFallback
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if ui.Checkbox(c, &fallback, "Use public DNS when no other DNS server is found").Clicked() {
				m.TogglePublicFallback(fallback)
			}
			ui.Text(c, "Public DNS is used only as a last resort.").FontSize(11).TextColor(theme.TextMuted)
		})
		if m.statusErr != nil {
			ui.Text(c, "Cannot read the DNS status: "+m.statusErr.Error()).FontSize(12).TextColor(theme.TextMuted)
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			for _, action := range verdict.Actions {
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
			if ui.Button(c, "Refresh Status").Disabled(m.busy()).Clicked() {
				m.RefreshStatus()
			}
		})
	})
}

// unavailableCard 是“此构建没有 DNS 模式”的状态卡。
//
// 运行时不可用时（提权 helper 没打进包里，或 go run 起的开发构建），
// 必须明说原因与出路。静默不渲染的结果就是用户找不到开关，也不知道
// 为什么 —— 这是真机验收发现的第一个问题。
func (m *DNSWorkbenchModel) unavailableCard(c *ui.Context) {
	theme := c.Theme()
	ui.Column(c).Gap(6).Padding(10).BorderWidth(1).BorderColor(theme.Border).Children(func() {
		ui.Text(c, "DNS mode is unavailable in this build").Bold()
		ui.Text(c, "Turning DNS mode on needs the privileged helper bundled inside the app (Contents/Resources/bin/mhost-dns-proxy). A build started with go run does not have it.").
			FontSize(12).TextColor(theme.TextMuted)
		ui.Text(c, "Use the packaged app from a release DMG, or build one with scripts/build-darwin-arm64.sh. Managing DNS profiles works either way.").
			FontSize(12).TextColor(theme.TextMuted)
		if m.UnavailableReason != "" {
			ui.Text(c, m.UnavailableReason).FontSize(11).TextColor(theme.TextMuted)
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
		ui.Text(c, "No DNS profiles yet").FontSize(20).Bold()
		ui.Text(c, "A DNS profile maps domains to IP addresses; the local DNS server answers those domains directly.").
			FontSize(12).TextColor(theme.TextMuted)
		ui.Text(c, "Example: 1.2.3.4 intranet.example.com   (.example.com matches subdomains, *.example.com matches subdomains only)").
			FontSize(11).TextColor(theme.TextMuted)
		if m.Admin != nil && ui.Button(c, "Create the first profile").Clicked() {
			m.RequestCreateProfile()
		}
	})
}

// profileSidebar 是左侧的 Profile 列表。
func (m *DNSWorkbenchModel) profileSidebar(c *ui.Context) {
	theme := c.Theme()
	ui.Column(c).Width(230).FillHeight().Padding(10, 12).Gap(6).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "DNS PROFILES").FontSize(11).TextColor(theme.TextMuted).Grow(1)
			if m.Admin != nil && ui.Button(c, "＋ New").Disabled(m.busy()).Clicked() {
				m.RequestCreateProfile()
			}
		})
		if m.Admin != nil && m.Picker != nil && ui.Button(c, "Import Folder…").Disabled(m.busy()).Clicked() {
			m.ImportFromDirectory()
		}
		for _, profile := range m.Profiles {
			m.profileListRow(c, profile)
		}
		ui.Spacer(c)
		ui.Text(c, "Profiles are stored in the data directory; the DNS server reads them from there.").
			FontSize(11).TextColor(theme.TextMuted).MinWidth(0)
	})
}

// profileListRow 渲染一条 Profile。
func (m *DNSWorkbenchModel) profileListRow(c *ui.Context, profile app.DNSProfile) {
	theme := c.Theme()
	selected := profile.ID == m.SelectedID
	item := ui.ButtonBase(c).FillWidth().Padding(8, 10).Radius(theme.Radius).Tooltip(profile.Name)
	if selected {
		item.Background(theme.Accent.Alpha(0.16))
	}
	if item.Disabled(m.busy()).Clicked() {
		m.SelectProfile(profile.ID)
	}
	item.Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			name := ui.Text(c, profile.Name).Grow(1).MinWidth(0).SingleLine().Ellipsis("…")
			if selected {
				name.Bold()
			}
			if draft := m.drafts[profile.ID]; draft != nil && draft.content != draft.savedContent {
				ui.Badge(c, "Unsaved")
			}
			if !profile.Enabled {
				ui.Badge(c, "Disabled")
			}
		})
		ui.Text(c, fmt.Sprintf("%d rule(s)", profile.RuleCount)).FontSize(11).TextColor(theme.TextMuted)
	})
}

// profileHeader 是右侧的 Profile 标题行。
func (m *DNSWorkbenchModel) profileHeader(c *ui.Context) {
	theme := c.Theme()
	profile := m.selectedProfile()
	if profile == nil {
		return
	}
	ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
		ui.Text(c, profile.Name).FontSize(18).Bold().Grow(1).MinWidth(0)
		state := enabledLabel(profile.Enabled)
		if m.Modified() {
			state += " · unsaved changes"
		}
		ui.Text(c, state).FontSize(12).TextColor(theme.TextMuted)
	})
}

// toolbar 是 Profile 的操作区。
func (m *DNSWorkbenchModel) toolbar(c *ui.Context) {
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		if ui.PrimaryButton(c, "Save").Disabled(m.busy() || !m.Modified()).Clicked() {
			m.Save()
		}
		if m.Admin != nil {
			toggle := "Enable"
			if profile := m.selectedProfile(); profile != nil && profile.Enabled {
				toggle = "Disable"
			}
			if ui.Button(c, toggle).Disabled(m.busy()).Clicked() {
				m.ToggleProfileEnabled()
			}
			if ui.Button(c, "Duplicate").Disabled(m.busy()).Clicked() {
				m.DuplicateProfile()
			}
			if ui.Button(c, "Rename…").Disabled(m.busy()).Clicked() {
				m.RequestRenameProfile()
			}
			if ui.Button(c, "Delete…").Disabled(m.busy()).Clicked() {
				m.RequestDeleteProfile()
			}
		}
		if m.Admin != nil && m.Picker != nil && ui.Button(c, "Export…").Disabled(m.busy()).Clicked() {
			m.ExportProfile()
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
			ui.Text(c, fmt.Sprintf("Import results (%d)", len(m.ImportResults))).FontSize(12).Bold().Grow(1)
			if ui.Button(c, "Dismiss").Clicked() {
				m.ImportResults = nil
			}
		})
		ui.Scroll(c).MaxHeight(160).FillWidth().Children(func() {
			for _, result := range m.ImportResults {
				ui.Text(c, dnsImportResultText(result)).FontSize(12).TextColor(theme.TextMuted)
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
			ui.Text(c, "New DNS Profile").FontSize(18).Bold()
			ui.Text(c, "The profile starts from a template; edit the rules on the right.").FontSize(12).TextColor(theme.TextMuted)
			name := ui.TextInput(c, &m.createName).AutoFocus().Placeholder("Profile name")
			if strings.TrimSpace(m.createName) == "" {
				name.Error("Name is required")
			}
			if name.Submitted() {
				m.ConfirmCreateProfile()
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "Cancel").Clicked() {
					m.CancelCreateProfile()
				}
				if ui.PrimaryButton(c, "Create").Disabled(strings.TrimSpace(m.createName) == "").Clicked() {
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
			ui.Text(c, "Rename Profile").FontSize(18).Bold()
			name := ui.TextInput(c, &m.renameName).AutoFocus()
			if strings.TrimSpace(m.renameName) == "" {
				name.Error("Name is required")
			}
			if name.Submitted() {
				m.ConfirmRenameProfile()
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "Cancel").Clicked() {
					m.CancelRenameProfile()
				}
				if ui.PrimaryButton(c, "Rename").Disabled(strings.TrimSpace(m.renameName) == "").Clicked() {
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

// RequestQuit 报告可以安全退出。
func (m *DNSWorkbenchModel) RequestQuit() bool { return true }

// CancelQuit 取消退出请求。
func (m *DNSWorkbenchModel) CancelQuit() {}
