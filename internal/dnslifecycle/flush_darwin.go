//go:build darwin

package dnslifecycle

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
)

// FlushSystemDNSCache 刷新 macOS 的系统 DNS 缓存。
//
// 两条命令都要（Apple HT202516 的口径）：dscacheutil 清缓存目录，
// HUP mDNSResponder 让它丢掉已缓存的应答。只跑一个清不干净 ——
// 用户会看到“规则明明改了，域名还是旧结果”。
//
// 调用方必须是 root（提权 proxy）：普通用户 killall mDNSResponder 会
// 失败。这个函数不自己提权，也就不会弹授权框。
func FlushSystemDNSCache(ctx context.Context) error {
	var errs []error
	for _, command := range [][]string{
		{"/usr/bin/dscacheutil", "-flushcache"},
		{"/usr/bin/killall", "-HUP", "mDNSResponder"},
	} {
		if output, err := exec.CommandContext(ctx, command[0], command[1:]...).CombinedOutput(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w: %s", command[0], err, output))
		}
	}
	return errors.Join(errs...)
}
