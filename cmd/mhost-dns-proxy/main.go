package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/igevin/mHost-go/internal/dnsguardian"
	"github.com/igevin/mHost-go/internal/dnslifecycle"
	"github.com/igevin/mHost-go/internal/dnsproxy"
)

// handleFlushSignal 看到刷新信号就清掉它并刷新系统 DNS 缓存。
//
// 失败只记日志：这次没刷成最多是旧结果多留一会儿，不能让 proxy 因此
// 退出（它还扛着 53 端口的转发）。
//
// service 是被接管的网络服务名：刷新要确认接管还在（mDNSResponder 被
// HUP 之后可能改用 /etc/resolv.conf 的地址，把接管悄悄撤销），不在就
// 写回去 —— proxy 是 root，写回去不用弹授权框。
func handleFlushSignal(path string, service string) {
	if path == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		return
	}
	if err := os.Remove(path); err != nil {
		fmt.Fprintf(os.Stderr, "remove DNS cache flush signal: %v\n", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := dnslifecycle.FlushSystemDNSCache(ctx, service); err != nil {
		fmt.Fprintf(os.Stderr, "flush system DNS cache: %v\n", err)
	}
}

// writeReadyFile 写就绪文件。
//
// 权限给 0644 而不是 0600：proxy 是以 root 跑的，就绪文件由 root 创建，
// 而读它的应用进程是普通用户 —— 0600 会让应用读不到，就绪检查永远
// 不会通过。文件里只有一个 PID，没有敏感信息。
func writeReadyFile(path string, pid int) error {
	return os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o644)
}

// guardianRetryInterval 是恢复失败后的重试间隔。
const guardianRetryInterval = 10 * time.Second

func main() {
	listen := flag.String("listen", "127.0.0.1:53", "loopback DNS proxy listen address")
	target := flag.String("target", "127.0.0.1:1053", "loopback DNS service address")
	readyFile := flag.String("ready-file", "", "write the proxy pid after listening")
	shutdownFile := flag.String("shutdown-file", "", "stop when this file exists")
	flushFile := flag.String("flush-file", "", "flush the system DNS cache when this file exists")
	ownerPID := flag.Int("owner-pid", 0, "application pid to watch; when it dies the system DNS is restored")
	ownerInstance := flag.String("owner-instance", "", "application instance id, used to detect a reused pid")
	ownerPath := flag.String("owner-path", "", "application executable path, used to detect a reused pid")
	recoveryFile := flag.String("recovery-file", "", "recovery record describing the DNS state to restore")
	check := flag.Bool("check", false, "check the packaged executable without binding a port")
	flag.Parse()
	if *check {
		fmt.Println("mhost-dns-proxy phase0 self-check ok")
		return
	}

	proxy, err := dnsproxy.Start(*listen, *target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "start proxy: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if err := proxy.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "close proxy: %v\n", err)
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 被接管的网络服务名：刷新缓存时要确认接管还在，必要时写回去。
	dnsService := ""
	if *recoveryFile != "" {
		if original, err := dnsguardian.LoadOriginal(*recoveryFile); err == nil {
			dnsService = original.Service
		}
	}

	// 主人（应用进程）没了就把系统 DNS 恢复回去，然后自己退出。
	//
	// 应用被 kill -9、崩溃或登出时，proxy 不会跟着死：这时系统 DNS 还
	// 指着 127.0.0.1，而 127.0.0.1 上已经没人应答，用户会彻底没有解析
	// 能力。proxy 是 root，恢复不需要再弹授权框。
	//
	// 准备 guardian 要在写就绪文件之前：准备失败就直接退出，不能先对外
	// 宣告“活着”再死掉 —— 应用读到就绪文件就会把系统 DNS 切到
	// 127.0.0.1，那时 53 端口上已经没人应答。
	if *ownerPID > 0 && *recoveryFile != "" {
		guardian, err := dnsguardian.NewFromFile(ctx, *ownerPID, *ownerInstance, *ownerPath, *recoveryFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "prepare DNS guardian: %v\n", err)
			os.Exit(1)
		}
		go func() {
			for {
				err := guardian.Run(ctx)
				if err == nil {
					// 恢复成功（或本来就不需要恢复）：proxy 可以退出了。
					cancel()
					return
				}
				// 恢复失败：不能退出。app 已经死了，系统 DNS 还指着
				// 127.0.0.1，唯一能救的 root 进程就是我自己 —— 留着继续
				// 重试。
				fmt.Fprintf(os.Stderr, "DNS guardian: %v\n", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(guardianRetryInterval):
				}
			}
		}()
	}

	if *readyFile != "" {
		if err := writeReadyFile(*readyFile, os.Getpid()); err != nil {
			fmt.Fprintf(os.Stderr, "write readiness: %v\n", err)
			os.Exit(1)
		}
		defer func() {
			if err := os.Remove(*readyFile); err != nil {
				fmt.Fprintf(os.Stderr, "remove readiness file: %v\n", err)
			}
		}()
	}

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-signals:
			return
		case <-ticker.C:
			// 规则变了要刷系统 DNS 缓存：应用是普通用户，清不动
			// mDNSResponder；proxy 是 root，代跑这两条命令，不用弹授权框。
			handleFlushSignal(*flushFile, dnsService)
			if *shutdownFile == "" {
				continue
			}
			if _, err := os.Stat(*shutdownFile); err == nil {
				return
			}
		}
	}
}
