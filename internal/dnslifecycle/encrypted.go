package dnslifecycle

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// EncryptedDNSState 描述系统自带加密 DNS（DoH）的状态。
type EncryptedDNSState struct {
	// Enabled 表示探测到加密 DNS 开着。
	Enabled bool
	// Servers 是探测到的 DoH 服务器地址。
	Servers []string
	// Sources 说明判定依据，便于在 UI 上说清楚“为什么这么认为”。
	Sources []string
}

// EncryptedDNSDetector 探测 macOS 自带的加密 DNS。
//
// 系统自带 DoH 开着时，系统的解析请求可能直接走 DoH，不经过本机的
// 127.0.0.1 proxy：那样 DNS 规则就管不到这些域名了。所以启用接管之前
// 要探测一次，明确告诉用户。
//
// 探测是尽力而为的启发式：不同 macOS 版本把加密 DNS 的状态放在不同的
// 地方（scutil 的 resolver 段、/etc/resolver 下的 plist），所以两条通道
// 都看，并把判定依据记下来。
type EncryptedDNSDetector struct {
	runner      CommandRunner
	resolverDir string
}

// NewEncryptedDNSDetector 创建探测器，使用系统命令与系统 resolver 目录。
func NewEncryptedDNSDetector() *EncryptedDNSDetector {
	return &EncryptedDNSDetector{runner: newSystemRunner(), resolverDir: "/etc/resolver"}
}

// NewEncryptedDNSDetectorWithRunner 创建探测器，指定命令执行器与 resolver
// 目录。主要给测试用。
func NewEncryptedDNSDetectorWithRunner(runner CommandRunner, resolverDir string) *EncryptedDNSDetector {
	return &EncryptedDNSDetector{runner: runner, resolverDir: resolverDir}
}

// dohURLPattern 匹配 scutil 输出里的 DoH 服务器地址。
var dohURLPattern = regexp.MustCompile(`https://[^\s,]+`)

// Detect 探测加密 DNS 是否开启。
func (d *EncryptedDNSDetector) Detect(ctx context.Context) (EncryptedDNSState, error) {
	state := EncryptedDNSState{}
	if d.runner == nil {
		return state, fmt.Errorf("encrypted DNS detection is only supported on macOS")
	}
	output, err := d.runner.Run(ctx, "/usr/sbin/scutil", "--dns")
	if err != nil {
		return state, fmt.Errorf("read DNS configuration: %w", err)
	}
	text := string(output)
	servers := dohURLPattern.FindAllString(text, -1)
	if strings.Contains(strings.ToLower(text), "encrypted") || len(servers) > 0 {
		// 出现 “encrypted” 标记，或 resolver 里直接就是 DoH 地址，都说明
		// 加密 DNS 开着。
		state.Enabled = true
		state.Sources = append(state.Sources, "scutil")
	}
	state.Servers = append(state.Servers, servers...)

	plistEnabled, err := d.resolverPlistEnabled()
	if err != nil {
		return state, err
	}
	if plistEnabled {
		state.Enabled = true
		state.Sources = append(state.Sources, "resolver-plist")
	}
	state.Servers = uniqueStrings(state.Servers)
	return state, nil
}

// resolverPlistEnabled 检查 /etc/resolver 下的解析配置里有没有加密标记。
func (d *EncryptedDNSDetector) resolverPlistEnabled() (bool, error) {
	if d.resolverDir == "" {
		return false, nil
	}
	entries, err := os.ReadDir(d.resolverDir)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("read resolver directory: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".plist") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(d.resolverDir, entry.Name()))
		if err != nil {
			continue
		}
		if strings.Contains(string(data), "<key>encrypted</key>") {
			return true, nil
		}
	}
	return false, nil
}

// uniqueStrings 去重并保持顺序。
func uniqueStrings(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || slices.Contains(result, value) {
			continue
		}
		result = append(result, value)
	}
	return result
}
