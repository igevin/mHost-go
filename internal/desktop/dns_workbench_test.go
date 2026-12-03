package desktop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/alphaboot"
	"github.com/igevin/mHost-go/internal/app/dnssvc"
	"github.com/igevin/mHost-go/internal/app/hostssvc"
	"github.com/igevin/mHost-go/internal/storage"
)

func newTestDNSWorkbench(t *testing.T) *DNSWorkbenchModel {
	t.Helper()
	service := dnssvc.New(t.TempDir(), storage.NewOSVolume())
	model := NewDNSWorkbenchModel(service)
	model.Admin = service
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }
	return model
}

func TestDNSWorkbenchLoadSelectsFirstProfile(t *testing.T) {
	service := dnssvc.New(t.TempDir(), storage.NewOSVolume())
	if _, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 intranet.example.com\n"); err != nil {
		t.Fatal(err)
	}
	model := NewDNSWorkbenchModel(service)
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }

	model.Load()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if len(model.Profiles) != 1 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
	if model.SelectedID == "" {
		t.Fatal("no profile selected")
	}
	if !strings.Contains(model.Editor.Buffer.String(), "intranet.example.com") {
		t.Fatalf("editor = %q", model.Editor.Buffer.String())
	}
}

func TestDNSWorkbenchEditSaveStoresTheRules(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	if model.Problem != nil {
		t.Fatalf("create problem = %+v", model.Problem)
	}
	if len(model.Profiles) != 1 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()

	model.Editor.Select(0, 0)
	model.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.SyncFromEditor()
	if !model.Modified() {
		t.Fatal("the draft should be modified")
	}
	model.Save()
	if model.Problem != nil {
		t.Fatalf("save problem = %+v", model.Problem)
	}
	if model.Modified() {
		t.Fatal("the draft is still modified after saving")
	}
	if !strings.Contains(model.editorContent(), "vpn.example.com") {
		t.Fatalf("editor = %q", model.editorContent())
	}
}

func TestDNSWorkbenchSaveRejectsBrokenContent(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()

	model.Editor.Select(0, 0)
	model.Editor.Insert("not-an-ip example.com\n")
	model.SyncFromEditor()
	model.Save()
	if model.Problem == nil {
		t.Fatal("saving broken content should be reported")
	}
	if model.Problem.Kind != app.ErrorValidation {
		t.Fatalf("problem = %+v", model.Problem)
	}
}

func TestDNSWorkbenchCreateUsesTheTemplate(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if !strings.Contains(model.editorContent(), "intranet.example.com") {
		t.Fatalf("a new profile should start from the template: %q", model.editorContent())
	}
}

func TestDNSWorkbenchCreateRejectsBlankName(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "  "
	model.ConfirmCreateProfile()
	if model.Problem == nil {
		t.Fatal("a blank name should be rejected")
	}
	if len(model.Profiles) != 0 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
}

func TestDNSWorkbenchToggleEnabled(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)

	model.ToggleProfileEnabled()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if model.Profiles[0].Enabled {
		t.Fatal("the profile should be disabled")
	}
}

func TestDNSWorkbenchRenameProfile(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)

	model.RequestRenameProfile()
	model.renameName = "Home"
	model.ConfirmRenameProfile()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if model.Profiles[0].Name != "Home" {
		t.Fatalf("name = %q", model.Profiles[0].Name)
	}
}

func TestDNSWorkbenchDuplicateProfile(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)

	model.DuplicateProfile()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if len(model.Profiles) != 2 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
}

func TestDNSWorkbenchDeleteProfile(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)

	model.RequestDeleteProfile()
	model.ConfirmDeleteProfile()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if len(model.Profiles) != 0 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
}

func TestDNSWorkbenchDraftSurvivesProfileSwitch(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	model.Editor.Select(0, 0)
	model.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.SyncFromEditor()

	model.RequestCreateProfile()
	model.createName = "Home"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()

	model.SelectProfile(model.Profiles[1].ID)
	model.SyncFromEditor()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	if !strings.Contains(model.editorContent(), "vpn.example.com") {
		t.Fatalf("the draft was lost: %q", model.editorContent())
	}
	if !model.Modified() {
		t.Fatal("the draft should still be modified")
	}
}

func TestDNSDiagnosticsReportsTheBadLine(t *testing.T) {
	buffer := newDNSBuffer("1.2.3.4 good.example.com\n1.2.3.5 bad_domain\n")
	diagnostics := DNSDiagnostics(buffer)
	if len(diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", diagnostics)
	}
	if !strings.Contains(diagnostics[0].Message, "bad_domain") {
		t.Fatalf("message = %q", diagnostics[0].Message)
	}
}

