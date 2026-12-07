package dnslifecycle

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var (
	// ErrAnotherInstanceRunning 表示另一个 mHost-go 实例正在接管系统 DNS。
	// 这时不抢、不恢复它的状态，直接报出来。
	ErrAnotherInstanceRunning = errors.New("another mHost-go instance is already controlling the system DNS")
	// ErrDNSChangedManually 表示系统 DNS 与上次记录的不一致。可能是用户
	// 手动改的，也可能是 DHCP 换了服务器。默认不接管，让用户确认。
	ErrDNSChangedManually = errors.New("the system DNS changed outside mHost-go")
	// ErrDNSIsLoopback 表示系统 DNS 已经指向本机地址，而且没有恢复记录：
	// 多半是别的程序（clash / stash 的 TUN）正在接管系统 DNS。
	//
	// 默认不接管；用户明确确认后可以用 StartForce 仍然接管（#157）。
	ErrDNSIsLoopback = errors.New("the system DNS already points to a local address")
	// ErrProxyStartFailed 表示提权 proxy 起不来。
	ErrProxyStartFailed = errors.New("the DNS proxy could not be started")
	// ErrPortInUse 表示 53 端口被别的进程占着，proxy 起不来。
	//
	// 和「授权被取消」「helper 不存在」不是一回事：用户该做的是关掉占端口
	// 的那个程序，而不是重试。
	ErrPortInUse = errors.New("port 53 is already in use")
	// ErrVerifyFailed 表示写入系统 DNS 后读回验证没过。
	ErrVerifyFailed = errors.New("system DNS verification failed")
	// ErrManualRecoveryRequired 表示系统 DNS 没能恢复回去，需要用户手动
	// 处理。
	//
	// 典型场景：恢复写回失败（提权被拒、系统设置被占用），系统 DNS 还指
	// 着 127.0.0.1，用户会完全没有解析能力。这种情况不能静默丢弃：恢复
	// 记录要留着（下次启动还能再试），同时要明确提示用户手动改回去。
	ErrManualRecoveryRequired = errors.New("system DNS could not be restored, manual recovery required")
)

type SystemDNS interface {
	Capture(context.Context) (DNSState, error)
	Set(context.Context, DNSState) error
	Current(context.Context, string) (DNSState, error)
}

type ProxyProcess interface {
	Stop(context.Context) error
	Wait() error
}

type ProxyLauncher interface {
	Start(context.Context) (ProxyProcess, error)
	StopStale(context.Context) error
}

type Manager struct {
	store    Store
	dns      SystemDNS
	launcher ProxyLauncher

	owner        Owner
	processAlive func(int) bool
	inspector    ProcessInspector

	operation sync.Mutex
	mu        sync.Mutex
	process   ProxyProcess
	errors    chan error
}

// manualRecoveryHint 是恢复失败时给用户的指引。
//
// 恢复失败意味着系统 DNS 还指着 127.0.0.1，用户会完全没有解析能力，
// 必须明确告诉他要手动改回去，不能只留一句“恢复失败”。
const manualRecoveryHint = "the system DNS may still point to 127.0.0.1; " +
	"restore it manually in System Settings (Network > Advanced > DNS) or restart mHost-go"

// Option 是 Manager 的可选配置。
type Option func(*Manager)

// WithOwner 设置本实例的标识。默认用当前进程 PID 加一个随机实例 ID。
func WithOwner(owner Owner) Option {
	return func(m *Manager) { m.owner = owner }
}

// WithProcessAlive 覆盖进程存活探测，主要给测试用。
func WithProcessAlive(check func(int) bool) Option {
	return func(m *Manager) { m.processAlive = check }
}

// ProcessInspector 判断某个 PID 是不是本应用的进程。
type ProcessInspector interface {
	// OwnedByApp 判断 pid 是否属于本应用（提权 proxy）。
	OwnedByApp(pid int) bool
}

// WithProcessInspector 设置进程身份校验，主要给测试用。
func WithProcessInspector(inspector ProcessInspector) Option {
	return func(m *Manager) { m.inspector = inspector }
}

