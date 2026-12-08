package desktop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo/ui/editor"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/appname"
)

// defaultSidebarWidth 是 Profile 列表的默认宽度（DIP）。
const defaultSidebarWidth = 230

type HostsPhase string

const (
	HostsPhaseIdle       HostsPhase = "idle"
	HostsPhaseLoading    HostsPhase = "loading"
	HostsPhasePreviewing HostsPhase = "previewing"
	HostsPhaseApplying   HostsPhase = "applying"
)

type hostsDraft struct {
	content      string
	savedContent string
	revision     uint64
}

// HostsWorkbenchModel owns the hosts rewrite workbench state on the MyGo main
// thread. Worker results return through Dispatch; App completes Close on that
// same thread. One editor surface is always editable; unsaved drafts live in
// drafts and survive profile switches.
type HostsWorkbenchModel struct {
	Service  app.HostsService
	Async    func(func())
	Dispatch func(func())

	Profiles   []app.HostsProfile
	Applied    app.AppliedState
	SelectedID string
	Editor     *editor.State

	Phase              HostsPhase
	Staged             *app.ApplyPlan
	PlanStale          bool
	PreviewNeedsUpdate bool
	Resolutions        map[string]string
	Receipt            *app.ApplyReceipt
	ReceiptDetailsOpen bool
	Problem            *app.UIError
	ProblemDetailsOpen bool
	BusyLabel          string
	LastRollbackID     string

	// pendingQuickApply 是“纯新增”快速通道待确认的计划：只在确认框
	// 打开期间存在，确认或取消后清空。
	pendingQuickApply        *app.ApplyPlan
	pendingQuickApplySummary string

	PendingDelete string
	PendingQuit   bool
	PendingCreate bool
	PendingRename string
	QuitRequested bool
	DemoMode      bool
	Chromeless    bool // Alpha 壳嵌入时隐藏自身标题栏（壳已有导航头）
	// HostedByShell 表示通知由壳层统一展示：页面自己不再画横幅，
	// 避免壳层与页面各挂一条、堆在一起。
	HostedByShell bool
	// SidebarWidth 是 Profile 列表的宽度（可拖动）。
	SidebarWidth float32
	Admin        ProfileAdmin
	SearchQuery  string
	Picker       app.DirectoryPicker
	Info         string // 一次性操作提示（导出/导入结果）
	OnSafeToQuit func()

	// PendingImportDir/PendingImportFiles 是 #36 的导入预览：用户选完
	// 目录后先看到实际会被导入的文件清单，确认后才真正导入。
	PendingImportDir   string
	PendingImportFiles []string
	// ImportResults 是上一批导入的逐项结果（成功/跳过/失败 + 原因）。
	ImportResults []app.ProfileImportResult

	// ProblemsSplit is the editor's share (percent) of the vertical split
	// between the editor and the problems panel; the user drags the divider
	// to resize, and the value persists across frames and profile switches.
	// The split itself is always built (see View): an editor whose place in
	// the tree changes loses the keyboard focus.
	ProblemsSplit float32
	// problemsCollapsedSplit is the editor's share while there is no
	// diagnostic at all: the split stays, its second pane collapses. Kept
	// apart from ProblemsSplit so a drag of the collapsed divider never
	// overwrites the size the user chose for the panel.
	problemsCollapsedSplit float32
	// PreviewSplit is the editor's share (percent) when a staged preview is
	// shown beside the editor, so a problem can be fixed without leaving the
	// preview context.
	PreviewSplit float32

	drafts            map[string]*hostsDraft
	operation         uint64
	cancel            context.CancelFunc
	closed            atomic.Bool
	findBar           *editor.FindBar
	diagnosticVersion uint64
	savedForPreview   bool // Apply… 刚自动保存了草稿；取消预览时需说明系统未变
	quitDiscard       bool // 用户明确选择不保存退出；允许框架后续 quit 事件
	quitAfterSaveAll  bool
	createName        string
	renameName        string
	createNameTouched bool
	renameNameTouched bool
}

func NewHostsWorkbenchModel(service app.HostsService) *HostsWorkbenchModel {
	buffer := editor.NewBuffer("")
	buffer.SetLanguage(HostsLanguage())
	return &HostsWorkbenchModel{
		Service:      service,
		Async:        func(fn func()) { go fn() },
		Dispatch:     func(fn func()) { fn() },
		Phase:        HostsPhaseIdle,
		SidebarWidth: defaultSidebarWidth,
		Editor: &editor.State{
			Buffer:         buffer,
			Label:          "Hosts rules",
			KeepScrollbars: true,
			LineNumbers:    editor.LineNumbersOn,
		},
		drafts:        map[string]*hostsDraft{},
		Resolutions:   map[string]string{},
		ProblemsSplit: 70,
		PreviewSplit:  55,
	}
}

