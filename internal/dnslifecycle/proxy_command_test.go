package dnslifecycle

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestProxyCommandStartsWithoutNohup(t *testing.T) {
	// 真机回归：macOS 的 nohup 会无条件 detach 控制终端，在 osascript
	// "do shell script ... with administrator privileges" 的环境里直接
	// 报错退出（can't detach from console），proxy 起不来。启动命令不能
	// 再把它加回来。
	command := proxyCommand("/Applications/mHost-go.app/Contents/Resources/bin/mhost-dns-proxy", "/tmp/mhost-dns", ProxyContext{})
	if strings.Contains(command, "nohup") {
		t.Fatalf("command = %q, must not use nohup", command)
	}
	if !strings.Contains(command, "</dev/null") {
		t.Fatalf("command = %q, stdin must be redirected", command)
	}
	if !strings.HasSuffix(command, "& echo $!") {
		t.Fatalf("command = %q, must background the proxy and print its pid", command)
	}
	for _, want := range []string{
		"'-listen' '127.0.0.1:53'",
		"'-flush-file' '" + filepath.Join("/tmp/mhost-dns", proxyFlushFile) + "'",
		"'-target' '127.0.0.1:1053'",
		">'" + filepath.Join("/tmp/mhost-dns", proxyLogFile) + "'",
	} {
		if !strings.Contains(command, want) {
			t.Fatalf("command = %q, want %q", command, want)
		}
	}
}
