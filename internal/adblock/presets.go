package adblock

// PresetSource 是一个内置精选的免费广告与追踪域名列表。
//
// 仅作为「添加来源」时的快捷选项，不默认启用（广告屏蔽保持 opt-in）。
// 所有条目均经过人工筛选：使用 HTTPS、维护稳定、规则数在默认 50 万上限以内，
// 且描述面向普通用户、不含内部实现术语（#185）。
type PresetSource struct {
	Name        string
	URL         string
	Description string
	Format      Format
	Response    Response
}

// PresetSources 返回内置精选来源列表的副本。
func PresetSources() []PresetSource {
	return []PresetSource{
		{
			Name:        "StevenBlack Hosts",
			URL:         "https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts",
			Description: "General ads and malware protection",
			Format:      FormatHosts,
			Response:    ResponseZeroAddress,
		},
		{
			Name:        "OISD Small",
			URL:         "https://small.oisd.nl/",
			Description: "Compact ads and trackers with low false positives",
			Format:      FormatDomains,
			Response:    ResponseZeroAddress,
		},
		{
			Name:        "HaGeZi Multi Light",
			URL:         "https://raw.githubusercontent.com/hagezi/dns-blocklists/main/adblock/light.txt",
			Description: "Lightweight ads, tracking, and telemetry",
			Format:      FormatDomains,
			Response:    ResponseZeroAddress,
		},
		{
			Name:        "Peter Lowe's List",
			URL:         "https://pgl.yoyo.org/adservers/serverlist.php?hostformat=hosts&showintro=0&mimetype=plaintext",
			Description: "Minimal list of well-known ad servers",
			Format:      FormatHosts,
			Response:    ResponseZeroAddress,
		},
		{
			Name:        "anti-AD",
			URL:         "https://anti-ad.net/adguard.txt",
			Description: "Chinese and global ads and trackers",
			Format:      FormatDomains,
			Response:    ResponseZeroAddress,
		},
	}
}
