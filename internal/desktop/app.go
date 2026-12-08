package desktop

import (
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/appname"
	"github.com/igevin/mHost-go/internal/lifecycle"
)

// AppModel is what App requires of a workbench model. Both the storage
// workbench and the hosts rewrite workbench satisfy it.
type AppModel interface {
	View(c *ui.Context)
	RequestQuit() bool
	CancelQuit()
	Close() error
	SetDispatch(func(func()))
	SetOnSafeToQuit(func())
	SetProblem(*app.UIError)
}

// DNSCleaner 可选接口：模型在退出清理时恢复系统 DNS。
//
// 系统 DNS 是全局副作用：应用退出后必须还回去，否则用户离开应用就
// 上不了网。这条清理挂在统一的退出流程里（所有退出入口都会走）。
type DNSCleaner interface {
	ShutdownDNS(context.Context) error
}

// StartupRecoverer 可选接口：模型在应用启动后收拾上一轮留下的残留状态。
//
// 例如 DNS 模式：上一轮崩溃或被 kill -9 时，系统 DNS 可能还指着
// 127.0.0.1，恢复要在允许用户开启新的 DNS 会话之前完成。
type StartupRecoverer interface {
	RecoverOnStartup(context.Context) error
}

// TitledModel 可选提供窗口标题；App 用它设置窗口与托盘文案。
type TitledModel interface {
	Title() string
}

// windowTitle 返回窗口与托盘用的标题。模型能给出自己的标题就用它的
// （不同阶段的窗口标题不一样），否则退回应用名——窗口标题里写着别的
// 应用名，用户会以为是另一个软件。
func windowTitle(model AppModel) string {
	if titled, ok := model.(TitledModel); ok {
		return titled.Title()
	}
	return appname.Name
}

// trayOpenLabel 是托盘菜单里「打开窗口」那一项的文案。
func trayOpenLabel() string { return "Open " + appname.Name }

type App struct {
	Model    AppModel
	window   *mygo.Window
	tray     *mygo.Tray
	traySync *trayController

	quitting     bool
	deferredQuit bool
	// sessionEnding 表示这是系统登出触发的退出：清理只能尽力，不能等
	// 用户输密码。
	sessionEnding  atomic.Bool
	cleanup        lifecycle.Coordinator
	cleanupStarted atomic.Bool
	closeOnce      sync.Once
	closeErr       error
	// dispatch 把一段代码放到界面线程上执行。
	dispatch func(func())
}

// cleanupTimeout 是退出清理的时间上限。
//
// 清理里可能有提权操作（恢复系统 DNS），但用户已经在等退出了，不能一直
// 挂着。
const cleanupTimeout = 30 * time.Second

// sessionEndingTimeout 是系统登出时的清理时间上限。
//
// 登出时不能再弹授权框让人输密码，只能尽力而为：恢复失败就留着记录，
// 下次启动再恢复。
const sessionEndingTimeout = 3 * time.Second

// dnsRestoreTimeout 是退出时恢复系统 DNS 的宽松上限。
//
// 恢复要走提权通道：授权框要留够时间让人输密码，不能用清理流程那 30 秒
// 的短上限（那会把“人类输密码”的时间算进去）。
const dnsRestoreTimeout = 5 * time.Minute

// startupRecoveryTimeout 是启动恢复的时间上限。
//
// 恢复要走提权通道，可能要等用户输密码，所以给得比较宽；但必须有上限：
// 授权框一直没人管时，启动不能一直挂着。
const startupRecoveryTimeout = 2 * time.Minute

func NewApp(model AppModel) *App {
	return &App{Model: model}
}

// AddCleanupStep 追加一步退出清理。
//
// 所有退出入口（托盘 Quit、Cmd-Q、SIGINT、SIGTERM、系统登出）都走同一套
// 流程，步骤只执行一次。恢复系统 DNS 这类带系统副作用的清理放在这里。
func (a *App) AddCleanupStep(step lifecycle.Step) {
	a.cleanup.Add(step)
}

