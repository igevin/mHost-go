package dnssvc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/dnsprofile"
	"github.com/igevin/mHost-go/internal/storage"
)

var errProfileNameInUse = errors.New("profile name in use")

// CreateDNSProfile 新建 DNS Profile。名称去空白后不得为空；内容必须是
// 可解析的 DNS 规则文本。
func (s *Service) CreateDNSProfile(ctx context.Context, name, content string) (app.DNSProfileDetail, error) {
	if err := ctx.Err(); err != nil {
		return app.DNSProfileDetail{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return app.DNSProfileDetail{}, &app.UIError{Kind: app.ErrorValidation, Message: "Profile name is required"}
	}
	all, err := s.loadAllProfiles()
	if err != nil {
		return app.DNSProfileDetail{}, err
	}
	if profileNameInUse(name, "", all) {
		return app.DNSProfileDetail{}, duplicateProfileNameError(name)
	}
	parsed := dnsprofile.Parse(content)
	if len(parsed.Errors) > 0 {
		return app.DNSProfileDetail{}, parseErrorsError(parsed.Errors)
	}
	now := s.now().UTC()
	profile := storage.Profile{
		ID:        s.newID(),
		Name:      name,
		Enabled:   true,
		Tags:      []string{},
		Rules:     rulesToStorageWithExisting(parsed.Rules, nil),
		Mode:      storage.ModeDNS,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.writeProfile(profile); err != nil {
		return app.DNSProfileDetail{}, err
	}
	return app.DNSProfileDetail{
		DNSProfile: s.toAppProfile(profile),
		Content:    profileContent(profile),
	}, nil
}

// DuplicateDNSProfile 复制 Profile（含规则，名称加后缀）。
func (s *Service) DuplicateDNSProfile(ctx context.Context, profileID string) (app.DNSProfileDetail, error) {
	if err := ctx.Err(); err != nil {
		return app.DNSProfileDetail{}, err
	}
	source, err := s.loadProfile(profileID)
	if err != nil {
		return app.DNSProfileDetail{}, err
	}
	all, err := s.loadAllProfiles()
	if err != nil {
		return app.DNSProfileDetail{}, err
	}
	name := uniqueCopyName(source.Name, all)

	now := s.now().UTC()
	copied := source
	copied.ID = s.newID()
	copied.Name = name
	copied.Protected = false
	copied.CreatedAt = now
	copied.UpdatedAt = now
	copied.Rules = make([]storage.HostRule, len(source.Rules))
	for i, rule := range source.Rules {
		copied.Rules[i] = rule
		copied.Rules[i].ID = newUUID()
	}
	if err := s.writeProfile(copied); err != nil {
		return app.DNSProfileDetail{}, err
	}
	return app.DNSProfileDetail{
		DNSProfile: s.toAppProfile(copied),
		Content:    profileContent(copied),
	}, nil
}

// RenameDNSProfile 修改 Profile 名称。重名判断大小写不敏感。
func (s *Service) RenameDNSProfile(ctx context.Context, profileID, name string) (app.DNSProfileDetail, error) {
	if err := ctx.Err(); err != nil {
		return app.DNSProfileDetail{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return app.DNSProfileDetail{}, &app.UIError{Kind: app.ErrorValidation, Message: "Profile name is required"}
	}
	profile, err := s.loadProfile(profileID)
	if err != nil {
		return app.DNSProfileDetail{}, err
	}
	if profile.Protected {
		return app.DNSProfileDetail{}, &app.UIError{
			Kind:    app.ErrorValidation,
			Message: fmt.Sprintf("Profile %q is protected and cannot be renamed", profile.Name),
		}
	}
	if profile.Name == name {
		return app.DNSProfileDetail{DNSProfile: s.toAppProfile(profile), Content: profileContent(profile)}, nil
	}
	all, err := s.loadAllProfiles()
	if err != nil {
		return app.DNSProfileDetail{}, err
	}
	if profileNameInUse(name, profile.ID, all) {
		return app.DNSProfileDetail{}, duplicateProfileNameError(name)
	}
	profile.Name = name
	profile.UpdatedAt = s.now().UTC()
	if err := s.writeProfile(profile); err != nil {
		return app.DNSProfileDetail{}, err
	}
	return app.DNSProfileDetail{
		DNSProfile: s.toAppProfile(profile),
		Content:    profileContent(profile),
	}, nil
}

// SetDNSProfileEnabled 切换启用标记（存储态，不代表已生效）。
func (s *Service) SetDNSProfileEnabled(ctx context.Context, profileID string, enabled bool) (app.DNSProfileDetail, error) {
	if err := ctx.Err(); err != nil {
		return app.DNSProfileDetail{}, err
	}
	profile, err := s.loadProfile(profileID)
	if err != nil {
		return app.DNSProfileDetail{}, err
	}
	profile.Enabled = enabled
	profile.UpdatedAt = s.now().UTC()
	if err := s.writeProfile(profile); err != nil {
		return app.DNSProfileDetail{}, err
	}
	return app.DNSProfileDetail{
		DNSProfile: s.toAppProfile(profile),
		Content:    profileContent(profile),
	}, nil
}

// DeleteDNSProfile 删除 Profile。受保护 Profile 拒绝。
func (s *Service) DeleteDNSProfile(ctx context.Context, profileID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	profile, err := s.loadProfile(profileID)
	if err != nil {
		return err
	}
	if profile.Protected {
		return &app.UIError{
			Kind:    app.ErrorValidation,
			Message: fmt.Sprintf("Profile %q is protected and cannot be deleted", profile.Name),
		}
	}
	if err := s.volume.Remove(filepath.Join(s.profilesDir(), profile.ID+".json")); err != nil {
		return fmt.Errorf("delete DNS profile %s: %w", profile.ID, err)
	}
	return nil
}

// ExportDNSProfile 把规则导出为 <名称>.dns 到 dir，返回文件路径。
func (s *Service) ExportDNSProfile(ctx context.Context, profileID, dir string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	detail, err := s.LoadDNSProfile(ctx, profileID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(dir) == "" {
		return "", &app.UIError{Kind: app.ErrorInvalidPath, Message: "Choose an export directory"}
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", &app.UIError{Kind: app.ErrorInvalidPath, Message: "Export failed", Path: dir, Detail: err.Error(), Cause: err}
	}
	if !info.IsDir() {
		return "", &app.UIError{Kind: app.ErrorInvalidPath, Message: "Choose an export directory", Path: dir}
	}
	name := sanitizeFileName(detail.Name)
	if name == "" {
		name = "profile"
	}
	path := filepath.Join(dir, name+".dns")
	perm := os.FileMode(0o644)
	if stat, statErr := os.Stat(path); statErr == nil && stat.Mode().IsRegular() {
		perm = stat.Mode().Perm()
	}
	if err := s.volume.WriteAtomic(path, []byte(detail.Content), perm); err != nil {
		return "", &app.UIError{Kind: app.ErrorWrite, Message: "Export failed", Path: path, Detail: err.Error(), Retryable: true, Cause: err}
	}
	return path, nil
}

// ImportDNSProfileFile 从 .dns 文件创建 Profile，返回逐项结果。
func (s *Service) ImportDNSProfileFile(ctx context.Context, path string) (app.ProfileImportResult, error) {
	result := app.ProfileImportResult{Path: path}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if !strings.HasSuffix(strings.ToLower(path), ".dns") {
		result.Status = app.ProfileImportFailed
		result.Reason = "not a .dns file"
		return result, &app.UIError{Kind: app.ErrorValidation, Message: "Choose a .dns file", Path: path}
	}
	data, err := s.volume.ReadFile(path)
	if err != nil {
		result.Status = app.ProfileImportFailed
		result.Reason = "cannot read the file: " + err.Error()
		return result, &app.UIError{Kind: app.ErrorInvalidPath, Message: "Cannot read the file", Path: path, Detail: err.Error(), Cause: err}
	}
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if strings.TrimSpace(name) == "" {
		name = "Imported"
	}
	detail, err := s.CreateDNSProfile(ctx, name, string(data))
	renamed := false
	if isProfileNameInUse(err) {
		all, listErr := s.loadAllProfiles()
		if listErr != nil {
			result.Status = app.ProfileImportFailed
			result.Reason = listErr.Error()
			return result, fmt.Errorf("import %s: %w", path, listErr)
		}
		name = uniqueImportedProfileName(name, all)
		renamed = true
		detail, err = s.CreateDNSProfile(ctx, name, string(data))
	}
	if err != nil {
		if isValidationError(err) {
			result.Status = app.ProfileImportSkipped
			result.Reason = validationReason(err)
			return result, nil
		}
		result.Status = app.ProfileImportFailed
		result.Reason = err.Error()
		return result, fmt.Errorf("import %s: %w", path, err)
	}
	result.Status = app.ProfileImportImported
	result.Name = detail.Name
	result.Renamed = renamed
	return result, nil
}

func profileNameInUse(name, excludeID string, all []storage.Profile) bool {
	for _, profile := range all {
		if profile.ID != excludeID && strings.EqualFold(profile.Name, name) {
			return true
		}
	}
	return false
}

func duplicateProfileNameError(name string) error {
	return &app.UIError{
		Kind:    app.ErrorValidation,
		Message: fmt.Sprintf("Profile name %q is already used", name),
		Cause:   errProfileNameInUse,
	}
}

func isProfileNameInUse(err error) bool {
	return errors.Is(err, errProfileNameInUse)
}

// uniqueCopyName 给复制出来的 Profile 找一个不冲突的名字。
//
// 去重按大小写不敏感：判重（profileNameInUse）用 EqualFold，这里如果按
// 大小写敏感去重，就会造出两个只差大小写的 Profile —— 此后新建或重命名
// 都会被判 “already used”。
func uniqueCopyName(base string, all []storage.Profile) string {
	existing := map[string]bool{}
	for _, profile := range all {
		existing[strings.ToLower(profile.Name)] = true
	}
	candidate := base + " copy"
	for i := 2; existing[strings.ToLower(candidate)]; i++ {
		candidate = fmt.Sprintf("%s copy %d", base, i)
	}
	return candidate
}

// uniqueImportedProfileName 给导入的 Profile 找一个不冲突的名字。
func uniqueImportedProfileName(base string, all []storage.Profile) string {
	existing := map[string]bool{}
	for _, profile := range all {
		existing[strings.ToLower(profile.Name)] = true
	}
	candidate := base + " (imported)"
	for i := 2; existing[strings.ToLower(candidate)]; i++ {
		candidate = fmt.Sprintf("%s (imported %d)", base, i)
	}
	return candidate
}

// isValidationError 判断错误是否是内容/参数校验类错误（可跳过的拒绝）。
func isValidationError(err error) bool {
	var uiErr *app.UIError
	return errors.As(err, &uiErr) && uiErr.Kind == app.ErrorValidation
}

// validationReason 把校验错误转成一句可读的跳过原因。
func validationReason(err error) string {
	var uiErr *app.UIError
	if errors.As(err, &uiErr) {
		return uiErr.Message
	}
	return err.Error()
}

// sanitizeFileName 保留 Unicode 字母与数字，仅替换路径分隔符、控制
// 字符与文件系统保留字符。
func sanitizeFileName(name string) string {
	var out strings.Builder
	for _, r := range name {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			out.WriteRune(r)
		case r == ' ' || r == '-' || r == '_' || r == '.':
			out.WriteRune(r)
		default:
			out.WriteRune('_')
		}
	}
	return strings.TrimSpace(out.String())
}

var _ app.DNSService = (*Service)(nil)
var _ app.DNSAdmin = (*Service)(nil)
