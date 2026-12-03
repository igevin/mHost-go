package dnsruntime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Settings 是 DNS 模式的运行时设置。
//
// 目前只有一项：读不到任何本地上游时，要不要用公共 DNS 兜底。
//
// 默认不用。公共 DNS 会绕过用户自己的 DNS 选择 —— 用 AdGuard、内网
// DNS 或自建 DoH 的用户不希望自己的解析被送到 8.8.8.8。源项目 mHost
// 是直接兜底 + 打一行日志，用户看不见；这里要摆在明面上，由用户决定。
type Settings struct {
	// PublicUpstreamFallback 允许在读不到任何本地上游时用公共 DNS 兜底。
	PublicUpstreamFallback bool `json:"public_upstream_fallback"`
}

// DefaultSettings 返回默认设置。
func DefaultSettings() Settings {
	return Settings{PublicUpstreamFallback: false}
}

// SettingsFileName 是设置文件名。
const SettingsFileName = "mode.json"

// SettingsPath 返回 DNS 模式设置文件的路径。
func SettingsPath(runtimeDir string) string {
	return filepath.Join(runtimeDir, SettingsFileName)
}

// LoadSettings 读设置文件。
//
// 文件不存在是正常状态（用户还没改过设置）：返回默认设置，不报错。
func LoadSettings(path string) (Settings, error) {
	settings := DefaultSettings()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return settings, nil
		}
		return settings, fmt.Errorf("read the DNS mode settings: %w", err)
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		// 设置文件坏了不能当默认用：那样用户勾过的开关会悄悄失效。
		return DefaultSettings(), fmt.Errorf("parse the DNS mode settings: %w", err)
	}
	return settings, nil
}

// SaveSettings 写设置文件。
func SaveSettings(path string, settings Settings) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create the DNS runtime directory: %w", err)
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the DNS mode settings: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write the DNS mode settings: %w", err)
	}
	return nil
}
