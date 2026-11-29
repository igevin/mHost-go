package version

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestVersionMatchesMygoJSON 保证应用自报的版本与 mygo.json 一致。
//
// 同一个版本号过去散在三处：mygo.json（进 Info.plist 与 DMG 文件名）、
// main.go 的 SetVersion（应用运行时显示）、alphaboot 写进 manifest 的
// AppVersion。三者一旦漂移，用户看到的版本、下载到的文件名、磁盘上 manifest
// 记的版本就会互相矛盾。mygo.json 是打包配置的唯一真相，Go 侧只能跟着它。
func TestVersionMatchesMygoJSON(t *testing.T) {
	path := filepath.Join("..", "..", "..", "mygo.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var cfg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if cfg.Version == "" {
		t.Fatalf("%s 里没有 version", path)
	}
	if cfg.Version != Version {
		t.Fatalf("版本不一致：mygo.json 是 %q，代码里是 %q", cfg.Version, Version)
	}
}