func (a *App) Run() error {
	mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu},
		{Role: mygo.RoleEditMenu},
		{Role: mygo.RoleWindowMenu},
	}))
	mygo.App.OnBeforeQuit(func(event *mygo.QuitEvent) {
		if a.cleanup.Cleaned() {
			a.quitting = true
			return
		}
		if a.Model != nil && !a.Model.RequestQuit() {
			a.deferredQuit = true
			event.PreventDefault()
			return
		}
		a.quitting = true
		if event.SessionEnding {
			a.sessionEnding.Store(true)
			// 登出：不能再弹授权框，只能尽力恢复，失败就留着记录等下次
			// 启动再恢复。
			if err := a.cleanupWithTimeout(sessionEndingTimeout); err != nil {
				log.Printf("%s: 退出清理失败: %v", appname.Name, err)
			}
			return
		}
		event.PreventDefault()
		a.finishQuit()
	})
	mygo.App.OnQuitCanceled(a.quitCanceled)
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		if !a.cleanup.Cleaned() {
			_ = a.Cleanup()
		}
		if a.tray != nil {
			a.traySync = nil
			a.tray.Destroy()
		}
	})
	mygo.App.OnActivate(func(hasVisibleWindows bool) {
		if !hasVisibleWindows {
			a.showWindow()
		}
	})
	mygo.App.WhenReady(a.ready)
	defer func() {
		_ = a.Cleanup()
	}()
	// SIGINT / SIGTERM 走同一套清理流程，然后退出。
	stopSignals := lifecycle.WatchSignals(context.Background(), &a.cleanup, func() {
		a.finishQuit()
	})
	defer stopSignals()
	return mygo.App.Run()
}

// Cleanup 执行退出清理。
//
// 幂等：所有退出入口都调它，重复调用不会重复执行（比如重复恢复系统 DNS）。
func (a *App) Cleanup() error {
	return a.cleanupWithTimeout(cleanupTimeout)
}

// cleanupWithTimeout 用给定时限执行清理。
//
// 顺序：先跑注册的清理步骤（恢复系统 DNS 之类），再关闭模型。模型关闭
// 通常会顺带停掉 DNS 运行时，恢复步骤必须排在它前面。
func (a *App) cleanupWithTimeout(timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	stepErr := a.cleanup.Cleanup(ctx)
	return errors.Join(stepErr, a.closeModel())
}

// closeModel 关闭模型，只关一次。
func (a *App) closeModel() error {
	a.closeOnce.Do(func() {
		if a.Model != nil {
			a.closeErr = a.Model.Close()
		}
	})
	return a.closeErr
}

func (a *App) finishQuit() {
	if a.cleanupStarted.Swap(true) {
		return
	}
	a.quitting = true
	_ = a.Cleanup()
	go mygo.App.Quit()
}

func (a *App) quitCanceled() {
	a.quitting = false
	if a.deferredQuit {
		a.deferredQuit = false
		return
	}
	if a.Model != nil {
		a.Model.CancelQuit()
	}
}

func (a *App) shouldHideOnClose() bool {
	return !a.quitting
}

// recoverLeftovers 在应用启动后收拾上一轮留下的残留状态。
//
// 恢复要写系统 DNS，走的是提权通道：可能要等用户输密码，不能挡住界面
// 线程，所以放到后台 goroutine 里做，并且带上有界的 ctx（超时按“恢复
// 失败、保留记录”处理）。
func (a *App) recoverLeftovers(ctx context.Context) {
	if a.Model == nil {
		return
	}
	recoverer, ok := a.Model.(StartupRecoverer)
	if !ok {
		return
	}
	go func() {
		recoveryCtx, cancel := context.WithTimeout(ctx, startupRecoveryTimeout)
		defer cancel()
		if err := recoverer.RecoverOnStartup(recoveryCtx); err != nil {
			log.Printf("%s: 启动恢复失败: %v", appname.Name, err)
			a.onUI(func() {
				if a.Model != nil {
					a.Model.SetProblem(classifyUIError("recover_leftovers", err))
				}
			})
		}
	}()
}

// onUI 把一段代码放到界面线程上执行。
func (a *App) onUI(fn func()) {
	if a.dispatch != nil {
		a.dispatch(fn)
		return
	}
	fn()
}

