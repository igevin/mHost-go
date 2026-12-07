package dnslifecycle

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// 现场诊断：谁占着系统 DNS、谁占着 53 端口。
//
// VPN / TUN 存在时 DNS 模式打不开（#157），四道闸门都可能踩中，而报错串
// 混在一起、界面只当普通 internal error 展示 —— 用户看到「打不开」却不知道
// 该关什么。诊断只读、不改任何东西；读不到就不说，不能凭空编一个占用者。

// Diagnosis 是「谁在抢」的现场。
type Diagnosis struct {
	// LoopbackResolvers 是指向本机地址的解析器（`scutil --dns`）。
	//
	// 接管之前系统解析器里出现 loopback，多半是 clash / stash 这类 TUN 在
	// 接管系统 DNS。
	LoopbackResolvers []SCUtilResolver
	// Port53Owners 是占着 53 端口的进程（`lsof` 能读到的话）。
	Port53Owners []string
	// Port53Checked 表示真的查过端口。false = 没查成（lsof 不在、没权限），
	// 这时不能说「没人占」。
	Port53Checked bool
}

// Describe 把诊断渲染成一句给人看的话；什么都没有时返回空串。
func (d Diagnosis) Describe() string {
	parts := make([]string, 0, 2)
	if len(d.LoopbackResolvers) > 0 {
		addresses := make([]string, 0, len(d.LoopbackResolvers))
		for _, resolver := range d.LoopbackResolvers {
			addresses = append(addresses, strings.Join(resolver.Nameservers, " "))
		}
		parts = append(parts, "the system resolvers point at "+strings.Join(addresses, ", "))
	}
	// 只说「谁占着」，不说「没人占」：lsof 以普通用户运行时看不到其它用户的
	// socket，占着 53 端口的进程在别的用户下时会查不出来 —— 说错比不说更
	// 糟（用户会以为端口没问题）。
	if blockers := d.Port53Blockers(); len(blockers) > 0 {
		parts = append(parts, "port 53 is held by "+strings.Join(blockers, ", "))
	} else if d.Port53Checked && len(d.Port53Owners) > 0 {
		// 只有系统自带的解析器占着：用户关不掉它，也不该被劝去关。
		parts = append(parts, "port 53 is only held by the system resolver")
	}
	return strings.Join(parts, "; ")
}

// systemPort53Owners 是系统自带、用户关不掉的 53 端口占用者。
//
// macOS 的 mDNSResponder 常驻在 53 上：把它算成「占用者」会让界面以「先关掉
// 占着 53 端口的程序」为由撤掉「仍然接管」入口，而用户根本关不掉它。
var systemPort53Owners = map[string]bool{"mDNSResponder": true}

// Port53Blockers 是真正会挡住提权 proxy 的占用者（去掉系统自带的）。
func (d Diagnosis) Port53Blockers() []string {
	blockers := make([]string, 0, len(d.Port53Owners))
	for _, owner := range d.Port53Owners {
		if systemPort53Owners[ownerCommand(owner)] {
			continue
		}
		blockers = append(blockers, owner)
	}
	return blockers
}

// ownerCommand 从「命令 (pid N)」里取出命令名。
func ownerCommand(owner string) string {
	if index := strings.Index(owner, " (pid "); index >= 0 {
		return owner[:index]
	}
	return owner
}

// Diagnoser 可选：能说出「谁在抢」的系统 DNS 实现。
type Diagnoser interface {
	Diagnose(context.Context) (Diagnosis, error)
}

// ErrPort53Held 表示现场诊断发现 53 端口被别的进程占着。
//
// 结构化信号：界面靠它判断「强制接管也起不来」（提权 proxy bind 不上），不
// 靠匹配渲染出来的英文句子 —— 措辞一改判定就会静默失效。
var ErrPort53Held = errors.New("port 53 is held by another program")

// Port53Held 判断诊断里 53 端口是不是被**别的程序**占着。
//
// 系统自带的解析器（mDNSResponder）不算：用户关不掉它，也不是真正的阻塞者。
func (d Diagnosis) Port53Held() bool {
	return d.Port53Checked && len(d.Port53Blockers()) > 0
}

// DiagnoseOptions 调整诊断的呈现。
type DiagnoseOptions struct {
	// IgnoreLoopbackResolvers 表示本应用已经把系统 DNS 写成了 loopback：
	// 这时 `scutil --dns` 里指向 127.0.0.1 的解析器就是我们自己，不能再当成
	// 「别的程序占着」写进详情 —— 那会与「接管未生效」的主提示互相矛盾。
	IgnoreLoopbackResolvers bool
}

