package dnsstatus

// DisplayState 是展示层给用户的稳定状态。
//
// 底层判定有八九种（proxy 没了、系统 DNS 被改了、上次没收干净……），
// 全平铺到界面上用户没法归纳。展示层收敛成三种稳定状态：关闭、运行
// 中、需要处理。
//
// 收敛的是**说法**，不是信息：具体是什么情况仍然要能说清楚（见
// Verdict.Title），否则「需要处理」就变成了「有问题但不知道是什么
// 问题」。
type DisplayState string

const (
	// DisplayOff 表示 DNS 模式没开，系统用的是用户自己的 DNS。
	DisplayOff DisplayState = "off"
	// DisplayRunning 表示本地 proxy 在服务，系统 DNS 指向它。
	DisplayRunning DisplayState = "running"
	// DisplayAttention 表示有需要用户处理的事：系统 DNS 不再指向本
	// 应用、proxy 没了、上次没收干净、没有上游可用。
	DisplayAttention DisplayState = "attention"
)

// DisplayFor 把内部状态映射到展示层的稳定状态。
//
// 未覆盖到的状态一律算「需要处理」：把没预料到的情况显示成一切正常，
// 比显示成需要用户看一眼更危险。
func DisplayFor(state State) DisplayState {
	switch state {
	case StateOff:
		return DisplayOff
	case StateStarting, StateRunning:
		return DisplayRunning
	case StateNoUpstream, StateMismatch, StateProxyGone, StateNeedsManualRecovery, StateLeftover:
		return DisplayAttention
	default:
		return DisplayAttention
	}
}
