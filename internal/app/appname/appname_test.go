package appname

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNameMatchesMygoJSON 保证应用名与 mygo.json 一致。
//
// mygo.json 的 name 决定 .app 包名、Info.plist 里的 CFBundleName 与
// CFBundleDisplayName，也就是用户在 Finder、菜单栏与 Gatekeeper 弹窗里看到
// 的名字；Go 侧的 SetName 与窗口标题必须跟它一致。
func TestNameMatchesMygoJSON(t *testing.T) {
	path := filepath.Join("..", "..", "..", "mygo.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var cfg struct {
		Name string `json:"name"`
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if cfg.Name == "" {
		t.Fatalf("%s 里没有 name", path)
	}
	if cfg.Name != Name {
		t.Fatalf("应用名不一致：mygo.json 是 %q，代码里是 %q", cfg.Name, Name)
	}

	// slug 决定 DMG 的文件名，必须跟着应用名走：下载到的 mhost-go-*.dmg 与
	// 里面的 mHost-go.app 应当是同一个名字的两种写法。
	wantSlug := strings.ToLower(strings.ReplaceAll(Name, " ", "-"))
	if cfg.Slug != wantSlug {
		t.Fatalf("slug 与应用名对不上：应用名 %q 对应的 slug 应是 %q，mygo.json 里是 %q", Name, wantSlug, cfg.Slug)
	}
}