// DiagnoseError 给错误补上现场诊断。
//
// 读不到诊断就原样返回（不能凭空编一个占用者）；端口被别人占着时额外包上
// ErrPort53Held，errors.Is 链路保持不变。
func DiagnoseError(ctx context.Context, source any, err error) error {
	return DiagnoseErrorWith(ctx, source, err, DiagnoseOptions{})
}

// DiagnoseErrorWith 与 DiagnoseError 相同，但可以调整呈现。
func DiagnoseErrorWith(ctx context.Context, source any, err error, options DiagnoseOptions) error {
	if err == nil {
		return nil
	}
	diagnoser, ok := source.(Diagnoser)
	if !ok {
		return err
	}
	diagnosis, diagErr := diagnoser.Diagnose(ctx)
	if diagErr != nil {
		return err
	}
	if options.IgnoreLoopbackResolvers {
		diagnosis.LoopbackResolvers = nil
	}
	text := diagnosis.Describe()
	held := diagnosis.Port53Held()
	if text == "" && !held {
		return err
	}
	if held {
		return fmt.Errorf("%w (%w: %s)", err, ErrPort53Held, text)
	}
	return fmt.Errorf("%w (%s)", err, text)
}

// Diagnose 读一次现场：指向本机的解析器 + 占着 53 端口的进程。
//
// 单项读不到不整体失败：解析器读到了就说解析器，端口查不成就不说端口。
func (n *NetworkSetup) Diagnose(ctx context.Context) (Diagnosis, error) {
	if n.runner == nil {
		return Diagnosis{}, fmt.Errorf("diagnosis is only supported on macOS")
	}
	ctx, cancel := n.withTimeout(ctx)
	defer cancel()

	diagnosis := Diagnosis{}
	if resolvers, err := n.SCUtilResolvers(ctx); err == nil {
		for _, resolver := range resolvers {
			if resolverPointsAtLocal(resolver) {
				diagnosis.LoopbackResolvers = append(diagnosis.LoopbackResolvers, resolver)
			}
		}
	}
	// lsof 出现 `can't stat() ...: Permission denied` 这类告警时退出码就是 1
	// （macOS 上挂着卷时很常见），而命令执行器在出错时**仍然返回 output**。
	// 只在 err == nil 时才解析，等于真机上最常见的路径上把「谁占着 53」整个
	// 丢掉 —— 那正是这条诊断存在的理由。
	//
	// 解析器只认第二列是纯数字 PID 的行，告警行不会被算成占用者。
	output, runErr := n.runner.Run(ctx, "/usr/sbin/lsof", "-nP", "-i", ":53")
	owners := parseLsofOwners(string(output))
	if runErr == nil || len(owners) > 0 {
		diagnosis.Port53Checked = true
		diagnosis.Port53Owners = owners
	}
	return diagnosis, nil
}

// resolverPointsAtLocal 判断一个解析器是否指向本机地址。
func resolverPointsAtLocal(resolver SCUtilResolver) bool {
	for _, server := range resolver.Nameservers {
		address, err := netip.ParseAddr(server)
		if err != nil {
			continue
		}
		if address.IsLoopback() || address.IsUnspecified() {
			return true
		}
	}
	return false
}

// parseLsofOwners 从 `lsof -nP -i :53` 的输出里取出「进程 (pid N)」。
//
// 只认第二列是纯数字 PID 的行：命令跑的是 CombinedOutput，stderr 也进来了，
// 而 lsof 的告警行长这样 —— `lsof: WARNING: can't stat() ...: Permission
// denied`。把它当成占用者会得到「port 53 is held by lsof: (pid WARNING:)」，
// 更糟的是 Port53Held() 因此为真，界面会撤掉「仍然接管」入口。
func parseLsofOwners(output string) []string {
	owners := make([]string, 0, 2)
	seen := map[string]bool{}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if strings.EqualFold(fields[0], "COMMAND") {
			continue
		}
		if !isPID(fields[1]) {
			continue
		}
		owner := fmt.Sprintf("%s (pid %s)", fields[0], fields[1])
		if seen[owner] {
			continue
		}
		seen[owner] = true
		owners = append(owners, owner)
	}
	return owners
}

// isPID 判断一个字段是不是纯数字的 PID。
func isPID(field string) bool {
	if field == "" {
		return false
	}
	for _, digit := range field {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}
