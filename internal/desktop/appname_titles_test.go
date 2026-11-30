package desktop

import (
	"strings"
	"testing"

	"github.com/igevin/mHost-go/internal/app/appname"
)

// 窗口标题与托盘文案都跟着应用名走：应用叫 mHost-go，标题里却写着
// mHost，用户会以为是两个不同的软件。这些断言盯着它们不漂移。
func TestHostsWorkbenchTitleUsesAppName(t *testing.T) {
	model := &HostsWorkbenchModel{}
	title := model.Title()
	if !strings.HasPrefix(title, appname.Name) {
		t.Fatalf("title = %q, want it to start with %q", title, appname.Name)
	}
}

func TestWindowTitleFallsBackToAppName(t *testing.T) {
	if got := windowTitle(nil); got != appname.Name {
		t.Fatalf("windowTitle(nil) = %q, want %q", got, appname.Name)
	}
}

func TestTrayOpenLabelUsesAppName(t *testing.T) {
	if got := trayOpenLabel(); got != "Open "+appname.Name {
		t.Fatalf("trayOpenLabel() = %q, want %q", got, "Open "+appname.Name)
	}
}
