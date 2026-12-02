package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/igevin/mHost-go/internal/dnsproxy"
)

// writeReadyFile 写就绪文件。
//
// 权限给 0600：文件里有 proxy 的 PID，运行目录也是私有的，不要让别的
// 用户看到或改动。
func writeReadyFile(path string, pid int) error {
	return os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

func main() {
	listen := flag.String("listen", "127.0.0.1:53", "loopback DNS proxy listen address")
	target := flag.String("target", "127.0.0.1:1053", "loopback DNS service address")
	readyFile := flag.String("ready-file", "", "write the proxy pid after listening")
	shutdownFile := flag.String("shutdown-file", "", "stop when this file exists")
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
		case <-signals:
			return
		case <-ticker.C:
			if *shutdownFile == "" {
				continue
			}
			if _, err := os.Stat(*shutdownFile); err == nil {
				return
			}
		}
	}
}
