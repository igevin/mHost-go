package desktop

import (
	"context"
	"errors"
	"time"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsruntime"
	"github.com/igevin/mHost-go/internal/dnsstatus"
)

// DNSRuntime 是界面需要的运行时能力。
//
// 抽成接口是为了让界面能在没有系统 DNS 权限的环境里被测（CI 上跑不
// 起 macOS 的 networksetup）。生产实现是 dnsruntime.Runtime。
type DNSRuntime interface {
	// Start 开启 DNS 模式：接管系统 DNS。
	Start(ctx context.Context) error
	// StartForce 开启 DNS 模式，跳过「系统 DNS 被外部改过 / 已指向本机」
	// 两道闸门：用户确认「仍然接管」时用（#157）。
	StartForce(ctx context.Context) error
	// Stop 停止 DNS 模式：恢复系统 DNS 并停掉 proxy。
	Stop(ctx context.Context) error
	// Shutdown 退出时的清理：恢复系统 DNS。
	Shutdown(ctx context.Context) error
	// RecoverLeftovers 收拾上一轮留下的残留接管。
	RecoverLeftovers(ctx context.Context) error
	// Status 采集运行时的状态快照。
	Status(ctx context.Context) (dnsruntime.Status, error)
	// Running 报告 DNS 模式是否还开着。
	Running() bool
	// Errors 报告运行期错误（比如 proxy 猝死）。
	Errors() <-chan error
	// PublicUpstreamFallback 报告是否允许公共 DNS 兜底。
	PublicUpstreamFallback() bool
	// SetPublicUpstreamFallback 设置是否允许公共 DNS 兜底。
	SetPublicUpstreamFallback(enabled bool) error
}

// dnsStatusTimeout 是状态采集的超时。
//
// 状态采集要读系统设置（networksetup/scutil），不能无限等：界面会卡住。
const dnsStatusTimeout = 5 * time.Second

// snapshotFrom 把运行时状态转成状态判定的输入。
func snapshotFrom(status dnsruntime.Status) dnsstatus.Snapshot {
	return dnsstatus.Snapshot{
		Running:             status.Running,
		ProxyAlive:          status.ProxyAlive,
		SystemServers:       status.SystemServers,
		LocalServers:        status.LocalServers,
		Encrypted:           status.Encrypted.Enabled,
		PendingRecovery:     status.PendingRecovery,
		ManualRecovery:      status.ManualRecovery,
		UpstreamServers:     status.UpstreamServers,
		UpstreamTier:        status.UpstreamTier,
		Resolvers:           resolversFrom(status.Resolvers),
		UpstreamUnreachable: status.UpstreamUnreachable,
	}
}

// resolversFrom 把运行时采集的解析器列表转成判定层的输入。
//
// 读不到时保持空：判定层对空列表不下任何判断，行为与从前一致。
func resolversFrom(resolvers []dnslifecycle.SCUtilResolver) []dnsstatus.Resolver {
	if len(resolvers) == 0 {
		return nil
	}
	converted := make([]dnsstatus.Resolver, 0, len(resolvers))
	for _, resolver := range resolvers {
		converted = append(converted, dnsstatus.Resolver{
			Nameservers:   append([]string(nil), resolver.Nameservers...),
			SearchDomains: append([]string(nil), resolver.SearchDomains...),
			Order:         resolver.Order,
			HasOrder:      resolver.HasOrder,
			Domain:        resolver.Domain,
		})
	}
	return converted
}

// resolverListSettleRefreshes 是报「解析器列表里没有本应用」之前需要连续
// 看到的次数。
//
// networksetup 写进去到 mDNSResponder 生效之间有延迟：刚开启 DNS 模式的头
// 一两次采集可能「配置写成功但列表里还没有我们」。立刻报警会让状态卡闪一次
// 误报，还建议用户把 DNS 模式关掉重开。状态每 3 秒刷新一次，等两次也就几
// 秒。
const resolverListSettleRefreshes = 2

// RefreshStatus 采集运行时状态并更新判定。
//
// 采集在 worker 侧做（要跑系统命令），结果回到界面线程。状态是给人
// 看的，采集失败时保留上一次的判定，不要把已知的状态抹掉。
func (m *DNSWorkbenchModel) RefreshStatus() {
	if m.Runtime == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dnsStatusTimeout)
	go func() {
		defer cancel()
		status, err := m.Runtime.Status(ctx)
		publicFallback := m.Runtime.PublicUpstreamFallback()
		m.dispatch(func() {
			if m.closed.Load() {
				return
			}
			if err != nil {
				m.statusErr = err
				return
			}
			m.statusErr = nil
			m.Status = status
			m.publicFallback = publicFallback
			m.Verdict = m.evaluate(status)
		})
	}()
}

