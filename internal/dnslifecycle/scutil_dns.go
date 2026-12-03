package dnslifecycle

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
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
	matches := scutilNameserverPattern.FindAllStringSubmatch(output, -1)
	servers := make([]string, 0, len(matches))
	seen := map[string]bool{}
	for _, match := range matches {
		address, err := netip.ParseAddr(match[1])
		if err != nil {
			continue
		}
		if address.IsLoopback() || address.IsUnspecified() {
			continue
		}
		text := address.String()
		if seen[text] {
			continue
		}
		seen[text] = true
		servers = append(servers, text)
	}
	return servers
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
