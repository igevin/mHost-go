//go:build !darwin

package dnsguardian

import (
	"context"
	"fmt"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
)

// systemDNSImpl 在非 macOS 上不支持。
type systemDNSImpl struct{}

// Current 在非 macOS 上不支持。
func (s systemDNSImpl) Current(context.Context, string) (dnslifecycle.DNSState, error) {
	return dnslifecycle.DNSState{}, fmt.Errorf("system DNS access is only supported on macOS")
}

// Restore 在非 macOS 上不支持。
func (s systemDNSImpl) Restore(context.Context, dnslifecycle.DNSState) error {
	return fmt.Errorf("system DNS access is only supported on macOS")
}

// systemDNS 返回当前平台的系统 DNS 实现。
func systemDNS() systemDNSImpl {
	return systemDNSImpl{}
}

// processAlive 在非 macOS 上不做进程探测：提权 proxy 只在 macOS 上跑。
func processAlive(string) func(int) bool {
	return func(int) bool { return true }
}