func TestDNSWorkbenchUnsavedDraftsCountEveryProfile(t *testing.T) {
	// 用户可以在 A、B 两个 Profile 上都有未保存的编辑。退出判断必须看
	// 全量：只看当前选中的那个会静默丢掉另一个的编辑。
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	model.Editor.Select(0, 0)
	model.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.SyncFromEditor()

	model.RequestCreateProfile()
	model.createName = "Home"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[1].ID)
	model.SyncFromEditor()
	model.Editor.Select(0, 0)
	model.Editor.Insert("9.9.9.9 lab.example.com\n")
	model.SyncFromEditor()

	if got := model.UnsavedDraftCount(); got != 2 {
		t.Fatalf("unsaved drafts = %d, want 2", got)
	}
	if !model.HasUnsavedDrafts() {
		t.Fatal("HasUnsavedDrafts() should be true")
	}
}

func TestDNSWorkbenchSaveAllAsyncSavesEveryDraft(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	model.Editor.Select(0, 0)
	model.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.SyncFromEditor()

	model.RequestCreateProfile()
	model.createName = "Home"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[1].ID)
	model.SyncFromEditor()
	model.Editor.Select(0, 0)
	model.Editor.Insert("9.9.9.9 lab.example.com\n")
	model.SyncFromEditor()

	done := false
	model.SaveAllAsync(func(err error) {
		if err != nil {
			t.Errorf("SaveAllAsync: %v", err)
		}
		done = true
	})
	if !done {
		t.Fatal("the completion callback was not called")
	}
	if model.HasUnsavedDrafts() {
		t.Fatalf("drafts are still unsaved: %d", model.UnsavedDraftCount())
	}
}

func TestAlphaQuitIsBlockedByUnsavedDNSDrafts(t *testing.T) {
	// 有未保存的 DNS 草稿时不能静默退出：RequestQuit 必须拦住，并给出
	// 选择框（直接返回 true 会丢掉用户刚写的规则）。
	boot := &alphaboot.Result{DataDir: t.TempDir(), HostsPath: filepath.Join(t.TempDir(), "hosts")}
	boot.DNS = dnssvc.New(boot.DataDir, storage.NewOSVolume())
	model := NewAlphaModel(boot, nil)
	model.Hosts.Async = func(fn func()) { fn() }
	model.Hosts.Dispatch = func(fn func()) { fn() }
	model.DNS.Async = func(fn func()) { fn() }
	model.DNS.Dispatch = func(fn func()) { fn() }

	model.DNS.Load()
	model.DNS.RequestCreateProfile()
	model.DNS.createName = "Office"
	model.DNS.ConfirmCreateProfile()
	model.DNS.SelectProfile(model.DNS.Profiles[0].ID)
	model.DNS.SyncFromEditor()
	model.DNS.Editor.Select(0, 0)
	model.DNS.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.DNS.SyncFromEditor()

	if model.RequestQuit() {
		t.Fatal("quitting must be blocked while a DNS draft is unsaved")
	}
	if !model.quitPrompt {
		t.Fatal("the quit prompt was not raised")
	}
}

func TestAlphaQuitIsAllowedWhenNothingIsUnsaved(t *testing.T) {
	boot := &alphaboot.Result{DataDir: t.TempDir(), HostsPath: filepath.Join(t.TempDir(), "hosts")}
	boot.DNS = dnssvc.New(boot.DataDir, storage.NewOSVolume())
	model := NewAlphaModel(boot, nil)
	model.Hosts.Async = func(fn func()) { fn() }
	model.Hosts.Dispatch = func(fn func()) { fn() }
	model.DNS.Async = func(fn func()) { fn() }
	model.DNS.Dispatch = func(fn func()) { fn() }
	model.DNS.Load()

	if !model.RequestQuit() {
		t.Fatal("quitting should be allowed when nothing is unsaved")
	}
}

