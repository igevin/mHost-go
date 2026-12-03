//go:build darwin

package desktop

import (
	"context"
	"os/exec"
	"time"
)

// revealTimeout 是「在 Finder 中打开」的时间上限。
//
// 启动 Finder 是秒级的事，但不该让界面等它：失败了就当没发生。
const revealTimeout = 5 * time.Second

// revealInFinder 在 Finder 里打开一个目录或文件。
//
// 用系统的 open 命令（不是自己拼路径去调 NSWorkspace）：open 认识
// 各种特殊目录，失败时也不该弹错误框。
func revealInFinder(path string) error {
	if path == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), revealTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, "/usr/bin/open", path)
	return command.Run()
}