// evaluate 判定状态卡要显示什么。
//
// 唯一比 dnsstatus.Evaluate 多做的事：「解析器列表里没有本应用」要连续看到
// resolverListSettleRefreshes 次才报；第一次先按「不知道」处理（去掉解析器
// 列表重新判定），因为 mDNSResponder 可能还没跟上刚写入的系统 DNS。
func (m *DNSWorkbenchModel) evaluate(status dnsruntime.Status) dnsstatus.Verdict {
	snapshot := snapshotFrom(status)
	verdict := dnsstatus.Evaluate(snapshot)
	if verdict.State != dnsstatus.StateNotRegistered {
		m.resolverMisses = 0
		return verdict
	}
	m.resolverMisses++
	if m.resolverMisses >= resolverListSettleRefreshes {
		return verdict
	}
	snapshot.Resolvers = nil
	return dnsstatus.Evaluate(snapshot)
}

// watchRuntimeErrors 盯着运行期的错误：proxy 猝死之类的事必须让用户
// 看见，不能只写在日志里。
func (m *DNSWorkbenchModel) watchRuntimeErrors() {
	if m.Runtime == nil {
		return
	}
	go func() {
		for err := range m.Runtime.Errors() {
			m.dispatch(func() {
				if m.closed.Load() {
					return
				}
				problem := &app.UIError{
					Kind:    app.ErrorInternal,
					Message: "The DNS proxy stopped unexpectedly.",
					Detail:  err.Error(),
				}
				// 「没有上游」不是 proxy 猝死：用户的动作不一样（看网络
				// 设置，而不是重开 DNS 模式），提示不能说错。
				var upstreamErr *dnsruntime.UpstreamError
				if errors.As(err, &upstreamErr) {
					problem.Message = "DNS mode has no upstream DNS server."
				}
				m.Problem = problem
				m.ProblemCanForce = false
				if m.OnProblem != nil {
					m.OnProblem(problem)
				}
				m.RefreshStatus()
			})
		}
	}()
}

// startFailure 是一次启动失败的分类结果。
type startFailure struct {
	// message 是给用户看的一句话；空串表示不归我们管，交给通用分类。
	message string
	// canForce 表示「仍然接管」能不能解决问题。
	canForce bool
}

// classifyStartError 把启动失败分成用户能分清的几类。
//
// 四道闸门（手动改动 / loopback 被占 / 53 端口被占 / 读回验证失败）需要的
// 用户动作完全不一样，混在一个错误串里用户只会看到「打不开」（#157）。
func classifyStartError(err error) startFailure {
	switch {
	case errors.Is(err, dnslifecycle.ErrAnotherInstanceRunning):
		return startFailure{message: "Another mHost is already controlling the system DNS."}
	case errors.Is(err, dnslifecycle.ErrDNSChangedManually):
		return withPortHint(startFailure{message: "The system DNS was changed outside mHost.", canForce: true}, err)
	case errors.Is(err, dnslifecycle.ErrDNSIsLoopback):
		return withPortHint(startFailure{message: "Another program is already using the system DNS.", canForce: true}, err)
	case errors.Is(err, dnslifecycle.ErrPortInUse):
		// 强制接管绕不过端口占用：给「仍然接管」只会让用户再撞一次。
		return startFailure{message: "Port 53 is already in use, so the DNS proxy could not start."}
	case errors.Is(err, dnslifecycle.ErrProxyStartFailed):
		return startFailure{message: "The DNS proxy could not be started."}
	case errors.Is(err, dnslifecycle.ErrVerifyFailed):
		// 读回验证失败已经回滚了，但不能说成「打不开」：要说明接管没生效，
		// 详情里带着是谁在覆盖系统 DNS。
		//
		// 不给「仍然接管」：强制接管只跳过「被外部改过 / 已指向本机」两道
		// 闸门，写入 + 读回验证与普通路径完全一样 —— 被别的程序持续覆盖时
		// 再点一次只会得到同样的失败，用户拿不到新信息。
		return startFailure{
			message: "The system DNS could not be pointed at this app, so DNS mode is not in effect.",
		}
	default:
		return startFailure{}
	}
}

// withPortHint：诊断显示 53 端口被别人占着时不给「仍然接管」。
//
// 占用方（clash / stash 的 TUN）通常也占着 53 端口，提权 proxy bind 不上，
// 强制接管只会落到「端口被占」再撞一次墙。诊断里已经点名是谁了，直接告诉
// 用户先关掉它。
//
// 判定用结构化的 ErrPort53Held，不去匹配渲染出来的句子 —— 措辞一改判定就
// 会静默失效。
func withPortHint(failure startFailure, err error) startFailure {
	if !errors.Is(err, dnslifecycle.ErrPort53Held) {
		return failure
	}
	failure.canForce = false
	failure.message += " Close the program holding port 53 first, then turn DNS mode on again."
	return failure
}

// StartDNSMode 开启 DNS 模式。
//
// 接管系统 DNS 要提权：会弹管理员授权框，可能要等用户输密码，所以放
// 在 worker 侧做。
func (m *DNSWorkbenchModel) StartDNSMode() {
	m.startDNSMode(false)
}

// StartDNSModeForce 开启 DNS 模式，跳过「系统 DNS 被外部改过 / 已指向本机」
// 两道闸门。
//
// 用户在界面上点「仍然接管」时用它：VPN / TUN 存在时默认路径会被闸门挡住，
// 而界面从前没有任何出路（#157）。
func (m *DNSWorkbenchModel) StartDNSModeForce() {
	m.startDNSMode(true)
}

