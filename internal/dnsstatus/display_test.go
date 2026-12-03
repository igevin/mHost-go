package dnsstatus

import "testing"

// TestDisplayFor 把内部状态映射到展示层的三种稳定状态。
//
// 展示层只给用户三种稳定状态（关闭 / 运行中 / 需要处理），但底层判定
// 不动：具体是什么状态仍然要能说出来，不能把「需要处理」压成一个笼统
// 的「有问题」。
func TestDisplayFor(t *testing.T) {
	cases := []struct {
		name  string
		state State
		want  DisplayState
	}{
		{name: "off", state: StateOff, want: DisplayOff},
		{name: "starting is a running state", state: StateStarting, want: DisplayRunning},
		{name: "running", state: StateRunning, want: DisplayRunning},
		{name: "no upstream needs attention", state: StateNoUpstream, want: DisplayAttention},
		{name: "mismatch needs attention", state: StateMismatch, want: DisplayAttention},
		{name: "proxy gone needs attention", state: StateProxyGone, want: DisplayAttention},
		{name: "manual recovery needs attention", state: StateNeedsManualRecovery, want: DisplayAttention},
		{name: "leftover needs attention", state: StateLeftover, want: DisplayAttention},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := DisplayFor(testCase.state); got != testCase.want {
				t.Fatalf("DisplayFor(%q) = %q, want %q", testCase.state, got, testCase.want)
			}
		})
	}
}

// TestDisplayForUnknownStateFallsBackToAttention 未知状态按「需要处理」
// 处理：不能因为没覆盖到就显示成一切正常。
func TestDisplayForUnknownStateFallsBackToAttention(t *testing.T) {
	if got := DisplayFor(State("something_new")); got != DisplayAttention {
		t.Fatalf("DisplayFor(unknown) = %q, want %q", got, DisplayAttention)
	}
}
