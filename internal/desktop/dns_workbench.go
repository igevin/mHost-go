package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo/ui/editor"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/appname"
	"github.com/igevin/mHost-go/internal/dnsprofile"
	"github.com/igevin/mHost-go/internal/dnsruntime"
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

// DNSPhase 是 DNS 工作台的阶段。
type DNSPhase string

const (
	DNSPhaseIdle      DNSPhase = "idle"
	DNSPhaseLoading   DNSPhase = "loading"
	DNSPhaseSaving    DNSPhase = "saving"
	DNSPhaseOperating DNSPhase = "operating"
)

// dnsDraft 是一个 DNS Profile 的编辑草稿。
type dnsDraft struct {
	content      string
	savedContent string
	revision     uint64
}

// DNSWorkbenchModel 是 DNS Profile 的管理工作台（#71）。
//
// 信息架构沿用源项目：Profile 分模式管理，DNS 模式与 hosts 模式互不
// 干扰。编辑面用文本编辑器 + 行内诊断（#16 交互模型）：用户写下的
// 域名写法就是运行时编译的写法。
//
// 状态归主线程所有；worker 的结果通过 Dispatch 合并回来。
type DNSWorkbenchModel struct {
	Service  app.DNSService
	Admin    app.DNSAdmin
	Async    func(func())
	Dispatch func(func())

	Profiles   []app.DNSProfile
	SelectedID string
	Editor     *editor.State

	Phase     DNSPhase
	Problem   *app.UIError
	Info      string
	BusyLabel string

	PendingCreate     bool
	PendingRename     string
	PendingDelete     string
	createName        string
	renameName        string
	createNameTouched bool
	renameNameTouched bool

	problemDetailsOpen bool

	Picker        app.DirectoryPicker
	ImportResults []app.ProfileImportResult

	// HostedByShell 表示通知由壳层统一展示：页面自己不再画横幅。
	HostedByShell bool
	// SidebarWidth 是 Profile 列表的宽度（可拖动）。
	SidebarWidth float32
	// SearchQuery 是侧栏 Profile 搜索关键字（#173）。
	SearchQuery string
	// ProblemsSplit 是编辑器与 Problems 面板的纵向分割占比（百分比，#173）。
	ProblemsSplit float32
	// problemsCollapsedSplit 在没有诊断时把下格收到底，避免拖动覆盖用户设置。
	problemsCollapsedSplit float32
	// Runtime 是 DNS 模式的运行时（开启/停止/恢复系统 DNS）。为空时
	// 界面只做 Profile 管理，状态卡显示“此构建没有 DNS 模式”与原因 ——
	// 不能什么都不显示：用户会找不到开关，也不知道为什么。
	Runtime DNSRuntime
	// UnavailableReason 是 Runtime 为空时的技术原因（提权 helper 缺失
	// 之类），显示在状态卡里。
	UnavailableReason string
	// OnProfileSaved 在 Profile 保存成功后调用（规则热加载用）。
	OnProfileSaved func()
	// OnProblem 把问题交给壳层（跨页可见的横幅）。
	OnProblem func(*app.UIError)
	// AdBlock 是广告屏蔽页面：DNS 页上要显示它的状态并给出入口
	// （#134：只放在二级导航的小字按钮里，用户找不到）。
	AdBlock *AdBlockModel
	// OnOpenAdBlocking 打开广告屏蔽页面。
	OnOpenAdBlocking func()
	// recovering 表示启动恢复还在跑：这时不能开启新的 DNS 会话 ——
	// 恢复会把刚接管的系统 DNS 撤掉，界面却显示运行中。
	recovering atomic.Bool
	// Status 是最近一次采集到的运行时状态。
	Status dnsruntime.Status
	// Verdict 是由状态判定出来的、对用户可读的状态。
	Verdict dnsstatus.Verdict
	// statusErr 是最近一次状态采集的错误（保留上一次的判定）。
	statusErr error
	// ProblemCanForce 表示当前 Problem 可以用「仍然接管」解决（#157）。
	ProblemCanForce bool
	// resolverMisses 是连续几次采集都发现「解析器列表里没有本应用」。
	//
	// mDNSResponder 跟上刚写入的系统 DNS 有延迟：头一两次没看到我们不算
	// 证据，连着几次都没有才报（见 dns_controller.go 的 evaluate）。
	resolverMisses int
	// publicFallback 是「读不到上游时是否用公共 DNS 兜底」的开关。
	//
	// 默认关：公共 DNS 会绕过用户自己的 DNS 选择，必须由用户自己打开。
	publicFallback bool
	// upstreamOptionsOpen 是状态卡里「Upstream options」折叠区的开关（#174）。
	upstreamOptionsOpen bool

	drafts            map[string]*dnsDraft
	operation         uint64
	cancel            context.CancelFunc
	closed            atomic.Bool
	findBar           *editor.FindBar
	diagnosticVersion uint64
}

