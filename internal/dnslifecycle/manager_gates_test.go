package dnslifecycle

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// VPN / TUN 存在时 DNS 模式打不开（#157）：四道闸门必须能区分，强制接管要
// 有出口，占用者要能说清楚。

// rawCaptureDNS 模拟真实的 NetworkSetup：普通 Capture 遇到「全是本机地址」
// 直接报错，强制接管时才用原样读的那一份。
type rawCaptureDNS struct {
	*fakeDNS
	raw DNSState
}

func (d *rawCaptureDNS) Capture(context.Context) (DNSState, error) {
	return DNSState{}, errors.New(`system DNS on "Wi-Fi" contains only local resolvers; restore it before starting`)
}

func (d *rawCaptureDNS) CaptureIncludingLocal(context.Context) (DNSState, error) {
	return cloneState(d.raw), nil
}

// diagnosingDNS 能报出「谁在抢」。
type diagnosingDNS struct {
	*fakeDNS
	diagnosis Diagnosis
	err       error
}

func (d *diagnosingDNS) Diagnose(context.Context) (Diagnosis, error) {
	return d.diagnosis, d.err
}

func TestManager_StartReportsALoopbackSystemDNSAsATypedError(t *testing.T) {
	dns := &fakeDNS{capture: loopbackDNS, current: loopbackDNS}
	manager, _ := newTestManager(t, dns, &fakeLauncher{})

	err := manager.Start(context.Background())
	if !errors.Is(err, ErrDNSIsLoopback) {
		t.Fatalf("error = %v, want ErrDNSIsLoopback", err)
	}
	if !strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("error = %v, want it to name the address", err)
	}
	if len(dns.setCalls) != 0 {
		t.Fatalf("system DNS was overwritten: %+v", dns.setCalls)
	}
}

func TestManager_StartForceTakesOverALoopbackSystemDNS(t *testing.T) {
	// 用户明确说「仍然接管」：loopback 占用也要有出口（#157）。
	dns := &fakeDNS{capture: loopbackDNS, current: loopbackDNS}
	manager, store := newTestManager(t, dns, &fakeLauncher{})

	if err := manager.StartForce(context.Background()); err != nil {
		t.Fatalf("StartForce(): %v", err)
	}
	if got := dns.snapshot(); !reflect.DeepEqual(got, loopbackDNS) {
		t.Fatalf("current DNS = %+v, want the loopback takeover", got)
	}
	// 恢复记录里记的必须是接管前的样子（也是 loopback），停掉时原样还回去。
	record, err := store.Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if !reflect.DeepEqual(record.Original, loopbackDNS) {
		t.Fatalf("recovery record = %+v, want the pre-takeover state", record.Original)
	}
}

func TestManager_StartForceUsesTheRawCaptureWhenCaptureRejectsLocalResolvers(t *testing.T) {
	dns := &rawCaptureDNS{fakeDNS: &fakeDNS{current: loopbackDNS}, raw: loopbackDNS}
	manager, _ := newTestManager(t, dns, &fakeLauncher{})

	if err := manager.Start(context.Background()); err == nil {
		t.Fatal("a plain Start must still refuse a loopback system DNS")
	}
	if err := manager.StartForce(context.Background()); err != nil {
		t.Fatalf("StartForce(): %v", err)
	}
}

func TestManager_StartReportsPortInUse(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{startErr: errors.New(
		"DNS proxy exited before readiness: listen udp 127.0.0.1:53: bind: address already in use")}
	manager, _ := newTestManager(t, dns, launcher)

	err := manager.Start(context.Background())
	if !errors.Is(err, ErrPortInUse) {
		t.Fatalf("error = %v, want ErrPortInUse", err)
	}
	if !errors.Is(err, ErrProxyStartFailed) {
		t.Fatalf("error = %v, want ErrProxyStartFailed as well", err)
	}
}

