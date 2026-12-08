package dnslifecycle

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/igevin/mHost-go/internal/dnsprobe"
)

// UpstreamTier 说明上游来自哪一层。
//
// 分层的意义：界面要能告诉用户「转发去了哪里、为什么是那里」，
// 排查问题时这比一个地址列表有用得多。
type UpstreamTier string

const (
	// UpstreamTierLive 是接管期间从系统设置里读到的地址。
	UpstreamTierLive UpstreamTier = "live"
	// UpstreamTierManual 是接管前记下的手动 DNS（用户的意图）。
	UpstreamTierManual UpstreamTier = "manual"
	// UpstreamTierSystem 是 `scutil --dns` 报的系统解析器在用的地址。
	UpstreamTierSystem UpstreamTier = "system"
	// UpstreamTierDHCP 是 ipconfig 读到的 DHCP 下发的地址。
	UpstreamTierDHCP UpstreamTier = "dhcp"
	// UpstreamTierPublic 是公共 DNS 兜底（用户显式同意才启用）。
	UpstreamTierPublic UpstreamTier = "public"
	// UpstreamTierLastKnown 是「各层都读不到，沿用上一次读到的上游」。
	//
	// 单独算一层：界面不能把它显示成 live / manual / dhcp —— 那会让人
	// 以为上游是刚刚读到的，而它可能是几分钟甚至几小时前读的。
	UpstreamTierLastKnown UpstreamTier = "last_known"
)

// upstreamCandidate 是一层候选上游。
type upstreamCandidate struct {
	tier    UpstreamTier
	servers []string
}

// tunFakeIPPrefix 是 RFC 2544 基准测试保留网段（198.18.0.0/15）。
//
// Clash / Stash / Surge 等 macOS TUN 代理普遍用这个网段分配 fake-ip 和虚拟
// DNS（典型如 198.18.0.2）。它不是 loopback，但在 TUN 关闭后即不可达，不能
// 压过物理网卡的真实 DNS 上游（#168）。
var tunFakeIPPrefix = netip.MustParsePrefix("198.18.0.0/15")

// IsTUNFakeIP 判断地址是否落在 TUN 代理常用的 RFC 2544 fake-ip 网段内。
func IsTUNFakeIP(address netip.Addr) bool {
	if !address.IsValid() {
		return false
	}
	return tunFakeIPPrefix.Contains(address.Unmap())
}

// SystemDNSIsOnlyTUNFakeIP 判断系统手动 DNS 是否只包含 TUN 虚拟地址
// （可选混有本机地址，且至少有一个 TUN fake-ip）。
func SystemDNSIsOnlyTUNFakeIP(state DNSState) bool {
	if state.Kind != KindManual || len(state.Servers) == 0 {
		return false
	}
	hasTUN := false
	for _, server := range state.Servers {
		address, err := netip.ParseAddr(server)
		if err != nil {
			return false
		}
		if address.IsLoopback() || address.IsUnspecified() {
			continue
		}
		if IsTUNFakeIP(address) {
			hasTUN = true
			continue
		}
		return false
	}
	return hasTUN
}

// selectUpstream 按候选顺序挑出要用的上游。
//
// 纯函数：好测。规则是「第一层里有真实可用地址就用它，全是本机地址或 TUN
// fake-ip 时先往下一层找真实地址；所有层都没有真实地址时，再降级取 TUN
// fake-ip」。
func selectUpstream(candidates []upstreamCandidate) ([]string, UpstreamTier) {
	if servers, tier := selectRealUpstream(candidates); len(servers) > 0 {
		return servers, tier
	}
	return selectVirtualUpstream(candidates)
}

// selectRealUpstream 按候选顺序挑出第一层包含真实上游（非本机、非 TUN fake-ip）
// 的地址。
func selectRealUpstream(candidates []upstreamCandidate) ([]string, UpstreamTier) {
	for _, candidate := range candidates {
		real, _ := splitUsableServers(candidate.servers)
		if len(real) == 0 {
			continue
		}
		return real, candidate.tier
	}
	return nil, ""
}

// selectVirtualUpstream 按候选顺序挑出第一层包含 TUN fake-ip 的地址，仅作
// 没有任何真实上游时的降级候选。
func selectVirtualUpstream(candidates []upstreamCandidate) ([]string, UpstreamTier) {
	for _, candidate := range candidates {
		_, virtual := splitUsableServers(candidate.servers)
		if len(virtual) == 0 {
			continue
		}
		return virtual, candidate.tier
	}
	return nil, ""
}

