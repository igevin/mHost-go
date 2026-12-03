package dnslifecycle

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// 刷系统 DNS 缓存（#116）：写回接管之后必须读回验证。
//
// 项目里所有改系统设置的写入都读回验证（接管 → verifyLoopback、恢复 →
// 读回比对）。刷缓存把接管写回去这一处以前只信命令的退出码：失败后果
// 正是「DNS 模式显示运行中、规则一条都不生效」，而且是静默的。

// flushRunner 是刷缓存用的命令替身：按命令串给出输出，并记录调用顺序。
type flushRunner struct {
	// responses 是「命令 空格 参数」→ 输出的映射。
	responses map[string]string
	// errors 是「命令 空格 参数」→ 错误的映射。
	errors map[string]error
	// commands 记录调用过的命令。
	commands []string
}

func (r *flushRunner) Run(_ context.Context, name string, arguments ...string) ([]byte, error) {
	key := name + " " + strings.Join(arguments, " ")
	r.commands = append(r.commands, key)
	if err, ok := r.errors[key]; ok {
		return nil, err
	}
	if response, ok := r.responses[key]; ok {
		return []byte(response), nil
	}
	return nil, errors.New("unexpected command: " + key)
}

// ran 判断某个命令跑过没有。
func (r *flushRunner) ran(key string) bool {
	for _, command := range r.commands {
		if command == key {
			return true
		}
	}
	return false
}

const flushCache = "/usr/bin/dscacheutil -flushcache"
const flushHUP = "/usr/bin/killall -HUP mDNSResponder"

func serviceServersCommand(service string) string {
	return "/usr/sbin/networksetup -getdnsservers " + service
}

func setServersCommand(service string) string {
	return "/usr/sbin/networksetup -setdnsservers " + service + " 127.0.0.1"
}

// TestFlushKeepsTheTakeoverWhenHupUndoesIt HUP 撤销接管 → 写回去 → 读回
// 验证通过 → 没有错误。
func TestFlushKeepsTheTakeoverWhenHupUndoesIt(t *testing.T) {
	runner := &flushRunner{responses: map[string]string{
		flushCache:                 "",
		flushHUP:                   "",
		setServersCommand("Wi-Fi"): "",
	}}
	flusher := NewSystemDNSCacheFlusherWithRunner(&sequenceRunner{
		base: runner,
		// 刷新前有接管，刷新后没了，写回之后回来了。
		output: []string{"127.0.0.1\n", "8.8.8.8\n", "127.0.0.1\n"},
	})
	err := flusher.Flush(context.Background(), "Wi-Fi")
	if err != nil {
		t.Fatalf("flush: %v", err)
	}
	if !runner.ran(setServersCommand("Wi-Fi")) {
		t.Fatalf("the takeover was not written back: %v", runner.commands)
	}
}

// sequenceRunner 按 getdnsservers 的调用次数依次返回不同输出。
type sequenceRunner struct {
	base   *flushRunner
	reads  int
	output []string
}

func (r *sequenceRunner) Run(ctx context.Context, name string, arguments ...string) ([]byte, error) {
	key := name + " " + strings.Join(arguments, " ")
	if key == serviceServersCommand("Wi-Fi") {
		r.reads++
		if r.reads-1 < len(r.output) {
			return []byte(r.output[r.reads-1]), nil
		}
		return []byte(r.output[len(r.output)-1]), nil
	}
	return r.base.Run(ctx, name, arguments...)
}

