package dnslifecycle

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/igevin/mHost-go/internal/elevate"
)

const (
	proxyReadyFile    = "proxy.ready"
	proxyPIDFile      = "proxy.pid"
	proxyShutdownFile = "proxy.shutdown"
	proxyFlushFile    = "proxy.flush"
	proxyLogFile      = "proxy.log"
)

// ProxyContext 是启动 proxy 时要告诉它的上下文。
type ProxyContext struct {
	// OwnerPID 是应用进程的 PID。
	//
	// proxy 以 root 运行，主人消失时它能自己把系统 DNS 恢复回去，不用再
	// 等应用下一次启动。
	OwnerPID int
	// OwnerInstance 是应用的实例标识。
	//
	// PID 会被复用：只比 PID 的话，旧 proxy 会把新会话当成“主人还活着”
	// 而一直不恢复系统 DNS。
	OwnerInstance string
	// OwnerPath 是应用的可执行路径，用来确认这个 PID 确实还是那个应用。
	OwnerPath string
	// RecoveryFile 是恢复记录的文件路径，proxy 从里面读出接管前的 DNS。
	RecoveryFile string
}

// ProxyContextAware 可选：启动器需要在启动 proxy 前拿到上下文。
type ProxyContextAware interface {
	SetProxyContext(ProxyContext)
}

// privilegedTimeout 是提权调用的宽松上限。
//
// 授权框要留够时间让人输密码；但不能没有上限：调用方传了
// context.Background() 时，授权框被忽略会让调用永远卡住。
const privilegedTimeout = 5 * time.Minute

type OSProxyLauncher struct {
	proxyPath  string
	runtimeDir string
	// proxyContext 是启动 proxy 时要传给它的上下文。
	proxyContext ProxyContext
}

func NewOSProxyLauncher(proxyPath, runtimeDir string) *OSProxyLauncher {
	return &OSProxyLauncher{proxyPath: proxyPath, runtimeDir: runtimeDir}
}

func (l *OSProxyLauncher) path(name string) string {
	return filepath.Join(l.runtimeDir, name)
}

func proxyCommand(proxyPath, runtimeDir string, proxyContext ProxyContext) string {
	arguments := []string{
		proxyPath,
		"-listen", "127.0.0.1:53",
		"-target", "127.0.0.1:1053",
		"-ready-file", filepath.Join(runtimeDir, proxyReadyFile),
		"-shutdown-file", filepath.Join(runtimeDir, proxyShutdownFile),
		"-flush-file", filepath.Join(runtimeDir, proxyFlushFile),
	}
	if proxyContext.OwnerPID > 0 && proxyContext.RecoveryFile != "" {
		// 主人没了就让 proxy 自己恢复系统 DNS：应用被 kill -9、崩溃或登出
		// 时，proxy 不会跟着死，系统 DNS 不能一直指着 127.0.0.1。
		arguments = append(arguments,
			"-owner-pid", strconv.Itoa(proxyContext.OwnerPID),
			"-recovery-file", proxyContext.RecoveryFile,
		)
		if proxyContext.OwnerInstance != "" {
			arguments = append(arguments, "-owner-instance", proxyContext.OwnerInstance)
		}
		if proxyContext.OwnerPath != "" {
			arguments = append(arguments, "-owner-path", proxyContext.OwnerPath)
		}
	}
	for index := range arguments {
		arguments[index] = shellQuote(arguments[index])
	}
	// 不用 nohup：macOS 的 nohup 会无条件 detach 控制终端，而
	// osascript "do shell script ... with administrator privileges" 的环境
	// 里没有控制终端，nohup 直接报错退出（真机实测：
	// "nohup: can't detach from console: No such process"），proxy 根本没
	// 启动。这里也不需要它：进程没有控制终端，不会收到 SIGHUP；shell
	// 退出后由 launchd 收养。
	//
	// stdin/stdout/stderr 全部重定向：后台进程若继承 do shell script 的
	// 管道，osascript 会一直等它结束，启动就卡死了。
	return strings.Join(arguments, " ") + " >" + shellQuote(filepath.Join(runtimeDir, proxyLogFile)) + " 2>&1 </dev/null & echo $!"
}

// administratorScript 构造提权执行的 AppleScript。
//
// 用共享的模板：关闭 AppleScript 默认的 120 秒超时，别让用户在密码框里
// 输入时被超时打断。
func administratorScript(command string) string {
	return elevate.Script(command)
}

func shellCommand(name string, arguments ...string) string {
	parts := append([]string{name}, arguments...)
	for index := range parts {
		parts[index] = shellQuote(parts[index])
	}
	return strings.Join(parts, " ")
}

func shellQuote(value string) string {
	if value == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func validateProxyExecutable(path string) error {
	if path == "" {
		return fmt.Errorf("DNS proxy path is empty")
	}
	return nil
}

// sameExecutable 判断 ps 报告的可执行路径是不是我们期望的那个。
func sameExecutable(command string, expected string) bool {
	return SameExecutable(command, expected)
}

// SameExecutable 判断 ps 报告的可执行路径是不是我们期望的那个。
//
// 比对完整路径而不是文件名：只比名字的话，别人放一个同名文件就能骗过
// 身份检查，我们会去停一个不属于本应用的进程。
func SameExecutable(command string, expected string) bool {
	command = strings.TrimSpace(command)
	if command == "" || expected == "" {
		return false
	}
	if filepath.Clean(command) == filepath.Clean(expected) {
		return true
	}
	// 路径可能经过软链接（尤其是 /tmp 里的临时目录），解引用后再比一次。
	resolvedCommand, commandErr := filepath.EvalSymlinks(command)
	resolvedExpected, expectedErr := filepath.EvalSymlinks(expected)
	if commandErr != nil || expectedErr != nil {
		return false
	}
	return filepath.Clean(resolvedCommand) == filepath.Clean(resolvedExpected)
}