// NewDNSWorkbenchModel 构造 DNS 工作台。
func NewDNSWorkbenchModel(service app.DNSService) *DNSWorkbenchModel {
	return &DNSWorkbenchModel{
		Service:       service,
		Async:         func(fn func()) { go fn() },
		Dispatch:      func(fn func()) { fn() },
		Phase:         DNSPhaseIdle,
		SidebarWidth:  defaultSidebarWidth,
		ProblemsSplit: 70,
		Editor: &editor.State{
			Buffer:         newDNSBuffer(""),
			Label:          "DNS rules",
			KeepScrollbars: true,
			LineNumbers:    editor.LineNumbersOn,
		},
		drafts: map[string]*dnsDraft{},
	}
}

// newDNSBuffer 建一个装 DNS 规则文本的编辑器缓冲。
func newDNSBuffer(content string) *editor.Buffer {
	buffer := editor.NewBuffer(content)
	buffer.SetLanguage(DNSLanguage())
	return buffer
}

// Title 是窗口与托盘标题。
func (m *DNSWorkbenchModel) Title() string {
	return appname.Name + " · DNS Profiles"
}

// SetDispatch, SetOnSafeToQuit and SetProblem wire the model into App.
func (m *DNSWorkbenchModel) SetDispatch(fn func(func()))     { m.Dispatch = fn }
func (m *DNSWorkbenchModel) SetOnSafeToQuit(fn func())       {}
func (m *DNSWorkbenchModel) SetProblem(problem *app.UIError) { m.setProblem(problem) }

// setProblem 换掉当前问题。
//
// 「仍然接管」的入口只属于「开启 DNS 模式」这一条路径：换问题就必须清掉，
// 否则它会出现在一个与接管无关的错误上，点下去会直接强制接管系统 DNS。
func (m *DNSWorkbenchModel) setProblem(problem *app.UIError) {
	m.Problem = problem
	m.ProblemCanForce = false
}

// Load 读取 DNS Profile 列表。
func (m *DNSWorkbenchModel) Load() {
	if m.busy() || m.Service == nil {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseLoading
	m.BusyLabel = "Loading DNS profiles…"
	m.Problem = nil
	m.runAsync(func() {
		profiles, err := m.Service.ListDNSProfiles(ctx)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				m.setError("load", err)
				return
			}
			m.Profiles = profiles
			m.Phase = DNSPhaseIdle
			m.finishOperation()
			if m.SelectedID == "" && len(profiles) > 0 {
				m.switchToProfile(profiles[0].ID)
			}
		})
	})
}

// SelectProfile 切换当前编辑的 Profile。草稿按 Profile 存在内存里，
// 切换本身不丢数据。
func (m *DNSWorkbenchModel) SelectProfile(profileID string) {
	if m.busy() || profileID == "" || profileID == m.SelectedID {
		return
	}
	m.switchToProfile(profileID)
}

func (m *DNSWorkbenchModel) switchToProfile(profileID string) {
	if draft, ok := m.drafts[profileID]; ok {
		m.presentDraft(profileID, draft)
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseLoading
	m.BusyLabel = "Loading profile…"
	m.Problem = nil
	m.runAsync(func() {
		detail, err := m.Service.LoadDNSProfile(ctx, profileID)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				m.setError("load_profile", err)
				return
			}
			draft := &dnsDraft{content: detail.Content, savedContent: detail.Content, revision: detail.Revision}
			m.drafts[profileID] = draft
			m.presentDraft(profileID, draft)
			m.Phase = DNSPhaseIdle
			m.finishOperation()
		})
	})
}