func NewManager(store Store, dns SystemDNS, launcher ProxyLauncher, options ...Option) *Manager {
	manager := &Manager{
		store:        store,
		dns:          dns,
		launcher:     launcher,
		owner:        defaultOwner(),
		processAlive: defaultProcessAlive,
		errors:       make(chan error, 1),
	}
	// 身份校验用“应用自身”的可执行路径：owner 记的是应用进程的 PID，
	// 不是 proxy 的 PID，拿 PID 去比 proxy 路径永远不相等，互斥检测会
	// 形同虚设。
	manager.inspector = defaultProcessInspector{}
	for _, option := range options {
		option(manager)
	}
	return manager
}

func (m *Manager) Errors() <-chan error {
	return m.errors
}

func (m *Manager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.process != nil
}

// FlushSystemCache 刷新系统 DNS 缓存（通过正在运行的 root proxy）。
//
// 规则变化后必须做这件事：应用内的缓存会随规则版本作废，但 macOS 的
// mDNSResponder 还按 TTL 留着旧应答（包括“这个域名不存在”的否定应答），
// 系统不来问，应用规则再新也没用。proxy 没在跑时没事可做。
func (m *Manager) FlushSystemCache(ctx context.Context) error {
	m.mu.Lock()
	process := m.process
	m.mu.Unlock()
	if process == nil {
		return nil
	}
	flusher, ok := process.(interface {
		FlushSystemCache(context.Context) error
	})
	if !ok {
		// 测试替身与不支持刷新的实现：没有系统缓存要管。
		return nil
	}
	return flusher.FlushSystemCache(ctx)
}

// Start 接管系统 DNS：启动提权 proxy，把系统 DNS 切到 loopback。
func (m *Manager) Start(ctx context.Context) error {
	return m.start(ctx, false)
}

// StartForce 与 Start 相同，但跳过“系统 DNS 被手动改过”的检查。
//
// 用户在 UI 上确认“仍然接管”时用它：宁可覆盖用户的设置，也不要让
// 接管流程卡住。
func (m *Manager) StartForce(ctx context.Context) error {
	return m.start(ctx, true)
}

func (m *Manager) start(ctx context.Context, force bool) error {
	m.operation.Lock()
	defer m.operation.Unlock()
	if m.Running() {
		return fmt.Errorf("DNS proxy is already running")
	}
	if err := m.ensureExclusive(ctx); err != nil {
		return err
	}
	if err := m.recoverLocked(ctx, false); err != nil {
		return fmt.Errorf("recover previous DNS session: %w", err)
	}
	original, err := m.capture(ctx, force)
	if err != nil {
		return fmt.Errorf("capture original DNS: %w", err)
	}
	if !force {
		// 两道闸门都只挡「默认」路径：用户确认「仍然接管」之后要有出口
		// （#157）。loopback 被占时接管的是同一个地址，真正会被挡住的是
		// proxy 起不来 —— 那一道会报「53 端口被占」并带上占用者。
		if err := checkLocalSystemDNS(original); err != nil {
			return m.withDiagnosis(ctx, err)
		}
		if err := m.checkManualChange(original); err != nil {
			return err
		}
	}
	if err := m.store.Save(RecoveryRecord{Original: original, Owner: m.owner}); err != nil {
		return fmt.Errorf("persist DNS recovery state: %w", err)
	}

	// 启动前先清掉上一轮留下的孤儿 proxy：它还占着 53 端口的话，新 proxy
	// 起不来，用户看到的只是“端口被占用”。这一步不依赖恢复标记 —— 标记
	// 可能在上一轮就清掉了，孤儿进程却还在。
	//
	// 清不掉不算致命：pid 文件里的 PID 可能已经被别的进程复用了，这时
	// 每次都会报“不属于本应用”。此时继续往下走（新 proxy 若真起不来，
	// 会明确报“端口被占用”），总比把 DNS 模式彻底堵死强。
	if err := m.launcher.StopStale(ctx); err != nil {
		m.report(fmt.Errorf("clean up stale DNS proxy: %w", err))
	}
	m.prepareProxyContext()
	process, err := m.launcher.Start(ctx)
	if err != nil {
		staleErr := m.launcher.StopStale(ctx)
		// 恢复成功就清掉标记（恢复本身失败时它会保留标记）。
		recoveryErr := m.restorePendingWithPolicyLocked(ctx, true, false)
		return errors.Join(m.withDiagnosis(ctx, proxyStartError(err)), staleErr, recoveryErr)
	}
	m.mu.Lock()
	m.process = process
	m.mu.Unlock()
	loopback := DNSState{Service: original.Service, Kind: KindManual, Servers: []string{"127.0.0.1"}}
	if err := m.dns.Set(ctx, loopback); err != nil {
		stopErr := process.Stop(context.Background())
		m.mu.Lock()
		m.process = nil
		m.mu.Unlock()
		recoveryErr := m.restorePendingWithPolicyLocked(context.Background(), true, false)
		return errors.Join(fmt.Errorf("point system DNS at proxy: %w", err), stopErr, recoveryErr)
	}
	// 写完必须读回验证：networksetup 报成功不等于系统真的换了 DNS，
	// 验证不过就当没接管成功，回滚掉。
	if err := m.verifyLoopback(ctx, original.Service); err != nil {
		stopErr := process.Stop(context.Background())
		m.mu.Lock()
		m.process = nil
		m.mu.Unlock()
		recoveryErr := m.restorePendingWithPolicyLocked(context.Background(), true, false)
		// 回滚照做（不能把系统 DNS 留在一个没在服务的地址上），但不能静默：
		// 错误里要说清「系统 DNS 被谁覆盖、接管未生效」（#157）。
		return errors.Join(m.withDiagnosisAfterTakeover(ctx, err), stopErr, recoveryErr)
	}
	go m.monitor(process)
	return nil
}

