package alphaboot

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/igevin/mHost-go/internal/adblock"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsprobe"
	"github.com/igevin/mHost-go/internal/dnsreload"
	"github.com/igevin/mHost-go/internal/dnsrule"
	"github.com/igevin/mHost-go/internal/dnsruntime"
	"github.com/igevin/mHost-go/internal/storage"
)

// helperExecutableName 是提权 proxy 的可执行文件名。
//
// 它被打包进 .app 的 Contents/Resources/bin/：提权时要用另一个进程
// 监听 53 端口，应用自己不能有那个权限。
const helperExecutableName = "mhost-dns-proxy"

// dnsRuntime 组装 DNS 模式的运行时。
//
// 组装失败不算致命：DNS 模式是可选功能，起不来时应用照常可用，只是
// DNS 页没有状态与开关。错误作为 issue 返回给界面。
func dnsRuntime(dataDir string, adBlockEngine *adblock.Engine, waitAdBlockReady func(context.Context) error) (*dnsruntime.Runtime, *dnsreload.Controller, []app.StorageIssue, error) {
	proxyPath, err := helperExecutablePath()
	if err != nil {
		return nil, nil, nil, err
	}
	if proxyPath == "" {
		return nil, nil, nil, fmt.Errorf("the DNS helper (%s) is missing from the application bundle (for development, use make run-dns)", helperExecutableName)
	}
	runtimeDir := filepath.Join(dataDir, "dns")
	store := dnslifecycle.NewFileStore(runtimeDir)
	systemDNS := dnslifecycle.NewNetworkSetup()
	launcher := dnslifecycle.NewOSProxyLauncher(proxyPath, runtimeDir)
	upstream := dnslifecycle.NewUpstreamSource()
	// 可达性探测器：上游地址「还在」不等于「还通」。沿用上一次读到的上游
	// 之前先探一次，运行时也周期性地探当前上游（#158）。
	prober := dnsprobe.NewUDPProber(dnsprobe.Options{})
	upstream.SetProber(prober)

	source := dnsreload.NewSource(filepath.Join(dataDir, storage.DirProfiles, string(storage.ModeDNS)))
	// 目录先建出来：用户第一次建 DNS Profile 时不用等第一次写入失败。
	_ = os.MkdirAll(filepath.Join(dataDir, storage.DirProfiles, string(storage.ModeDNS)), 0o700)

	var issues []app.StorageIssue
	rules, err := source.Load()
	switch {
	case rules == nil:
		// 整批规则读不出来（目录读不了、JSON 坏掉）：一条规则都用不上。
		// 问题必须可见：规则文件坏了而界面不说，用户只看到“DNS 模式
		// 运行中”却一条规则都不生效。文件监视器只在内容变化时才重载，
		// 所以这条错误不会自己消失。
		issues = append(issues, app.StorageIssue{
			Code: "dns_rules_unreadable", Severity: app.SeverityError,
			Message: "The DNS rules could not be loaded",
			Detail:  errorDetail(err), Recoverable: true,
		})
		rules = dnsrule.NewRuleSet("fs-empty", nil)
	case err != nil:
		// 部分规则有问题（某条规则的域名非法）：其余规则照常生效。
		// 说成“完全加载不出来”就是骗用户了 —— 大多数规则已经在工作。
		issues = append(issues, app.StorageIssue{
			Code: "dns_rules_partially_broken", Severity: app.SeverityWarning,
			Message: "Some DNS rules were skipped",
			Detail:  errorDetail(err), Recoverable: true,
		})
	}
	runtime, err := dnsruntime.New(dnsruntime.Options{
		Store:          store,
		SystemDNS:      systemDNS,
		Launcher:       launcher,
		UpstreamSource: upstream,
		LocalAddresses: localAddresses,
		Rules:          rules,
		EncryptedDNS:   dnslifecycle.NewEncryptedDNSDetector(),
		// DNS 模式的设置（当前只有「公共兜底」开关）与恢复记录放在一起。
		SettingsPath: dnsruntime.SettingsPath(runtimeDir),
		// 广告屏蔽的引擎由 adblocksvc 长期持有：规则与开关变化在引擎内部
		// 原子换入，运行中的本地 DNS server 立刻生效。
		AdBlock:          adBlockEngine,
		WaitAdBlockReady: waitAdBlockReady,
		UpstreamProber:   prober,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	controller := dnsreload.NewController(source, runtime)
	return runtime, controller, issues, nil
}

// errorDetail 取错误的可读说明。
func errorDetail(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// helperExecutablePath 找出提权 helper。
//
// 正常路径：可执行文件在 .app 的 Contents/MacOS/ 下，helper 在
// Contents/Resources/bin/。
//
// 开发路径：go run 时没有 app bundle，用 MHOST_DNS_PROXY 显式指定 helper
// （make run-dns 会自动构建并设置）。显式指定了却不可用必须报错 ——
// 静默回退会让开发者以为自己在测刚改的 helper，实际不是。
//
// 这不改变权限模型：helper 仍由 osascript 提权启动，用户照样要过授权框。
func helperExecutablePath() (string, error) {
	if override := os.Getenv("MHOST_DNS_PROXY"); override != "" {
		if !filepath.IsAbs(override) {
			return "", fmt.Errorf("MHOST_DNS_PROXY must be an absolute path, got %q", override)
		}
		info, err := os.Stat(override)
		if err != nil {
			return "", fmt.Errorf("MHOST_DNS_PROXY points at an unusable helper: %w", err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return "", fmt.Errorf("MHOST_DNS_PROXY must point at an executable file: %s", override)
		}
		return filepath.Clean(override), nil
	}
	executable, err := os.Executable()
	if err != nil {
		return "", nil
	}
	candidate := filepath.Join(filepath.Dir(executable), "..", "Resources", "bin", helperExecutableName)
	info, err := os.Stat(candidate)
	if err != nil || info.IsDir() {
		return "", nil
	}
	return filepath.Clean(candidate), nil
}

// localAddresses 列出本机地址：上游里要把这些地址剔掉，否则系统 DNS
// 指向 127.0.0.1 时会把自己当上游。
func localAddresses() ([]netip.Addr, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var addresses []netip.Addr
	for _, item := range interfaces {
		list, err := item.Addrs()
		if err != nil {
			continue
		}
		for _, address := range list {
			parsed, ok := netip.AddrFromSlice(addressToSlice(address))
			if !ok {
				continue
			}
			parsed = parsed.Unmap()
			if parsed.IsLoopback() {
				continue
			}
			addresses = append(addresses, parsed)
		}
	}
	return addresses, nil
}

// addressToSlice 把 net.Addr 转成字节切片。
func addressToSlice(address net.Addr) []byte {
	switch typed := address.(type) {
	case *net.IPNet:
		return typed.IP
	case *net.IPAddr:
		return typed.IP
	default:
		return nil
	}
}