// 上游探测的整体超时与每层超时。
//
// 每条命令各有 15 秒超时，但探测要连着跑好几条命令（live 读一次就
// 是 route + listallhardwareports + getdnsservers 三条），串起来能到
// 几分钟。界面开启 DNS 模式时会一直等 —— 必须有总上限。
//
// 单层也要有上限：一层卡住不能把后面的层饿死（scutil 与 DHCP 才是
// 接管之后真正能拿到上游的两层）。
const (
	upstreamProbeTimeout = 10 * time.Second
	upstreamTierTimeout  = 4 * time.Second
	// upstreamReuseProbeTimeout 是沿用 lastGood 之前的可达性探测预算。
	//
	// 单独给一份、不继承分层探测链的总预算：那条链走完时预算可能已经耗尽，
	// 继承它会让探测必然失败。
	upstreamReuseProbeTimeout = 5 * time.Second
)

// publicUpstreamFallback 是公共 DNS 兜底。
//
// 只在用户显式同意时启用：公共 DNS 会绕过用户自己的 DNS 选择（用
// AdGuard / 内网 DNS / 自建 DoH 的用户会介意）。源项目 mHost 的做法是
// 直接兜底 + 打日志，用户看不见 —— 这里要摆在明面上。
func publicUpstreamFallback() []string {
	return []string{"8.8.8.8", "1.1.1.1"}
}

// UpstreamSource 把系统 DNS 当成本机 DNS server 的上游。
//
// 接管之后系统 DNS 指向 127.0.0.1，这时读到的就是自己，不能再当上游
// （自己问自己，查询永远转不出去）。所以接管前先把原始 DNS 记下来，
// 之后读不到可用的上游时就用它兜底。
//
// 网络变化（切 Wi-Fi、DHCP 续租）时，实时读到的服务器会变；只要还能读到
// 非 loopback 的地址，就用新的。
type UpstreamSource struct {
	setup *NetworkSetup

	mu       sync.Mutex
	fallback []string
	dhcp     bool
	// lastGood 是本会话上一次成功读到的上游，以及它来自哪一层。
	//
	// 接管之后系统 DNS 指向我们自己，`scutil` 报的也是我们，DHCP 探测还
	// 可能读不到（没有租约、接口名对不上）—— 每一层都空，但上一次读到的
	// 上游还在用，解析一切正常。这时继续用它，而不是每 5 秒报一次「no
	// upstream DNS server could be found」（真机反馈 #133）。
	//
	// 兜底不影响安全闸：一次都没读到过上游时 lastGood 为空，仍然报错；
	// 换了网络服务（切到另一张网）也不沿用 —— 上一张网的上游在新的网络
	// 上很可能已经不通，界面却会显示一切正常。
	//
	// lastGoodService 是读到它时的活动网络服务，用来判断「还是不是同一
	// 张网」。
	lastGood        []string
	lastGoodTier    UpstreamTier
	lastGoodService string
	// prober 探测上游是否还可达；为空表示不做可达性判断。
	prober dnsprobe.Prober
	// public 报告用户是否同意用公共 DNS 兜底。
	public bool
	// tier 是上一次选中的上游层级，界面要显示它。
	tier UpstreamTier
}

// SetProber 装上可达性探测器。
//
// 没装时行为与从前完全一致（沿用 lastGood 不做探测）。
func (s *UpstreamSource) SetProber(prober dnsprobe.Prober) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prober = prober
}

// NewUpstreamSource 创建上游来源，使用系统 networksetup。
func NewUpstreamSource() *UpstreamSource {
	return &UpstreamSource{setup: NewNetworkSetup()}
}

// NewUpstreamSourceWithRunner 创建上游来源，指定命令执行器。主要给测试用。
func NewUpstreamSourceWithRunner(runner CommandRunner) *UpstreamSource {
	return &UpstreamSource{setup: NewNetworkSetupWithRunner(runner)}
}

