package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/hostssvc"
)

// 本文件是 #25 Alpha 产品化对 HostsWorkbenchModel 的扩展：
// Profile 管理（新建/复制/启停/删除）与列表搜索。Admin 为 nil
// 时（demo 服务）相关入口隐藏，模型行为与 #16 验证时一致。

// ProfileAdmin 是 workbench 对服务的管理面要求；由 hostssvc 实现。
type ProfileAdmin = hostssvc.ProfileAdmin

// filteredProfiles 应用搜索过滤（大小写不敏感，匹配名称）。
func (m *HostsWorkbenchModel) filteredProfiles() []app.HostsProfile {
	query := m.SearchQuery
	if query == "" {
		return m.Profiles
	}
	var out []app.HostsProfile
	for _, profile := range m.Profiles {
		if containsFold(profile.Name, query) {
			out = append(out, profile)
		}
	}
	return out
}

func containsFold(text, query string) bool {
	return len(query) == 0 || indexFold(text, query) >= 0
}

func indexFold(text, query string) int {
	for i := 0; i+len(query) <= len(text); i++ {
		if equalFoldASCII(text[i:i+len(query)], query) {
			return i
		}
	}
	return -1
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// RequestCreateProfile 打开命名对话框；CreateNewProfile 保留为直接使用
// 去重默认名的编程入口（测试和旧调用方）。
func (m *HostsWorkbenchModel) RequestCreateProfile() {
	if m.busy() || m.Admin == nil || m.PendingCreate {
		return
	}
	m.Problem = nil
	m.createName = uniqueProfileName("New Profile", m.profileNames())
	m.createNameTouched = false
	m.PendingCreate = true
}

func (m *HostsWorkbenchModel) ConfirmCreateProfile() {
	if !m.PendingCreate || m.busy() || m.Admin == nil {
		return
	}
	name := strings.TrimSpace(m.createName)
	if name == "" {
		m.createNameTouched = true
		m.Problem = &app.UIError{Kind: app.ErrorValidation, Message: "Profile name is required"}
		return
	}
	m.PendingCreate = false
	m.createNameTouched = false
	m.CreateNewProfileWithName(name)
}

func (m *HostsWorkbenchModel) CancelCreateProfile() {
	m.PendingCreate = false
	m.createNameTouched = false
}

// CreateNewProfile 新建 profile 并选中。名称为 "New Profile" 系列去重。
func (m *HostsWorkbenchModel) CreateNewProfile() {
	m.CreateNewProfileWithName(uniqueProfileName("New Profile", m.profileNames()))
}

func (m *HostsWorkbenchModel) CreateNewProfileWithName(name string) {
	if m.busy() || m.Admin == nil {
		return
	}
	id, ctx := m.beginOperation()
	m.Problem = nil
	m.runAsync(func() {
		detail, err := m.Admin.CreateProfile(ctx, name, "# New profile\n")
		if err != nil {
			m.dispatchError(id, "create_profile", err)
			return
		}
		m.dispatch(func() {
			if m.current(id) {
				m.Phase = HostsPhaseIdle
			}
		})
		// 列表刷新留在 worker 侧执行（service I/O 不进 Dispatch；
		// review 建议项），合并回主线程时 operation id 仍有效。
		m.refreshAfterAdminChange(id, ctx, detail.ID)
	})
}

// DuplicateSelected 复制当前 profile 并选中副本。
func (m *HostsWorkbenchModel) DuplicateSelected() {
	if m.busy() || m.Admin == nil || m.SelectedID == "" {
		return
	}
	id, ctx := m.beginOperation()
	m.Problem = nil
	profileID := m.SelectedID
	m.runAsync(func() {
		detail, err := m.Admin.DuplicateProfile(ctx, profileID)
		if err != nil {
			m.dispatchError(id, "duplicate_profile", err)
			return
		}
		m.dispatch(func() {
			if m.current(id) {
				m.Phase = HostsPhaseIdle
			}
		})
		// 列表刷新留在 worker 侧执行（service I/O 不进 Dispatch；
		// review 建议项），合并回主线程时 operation id 仍有效。
		m.refreshAfterAdminChange(id, ctx, detail.ID)
	})
}

// RequestRenameProfile 打开重命名对话框并预填当前名称。
func (m *HostsWorkbenchModel) RequestRenameProfile() {
	if m.busy() || m.Admin == nil || m.SelectedID == "" {
		return
	}
	profile := m.selectedProfile()
	if profile == nil {
		return
	}
	m.Problem = nil
	m.PendingRename = profile.ID
	m.renameName = profile.Name
	m.renameNameTouched = false
}

func (m *HostsWorkbenchModel) ConfirmRenameProfile() {
	profileID := m.PendingRename
	if profileID == "" || m.busy() || m.Admin == nil {
		return
	}
	name := strings.TrimSpace(m.renameName)
	if name == "" {
		m.renameNameTouched = true
		m.Problem = &app.UIError{Kind: app.ErrorValidation, Message: "Profile name is required"}
		return
	}
	m.PendingRename = ""
	m.renameNameTouched = false
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.Problem = nil
	m.runAsync(func() {
		detail, err := m.Admin.RenameProfile(ctx, profileID, name)
		if detail.ID != "" {
			m.dispatch(func() {
				if !m.current(id) {
					return
				}
				if draft := m.drafts[profileID]; draft != nil {
					draft.revision = detail.Revision
				}
				if m.Applied.ProfileID == profileID {
					m.Applied.ProfileName = detail.Name
				}
			})
		}
		if err != nil {
			m.dispatchError(id, "rename_profile", err)
			return
		}
		m.refreshProfiles(id, ctx)
	})
}

func (m *HostsWorkbenchModel) CancelRenameProfile() {
	m.PendingRename = ""
	m.renameNameTouched = false
}

// ToggleSelectedEnabled 切换当前 profile 的启用标记（存储态）。
func (m *HostsWorkbenchModel) ToggleSelectedEnabled() {
	if m.busy() || m.Admin == nil || m.SelectedID == "" {
		return
	}
	profile := m.selectedProfile()
	if profile == nil {
		return
	}
	id, ctx := m.beginOperation()
	m.Problem = nil
	profileID, enabled := profile.ID, !profile.Enabled
	m.runAsync(func() {
		detail, err := m.Admin.SetProfileEnabled(ctx, profileID, enabled)
		if err != nil {
			m.dispatchError(id, "set_enabled", err)
			return
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			// 启停会刷新 UpdatedAt（即修订号）：同步当前草稿的 revision，
			// 否则此后 Save 的 baseRevision 校验必然失败、草稿永远存不下
			// （review 建议项）。
			if draft := m.drafts[profileID]; draft != nil {
				draft.revision = detail.Revision
			}
			if !enabled && m.Applied.ProfileID == profileID {
				m.Info = "Profile disabled · system hosts still uses it until you apply or roll back"
			}
		})
		m.refreshProfiles(id, ctx)
	})
}

