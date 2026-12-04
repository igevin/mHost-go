package desktop

import (
	_ "embed"
	"sync"

	"github.com/egoist/mygo/ui"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

// 导航与品牌呈现（#93）。
//
// 顶级导航只承载 Hosts 与 DNS 两种可并存的模式，各带一个状态灯：两种
// 模式可以同时生效，灯也要能同时亮。History 与 System Hosts 降级成
// Hosts 的二级入口，Data 进应用级入口。

// 页面索引。
const (
	navHosts = iota
	navDNS
	navHistory
	navSystemHosts
	navData
	// navAdBlock 是 DNS 模式的二级入口（#109）：广告屏蔽依赖 DNS 模式，
	// 不是和 Hosts / DNS 并列的第三种模式。
	navAdBlock
)

// lightState 是导航状态灯的状态。
type lightState int

const (
	// lightNone 不亮。
	lightNone lightState = iota
	// lightMuted 是灰：没开、没有生效的、状态未知。
	lightMuted
	// lightHealthy 是绿：正常生效。
	lightHealthy
	// lightWarning 是黄：需要注意（外部改动、需要处理、有警告）。
	lightWarning
)

// statusDotIcon 是导航上的状态灯。
var statusDotIcon = ui.MustParseSVG([]byte(
	`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><circle cx="8" cy="8" r="5"/></svg>`))

// hostsLightState Hosts 的状态灯。
//
// 三态：没有生效的 Profile（灰）、正在生效（绿）、被外部改过（黄）。
func hostsLightState(applied app.AppliedState) lightState {
	if applied.ProfileID == "" {
		return lightMuted
	}
	if applied.Drifted {
		return lightWarning
	}
	return lightHealthy
}

// hostsLightTooltip Hosts 状态灯的说明。
func hostsLightTooltip(state lightState) string {
	switch state {
	case lightHealthy:
		return "A profile is applied to the system hosts file"
	case lightWarning:
		return "The system hosts file was changed outside this app"
	default:
		return "No profile is applied to the system hosts file"
	}
}

// dnsLightState DNS 的状态灯。
//
// 运行中但有警告时不显示绿色：绿色是“健康”的意思，带着警告还亮绿，
// 用户会以为一切正常（加密 DNS 绕过本地 proxy 就是这种状态：规则在
// 生效，但有一部分查询根本不走这里）。
func dnsLightState(view dnsStatusView) lightState {
	switch view.State {
	case dnsstatus.DisplayRunning:
		if len(view.Warnings) > 0 {
			return lightWarning
		}
		return lightHealthy
	case dnsstatus.DisplayAttention:
		return lightWarning
	default:
		// 关闭与状态未知都是灰：靠提示文字区分，不靠颜色编一套含义。
		return lightMuted
	}
}

// dnsLightTooltip DNS 状态灯的说明。
func dnsLightTooltip(view dnsStatusView) string {
	switch {
	case view.Collecting:
		return "The DNS status is not known yet"
	case view.State == dnsstatus.DisplayRunning && len(view.Warnings) > 0:
		return "DNS mode is running with warnings"
	case view.State == dnsstatus.DisplayRunning:
		return "DNS mode is running"
	case view.State == dnsstatus.DisplayAttention:
		if view.Reason != "" {
			return view.Reason
		}
		return "DNS mode needs attention"
	default:
		return "DNS mode is off"
	}
}

// lightColor 把灯态映射成主题颜色。
func lightColor(state lightState, theme *ui.Theme) ui.Color {
	switch state {
	case lightHealthy:
		return theme.Success
	case lightWarning:
		return theme.Warning
	default:
		return theme.TextMuted
	}
}

// appLogoPNG 是应用图标的彩色版本（与 Dock 图标同源）。
//
//go:embed assets/dock-icon.png
var appLogoPNG []byte

var (
	appLogoOnce  sync.Once
	appLogoCache *ui.Bitmap
)

// appLogo 返回应用图标的位图。
//
// 只解码一次：空态与关于面板都要用，重复解码是白花的 CPU。
func appLogo() *ui.Bitmap {
	appLogoOnce.Do(func() {
		bitmap, err := ui.DecodeBitmap(appLogoPNG)
		if err != nil {
			return
		}
		appLogoCache = bitmap
	})
	return appLogoCache
}