func TestManager_StartReportsAProxyFailureThatIsNotAPortConflict(t *testing.T) {
	dns := &fakeDNS{capture: originalDNS, current: originalDNS}
	launcher := &fakeLauncher{startErr: errors.New("authorize DNS proxy: user cancelled")}
	manager, _ := newTestManager(t, dns, launcher)

	err := manager.Start(context.Background())
	if !errors.Is(err, ErrProxyStartFailed) {
		t.Fatalf("error = %v, want ErrProxyStartFailed", err)
	}
	if errors.Is(err, ErrPortInUse) {
		t.Fatalf("error = %v, must not be reported as a port conflict", err)
	}
}

func TestManager_VerifyFailureSaysWhoOverwritesTheSystemDNS(t *testing.T) {
	// 读回验证失败不能静默回滚：要说清「系统 DNS 被谁覆盖、接管未生效」。
	dns := &diagnosingDNS{
		fakeDNS: &fakeDNS{capture: originalDNS, current: originalDNS},
		diagnosis: Diagnosis{
			LoopbackResolvers: []SCUtilResolver{{Nameservers: []string{"127.0.0.1"}, Order: 101200, HasOrder: true}},
			Port53Owners:      []string{"clash (pid 4242)"},
			Port53Checked:     true,
		},
	}
	dns.ignoreSet(true)
	manager, _ := newTestManager(t, dns, &fakeLauncher{})

	err := manager.Start(context.Background())
	if !errors.Is(err, ErrVerifyFailed) {
		t.Fatalf("error = %v, want ErrVerifyFailed", err)
	}
	if !strings.Contains(err.Error(), "clash") {
		t.Fatalf("error = %v, want it to name who holds the system DNS / port 53", err)
	}
	if manager.Running() {
		t.Fatal("manager should not be running after a failed verification")
	}
}

func TestManager_LoopbackGateSaysWhoHoldsIt(t *testing.T) {
	dns := &diagnosingDNS{
		fakeDNS: &fakeDNS{capture: loopbackDNS, current: loopbackDNS},
		diagnosis: Diagnosis{
			LoopbackResolvers: []SCUtilResolver{{Nameservers: []string{"127.0.0.1"}, Order: 101200, HasOrder: true}},
			Port53Owners:      []string{"stash (pid 777)"},
			Port53Checked:     true,
		},
	}
	manager, _ := newTestManager(t, dns, &fakeLauncher{})

	err := manager.Start(context.Background())
	if !errors.Is(err, ErrDNSIsLoopback) {
		t.Fatalf("error = %v, want ErrDNSIsLoopback", err)
	}
	if !strings.Contains(err.Error(), "stash") {
		t.Fatalf("error = %v, want it to name the program holding it", err)
	}
}

func TestManager_StaysQuietWhenTheDiagnosisIsUnavailable(t *testing.T) {
	// 诊断读不到就别说：不能凭空编一个占用者。
	dns := &diagnosingDNS{
		fakeDNS: &fakeDNS{capture: loopbackDNS, current: loopbackDNS},
		err:     errors.New("lsof is not available"),
	}
	manager, _ := newTestManager(t, dns, &fakeLauncher{})

	err := manager.Start(context.Background())
	if !errors.Is(err, ErrDNSIsLoopback) {
		t.Fatalf("error = %v, want ErrDNSIsLoopback", err)
	}
	if strings.Contains(err.Error(), "lsof") {
		t.Fatalf("error = %v, want no diagnosis noise", err)
	}
}

func TestNetworkSetupCaptureIncludingLocalKeepsTheLocalResolver(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
		"networksetup -getdnsservers Wi-Fi":  []byte("127.0.0.1\n"),
	}}
	setup := NewNetworkSetupWithRunner(runner)

	// 普通 Capture 拒绝：那是「别接管」的信号。
	if _, err := setup.Capture(context.Background()); err == nil {
		t.Fatal("Capture() must refuse a system DNS that only has local resolvers")
	}
	// 强制接管要能拿到原样的状态。
	state, err := setup.CaptureIncludingLocal(context.Background())
	if err != nil {
		t.Fatalf("CaptureIncludingLocal(): %v", err)
	}
	if !reflect.DeepEqual(state, loopbackDNS) {
		t.Fatalf("state = %+v, want the loopback state", state)
	}
}

