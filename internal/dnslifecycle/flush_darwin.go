//go:build darwin

package dnslifecycle

import "context"

// FlushSystemDNSCache 刷新 macOS 的系统 DNS 缓存，并保证接管没有被刷新
// 动作破坏。
//
// 逻辑在 flush.go（与平台无关，用命令执行器抽象，便于测试）；这里只是
// darwin 的入口。
func FlushSystemDNSCache(ctx context.Context, service string) error {
	return NewSystemDNSCacheFlusher().Flush(ctx, service)
}
