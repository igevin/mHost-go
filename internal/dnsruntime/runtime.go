// Package dnsruntime 把 DNS 模式的几块接成一条能跑的链路：本地 DNS
// server、系统 DNS 上游、提权 proxy 与系统 DNS 生命周期。
//
// 分工：
//
//   - internal/dnsserver：按规则作答，其余转发上游；
//   - internal/dnsupstream：跟踪系统 DNS，把它当上游；
//   - internal/dnslifecycle：提权 proxy 与系统 DNS 的接管/恢复；
//   - internal/dnsproxy：53 端口的提权转发进程。
//
// 这一层只做组装与生命周期，不含界面（界面在 #71）。
package dnsruntime

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/igevin/mHost-go/internal/adblock"
	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsprobe"
	"github.com/igevin/mHost-go/internal/dnsrule"
	"github.com/igevin/mHost-go/internal/dnsserver"
	"github.com/igevin/mHost-go/internal/dnsupstream"
)

// defaultServerListen 是应用内 DNS server 的默认监听地址。
//
// 不是 53：53 端口归提权的 proxy 进程，应用自己只用高位端口，两者都在
// loopback 上。
const defaultServerListen = "127.0.0.1:1053"

// defaultUpstreamInterval 是上游刷新间隔。
const defaultUpstreamInterval = 5 * time.Second

// defaultCacheFlushDebounce 是广告屏蔽等高频变更触发系统 DNS 缓存刷新的防抖窗口。
const defaultCacheFlushDebounce = 500 * time.Millisecond

// upstreamUnreachableThreshold 是连续几次探测全失败才报「上游不可达」。
//
// 一次失败可能是瞬时抖动（丢一个 UDP 包、切网络的那一下）。#133 的教训
// 是「上游还在用时不误报警」：探不通也得连着几次都这样才说。
const upstreamUnreachableThreshold = 2

// EncryptedDNSDetector 探测系统自带加密 DNS。
type EncryptedDNSDetector interface {
	Detect(ctx context.Context) (dnslifecycle.EncryptedDNSState, error)
}

// Options 是运行时的配置。
type Options struct {
	// Store 保存 DNS 恢复状态。
	Store dnslifecycle.Store
	// SystemDNS 读写系统 DNS。
	SystemDNS dnslifecycle.SystemDNS
	// Launcher 启动提权 proxy。
	Launcher dnslifecycle.ProxyLauncher
	// UpstreamSource 提供系统 DNS 上游。
	UpstreamSource dnsupstream.Source
	// LocalAddresses 返回本机地址，用来把本机地址从上游里剔掉。
	LocalAddresses func() ([]netip.Addr, error)
	// Rules 是初始规则集。
	Rules *dnsrule.RuleSet
	// ServerListen 是应用内 DNS server 的监听地址，默认 127.0.0.1:1053。
	ServerListen string
	// UpstreamInterval 是上游刷新间隔，0 表示默认 5 秒。
	UpstreamInterval time.Duration
	// EncryptedDNS 探测系统自带加密 DNS，可为空。
	EncryptedDNS EncryptedDNSDetector
	// SettingsPath 是 DNS 模式设置文件的路径。
	//
	// 设置（当前只有「读不到上游时是否用公共 DNS 兜底」）由界面写、
	// 运行时读。路径为空时用默认设置，不落盘。
	SettingsPath string
	// AdBlock 是广告屏蔽引擎，为空表示不接广告屏蔽。
	//
	// 引擎由 internal/app/adblocksvc 持有并长期存在：规则与开关在引擎内部
	// 是原子快照，所以这一层只需要把同一个实例交给本地 DNS server，运行
	// 中不需要再通知它。
	AdBlock *adblock.Engine
	// WaitAdBlockReady 在本地 DNS server 启动前等待广告屏蔽异步冷启动编译完成，
	// 避免刚接管系统 DNS 时出现广告规则尚未就绪的漏拦空窗（#189）。可为空。
	WaitAdBlockReady func(ctx context.Context) error
	// UpstreamProber 探测上游是否还可达，可为空（不做可达性判断）。
	//
	// 上游地址「还在」不等于「还通」：VPN / TUN 上下线之后，上一次读到的
	// 上游会变成不可达的死地址，而状态卡还显示一切正常（#158）。
	UpstreamProber dnsprobe.Prober
	// ManagerOptions 透传给 dnslifecycle.Manager 的选项。
	//
	// 主要是实例标识与进程探测这类平台差异，测试里用来构造“另一个实例
	// 正在服务”的场景。
	ManagerOptions []dnslifecycle.Option
	// CacheFlushDebounce 是广告屏蔽变更触发系统 DNS 缓存刷新的防抖窗口，
	// 0 表示默认 500ms（测试里可设短，加快执行）。
	CacheFlushDebounce time.Duration
}

