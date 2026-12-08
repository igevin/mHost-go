package dnslifecycle

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// scutilNameserverPattern 匹配 `scutil --dns` 输出里的 nameserver 行。
//
// 输出长这样：
//
//	resolver #1
//	  search domain[0] : lan
//	  nameserver[0] : 192.168.1.1
//	  nameserver[1] : 2001:db8::1
var scutilNameserverPattern = regexp.MustCompile(`(?m)^\s*nameserver\[\d+\]\s*:\s*(\S+)\s*$`)

// scutilResolverPattern 匹配一个 resolver 块的表头（`resolver #1`）。
var scutilResolverPattern = regexp.MustCompile(`(?m)^resolver\s+#\d+\s*$`)

// scutilOrderPattern 匹配 resolver 的 order 行。
//
// order 小的先被问：VPN / TUN 注册的 supplemental resolver 常常比网络服务
// 上的默认 resolver 优先级更高（#154 的真机现场：101200 对 200000）。
var scutilOrderPattern = regexp.MustCompile(`(?m)^\s*order\s*:\s*(\d+)\s*$`)

// scutilDomainPattern 匹配 resolver 的 `domain :` 行 —— 这个解析器**只**负责
// 那个域，不会抢走其它名字。
//
// 刻意不匹配 `search domain[i] :`：search domain 是搜索后缀，不是限定域；
// #154 里的 VPN resolver 正是只有 search domain，它确实会抢先。
var scutilDomainPattern = regexp.MustCompile(`(?m)^\s*domain\s*:\s*(\S+)\s*$`)

// scutilSearchDomainPattern 匹配 resolver 的 `search domain[i] :` 行。
//
// VPN / TUN 注册的 supplemental resolver 常常在这里留下来源标识（例如
// `search domain[0] : stash`），状态卡带上它能让用户一眼看出是谁在抢先（#168）。
var scutilSearchDomainPattern = regexp.MustCompile(`(?m)^\s*search domain\[\d+\]\s*:\s*(\S+)\s*$`)

// SCUtilResolver 是 `scutil --dns` 里的一个 resolver 块。
type SCUtilResolver struct {
	// Nameservers 是这个解析器用的 DNS 服务器（保留 loopback：接管之后
	// 本应用自己就是其中一个）。
	Nameservers []string
	// SearchDomains 是这个解析器声明的搜索后缀（`search domain[i]`），
	// 不是限定域；仅用于帮助用户识别抢先的解析器来源。
	SearchDomains []string
	// Order 是优先级：数字小的先被问。
	Order int
	// HasOrder 表示这一块真的报了 order。没报就不能参与优先级比较。
	HasOrder bool
	// Domain 是这个解析器只负责的域；空表示它不限定域。
	Domain string
}

// ResolverListProvider 可选：能列出系统解析器（`scutil --dns`）的系统 DNS
// 实现。
//
// 状态卡靠这份列表判断「本应用是不是排在第一」：networksetup 上的 DNS 列表
// 看不到 NetworkExtension 注册的 supplemental resolver，只看它会把「被 VPN
// 抢先」误报成「运行中」（#154）。
type ResolverListProvider interface {
	SCUtilResolvers(context.Context) ([]SCUtilResolver, error)
}

// SCUtilResolvers 读系统解析器列表：每个 resolver 的 nameserver、order 与
// 限定域。
func (n *NetworkSetup) SCUtilResolvers(ctx context.Context) ([]SCUtilResolver, error) {
	snapshot, err := n.SCUtilSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.Resolvers, nil
}

// SCUtilSnapshot 读一次 `scutil --dns`：解析器列表与整段输出。
//
// 上游发现要的是「地址」，状态卡要的是「顺序」：两者共用这一次命令，省得
// 每 5 秒跑两遍 scutil。
type SCUtilSnapshot struct {
	// Output 是 `scutil --dns` 的整段输出。
	Output string
	// Resolvers 是按块解析出来的解析器列表。
	Resolvers []SCUtilResolver
}

// Nameservers 汇总可当上游的地址：去重、剔掉本机地址。
//
// 表头（`resolver #N`）一个都对不上时退回整段扫描 nameserver 行：上游发现
// 不能依赖表头格式，格式一变就静默变空、状态卡直接报「没有上游」。
func (s SCUtilSnapshot) Nameservers() []string {
	if len(s.Resolvers) == 0 {
		servers := make([]string, 0, 4)
		seen := map[string]bool{}
		for _, match := range scutilNameserverPattern.FindAllStringSubmatch(s.Output, -1) {
			servers = appendUsableServer(servers, seen, match[1])
		}
		return servers
	}
	return nameserversFromResolvers(s.Resolvers)
}

// SCUtilSnapshot 读一次 `scutil --dns`。
func (n *NetworkSetup) SCUtilSnapshot(ctx context.Context) (SCUtilSnapshot, error) {
	if n.runner == nil {
		return SCUtilSnapshot{}, fmt.Errorf("scutil is only supported on macOS")
	}
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()
	output, err := n.runner.Run(ctx, "/usr/sbin/scutil", "--dns")
	if err != nil {
		return SCUtilSnapshot{}, fmt.Errorf("read the DNS configuration: %w", err)
	}
	text := string(output)
	return SCUtilSnapshot{Output: text, Resolvers: parseSCUtilResolvers(text)}, nil
}

