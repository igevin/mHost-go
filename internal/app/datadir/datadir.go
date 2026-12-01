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

func userConfigDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate the user config directory: %w", err)
	}
	return base, nil
}