// Runtime 是 DNS 模式的运行时。
type Runtime struct {
	options  Options
	manager  *dnslifecycle.Manager
	resolver *dnsupstream.Resolver

	mu     sync.Mutex
	server *dnsserver.Server
	closed bool
	// adBlock 是当前的广告屏蔽引擎。
	//
	// 和 rules 一个道理：DNS 模式没开的时候引擎也可能被换掉（界面改了
	// 来源或开关），那次换入不能被丢掉，否则下一次 Start 用的还是启动时
	// 的旧引擎。
	adBlock *adblock.Engine
	// rules 是最新的规则集。
	//
	// 规则在 DNS 模式未开启时也会变（用户编辑 Profile）：那次重载不能
	// 被丢掉，否则下一次开启用的还是启动时的旧规则。
	rules *dnsrule.RuleSet
	// manualRecovery 表示上一次恢复失败、需要用户手工把系统 DNS 改回
	// 去。界面要把它显示出来：那种情况下用户可能已经上不了网。
	manualRecovery atomic.Bool
	// upstreamTier 记录当前上游来自哪一层。
	upstreamTier atomic.Value
	// upstreamNote 记录「上游没能重新读到、沿用之前那份」的说明。
	//
	// 这不是错误：接管之后探测读不到是常态（系统 DNS 指向我们自己）。
	// 但完全不说也不行 —— 手里那份可能已经随网络切换失效，用户只看到
	// 「解析不了」却没有任何原因。
	upstreamNote atomic.Value
	// probeMu 保护上游可达性探测的状态。
	probeMu sync.Mutex
	// probeFailures 是连续几次探测都「所有上游都不应答」。
	probeFailures int
	// probedServers 是上一次探测的那份上游列表。
	//
	// 列表变了就要把计数归零：旧列表的失败不能算到新上游头上，否则新上游
	// 只失败一次就越过阈值报警。
	probedServers []string
	// upstreamUnreachable 是已经确认不可达的上游（连续
	// upstreamUnreachableThreshold 次探测全失败）。
	upstreamUnreachable []string
	// settingsPath 是设置文件路径（为空表示不落盘）。
	settingsPath string
	// settingsErr 是设置读不出来时的原因（设置文件坏了）。
	settingsErr string
	// upstreamFollowsNetwork 表示上游要跟着当前网络走（接管前是 DHCP）。
	//
	// 手动 DNS 是用户的意图，session 内不替他改 —— 那就不刷新上游。
	upstreamFollowsNetwork atomic.Bool
	// watchCancel 停掉上游监视器。
	watchCancel context.CancelFunc
	// upstreamError 记录上游不可用的原因。
	//
	// 上游为空时，未命中规则的域名全部 SERVFAIL，用户等于半个断网。
	// 这个原因必须能被界面看到，不能只躺在日志里。
	upstreamError atomic.Value

	shutdownOnce sync.Once
	shutdownErr  error

	// flushMu 保护异步防抖的系统 DNS 缓存刷新会话与定时器（#183）。
	flushMu     sync.Mutex
	flushTimer  *time.Timer
	flushCtx    context.Context
	flushCancel context.CancelFunc
	flushWg     sync.WaitGroup
}

// New 创建运行时。
func New(options Options) (*Runtime, error) {
	if options.Store == nil {
		return nil, fmt.Errorf("DNS recovery store is required")
	}
	if options.SystemDNS == nil {
		return nil, fmt.Errorf("system DNS access is required")
	}
	if options.Launcher == nil {
		return nil, fmt.Errorf("DNS proxy launcher is required")
	}
	if options.UpstreamSource == nil {
		return nil, fmt.Errorf("upstream source is required")
	}
	// 上游来源必须能接收接管前的快照：接管之后系统 DNS 指向 127.0.0.1，
	// 读到的上游是自己，没有兜底就等于没有上游。
	if _, ok := options.UpstreamSource.(dnsupstream.FallbackSource); !ok {
		return nil, fmt.Errorf("upstream source must implement dnsupstream.FallbackSource")
	}
	listen := options.ServerListen
	if listen == "" {
		listen = defaultServerListen
	}
	interval := options.UpstreamInterval
	if interval <= 0 {
		interval = defaultUpstreamInterval
	}

	runtime := &Runtime{options: options, rules: options.Rules, settingsPath: options.SettingsPath}
	runtime.manager = dnslifecycle.NewManager(options.Store, options.SystemDNS, options.Launcher, options.ManagerOptions...)
	runtime.resolver = dnsupstream.NewResolver(dnsupstream.Options{
		Source:         options.UpstreamSource,
		LocalAddresses: options.LocalAddresses,
		OnChange: func(servers []string) {
			runtime.setUpstream(servers)
		},
	})
	runtime.options.UpstreamInterval = interval
	runtime.options.ServerListen = listen
	if runtime.options.CacheFlushDebounce <= 0 {
		runtime.options.CacheFlushDebounce = defaultCacheFlushDebounce
	}
	// 设置决定要不要用公共 DNS 兜底：读设置失败不能挡住启动，用默认
	// 值（不兜底）继续 —— 少一个上游来源好过整个 DNS 模式起不来。
	settings, err := LoadSettings(runtime.settingsPath)
	if err != nil {
		runtime.settingsErr = err.Error()
	} else {
		runtime.applyPublicFallback(settings.PublicUpstreamFallback)
	}
	return runtime, nil
}

// applyPublicFallback 把「公共兜底」开关接到上游来源上。
func (r *Runtime) applyPublicFallback(enabled bool) {
	if setter, ok := r.options.UpstreamSource.(interface{ SetPublicFallback(bool) }); ok {
		setter.SetPublicFallback(enabled)
	}
}