// ownerStatus 说明一条恢复记录归谁。
type ownerStatus int

const (
	// ownerOurs 表示记录是我们自己写的。
	ownerOurs ownerStatus = iota
	// ownerStale 表示记录的主人已经不在了（上次崩溃留下的）。
	ownerStale
	// ownerLive 表示记录的主人还活着，正在服务系统 DNS。
	ownerLive
)

// statusOf 判断恢复记录的归属。
func (m *Manager) statusOf(record RecoveryRecord) ownerStatus {
	owner := record.Owner
	if owner.Instance != "" && owner.Instance == m.owner.Instance {
		return ownerOurs
	}
	// PID 相同就是同一个进程：同一进程里的第二个 Manager 写下的记录也算
	// 自己的，否则它会把自己写的记录当成别人的而拒绝恢复，用户的 DNS 就
	// 一直停在 127.0.0.1。旧进程崩了、PID 被本进程复用时同理。
	if owner.PID > 0 && owner.PID == m.owner.PID {
		return ownerOurs
	}
	if owner.PID <= 0 || !m.processAlive(owner.PID) {
		return ownerStale
	}
	// PID 会被复用：owner 进程早就退了，PID 归了别的程序。只看“PID 还
	// 活着”会把不相干的进程当成另一个实例，既接管不了也恢复不了。
	if m.inspector != nil && !m.inspector.OwnedByApp(owner.PID) {
		return ownerStale
	}
	return ownerLive
}

// prepareProxyContext 把主人 PID 与恢复记录路径交给启动器。
//
// proxy 以 root 运行：主人（应用进程）没了的时候，它可以自己把系统 DNS
// 恢复回去。应用被 kill -9、崩溃或登出时，下一次启动之前系统 DNS 不能
// 一直指着 127.0.0.1。
func (m *Manager) prepareProxyContext() {
	aware, ok := m.launcher.(ProxyContextAware)
	if !ok {
		return
	}
	proxyContext := ProxyContext{
		OwnerPID:      m.owner.PID,
		OwnerInstance: m.owner.Instance,
		OwnerPath:     m.owner.Path,
	}
	if provider, ok := m.store.(RecoveryPathProvider); ok {
		proxyContext.RecoveryFile = provider.RecoveryPath()
	}
	aware.SetProxyContext(proxyContext)
}

// ensureExclusive 检查有没有别的实例正在接管系统 DNS。
//
// 恢复记录还在、且留下记录的那个进程还活着，说明它正在服务：这时既不能
// 抢，也不能把它的状态恢复掉。
func (m *Manager) ensureExclusive(context.Context) error {
	pending, err := m.store.Pending()
	if err != nil {
		return err
	}
	if !pending {
		return nil
	}
	record, err := m.store.Load()
	if err != nil {
		return err
	}
	if m.statusOf(record) == ownerLive {
		return fmt.Errorf("%w: pid %d", ErrAnotherInstanceRunning, record.Owner.PID)
	}
	return nil
}

