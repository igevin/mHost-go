package desktop

import (
	"errors"
	"strings"
	"testing"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsruntime"
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

// TestHostsProfileSummary 收敛后的 Profile 状态说明。
//
// 界面不再用一串 badge（Saved / Unsaved / Active / Changed outside
// mHost）表达状态，改成一句话：内容存没存、现在生效的是哪一版。
func TestHostsProfileSummary(t *testing.T) {
	cases := []struct {
		name    string
		saved   bool
		applied bool
		want    string
	}{
		{
			name:    "saved and applied",
			saved:   true,
			applied: true,
			want:    "Saved · applied to the system",
		},
		{
			name:    "unsaved while the applied version is in effect",
			saved:   false,
			applied: true,
			want:    "Unsaved changes · the applied version is still in effect",
		},
		{
			name:    "saved but never applied",
			saved:   true,
			applied: false,
			want:    "Saved · not applied to the system yet",
		},
		{
			name:    "unsaved and not applied",
			saved:   false,
			applied: false,
			want:    "Unsaved changes · not applied to the system yet",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := hostsProfileSummary(testCase.saved, testCase.applied)
			if got != testCase.want {
				t.Fatalf("hostsProfileSummary(saved=%v, applied=%v) = %q, want %q",
					testCase.saved, testCase.applied, got, testCase.want)
			}
		})
	}
}

// TestHostsProfileSummarySaysWhichVersionIsInEffect 已应用且有未保存修改
// 时，界面必须说清楚生效的是已保存的那一版。
func TestHostsProfileSummarySaysWhichVersionIsInEffect(t *testing.T) {
	got := hostsProfileSummary(false, true)
	if !strings.Contains(got, "applied version") {
		t.Fatalf("summary %q does not say which version is in effect", got)
	}
}

// TestHostsDriftNotice 系统 hosts 被外部改动时给一句人话提示；没有漂移
// 时不给任何提示（不常驻展示）。
func TestHostsDriftNotice(t *testing.T) {
	if got := hostsDriftNotice(false); got != "" {
		t.Fatalf("hostsDriftNotice(false) = %q, want empty", got)
	}
	got := hostsDriftNotice(true)
	if got == "" {
		t.Fatal("hostsDriftNotice(true) is empty")
	}
	for _, banned := range []string{"Drift", "drift", "managed block", "staged"} {
		if strings.Contains(got, banned) {
			t.Fatalf("drift notice %q contains the internal term %q", got, banned)
		}
	}
}

// TestDNSProfileSummary DNS Profile 的派生说明：已保存 / 正在使用 /
// 未保存修改尚未生效。
func TestDNSProfileSummary(t *testing.T) {
	cases := []struct {
		name  string
		saved bool
		inUse bool
		want  string
	}{
		{name: "saved and in use", saved: true, inUse: true, want: "Saved · in use"},
		{name: "saved but not in use", saved: true, inUse: false, want: "Saved · not in use"},
		{name: "unsaved while in use", saved: false, inUse: true, want: "Unsaved changes · the saved rules are still in effect"},
		{name: "unsaved and not in use", saved: false, inUse: false, want: "Unsaved changes · not in effect yet"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := dnsProfileSummary(testCase.saved, testCase.inUse)
			if got != testCase.want {
				t.Fatalf("dnsProfileSummary(saved=%v, inUse=%v) = %q, want %q",
					testCase.saved, testCase.inUse, got, testCase.want)
			}
		})
	}
}

// newStatusViewModel 造一个只带状态判定的 DNS 模型。
func newStatusViewModel(verdict dnsstatus.Verdict) *DNSWorkbenchModel {
	model := NewDNSWorkbenchModel(nil)
	model.Verdict = verdict
	return model
}

// TestDNSStatusViewGroupsIntoStableStates 展示层只给三种稳定状态。
func TestDNSStatusViewGroupsIntoStableStates(t *testing.T) {
	cases := []struct {
		name      string
		verdict   dnsstatus.Verdict
		wantTitle string
		wantState dnsstatus.DisplayState
	}{
		{
			name: "off",
			verdict: dnsstatus.Verdict{
				State:  dnsstatus.StateOff,
				Title:  "DNS mode is off",
				Detail: "The system uses your own DNS settings.",
			},
			wantTitle: "DNS mode is off",
			wantState: dnsstatus.DisplayOff,
		},
		{
			name: "running",
			verdict: dnsstatus.Verdict{
				State:  dnsstatus.StateRunning,
				Title:  "DNS mode is running",
				Detail: "The domains in your DNS profiles are answered locally.",
			},
			wantTitle: "DNS mode is running",
			wantState: dnsstatus.DisplayRunning,
		},
		{
			name: "needs attention keeps the concrete reason",
			verdict: dnsstatus.Verdict{
				State:  dnsstatus.StateProxyGone,
				Title:  "The DNS proxy is no longer running",
				Detail: "The rules are not being applied any more.",
			},
			wantTitle: "DNS mode needs attention",
			wantState: dnsstatus.DisplayAttention,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			view := newStatusViewModel(testCase.verdict).dnsStatusView()
			if view.Title != testCase.wantTitle {
				t.Fatalf("title = %q, want %q", view.Title, testCase.wantTitle)
			}
			if view.State != testCase.wantState {
				t.Fatalf("state = %q, want %q", view.State, testCase.wantState)
			}
		})
	}
}

