package main

import (
	"context"
	"log"
	"os"
	"strings"

	"github.com/egoist/mygo"
	"github.com/igevin/mHost-go/internal/app/alphaboot"
	"github.com/igevin/mHost-go/internal/app/appname"
	"github.com/igevin/mHost-go/internal/app/demo"
	"github.com/igevin/mHost-go/internal/app/updatecheck"
	"github.com/igevin/mHost-go/internal/app/version"
	"github.com/igevin/mHost-go/internal/desktop"
	"github.com/igevin/mHost-go/internal/storage"
)

// mHost Alpha 主入口：默认启动 Hosts-only Alpha（真实 HostsService，
// 数据目录自动 v1→v2 迁移）。
// 环境变量切换：
//   - MHOST_WORKBENCH=storage：Storage Workbench（迁移/验证工具台）
//   - MHOST_WORKBENCH=hosts：Hosts Rewrite Workbench（内存 Demo，不写 /etc/hosts）
//   - MHOST_DATA_DIR / MHOST_HOSTS_PATH：覆盖数据目录与系统 hosts 路径（测试/开发）
//   - MHOST_LEGACY_DATA_DIR：覆盖历史共享目录（默认 os.UserConfigDir()/mHost，
//     首次启动时把里面的数据复制到本应用自己的目录）
func main() {
	mygo.App.SetName(appname.Name)
	mygo.App.SetVersion(version.Version)

	var model desktop.AppModel
	switch os.Getenv("MHOST_WORKBENCH") {
	case "storage":
		model = desktop.NewWorkbenchModel(storage.NewService(), &desktop.NativeDirectoryPicker{})
	case "hosts":
		hosts := desktop.NewHostsWorkbenchModel(demo.NewHostsService())
		hosts.DemoMode = true
		model = hosts
	default:
		boot, err := alphaboot.Prepare(context.Background(), alphaboot.Options{
			DataDir:        os.Getenv("MHOST_DATA_DIR"),
			HostsPath:      os.Getenv("MHOST_HOSTS_PATH"),
			LegacyDataDirs: legacyDataDirs(),
		})
		if err != nil {
			// 启动失败给用户可见窗口（GUI 下 stderr 不可见），
			// 不直接 log.Fatal（review 建议项）。
			log.Printf("mHost Alpha startup: %v", err)
			model = desktop.NewStartupErrorModel(err)
			break
		}
		alpha := desktop.NewAlphaModel(boot, &desktop.NativeDirectoryPicker{})
		alpha.UpdateChecker = updatecheck.NewChecker()
		model = alpha
	}

	if err := desktop.NewApp(model).Run(); err != nil {
		log.Fatal(err)
	}
}

// legacyDataDirs 返回历史共享目录的候选：MHOST_LEGACY_DATA_DIR
// 指定的路径优先（可重复指定，用路径分隔符隔开），否则用平台默认值。
func legacyDataDirs() []string {
	if raw := os.Getenv("MHOST_LEGACY_DATA_DIR"); raw != "" {
		parts := strings.Split(raw, string(os.PathListSeparator))
		dirs := make([]string, 0, len(parts))
		for _, part := range parts {
			if part = strings.TrimSpace(part); part != "" {
				dirs = append(dirs, part)
			}
		}
		return dirs
	}
	return nil
}