// TestFlushReportsAFailedWriteBack 写回命令失败 → 错误要说清「接管没能
// 恢复」。
func TestFlushReportsAFailedWriteBack(t *testing.T) {
	runner := &flushRunner{
		responses: map[string]string{flushCache: "", flushHUP: ""},
		errors:    map[string]error{setServersCommand("Wi-Fi"): errors.New("networksetup: no such service")},
	}
	flusher := NewSystemDNSCacheFlusherWithRunner(&sequenceRunner{
		base:   runner,
		output: []string{"127.0.0.1\n", "8.8.8.8\n"},
	})
	err := flusher.Flush(context.Background(), "Wi-Fi")
	if err == nil {
		t.Fatal("a failed write-back must be reported")
	}
	if !strings.Contains(err.Error(), "could not be restored") {
		t.Fatalf("the error does not say the takeover was not restored: %v", err)
	}
}

// TestFlushVerifiesTheWriteBack 写回命令返回成功，但读回不是 127.0.0.1
// → 必须报错（命令成功不等于设置生效）。
func TestFlushVerifiesTheWriteBack(t *testing.T) {
	runner := &flushRunner{
		responses: map[string]string{flushCache: "", flushHUP: "", setServersCommand("Wi-Fi"): ""},
	}
	flusher := NewSystemDNSCacheFlusherWithRunner(&sequenceRunner{
		base: runner,
		// 刷新前有接管，刷新后没了，写回之后**还是没有**。
		output: []string{"127.0.0.1\n", "8.8.8.8\n", "8.8.8.8\n"},
	})
	err := flusher.Flush(context.Background(), "Wi-Fi")
	if err == nil {
		t.Fatal("a write-back that did not take effect must be reported")
	}
	if !strings.Contains(err.Error(), "could not be restored") {
		t.Fatalf("the error does not say the takeover was not restored: %v", err)
	}
}

// TestFlushSkipsTheHupWhenTheTakeoverIsGone 接管本来就不在（用户改了
// DNS）→ 只清缓存，不 HUP、不碰用户的设置。
func TestFlushSkipsTheHupWhenTheTakeoverIsGone(t *testing.T) {
	runner := &flushRunner{
		responses: map[string]string{
			flushCache:                     "",
			serviceServersCommand("Wi-Fi"): "8.8.8.8\n",
		},
	}
	flusher := NewSystemDNSCacheFlusherWithRunner(runner)
	if err := flusher.Flush(context.Background(), "Wi-Fi"); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if runner.ran(flushHUP) {
		t.Fatalf("the HUP ran although there is no takeover: %v", runner.commands)
	}
	if runner.ran(setServersCommand("Wi-Fi")) {
		t.Fatalf("the settings were touched although there is no takeover: %v", runner.commands)
	}
}

// TestFlushWithoutAServiceOnlyClearsTheCache 不知道接管在哪个服务上 →
// 只清缓存。
func TestFlushWithoutAServiceOnlyClearsTheCache(t *testing.T) {
	runner := &flushRunner{responses: map[string]string{flushCache: ""}}
	flusher := NewSystemDNSCacheFlusherWithRunner(runner)
	if err := flusher.Flush(context.Background(), ""); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if !runner.ran(flushCache) {
		t.Fatalf("the cache was not flushed: %v", runner.commands)
	}
	if runner.ran(flushHUP) {
		t.Fatalf("the HUP ran without knowing the service: %v", runner.commands)
	}
}

// TestFlushTreatsALocalizedNoticeAsNoServers 非英文系统上
// networksetup 的提示是本地化的 → 当成「没有服务器」，不是「一个叫这
// 句话的服务器」，也不是错误。
func TestFlushTreatsALocalizedNoticeAsNoServers(t *testing.T) {
	runner := &flushRunner{
		responses: map[string]string{
			flushCache:                     "",
			serviceServersCommand("Wi-Fi"): "未设置 DNS 服务器。\n",
		},
	}
	flusher := NewSystemDNSCacheFlusherWithRunner(runner)
	if err := flusher.Flush(context.Background(), "Wi-Fi"); err != nil {
		t.Fatalf("a localized notice must not fail the flush: %v", err)
	}
	if runner.ran(flushHUP) {
		t.Fatalf("the HUP ran although there is no takeover: %v", runner.commands)
	}
}