// parseSCUtilResolvers 把 `scutil --dns` 的输出拆成 resolver 块。
func parseSCUtilResolvers(output string) []SCUtilResolver {
	headers := scutilResolverPattern.FindAllStringIndex(output, -1)
	resolvers := make([]SCUtilResolver, 0, len(headers))
	for index, header := range headers {
		end := len(output)
		if index+1 < len(headers) {
			end = headers[index+1][0]
		}
		block := output[header[1]:end]
		resolver := SCUtilResolver{}
		for _, match := range scutilNameserverPattern.FindAllStringSubmatch(block, -1) {
			address, err := netip.ParseAddr(match[1])
			if err != nil {
				continue
			}
			resolver.Nameservers = append(resolver.Nameservers, address.String())
		}
		if match := scutilOrderPattern.FindStringSubmatch(block); match != nil {
			if order, err := strconv.Atoi(match[1]); err == nil {
				resolver.Order = order
				resolver.HasOrder = true
			}
		}
		if match := scutilDomainPattern.FindStringSubmatch(block); match != nil {
			resolver.Domain = match[1]
		}
		seenSearchDomains := map[string]bool{}
		for _, match := range scutilSearchDomainPattern.FindAllStringSubmatch(block, -1) {
			domain := strings.TrimSpace(match[1])
			if domain == "" || seenSearchDomains[domain] {
				continue
			}
			seenSearchDomains[domain] = true
			resolver.SearchDomains = append(resolver.SearchDomains, domain)
		}
		resolvers = append(resolvers, resolver)
	}
	return resolvers
}

// SCUtilServers 读系统解析器当前实际在用的 DNS 服务器。
//
// 这是最权威的一份上游清单：`scutil --dns` 报的是解析器真正在用的
// 服务器，DHCP 下发的、VPN 推的、MDM 配的都在里面。
//
// 为什么不只看 networksetup：接管之后手动 DNS 已经变成 127.0.0.1，
// 而 DHCP 下发的地址只有 ipconfig 读得到 —— VPN 时默认路由在 utun 上，
// 按默认路由找设备会失败，scutil 则不受影响。
func (n *NetworkSetup) SCUtilServers(ctx context.Context) ([]string, error) {
	if n.runner == nil {
		return nil, fmt.Errorf("scutil is only supported on macOS")
	}
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()
	output, err := n.runner.Run(ctx, "/usr/sbin/scutil", "--dns")
	if err != nil {
		return nil, fmt.Errorf("read the DNS configuration: %w", err)
	}
	return parseSCUtilNameservers(string(output)), nil
}

// parseSCUtilNameservers 从 `scutil --dns` 输出里取出 nameserver 地址。
//
// 本机地址（127.0.0.1、::1）要剔掉：接管之后系统 DNS 指向我们自己，
// 把它当上游就是自己问自己。
func parseSCUtilNameservers(output string) []string {
	return SCUtilSnapshot{Output: output, Resolvers: parseSCUtilResolvers(output)}.Nameservers()
}

// nameserversFromResolvers 把解析器列表里的地址汇总成上游候选：去重、剔掉
// 本机地址。
func nameserversFromResolvers(resolvers []SCUtilResolver) []string {
	servers := make([]string, 0, 4)
	seen := map[string]bool{}
	for _, resolver := range resolvers {
		for _, server := range resolver.Nameservers {
			servers = appendUsableServer(servers, seen, server)
		}
	}
	return servers
}

// appendUsableServer 把一个地址加进上游候选：非法地址、本机地址与重复的
// 都不要。
func appendUsableServer(servers []string, seen map[string]bool, candidate string) []string {
	address, err := netip.ParseAddr(candidate)
	if err != nil {
		return servers
	}
	if address.IsLoopback() || address.IsUnspecified() {
		return servers
	}
	text := address.String()
	if seen[text] {
		return servers
	}
	seen[text] = true
	return append(servers, text)
}

// dhcpDevices 列出要试 DHCP 选项的设备。
//
// 第一个是默认路由所在的设备：绝大多数情况它就是有网络的那个。
// 后面是所有硬件端口的设备：默认路由可能在 utun（VPN）、p2p（个人
// 热点）这类虚拟接口上，那些设备没有 DHCP 选项，但真正的网卡有。
//
// 这里不再要求设备能映射到白名单里的网络服务：找 DHCP DNS 与找网络
// 服务是两件事，用后者卡住前者正是之前读不到上游的原因之一。
func (n *NetworkSetup) dhcpDevices(ctx context.Context) []string {
	devices := make([]string, 0, 4)
	if device, err := n.defaultRouteDevice(ctx); err == nil && device != "" {
		devices = append(devices, device)
	}
	for _, device := range n.hardwarePortDevices(ctx) {
		if device == "" || slicesContains(devices, device) {
			continue
		}
		devices = append(devices, device)
	}
	return devices
}

// defaultRouteDevice 返回默认路由所在的设备名（如 en0）。
func (n *NetworkSetup) defaultRouteDevice(ctx context.Context) (string, error) {
	if n.runner == nil {
		return "", fmt.Errorf("networksetup is only supported on macOS")
	}
	route, err := n.runner.Run(ctx, "route", "-n", "get", "default")
	if err != nil {
		return "", fmt.Errorf("detect default route: %w", err)
	}
	for _, line := range strings.Split(string(route), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "interface:") {
			continue
		}
		return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "interface:")), nil
	}
	return "", fmt.Errorf("default route has no interface")
}

// hardwarePortDevices 列出所有硬件端口的 BSD 设备名。
func (n *NetworkSetup) hardwarePortDevices(ctx context.Context) []string {
	if n.runner == nil {
		return nil
	}
	output, err := n.runner.Run(ctx, "networksetup", "-listallhardwareports")
	if err != nil {
		return nil
	}
	devices := make([]string, 0, 4)
	for _, line := range strings.Split(string(output), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "Device:") {
			continue
		}
		device := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "Device:"))
		if device != "" {
			devices = append(devices, device)
		}
	}
	return devices
}

// slicesContains 判断列表里有没有这个值。
func slicesContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