// Title 是窗口与托盘标题。
func (m *HostsWorkbenchModel) Title() string {
	return appname.Name + " Phase 2 · Hosts Rewrite Workbench"
}

// SetDispatch, SetOnSafeToQuit and SetProblem wire the model into App; they
// satisfy desktop.AppModel together with View/RequestQuit/CancelQuit/Close.
func (m *HostsWorkbenchModel) SetDispatch(fn func(func()))     { m.Dispatch = fn }
func (m *HostsWorkbenchModel) SetOnSafeToQuit(fn func())       { m.OnSafeToQuit = fn }
func (m *HostsWorkbenchModel) SetProblem(problem *app.UIError) { m.Problem = problem }

func (m *HostsWorkbenchModel) Load() {
	if m.busy() || m.Service == nil {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseLoading
	m.BusyLabel = "Loading profiles…"
	m.Problem = nil
	m.runAsync(func() {
		profiles, err := m.Service.ListProfiles(ctx)
		if err != nil {
			m.dispatchError(id, "load", err)
			return
		}
		applied, err := m.Service.AppliedState(ctx)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				m.setError("load", err)
				return
			}
			m.Profiles = profiles
			m.Applied = applied
			m.Phase = HostsPhaseIdle
			m.finishOperation()
			if m.SelectedID == "" && len(profiles) > 0 {
				m.switchToProfile(profiles[0].ID)
			}
		})
	})
}

func (m *HostsWorkbenchModel) SelectProfile(profileID string) {
	if m.busy() || profileID == "" || profileID == m.SelectedID {
		return
	}
	// 草稿按 Profile 保存在内存中，切换本身不丢数据；不需要确认打断。
	m.switchToProfile(profileID)
}

// SelectAndStartApply 切到目标 Profile 并在草稿就绪后发起安全 Apply 流程
// （供托盘快捷切换使用，#176）。如果目标草稿尚未读盘，会在加载完成后自动
// 续接 StartApply，仍然完整走风险分流、Diff 预览与用户确认。
func (m *HostsWorkbenchModel) SelectAndStartApply(profileID string) {
	if m.busy() || profileID == "" {
		return
	}
	if profileID == m.SelectedID {
		m.StartApply()
		return
	}
	m.switchToProfileThen(profileID, m.StartApply)
}

func (m *HostsWorkbenchModel) switchToProfile(profileID string) {
	m.switchToProfileThen(profileID, nil)
}

func (m *HostsWorkbenchModel) switchToProfileThen(profileID string, after func()) {
	if draft, ok := m.drafts[profileID]; ok {
		m.presentDraft(profileID, draft)
		if after != nil {
			after()
		}
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseLoading
	m.BusyLabel = "Loading profile…"
	m.Problem = nil
	m.runAsync(func() {
		detail, err := m.Service.LoadProfile(ctx, profileID)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				m.setError("load_profile", err)
				return
			}
			draft := &hostsDraft{content: detail.Content, savedContent: detail.Content, revision: detail.Revision}
			m.drafts[profileID] = draft
			m.presentDraft(profileID, draft)
			m.Phase = HostsPhaseIdle
			m.finishOperation()
			if after != nil {
				after()
			}
		})
	})
}

// applySavedDetail 用服务端返回的规范化内容更新草稿基线：真实服务
// SaveProfile 返回重新渲染后的文本（多域名行拆行、空行丢弃等），
// content/savedContent 必须一并同步，否则脏判定恒真——Save 后仍显示
// 未保存、Apply… 保存后预览被守卫拦截、Save All 对同一 Profile 无限
// 循环（review 必修复项）。该草稿正呈现在编辑器中时同步刷新缓冲区。
func (m *HostsWorkbenchModel) applySavedDetail(profileID string, draft *hostsDraft, detail app.HostsProfileDetail) {
	draft.content = detail.Content
	draft.savedContent = detail.Content
	draft.revision = detail.Revision
	if m.SelectedID != profileID {
		return
	}
	pos := m.Editor.CursorPos()
	m.Editor.Buffer.Reset(detail.Content)
	if pos.Line >= m.Editor.Buffer.LineCount() {
		pos.Line = m.Editor.Buffer.LineCount() - 1
		if pos.Line < 0 {
			pos.Line = 0
		}
	}
	m.Editor.GoTo(pos)
	m.diagnosticVersion = 0
}

