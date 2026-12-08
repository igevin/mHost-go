package dnslifecycle

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/igevin/mHost-go/internal/elevate"
)

var (
	// nwiInterfaceFlagsPattern 匹配 `scutil --nwi` 中每个接口块的首行，例如：
	//   en0 : flags      : 0x5 (IPv4,DNS)
	// 末尾的冒号天然排除汇总行 `REACH : flags 0x00000002 (Reachable)`。
	nwiInterfaceFlagsPattern = regexp.MustCompile(`^\s*([a-zA-Z0-9._-]+)\s*:\s*flags\s*:`)
	// nwiSummaryPattern 匹配 `scutil --nwi` 末尾的 `Network interfaces: en0 utun5`。
	nwiSummaryPattern = regexp.MustCompile(`^\s*Network interfaces:\s*(.+)$`)
)

type CommandRunner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}

type NetworkSetup struct {
	runner         CommandRunner
	commandTimeout time.Duration
}

func NewNetworkSetup() *NetworkSetup {
	return &NetworkSetup{runner: newSystemRunner(), commandTimeout: 15 * time.Second}
}

func NewNetworkSetupWithRunner(runner CommandRunner) *NetworkSetup {
	return &NetworkSetup{runner: runner, commandTimeout: 15 * time.Second}
}

func (n *NetworkSetup) Capture(ctx context.Context) (DNSState, error) {
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()
	service, err := n.activeService(ctx)
	if err != nil {
		return DNSState{}, err
	}
	servers, err := n.readServers(ctx, service)
	if err != nil {
		return DNSState{}, err
	}
	if len(servers) == 0 {
		return DNSState{Service: service, Kind: KindDHCPEmpty}, nil
	}
	filtered := make([]string, 0, len(servers))
	for _, server := range servers {
		address, _ := netip.ParseAddr(server)
		if address.IsLoopback() || address.IsUnspecified() {
			continue
		}
		filtered = append(filtered, server)
	}
	if len(filtered) == 0 {
		// 类型化：运行时第一步就读它（captureUpstreamFallback），不类型化的话
		// 界面认不出「系统 DNS 已经被别的程序占着」，也就给不出「仍然接管」
		// 的出路（#157）。
		return DNSState{}, fmt.Errorf("%w: system DNS on %q contains only local resolvers; restore it before starting", ErrDNSIsLoopback, service)
	}
	return DNSState{Service: service, Kind: KindManual, Servers: filtered}, nil
}

// CaptureIncludingLocal 原样读出系统 DNS，**不**因为「全是本机地址」而拒绝。
//
// 普通 Capture 遇到本机地址会报错：那是「别接管」的信号。强制接管（用户
// 明确确认「仍然接管」）时要能拿到接管前的样子，恢复时才能原样还回去
// （#157）。
func (n *NetworkSetup) CaptureIncludingLocal(ctx context.Context) (DNSState, error) {
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()
	service, err := n.activeService(ctx)
	if err != nil {
		return DNSState{}, err
	}
	servers, err := n.readServers(ctx, service)
	if err != nil {
		return DNSState{}, err
	}
	if len(servers) == 0 {
		return DNSState{Service: service, Kind: KindDHCPEmpty}, nil
	}
	return DNSState{Service: service, Kind: KindManual, Servers: servers}, nil
}

func (n *NetworkSetup) Set(ctx context.Context, state DNSState) error {
	if err := validateService(state.Service); err != nil {
		return err
	}
	arguments := []string{"-setdnsservers", state.Service}
	switch state.Kind {
	case KindDHCPEmpty:
		arguments = append(arguments, "Empty")
	case KindManual:
		if len(state.Servers) == 0 {
			return fmt.Errorf("manual DNS state requires at least one server")
		}
		for _, server := range state.Servers {
			if _, err := netip.ParseAddr(server); err != nil {
				return fmt.Errorf("invalid DNS server %q: %w", server, err)
			}
		}
		arguments = append(arguments, state.Servers...)
	default:
		return fmt.Errorf("unknown DNS recovery kind %q", state.Kind)
	}
	if n.runner == nil {
		return fmt.Errorf("networksetup is only supported on macOS")
	}
	script := administratorScript(shellCommand("networksetup", arguments...))
	// 提权调用不套短超时：osascript 会阻塞等用户在密码框里输密码，短
	// deadline 会把“人类输密码”的时间算进去，用户超过 15 秒就被杀掉，
	// 看到的只是超时。给一个宽松的上限兜底（授权框一直没人管时不要
	// 永远卡住），边界仍然以调用方的 ctx 为准。
	privilegedCtx, cancel := context.WithTimeout(ctx, n.privilegedTimeout())
	defer cancel()
	output, err := n.runner.Run(privilegedCtx, "/usr/bin/osascript", "-e", script)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			// 超时/取消要保留上下文错误，调用方靠它判断是不是自己放弃的。
			return fmt.Errorf("privileged networksetup %s: %w", arguments[0], ctxErr)
		}
		// 用户取消与授权失败要分开报：取消时系统 DNS 没被改动。
		return fmt.Errorf("privileged networksetup %s: %w", arguments[0], elevate.Classify(err, output))
	}
	return nil
}

