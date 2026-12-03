//go:build !darwin

package dnslifecycle

import "context"

// FlushSystemDNSCache 在非 macOS 平台没事可做：系统 DNS 接管本来就只
// 支持 macOS。
func FlushSystemDNSCache(context.Context, string) error { return nil }