func (m *DNSWorkbenchModel) presentDraft(profileID string, draft *dnsDraft) {
	m.SelectedID = profileID
	m.BusyLabel = ""
	m.Editor.ReadOnly = m.profileProtected(profileID)
	m.Editor.Buffer.Reset(draft.content)
	m.diagnosticVersion = 0
}

func (m *DNSWorkbenchModel) profileProtected(profileID string) bool {
	for _, profile := range m.Profiles {
		if profile.ID == profileID {
			return profile.Protected
		}
	}
	return false
}

func (m *DNSWorkbenchModel) currentDraft() *dnsDraft {
	return m.drafts[m.SelectedID]
}

// editorContent 返回编辑器当前内容。
func (m *DNSWorkbenchModel) editorContent() string {
	return m.Editor.Buffer.String()
}

// SyncFromEditor 把编辑器的改动折进草稿。视图每帧调一次；测试直接调。
func (m *DNSWorkbenchModel) SyncFromEditor() {
	draft := m.currentDraft()
	if draft == nil {
		return
	}
	content := m.editorContent()
	if content == draft.content {
		return
	}
	draft.content = content
}

// Modified 报告当前草稿是否有未保存改动。
func (m *DNSWorkbenchModel) Modified() bool {
	draft := m.currentDraft()
	return draft != nil && draft.content != draft.savedContent
}

// HasUnsavedDrafts 报告是否有任何 Profile 的草稿没保存。
//
// 不能只看当前选中的那个：用户可以在 A、B 两个 Profile 上都有未保存的
// 编辑，切到 B 之后退出，A 的编辑就被静默丢掉了。
func (m *DNSWorkbenchModel) HasUnsavedDrafts() bool {
	return m.UnsavedDraftCount() > 0
}

// UnsavedDraftCount 返回未保存的草稿数量。
func (m *DNSWorkbenchModel) UnsavedDraftCount() int {
	count := 0
	for _, draft := range m.drafts {
		if draft != nil && draft.content != draft.savedContent {
			count++
		}
	}
	return count
}

// SaveAllAsync 保存所有未保存的草稿，完成后回调 onDone（界面线程）。
//
// 任一保存失败就停下并把错误交给调用方：不能让用户以为「都保存了」。
func (m *DNSWorkbenchModel) SaveAllAsync(onDone func(error)) {
	if m.Service == nil {
		if onDone != nil {
			onDone(nil)
		}
		return
	}
	// 快照必须在界面线程上取：worker 里遍历 m.drafts 会和界面线程的
	// 写入（切换 Profile、新建、删除、每帧的 SyncFromEditor）撞在一起 ——
	// Go 会直接 fatal（concurrent map iteration and map write），半截文本
	// 也可能被存进 Profile。
	type pendingSave struct {
		profileID string
		content   string
		revision  uint64
	}
	pending := make([]pendingSave, 0, len(m.drafts))
	for profileID, draft := range m.drafts {
		if draft == nil || draft.content == draft.savedContent {
			continue
		}
		pending = append(pending, pendingSave{profileID: profileID, content: draft.content, revision: draft.revision})
	}
	if len(pending) == 0 {
		if onDone != nil {
			onDone(nil)
		}
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseSaving
	m.BusyLabel = "Saving profiles…"
	m.Problem = nil
	m.runAsync(func() {
		var saveErr error
		for _, item := range pending {
			detail, err := m.Service.SaveDNSProfile(ctx, item.profileID, item.content, item.revision)
			if err != nil {
				saveErr = err
				break
			}
			m.dispatch(func() {
				if draft := m.drafts[item.profileID]; draft != nil {
					draft.content = detail.Content
					draft.savedContent = detail.Content
					draft.revision = detail.Revision
				}
				// 服务端会规范化文本（丢空行、合并空格、补尾换行）：编辑器
				// 里必须换成规范化后的版本。否则下一帧 SyncFromEditor 会把
				// 原文写回草稿，基线立刻对不上 —— 界面显示“未保存”，退出
				// 时还会反复弹同一个对话框。
				if item.profileID == m.SelectedID {
					m.resetEditorPreservingCursor(detail.Content)
				}
				m.replaceProfile(detail.DNSProfile)
			})
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			m.Phase = DNSPhaseIdle
			m.finishOperation()
			if onDone != nil {
				onDone(saveErr)
			}
		})
	})
}

