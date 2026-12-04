package dnslifecycle

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"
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
)

// upstreamCandidate 是一层候选上游。
type upstreamCandidate struct {
	tier    UpstreamTier
	servers []string
}

// selectUpstream 按候选顺序挑出要用的上游。
//
// 纯函数：好测。规则是「第一层里有能用的地址就用它，全是本机地址就往
// 下一层走」。本机地址（loopback / unspecified）不能当上游 —— 接管之后
// 系统 DNS 指向我们自己，把它当上游就是自己问自己。
func selectUpstream(candidates []upstreamCandidate) ([]string, UpstreamTier) {
	for _, candidate := range candidates {
		usable := usableServers(candidate.servers)
		if len(usable) == 0 {
			continue
		}
		return usable, candidate.tier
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
	// 兜底不影响安全闸：一次都没读到过上游时 lastGood 为空，仍然报错。
	lastGood     []string
	lastGoodTier UpstreamTier
	// public 报告用户是否同意用公共 DNS 兜底。
	public bool
	// tier 是上一次选中的上游层级，界面要显示它。
	tier UpstreamTier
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
// dhcp 表示接管前没有手动 DNS（DNS 由 DHCP 下发）：这种时候上游要跟着
// 当前网络走，用 ipconfig 读 DHCP 下发的地址；手动 DNS 则跟着系统设置走，
// 切网络也不变。
func (s *UpstreamSource) SetFallback(servers []string, dhcp bool) {
	copied := append([]string(nil), servers...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fallback = copied
	s.dhcp = dhcp
}

// SetPublicFallback 决定要不要用公共 DNS 兜底。
//
// 默认不用：公共 DNS 会绕过用户自己的 DNS 选择。只有用户显式同意，
// 且本地一个上游都读不到时才轮到它。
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

	// 实时读到的非 loopback 地址优先：用户在接管期间改了系统设置，
	// 要跟着用户走。
	if live, err := s.probeTier(ctx, s.setup.Servers); err == nil {
		candidates = append(candidates, upstreamCandidate{tier: UpstreamTierLive, servers: live})
	}
	if len(fallback) > 0 {
		candidates = append(candidates, upstreamCandidate{tier: UpstreamTierManual, servers: fallback})
	}
	if system, err := s.probeTier(ctx, s.setup.SCUtilServers); err == nil {
		candidates = append(candidates, upstreamCandidate{tier: UpstreamTierSystem, servers: system})
	}
	if dhcp {
		// 接管前是 DHCP：上游跟着当前网络走，切 Wi-Fi、DHCP 续租都能
		// 拿到新的地址。
		if servers, err := s.probeTier(ctx, s.setup.DHCPServers); err == nil {
			candidates = append(candidates, upstreamCandidate{tier: UpstreamTierDHCP, servers: servers})
		}
	}
	if public {
		candidates = append(candidates, upstreamCandidate{tier: UpstreamTierPublic, servers: publicUpstreamFallback()})
	}

	servers, tier := selectUpstream(candidates)

	s.mu.Lock()
	if len(servers) > 0 {
		s.lastGood = append([]string(nil), servers...)
		s.lastGoodTier = tier
		s.tier = tier
	} else if len(s.lastGood) > 0 {
		// 各层都读不到：继续用上一次读到的上游，层级也沿用它那一层 ——
		// 界面显示的「上游来自哪里」必须说的是实际在用的那一层。
		servers = append([]string(nil), s.lastGood...)
		tier = s.lastGoodTier
		s.tier = tier
	}
	s.mu.Unlock()

	if len(servers) == 0 {
		return nil, fmt.Errorf("no upstream DNS server could be found")
	}
	return servers, nil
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

// usableServers 剔掉不能当上游的地址：loopback 与 unspecified。
func usableServers(servers []string) []string {
	usable := make([]string, 0, len(servers))
	for _, server := range servers {
		address, parseErr := netip.ParseAddr(server)
		if parseErr != nil {
			continue
		}
		if address.IsLoopback() || address.IsUnspecified() {
			continue
		}
		usable = append(usable, address.String())
	}
	return usable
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
