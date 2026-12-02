package alphaboot

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/dnslifecycle"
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
func dnsRuntime(dataDir string) (*dnsruntime.Runtime, *dnsreload.Controller, []app.StorageIssue, error) {
	proxyPath := helperExecutablePath()
	if proxyPath == "" {
		return nil, nil, nil, fmt.Errorf("the DNS helper (%s) is missing from the application bundle", helperExecutableName)
	}
	runtimeDir := filepath.Join(dataDir, "dns")
	store := dnslifecycle.NewFileStore(runtimeDir)
	systemDNS := dnslifecycle.NewNetworkSetup()
	launcher := dnslifecycle.NewOSProxyLauncher(proxyPath, runtimeDir)
	upstream := dnslifecycle.NewUpstreamSource()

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

// helperExecutablePath 找出打包里的提权 helper。
//
// 可执行文件在 .app 的 Contents/MacOS/ 下，helper 在 Contents/Resources/bin/：
// 开发时（go run）两者都不存在，那就没有 DNS 模式。
func helperExecutablePath() string {
	executable, err := os.Executable()
	if err != nil {
		return ""
	}
	candidate := filepath.Join(filepath.Dir(executable), "..", "Resources", "bin", helperExecutableName)
	info, err := os.Stat(candidate)
	if err != nil || info.IsDir() {
		return ""
	}
	return filepath.Clean(candidate)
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