// Start 启动本地 DNS server、刷新上游，然后接管系统 DNS。
//
// 任何一步失败都要把已经起来的部分收回去：接管失败时本地 server 会关掉，
// 系统 DNS 由 dnslifecycle 负责恢复。
func (r *Runtime) Start(ctx context.Context) error {
	return r.start(ctx, false)
}

// StartForce 与 Start 相同，但跳过「系统 DNS 被外部改过 / 已经指向本机」
// 两道闸门。
//
// 用户在界面上确认「仍然接管」时用它：VPN / TUN 存在时默认路径会被闸门挡
// 住，而界面从前没有任何出路（#157）。
func (r *Runtime) StartForce(ctx context.Context) error {
	return r.start(ctx, true)
}

func (r *Runtime) start(ctx context.Context, force bool) error {
	if r.options.WaitAdBlockReady != nil {
		if err := r.options.WaitAdBlockReady(ctx); err != nil {
			return fmt.Errorf("wait for ad block rules: %w", err)
		}
	}
	// 用最新的规则集启动：DNS 模式没开的时候用户也可能改过 Profile，
	// 那次重载不能被丢掉。
	r.mu.Lock()
	rules := r.rules
	engine := r.adBlock
	r.mu.Unlock()
	if rules == nil {
		rules = r.options.Rules
	}
	if engine == nil {
		engine = r.options.AdBlock
	}
	server, err := dnsserver.Start(dnsserver.Options{
		Listen:  r.options.ServerListen,
		Rules:   rules,
		AdBlock: engine,
	})
	if err != nil {
		return fmt.Errorf("start local DNS server: %w", err)
	}
	r.mu.Lock()
	r.server = server
	r.mu.Unlock()

	// 接管之后系统 DNS 指向 127.0.0.1，那时读到的上游就是自己。先把
	// 接管前的原始 DNS 交给上游来源，让它兜底。
	//
	// 读不到原始 DNS 就不能继续：接管前的状态是恢复系统 DNS 的唯一
	// 依据，也是上游兜底的来源。静默跳过的话，要么接管了却回不去，
	// 要么上游凭空消失。
	if err := r.captureUpstreamFallback(ctx, force); err != nil {
		_ = r.Stop(ctx)
		return fmt.Errorf("read the system DNS before taking it over: %w", err)
	}

	refreshErr := r.RefreshUpstream(ctx)

	// 安全闸：没有上游就**不要接管**系统 DNS —— 但前提是接管了也没有
	// 任何东西可服务。
	//
	// 上游为空时，命中规则的域名照常解析（规则不需要上游），但其余
	// 所有域名都会得到 SERVFAIL。
	//
	//   - 有规则：接管。只放行一半的域名，比完全不放行好 —— 用户要的
	//     就是这些域名。这时必须**大声警告**：状态卡显示「没有上游」，
	//     其余域名解析不了是用户要知道的事实。
	//   - 没有规则：接管了也是全都不通，纯断网。这种情况不接管。
	//
	// 真机教训：闸门太硬会把用户已经能用的规则也一起弄没（用户反馈：
	// 「DNS Profile 里的域名 ping 不通了」）。规则能用就得能用。
	if len(r.UpstreamServers()) == 0 {
		if rules == nil || rules.Len() == 0 {
			_ = r.Stop(ctx)
			if refreshErr != nil {
				return fmt.Errorf("no upstream DNS server is available (%w): "+
					"DNS mode cannot take over the system DNS without one, "+
					"because nothing would resolve at all", refreshErr)
			}
			return fmt.Errorf(
				"no upstream DNS server is available: " +
					"DNS mode cannot take over the system DNS without one, " +
					"because nothing would resolve at all",
			)
		}
		// 有规则：放行，但把原因记下来，界面必须显示出来。
		reason := fmt.Errorf("no upstream DNS server is available: " +
			"the domains outside your DNS profiles will not resolve")
		if refreshErr != nil {
			reason = fmt.Errorf("no upstream DNS server is available (%w): "+
				"the domains outside your DNS profiles will not resolve", refreshErr)
		}
		r.setUpstreamError(reason)
		r.manager.ReportError(&UpstreamError{Err: reason})
	} else if refreshErr != nil {
		// 上游还在（之前读到过），只是这次刷新失败：不报警（一次瞬时故障
		// 不该把会话掀了），但状态里要留一条说明。
		r.refreshUpstreamTier()
		r.setUpstreamNote(r.retainedUpstreamNote())
	}

	startManager := r.manager.Start
	if force {
		startManager = r.manager.StartForce
	}
	if err := startManager(ctx); err != nil {
		_ = r.Stop(ctx)
		return err
	}
	r.beginCacheFlushSession()
	r.startUpstreamWatcher()
	return nil
}

// startUpstreamWatcher 启动上游监视器。
//
// 上游要跟着当前网络走时（接管前是 DHCP），切 Wi-Fi、DHCP 续租都会换
// 上游：不刷新就一直是旧地址，查询要么超时要么打到别人的服务器。
//
// 手动 DNS 是用户的意图，session 内不替他改 —— 那就不**刷新**。但仍然要
// 探它还通不通（#158）：只刷新不探测的话，手动 DNS 场景下状态卡永远不会
// 说出「上游不可达」。
//
// 监视器用独立的 context：开启 DNS 模式的操作 context 会被界面收走
// （finishOperation 会 cancel 它），用它监视器会立刻死掉。
func (r *Runtime) startUpstreamWatcher() {
	ctx, cancel := context.WithCancel(context.Background())
	r.mu.Lock()
	r.watchCancel = cancel
	r.mu.Unlock()
	go func() {
		if r.upstreamFollowsNetwork.Load() {
			if err := r.WatchUpstream(ctx); err != nil {
				r.manager.ReportError(fmt.Errorf("watch the DNS upstream: %w", err))
			}
			return
		}
		r.watchUpstreamLiveness(ctx)
	}()
}