// RequestDelete 弹确认后删除；ConfirmDelete/CancelDelete 由对话框驱动。
func (m *HostsWorkbenchModel) RequestDelete(profileID string) {
	if m.busy() || m.Admin == nil || profileID == "" {
		return
	}
	profile := m.profileByID(profileID)
	if profile == nil {
		return
	}
	if profile.Protected {
		m.Problem = &app.UIError{Kind: app.ErrorValidation, Message: fmt.Sprintf("Profile %q is protected and cannot be deleted", profile.Name)}
		return
	}
	m.PendingDelete = profileID
}

func (m *HostsWorkbenchModel) CancelDelete() { m.PendingDelete = "" }

func (m *HostsWorkbenchModel) ConfirmDelete() {
	profileID := m.PendingDelete
	if m.busy() || m.Admin == nil || profileID == "" {
		return
	}
	m.PendingDelete = ""
	id, ctx := m.beginOperation()
	m.Problem = nil
	m.runAsync(func() {
		if err := m.Admin.DeleteProfile(ctx, profileID); err != nil {
			m.dispatchError(id, "delete_profile", err)
			return
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			delete(m.drafts, profileID)
			if m.SelectedID == profileID {
				m.SelectedID = ""
			}
		})
		m.refreshAfterAdminChange(id, ctx, "")
	})
}

// refreshAfterAdminChange 刷新列表；selectID 非空时选中该项。
// 调用方须在 worker 侧执行（ListProfiles I/O 不得跑在 Dispatch 里）。
func (m *HostsWorkbenchModel) refreshAfterAdminChange(id uint64, ctx context.Context, selectID string) {
	m.refreshProfiles(id, ctx)
	if selectID != "" {
		// 选中走新一轮操作：等刷新合并 dispatch 入队后再开始，
		// 保证两个 dispatch 按序执行且刷新的 operation 判活有效。
		m.dispatch(func() {
			if m.current(id) {
				m.switchToProfile(selectID)
			}
		})
	}
}