func TestNetworkSetupDiagnoseReadsTheHolders(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"/usr/sbin/scutil --dns": []byte(`resolver #1
  search domain[0] : stash
  nameserver[0] : 127.0.0.1
  flags    : Supplemental, Request A records
  order    : 101200

resolver #2
  nameserver[0] : 192.168.1.1
  order    : 200000
`),
		"/usr/sbin/lsof -nP -i :53": []byte(`COMMAND   PID USER   FD   TYPE             DEVICE SIZE/OFF NODE NAME
clash   4242 alice   25u  IPv4 0x1234567890abcdef      0t0  UDP *:53
mDNSResponder 123 root  12u  IPv4 0xabcdef1234567890      0t0  UDP *:53
`),
	}}
	setup := NewNetworkSetupWithRunner(runner)

	diagnosis, err := setup.Diagnose(context.Background())
	if err != nil {
		t.Fatalf("Diagnose(): %v", err)
	}
	if len(diagnosis.LoopbackResolvers) != 1 {
		t.Fatalf("loopback resolvers = %+v, want the one pointing at 127.0.0.1", diagnosis.LoopbackResolvers)
	}
	if !diagnosis.Port53Checked {
		t.Fatal("the port check must say it really looked")
	}
	if !reflect.DeepEqual(diagnosis.Port53Owners, []string{"clash (pid 4242)", "mDNSResponder (pid 123)"}) {
		t.Fatalf("port 53 owners = %v", diagnosis.Port53Owners)
	}
	if text := diagnosis.Describe(); !strings.Contains(text, "clash") || !strings.Contains(text, "127.0.0.1") {
		t.Fatalf("Describe() = %q, want it to name the holders", text)
	}
}

func TestNetworkSetupDiagnoseSurvivesAMissingLsof(t *testing.T) {
	// lsof 读不到（没装、没权限）时不能当成「没人占」：要说「没查成」。
	runner := &stubRunner{outputs: map[string][]byte{
		"/usr/sbin/scutil --dns": []byte("resolver #1\n  nameserver[0] : 127.0.0.1\n"),
	}}
	setup := NewNetworkSetupWithRunner(runner)

	diagnosis, err := setup.Diagnose(context.Background())
	if err != nil {
		t.Fatalf("Diagnose(): %v", err)
	}
	if diagnosis.Port53Checked {
		t.Fatal("a failed lsof must not claim the port was checked")
	}
	if len(diagnosis.LoopbackResolvers) != 1 {
		t.Fatalf("loopback resolvers = %+v, want the resolver to still be reported", diagnosis.LoopbackResolvers)
	}
}

func TestNetworkSetupCaptureReportsALoopbackSystemDNSAsATypedError(t *testing.T) {
	// 运行时第一步就读 Capture（拿上游兜底）：它必须类型化，否则界面认不出
	// 「系统 DNS 已经被别的程序占着」，给不出「仍然接管」的出路（#157）。
	runner := &stubRunner{outputs: map[string][]byte{
		"route -n get default":               []byte("   interface: en0\n"),
		"networksetup -listallhardwareports": []byte("Hardware Port: Wi-Fi\nDevice: en0\n"),
		"networksetup -getdnsservers Wi-Fi":  []byte("127.0.0.1\n"),
	}}
	setup := NewNetworkSetupWithRunner(runner)

	_, err := setup.Capture(context.Background())
	if !errors.Is(err, ErrDNSIsLoopback) {
		t.Fatalf("error = %v, want ErrDNSIsLoopback", err)
	}
}

func TestSystemDNSIsLocal(t *testing.T) {
	if !SystemDNSIsLocal(loopbackDNS) {
		t.Fatal("a loopback system DNS must be reported as local")
	}
	if SystemDNSIsLocal(originalDNS) {
		t.Fatal("public resolvers must not be reported as local")
	}
	if SystemDNSIsLocal(DNSState{Service: "Wi-Fi", Kind: KindDHCPEmpty}) {
		t.Fatal("an empty system DNS is not local")
	}
}

