package desktop

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/dnslifecycle"
)

// 启动失败要能区分，并且给「仍然接管」一个入口（#157）。
//
// 从前四类失败混在一个错误串里，界面只当普通 internal error 展示：报错、
// 开关弹回、用户没有任何出路。VPN / TUN 场景下这就等于「DNS 模式打不开」。

func TestStartFailuresAreDistinguishable(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		message   string
		canForce  bool
		wantEmpty bool
	}{
		{
			name:     "system DNS changed outside the app",
			err:      fmt.Errorf("start: %w", dnslifecycle.ErrDNSChangedManually),
			message:  "The system DNS was changed outside mHost.",
			canForce: true,
		},
		{
			name:     "system DNS already points at a local address",
			err:      fmt.Errorf("start: %w", dnslifecycle.ErrDNSIsLoopback),
			message:  "Another program is already using the system DNS.",
			canForce: true,
		},
		{
			name:     "port 53 is taken",
			err:      fmt.Errorf("start: %w", dnslifecycle.ErrPortInUse),
			message:  "Port 53 is already in use, so the DNS proxy could not start.",
			canForce: false,
		},
		{
			name:     "the proxy could not be started for another reason",
			err:      fmt.Errorf("start: %w", dnslifecycle.ErrProxyStartFailed),
			message:  "The DNS proxy could not be started.",
			canForce: false,
		},
		{
			// 强制接管不绕过写回验证：被别的程序持续覆盖时再点一次只会得到
			// 同样的失败，所以不给入口。
			name:     "read-back verification failed",
			err:      fmt.Errorf("start: %w", dnslifecycle.ErrVerifyFailed),
			message:  "The system DNS could not be pointed at this app, so DNS mode is not in effect.",
			canForce: false,
		},
		{
			name:     "another instance is already in control",
			err:      fmt.Errorf("start: %w", dnslifecycle.ErrAnotherInstanceRunning),
			message:  "Another mHost is already controlling the system DNS.",
			canForce: false,
		},
		{
			name:      "anything else falls back to the generic classification",
			err:       errors.New("boom"),
			wantEmpty: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			failure := classifyStartError(test.err)
			if test.wantEmpty {
				if failure.message != "" {
					t.Fatalf("message = %q, want the generic fallback", failure.message)
				}
				return
			}
			if failure.message != test.message {
				t.Fatalf("message = %q, want %q", failure.message, test.message)
			}
			if failure.canForce != test.canForce {
				t.Fatalf("canForce = %v, want %v", failure.canForce, test.canForce)
			}
		})
	}
}

func TestStartFailureOffersToTakeOverAnyway(t *testing.T) {
	runtime := newFakeDNSRuntime()
	runtime.startErr = fmt.Errorf("start: %w", dnslifecycle.ErrDNSChangedManually)
	harness := newDNSWorkbenchWithRuntime(runtime)

	harness.model.StartDNSMode()
	harness.waitFor(func() bool { return harness.model.Problem != nil })
	if !harness.model.ProblemCanForce {
		t.Fatal("a manual change must offer the take-over-anyway entry")
	}
	if harness.model.Problem.Message != "The system DNS was changed outside mHost." {
		t.Fatalf("message = %q", harness.model.Problem.Message)
	}
	if runtime.started {
		t.Fatal("the plain start must not have been retried")
	}

	harness.model.StartDNSModeForce()
	harness.waitFor(func() bool { return runtime.forceStarted })
	if runtime.forceErr != nil {
		t.Fatalf("StartForce(): %v", runtime.forceErr)
	}
}

func TestPortConflictDoesNotOfferToTakeOverAnyway(t *testing.T) {
	// 强制接管绕不过 53 端口被占：给一个「仍然接管」按钮只会让用户再撞一次。
	runtime := newFakeDNSRuntime()
	runtime.startErr = fmt.Errorf("start: %w", dnslifecycle.ErrPortInUse)
	harness := newDNSWorkbenchWithRuntime(runtime)

	harness.model.StartDNSMode()
	harness.waitFor(func() bool { return harness.model.Problem != nil })
	if harness.model.ProblemCanForce {
		t.Fatal("a port conflict must not offer the take-over-anyway entry")
	}
}

func TestSuccessfulStartClearsTheForceOffer(t *testing.T) {
	runtime := newFakeDNSRuntime()
	harness := newDNSWorkbenchWithRuntime(runtime)
	harness.model.ProblemCanForce = true

	harness.model.StartDNSMode()
	harness.waitFor(func() bool { return runtime.started })
	if harness.model.ProblemCanForce {
		t.Fatal("a successful start must clear the take-over-anyway offer")
	}
}

var _ DNSRuntime = (*fakeDNSRuntime)(nil)

func TestAnotherFailureClearsTheTakeOverAnywayOffer(t *testing.T) {
	// 「仍然接管」只属于开启 DNS 模式这一条路径：换成别的问题之后不能还挂着
	// 那个按钮 —— 点下去会直接强制接管系统 DNS。
	model := NewDNSWorkbenchModel(nil)
	model.ProblemCanForce = true

	model.setError("save_profile", errors.New("boom"))
	if model.Problem == nil {
		t.Fatal("the problem should have been set")
	}
	if model.ProblemCanForce {
		t.Fatal("setError must clear the take-over-anyway offer")
	}

	model.ProblemCanForce = true
	model.SetProblem(&app.UIError{Kind: app.ErrorInternal, Message: "something else"})
	if model.ProblemCanForce {
		t.Fatal("SetProblem must clear the take-over-anyway offer")
	}
}

func TestTakeOverAnywayIsNotOfferedWhenPort53IsHeld(t *testing.T) {
	// TUN 通常也占着 53 端口：强制接管只会再撞一次墙。诊断里已经点名是谁，
	// 直接告诉用户先关掉它。
	err := fmt.Errorf("start: %w (%w: the system resolvers point at 127.0.0.1; port 53 is held by clash (pid 4242))",
		dnslifecycle.ErrDNSIsLoopback, dnslifecycle.ErrPort53Held)
	failure := classifyStartError(err)
	if failure.canForce {
		t.Fatal("a held port 53 must not offer the take-over-anyway entry")
	}
	if !strings.Contains(failure.message, "port 53") {
		t.Fatalf("message = %q, want it to say what to close first", failure.message)
	}
}

func TestDNSNotificationCarriesTheTakeOverAnywayAction(t *testing.T) {
	// 发布版走壳层托管，页面横幅不画：出路必须在通知位上。
	model := NewDNSWorkbenchModel(nil)
	model.Problem = &app.UIError{Kind: app.ErrorInternal, Message: "Another program is already using the system DNS."}
	model.ProblemCanForce = true

	items := model.Notifications()
	if len(items) == 0 {
		t.Fatal("the problem should be exposed as a notification")
	}
	if items[0].ActionLabel != "Take Over Anyway" || items[0].Action == nil {
		t.Fatalf("notification = %+v, want a take-over-anyway action", items[0])
	}

	model.ProblemCanForce = false
	items = model.Notifications()
	if items[0].ActionLabel != "" || items[0].Action != nil {
		t.Fatalf("notification = %+v, want no action without the offer", items[0])
	}
}

func TestTakeOverAnywaySurvivesADiagnosisWordingChange(t *testing.T) {
	// 判定不能靠匹配渲染出来的句子：措辞改了也照样成立。
	err := fmt.Errorf("start: %w (something completely different about port fifty-three)",
		dnslifecycle.ErrDNSIsLoopback)
	if failure := classifyStartError(err); !failure.canForce {
		t.Fatal("without the structured signal the offer must stay")
	}
}