// SetFallback 记下接管前的原始 DNS，作为读不到上游时的兜底。
//
// 也在这里清掉上一轮的环境签名：新会话必须重新读。
//
// dhcp 表示接管前没有手动 DNS（DNS 由 DHCP 下发）：这种时候上游要跟着
// 当前网络走，用 ipconfig 读 DHCP 下发的地址；手动 DNS 则跟着系统设置走，
// 切网络也不变。
//
// 每次接管前都会调用：上一次会话读到的上游到这里就作废了 —— 新会话必须
// 重新读，否则「没有上游就不接管」的安全闸会拿上一张网的数据骗自己。
func (s *UpstreamSource) SetFallback(servers []string, dhcp bool) {
	copied := append([]string(nil), servers...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fallback = copied
	s.dhcp = dhcp
	s.lastGood = nil
	s.lastGoodTier = ""
	s.lastGoodService = ""
}

// SetPublicFallback 决定要不要用公共 DNS 兜底。
//
// 默认不用：公共 DNS 会绕过用户自己的 DNS 选择。只有用户显式同意，
// 且本地一个上游都读不到时才轮到它。
//
// 公共兜底**不会被记住**（见 Servers）：用户关掉开关之后，不能还把查询
// 送到 8.8.8.8 / 1.1.1.1。
func (s *UpstreamSource) SetPublicFallback(enabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.public = enabled
}

// Tier 返回上一次选中的上游层级。
func (s *UpstreamSource) Tier() UpstreamTier {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tier
}

// Servers 返回当前可用的上游服务器。
//
// 分层找，越靠前越优先：
//
//  1. live —— 接管期间从系统设置里读到的地址（用户在接管期间改过设置
//     就跟着走）；
//  2. manual —— 接管前记下的手动 DNS。那是用户的意图，不该被别的东西
//     顶掉；
//  3. system —— `scutil --dns` 报的系统解析器在用的地址。DHCP 下发的、
//     VPN 推的、MDM 配的都在里面，而且不依赖默认路由；
//  4. dhcp —— ipconfig 读到的 DHCP 下发的地址（遍历所有接口）；
//  5. public —— 公共 DNS 兜底，只在用户显式同意时才有。
//
// 接管之后系统 DNS 指向 127.0.0.1，第 1 层读到的是自己，会被剔掉。
func (s *UpstreamSource) Servers(ctx context.Context) ([]string, error) {
	// 总上限：整条探测链不能把界面卡住。
	ctx, cancel := context.WithTimeout(ctx, upstreamProbeTimeout)
	defer cancel()

	s.mu.Lock()
	dhcp := s.dhcp
	fallback := append([]string(nil), s.fallback...)
	public := s.public
	s.mu.Unlock()

	candidates := make([]upstreamCandidate, 0, 5)

	// 活动网络服务只读一次：live 层要用它，沿用 lastGood 时也要拿它判断
	// 「还是不是同一张网」。读不到就当未知（不因此少一层探测）。
	service := s.activeService(ctx)

	// 实时读到的非 loopback 地址优先：用户在接管期间改了系统设置，
	// 要跟着用户走。
	if service != "" {
		if live, err := s.probeTier(ctx, func(tierCtx context.Context) ([]string, error) {
			return s.setup.readServers(tierCtx, service)
		}); err == nil {
			candidates = append(candidates, upstreamCandidate{tier: UpstreamTierLive, servers: live})
		}
	}
	if len(fallback) > 0 {
		candidates = append(candidates, upstreamCandidate{tier: UpstreamTierManual, servers: fallback})
	}
	if snapshot, err := s.probeSCUtil(ctx); err == nil {
		candidates = append(candidates, upstreamCandidate{tier: UpstreamTierSystem, servers: snapshot.Nameservers()})
	}
	// 接管之后系统 DNS 指向 127.0.0.1，第 1 层读到的是自己，会被剔掉。
	//
	// 当 live / manual / system 中没有真实上游，且接管前是 DHCP 或候选里出现
	// 了 TUN fake-ip（198.18.0.0/15）时，跳过虚拟地址继续探 DHCP 拿物理网卡的
	// 真实上游；仅在既没有真实上游、也没有可达的 lastGood 时，才对 TUN fake-ip
	// 探活后降级使用（#168）。
	servers, tier := selectRealUpstream(candidates)
	_, virtualFound := selectVirtualUpstream(candidates)
	if len(servers) == 0 && (dhcp || virtualFound != "") {
		if dhcpServers, err := s.probeTier(ctx, s.setup.DHCPServers); err == nil {
			candidates = append(candidates, upstreamCandidate{tier: UpstreamTierDHCP, servers: dhcpServers})
			servers, tier = selectRealUpstream(candidates)
		}
	}

	// 先在锁外把「能不能沿用 lastGood / 降级虚拟上游」定下来：探活要发网络包，
	// 不能拿着锁等网络。
	s.mu.Lock()
	lastGood := append([]string(nil), s.lastGood...)
	lastGoodService := s.lastGoodService
	s.mu.Unlock()

	// 各层都读不到真实上游、而且还是同一张网：优先尝试沿用上一次读到的真实
	// 上游，避免被临时出现的 TUN fake-ip 拐走。
	//
	// 沿用之前必须先探一次：地址「还在」不等于「还通」（#158）。
	//
	// 刻意**不**用解析器列表判断「环境变了」：接管之前 scutil 里是真实
	// resolver，接管之后只剩我们自己 —— 拿它当对照，接管这个动作本身就
	// 恒等于「环境变了」，lastGood 会被永远拒绝（#133 回归）。
	var reused []string
	if len(servers) == 0 && len(lastGood) > 0 && sameNetwork(service, lastGoodService) {
		// 探测用**独立**的 context：走到这一步时整条分层探测链的总预算
		// （upstreamProbeTimeout）很可能已经用完，继承它会让探测必然失败
		// —— 正好在最需要沿用（命令慢、网络慢）的场景下把 lastGood 判死。
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upstreamReuseProbeTimeout)
		reused = s.reachable(probeCtx, lastGood)
		cancel()
	}

	// 既没有真实上游、也没有可沿用的真实 lastGood：再检查 TUN fake-ip 候选。
	// 装了探测器时必须先探活：TUN 关闭后残留的 198.18.0.2 已经不可达，不能
	// 把死地址选成上游（#168）。
	usedVirtual := false
	if len(servers) == 0 && len(reused) == 0 {
		if virtualServers, virtualTier := selectVirtualUpstream(candidates); len(virtualServers) > 0 {
			probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upstreamReuseProbeTimeout)
			liveVirtual := s.reachable(probeCtx, virtualServers)
			cancel()
			if len(liveVirtual) > 0 {
				servers = liveVirtual
				tier = virtualTier
				usedVirtual = true
			}
		}
	}

	if len(servers) == 0 && len(reused) == 0 && public {
		servers = publicUpstreamFallback()
		tier = UpstreamTierPublic
	}

	s.mu.Lock()
	switch {
	case len(servers) > 0 && tier != UpstreamTierPublic && !usedVirtual:
		s.lastGood = append([]string(nil), servers...)
		s.lastGoodTier = tier
		s.lastGoodService = service
		s.tier = tier
	case len(servers) > 0:
		// 公共兜底与临时降级的 TUN fake-ip 都不写入 lastGood：
		// - 公共兜底关掉开关后不能继续绕过用户 DNS；
		// - TUN fake-ip 不能覆盖之前记住的真实路由器 DNS。
		s.tier = tier
	case len(reused) > 0:
		// 层级报 last_known —— 界面要说的是「这是之前读到的」，不是某一层。
		servers = reused
		s.tier = UpstreamTierLastKnown
	default:
		// 一次都没读到过、换了网络 / 环境、或者沿用的上游已经死了：如实报
		// 「没有上游」。解析器会保留手里那份，运行时在状态里说明「没能重新
		// 读到」。
		s.tier = ""
	}
	s.mu.Unlock()

	if len(servers) == 0 {
		return nil, fmt.Errorf("no upstream DNS server could be found")
	}
	return servers, nil
}