func (m *HostsWorkbenchModel) presentDraft(profileID string, draft *hostsDraft) {
	m.SelectedID = profileID
	m.Staged = nil
	m.PlanStale = false
	m.PreviewNeedsUpdate = false
	m.Resolutions = map[string]string{}
	m.savedForPreview = false
	m.BusyLabel = ""
	m.Editor.ReadOnly = m.profileProtected(profileID)
	m.Editor.Buffer.Reset(draft.content)
	m.diagnosticVersion = 0
}

func (m *HostsWorkbenchModel) profileProtected(profileID string) bool {
	for _, profile := range m.Profiles {
		if profile.ID == profileID {
			return profile.Protected
		}
	}
	return false
}

func (m *HostsWorkbenchModel) currentDraft() *hostsDraft {
	return m.drafts[m.SelectedID]
}

func (m *HostsWorkbenchModel) editorContent() string {
	return m.Editor.Buffer.String()
}

// SyncFromEditor folds editor changes back into the draft. The view calls it
// once per frame; tests call it directly. Editing invalidates a staged plan.
func (m *HostsWorkbenchModel) SyncFromEditor() {
	draft := m.currentDraft()
	if draft == nil {
		return
	}
	text := m.editorContent()
	if text == draft.content {
		return
	}
	draft.content = text
	if m.Staged != nil && !m.PlanStale {
		m.PlanStale = true
	}
}

func (m *HostsWorkbenchModel) Modified() bool {
	draft := m.currentDraft()
	return draft != nil && draft.content != draft.savedContent
}

func (m *HostsWorkbenchModel) Save() {
	draft := m.currentDraft()
	if m.busy() || draft == nil || !m.Modified() {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.BusyLabel = "Saving profile…"
	m.Problem = nil
	m.saveCurrentDraft(id, ctx, "save", func() {
		m.refreshProfiles(id, ctx)
	})
}

// saveCurrentDraft 保存当前草稿，成功后交给 after 继续后续流程（导出、
// 预览等）；保存失败则中止后续流程并展示错误。三条"先存后做"的路径
// 共用这一份保存逻辑，避免各自复制后走偏（#36 review）。
//
// op 是保存失败时的操作标识：失败横幅的 Retry 按它决定重试什么——
// "保存并导出"的保存阶段失败后，重试要接着导出，而不是只保存一半。
func (m *HostsWorkbenchModel) saveCurrentDraft(id uint64, ctx context.Context, op string, after func()) {
	draft := m.currentDraft()
	if draft == nil {
		// 没有草稿就没有可保存的内容，但调用方已经把相位切到 Applying
		// 了——必须把相位还回去，否则整个界面永久卡在忙碌态：按钮全灰、
		// 没有错误横幅，除了重启没有出路。
		m.Phase = HostsPhaseIdle
		m.finishOperation()
		return
	}
	profileID := m.SelectedID
	content := draft.content
	revision := draft.revision
	m.runAsync(func() {
		detail, err := m.Service.SaveProfile(ctx, profileID, content, revision)
		if err != nil {
			m.dispatchError(id, op, err)
			return
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			m.applySavedDetail(profileID, draft, detail)
			if op == "save_and_export" {
				// 保存完了，接下来是选目录 + 写文件，提示语跟着换。
				m.BusyLabel = "Exporting…"
			}
			if m.Staged != nil {
				// 分栏预览下 Save 是修复流程的自然一步：保留计划与冲突
				// 选择，只标记待更新，避免用户丢失已完成的预览上下文。
				m.PlanStale = true
				m.PreviewNeedsUpdate = true
			}
		})
		after()
	})
}

// StartApply 是 Apply… 按钮入口：有草稿时先保存；停用 Profile 随后显式
// 启用；无草稿的启用 Profile 直接进入预览。系统改写仍必须经过预览和最终确认。
func (m *HostsWorkbenchModel) StartApply() {
	if m.busy() || m.SelectedID == "" {
		return
	}
	profile := m.selectedProfile()
	if profile == nil {
		return
	}
	if m.Modified() {
		m.saveDraftThenPreviewApply()
		return
	}
	if !profile.Enabled {
		m.enableThenPreview(false)
		return
	}
	m.PreviewApply()
}