// checkManualChange 比较当前系统 DNS 与上次记录的，不一致就报出来。
//
// 只比 DNS 服务器，不比网络服务名：用户从 Wi-Fi 换到以太网时，服务名会
// 变，但那不是“手动改了 DNS”，不该拦下接管。
func (m *Manager) checkManualChange(current DNSState) error {
	baseline, ok, err := m.store.LoadBaseline()
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if baseline.Service != current.Service {
		// 换了网络：上次的基线不作数了，重新记一份。
		if err := m.store.SaveBaseline(current); err != nil {
			return fmt.Errorf("save last known DNS: %w", err)
		}
		return nil
	}
	if sameServers(baseline, current) {
		return nil
	}
	return fmt.Errorf("%w: last seen %s, now %s", ErrDNSChangedManually, describeState(baseline), describeState(current))
}

// verifyLoopback 读回系统 DNS，确认真的切到了 127.0.0.1。
func (m *Manager) verifyLoopback(ctx context.Context, service string) error {
	current, err := m.dns.Current(ctx, service)
	if err != nil {
		return fmt.Errorf("%w: read back system DNS: %v", ErrVerifyFailed, err)
	}
	if current.Kind != KindManual || len(current.Servers) != 1 || current.Servers[0] != "127.0.0.1" {
		return fmt.Errorf("%w: system DNS is %s, want 127.0.0.1", ErrVerifyFailed, describeState(current))
	}
	return nil
}

func (m *Manager) Stop(ctx context.Context) error {
	m.operation.Lock()
	defer m.operation.Unlock()
	m.mu.Lock()
	process := m.process
	m.process = nil
	m.mu.Unlock()

	// 先恢复系统 DNS，再停 proxy。
	//
	// 反过来的话，这两步之间应用被 kill -9，就会留下“系统 DNS 还指着
	// 127.0.0.1、proxy 已经死了”的状态：兜底的 guardian 也跟着 proxy
	// 一起死了，用户就没有解析能力了。先恢复的话，中间被打断也只是多留
	// 一个孤儿 proxy（下次启动会清掉），系统 DNS 已经是好的。
	restoreErr := m.restorePendingWithPolicyLocked(ctx, true, false)

	var stopErr error
	if process != nil {
		stopErr = process.Stop(ctx)
		if stopErr != nil {
			stopErr = fmt.Errorf("stop DNS proxy: %w", stopErr)
		}
	}
	return errors.Join(stopErr, restoreErr)
}

func (m *Manager) Recover(ctx context.Context) error {
	m.operation.Lock()
	defer m.operation.Unlock()
	// 互斥检查要在恢复之前：另一个实例还活着时，不能把人家正在服务的
	// 系统 DNS 恢复掉。
	if err := m.ensureExclusive(ctx); err != nil {
		return err
	}
	return m.recoverLocked(ctx, false)
}

// RecoverForce 恢复系统 DNS，跳过互斥检查。
//
// 用户明确要求“把我的 DNS 恢复回去”时用：哪怕看起来还有别的实例在跑，
// 也要把系统 DNS 还给用户。
func (m *Manager) RecoverForce(ctx context.Context) error {
	m.operation.Lock()
	defer m.operation.Unlock()
	return m.recoverLocked(ctx, true)
}

func (m *Manager) recoverLocked(ctx context.Context, force bool) error {
	m.mu.Lock()
	running := m.process != nil
	m.mu.Unlock()
	if running && !force {
		// 已经有会话在跑：不能再恢复。启动恢复是异步的，可能和用户
		// “开启 DNS 模式”撞上 —— 那样会把刚起来的会话的 127.0.0.1 撤掉，
		// 界面却还显示运行中。
		//
		// 强制恢复不受这个限制：用户明确要求“把我的 DNS 还给我”时，
		// 哪怕会话还在跑也要照做。
		return fmt.Errorf("a DNS session is already running")
	}
	pending, err := m.store.Pending()
	if err != nil {
		return err
	}
	if !pending {
		return nil
	}
	// 停不掉残留 proxy 不等于不能恢复系统 DNS：proxy 已经死了而系统 DNS
	// 还指着 127.0.0.1 的话，用户一点解析能力都没有。恢复照做，停进程的
	// 问题单独报出来。
	staleErr := m.launcher.StopStale(ctx)
	restoreErr := m.restorePendingWithPolicyLocked(ctx, true, force)
	if staleErr != nil {
		staleErr = fmt.Errorf("stop stale DNS proxy: %w", staleErr)
	}
	return errors.Join(staleErr, restoreErr)
}