// probeSCUtil 读一次 `scutil --dns`，带单层超时。
func (s *UpstreamSource) probeSCUtil(ctx context.Context) (SCUtilSnapshot, error) {
	tierCtx, cancel := tierContext(ctx)
	defer cancel()
	return s.setup.SCUtilSnapshot(tierCtx)
}

// reachable 挑出还答得上话的上游。
//
// 没装探测器时原样返回：探测是可选能力（平台差异、测试替身），拿不到就
// 按改动前的行为处理，不能因此把上游清空。
func (s *UpstreamSource) reachable(ctx context.Context, servers []string) []string {
	s.mu.Lock()
	prober := s.prober
	s.mu.Unlock()
	if prober == nil {
		return append([]string(nil), servers...)
	}
	kept := make([]string, 0, len(servers))
	for _, server := range servers {
		if err := prober.Probe(ctx, server); err == nil {
			kept = append(kept, server)
		}
	}
	return kept
}

// activeService 读当前活动网络服务名；读不到返回空串（未知）。
func (s *UpstreamSource) activeService(ctx context.Context) string {
	tierCtx, cancel := tierContext(ctx)
	defer cancel()
	service, err := s.setup.activeService(tierCtx)
	if err != nil {
		return ""
	}
	return service
}

// sameNetwork 判断两次读到的活动网络服务是不是同一张网。
//
// 有一边未知就无法证明换了网：这时按「没换」处理，否则读不到活动服务
// （没有默认路由之类）时会把正常会话误报成没有上游。
func sameNetwork(current, recorded string) bool {
	if current == "" || recorded == "" {
		return true
	}
	return current == recorded
}