func (n *NetworkSetup) Current(ctx context.Context, service string) (DNSState, error) {
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()
	if err := validateService(service); err != nil {
		return DNSState{}, err
	}
	servers, err := n.readServers(ctx, service)
	if err != nil {
		return DNSState{}, err
	}
	if len(servers) == 0 {
		return DNSState{Service: service, Kind: KindDHCPEmpty}, nil
	}
	return DNSState{Service: service, Kind: KindManual, Servers: servers}, nil
}

func (n *NetworkSetup) activeService(ctx context.Context) (string, error) {
	_, service, err := n.activeDevice(ctx)
	return service, err
}

// ActiveService 返回当前活动的网络服务名（默认路由所在设备对应的服务）。
//
// 导出给恢复流程用：用户可能在接管期间换了网络（Wi-Fi → 以太网），
// 那时记录里的服务已经不是活动的那个，只恢复它的话，当前活动服务仍然
// 指着 127.0.0.1 —— 用户没有解析能力。
func (n *NetworkSetup) ActiveService(ctx context.Context) (string, error) {
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()
	return n.activeService(ctx)
}

// activeDevice 返回默认路由所在的设备名（en0 这样的）与它对应的网络
// 服务名（Wi-Fi 这样的）。
//
// VPN / TUN 开启时默认路由在 utun* 这类虚拟隧道接口上，映射不到硬件端口：
// 此时从 `scutil --nwi` 找出实际活跃且在白名单内的物理网络服务（#168）。
// 若默认路由本身已经映射到一个不在白名单内的硬件端口（如 Bluetooth PAN），
// 不做回退，继续按白名单拒绝。
func (n *NetworkSetup) activeDevice(ctx context.Context) (string, string, error) {
	if n.runner == nil {
		return "", "", fmt.Errorf("networksetup is only supported on macOS")
	}
	route, err := n.runner.Run(ctx, "route", "-n", "get", "default")
	if err != nil {
		return "", "", fmt.Errorf("detect default route: %w", err)
	}
	device := ""
	for _, line := range strings.Split(string(route), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "interface:") {
			device = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "interface:"))
		}
	}
	if device == "" {
		return "", "", fmt.Errorf("default route has no interface")
	}
	ports, err := n.runner.Run(ctx, "networksetup", "-listallhardwareports")
	if err != nil {
		return "", "", fmt.Errorf("list hardware ports: %w", err)
	}
	portsText := string(ports)
	service := hardwarePortForDevice(portsText, device)
	if service == "" && isVirtualTunnelDevice(device) {
		return n.fallbackPhysicalDevice(ctx, portsText, device)
	}
	if err := validateService(service); err != nil {
		return "", "", fmt.Errorf("active device %q: %w", device, err)
	}
	return device, service, nil
}

// fallbackPhysicalDevice 在默认路由为虚拟隧道接口（utun* 等）时，通过
// `scutil --nwi` 找出按系统服务顺序排列的首个活跃白名单物理网络服务。
func (n *NetworkSetup) fallbackPhysicalDevice(ctx context.Context, portsText, tunnelDevice string) (string, string, error) {
	nwi, err := n.runner.Run(ctx, "/usr/sbin/scutil", "--nwi")
	if err != nil {
		return "", "", fmt.Errorf("active device %q is a tunnel interface; read active physical interfaces: %w", tunnelDevice, err)
	}
	for _, candidate := range parseNWIActiveDevices(string(nwi)) {
		if candidate == tunnelDevice || isVirtualTunnelDevice(candidate) {
			continue
		}
		service := hardwarePortForDevice(portsText, candidate)
		if service == "" {
			continue
		}
		if err := validateService(service); err != nil {
			continue
		}
		return candidate, service, nil
	}
	return "", "", fmt.Errorf("active device %q is a tunnel interface and no active physical network service is in the Phase 0 allowlist", tunnelDevice)
}

// isVirtualTunnelDevice 判断接口名是不是虚拟隧道接口（如 utun5、ppp0、ipsec0）。
func isVirtualTunnelDevice(device string) bool {
	lower := strings.ToLower(strings.TrimSpace(device))
	for _, prefix := range []string{"utun", "tun", "tap", "ppp", "ipsec", "wg"} {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		suffix := lower[len(prefix):]
		if isDigits(suffix) {
			return true
		}
	}
	return false
}