func TestAlphaQuitPromptCoversBothWorkbenches(t *testing.T) {
	// hosts 与 DNS 都有未保存草稿时，提示要同时说清两边：只处理一边会
	// 让另一边的规则被静默丢弃。
	hostsPath := filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(hostsPath, []byte("127.0.0.1 localhost\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	boot := &alphaboot.Result{DataDir: t.TempDir(), HostsPath: hostsPath}
	boot.Service = hostssvc.New(boot.DataDir, boot.HostsPath, filepath.Join(boot.DataDir, "apply-backups"), storage.NewOSVolume())
	if _, err := boot.Service.CreateProfile(context.Background(), "Hosts", "127.0.0.1 a.example.com\n"); err != nil {
		t.Fatal(err)
	}
	boot.DNS = dnssvc.New(boot.DataDir, storage.NewOSVolume())
	model := NewAlphaModel(boot, nil)
	model.Hosts.Async = func(fn func()) { fn() }
	model.Hosts.Dispatch = func(fn func()) { fn() }
	model.DNS.Async = func(fn func()) { fn() }
	model.DNS.Dispatch = func(fn func()) { fn() }

	model.Hosts.Load()
	model.Hosts.SelectProfile(model.Hosts.Profiles[0].ID)
	model.Hosts.SyncFromEditor()
	model.Hosts.Editor.Select(0, 0)
	model.Hosts.Editor.Insert("# draft\n")
	model.Hosts.SyncFromEditor()

	model.DNS.Load()
	model.DNS.RequestCreateProfile()
	model.DNS.createName = "Office"
	model.DNS.ConfirmCreateProfile()
	model.DNS.SelectProfile(model.DNS.Profiles[0].ID)
	model.DNS.SyncFromEditor()
	model.DNS.Editor.Select(0, 0)
	model.DNS.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.DNS.SyncFromEditor()

	if model.RequestQuit() {
		t.Fatal("quitting must be blocked while drafts are unsaved")
	}
	if model.quitPromptHosts == 0 || model.quitPromptDNS == 0 {
		t.Fatalf("the prompt must cover both workbenches: hosts=%d dns=%d", model.quitPromptHosts, model.quitPromptDNS)
	}
	message := model.quitPromptMessage()
	if !strings.Contains(message, "hosts profile") || !strings.Contains(message, "DNS profile") {
		t.Fatalf("message = %q", message)
	}
}

func TestDNSWorkbenchRenameKeepsTheProfileSavable(t *testing.T) {
	// 重命名会更新修订号：草稿里的修订号不同步的话，之后保存必然报
	// stale，用户只会看到“保存一直失败”。
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	model.Editor.Select(0, 0)
	model.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.SyncFromEditor()

	model.RequestRenameProfile()
	model.renameName = "Home"
	model.ConfirmRenameProfile()
	if model.Problem != nil {
		t.Fatalf("rename problem = %+v", model.Problem)
	}

	model.Save()
	if model.Problem != nil {
		t.Fatalf("save after rename: %+v", model.Problem)
	}
	if model.Modified() {
		t.Fatal("the draft is still modified after saving")
	}
}

func TestDNSWorkbenchToggleKeepsTheProfileSavable(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	model.Editor.Select(0, 0)
	model.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.SyncFromEditor()

	model.ToggleProfileEnabled()
	if model.Problem != nil {
		t.Fatalf("toggle problem = %+v", model.Problem)
	}

	model.Save()
	if model.Problem != nil {
		t.Fatalf("save after toggle: %+v", model.Problem)
	}
}

// blockingDNSService 在保存时卡住，用来观察“保存用的内容是什么时候
// 取的”。它把收到的内容报给 entered，然后一直等着 —— 测试不会放行它，
// 这样它不会回调界面线程，也就不会与测试线程抢界面状态。
type blockingDNSService struct {
	app.DNSService
	entered chan string
}

func (s *blockingDNSService) SaveDNSProfile(ctx context.Context, profileID, content string, baseRevision uint64) (app.DNSProfileDetail, error) {
	s.entered <- content
	select {}
}

func TestDNSWorkbenchSaveAllUsesASnapshotOfTheDrafts(t *testing.T) {
	// 保存全部用的必须是调用那一刻的内容快照：工作线程里再遍历草稿表
	// 会和界面线程的写入撞在一起（Go 直接 fatal），而且会把保存过程中
	// 改过的半截文本存进 Profile。
	base := dnssvc.New(t.TempDir(), storage.NewOSVolume())
	service := &blockingDNSService{DNSService: base, entered: make(chan string, 1)}
	model := NewDNSWorkbenchModel(service)
	model.Admin = base
	model.Dispatch = func(fn func()) { fn() }
	// 加载先同步做完：界面状态归界面线程，测试里读它不能与 worker
	// 的回调抢。
	model.Async = func(fn func()) { fn() }
	if _, err := base.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n"); err != nil {
		t.Fatal(err)
	}
	model.Load()
	if len(model.Profiles) == 0 {
		t.Fatal("the profile list did not load")
	}
	// 保存放到工作线程：这一段才是要观察并发的。
	model.Async = func(fn func()) { go fn() }
	model.SelectProfile(model.Profiles[0].ID)
	model.Editor.Buffer.Reset("1.2.3.4 a.example.com\n5.6.7.8 b.example.com\n")
	model.SyncFromEditor()

	go model.SaveAllAsync(func(error) {})
	// 等保存真的开始，拿到它用的那份内容。
	var saved string
	select {
	case saved = <-service.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the save did not start")
	}
	// 保存进行中改草稿：这次保存拿到的必须是改之前的内容。
	model.Editor.Buffer.Reset("9.9.9.9 c.example.com\n")
	model.SyncFromEditor()
	if !strings.Contains(saved, "b.example.com") {
		t.Fatalf("the save did not use the snapshot: %q", saved)
	}
	if strings.Contains(saved, "c.example.com") {
		t.Fatalf("the save picked up a later edit: %q", saved)
	}
}

func TestAlphaHostsSafeQuitGoesThroughTheDNSGate(t *testing.T) {
	// hosts 说“可以安全退出了”时，DNS 侧还有未保存草稿：不能就这么
	// 退出，得先过合并门禁。
	hostsPath := filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(hostsPath, []byte("127.0.0.1 localhost\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	boot := &alphaboot.Result{DataDir: t.TempDir(), HostsPath: hostsPath}
	boot.Service = hostssvc.New(boot.DataDir, boot.HostsPath, filepath.Join(boot.DataDir, "apply-backups"), storage.NewOSVolume())
	if _, err := boot.Service.CreateProfile(context.Background(), "Hosts", "127.0.0.1 a.example.com\n"); err != nil {
		t.Fatal(err)
	}
	boot.DNS = dnssvc.New(boot.DataDir, storage.NewOSVolume())
	model := NewAlphaModel(boot, nil)
	model.Hosts.Async = func(fn func()) { fn() }
	model.Hosts.Dispatch = func(fn func()) { fn() }
	model.DNS.Async = func(fn func()) { fn() }
	model.DNS.Dispatch = func(fn func()) { fn() }

	quit := false
	model.SetOnSafeToQuit(func() { quit = true })

	model.DNS.Load()
	model.DNS.RequestCreateProfile()
	model.DNS.createName = "Office"
	model.DNS.ConfirmCreateProfile()
	model.DNS.SelectProfile(model.DNS.Profiles[0].ID)
	model.DNS.SyncFromEditor()
	model.DNS.Editor.Select(0, 0)
	model.DNS.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.DNS.SyncFromEditor()

	model.Hosts.completeSafeQuit()
	if quit {
		t.Fatal("the app must not quit while a DNS draft is unsaved")
	}
	if !model.quitPrompt {
		t.Fatal("the merged quit prompt was not raised")
	}
}

func TestDNSWorkbenchSaveAllNormalizesTheEditor(t *testing.T) {
	// 服务端保存后会把文本规范化（丢空行、补尾换行）。编辑器必须换成
	// 规范化后的版本：否则草稿基线立刻对不上，界面显示“未保存”，退出
	// 时还会反复弹同一个对话框。
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	model.Editor.Buffer.Reset("1.2.3.4 a.example.com\n\n\n")
	model.SyncFromEditor()

	done := false
	model.SaveAllAsync(func(err error) {
		if err != nil {
			t.Errorf("SaveAllAsync: %v", err)
		}
		done = true
	})
	if !done {
		t.Fatal("the completion callback was not called")
	}
	model.SyncFromEditor()
	if model.Modified() {
		t.Fatalf("the draft is still modified: %q", model.editorContent())
	}
	if model.editorContent() != "1.2.3.4 a.example.com\n" {
		t.Fatalf("editor = %q", model.editorContent())
	}
}

func TestDNSWorkbenchToggleEnabledReloadsRulesImmediately(t *testing.T) {
	// 启停与保存一样改变规则集：必须立刻重载（随之刷新系统 DNS 缓存），
	// 不能等文件监视器的轮询间隔 —— 用户切换启用状态就是想马上看到效果。
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)

	reloads := 0
	model.OnProfileSaved = func() { reloads++ }
	model.ToggleProfileEnabled()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if reloads != 1 {
		t.Fatalf("rule reloads after a toggle = %d, want 1", reloads)
	}
}
