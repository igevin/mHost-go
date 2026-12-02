//go:build !darwin

package dnslifecycle

import (
	"context"
	"fmt"
)

func (l *OSProxyLauncher) Start(context.Context) (ProxyProcess, error) {
	return nil, fmt.Errorf("privileged DNS proxy is only supported on macOS")
}

func (l *OSProxyLauncher) StopStale(context.Context) error {
	return fmt.Errorf("stale proxy cleanup is only supported on macOS")
}

// OwnedByApp 在非 macOS 上不做进程身份判断。
func (l *OSProxyLauncher) OwnedByApp(int) bool {
	return false
}