// TestDNSStatusViewKeepsTheConcreteReason 稳定状态之外，具体状态仍然要
// 说出来：用户得知道到底是 proxy 没了还是系统 DNS 被改了。
func TestDNSStatusViewKeepsTheConcreteReason(t *testing.T) {
	model := newStatusViewModel(dnsstatus.Verdict{
		State:  dnsstatus.StateProxyGone,
		Title:  "The DNS proxy is no longer running",
		Detail: "The rules are not being applied any more.",
	})
	view := model.dnsStatusView()
	if view.Reason != "The DNS proxy is no longer running" {
		t.Fatalf("reason = %q", view.Reason)
	}
}

// TestDNSStatusViewDoesNotRepeatTheStableTitle 稳定状态标题与具体状态
// 相同时不重复一遍。
func TestDNSStatusViewDoesNotRepeatTheStableTitle(t *testing.T) {
	model := newStatusViewModel(dnsstatus.Verdict{
		State: dnsstatus.StateOff,
		Title: "DNS mode is off",
	})
	view := model.dnsStatusView()
	if view.Reason != "" {
		t.Fatalf("reason = %q, want empty", view.Reason)
	}
}

// TestDNSStatusViewSeparatesWarningFromState 加密 DNS 是「运行中 +
// 警告」：不能因为有警告就说成不健康，也不能把运行状态弄丢。
func TestDNSStatusViewSeparatesWarningFromState(t *testing.T) {
	model := newStatusViewModel(dnsstatus.Verdict{
		State:   dnsstatus.StateRunning,
		Title:   "DNS mode is running",
		Detail:  "The domains in your DNS profiles are answered locally.",
		Warning: true,
	})
	model.Status = dnsruntime.Status{
		Encrypted: dnslifecycle.EncryptedDNSState{Enabled: true},
	}
	view := model.dnsStatusView()
	if view.State != dnsstatus.DisplayRunning {
		t.Fatalf("state = %q, want %q", view.State, dnsstatus.DisplayRunning)
	}
	if len(view.Warnings) == 0 {
		t.Fatal("the encrypted DNS warning is missing")
	}
	if !strings.Contains(view.Warnings[0], "encrypted DNS") {
		t.Fatalf("warning = %q", view.Warnings[0])
	}
}

// TestDNSStatusViewMarksStaleStatus 状态采集失败时必须标记「可能已经
// 过期」，并保留重试入口。
func TestDNSStatusViewMarksStaleStatus(t *testing.T) {
	model := newStatusViewModel(dnsstatus.Verdict{
		State: dnsstatus.StateRunning,
		Title: "DNS mode is running",
	})
	model.statusErr = errors.New("networksetup: timed out")
	view := model.dnsStatusView()
	if !view.Stale {
		t.Fatal("the stale marker is missing")
	}
	if !strings.Contains(view.StaleText, "timed out") {
		t.Fatalf("stale text = %q", view.StaleText)
	}
	if !view.ShowRetry {
		t.Fatal("the retry entry is missing")
	}
}

// TestDNSStatusViewHasNoRetryWhenHealthy 状态正常时不展示刷新入口。
func TestDNSStatusViewHasNoRetryWhenHealthy(t *testing.T) {
	model := newStatusViewModel(dnsstatus.Verdict{
		State: dnsstatus.StateRunning,
		Title: "DNS mode is running",
	})
	view := model.dnsStatusView()
	if view.ShowRetry {
		t.Fatal("the retry entry should not be shown when the status is healthy")
	}
	if view.Stale {
		t.Fatal("the stale marker should not be set when the status is healthy")
	}
}

// TestDNSStatusViewCollectingIsNotAnAlarm 还没采集到第一次状态时是瞬时
// 状态，不能报成“需要处理”。
func TestDNSStatusViewCollectingIsNotAnAlarm(t *testing.T) {
	model := newStatusViewModel(dnsstatus.Verdict{})
	view := model.dnsStatusView()
	if !view.Collecting {
		t.Fatal("the collecting state is missing")
	}
	if view.Title != "Checking the DNS status…" {
		t.Fatalf("title = %q", view.Title)
	}
	if len(view.Actions) != 0 {
		t.Fatalf("actions = %v, want none before the status is known", view.Actions)
	}
}

// TestDNSStatusViewShowsTransientProgress 开启、关闭、恢复期间显示瞬时
// 进度，而不是一个静态状态。
func TestDNSStatusViewShowsTransientProgress(t *testing.T) {
	model := newStatusViewModel(dnsstatus.Verdict{
		State: dnsstatus.StateOff,
		Title: "DNS mode is off",
	})
	model.Phase = DNSPhaseOperating
	model.BusyLabel = "Turning DNS mode on…"
	view := model.dnsStatusView()
	if view.Progress != "Turning DNS mode on…" {
		t.Fatalf("progress = %q", view.Progress)
	}
}

// TestDNSStatusViewExplainsAnUpstreamThatCouldNotBeReRead 上游没能重新读到、
// 沿用的那份可能已经失效时，状态卡要有一条警告行（#136 Review 🟡）。
func TestDNSStatusViewExplainsAnUpstreamThatCouldNotBeReRead(t *testing.T) {
	model := &DNSWorkbenchModel{
		Verdict: dnsstatus.Verdict{State: dnsstatus.StateRunning},
		Status:  dnsruntime.Status{UpstreamNote: "The upstream DNS could not be re-read; still using the one read earlier, which may be out of date."},
	}
	view := model.dnsStatusView()
	found := false
	for _, warning := range view.Warnings {
		if strings.Contains(warning, "could not be re-read") {
			found = true
		}
	}
	if !found {
		t.Fatalf("warnings = %v, want a line about the upstream that could not be re-read", view.Warnings)
	}
	if light := dnsLightState(view); light != lightWarning {
		t.Fatalf("light = %v, want a warning light", light)
	}
}