// Save 保存当前草稿。
func (m *DNSWorkbenchModel) Save() {
	draft := m.currentDraft()
	if draft == nil || m.busy() || m.Service == nil {
		return
	}
	if draft.content == draft.savedContent {
		return
	}
	content := draft.content
	revision := draft.revision
	// 目标 Profile 必须先快照：SelectedID 归界面线程所有，在 worker
	// 里读它既可能读到切换后的另一个 Profile，也是跨线程读。
	profileID := m.SelectedID
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseSaving
	m.BusyLabel = "Saving…"
	m.Problem = nil
	m.runAsync(func() {
		detail, err := m.Service.SaveDNSProfile(ctx, profileID, content, revision)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				m.setError("save", err)
				return
			}
			m.applySavedDetail(detail)
			m.Phase = DNSPhaseIdle
			m.finishOperation()
			// 规则要立刻生效：保存完就重载，不用等文件监视器发现变化。
			if m.OnProfileSaved != nil {
				m.OnProfileSaved()
			}
		})
	})
}

// applySavedDetail 用服务端返回的规范化内容更新草稿基线：真实服务
// 保存后会重新渲染文本（多域名行拆行、空行丢弃等），草稿基线必须一并
// 同步，否则保存后仍显示未保存。
func (m *DNSWorkbenchModel) applySavedDetail(detail app.DNSProfileDetail) {
	draft := m.drafts[detail.ID]
	if draft == nil {
		return
	}
	draft.content = detail.Content
	draft.savedContent = detail.Content
	draft.revision = detail.Revision
	m.replaceProfile(detail.DNSProfile)
	if m.SelectedID == detail.ID {
		m.resetEditorPreservingCursor(detail.Content)
	}
}

// resetEditorPreservingCursor 用新文本重置编辑器缓冲并尽可能保留原光标
// 位置（#173），行数或行长缩小时安全钳位到有效边界。
func (m *DNSWorkbenchModel) resetEditorPreservingCursor(content string) {
	pos := m.Editor.CursorPos()
	m.Editor.Buffer.Reset(content)
	lineCount := m.Editor.Buffer.LineCount()
	if lineCount <= 0 {
		m.Editor.GoTo(editor.Pos{})
		m.diagnosticVersion = 0
		return
	}
	if pos.Line >= lineCount {
		pos.Line = lineCount - 1
	}
	if pos.Line < 0 {
		pos.Line = 0
	}
	if lineLen := len(m.Editor.Buffer.Line(pos.Line)); pos.Col > lineLen {
		pos.Col = lineLen
	}
	if pos.Col < 0 {
		pos.Col = 0
	}
	m.Editor.GoTo(pos)
	m.diagnosticVersion = 0
}

// filteredProfiles 返回按 SearchQuery 过滤后的 DNS Profile 列表（#173）。
func (m *DNSWorkbenchModel) filteredProfiles() []app.DNSProfile {
	query := m.SearchQuery
	if query == "" {
		return m.Profiles
	}
	var out []app.DNSProfile
	for _, profile := range m.Profiles {
		if containsFold(profile.Name, query) {
			out = append(out, profile)
		}
	}
	return out
}

// replaceProfile 用新的元信息替换列表里的条目。
func (m *DNSWorkbenchModel) replaceProfile(profile app.DNSProfile) {
	for i := range m.Profiles {
		if m.Profiles[i].ID == profile.ID {
			m.Profiles[i] = profile
			return
		}
	}
	m.Profiles = append(m.Profiles, profile)
}

// --- 管理面 ---

// RequestCreateProfile 打开新建对话框。
func (m *DNSWorkbenchModel) RequestCreateProfile() {
	if m.busy() || m.Admin == nil {
		return
	}
	m.PendingCreate = true
	m.createName = ""
	m.createNameTouched = false
	m.Problem = nil
}

// CancelCreateProfile 关闭新建对话框。
func (m *DNSWorkbenchModel) CancelCreateProfile() {
	m.PendingCreate = false
	m.createName = ""
	m.createNameTouched = false
}