func (m *HostsWorkbenchModel) profileNames() []string {
	names := make([]string, 0, len(m.Profiles))
	for _, profile := range m.Profiles {
		names = append(names, profile.Name)
	}
	return names
}

func uniqueProfileName(base string, existing []string) string {
	taken := map[string]bool{}
	for _, name := range existing {
		taken[name] = true
	}
	if !taken[base] {
		return base
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s %d", base, i)
		if !taken[candidate] {
			return candidate
		}
	}
}

// ExportSelected 把当前 profile 导出到用户选择的目录（.hosts 文本）。
// 草稿有未保存修改时先保存再导出（导出的是保存后的 profile 内容）；
// 否则直接导出已保存版本。
func (m *HostsWorkbenchModel) ExportSelected() {
	if m.busy() || m.Admin == nil || m.Picker == nil || m.SelectedID == "" {
		return
	}
	if m.Modified() {
		m.saveDraftThenExport()
		return
	}
	m.ExportSavedVersion()
}

// ExportSavedVersion 只导出已保存的 profile，不碰当前草稿——草稿有
// 未保存修改（甚至保存不了）时，用户仍需要拿到已保存版本的文件。
func (m *HostsWorkbenchModel) ExportSavedVersion() {
	if m.busy() || m.Admin == nil || m.Picker == nil || m.SelectedID == "" {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.BusyLabel = "Exporting…"
	m.Problem = nil
	m.exportSelectedWith(id, ctx, m.SelectedID, false)
}

// saveDraftThenExport 先保存当前草稿再导出；保存失败时中止导出，
// 避免导出的是另一个版本却让用户以为是刚编辑的内容。
func (m *HostsWorkbenchModel) saveDraftThenExport() {
	draft := m.currentDraft()
	// Admin/Picker 也要查：这条链路会在 worker 上调 PickDirectory 和
	// ExportProfile，缺一个就是 worker goroutine 里的 panic——那不可
	// 恢复，整个应用直接没了。
	if m.busy() || m.Service == nil || m.Admin == nil || m.Picker == nil || draft == nil || !m.Modified() {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.BusyLabel = "Saving profile…"
	m.Problem = nil
	profileID := m.SelectedID
	m.saveCurrentDraft(id, ctx, "save_and_export", func() {
		m.exportSelectedWith(id, ctx, profileID, true)
	})
}

// exportSelectedWith 弹目录选择器并写出 .hosts 文件。savedDraft 表示
// 导出前刚保存过草稿——提示语要区分导出的到底是哪个版本。
func (m *HostsWorkbenchModel) exportSelectedWith(id uint64, ctx context.Context, profileID string, savedDraft bool) {
	m.runAsync(func() {
		dir, err := m.Picker.PickDirectory(ctx, app.DirectoryOptions{
			Title:       "Export Profile",
			ButtonLabel: "Export Here",
			Message:     "Choose the folder to write the .hosts file into",
		})
		if err != nil {
			if errors.Is(err, app.ErrPickerCancelled) {
				m.dispatch(func() {
					if m.current(id) {
						m.Phase = HostsPhaseIdle
						m.finishOperation()
					}
				})
				return
			}
			m.dispatchError(id, "export_profile", err)
			return
		}
		path, err := m.Admin.ExportProfile(ctx, profileID, dir)
		if err != nil {
			m.dispatchError(id, "export_profile", err)
			return
		}
		// 列表也顺带刷新一次（worker 侧）：保存可能改过规则数与修订号。
		// 刷新失败不掩盖导出结果，只在提示里说明列表没跟上。
		var profiles []app.HostsProfile
		var listErr error
		if m.Service != nil {
			profiles, listErr = m.Service.ListProfiles(ctx)
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if listErr == nil && m.Service != nil {
				m.Profiles = profiles
			}
			if savedDraft {
				m.Info = "Changes saved · exported to " + path
			} else {
				m.Info = "Exported the saved profile to " + path
			}
			if listErr != nil {
				m.Info += " · profile list could not be refreshed"
			}
			m.Phase = HostsPhaseIdle
			m.finishOperation()
		})
	})
}

// ExportMenuEntries 返回导出菜单项。草稿有未保存修改时给两条路：
// 保存后导出，或直接导出已保存版本——让"导出的是哪个版本"由用户决定，
// 而不是靠按钮禁用把人堵死（#36）。
func (m *HostsWorkbenchModel) ExportMenuEntries() []ExportMenuEntry {
	if m.Modified() {
		return []ExportMenuEntry{
			{
				Title:    "Save and Export…",
				Subtitle: "Saves your changes, then writes the profile to the chosen folder",
				Action:   m.ExportSelected,
			},
			{
				Title:    "Export Saved Version…",
				Subtitle: "Writes the stored profile; your unsaved changes stay in the editor",
				Action:   m.ExportSavedVersion,
			},
		}
	}
	return []ExportMenuEntry{
		{
			Title:    "Export…",
			Subtitle: "Writes the saved profile into the chosen folder",
			Action:   m.ExportSelected,
		},
	}
}

// ExportMenuEntry 是一条导出菜单项。
type ExportMenuEntry struct {
	Title    string
	Subtitle string
	Action   func()
}

// ImportFromDirectory 让用户选目录，列出其中的 .hosts 文件交给用户
// 确认；确认后才真正导入（#36）。
func (m *HostsWorkbenchModel) ImportFromDirectory() {
	if m.busy() || m.Admin == nil || m.Picker == nil {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.BusyLabel = "Scanning folder…"
	m.Problem = nil
	m.runAsync(func() {
		dir, err := m.Picker.PickDirectory(ctx, app.DirectoryOptions{
			Title:       "Import Profiles",
			ButtonLabel: "Choose Folder",
			Message:     "Choose the folder that contains .hosts files",
		})
		if err != nil {
			if errors.Is(err, app.ErrPickerCancelled) {
				m.dispatch(func() {
					if m.current(id) {
						m.Phase = HostsPhaseIdle
						m.finishOperation()
					}
				})
				return
			}
			m.dispatchError(id, "import_profiles", err)
			return
		}
		files, err := hostsFilesInDir(dir)
		if err != nil {
			m.dispatchError(id, "import_profiles", err)
			return
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			m.Phase = HostsPhaseIdle
			m.finishOperation()
			if len(files) == 0 {
				// 空目录给明确空态，不弹确认框也不导入任何东西。
				m.ImportResults = nil
				m.Info = "No .hosts files found in " + dir
				return
			}
			// 新的一批导入开始准备：清掉上一批的结果，避免旧行被当成
			// 这一批的反馈读。
			m.ImportResults = nil
			m.PendingImportDir = dir
			m.PendingImportFiles = files
		})
	})
}

// CancelImport 放弃本次导入预览；不导入任何文件。
func (m *HostsWorkbenchModel) CancelImport() {
	m.PendingImportDir = ""
	m.PendingImportFiles = nil
}

// ConfirmImport 按确认的清单导入，并逐项记录成功、跳过与失败原因。
func (m *HostsWorkbenchModel) ConfirmImport() {
	dir, files := m.PendingImportDir, m.PendingImportFiles
	if m.busy() || m.Admin == nil || len(files) == 0 {
		return
	}
	m.CancelImport()
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.BusyLabel = "Importing profiles…"
	m.Problem = nil
	m.runAsync(func() {
		results := make([]app.ProfileImportResult, 0, len(files))
		for _, path := range files {
			result, err := m.Admin.ImportProfileFile(ctx, path)
			if err != nil && result.Status == "" {
				// 服务层没有给出状态时按失败处理，理由取错误本身。
				result = app.ProfileImportResult{
					Path:   path,
					Status: app.ProfileImportFailed,
					Reason: err.Error(),
				}
			}
			results = append(results, result)
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			m.ImportResults = results
			m.Info = importSummary(results, dir)
		})
		// 列表刷新留在 worker 侧（service I/O 不进 Dispatch）；相位与
		// 收尾由刷新一并完成——这里提前 finishOperation 会取消 ctx，
		// 让随后的 ListProfiles 直接失败。
		m.refreshProfiles(id, ctx)
	})
}

// importSummary 汇总一批导入结果：总数、成功、跳过与失败。
func importSummary(results []app.ProfileImportResult, dir string) string {
	imported, skipped, failed := 0, 0, 0
	for _, result := range results {
		switch result.Status {
		case app.ProfileImportImported:
			imported++
		case app.ProfileImportSkipped:
			skipped++
		default:
			failed++
		}
	}
	parts := []string{fmt.Sprintf("Imported %d of %d profile(s) from %s", imported, len(results), dir)}
	if skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", skipped))
	}
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", failed))
	}
	return strings.Join(parts, " · ")
}

// hostsFilesInDir 列出目录下全部 .hosts 文件（排序，绝对路径）。
func hostsFilesInDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".hosts") {
			continue
		}
		out = append(out, filepath.Join(dir, entry.Name()))
	}
	sort.Strings(out)
	return out, nil
}