func (m *Manager) monitor(process ProxyProcess) {
	waitErr := process.Wait()
	m.operation.Lock()
	defer m.operation.Unlock()
	m.mu.Lock()
	if m.process != process {
		m.mu.Unlock()
		return
	}
	m.process = nil
	m.mu.Unlock()
	recoveryErr := m.restorePendingLocked(context.Background())
	if waitErr == nil {
		waitErr = errors.New("DNS proxy exited unexpectedly")
	} else {
		waitErr = fmt.Errorf("DNS proxy exited: %w", waitErr)
	}
	m.report(errors.Join(waitErr, recoveryErr))
}

func (m *Manager) restorePendingLocked(ctx context.Context) error {
	return m.restorePendingWithPolicyLocked(ctx, true, false)
}

// restorePendingWithPolicyLocked 恢复系统 DNS 到记录里的原始状态。
//
// force 为真时跳过归属判断（用户明确要求“我的 DNS 还给我”时用）。
func (m *Manager) restorePendingWithPolicyLocked(ctx context.Context, clear bool, force bool) error {
	pending, err := m.store.Pending()
	if err != nil {
		return err
	}
	if !pending {
		return nil
	}
	record, err := m.store.Load()
	if err != nil {
		return fmt.Errorf("load recovery state: %w", err)
	}
	// 记录属于另一个活着的实例时，不能动系统 DNS：那是人家正在服务的
	// 状态。抢回来的话，它的 proxy 还在跑、界面还显示“运行中”，系统 DNS
	// 却已经不是 127.0.0.1，规则会静默失效；而且记录被清掉之后，它之后
	// 也没法正确恢复。
	if !force && m.statusOf(record) == ownerLive {
		return fmt.Errorf("%w: pid %d", ErrAnotherInstanceRunning, record.Owner.PID)
	}
	original := record.Original
	if err := m.dns.Set(ctx, original); err != nil {
		return fmt.Errorf("%w: restore original DNS: %v (%s)", ErrManualRecoveryRequired, err, manualRecoveryHint)
	}
	current, err := m.dns.Current(ctx, original.Service)
	if err != nil {
		return fmt.Errorf("%w: verify restored DNS: %v (%s)", ErrManualRecoveryRequired, err, manualRecoveryHint)
	}
	if !statesEqual(current, original) {
		return fmt.Errorf(
			"%w: verify restored DNS: got %+v, want %+v (%s)",
			ErrManualRecoveryRequired,
			current,
			original,
			manualRecoveryHint,
		)
	}
	// 恢复后的状态就是“上次看到的系统 DNS”，记下来，下次启动才知道
	// 用户有没有手动改过。
	//
	// 先写 baseline 再清 marker：marker 消失就意味着 baseline 已经落盘，
	// 不会有“标记没了但基线还没写”的中间态。
	if err := m.store.SaveBaseline(original); err != nil {
		return fmt.Errorf("save last known DNS: %w", err)
	}
	if clear {
		if err := m.store.Clear(); err != nil {
			return fmt.Errorf("clear verified recovery state: %w", err)
		}
	}
	return nil
}

// RawCaptureProvider 可选：能把系统 DNS 原样读出来（含本机地址）的实现。
//
// 强制接管时需要它：普通 Capture 遇到「全是本机地址」会直接报错（那是
// 「别接管」的信号），而用户已经明确说了「仍然接管」（#157）。
type RawCaptureProvider interface {
	CaptureIncludingLocal(context.Context) (DNSState, error)
}

// withDiagnosis 给错误补一句「谁在抢」的说明；读不到诊断就原样返回。
func (m *Manager) withDiagnosis(ctx context.Context, err error) error {
	return DiagnoseError(ctx, m.dns, err)
}

// withDiagnosisAfterTakeover 用于「已经写过 127.0.0.1 之后」的失败（读回
// 验证）：那时 scutil 里指向 loopback 的解析器就是我们自己，不能再当成
// 「别的程序占着」。
func (m *Manager) withDiagnosisAfterTakeover(ctx context.Context, err error) error {
	return DiagnoseErrorWith(ctx, m.dns, err, DiagnoseOptions{IgnoreLoopbackResolvers: true})
}