func TestDiagnosisNeverClaimsPort53IsFree(t *testing.T) {
	// lsof 以普通用户运行时看不到其它用户的 socket：「查过但没看到占用者」
	// 不能说成「端口空闲」。
	diagnosis := Diagnosis{Port53Checked: true}
	if text := diagnosis.Describe(); strings.Contains(text, "free") {
		t.Fatalf("Describe() = %q, want no claim about the port being free", text)
	}
}

func TestDiagnoseErrorMarksAHeldPort53(t *testing.T) {
	source := &diagnosingDNS{
		fakeDNS: &fakeDNS{},
		diagnosis: Diagnosis{
			LoopbackResolvers: []SCUtilResolver{{Nameservers: []string{"127.0.0.1"}}},
			Port53Owners:      []string{"clash (pid 4242)"},
			Port53Checked:     true,
		},
	}
	cause := errors.New("boom")
	err := DiagnoseError(context.Background(), source, cause)
	if !errors.Is(err, cause) {
		t.Fatalf("error = %v, want the original cause to stay reachable", err)
	}
	if !errors.Is(err, ErrPort53Held) {
		t.Fatalf("error = %v, want ErrPort53Held", err)
	}
}

func TestDiagnoseErrorWithoutAHeldPort(t *testing.T) {
	source := &diagnosingDNS{
		fakeDNS:   &fakeDNS{},
		diagnosis: Diagnosis{LoopbackResolvers: []SCUtilResolver{{Nameservers: []string{"127.0.0.1"}}}},
	}
	cause := errors.New("boom")
	err := DiagnoseError(context.Background(), source, cause)
	if errors.Is(err, ErrPort53Held) {
		t.Fatalf("error = %v, must not claim the port is held", err)
	}
	if !strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("error = %v, want the resolver diagnosis", err)
	}
}

func TestDiagnoseErrorKeepsTheErrorWhenTheDiagnosisFails(t *testing.T) {
	source := &diagnosingDNS{fakeDNS: &fakeDNS{}, err: errors.New("lsof is not available")}
	cause := errors.New("boom")
	if err := DiagnoseError(context.Background(), source, cause); err != cause {
		t.Fatalf("error = %v, want the original error untouched", err)
	}
}

func TestPort53HeldIgnoresTheSystemResolver(t *testing.T) {
	// mDNSResponder 常驻在 53 上，用户关不掉它：不能把它算成「占用者」，
	// 否则界面会以「先关掉占着 53 端口的程序」为由撤掉「仍然接管」入口。
	onlySystem := Diagnosis{
		Port53Owners:  []string{"mDNSResponder (pid 123)"},
		Port53Checked: true,
	}
	if onlySystem.Port53Held() {
		t.Fatal("the system resolver alone must not count as a blocker")
	}
	if text := onlySystem.Describe(); !strings.Contains(text, "system resolver") {
		t.Fatalf("Describe() = %q, want it to say only the system resolver holds it", text)
	}
	withBlocker := Diagnosis{
		Port53Owners:  []string{"mDNSResponder (pid 123)", "clash (pid 4242)"},
		Port53Checked: true,
	}
	if !withBlocker.Port53Held() {
		t.Fatal("a real blocker must count")
	}
	if got := withBlocker.Port53Blockers(); !reflect.DeepEqual(got, []string{"clash (pid 4242)"}) {
		t.Fatalf("blockers = %v, want only clash", got)
	}
}

