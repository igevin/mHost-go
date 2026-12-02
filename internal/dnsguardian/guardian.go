// Package dnsguardian 让提权的 DNS proxy 在主人消失时把系统 DNS 恢复
// 回去。
//
// 应用进程被 kill -9、崩溃或登出时，提权 proxy 不会跟着死（它不是应用
// 的子进程，是 AppleScript 拉起来的）。这时系统 DNS 还指着 127.0.0.1，
// 而 127.0.0.1 上已经没人应答了 —— 用户会彻底没有解析能力。
//
// proxy 本身是 root，恢复系统 DNS 不需要再弹授权框：主人一消失，它就
// 把系统 DNS 写回接管前的状态，然后退出。
package dnsguardian

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/igevin/mHost-go/internal/dnslifecycle"
)

// Guardian 盯着主人进程，主人没了就恢复系统 DNS。
type Guardian struct {
	// OwnerPID 是应用进程的 PID。
	OwnerPID int
	// OwnerInstance 是应用的实例标识。
	//
	// PID 会被复用：只比 PID 的话，旧 proxy 会把新会话当成“主人还活着”
	// 而一直不恢复系统 DNS。
	OwnerInstance string
	// OwnerPath 是应用的可执行路径，用来确认这个 PID 确实还是那个应用。
	OwnerPath string
	// Original 是接管前的系统 DNS 状态。
	Original dnslifecycle.DNSState
	// Alive 判断某个进程是否还活着。
	Alive func(pid int) bool
	// Current 读回当前系统 DNS。
	Current func(ctx context.Context, service string) (dnslifecycle.DNSState, error)
	// Restore 把系统 DNS 写回指定状态。
	Restore func(ctx context.Context, state dnslifecycle.DNSState) error
	// Clear 清掉恢复记录与恢复标记。
	//
	// 恢复成功后调用：记录还在的话，下次启动会再弹一次管理员密码框去重复
	// 恢复同一份 DNS。
	Clear func()
	// Interval 是轮询间隔，0 表示默认 1 秒。
	Interval time.Duration
	// RecoveryFile 是恢复记录的文件路径。
	//
	// 恢复之前会再读一次：记录没了说明这一轮会话已经结束（应用自己恢复
	// 过了），记录的主人换了说明已经有新会话接管 —— 这两种情况都不能再
	// 去动系统 DNS。
	RecoveryFile string
	// OnError 上报恢复过程中的错误。
	OnError func(error)
}

// defaultInterval 是默认轮询间隔。
const defaultInterval = time.Second

// NewFromFile 按恢复记录文件造一个 Guardian。
//
// 记录文件由应用写好（里面是接管前的系统 DNS），proxy 以 root 运行，
// 读它不需要额外提权。
func NewFromFile(
	ctx context.Context,
	ownerPID int,
	ownerInstance string,
	ownerPath string,
	recoveryFile string,
) (*Guardian, error) {
	original, err := LoadOriginal(recoveryFile)
	if err != nil {
		return nil, err
	}
	if err := dnslifecycle.ValidateService(original.Service); err != nil {
		return nil, fmt.Errorf("recovery record points at an unknown network service: %w", err)
	}
	system := systemDNS()
	return &Guardian{
		OwnerPID:      ownerPID,
		OwnerInstance: ownerInstance,
		OwnerPath:     ownerPath,
		Original:      original,
		RecoveryFile:  recoveryFile,
		Alive:         processAlive(ownerPath),
		Current:       system.Current,
		Restore:       system.Restore,
		Clear: func() {
			clearRecovery(recoveryFile)
		},
		OnError: func(err error) {
			fmt.Fprintf(os.Stderr, "dns guardian: %v\n", err)
		},
	}, nil
}

// LoadOriginal 从恢复记录文件里读出接管前的系统 DNS。
func LoadOriginal(path string) (dnslifecycle.DNSState, error) {
	record, err := LoadRecord(path)
	if err != nil {
		return dnslifecycle.DNSState{}, err
	}
	if record.Original.Service == "" {
		return dnslifecycle.DNSState{}, errors.New("recovery record has no original DNS state")
	}
	return record.Original, nil
}

// clearRecovery 清掉恢复记录与恢复标记。
//
// 恢复已经成功，记录留着只会让下次启动再弹一次管理员密码框，去重复恢复
// 同一份 DNS。
func clearRecovery(recoveryFile string) {
	if recoveryFile == "" {
		return
	}
	_ = os.Remove(recoveryFile)
	_ = os.Remove(filepath.Join(filepath.Dir(recoveryFile), dnslifecycle.RecoveryMarkerFileName))
}