// ConfirmCreateProfile 按名称新建 Profile，内容用模板起步。
func (m *DNSWorkbenchModel) ConfirmCreateProfile() {
	if !m.PendingCreate || m.busy() || m.Admin == nil {
		return
	}
	name := strings.TrimSpace(m.createName)
	if name == "" {
		m.createNameTouched = true
		m.setError("create_profile", &app.UIError{Kind: app.ErrorValidation, Message: "Profile name is required"})
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Creating…"
	m.Problem = nil
	m.runAsync(func() {
		detail, err := m.Admin.CreateDNSProfile(ctx, name, dnsprofile.Template())
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				m.setError("create_profile", err)
				return
			}
			m.PendingCreate = false
			m.createName = ""
			m.createNameTouched = false
			m.drafts[detail.ID] = &dnsDraft{content: detail.Content, savedContent: detail.Content, revision: detail.Revision}
			m.replaceProfile(detail.DNSProfile)
			m.presentDraft(detail.ID, m.drafts[detail.ID])
			m.Info = fmt.Sprintf("Created %q.", detail.Name)
			m.Phase = DNSPhaseIdle
			m.finishOperation()
		})
	})
}

// RequestRenameProfile 打开重命名对话框。
func (m *DNSWorkbenchModel) RequestRenameProfile() {
	if m.busy() || m.Admin == nil || m.SelectedID == "" {
		return
	}
	m.PendingRename = m.SelectedID
	m.renameName = m.selectedProfileName()
	m.renameNameTouched = false
	m.Problem = nil
}

// CancelRenameProfile 关闭重命名对话框。
func (m *DNSWorkbenchModel) CancelRenameProfile() {
	m.PendingRename = ""
	m.renameName = ""
	m.renameNameTouched = false
}

// ConfirmRenameProfile 提交重命名。
func (m *DNSWorkbenchModel) ConfirmRenameProfile() {
	if m.PendingRename == "" || m.busy() || m.Admin == nil {
		return
	}
	name := strings.TrimSpace(m.renameName)
	if name == "" {
		m.renameNameTouched = true
		m.setError("rename_profile", &app.UIError{Kind: app.ErrorValidation, Message: "Profile name is required"})
		return
	}
	profileID := m.PendingRename
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Renaming…"
	m.Problem = nil
	m.runAsync(func() {
		detail, err := m.Admin.RenameDNSProfile(ctx, profileID, name)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				m.setError("rename_profile", err)
				return
			}
			m.PendingRename = ""
			m.renameName = ""
			m.renameNameTouched = false
			// 重命名会更新 UpdatedAt，也就是修订号：草稿里的修订号不
			// 同步的话，下一次 Save 的 baseRevision 校验必然失败，用户
			// 只会看到“保存一直报 stale”。
			if draft := m.drafts[profileID]; draft != nil {
				draft.revision = detail.Revision
			}
			m.replaceProfile(detail.DNSProfile)
			m.Info = fmt.Sprintf("Renamed to %q.", detail.Name)
			m.Phase = DNSPhaseIdle
			m.finishOperation()
		})
	})
}

// DuplicateProfile 复制当前 Profile。
func (m *DNSWorkbenchModel) DuplicateProfile() {
	if m.busy() || m.Admin == nil || m.SelectedID == "" {
		return
	}
	profileID := m.SelectedID
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Duplicating…"
	m.Problem = nil
	m.runAsync(func() {
		detail, err := m.Admin.DuplicateDNSProfile(ctx, profileID)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				m.setError("duplicate_profile", err)
				return
			}
			m.drafts[detail.ID] = &dnsDraft{content: detail.Content, savedContent: detail.Content, revision: detail.Revision}
			m.replaceProfile(detail.DNSProfile)
			m.presentDraft(detail.ID, m.drafts[detail.ID])
			m.Info = fmt.Sprintf("Created %q.", detail.Name)
			m.Phase = DNSPhaseIdle
			m.finishOperation()
		})
	})
}