func (m *HostsWorkbenchModel) saveDraftThenPreviewApply() {
	draft := m.currentDraft()
	if m.busy() || draft == nil || !m.Modified() {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.BusyLabel = "Saving profile…"
	m.Problem = nil
	profileID := m.SelectedID
	profile := m.selectedProfile()
	ensureEnabled := profile != nil && !profile.Enabled
	m.saveCurrentDraft(id, ctx, "save", func() {
		m.refreshProfilesThenPreview(id, ctx, profileID, true, ensureEnabled)
	})
}

// enableThenPreview 将停用 Profile 显式启用后继续 Apply 流程；这是对用户
// 点击 Enable and Preview… 的主动确认，不在后台隐式改变语义。
func (m *HostsWorkbenchModel) enableThenPreview(savedForPreview bool) {
	if m.busy() || m.Admin == nil || m.SelectedID == "" {
		return
	}
	profileID := m.SelectedID
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.BusyLabel = "Enabling profile…"
	m.Problem = nil
	m.runAsync(func() {
		detail, err := m.Admin.SetProfileEnabled(ctx, profileID, true)
		if err != nil {
			m.dispatchError(id, "enable_profile", err)
			return
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if draft := m.drafts[profileID]; draft != nil {
				draft.revision = detail.Revision
			}
		})
		m.refreshProfilesThenPreview(id, ctx, profileID, savedForPreview, false)
	})
}

// refreshProfilesThenPreview 在 worker 侧刷新列表，再在主线程继续 Apply
// 流程；刷新失败不得继续预览。ensureEnabled 用于保存后刚被启用的路径。
func (m *HostsWorkbenchModel) refreshProfilesThenPreview(id uint64, ctx context.Context, profileID string, savedForPreview bool, ensureEnabled bool) {
	profiles, err := m.Service.ListProfiles(ctx)
	m.dispatch(func() {
		if !m.current(id) {
			return
		}
		if err != nil {
			m.setError("refresh_profiles", err)
			return
		}
		m.Profiles = profiles
		m.Phase = HostsPhaseIdle
		m.finishOperation()
		if m.SelectedID != profileID {
			return
		}
		if ensureEnabled {
			m.enableThenPreview(savedForPreview)
			return
		}
		m.previewApply(savedForPreview)
	})
}

func (m *HostsWorkbenchModel) PreviewApply() {
	m.previewApply(false)
}

func (m *HostsWorkbenchModel) previewApply(savedForPreview bool) {
	if m.busy() || m.SelectedID == "" || m.Modified() {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = HostsPhasePreviewing
	m.BusyLabel = "Preparing preview…"
	m.Problem = nil
	profileID := m.SelectedID
	resolutions := map[string]string{}
	for domain, ip := range m.Resolutions {
		resolutions[domain] = ip
	}
	m.runAsync(func() {
		plan, err := m.Service.PreviewApply(ctx, profileID, resolutions)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				if savedForPreview {
					m.Info = "Profile saved · system hosts unchanged"
				}
				// 保留 savedForPreview：用户随后重试预览并返回编辑时，
				// 仍应知道刚才自动保存没有改写系统 Hosts。
				m.savedForPreview = savedForPreview
				m.setError("preview_apply", err)
				return
			}
			m.savedForPreview = savedForPreview
			// Keep choices made while this preview was in flight: only fill
			// domains the user has not chosen since.
			for domain, ip := range resolutions {
				if _, chosen := m.Resolutions[domain]; !chosen {
					m.Resolutions[domain] = ip
				}
			}
			m.Phase = HostsPhaseIdle
			m.finishOperation()
			// 风险分流（#94）：底下的每一步照旧（计划已经生成、校验已经
			// 做过），区别只在于要不要让用户再看一遍预览。
			switch classifyApply(plan, m.Applied.ProfileID) {
			case applyRiskUnchanged:
				// 没有实际变化：不写文件、不请求授权、不生成备份。
				m.Staged = nil
				m.PlanStale = false
				m.PreviewNeedsUpdate = false
				m.Resolutions = map[string]string{}
				if savedForPreview {
					m.Info = "Profile saved · the system hosts file is already up to date"
				} else {
					m.Info = "Nothing changed · the system hosts file is already up to date"
				}
			case applyRiskAdditive:
				// 纯新增：一次确认就够了，不必再走一遍预览界面。
				m.Staged = nil
				m.PlanStale = false
				m.PreviewNeedsUpdate = false
				m.Resolutions = map[string]string{}
				m.pendingQuickApply = &plan
				m.pendingQuickApplySummary = applyRiskSummary(applyRiskAdditive, plan)
			default:
				m.Staged = &plan
				m.PlanStale = false
				m.PreviewNeedsUpdate = false
			}
		})
	})
}

