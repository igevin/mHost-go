package desktop

import (
	"testing"

	"github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

// 导航状态灯（#93）：Hosts 与 DNS 各有一个，可以同时亮；警告与未知状态
// 不能被绿色掩盖。

// TestHostsLightState Hosts 状态灯三态。
func TestHostsLightState(t *testing.T) {
	cases := []struct {
		name    string
		applied app.AppliedState
		want    lightState
	}{
		{name: "nothing in use", applied: app.AppliedState{}, want: lightMuted},
		{
			name:    "in use",
			applied: app.AppliedState{ProfileID: "dev", ProfileName: "dev"},
			want:    lightHealthy,
		},
		{
			name:    "changed outside",
			applied: app.AppliedState{ProfileID: "dev", ProfileName: "dev", Drifted: true},
			want:    lightWarning,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := hostsLightState(testCase.applied); got != testCase.want {
				t.Fatalf("hostsLightState = %v, want %v", got, testCase.want)
			}
		})
	}
}

// TestDNSLightState DNS 状态灯：关闭、运行、需要注意、状态未知。
func TestDNSLightState(t *testing.T) {
	cases := []struct {
		name string
		view dnsStatusView
		want lightState
	}{
		{
			name: "off",
			view: dnsStatusView{State: dnsstatus.DisplayOff, Title: "DNS mode is off"},
			want: lightMuted,
		},
		{
			name: "running",
			view: dnsStatusView{State: dnsstatus.DisplayRunning, Title: "DNS mode is running"},
			want: lightHealthy,
		},
		{
			name: "needs attention",
			view: dnsStatusView{State: dnsstatus.DisplayAttention, Title: "DNS mode needs attention"},
			want: lightWarning,
		},
		{
			name: "unknown",
			view: dnsStatusView{State: dnsstatus.DisplayOff, Title: "Checking the DNS status…", Collecting: true},
			want: lightMuted,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := dnsLightState(testCase.view); got != testCase.want {
				t.Fatalf("dnsLightState = %v, want %v", got, testCase.want)
			}
		})
	}
}

// TestDNSLightStateIsNotGreenWhenThereIsAWarning 运行中但有警告时不显示
// 健康绿色：绿色意味着“一切正常”，带着警告还亮绿会骗人。
func TestDNSLightStateIsNotGreenWhenThereIsAWarning(t *testing.T) {
	view := dnsStatusView{
		State:    dnsstatus.DisplayRunning,
		Title:    "DNS mode is running",
		Warnings: []string{"The system encrypted DNS is on."},
	}
	if got := dnsLightState(view); got != lightWarning {
		t.Fatalf("dnsLightState = %v, want %v", got, lightWarning)
	}
}

// TestLightTooltip 每个灯态都有话说：颜色之外还要有文字，用户不能只
// 靠颜色分辨。
func TestLightTooltip(t *testing.T) {
	if hostsLightTooltip(lightMuted) == "" || hostsLightTooltip(lightHealthy) == "" || hostsLightTooltip(lightWarning) == "" {
		t.Fatal("the hosts light has no tooltip")
	}
	view := dnsStatusView{State: dnsstatus.DisplayAttention, Title: "DNS mode needs attention", Reason: "The DNS proxy is no longer running"}
	tooltip := dnsLightTooltip(view)
	if tooltip == "" {
		t.Fatal("the dns light has no tooltip")
	}
	if tooltip == hostsLightTooltip(lightWarning) {
		t.Fatalf("the dns tooltip should say what is wrong, got %q", tooltip)
	}
}

// TestModeSecondaryEntries DNS 的二级入口现在只有 Ad Blocking（#109）；
// 仍然不为将来的 Rules 之类摆空占位。
func TestModeSecondaryEntries(t *testing.T) {
	hosts := modeSecondaryEntries(navHosts)
	if len(hosts) == 0 {
		t.Fatal("the hosts mode has no secondary entries")
	}
	labels := map[string]bool{}
	for _, entry := range hosts {
		labels[entry.label] = true
	}
	if !labels["History"] || !labels["System Hosts"] {
		t.Fatalf("hosts secondary entries = %+v", hosts)
	}
	dns := modeSecondaryEntries(navDNS)
	if len(dns) != 1 || dns[0].label != "Ad Blocking" || dns[0].index != navAdBlock {
		t.Fatalf("dns secondary entries = %+v, want only Ad Blocking", dns)
	}
}