// watchUpstreamLiveness 定期探测当前上游是否还答得上话（不刷新上游）。
func (r *Runtime) watchUpstreamLiveness(ctx context.Context) {
	ticker := time.NewTicker(r.options.UpstreamInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		r.probeUpstream(ctx)
	}
}

// stopUpstreamWatcher 停掉上游监视器。
func (r *Runtime) stopUpstreamWatcher() {
	r.mu.Lock()
	cancel := r.watchCancel
	r.watchCancel = nil
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// RecoverLeftovers 收拾上一轮留下的残留接管。
//
// 恢复失败（尤其是 ErrManualRecoveryRequired）时要记住：那种情况下系统
// DNS 可能还指着 127.0.0.1，界面必须把它显示出来。
func (r *Runtime) RecoverLeftovers(ctx context.Context) error {
	err := r.manager.Recover(ctx)
	r.manualRecovery.Store(errors.Is(err, dnslifecycle.ErrManualRecoveryRequired))
	return err
}

// PublicUpstreamFallback 报告当前是否允许公共 DNS 兜底。
func (r *Runtime) PublicUpstreamFallback() bool {
	settings, err := LoadSettings(r.settingsPath)
	if err != nil {
		return false
	}
	return settings.PublicUpstreamFallback
}

// SetPublicUpstreamFallback 设置是否允许公共 DNS 兜底。
//
// 立刻生效：上游刷新时就会用上。
func (r *Runtime) SetPublicUpstreamFallback(enabled bool) error {
	settings, err := LoadSettings(r.settingsPath)
	if err != nil {
		return err
	}
	settings.PublicUpstreamFallback = enabled
	if err := SaveSettings(r.settingsPath, settings); err != nil {
		return err
	}
	r.applyPublicFallback(enabled)
	return nil
}

// ManualRecovery 报告是否需要用户手工恢复系统 DNS。
func (r *Runtime) ManualRecovery() bool { return r.manualRecovery.Load() }

// Shutdown 是退出清理入口：停 proxy、恢复系统 DNS、关掉本地 DNS server。
//
// 幂等：多个退出入口（Tray Quit、Cmd-Q、信号、登出）都会调它，只能执行
// 一次，重复调用不会重复恢复系统 DNS。
func (r *Runtime) Shutdown(ctx context.Context) error {
	r.shutdownOnce.Do(func() {
		r.shutdownErr = r.Stop(ctx)
	})
	return r.shutdownErr
}

// RecoverLeftovers 收拾上一轮留下的残留状态。
//
// 上一轮崩了或被 kill -9 时，系统 DNS 可能还指着 127.0.0.1，残留记录和
// 孤儿 proxy 进程也都还在。应用启动时先调用它：清掉孤儿 proxy、把系统
// DNS 恢复回去，之后才允许开启新的 DNS 会话。
//
// 恢复失败时记录会留着（下次启动还能再试），错误里带着需要用户手动处理
// 的提示。
// Stop 恢复系统 DNS 并关掉本地 DNS server。
func (r *Runtime) Stop(ctx context.Context) error {
	r.cancelPendingCacheFlush()
	r.stopUpstreamWatcher()
	// 上游的说明属于这一轮会话：关掉之后不该还挂着一行警告。
	r.setUpstreamNote("")
	// 「上游不可达」同理：DNS 模式都关了，不能还报着上一轮的死上游。
	r.clearUpstreamUnreachable()
	managerErr := r.manager.Stop(ctx)
	// 恢复失败（尤其是 ErrManualRecoveryRequired）时要记住：那种情况下
	// 系统 DNS 可能还指着 127.0.0.1，界面必须把它显示出来。
	if errors.Is(managerErr, dnslifecycle.ErrManualRecoveryRequired) {
		r.manualRecovery.Store(true)
	} else if managerErr == nil {
		r.manualRecovery.Store(false)
	}
	r.mu.Lock()
	server := r.server
	r.server = nil
	r.closed = true
	r.mu.Unlock()
	var serverErr error
	if server != nil {
		serverErr = server.Close()
	}
	return errors.Join(managerErr, serverErr)
}

// Errors 返回运行时错误通道。
//
// 提权 proxy 猝死这类后台故障走这里：界面订阅它才能把“DNS 代理已退出”
// 告诉用户，而不是让用户对着坏掉的 DNS 发呆。
func (r *Runtime) Errors() <-chan error {
	return r.manager.Errors()
}

// ServerAddr 返回应用内 DNS server 的实际地址，没启动时返回空串。
func (r *Runtime) ServerAddr() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.server == nil {
		return ""
	}
	return r.server.Addr()
}

// RefreshUpstream 重新读取系统 DNS 并刷新上游。
func (r *Runtime) RefreshUpstream(ctx context.Context) error {
	err := r.refreshUpstream(ctx)
	// 每次刷新都顺便探一下当前上游：地址「还在」不等于「还通」（#158）。
	// 探不通不会影响本次刷新的返回值 —— 刷新失败但上游可达时不报警
	// （#133），刷新成功但上游已死则由状态卡说。
	r.probeUpstream(ctx)
	return err
}