// ConfirmQuickApply 确认纯新增的快速应用。
func (m *HostsWorkbenchModel) ConfirmQuickApply() {
	plan := m.pendingQuickApply
	if plan == nil || m.busy() {
		return
	}
	m.pendingQuickApply = nil
	m.pendingQuickApplySummary = ""
	m.applyPlan(*plan, nil)
}

// selectProfileByOffset 按偏移切换选中的 Profile（方向键导航，#95）。
//
// 只在当前列表里移动：到头就停住，不循环 —— 循环会让用户以为列表
// 到底了。
func (m *HostsWorkbenchModel) selectProfileByOffset(offset int) {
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

// CancelQuickApply 取消纯新增的快速应用：系统 hosts 一个字节都不动。
func (m *HostsWorkbenchModel) CancelQuickApply() {
	m.pendingQuickApply = nil
	m.pendingQuickApplySummary = ""
}

func (m *HostsWorkbenchModel) CancelStaged() {
	if m.busy() {
		return
	}
	if m.savedForPreview {
		m.Info = "Profile saved · system hosts unchanged"
	}
	m.Staged = nil
	m.PlanStale = false
	m.PreviewNeedsUpdate = false
	m.Resolutions = map[string]string{}
	m.savedForPreview = false
}

func (m *HostsWorkbenchModel) ChooseResolution(domain, ip string) {
	if m.Staged == nil {
		return
	}
	m.Resolutions[domain] = ip
	// 批量处理多个冲突：先记录选择，预览面板提供明确的 Update Preview，
	// 避免每次点击都触发服务往返并打断用户。
	m.PreviewNeedsUpdate = true
}

// ChooseResolutionForAll 把同一个 IP 批量应用到所有相关冲突。
//
// 用的还是同一份 resolutions 契约：批量只是替用户把同一个决定填到所有
// 相关冲突上，用户随后还能逐个改。
func (m *HostsWorkbenchModel) ChooseResolutionForAll(ip string) {
	if m.Staged == nil {
		return
	}
	for _, conflict := range m.Staged.Conflicts {
		for _, candidate := range conflict.IPs {
			if candidate == ip {
				m.Resolutions[conflict.Domain] = ip
				break
			}
		}
	}
	m.PreviewNeedsUpdate = true
}

// UpdatePreview 在草稿或冲突选择变化后重建计划；服务层仍会在 Apply 前
// 重新校验修订号、blocker 与全部冲突选择。
func (m *HostsWorkbenchModel) UpdatePreview() {
	if m.busy() {
		return
	}
	if m.Modified() {
		m.StartApply()
		return
	}
	// 保留自动保存标记：用户在自动保存后更新预览再返回编辑，
	// 仍应看到“Profile 已保存，系统 Hosts 未修改”的说明。
	m.previewApply(m.savedForPreview)
}

// ApplyBlockedReason returns why Apply is disabled, or "" when it is allowed.
func (m *HostsWorkbenchModel) ApplyBlockedReason() string {
	if m.busy() {
		return "Wait for the current operation"
	}
	if m.Staged == nil {
		return "Preview the rewrite first"
	}
	if m.PlanStale {
		return "The draft changed after this preview · update the preview"
	}
	if m.PreviewNeedsUpdate {
		return "Update the preview to apply these choices"
	}
	if len(m.Staged.Blockers) != 0 {
		return fmt.Sprintf("Fix %d parse error(s) in the editor first", len(m.Staged.Blockers))
	}
	for _, conflict := range m.Staged.Conflicts {
		if _, ok := m.Resolutions[conflict.Domain]; !ok {
			return fmt.Sprintf("Choose which IP to keep for %q", conflict.Domain)
		}
	}
	return ""
}

func (m *HostsWorkbenchModel) Apply() {
	if m.Staged == nil || m.ApplyBlockedReason() != "" {
		return
	}
	m.applyPlan(*m.Staged, m.Resolutions)
}

// applyPlan 执行一个计划。
//
// 预览确认过的计划与“纯新增”的快速通道走的是同一条路：调用服务的
// Apply，授权、备份、原子写、读回验证、回滚全在里面，界面不绕过任何
// 一步。
func (m *HostsWorkbenchModel) applyPlan(plan app.ApplyPlan, choices map[string]string) {
	planID := plan.ID
	resolutions := map[string]string{}
	for domain, ip := range choices {
		resolutions[domain] = ip
	}
	m.Staged = nil
	m.PlanStale = false
	m.PreviewNeedsUpdate = false
	m.Resolutions = map[string]string{}
	m.savedForPreview = false
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.BusyLabel = "Applying changes · waiting for administrator authorization…"
	m.Problem = nil
	m.runAsync(func() {
		receipt, err := m.Service.Apply(ctx, planID, resolutions)
		if receipt.OperationID != "" || len(receipt.Results) != 0 {
			m.dispatch(func() {
				if m.current(id) {
					m.Receipt = &receipt
					m.ReceiptDetailsOpen = false
				}
			})
		}
		if err != nil {
			// Keep the conflict choices for the next preview; only the plan ID
			// is consumed by a failed apply.
			m.dispatch(func() {
				if m.current(id) {
					m.Resolutions = resolutions
				}
			})
			m.dispatchError(id, "apply", err)
			return
		}
		m.refreshApplied(id, ctx)
	})
}

func (m *HostsWorkbenchModel) Rollback(backupID string) {
	if m.busy() || backupID == "" {
		return
	}
	m.LastRollbackID = backupID
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.BusyLabel = "Restoring backup · waiting for administrator authorization…"
	m.Problem = nil
	m.runAsync(func() {
		receipt, err := m.Service.Rollback(ctx, backupID)
		if receipt.OperationID != "" || len(receipt.Results) != 0 {
			m.dispatch(func() {
				if m.current(id) {
					m.Receipt = &receipt
					m.ReceiptDetailsOpen = false
				}
			})
		}
		if err != nil {
			m.dispatchError(id, "rollback", err)
			return
		}
		m.refreshApplied(id, ctx)
	})
}

// ReloadApplied 只刷新 Active/Drift 指示（#35：历史页恢复备份后主
// 页面 Active 状态需同步）。不改 Phase、不触碰编辑器与草稿；读取
// 失败静默——触发方（历史页）已展示自己的操作结果。
func (m *HostsWorkbenchModel) ReloadApplied() {
	if m.Service == nil {
		return
	}
	m.runAsync(func() {
		applied, err := m.Service.AppliedState(context.Background())
		if err != nil {
			return
		}
		m.dispatch(func() {
			m.Applied = applied
		})
	})
}

// refreshProfiles and refreshApplied run service reads on the worker side and
// merge results on the main thread; service I/O never runs inside Dispatch.
func (m *HostsWorkbenchModel) refreshProfiles(id uint64, ctx context.Context) {
	profiles, err := m.Service.ListProfiles(ctx)
	m.dispatch(func() {
		if !m.current(id) {
			return
		}
		if err != nil {
			m.setError("refresh_profiles", err)
			return
		}
		m.Profiles = profiles
		m.Phase = HostsPhaseIdle
		m.finishOperation()
	})
}

func (m *HostsWorkbenchModel) refreshApplied(id uint64, ctx context.Context) {
	applied, err := m.Service.AppliedState(ctx)
	if err != nil {
		m.dispatch(func() {
			if m.current(id) {
				m.setError("refresh_applied", err)
			}
		})
		return
	}
	m.dispatch(func() {
		if !m.current(id) {
			return
		}
		m.Applied = applied
	})
	m.refreshProfiles(id, ctx)
}

// RetryProblem 只处理服务明确标记 Retryable 且有明确重试动作的错误；
// 授权取消等中性提示不提供 Retry，避免把“未改动”误导向重复提权。
func (m *HostsWorkbenchModel) RetryProblem() {
	if m.Problem == nil || !m.Problem.Retryable || m.busy() {
		return
	}
	action := m.retryAction()
	if action == nil {
		return
	}
	m.Problem = nil
	m.ProblemDetailsOpen = false
	action()
}

func (m *HostsWorkbenchModel) canRetryProblem() bool {
	return m.retryAction() != nil
}

// retryAction 按 operation 精确映射。没有安全、明确的重试路径时返回
// nil，UI 不展示 Retry，避免按钮可点但只清错不做任何事。
func (m *HostsWorkbenchModel) retryAction() func() {
	if m.Problem == nil {
		return nil
	}
	switch m.Problem.Operation {
	case "save":
		if m.Modified() {
			return m.Save
		}
	case "save_and_export":
		// "保存并导出"的保存阶段失败后，重试要接着走完导出——
		// 用户点的是"保存并导出"，不该只完成前半步。
		if m.Modified() && m.Admin != nil && m.Picker != nil && m.SelectedID != "" {
			return m.saveDraftThenExport
		}
	case "save_all":
		if m.hasUnsavedDrafts() {
			return m.SaveAll
		}
	case "apply", "enable_profile":
		if m.SelectedID != "" {
			// 失败会消费 Plan ID；Retry 重建预览，最终改写仍需用户再次确认。
			return m.StartApply
		}
	case "preview_apply":
		if m.SelectedID != "" {
			return func() { m.previewApply(m.savedForPreview) }
		}
	case "refresh_profiles", "load":
		if m.Service != nil {
			return m.Load
		}
	case "load_profile":
		if m.Service != nil && m.SelectedID != "" {
			profileID := m.SelectedID
			return func() { m.switchToProfile(profileID) }
		}
	case "refresh_applied":
		if m.Service != nil {
			return m.ReloadApplied
		}
	case "rollback":
		rollbackID := m.LastRollbackID
		if rollbackID == "" && m.Receipt != nil && m.Receipt.RollbackRef != nil {
			rollbackID = m.Receipt.RollbackRef.ID
		}
		if rollbackID != "" {
			return func() { m.Rollback(rollbackID) }
		}
	case "export_profile":
		if m.Admin != nil && m.Picker != nil && m.SelectedID != "" {
			// 重试的是"导出这一步"，不该顺手把当前草稿也存了——用户
			// 点的是"重试导出"，不是"保存并导出"。
			return m.ExportSavedVersion
		}
	case "import_profiles":
		if m.Admin != nil && m.Picker != nil {
			return m.ImportFromDirectory
		}
	case "create_profile":
		if m.Admin != nil && strings.TrimSpace(m.createName) != "" {
			return func() { m.PendingCreate = true }
		}
	case "rename_profile":
		if m.Admin != nil && m.SelectedID != "" && strings.TrimSpace(m.renameName) != "" {
			profileID := m.SelectedID
			return func() { m.PendingRename = profileID }
		}
	case "duplicate_profile":
		if m.Admin != nil && m.SelectedID != "" {
			return m.DuplicateSelected
		}
	case "delete_profile":
		if m.Admin != nil && m.SelectedID != "" {
			profileID := m.SelectedID
			return func() { m.RequestDelete(profileID) }
		}
	case "set_enabled":
		if m.Admin != nil && m.SelectedID != "" {
			return m.ToggleSelectedEnabled
		}
	}
	return nil
}

func (m *HostsWorkbenchModel) DismissProblem() {
	m.Problem = nil
	m.ProblemDetailsOpen = false
}

// DismissReceipt 收起最近一次 Apply 的回执卡片（#175）；不影响 History 记录。
func (m *HostsWorkbenchModel) DismissReceipt() {
	m.Receipt = nil
	m.ReceiptDetailsOpen = false
}

// GoToFirstProblem 从预览阻断区跳到第一条 Error 级诊断；只有 warning
// 时才退回第一条诊断，避免用户跳到非阻断位置后仍无法 Apply。
func (m *HostsWorkbenchModel) GoToFirstProblem() {
	diagnostics := m.Editor.Diagnostics()
	if len(diagnostics) == 0 {
		return
	}
	target := diagnostics[0]
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == editor.SeverityError {
			target = diagnostic
			break
		}
	}
	pos := m.Editor.Buffer.Pos(target.Start)
	m.Editor.GoTo(editor.Pos{Line: pos.Line})
}

