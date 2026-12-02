//go:build darwin

package dnslifecycle

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// defaultProcessInspector 判断某个 PID 是不是本应用（应用主进程）。
//
// 记录里的 owner PID 是应用进程的 PID，所以要比对应用自己的可执行路径。
// PID 会被复用：owner 进程退了之后，PID 可能归了别的程序，只看存活会
// 把不相干的进程当成另一个实例。
type defaultProcessInspector struct{}

// OwnedByApp 判断 pid 是否是本应用进程。
func (defaultProcessInspector) OwnedByApp(pid int) bool {
	if pid <= 0 {
		return false
	}
	self, err := os.Executable()
	if err != nil {
		return false
	}
	output, err := exec.Command("/bin/ps", "-p", strconv.Itoa(pid), "-o", "comm=").CombinedOutput()
	if err != nil {
		return false
	}
	return sameExecutable(string(output), self)
}

// defaultProcessAlive 判断进程是否还活着。
func defaultProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