// ToggleProfileEnabled 切换当前 Profile 的启用标记。
func (m *DNSWorkbenchModel) ToggleProfileEnabled() {
	if m.busy() || m.Admin == nil || m.SelectedID == "" {
		return
	}
	profile := m.selectedProfile()
	if profile == nil {
		return
	}
	profileID := profile.ID
	enabled := !profile.Enabled
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Updating…"
	m.Problem = nil
	m.runAsync(func() {
		detail, err := m.Admin.SetDNSProfileEnabled(ctx, profileID, enabled)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				m.setError("set_enabled", err)
				return
			}
			// 启停同样会更新修订号：不同步的话之后保存必然 stale。
			if draft := m.drafts[profileID]; draft != nil {
				draft.revision = detail.Revision
			}
			m.replaceProfile(detail.DNSProfile)
			m.Info = fmt.Sprintf("%q is now %s.", detail.Name, dnsProfileUseLabel(detail.Enabled))
			m.Phase = DNSPhaseIdle
			m.finishOperation()
			// 启停与保存一样改变规则集：立刻重载（并随之刷新系统 DNS
			// 缓存），不要等文件监视器的轮询间隔。
			if m.OnProfileSaved != nil {
				m.OnProfileSaved()
			}
		})
	})
}

// RequestDeleteProfile 打开删除确认。
func (m *DNSWorkbenchModel) RequestDeleteProfile() {
	if m.busy() || m.Admin == nil || m.SelectedID == "" {
		return
	}
	m.PendingDelete = m.SelectedID
	m.Problem = nil
}

// CancelDeleteProfile 关闭删除确认。
func (m *DNSWorkbenchModel) CancelDeleteProfile() {
	m.PendingDelete = ""
}

// ConfirmDeleteProfile 删除 Profile 并清掉它的草稿。
func (m *DNSWorkbenchModel) ConfirmDeleteProfile() {
	if m.PendingDelete == "" || m.busy() || m.Admin == nil {
		return
	}
	profileID := m.PendingDelete
	name := m.profileName(profileID)
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Deleting…"
	m.Problem = nil
	m.runAsync(func() {
		err := m.Admin.DeleteDNSProfile(ctx, profileID)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			if err != nil {
				m.setError("delete_profile", err)
				return
			}
			m.PendingDelete = ""
			delete(m.drafts, profileID)
			m.removeProfile(profileID)
			m.Info = fmt.Sprintf("Deleted %q.", name)
			if m.SelectedID == profileID {
				m.SelectedID = ""
				if len(m.Profiles) > 0 {
					m.switchToProfile(m.Profiles[0].ID)
				} else {
					m.Editor.Buffer.Reset("")
				}
			}
			m.Phase = DNSPhaseIdle
			m.finishOperation()
		})
	})
}

func (m *DNSWorkbenchModel) removeProfile(profileID string) {
	kept := make([]app.DNSProfile, 0, len(m.Profiles))
	for _, profile := range m.Profiles {
		if profile.ID != profileID {
			kept = append(kept, profile)
		}
	}
	m.Profiles = kept
}

// ExportProfile 让用户选目录，把当前 Profile 导出成 .dns 文件。
func (m *DNSWorkbenchModel) ExportProfile() {
	if m.busy() || m.Admin == nil || m.Picker == nil || m.SelectedID == "" {
		return
	}
	profileID := m.SelectedID
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Exporting…"
	m.Problem = nil
	m.runAsync(func() {
		dir, err := m.Picker.PickDirectory(ctx, app.DirectoryOptions{
			Title:       "Export DNS Profile",
			ButtonLabel: "Export Here",
			Message:     "Choose the folder to write the .dns file into",
		})
		if err != nil {
			if errors.Is(err, app.ErrPickerCancelled) {
				m.dispatch(func() {
					if m.current(id) {
						m.Phase = DNSPhaseIdle
						m.finishOperation()
					}
				})
				return
			}
			m.dispatchError(id, "export_profile", err)
			return
		}
		path, err := m.Admin.ExportDNSProfile(ctx, profileID, dir)
		if err != nil {
			m.dispatchError(id, "export_profile", err)
			return
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			m.Info = "Exported to " + path
			m.Phase = DNSPhaseIdle
			m.finishOperation()
		})
	})
}