// RequestQuit 在真正可能丢失草稿时改为展示选择框。写入中的 Apply 仍按
// 原安全门禁等待；写入完成后若仍有未保存草稿，再展示选择而不是自动退出。
func (m *HostsWorkbenchModel) RequestQuit() bool {
	// 编辑器里的改动是一帧一帧折回草稿的：敲完最后一个字符立刻按 Cmd-Q，
	// 那一笔可能还没折进去。先同步一次，别把刚输入的内容丢掉。
	m.SyncFromEditor()
	if m.quitDiscard {
		return true
	}
	if m.PendingQuit {
		return false
	}
	if m.Phase == HostsPhaseApplying {
		m.QuitRequested = true
		return false
	}
	if m.hasUnsavedDrafts() {
		m.PendingQuit = true
		if m.cancel != nil {
			m.cancel()
		}
		return false
	}
	if m.cancel != nil {
		m.cancel()
	}
	return true
}

func (m *HostsWorkbenchModel) CancelQuit() {
	m.PendingQuit = false
	m.QuitRequested = false
	m.quitAfterSaveAll = false
}

// QuitWithoutSaving 仅由退出确认框调用：用户明确放弃内存草稿后允许框架
// 继续分发 quit 事件。
func (m *HostsWorkbenchModel) QuitWithoutSaving() {
	if m.busy() {
		return
	}
	m.PendingQuit = false
	m.QuitRequested = false
	m.quitAfterSaveAll = false
	m.quitDiscard = true
	m.completeSafeQuit()
}