func (m *DNSWorkbenchModel) startDNSMode(force bool) {
	if m.busy() || m.Runtime == nil {
		return
	}
	if m.recovering.Load() {
		// 启动恢复还在跑：这时开启会话会被恢复流程撤掉接管。
		m.setProblem(&app.UIError{
			Kind:    app.ErrorInternal,
			Message: "Still restoring the system DNS from the last session; try again in a moment.",
		})
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Turning DNS mode on…"
	m.Problem = nil
	m.runAsync(func() {
		// 会话还活着时不能直接 Start：旧的 server 还占着端口，新 server
		// 起不来，用户只会看到 “address already in use”。先停后开。
		var err error
		if m.Runtime.Running() {
			if stopErr := m.Runtime.Stop(ctx); stopErr != nil {
				err = stopErr
			}
		}
		if err == nil {
			if force {
				err = m.Runtime.StartForce(ctx)
			} else {
				err = m.Runtime.Start(ctx)
			}
		}
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			m.Phase = DNSPhaseIdle
			m.finishOperation()
			if err != nil {
				failure := classifyStartError(err)
				if failure.message == "" {
					m.ProblemCanForce = false
					m.setError("start_dns", err)
				} else {
					m.setProblem(&app.UIError{
						Kind:    app.ErrorInternal,
						Message: failure.message,
						Detail:  err.Error(),
					})
					m.ProblemCanForce = failure.canForce
					m.finishOperation()
				}
				m.RefreshStatus()
				return
			}
			m.ProblemCanForce = false
			m.Info = "DNS mode is on."
			m.RefreshStatus()
		})
	})
}

// StopDNSMode 停止 DNS 模式：恢复系统 DNS 并停掉 proxy。
func (m *DNSWorkbenchModel) StopDNSMode() {
	if m.busy() || m.Runtime == nil {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Turning DNS mode off…"
	m.Problem = nil
	m.runAsync(func() {
		err := m.Runtime.Stop(ctx)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			m.Phase = DNSPhaseIdle
			m.finishOperation()
			if err != nil {
				m.setError("stop_dns", err)
				m.RefreshStatus()
				return
			}
			m.Info = "DNS mode is off; the system DNS is back to normal."
			m.RefreshStatus()
		})
	})
}

// TogglePublicFallback 设置「读不到上游时是否用公共 DNS 兜底」。
//
// 默认关着：公共 DNS 会绕过用户自己的 DNS 选择。这个开关必须由用户
// 显式打开，不能由应用替用户决定。
func (m *DNSWorkbenchModel) TogglePublicFallback(enabled bool) {
	if m.busy() || m.Runtime == nil {
		return
	}
	id, _ := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Saving…"
	m.Problem = nil
	m.runAsync(func() {
		err := m.Runtime.SetPublicUpstreamFallback(enabled)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			m.Phase = DNSPhaseIdle
			m.finishOperation()
			if err != nil {
				m.setError("public_fallback", err)
				return
			}
			m.publicFallback = enabled
			if enabled {
				m.Info = "Public DNS fallback is on: it is used only when no other DNS server can be found."
			} else {
				m.Info = "Public DNS fallback is off."
			}
			m.RefreshStatus()
		})
	})
}

// RestoreSystemDNS 把系统 DNS 恢复成接管前的状态。
//
// 这是「状态不一致」「proxy 没了」「上次没收干净」时的出路：用户点一下
// 就把系统 DNS 还回去，不用自己去翻网络设置。
func (m *DNSWorkbenchModel) RestoreSystemDNS() {
	if m.busy() || m.Runtime == nil {
		return
	}
	id, ctx := m.beginOperation()
	m.Phase = DNSPhaseOperating
	m.BusyLabel = "Restoring the system DNS…"
	m.Problem = nil
	m.runAsync(func() {
		err := m.Runtime.Stop(ctx)
		m.dispatch(func() {
			if !m.current(id) {
				return
			}
			m.Phase = DNSPhaseIdle
			m.finishOperation()
			if err != nil {
				m.setError("restore_dns", err)
				m.RefreshStatus()
				return
			}
			m.Info = "The system DNS was restored."
			m.RefreshStatus()
		})
	})
}

// BeginStartupRecovery 标记启动恢复开始。
func (m *DNSWorkbenchModel) BeginStartupRecovery() { m.recovering.Store(true) }

// EndStartupRecovery 标记启动恢复结束。
func (m *DNSWorkbenchModel) EndStartupRecovery() { m.recovering.Store(false) }

// Recovering 报告启动恢复是否还在跑。
func (m *DNSWorkbenchModel) Recovering() bool { return m.recovering.Load() }

// encryptedDNSNotice 返回加密 DNS 的提示文案（没有开启时为空）。
func encryptedDNSNotice(state dnslifecycle.EncryptedDNSState) string {
	if !state.Enabled {
		return ""
	}
	return "The system encrypted DNS is on. Encrypted lookups may bypass this app, so some domains will not follow your DNS profiles."
}
