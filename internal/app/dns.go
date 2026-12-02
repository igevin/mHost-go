package app

import "context"

// DNSProfile 是 DNS Profile 的列表项。
//
// DNS Profile 与 hosts Profile 共用同一份存储模型（storage.Profile），
// 只是模式不同（mode=dns），因此导入导出沿用现有 Profile 通道。
type DNSProfile struct {
	ID        string
	Name      string
	Enabled   bool
	Protected bool
	RuleCount int
	Revision  uint64
}

// DNSProfileDetail 是 DNS Profile 的详情：元信息加规则文本。
type DNSProfileDetail struct {
	DNSProfile
	Content string
}

// DNSService 是 DNS Profile 的读写契约（与 HostsService 同构，
// 但不涉及系统 hosts 写入与预览应用）。
type DNSService interface {
	// ListDNSProfiles 返回全部 DNS Profile（按名称排序）。
	ListDNSProfiles(ctx context.Context) ([]DNSProfile, error)
	// LoadDNSProfile 返回 Profile 的规则文本与修订号。
	LoadDNSProfile(ctx context.Context, profileID string) (DNSProfileDetail, error)
	// SaveDNSProfile 保存编辑后的规则文本。baseRevision 必须与加载时的
	// 修订号一致，否则返回 ErrStaleOperation。文本里有解析错误时拒绝
	// 保存（返回 ErrorValidation 并逐行列出原因）。
	SaveDNSProfile(ctx context.Context, profileID string, content string, baseRevision uint64) (DNSProfileDetail, error)
}

// DNSAdmin 是 DNS Profile 的管理面操作：新建、复制、重命名、启停、
// 删除与导入导出。demo 服务不实现它（管理入口隐藏）。
type DNSAdmin interface {
	// CreateDNSProfile 新建 DNS Profile。名称去空白后不得为空；内容
	// 必须是可解析的 DNS 规则文本。
	CreateDNSProfile(ctx context.Context, name, content string) (DNSProfileDetail, error)
	// DuplicateDNSProfile 复制现有 Profile（含规则，名称加后缀）。
	DuplicateDNSProfile(ctx context.Context, profileID string) (DNSProfileDetail, error)
	// RenameDNSProfile 修改 Profile 名称；重名、空名称与受保护 Profile
	// 拒绝。
	RenameDNSProfile(ctx context.Context, profileID, name string) (DNSProfileDetail, error)
	// SetDNSProfileEnabled 切换启用标记（存储态，不代表已生效）。
	SetDNSProfileEnabled(ctx context.Context, profileID string, enabled bool) (DNSProfileDetail, error)
	// DeleteDNSProfile 删除 Profile（受保护 Profile 拒绝）。
	DeleteDNSProfile(ctx context.Context, profileID string) error
	// ExportDNSProfile 把规则导出为 <名称>.dns 到 dir，返回文件路径。
	ExportDNSProfile(ctx context.Context, profileID, dir string) (string, error)
	// ImportDNSProfileFile 从 .dns 文件创建 Profile，返回逐项结果：
	// 内容不合法算跳过（err 为 nil），读不到或写入失败算失败（err 非空）。
	ImportDNSProfileFile(ctx context.Context, path string) (ProfileImportResult, error)
}
