package dnsruntime

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsrule"
)

// 强制接管要有出口（#157）：系统 DNS 已经是 loopback 时普通 Capture 会直接
// 报错，默认路径因此卡死；用户确认「仍然接管」之后必须能走通。

// localOnlySystemDNS 模拟真实的 NetworkSetup：普通 Capture 拒绝「全是本机
// 地址」，原样读的那一份才拿得到。
type localOnlySystemDNS struct {
	mu      sync.Mutex
	current dnslifecycle.DNSState
}

func (s *localOnlySystemDNS) Capture(context.Context) (dnslifecycle.DNSState, error) {
	// 与真实的 NetworkSetup 一致：类型化的 ErrDNSIsLoopback —— 界面靠它给出
	// 「仍然接管」的出路（#157）。
	return dnslifecycle.DNSState{}, fmt.Errorf(
		"%w: system DNS on %q contains only local resolvers; restore it before starting",
		dnslifecycle.ErrDNSIsLoopback, "Wi-Fi")
}

func (s *localOnlySystemDNS) CaptureIncludingLocal(context.Context) (dnslifecycle.DNSState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current, nil
}

func (s *localOnlySystemDNS) Set(_ context.Context, state dnslifecycle.DNSState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = state
	return nil
}

func (s *localOnlySystemDNS) Current(_ context.Context, service string) (dnslifecycle.DNSState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.current
	state.Service = service
	return state, nil
}

func newLocalOnlyRuntime(t *testing.T) *Runtime {
	t.Helper()
	system := &localOnlySystemDNS{
		current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"127.0.0.1"}},
	}
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: &stubUpstreamSource{servers: []string{"1.1.1.1"}},
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:   "127.0.0.1:0",
		// 有规则：安全闸（没有上游且没有规则就不接管）不该成为这里的变量。
		Rules: dnsrule.NewRuleSet("v1", []dnsrule.Rule{{
			ID:      "r1",
			Pattern: dnsrule.Pattern{Kind: dnsrule.KindExact, Domain: "local.test"},
			IP:      netip.MustParseAddr("192.0.2.53"),
		}}),
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	return runtime
}

func TestStartRefusesALoopbackSystemDNS(t *testing.T) {
	runtime := newLocalOnlyRuntime(t)
	err := runtime.Start(context.Background())
	if err == nil {
		_ = runtime.Stop(context.Background())
		t.Fatal("a plain Start must still refuse a loopback system DNS")
	}
	// 必须一路类型化到界面：运行时第一步读 Capture 就失败，不类型化的话
	// classifyStartError 认不出来，用户拿不到「仍然接管」。
	if !errors.Is(err, dnslifecycle.ErrDNSIsLoopback) {
		t.Fatalf("error = %v, want it to wrap ErrDNSIsLoopback", err)
	}
	if runtime.Running() {
		t.Fatal("the runtime must not be running after a refused start")
	}
}

func TestStartForceTakesOverALoopbackSystemDNS(t *testing.T) {
	runtime := newLocalOnlyRuntime(t)
	if err := runtime.StartForce(context.Background()); err != nil {
		t.Fatalf("StartForce(): %v", err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	if !runtime.Running() {
		t.Fatal("the runtime should be running after a forced start")
	}
}

func TestNormalizeForcedCaptureTreatsALocalSystemDNSAsDHCP(t *testing.T) {
	// 强制接管拿到的全是本机地址时不能当上游（自己问自己），也不能因此把
	// DHCP 层关掉 —— 那样接管之后一个上游都没有。
	local := dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"127.0.0.1"}}
	if got := normalizeForcedCapture(local); got.Kind != dnslifecycle.KindDHCPEmpty || len(got.Servers) != 0 {
		t.Fatalf("state = %+v, want an empty DHCP state", got)
	}
	remote := dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"1.1.1.1"}}
	if got := normalizeForcedCapture(remote); got.Kind != dnslifecycle.KindManual || len(got.Servers) != 1 {
		t.Fatalf("state = %+v, want it untouched", got)
	}
}

// diagnosingLocalSystemDNS 在 localOnlySystemDNS 上加一个现场诊断。
type diagnosingLocalSystemDNS struct {
	*localOnlySystemDNS
	diagnosis dnslifecycle.Diagnosis
}

func (d *diagnosingLocalSystemDNS) Diagnose(context.Context) (dnslifecycle.Diagnosis, error) {
	return d.diagnosis, nil
}

func TestStartFailureCarriesTheDiagnosis(t *testing.T) {
	// TUN 场景下最先失败的是读接管前的系统 DNS：报错里要带着是谁占着，
	// 否则用户只看到「别的程序占着系统 DNS」，不知道该关掉 clash 还是 stash。
	system := &diagnosingLocalSystemDNS{
		localOnlySystemDNS: &localOnlySystemDNS{
			current: dnslifecycle.DNSState{Service: "Wi-Fi", Kind: dnslifecycle.KindManual, Servers: []string{"127.0.0.1"}},
		},
		diagnosis: dnslifecycle.Diagnosis{
			LoopbackResolvers: []dnslifecycle.SCUtilResolver{{Nameservers: []string{"127.0.0.1"}, Order: 101200, HasOrder: true}},
			Port53Owners:      []string{"stash (pid 777)"},
			Port53Checked:     true,
		},
	}
	runtime, err := New(Options{
		Store:          dnslifecycle.NewFileStore(t.TempDir()),
		SystemDNS:      system,
		Launcher:       &stubLauncher{},
		UpstreamSource: &stubUpstreamSource{servers: []string{"1.1.1.1"}},
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		ServerListen:   "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	startErr := runtime.Start(context.Background())
	if startErr == nil {
		_ = runtime.Stop(context.Background())
		t.Fatal("a plain Start must still refuse a loopback system DNS")
	}
	if !errors.Is(startErr, dnslifecycle.ErrDNSIsLoopback) {
		t.Fatalf("error = %v, want it to still wrap ErrDNSIsLoopback", startErr)
	}
	if !strings.Contains(startErr.Error(), "stash") {
		t.Fatalf("error = %v, want it to name who holds the system DNS / port 53", startErr)
	}
}
