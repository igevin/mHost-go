package dnsstatus

import (
	"strings"
	"testing"
)

func TestEvaluateOffWhenNothingIsRunning(t *testing.T) {
	verdict := Evaluate(Snapshot{})
	if verdict.State != StateOff {
		t.Fatalf("state = %q", verdict.State)
	}
	if len(verdict.Actions) != 1 || verdict.Actions[0] != ActionStart {
		t.Fatalf("actions = %v", verdict.Actions)
	}
}

func TestEvaluateRunningWhenTheSystemPointsAtTheLocalResolver(t *testing.T) {
	verdict := Evaluate(Snapshot{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9"},
	})
	if verdict.State != StateRunning {
		t.Fatalf("state = %q", verdict.State)
	}
	if verdict.Warning {
		t.Fatal("a healthy session should not be a warning")
	}
	if len(verdict.Actions) != 1 || verdict.Actions[0] != ActionStop {
		t.Fatalf("actions = %v", verdict.Actions)
	}
}

func TestEvaluateMismatchWhenTheSystemDNSWasChanged(t *testing.T) {
	// 用户手改了系统 DNS：界面不能说“运行中”——规则其实已经不生效。
	verdict := Evaluate(Snapshot{
		Running:       true,
		ProxyAlive:    true,
		SystemServers: []string{"1.1.1.1"},
		LocalServers:  []string{"127.0.0.1"},
	})
	if verdict.State != StateMismatch {
		t.Fatalf("state = %q", verdict.State)
	}
	if !verdict.Warning {
		t.Fatal("a mismatch should be a warning")
	}
}

func TestEvaluateProxyGone(t *testing.T) {
	// proxy 进程没了：规则实际已不生效。
	verdict := Evaluate(Snapshot{
		Running:       true,
		ProxyAlive:    false,
		SystemServers: []string{"127.0.0.1"},
		LocalServers:  []string{"127.0.0.1"},
	})
	if verdict.State != StateProxyGone {
		t.Fatalf("state = %q", verdict.State)
	}
}

func TestEvaluateManualRecoveryWinsOverEverything(t *testing.T) {
	// 上次没收干净：用户可能已经上不了网，这是最该先说的。
	verdict := Evaluate(Snapshot{
		Running:        true,
		ProxyAlive:     true,
		SystemServers:  []string{"127.0.0.1"},
		LocalServers:   []string{"127.0.0.1"},
		ManualRecovery: true,
	})
	if verdict.State != StateNeedsManualRecovery {
		t.Fatalf("state = %q", verdict.State)
	}
	if !verdict.Warning {
		t.Fatal("a manual recovery should be a warning")
	}
}

func TestEvaluateLeftoverAfterACrash(t *testing.T) {
	// 应用崩了，留下没收干净的接管记录。
	verdict := Evaluate(Snapshot{PendingRecovery: true})
	if verdict.State != StateLeftover {
		t.Fatalf("state = %q", verdict.State)
	}
	if len(verdict.Actions) != 1 || verdict.Actions[0] != ActionRestore {
		t.Fatalf("actions = %v", verdict.Actions)
	}
}

func TestEvaluateWarnsAboutEncryptedDNS(t *testing.T) {
	// 系统开着加密 DNS：它可能绕过本地 proxy，规则对加密查询不生效。
	verdict := Evaluate(Snapshot{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9"},
		Encrypted:       true,
	})
	if verdict.State != StateRunning {
		t.Fatalf("state = %q", verdict.State)
	}
	if !verdict.Warning {
		t.Fatal("the encrypted DNS hint should be a warning")
	}
	// 提示文字由界面单独一行给出，判定里不重复一遍。
	if contains(verdict.Detail, "encrypted") {
		t.Fatalf("detail = %q", verdict.Detail)
	}
}

func TestPointsToLocalNeedsBothSides(t *testing.T) {
	if pointsToLocal(nil, []string{"127.0.0.1"}) {
		t.Fatal("an empty system DNS list is not pointing at the local resolver")
	}
	if pointsToLocal([]string{"127.0.0.1"}, nil) {
		t.Fatal("without local servers there is nothing to point at")
	}
	if !pointsToLocal([]string{"127.0.0.1"}, []string{"127.0.0.1"}) {
		t.Fatal("the local resolver should be recognised")
	}
	if pointsToLocal([]string{"127.0.0.1", "1.1.1.1"}, []string{"127.0.0.1"}) {
		t.Fatal("extra system servers mean something else took over")
	}
}

func contains(text, needle string) bool {
	return len(text) >= len(needle) && (text == needle || indexOf(text, needle) >= 0)
}

func indexOf(text, needle string) int {
	for i := 0; i+len(needle) <= len(text); i++ {
		if text[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}

// 上游为空时不能显示“运行中”。
//
// 上游空 = 没有地方转发未命中规则的域名：规则里的域名照常解析，其他
// 域名全部 SERVFAIL。用户看到“运行中”会以为整个网络都正常。
func TestEvaluateReportsAMissingUpstream(t *testing.T) {
	verdict := Evaluate(Snapshot{
		Running:       true,
		ProxyAlive:    true,
		SystemServers: []string{"127.0.0.1"},
		LocalServers:  []string{"127.0.0.1"},
	})
	if verdict.State != StateNoUpstream {
		t.Fatalf("state = %q, want %q", verdict.State, StateNoUpstream)
	}
	if !verdict.Warning {
		t.Fatal("expected the missing upstream to be a warning")
	}
	if verdict.Detail == "" {
		t.Fatal("expected an explanation of what is broken")
	}
}

func TestEvaluateKeepsTheRunningStateWithAnUpstream(t *testing.T) {
	verdict := Evaluate(Snapshot{
		Running:         true,
		ProxyAlive:      true,
		SystemServers:   []string{"127.0.0.1"},
		LocalServers:    []string{"127.0.0.1"},
		UpstreamServers: []string{"9.9.9.9"},
	})
	if verdict.State != StateRunning {
		t.Fatalf("state = %q, want %q", verdict.State, StateRunning)
	}
}

// DNS 模式没开时上游为空是正常的：那时系统 DNS 是用户自己的。
func TestEvaluateDoesNotComplainAboutTheUpstreamWhenOff(t *testing.T) {
	verdict := Evaluate(Snapshot{Running: false})
	if verdict.State != StateOff {
		t.Fatalf("state = %q, want %q", verdict.State, StateOff)
	}
}

// TestDescribeUpstreamTierLastKnown 沿用上一次读到的上游时，来源不能显示成
// 某一层（live / manual / dhcp）：那会让人以为上游是刚刚读到的（#136 Review）。
func TestDescribeUpstreamTierLastKnown(t *testing.T) {
	got := DescribeUpstreamTier("last_known")
	if got == "" {
		t.Fatal("the last known tier must have a readable description")
	}
	if !strings.Contains(got, "could not be re-read") {
		t.Fatalf("description = %q, want it to say the upstream could not be re-read", got)
	}
}