// refreshUpstream 重新读取系统 DNS 并刷新上游。
func (r *Runtime) refreshUpstream(ctx context.Context) error {
	if err := r.resolver.Refresh(ctx); err != nil {
		// 刷新失败时保留旧上游（还能用）。**手里还有上游就不记成错误**：
		// 接管之后系统 DNS 指向我们自己、DHCP 选项也可能读不到，探测失败
		// 是常态，而解析一切正常 —— 这时报警只会让用户以为出了问题
		// （真机反馈 #133）。
		//
		// 真正一个上游都不剩时才记下来：那时未命中规则的域名全部解析
		// 不了，用户必须知道原因。
		r.refreshUpstreamTier()
		if len(r.resolver.Servers()) == 0 {
			r.setUpstreamNote("")
			r.setUpstreamError(err)
			return err
		}
		// 手里还有上游：来源说「沿用的是同一张网上次读到的」就是接管后的
		// 常态，状态卡的来源行已经写明了，不留警告；来源一个可沿用的都
		// 没有（换了网络、公共兜底被关掉……）才说明「可能已过期」。
		r.setUpstreamNote(r.retainedUpstreamNote())
		return err
	}
	r.refreshUpstreamTier()
	r.setUpstreamNote("")
	return nil
}

// probeUpstream 探测当前上游是否还答得上话，并更新状态里的「上游不可达」。
//
// 只要还有一个上游应答就算可达：引擎按顺序试各上游，一个活着就够。全部
// 不应答才计数，连续 upstreamUnreachableThreshold 次才报 —— 一次失败可能
// 只是丢了个 UDP 包。
func (r *Runtime) probeUpstream(ctx context.Context) {
	prober := r.options.UpstreamProber
	if prober == nil {
		return
	}
	servers := r.UpstreamServers()
	if !r.Running() || len(servers) == 0 {
		r.clearUpstreamUnreachable()
		return
	}
	reachable := false
	for _, server := range servers {
		if err := prober.Probe(ctx, server); err == nil {
			reachable = true
			break
		}
	}

	r.probeMu.Lock()
	defer r.probeMu.Unlock()
	// 上游列表换了：旧列表的失败次数不能带到新列表上 —— 否则新上游只失败
	// 一次就越过阈值报警。
	if !slices.Equal(servers, r.probedServers) {
		r.probedServers = append([]string(nil), servers...)
		r.probeFailures = 0
	}
	if reachable {
		r.probeFailures = 0
		r.upstreamUnreachable = nil
		return
	}
	r.probeFailures++
	if r.probeFailures >= upstreamUnreachableThreshold {
		r.upstreamUnreachable = append([]string(nil), servers...)
	}
}

// clearUpstreamUnreachable 清掉可达性探测的状态。
func (r *Runtime) clearUpstreamUnreachable() {
	r.probeMu.Lock()
	defer r.probeMu.Unlock()
	r.probeFailures = 0
	r.probedServers = nil
	r.upstreamUnreachable = nil
}

// unreachableUpstream 读出当前确认不可达的上游。
func (r *Runtime) unreachableUpstream() []string {
	r.probeMu.Lock()
	defer r.probeMu.Unlock()
	return append([]string(nil), r.upstreamUnreachable...)
}

// retainedUpstreamNote 说明「上游没能重新读到」这件事。
//
// 来源报告 last_known（同一张网、沿用上次读到的）时返回空串：那是接管
// 之后的常态，写成警告只会让用户以为出了问题。
func (r *Runtime) retainedUpstreamNote() string {
	if r.upstreamTierValue() == string(dnslifecycle.UpstreamTierLastKnown) {
		return ""
	}
	return "The upstream DNS could not be re-read; still using the one read earlier, which may be out of date."
}

// upstreamTierValue 读当前记录的上游层级。
func (r *Runtime) upstreamTierValue() string {
	if tier, ok := r.upstreamTier.Load().(string); ok {
		return tier
	}
	return ""
}

// setUpstreamNote 记录（或清掉）上游的补充说明。
func (r *Runtime) setUpstreamNote(note string) {
	r.upstreamNote.Store(note)
}

// refreshUpstreamTier 记下上游来自哪一层。
//
// 上游来源是可选能力：不是所有来源都能报告层级（比如测试替身），拿不到
// 就先不管，不能因此报错。
func (r *Runtime) refreshUpstreamTier() {
	reporter, ok := r.options.UpstreamSource.(interface {
		Tier() dnslifecycle.UpstreamTier
	})
	if !ok {
		return
	}
	r.upstreamTier.Store(string(reporter.Tier()))
}

// UpstreamServers 返回当前上游列表。
func (r *Runtime) UpstreamServers() []string {
	return r.resolver.Servers()
}