// SaveAllAndQuit 保存全部草稿；任一保存失败都保持应用打开并显示原因。
func (m *HostsWorkbenchModel) SaveAllAndQuit() {
	m.PendingQuit = false
	m.quitAfterSaveAll = true
	m.saveAllDrafts()
}

// SaveAll 保存全部草稿但留在应用中（错误横幅 Retry 使用）。
func (m *HostsWorkbenchModel) SaveAll() {
	m.quitAfterSaveAll = false
	m.saveAllDrafts()
}

func (m *HostsWorkbenchModel) saveAllDrafts() {
	if m.busy() || m.Service == nil {
		m.quitAfterSaveAll = false
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = HostsPhaseApplying
	m.BusyLabel = "Saving all profiles…"
	m.Problem = nil
	m.saveNextDraft(id, ctx)
}

func (m *HostsWorkbenchModel) saveNextDraft(id uint64, ctx context.Context) {
	for _, profile := range m.Profiles {
		draft := m.drafts[profile.ID]
		if draft == nil || draft.content == draft.savedContent {
			continue
		}
		profileID := profile.ID
		content := draft.content
		revision := draft.revision
		m.runAsync(func() {
			detail, err := m.Service.SaveProfile(ctx, profileID, content, revision)
			if err != nil {
				m.dispatch(func() {
					if m.current(id) {
						m.quitAfterSaveAll = false
						m.setError("save_all", err)
					}
				})
				return
			}
			m.dispatch(func() {
				if !m.current(id) {
					return
				}
				// 基线更新与下一次保存都排在 UI 线程：递归前草稿已判定
				// 干净，避免 worker 抢先重扫导致重复保存（ErrStaleOperation）
				// 或数据竞争（review 必修复项）。
				m.applySavedDetail(profileID, draft, detail)
				m.saveNextDraft(id, ctx)
			})
		})
		return
	}
	m.dispatch(func() {
		if !m.current(id) {
			return
		}
		m.Phase = HostsPhaseIdle
		m.finishOperation()
		if m.quitAfterSaveAll {
			m.quitAfterSaveAll = false
			m.completeSafeQuit()
		}
	})
}

func (m *HostsWorkbenchModel) hasUnsavedDrafts() bool {
	for _, draft := range m.drafts {
		if draft.content != draft.savedContent {
			return true
		}
	}
	return false
}

func (m *HostsWorkbenchModel) unsavedDraftCount() int {
	count := 0
	for _, draft := range m.drafts {
		if draft.content != draft.savedContent {
			count++
		}
	}
	return count
}

func (m *HostsWorkbenchModel) completeSafeQuit() {
	if m.OnSafeToQuit != nil {
		m.OnSafeToQuit()
	}
}

func (m *HostsWorkbenchModel) Close() error {
	m.closed.Store(true)
	m.operation++
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	return nil
}

func (m *HostsWorkbenchModel) busy() bool {
	switch m.Phase {
	case HostsPhaseLoading, HostsPhasePreviewing, HostsPhaseApplying:
		return true
	default:
		return false
	}
}

func (m *HostsWorkbenchModel) beginOperation() (uint64, context.Context) {
	if m.cancel != nil {
		m.cancel()
	}
	m.operation++
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	return m.operation, ctx
}

func (m *HostsWorkbenchModel) current(id uint64) bool {
	return !m.closed.Load() && id == m.operation
}

func (m *HostsWorkbenchModel) runAsync(fn func()) {
	if m.closed.Load() {
		return
	}
	m.Async(fn)
}

func (m *HostsWorkbenchModel) dispatch(fn func()) {
	if m.closed.Load() {
		return
	}
	m.Dispatch(fn)
}

func (m *HostsWorkbenchModel) dispatchError(id uint64, operation string, err error) {
	m.dispatch(func() {
		if m.current(id) {
			m.setError(operation, err)
		}
	})
}

func (m *HostsWorkbenchModel) setError(operation string, err error) {
	if errors.Is(err, context.Canceled) {
		m.Problem = nil
		m.Phase = HostsPhaseIdle
		m.finishOperation()
		return
	}
	m.Problem = classifyUIError(operation, err)
	m.QuitRequested = false
	m.Phase = HostsPhaseIdle
	m.finishOperation()
}

func (m *HostsWorkbenchModel) finishOperation() {
	m.BusyLabel = ""
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.QuitRequested && m.Phase != HostsPhaseApplying {
		m.QuitRequested = false
		if m.hasUnsavedDrafts() {
			// 写入已经到达安全边界，但退出仍可能丢弃其他 Profile 的草稿。
			m.PendingQuit = true
			return
		}
		m.completeSafeQuit()
	}
}
