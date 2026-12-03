package dnsruntime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSettingsDefaultsWhenTheFileIsMissing(t *testing.T) {
	// 用户还没改过设置：文件不存在是正常状态，不是错误。
	settings, err := LoadSettings(filepath.Join(t.TempDir(), "mode.json"))
	if err != nil {
		t.Fatalf("LoadSettings(): %v", err)
	}
	if settings.PublicUpstreamFallback {
		t.Fatal("the public fallback must be off by default")
	}
}

func TestSaveAndLoadSettingsRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mode.json")
	if err := SaveSettings(path, Settings{PublicUpstreamFallback: true}); err != nil {
		t.Fatalf("SaveSettings(): %v", err)
	}
	settings, err := LoadSettings(path)
	if err != nil {
		t.Fatalf("LoadSettings(): %v", err)
	}
	if !settings.PublicUpstreamFallback {
		t.Fatal("the public fallback setting was not persisted")
	}
}

func TestLoadSettingsReportsABrokenFile(t *testing.T) {
	// 设置文件坏了不能当默认用：那样用户勾过的开关会悄悄失效。
	path := filepath.Join(t.TempDir(), "mode.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSettings(path); err == nil {
		t.Fatal("expected a broken settings file to be reported")
	}
}

func TestRuntimePublicUpstreamFallbackIsPersisted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mode.json")
	runtime := &Runtime{settingsPath: path}
	if runtime.PublicUpstreamFallback() {
		t.Fatal("the public fallback must be off by default")
	}
	if err := runtime.SetPublicUpstreamFallback(true); err != nil {
		t.Fatalf("SetPublicUpstreamFallback(): %v", err)
	}
	if !runtime.PublicUpstreamFallback() {
		t.Fatal("the public fallback was not turned on")
	}
	// 换一个运行时实例读同一个文件：设置是持久的。
	other := &Runtime{settingsPath: path}
	if !other.PublicUpstreamFallback() {
		t.Fatal("the setting was not persisted")
	}
}
