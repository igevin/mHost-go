// Package datadir 解析 mHost-go 自己的数据目录。
//
// 目录名必须跟应用自己的名字绑定，不能借用别的应用的目录。源项目
// mHost（Rust，v0.4.2）用的是 dirs::data_dir()/mHost，也就是 macOS 的
// ~/Library/Application Support/mHost；0.1.2-alpha 之前的 mHost-go 也
// 往那个目录里写数据，两个应用同时写同一份 manifest 与 profile，
// 后写的覆盖先写的（#66）。
//
// 现在 mHost-go 只用自己的目录（os.UserConfigDir()/mHost-go）。
// 历史共享目录只读一次：首次启动时把里面的数据复制过来，之后
// 再也不写那个目录，源应用继续用它自己的数据。
package datadir

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/igevin/mHost-go/internal/app/appname"
)

// DirName 是 mHost-go 自己的数据目录名，与应用名同源。
const DirName = appname.Name

// LegacyDirName 是 0.1.2-alpha 及之前 mHost-go 用过的目录名，
// 与源项目 mHost 的数据目录同名。
const LegacyDirName = "mHost"

// Default 返回 mHost-go 独占的数据目录（os.UserConfigDir()/mHost-go）。
func Default() (string, error) {
	base, err := userConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, DirName), nil
}

// Legacy 返回历史共享目录（os.UserConfigDir()/mHost）。
func Legacy() (string, error) {
	base, err := userConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, LegacyDirName), nil
}

// LegacyCandidates 返回历史共享目录的候选路径，按优先级排列。
//
// 源项目 mHost（Rust）用的是 dirs::data_dir()：
//   - macOS：~/Library/Application Support（与 os.UserConfigDir() 相同）
//   - Linux：$XDG_DATA_HOME 或 ~/.local/share（与 os.UserConfigDir() 不同）
//
// 旧版 mHost-go（0.1.2-alpha 之前）用的是 os.UserConfigDir()/mHost，
// 两个平台都要认，所以候选里两个路径都给，导入时按顺序找第一个
// 带 manifest.json 的。
func LegacyCandidates() ([]string, error) {
	configDir, configErr := userConfigDir()
	candidates := make([]string, 0, 2)
	if configErr == nil {
		candidates = append(candidates, filepath.Join(configDir, LegacyDirName))
	}
	// macOS 上 dirs::data_dir() 与 os.UserConfigDir() 是同一个目录，
	// 不用再加 XDG 路径。
	if runtime.GOOS != "darwin" {
		if dataDir, err := userDataDir(); err == nil {
			candidate := filepath.Join(dataDir, LegacyDirName)
			if len(candidates) == 0 || candidates[0] != candidate {
				candidates = append(candidates, candidate)
			}
		}
	}
	if len(candidates) == 0 {
		return nil, configErr
	}
	return candidates, nil
}

// userDataDir 返回 XDG 数据目录（$XDG_DATA_HOME 或 ~/.local/share），
// 对应源项目在非 macOS 平台上的 dirs::data_dir()。
func userDataDir() (string, error) {
	if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locate the home directory: %w", err)
	}
	return filepath.Join(home, ".local", "share"), nil
}

func userConfigDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate the user config directory: %w", err)
	}
	return base, nil
}