// WatchUpstream 定期刷新上游，直到 ctx 取消。网络切换、DHCP 续租都会
// 换上游，这时要把新的上游接给引擎。
//
// 一次刷新失败不能让监视器就此退出：切网络时上游会短暂消失（读不到
// DHCP DNS），监视器死了就再也不会更新，用户会一直卡在旧上游上。
// 失败要报出来，然后继续轮询。
//
// 刷新走 RefreshUpstream：记错误还是留说明只有一处逻辑，监视器与手动
// 刷新不会各说各话。
func (r *Runtime) WatchUpstream(ctx context.Context) error {
	ticker := time.NewTicker(r.options.UpstreamInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := r.RefreshUpstream(ctx); err != nil {
			// 手里一个上游都不剩才是真故障：那时未命中规则的域名全部解析
			// 不了。手里还有上游时 RefreshUpstream 已经在状态里留了说明。
			if len(r.resolver.Servers()) == 0 && ctx.Err() == nil {
				r.manager.ReportError(fmt.Errorf("refresh the DNS upstream: %w", err))
			}
		}
	}
}

// Status 是运行时的对外状态快照。
//
// 界面要展示的是「系统实际的样子」，不是「应用以为的样子」：系统 DNS
// 可能被用户改掉了、proxy 可能已经退出、上一轮可能留下没收干净的接管。
type Status struct {
	// Running 表示本地 DNS server 已经在跑。
	Running bool
	// ProxyAlive 表示提权 proxy 进程还活着。
	ProxyAlive bool
	// Service 是当前接管的网络服务名（没有接管记录时为空）。
	Service string
	// SystemServers 是系统当前实际使用的 DNS 服务器。
	SystemServers []string
	// LocalServers 是应用接管时写入的地址。
	LocalServers []string
	// Encrypted 是系统自带加密 DNS 的状态。
	Encrypted dnslifecycle.EncryptedDNSState
	// PendingRecovery 表示还有恢复记录没收干净。
	PendingRecovery bool
	// ManualRecovery 表示上一次恢复失败，系统 DNS 可能还指着 127.0.0.1，
	// 需要用户手工改回去。
	ManualRecovery bool
	// UpstreamServers 是本地 DNS server 当前使用的上游服务器。
	//
	// 上游为空 = 没有地方转发未命中规则的域名：规则里的域名照常解析，
	// 其他域名全部 SERVFAIL。界面必须把它显示出来，不能只显示
	// “运行中”。
	UpstreamServers []string
	// UpstreamError 是上游不可用的原因（读不到上游、地址非法等）。
	UpstreamError string
	// UpstreamTier 说明上游来自哪一层（手动设置 / 系统解析器 / DHCP /
	// 公共兜底 / 上一次读到的）。排查「转发去了哪里」时比一个地址列表
	// 有用。
	UpstreamTier string
	// UpstreamNote 是上游的补充说明：没能重新读到、沿用之前那份时用它
	// 解释原因。空串表示没有需要说明的。
	UpstreamNote string
	// UpstreamUnreachable 是探测不通的上游服务器（连续几次都探不通才
	// 报）。
	//
	// 非空 = 这些地址还在配置里、但已经答不上话：规则里的域名照常解析，
	// profile 之外的域名全部解析不了。状态卡不能说「运行中」（#158）。
	UpstreamUnreachable []string
	// Resolvers 是系统解析器列表（`scutil --dns`）：每个 resolver 的
	// nameserver、order 与限定域。
	//
	// 状态卡靠它判断「本应用是不是排在第一」—— 被 VPN 的 resolver 抢先时
	// 规则一条都不生效，而网络服务上的 DNS 列表看不出这件事（#154）。
	// 空 = 没能读到或 DNS 模式没开：这时不对「是否被抢先」下判断。
	Resolvers []dnslifecycle.SCUtilResolver
}

// Running 报告本地 DNS server 是否在跑（DNS 模式是否开着）。
func (r *Runtime) Running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.server != nil
}

// Rules 返回当前的规则集。
func (r *Runtime) Rules() *dnsrule.RuleSet {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rules
}

// SetAdBlock 换掉广告屏蔽引擎（热加载用）。传 nil 表示不接广告屏蔽。
//
// 运行中：立刻换到本地 DNS server 上。还没开：留给下一次 Start。
func (r *Runtime) SetAdBlock(engine *adblock.Engine) {
	r.mu.Lock()
	r.adBlock = engine
	server := r.server
	r.mu.Unlock()
	if server != nil {
		server.SetAdBlock(engine)
	}
}

// ScheduleSystemCacheFlush 在 DNS 模式运行中异步调度一次带防抖的系统 DNS
// 缓存刷新（#183）。
//
// 广告屏蔽切开关、增删白名单、刷新来源时，应用内引擎虽然立刻换入新快照，
// 但 macOS 的 mDNSResponder 仍会按 TTL 返回旧缓存（含 60s 负缓存或上游
// 长 TTL 正缓存）。连续多次点击会被合并进防抖窗口，且不阻塞调用方线程；
// DNS 模式未运行时直接跳过。
func (r *Runtime) ScheduleSystemCacheFlush() {
	if !r.Running() {
		return
	}
	r.flushMu.Lock()
	defer r.flushMu.Unlock()
	if r.flushCtx == nil {
		return
	}
	if r.flushTimer != nil {
		r.flushTimer.Stop()
	}
	sessionCtx := r.flushCtx
	debounce := r.options.CacheFlushDebounce
	r.flushTimer = time.AfterFunc(debounce, func() {
		r.runScheduledCacheFlush(sessionCtx)
	})
}