func (a *App) ready() {
	title := windowTitle(a.Model)
	// Dock 图标：打包后的 .app 由 Info.plist 提供，但 `go run` 与 dlv 调试
	// 跑的是裸可执行文件，不在 bundle 里，Dock 只能显示通用占位图。
	// 这里显式设一次，三种启动方式的 Dock 图标就一致了。
	if err := mygo.App.Dock.SetIcon(dockIcon()); err != nil {
		log.Printf("%s: 设置 Dock 图标失败: %v", appname.Name, err)
	}
	a.window = mygo.NewWindow(mygo.WindowOptions{
		Title:  title,
		Width:  1120,
		Height: 760,
		// 品牌主题（#110）在窗口根统一设置：深浅色跟随系统外观，每帧
		// 按当时的 dark 重算，系统切换外观时自动跟上。
		Content: ui.View(func(c *ui.Context) {
			c.SetTheme(mhostTheme(c.Theme().Dark))
			a.Model.View(c)
			a.syncTray()
		}),
	})
	a.window.OnClose(func(event *mygo.CloseEvent) {
		if a.shouldHideOnClose() {
			event.PreventDefault()
			a.window.Hide()
		}
	})
	// 后台结果回到界面线程后顺手同步托盘（#176）：即使主窗口隐藏在托盘中，
	// DNS 状态轮询或启停完成后托盘菜单与 Tooltip 也能实时更新。
	dispatch := func(fn func()) {
		a.window.Update(func() {
			fn()
			a.syncTray()
		})
	}
	a.Model.SetDispatch(dispatch)
	a.dispatch = dispatch
	// 启动恢复要放在 dispatch 就绪之后：恢复失败时要把问题报给界面，
	// 而 a.dispatch 是界面线程的入口，不能在它还没写好时就被后台读到。
	a.recoverLeftovers(context.Background())
	a.Model.SetOnSafeToQuit(a.finishQuit)
	// 模型可选实现“退出时恢复系统 DNS”：注册成清理步骤。
	//
	// 顺序很重要：恢复系统 DNS 要排在关闭模型之前（模型关闭会顺带停掉
	// DNS 运行时，那时已经没有运行时可用了）。
	if cleaner, ok := a.Model.(DNSCleaner); ok {
		a.AddCleanupStep(lifecycle.Step{Name: "restore system dns", Run: func(ctx context.Context) error {
			if a.sessionEnding.Load() {
				// 登出：不能再等用户输密码。root proxy 的 guardian 会在
				// 主人消失后自己把系统 DNS 恢复回去。
				return nil
			}
			// 退出清理的 30 秒上限会把“用户在授权框里输密码”的时间算
			// 进去 —— 提权调用不能这样。给宽松的上限，但仍以调用方为准。
			restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dnsRestoreTimeout)
			defer cancel()
			return cleaner.ShutdownDNS(restoreCtx)
		}})
	}
	// Starter 可选接口：窗口就绪后自动加载（Alpha 产品形态无手动 Load）。
	if starter, ok := a.Model.(interface{ Start() }); ok {
		starter.Start()
	}
	if pickerModel, ok := a.Model.(interface{ DirectoryPicker() app.DirectoryPicker }); ok {
		if picker, ok := pickerModel.DirectoryPicker().(interface{ SetParent(*mygo.Window) }); ok {
			picker.SetParent(a.window)
		}
	}
	tray, err := mygo.NewTray(mygo.TrayOptions{
		Icon:           trayIcon(),
		IconIsTemplate: true,
		ToolTip:        title,
		Menu: mygo.NewMenu([]*mygo.MenuItem{
			{Label: trayOpenLabel(), Click: func(*mygo.MenuItem, *mygo.Window) { a.showWindow() }},
			mygo.Separator(),
			{Role: mygo.RoleQuit},
		}),
	})
	if err != nil {
		a.Model.SetProblem(classifyUIError("create_tray", err))
		return
	}
	a.tray = tray
	a.traySync = newTrayController(tray)
	a.syncTray()
}

// syncTray 把当前模型状态差量同步到托盘菜单与 Tooltip（#176）。
func (a *App) syncTray() {
	if a.traySync == nil || a.Model == nil {
		return
	}
	provider, ok := a.Model.(TrayProvider)
	if !ok {
		return
	}
	actions := provider.TrayActions(a.showWindow)
	// 托盘动作触发后立即同步一次托盘（忙碌禁用态、同步开关状态等），避免在
	// 窗口隐藏时状态滞后或被连续重复点击。
	if fn := actions.SwitchHostsProfile; fn != nil {
		actions.SwitchHostsProfile = func(profileID string) {
			fn(profileID)
			a.syncTray()
		}
	}
	if fn := actions.StartDNS; fn != nil {
		actions.StartDNS = func() {
			fn()
			a.syncTray()
		}
	}
	if fn := actions.StopDNS; fn != nil {
		actions.StopDNS = func() {
			fn()
			a.syncTray()
		}
	}
	if fn := actions.RestoreDNS; fn != nil {
		actions.RestoreDNS = func() {
			fn()
			a.syncTray()
		}
	}
	if fn := actions.ToggleAdBlock; fn != nil {
		actions.ToggleAdBlock = func(enabled bool) {
			fn(enabled)
			a.syncTray()
		}
	}
	a.traySync.Sync(provider.TraySnapshot(), actions)
}

func (a *App) showWindow() {
	if a.window != nil {
		a.window.Show()
		a.window.Focus()
	}
}