// probeTier 给一层探测单独的时间预算并执行它。
func (s *UpstreamSource) probeTier(ctx context.Context, probe func(context.Context) ([]string, error)) ([]string, error) {
	tierCtx, cancel := tierContext(ctx)
	defer cancel()
	return probe(tierCtx)
}

// tierContext 给一层探测单独的时间预算。
//
// 一层卡住不能把后面的层饿死：接管之后真正能拿到上游的是 scutil 与
// DHCP 两层，它们不能被第一层拖死。
func tierContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, upstreamTierTimeout)
}

// splitUsableServers 剔掉不能当上游的地址（loopback / unspecified），并将
// 剩余合法地址拆为「真实上游」与「TUN fake-ip 虚拟地址」两组。
func splitUsableServers(servers []string) ([]string, []string) {
	real := make([]string, 0, len(servers))
	virtual := make([]string, 0, len(servers))
	seenReal := map[string]bool{}
	seenVirtual := map[string]bool{}
	for _, server := range servers {
		address, parseErr := netip.ParseAddr(server)
		if parseErr != nil {
			continue
		}
		if address.IsLoopback() || address.IsUnspecified() {
			continue
		}
		text := address.Unmap().String()
		if IsTUNFakeIP(address) {
			if !seenVirtual[text] {
				seenVirtual[text] = true
				virtual = append(virtual, text)
			}
			continue
		}
		if !seenReal[text] {
			seenReal[text] = true
			real = append(real, text)
		}
	}
	return real, virtual
}

// DHCPServers 读取 DHCP 下发的 DNS 服务器。
//
// 接管之后手动 DNS 变成 127.0.0.1，networksetup 读到的上游是自己；但
// DHCP 下发的地址还在 ipconfig 里，而且它跟着当前网络走：切 Wi-Fi、
// DHCP 续租都能拿到新的。
func (n *NetworkSetup) DHCPServers(ctx context.Context) ([]string, error) {
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()
	devices := n.dhcpDevices(ctx)
	if len(devices) == 0 {
		return nil, fmt.Errorf("no network interface to read the DHCP DNS from")
	}
	var lastErr error
	for _, device := range devices {
		servers, err := n.dhcpServersForDevice(ctx, device)
		if err != nil {
			lastErr = err
			continue
		}
		if len(servers) > 0 {
			return servers, nil
		}
	}
	if lastErr != nil {
		return nil, fmt.Errorf("read DHCP DNS servers: %w", lastErr)
	}
	return nil, fmt.Errorf("no DHCP DNS server on %v", devices)
}

// dhcpServersForDevice 读一个设备的 DHCP 下发的 DNS。
func (n *NetworkSetup) dhcpServersForDevice(ctx context.Context, device string) ([]string, error) {
	output, err := n.runner.Run(ctx, "/usr/sbin/ipconfig", "getoption", device, "domain_name_server")
	if err != nil {
		// 没有 DHCP 选项时 ipconfig 会报错：那就没有 DHCP DNS。
		return nil, fmt.Errorf("read DHCP DNS servers on %s: %w", device, err)
	}
	servers := make([]string, 0, 2)
	for _, line := range strings.Split(string(output), "\n") {
		_, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		address := strings.TrimSpace(value)
		if address == "" {
			continue
		}
		if _, parseErr := netip.ParseAddr(address); parseErr != nil {
			continue
		}
		servers = append(servers, address)
	}
	return servers, nil
}

// Servers 读取活动网络服务的 DNS 服务器。
//
// 与 Capture 不同：这里不做“只有 loopback 就报错”的检查——接管之后系统
// DNS 本来就是 loopback，那是正常状态。
func (n *NetworkSetup) Servers(ctx context.Context) ([]string, error) {
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()
	service, err := n.activeService(ctx)
	if err != nil {
		return nil, err
	}
	servers, err := n.readServers(ctx, service)
	if err != nil {
		return nil, fmt.Errorf("get DNS servers for %q: %w", service, err)
	}
	return servers, nil
}