// capture 读接管前的系统 DNS。
//
// 强制接管时优先用原样读的那一份：系统 DNS 已经是 loopback 时普通 Capture
// 会直接报错，用户确认「仍然接管」之后不能还卡在这里。
func (m *Manager) capture(ctx context.Context, force bool) (DNSState, error) {
	if force {
		if provider, ok := m.dns.(RawCaptureProvider); ok {
			return provider.CaptureIncludingLocal(ctx)
		}
	}
	return m.dns.Capture(ctx)
}

// SystemDNSIsLocal 判断系统 DNS 是不是指向本机地址。
func SystemDNSIsLocal(state DNSState) bool {
	for _, server := range state.Servers {
		address, parseErr := netip.ParseAddr(server)
		if parseErr == nil && (address.IsLoopback() || address.IsUnspecified()) {
			return true
		}
	}
	return false
}

// checkLocalSystemDNS 判断系统 DNS 是不是已经指向本机地址。
//
// 真实的 NetworkSetup 在 Capture 阶段就会拒绝并报 ErrDNSIsLoopback；这道闸门
// 兜住的是「Capture 不拒绝、但状态里有本机地址」的实现。
func checkLocalSystemDNS(state DNSState) error {
	for _, server := range state.Servers {
		address, parseErr := netip.ParseAddr(server)
		if parseErr == nil && (address.IsLoopback() || address.IsUnspecified()) {
			return fmt.Errorf(
				"%w: %s — another program may already be controlling the system DNS",
				ErrDNSIsLoopback,
				address,
			)
		}
	}
	return nil
}

// proxyStartError 把 proxy 启动失败分类。
//
// 「53 端口被占」与「用户取消了授权」「helper 不在」需要的用户动作完全不
// 一样，混在一个错误串里用户只会看到「打不开」。
func proxyStartError(err error) error {
	if err == nil {
		return nil
	}
	// 文本匹配之外再认系统错误：proxy 的日志尾巴是字符串，但错误也可能直接
	// 来自本进程里的 net（那时 errors.Is 更可靠）。
	if errors.Is(err, syscall.EADDRINUSE) ||
		strings.Contains(strings.ToLower(err.Error()), "address already in use") {
		return fmt.Errorf("%w (%w): %v", ErrPortInUse, ErrProxyStartFailed, err)
	}
	return fmt.Errorf("%w: %v", ErrProxyStartFailed, err)
}

// ActiveServiceProvider 可选：能说出当前活动网络服务的系统 DNS 实现。
//
// 接管只写记录里的那一个服务，所以活动服务上的 DNS 不是本应用留下的 ——
// 恢复时不该动它（那可能是用户自己的本地解析器配置）。
type ActiveServiceProvider interface {
	ActiveService(context.Context) (string, error)
}

// ReportError 把运行期错误报给监听方（界面）。非致命问题走这条路：
// 例如系统 DNS 缓存刷新失败，不该让规则重载本身失败。
func (m *Manager) ReportError(err error) { m.report(err) }

func (m *Manager) report(err error) {
	if err == nil {
		return
	}
	select {
	case m.errors <- err:
	default:
	}
}

func statesEqual(left, right DNSState) bool {
	return left.Service == right.Service && left.Kind == right.Kind && slices.Equal(left.Servers, right.Servers)
}

// sameServers 只比 DNS 服务器，不看网络服务名。
func sameServers(left, right DNSState) bool {
	return left.Kind == right.Kind && slices.Equal(left.Servers, right.Servers)
}

// describeState 把状态描述成人能看懂的样子，给错误信息用。
func describeState(state DNSState) string {
	if state.Kind == KindDHCPEmpty || len(state.Servers) == 0 {
		return fmt.Sprintf("%s (DHCP, no manual server)", state.Service)
	}
	return fmt.Sprintf("%s (%s)", state.Service, strings.Join(state.Servers, ", "))
}

// defaultOwner 生成本实例的标识：进程 PID 加一个随机实例 ID。
func defaultOwner() Owner {
	owner := Owner{PID: os.Getpid(), Instance: newInstanceID()}
	// 应用自己的可执行路径：提权 proxy 要用它确认“这个 PID 确实还是那个
	// 应用”—— PID 会被复用，只看存活会一直等着不恢复系统 DNS。
	if path, err := os.Executable(); err == nil {
		owner.Path = path
	}
	return owner
}

// newInstanceID 生成一个随机实例 ID。
func newInstanceID() string {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		// 随机数不可用时退化成时间戳：同一毫秒内启动两个实例的概率很低，
		// 而误判互斥的后果只是多一次确认。
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buffer)
}