func (r *Runtime) beginCacheFlushSession() {
	r.cancelPendingCacheFlush()
	r.flushMu.Lock()
	defer r.flushMu.Unlock()
	r.flushCtx, r.flushCancel = context.WithCancel(context.Background())
}

func (r *Runtime) cancelPendingCacheFlush() {
	r.flushMu.Lock()
	if r.flushTimer != nil {
		r.flushTimer.Stop()
		r.flushTimer = nil
	}
	cancel := r.flushCancel
	r.flushCancel = nil
	r.flushCtx = nil
	r.flushMu.Unlock()

	if cancel != nil {
		cancel()
	}
	r.flushWg.Wait()
}

func (r *Runtime) runScheduledCacheFlush(sessionCtx context.Context) {
	r.flushMu.Lock()
	if r.flushCtx != sessionCtx || sessionCtx.Err() != nil {
		r.flushMu.Unlock()
		return
	}
	r.flushWg.Add(1)
	r.flushMu.Unlock()
	defer r.flushWg.Done()

	if !r.Running() {
		return
	}
	ctx, cancel := context.WithTimeout(sessionCtx, 5*time.Second)
	defer cancel()
	if err := r.manager.FlushSystemCache(ctx); err != nil && sessionCtx.Err() == nil {
		r.manager.ReportError(fmt.Errorf("flush system DNS cache after an ad block change: %w", err))
	}
}

// SetRules 换掉规则集（热加载用）。
//
// 规则版本变了，引擎会把缓存整块作废 —— 规则优先于缓存。
func (r *Runtime) SetRules(rules *dnsrule.RuleSet) {
	r.mu.Lock()
	previous := r.rules
	r.rules = rules
	server := r.server
	r.mu.Unlock()
	if server == nil {
		// server 还没起：规则存着，下次 Start 用它。系统 DNS 没指向
		// 本应用，也没有系统缓存要刷。
		return
	}
	server.Engine().SetRules(rules)
	if previous != nil && rules != nil && previous.Version == rules.Version {
		return
	}
	// 应用内的缓存引擎已经按规则版本作废了，但 macOS 的系统 DNS 缓存
	// （mDNSResponder）还按 TTL 留着旧应答 —— 包括“域名不存在”的否定
	// 应答。真机现象：删掉规则后旧域名还能解析几十秒，加回来后因为
	// 系统负缓存仍不通；全新域名没有缓存所以总是立刻生效。
	// 系统不来问，应用规则再新也没用，所以规则变了就刷系统缓存。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.manager.FlushSystemCache(ctx); err != nil {
		r.manager.ReportError(fmt.Errorf("flush system DNS cache after a rule change: %w", err))
	}
}

// Status 采集运行时的状态。
//
// 单项探测失败不整体失败：状态是给人看的，缺一块比什么都不显示好。
// 探测不出来的地方就留空。
func (r *Runtime) Status(ctx context.Context) (Status, error) {
	status := Status{LocalServers: []string{"127.0.0.1"}}

	r.mu.Lock()
	status.Running = r.server != nil
	r.mu.Unlock()

	status.ProxyAlive = r.manager.Running()

	pending, err := r.options.Store.Pending()
	if err != nil {
		return status, err
	}
	status.PendingRecovery = pending
	status.ManualRecovery = r.manualRecovery.Load()

	if record, err := r.options.Store.Load(); err == nil && record.Original.Service != "" {
		status.Service = record.Original.Service
		if current, err := r.options.SystemDNS.Current(ctx, status.Service); err == nil {
			status.SystemServers = current.Servers
		}
	}
	// 活动服务优先：用户在接管期间换了网络（Wi-Fi → 以太网）时，活动服务
	// 的 DNS 根本没被接管（解析走 ISP），而记录里的 Wi-Fi 仍指着
	// 127.0.0.1 —— 只看记录会误判成“运行中”，实际规则不生效。
	if provider, ok := r.options.SystemDNS.(dnslifecycle.ActiveServiceProvider); ok {
		if active, err := provider.ActiveService(ctx); err == nil && active != "" {
			if current, err := r.options.SystemDNS.Current(ctx, active); err == nil {
				status.Service = active
				status.SystemServers = current.Servers
			}
		}
	}
	if encrypted, err := r.EncryptedDNS(ctx); err == nil {
		status.Encrypted = encrypted
	}
	// 解析器列表只在 DNS 模式开着时读：那时才谈得上「我们排第几」；没开
	// 时解析器列表里没有我们是天经地义，读它只是白跑一次 scutil。
	//
	// 读不到就留空：单项探测失败不能变成「被抢先」的误报。
	if status.Running {
		if provider, ok := r.options.SystemDNS.(dnslifecycle.ResolverListProvider); ok {
			if resolvers, err := provider.SCUtilResolvers(ctx); err == nil {
				status.Resolvers = resolvers
			}
		}
	}
	status.UpstreamServers = r.UpstreamServers()
	if message, ok := r.upstreamError.Load().(string); ok {
		status.UpstreamError = message
	}
	if tier, ok := r.upstreamTier.Load().(string); ok {
		status.UpstreamTier = tier
	}
	if note, ok := r.upstreamNote.Load().(string); ok {
		status.UpstreamNote = note
	}
	status.UpstreamUnreachable = r.unreachableUpstream()
	return status, nil
}