func TestDiagnoseErrorCanIgnoreOurOwnLoopbackResolver(t *testing.T) {
	// 读回验证失败发生在「已经写过 127.0.0.1」之后：那时 scutil 里指向
	// loopback 的解析器就是我们自己，再写成「别的程序占着」会与主提示矛盾。
	source := &diagnosingDNS{
		fakeDNS: &fakeDNS{},
		diagnosis: Diagnosis{
			LoopbackResolvers: []SCUtilResolver{{Nameservers: []string{"127.0.0.1"}}},
			Port53Owners:      []string{"clash (pid 4242)"},
			Port53Checked:     true,
		},
	}
	cause := errors.New("boom")
	err := DiagnoseErrorWith(context.Background(), source, cause, DiagnoseOptions{IgnoreLoopbackResolvers: true})
	if strings.Contains(err.Error(), "system resolvers point at") {
		t.Fatalf("error = %v, want no claim about loopback resolvers", err)
	}
	if !errors.Is(err, ErrPort53Held) {
		t.Fatalf("error = %v, want the port signal to survive", err)
	}
}

func TestParseLsofOwnersIgnoresWarningLines(t *testing.T) {
	// lsof 的告警走 stderr，而命令跑的是 CombinedOutput：把它当成占用者会
	// 得到「port 53 is held by lsof: (pid WARNING:)」，还会让界面撤掉
	// 「仍然接管」入口。
	output := `lsof: WARNING: can't stat() /Volumes/foo: Permission denied
COMMAND   PID USER   FD   TYPE             DEVICE SIZE/OFF NODE NAME
clash   4242 alice   25u  IPv4 0x1234567890abcdef      0t0  UDP *:53
`
	owners := parseLsofOwners(output)
	if !reflect.DeepEqual(owners, []string{"clash (pid 4242)"}) {
		t.Fatalf("owners = %v, want only the real process", owners)
	}
	diagnosis := Diagnosis{Port53Owners: owners, Port53Checked: true}
	if !diagnosis.Port53Held() {
		t.Fatal("a real blocker must still count")
	}

	onlyWarnings := Diagnosis{
		Port53Owners:  parseLsofOwners("lsof: WARNING: can't stat() /Volumes/foo: Permission denied\n"),
		Port53Checked: true,
	}
	if onlyWarnings.Port53Held() {
		t.Fatal("warnings alone must not count as a blocker")
	}
}

// warningRunner 让某一条命令同时返回输出与非零错误（lsof 有告警时的样子）。
type warningRunner struct {
	*stubRunner
	key    string
	output []byte
	err    error
}

func (r *warningRunner) Run(ctx context.Context, name string, arguments ...string) ([]byte, error) {
	key := strings.TrimSpace(name + " " + strings.Join(arguments, " "))
	if key == r.key {
		return r.output, r.err
	}
	return r.stubRunner.Run(ctx, name, arguments...)
}

func TestNetworkSetupDiagnoseReadsOwnersWhenLsofExitsNonZero(t *testing.T) {
	// lsof 出现告警时退出码就是 1：真机上最常见的路径。只在 err == nil 时解析
	// 等于把「谁占着 53」整个丢掉。
	runner := &warningRunner{
		stubRunner: &stubRunner{outputs: map[string][]byte{
			"/usr/sbin/scutil --dns": []byte("resolver #1\n  nameserver[0] : 127.0.0.1\n"),
		}},
		key: "/usr/sbin/lsof -nP -i :53",
		output: []byte(`lsof: WARNING: can't stat() /Volumes/foo: Permission denied
COMMAND   PID USER   FD   TYPE             DEVICE SIZE/OFF NODE NAME
clash   4242 alice   25u  IPv4 0x1234567890abcdef      0t0  UDP *:53
`),
		err: errors.New("exit status 1"),
	}
	setup := NewNetworkSetupWithRunner(runner)

	diagnosis, err := setup.Diagnose(context.Background())
	if err != nil {
		t.Fatalf("Diagnose(): %v", err)
	}
	if !diagnosis.Port53Held() {
		t.Fatalf("diagnosis = %+v, want the real blocker to be reported", diagnosis)
	}
	if !reflect.DeepEqual(diagnosis.Port53Owners, []string{"clash (pid 4242)"}) {
		t.Fatalf("owners = %v, want only the real process", diagnosis.Port53Owners)
	}
}