// LoadRecord 读出恢复记录。
func LoadRecord(path string) (dnslifecycle.RecoveryRecord, error) {
	if path == "" {
		return dnslifecycle.RecoveryRecord{}, errors.New("no recovery record given")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return dnslifecycle.RecoveryRecord{}, fmt.Errorf("read recovery record: %w", err)
	}
	var record dnslifecycle.RecoveryRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return dnslifecycle.RecoveryRecord{}, fmt.Errorf("decode recovery record: %w", err)
	}
	return record, nil
}

// Run 阻塞运行：主人还活着就继续等；主人消失就恢复系统 DNS。
//
// 恢复成功后返回 nil，调用方据此退出。
func (g *Guardian) Run(ctx context.Context) error {
	if g.OwnerPID <= 0 {
		return errors.New("guardian needs an owner pid")
	}
	if g.Alive == nil || g.Current == nil || g.Restore == nil {
		return errors.New("guardian is not fully configured")
	}
	interval := g.Interval
	if interval <= 0 {
		interval = defaultInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		if g.Alive(g.OwnerPID) {
			continue
		}
		return g.restore(ctx)
	}
}

// restore 把系统 DNS 写回接管前的状态。
//
// 先读回当前状态：已经不是 127.0.0.1 说明有别的东西接管了（或者用户
// 自己改过），这时不要去动它 —— 覆盖别人的设置比留着不动更糟。
func (g *Guardian) restore(ctx context.Context) error {
	if !g.sessionStillOurs() {
		// 已经有别的人接管了，或者这一轮会话已经收尾：不动系统 DNS。
		return nil
	}
	current, err := g.Current(ctx, g.Original.Service)
	if err != nil {
		g.report(fmt.Errorf("read current system DNS: %w", err))
		return err
	}
	if !pointsToLoopback(current) {
		return nil
	}
	if err := g.Restore(ctx, g.Original); err != nil {
		g.report(fmt.Errorf("restore original DNS: %w", err))
		return err
	}
	// 写完必须读回验证：命令报成功不等于系统真换了 DNS。验证不过就当没
	// 恢复成功 —— proxy 随即退出，系统 DNS 还指着 127.0.0.1，用户彻底没有
	// 解析能力。
	restored, err := g.Current(ctx, g.Original.Service)
	if err != nil {
		g.report(fmt.Errorf("verify restored DNS: %w", err))
		return err
	}
	if !sameServers(restored, g.Original) {
		err := fmt.Errorf("verify restored DNS: got %+v, want %+v", restored, g.Original)
		g.report(err)
		return err
	}
	if g.Clear != nil {
		g.Clear()
	}
	return nil
}

// sameServers 判断两份系统 DNS 状态是否一致。
func sameServers(left, right dnslifecycle.DNSState) bool {
	if left.Kind != right.Kind || len(left.Servers) != len(right.Servers) {
		return false
	}
	for index := range left.Servers {
		if left.Servers[index] != right.Servers[index] {
			return false
		}
	}
	return true
}

// sessionStillOurs 判断这一轮会话是不是还归我们管。
//
// 恢复记录是会话的凭据：记录被清掉说明应用自己已经恢复过了；记录的主人
// 换了说明已经有新会话接管。两种情况都不该再去覆盖系统 DNS。
func (g *Guardian) sessionStillOurs() bool {
	if g.RecoveryFile == "" {
		return true
	}
	record, err := LoadRecord(g.RecoveryFile)
	if err != nil {
		// 记录读不出来（比如已经被清掉）：当作会话已结束，不动系统 DNS。
		return false
	}
	if record.Owner.PID != 0 && record.Owner.PID != g.OwnerPID {
		return false
	}
	if g.OwnerInstance != "" && record.Owner.Instance != "" && record.Owner.Instance != g.OwnerInstance {
		// 同一个 PID 上的另一个实例：新会话已经接管了。
		return false
	}
	return true
}

// pointsToLoopback 判断系统 DNS 是否指向 127.0.0.1。
func pointsToLoopback(state dnslifecycle.DNSState) bool {
	if state.Kind != dnslifecycle.KindManual || len(state.Servers) != 1 {
		return false
	}
	return state.Servers[0] == "127.0.0.1"
}

// report 上报错误。
func (g *Guardian) report(err error) {
	if g.OnError != nil {
		g.OnError(err)
	}
}
