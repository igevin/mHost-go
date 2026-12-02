//go:build !darwin

package dnslifecycle

// defaultProcessAlive 在非 macOS 上不做进程探测：只有 macOS 会改系统 DNS。
func defaultProcessAlive(int) bool {
	return false
}
