package alphaboot

import (
	"os"
	"path/filepath"
	"testing"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/adblocksvc"
)

// 广告屏蔽的组装：状态放在数据目录根（adblock.json + adblock-cache/，与源
// 项目同一布局，数据可以两边搬），起不来时应用照常可用，但界面必须能说出
// 原因。

func TestAdBlockServiceReadsTheStateFromTheDataDirectory(t *testing.T) {
	dataDir := t.TempDir()
	document := `{
  "enabled": true,
  "sources": [],
  "whitelist": ["keep.example.com"],
  "auto_refresh_enabled": true,
  "refresh_interval_hours": 24
}`
	if err := os.WriteFile(filepath.Join(dataDir, "adblock.json"), []byte(document), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	service, issues := adBlock(dataDir)
	if service == nil {
		t.Fatalf("service = nil, issues = %+v", issues)
	}
	t.Cleanup(service.Close)

	if !service.State().Enabled {
		t.Fatalf("state = %+v, want it read from adblock.json", service.State())
	}
	if service.Directory() != dataDir {
		t.Fatalf("directory = %q, want the data directory root %q", service.Directory(), dataDir)
	}
	if len(issues) != 0 {
		t.Fatalf("issues = %+v, want none", issues)
	}
}

func TestAdBlockServiceReportsWhyItIsUnavailable(t *testing.T) {
	dataDir := t.TempDir()
	// adblock.json 是个目录：读不出来，而且不是「不存在」。
	if err := os.Mkdir(filepath.Join(dataDir, "adblock.json"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	service, issues := adBlock(dataDir)
	if service != nil {
		t.Fatalf("service = %+v, want nil when the state cannot be read", service)
	}
	if len(issues) != 1 {
		t.Fatalf("issues = %+v, want exactly one", issues)
	}
	if issues[0].Code != "adblock_unavailable" || issues[0].Severity != app.SeverityWarning {
		t.Fatalf("issue = %+v", issues[0])
	}
	if issues[0].Detail == "" {
		t.Fatalf("issue = %+v, want the technical reason", issues[0])
	}
}

func TestAdBlockServiceStartsCleanOnFirstRun(t *testing.T) {
	service, issues := adBlock(t.TempDir())
	if service == nil || len(issues) != 0 {
		t.Fatalf("service = %+v, issues = %+v", service, issues)
	}
	t.Cleanup(service.Close)
	if service.State().Enabled || len(service.State().Sources) != 0 {
		t.Fatalf("state = %+v, want the default", service.State())
	}
	// 服务是可选功能：界面通过它拿引擎，引擎必须一直存在。
	if service.Engine() == nil {
		t.Fatal("the engine must exist even on first run")
	}
}

var _ = adblocksvc.ErrSourceNotFound // 确认依赖的包被接进来
