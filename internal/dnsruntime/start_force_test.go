package dnsruntime

import (
	"context"
	"errors"
	"net/netip"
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
	return dnslifecycle.DNSState{}, errors.New(`system DNS on "Wi-Fi" contains only local resolvers; restore it before starting`)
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
	if err := runtime.Start(context.Background()); err == nil {
		_ = runtime.Stop(context.Background())
		t.Fatal("a plain Start must still refuse a loopback system DNS")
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