// isDigits 判断字符串是否非空且全为十进制数字。
func isDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, ch := range value {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

// parseNWIActiveDevices 从 `scutil --nwi` 输出中按优先级提取活跃且可达的
// 接口名。
//
// 优先采用 IPv4 / IPv6 信息块里非 `Not Reachable` 的接口，再以末尾的
// `Network interfaces:` 汇总行兜底（排除已在块中被明确标为不可达的接口）。
func parseNWIActiveDevices(output string) []string {
	active := make([]string, 0, 4)
	seen := map[string]bool{}
	reachable := map[string]bool{}
	unreachable := map[string]bool{}
	var summary []string

	current := ""
	currentUnreachable := false
	flush := func() {
		if current == "" {
			return
		}
		if currentUnreachable {
			unreachable[current] = true
		} else {
			reachable[current] = true
			if !seen[current] {
				seen[current] = true
				active = append(active, current)
			}
		}
		current = ""
		currentUnreachable = false
	}

	for _, rawLine := range strings.Split(output, "\n") {
		if match := nwiSummaryPattern.FindStringSubmatch(rawLine); match != nil {
			flush()
			summary = append(summary, strings.Fields(match[1])...)
			continue
		}
		if match := nwiInterfaceFlagsPattern.FindStringSubmatch(rawLine); match != nil {
			flush()
			if !strings.EqualFold(match[1], "REACH") {
				current = match[1]
				currentUnreachable = false
			}
			continue
		}
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "REACH ") || strings.HasPrefix(trimmed, "IPv4 ") || strings.HasPrefix(trimmed, "IPv6 ") {
			flush()
			continue
		}
		if current != "" && strings.HasPrefix(trimmed, "reach") && strings.Contains(trimmed, "Not Reachable") {
			currentUnreachable = true
		}
	}
	flush()

	for _, device := range summary {
		if seen[device] || (unreachable[device] && !reachable[device]) {
			continue
		}
		seen[device] = true
		active = append(active, device)
	}
	return active
}

func (n *NetworkSetup) readServers(ctx context.Context, service string) ([]string, error) {
	if n.runner == nil {
		return nil, fmt.Errorf("networksetup is only supported on macOS")
	}
	output, err := n.runner.Run(ctx, "networksetup", "-getdnsservers", service)
	if err != nil {
		return nil, fmt.Errorf("get DNS servers for %q: %w", service, err)
	}
	text := strings.TrimSpace(string(output))
	if text == "" || strings.Contains(text, "There aren't any DNS Servers set") {
		return nil, nil
	}
	var servers []string
	for _, line := range strings.Split(text, "\n") {
		server := strings.TrimSpace(line)
		if server == "" {
			continue
		}
		if _, err := netip.ParseAddr(server); err != nil {
			return nil, fmt.Errorf("invalid DNS server %q from networksetup: %w", server, err)
		}
		servers = append(servers, server)
	}
	return servers, nil
}

// privilegedTimeout 是提权调用的宽松上限。
//
// 授权框要留够时间让人输密码，所以给 5 分钟；但不能没有上限：调用方传了
// context.Background() 时，授权框被忽略会让调用永远卡住。
func (n *NetworkSetup) privilegedTimeout() time.Duration {
	return 5 * time.Minute
}

func (n *NetworkSetup) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := n.commandTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return context.WithTimeout(ctx, timeout)
}

func hardwarePortForDevice(output, device string) string {
	currentPort := ""
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Hardware Port:") {
			currentPort = strings.TrimSpace(strings.TrimPrefix(line, "Hardware Port:"))
			continue
		}
		if strings.HasPrefix(line, "Device:") && strings.TrimSpace(strings.TrimPrefix(line, "Device:")) == device {
			return currentPort
		}
	}
	return ""
}

// ValidateDNSState 检查一份系统 DNS 状态是否合法。
//
// 记录文件可能被篡改或损坏：把非法地址写进系统设置会让恢复直接失败，系
// 统 DNS 就卡在 127.0.0.1。
func ValidateDNSState(state DNSState) error {
	if err := ValidateService(state.Service); err != nil {
		return err
	}
	switch state.Kind {
	case KindDHCPEmpty:
		return nil
	case KindManual:
		if len(state.Servers) == 0 {
			return fmt.Errorf("manual DNS state requires at least one server")
		}
		for _, server := range state.Servers {
			if _, err := netip.ParseAddr(server); err != nil {
				return fmt.Errorf("invalid DNS server %q: %w", server, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("unknown DNS recovery kind %q", state.Kind)
	}
}

// ValidateService 检查网络服务名是否在允许列表里。
//
// 记录文件可能被篡改或损坏：把 DNS 写到任意网络服务、写入非法地址都可能
// 把用户的网络配置搞坏，所以写之前必须过白名单。
func ValidateService(service string) error {
	return validateService(service)
}

func validateService(service string) error {
	allowed := map[string]bool{
		"Wi-Fi":                    true,
		"Ethernet":                 true,
		"USB 10/100/1000 LAN":      true,
		"USB 10/100/1000 Ethernet": true,
		"Thunderbolt Bridge":       true,
		"Thunderbolt Ethernet":     true,
	}
	if !allowed[service] {
		return fmt.Errorf("network service %q is not in the Phase 0 allowlist", service)
	}
	return nil
}
