package alphaboot

import (
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/adblocksvc"
)

// adBlock 组装广告屏蔽的服务。
//
// 状态文件与缓存放在数据目录根（adblock.json + adblock-cache/），与源项目
// 同一布局 —— 用户在两个应用之间搬数据目录时，广告屏蔽的配置与缓存都还
// 在。
//
// 广告屏蔽是可选功能：状态文件读不出来时返回 nil + 一条 warning issue，
// 应用照常启动，界面上说明「广告屏蔽不可用」以及原因。绝不拿默认状态去
// 覆盖用户的配置。
func adBlock(dataDir string) (*adblocksvc.Service, []app.StorageIssue) {
	service, err := adblocksvc.New(dataDir, adblocksvc.WithAsyncStartup())
	if err != nil {
		return nil, []app.StorageIssue{{
			Code: "adblock_unavailable", Severity: app.SeverityWarning,
			Message: "Ad blocking is unavailable",
			Detail:  err.Error(), Recoverable: true,
		}}
	}
	return service, nil
}