// ImportFromDirectory 让用户选目录，导入其中的 .dns 文件并逐项回报
// 结果（成功、跳过与失败原因）。
func (m *DNSWorkbenchModel) ImportFromDirectory() {
	if m.busy() || m.Admin == nil || m.Picker == nil {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Importing…"
	m.Problem = nil
	m.runAsync(func() {
		dir, err := m.Picker.PickDirectory(ctx, app.DirectoryOptions{
			Title:       "Import DNS Profiles",
			ButtonLabel: "Choose Folder",
			Message:     "Choose the folder that contains .dns files",
		})
		if err != nil {
			if errors.Is(err, app.ErrPickerCancelled) {
				m.dispatch(func() {
					if m.current(id) {
						m.Phase = DNSPhaseIdle
						m.finishOperation()
					}
				})
				return
			}
			m.dispatchError(id, "import_profiles", err)
			return
		}
		paths, err := dnsFilesInDir(dir)
		if err != nil {
			m.dispatchError(id, "import_profiles", err)
			return
		}
		results := make([]app.ProfileImportResult, 0, len(paths))
		for _, path := range paths {
			result, importErr := m.Admin.ImportDNSProfileFile(ctx, path)
			if importErr != nil && result.Status != app.ProfileImportSkipped {
				result.Reason = importErr.Error()
			}
			results = append(results, result)
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			m.ImportResults = results
			m.Phase = DNSPhaseIdle
			m.finishOperation()
			if len(results) == 0 {
				m.Info = "No .dns files found in " + dir
				return
			}
			m.Load()
		})
	})
}

// dnsFilesInDir 列出一个目录里的 .dns 文件（按名称排序）。
func dnsFilesInDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".dns") {
			continue
		}
		out = append(out, filepath.Join(dir, entry.Name()))
	}
	sort.Strings(out)
	return out, nil
}

// --- 辅助 ---

func (m *DNSWorkbenchModel) selectedProfile() *app.DNSProfile {
	for i := range m.Profiles {
		if m.Profiles[i].ID == m.SelectedID {
			return &m.Profiles[i]
		}
	}
	return nil
}

func (m *DNSWorkbenchModel) selectedProfileName() string {
	if profile := m.selectedProfile(); profile != nil {
		return profile.Name
	}
	return ""
}

func (m *DNSWorkbenchModel) profileName(profileID string) string {
	for _, profile := range m.Profiles {
		if profile.ID == profileID {
			return profile.Name
		}
	}
	return ""
}

// dnsProfileUseLabel 把“是否在用”翻译成可读文案。
//
// 不用“启用/停用”：那是存储层的说法，用户关心的是“这个 Profile 的规则
// 现在管不管用”。
func dnsProfileUseLabel(inUse bool) string {
	if inUse {
		return "in use"
	}
	return "not in use"
}

func (m *DNSWorkbenchModel) busy() bool {
	switch m.Phase {
	case DNSPhaseLoading, DNSPhaseSaving, DNSPhaseOperating:
		return true
	default:
		return false
	}
}

func (m *DNSWorkbenchModel) beginOperation() (uint64, context.Context) {
	if m.cancel != nil {
		m.cancel()
	}
	m.operation++
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	return m.operation, ctx
}

func (m *DNSWorkbenchModel) current(id uint64) bool {
	return !m.closed.Load() && id == m.operation
}

func (m *DNSWorkbenchModel) runAsync(fn func()) {
	if m.closed.Load() {
		return
	}
	m.Async(fn)
}

func (m *DNSWorkbenchModel) dispatch(fn func()) {
	if m.closed.Load() {
		return
	}
	m.Dispatch(fn)
}

func (m *DNSWorkbenchModel) dispatchError(id uint64, operation string, err error) {
	m.dispatch(func() {
		if m.current(id) {
			m.setError(operation, err)
		}
	})
}

func (m *DNSWorkbenchModel) setError(operation string, err error) {
	m.setProblem(classifyUIError(operation, err))
	m.Phase = DNSPhaseIdle
	m.finishOperation()
}

func (m *DNSWorkbenchModel) finishOperation() {
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
}

// Close 关闭模型：不再接受 worker 结果。
func (m *DNSWorkbenchModel) Close() error {
	m.closed.Store(true)
	m.operation++
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	return nil
}
