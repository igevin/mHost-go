package desktop

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/igevin/mHost-go/internal/app/demo"
	"github.com/igevin/mHost-go/internal/lifecycle"
)

func TestApp_CleanupIsIdempotent(t *testing.T) {
	model := NewWorkbenchModel(demo.NewStorageService(), &stubDirectoryPicker{})
	app := NewApp(model)
	if err := app.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if err := app.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if !model.closed.Load() {
		t.Fatal("cleanup did not close the workbench")
	}
}

func TestApp_CleanupAllowsNilModel(t *testing.T) {
	app := NewApp(nil)
	if err := app.Cleanup(); err != nil {
		t.Fatal(err)
	}
}

func TestApp_QuitCanceledPreservesDeferredWriteQuit(t *testing.T) {
	model := NewWorkbenchModel(demo.NewStorageService(), &stubDirectoryPicker{})
	model.Phase = PhaseWriting
	app := NewApp(model)
	if model.RequestQuit() {
		t.Fatal("writing did not defer quit")
	}
	app.deferredQuit = true
	app.quitting = true
	app.quitCanceled()

	if !model.QuitRequested {
		t.Fatal("framework quit cancellation cleared the deferred write quit")
	}
	if app.deferredQuit || !app.shouldHideOnClose() {
		t.Fatal("deferred quit left window close in the quitting state")
	}
}

func TestApp_CloseHidesOnlyWhenNotQuitting(t *testing.T) {
	app := &App{}
	if !app.shouldHideOnClose() {
		t.Fatal("ordinary close should hide the window")
	}
	app.quitting = true
	if app.shouldHideOnClose() {
		t.Fatal("quit should allow the window to close")
	}
}

func TestApp_CleanupRunsRegisteredStepsOnce(t *testing.T) {
	// 多个退出入口都会调清理：注册的清理步骤只能跑一次。
	model := NewWorkbenchModel(demo.NewStorageService(), &stubDirectoryPicker{})
	app := NewApp(model)
	var calls atomic.Int32
	app.AddCleanupStep(lifecycle.Step{Name: "restore dns", Run: func(context.Context) error {
		calls.Add(1)
		return nil
	}})

	if err := app.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if err := app.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("cleanup step ran %d times, want 1", got)
	}
	if !model.closed.Load() {
		t.Fatal("cleanup did not close the workbench")
	}
}

func TestApp_CleanupKeepsGoingAfterStepFailure(t *testing.T) {
	// 一步失败不能挡住后面的步骤：模型照样要关闭。
	model := NewWorkbenchModel(demo.NewStorageService(), &stubDirectoryPicker{})
	app := NewApp(model)
	app.AddCleanupStep(lifecycle.Step{Name: "restore dns", Run: func(context.Context) error {
		return errors.New("networksetup failed")
	}})

	if err := app.Cleanup(); err == nil {
		t.Fatal("expected the cleanup error")
	}
	if !model.closed.Load() {
		t.Fatal("cleanup did not close the workbench")
	}
}

// recoveringModel 是一份会在启动时收拾残留状态的模型。
type recoveringModel struct {
	AppModel
	recovered atomic.Bool
	err       error
}

func (m *recoveringModel) RecoverOnStartup(context.Context) error {
	m.recovered.Store(true)
	return m.err
}

func TestApp_RecoversLeftoversOnStartup(t *testing.T) {
	// 上一轮崩溃留下的残留状态（系统 DNS 还指着 127.0.0.1）要在启动时
	// 收拾干净，之后才允许开启新的 DNS 会话。
	model := &recoveringModel{AppModel: NewWorkbenchModel(demo.NewStorageService(), &stubDirectoryPicker{})}
	app := NewApp(model)
	app.recoverLeftovers(context.Background())
	if !model.recovered.Load() {
		t.Fatal("startup recovery was not called")
	}
}

func TestApp_CleanupWithoutModel(t *testing.T) {
	app := NewApp(nil)
	app.AddCleanupStep(lifecycle.Step{Name: "restore dns", Run: func(context.Context) error {
		return nil
	}})
	if err := app.Cleanup(); err != nil {
		t.Fatal(err)
	}
}
