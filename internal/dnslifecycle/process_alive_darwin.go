//go:build darwin

package dnslifecycle

import (
	"errors"
	"syscall"
)

// defaultProcessAlive 判断进程是否还活着。
func defaultProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