// EncryptedDNS 探测系统自带加密 DNS。开着时系统的解析请求可能绕过本机
// proxy，DNS 规则就管不到那些域名，界面上要明确提示。
func (r *Runtime) EncryptedDNS(ctx context.Context) (dnslifecycle.EncryptedDNSState, error) {
	detector := r.options.EncryptedDNS
	if detector == nil {
		return dnslifecycle.EncryptedDNSState{}, nil
	}
	return detector.Detect(ctx)
}

// captureUpstreamFallback 把接管前的系统 DNS 记给上游来源。
//
// dhcp 表示接管前没有手动 DNS：那种情况下上游要跟着当前网络走，用
// ipconfig 读 DHCP 下发的地址，而不是用接管前那一版（切网络后就过期了）。
func (r *Runtime) captureUpstreamFallback(ctx context.Context, force bool) error {
	setter, ok := r.options.UpstreamSource.(dnsupstream.FallbackSource)
	if !ok {
		return fmt.Errorf("the DNS upstream source cannot take over the original DNS")
	}
	original, err := r.captureSystemDNS(ctx, force)
	if err != nil {
		return err
	}
	dhcp := original.Kind == dnslifecycle.KindDHCPEmpty || dnslifecycle.SystemDNSIsOnlyTUNFakeIP(original)
	setter.SetFallback(original.Servers, dhcp)
	// 接管前是 DHCP，或全是 TUN fake-ip（例如 Stash 残留的 198.18.0.2）：
	// 上游要跟着当前网络走（切 Wi-Fi、DHCP 续租、TUN 开关切换都会换上游），
	// 所以要开监视器。用户的真实手动 DNS 则不跟（#168）。
	r.upstreamFollowsNetwork.Store(dhcp)
	return nil
}

// captureSystemDNS 读接管前的系统 DNS。
//
// 强制接管时优先用原样读的那一份：系统 DNS 已经是 loopback 时普通 Capture
// 会直接报错，而用户已经确认「仍然接管」（#157）。
func (r *Runtime) captureSystemDNS(ctx context.Context, force bool) (dnslifecycle.DNSState, error) {
	if force {
		if provider, ok := r.options.SystemDNS.(dnslifecycle.RawCaptureProvider); ok {
			state, err := provider.CaptureIncludingLocal(ctx)
			if err != nil {
				return dnslifecycle.DNSState{}, r.withDiagnosis(ctx, err)
			}
			return normalizeForcedCapture(state), nil
		}
	}
	state, err := r.options.SystemDNS.Capture(ctx)
	if err != nil {
		// TUN 场景下最先失败的就是这里（Capture 拒绝「全是本机地址」）：不带
		// 诊断的话用户只看到「别的程序占着系统 DNS」，不知道该关掉 clash 还是
		// stash。
		return dnslifecycle.DNSState{}, r.withDiagnosis(ctx, err)
	}
	return state, nil
}

// withDiagnosis 给错误补一句「谁在抢」的现场；读不到诊断就原样返回。
func (r *Runtime) withDiagnosis(ctx context.Context, err error) error {
	return dnslifecycle.DiagnoseError(ctx, r.options.SystemDNS, err)
}

// normalizeForcedCapture 把强制接管读到的「全是本机地址」按 DHCP 处理。
//
// 系统 DNS 原本就指向 127.0.0.1（clash / stash 的 TUN）时，这份地址不能当
// 上游（自己问自己），而把 dhcp 置成 false 又会让 DHCP 层不启用 —— 结果是
// 接管之后一个上游都没有。交给 DHCP 层去拿真正的上游更贴近现场：TUN 之外
// 的网卡仍然有 DHCP 下发的 DNS。
//
// 只影响上游兜底：恢复记录用的仍是接管前原样的状态（由 dnslifecycle 自己
// 记），停掉时原样还回去。
func normalizeForcedCapture(state dnslifecycle.DNSState) dnslifecycle.DNSState {
	if state.Kind == dnslifecycle.KindDHCPEmpty || !dnslifecycle.SystemDNSIsLocal(state) {
		return state
	}
	return dnslifecycle.DNSState{Service: state.Service, Kind: dnslifecycle.KindDHCPEmpty}
}

// setUpstream 把新的上游接给本地 DNS server。
//
// 换失败时保留旧上游，但错误要记下来并在状态里报出去：静默失败的话，
// 引擎会拿着空上游回答所有查询，用户看到的是“所有域名都解析不了”。
func (r *Runtime) setUpstream(servers []string) {
	r.mu.Lock()
	server := r.server
	r.mu.Unlock()
	if server == nil {
		return
	}
	if err := server.SetUpstreamServers(servers); err != nil {
		r.setUpstreamError(err)
		r.manager.ReportError(&UpstreamError{Err: err})
		return
	}
	r.setUpstreamError(nil)
}

// setUpstreamError 记录（或清掉）上游不可用的原因。
func (r *Runtime) setUpstreamError(err error) {
	if err == nil {
		r.upstreamError.Store("")
		return
	}
	r.upstreamError.Store(err.Error())
}

// UpstreamError 是上游不可用这类问题的类型。
//
// 界面靠它区分「proxy 猝死」和「没有上游」：两者的用户动作不一样。
type UpstreamError struct {
	Err error
}

func (e *UpstreamError) Error() string {
	return "no usable DNS upstream: " + e.Err.Error()
}

func (e *UpstreamError) Unwrap() error { return e.Err }
