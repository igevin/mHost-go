package hostssvc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/storage"
)

// SystemHostsContent 返回系统 hosts 当前全量内容（只读视图用）。
// 读取失败映射为 UIError。
func (s *Service) SystemHostsContent(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	content, err := s.writer.CurrentContent()
	if err != nil {
		return "", &app.UIError{Kind: app.ErrorPermission, Message: "Cannot read system hosts file", Detail: err.Error(), Retryable: true, Cause: err}
	}
	return string(content), nil
}

// ExportProfile 把 profile 内容导出为 hosts 文本文件到 dir，
// 文件名 <profile 名>.hosts（非法文件名字符替换为 '_'）。
// 返回写出路径。已存在时覆盖（导出语义为最新快照）。
// 写入走原子替换：失败时目标文件保持原样，目录里不留临时文件（#36）。
func (s *Service) ExportProfile(ctx context.Context, profileID, dir string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	detail, err := s.LoadProfile(ctx, profileID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(dir) == "" {
		return "", &app.UIError{Kind: app.ErrorInvalidPath, Message: "Choose an export directory"}
	}
	// 目标目录必须已经存在。原子写会顺手建目录，那会把用户路径拼错
	// 变成"静默长出一棵目录树"。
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
	path := filepath.Join(dir, name+".hosts")
	// 原子写是"换 inode"，目标已存在时会把它的权限重置掉。覆盖已有文件
	// 时沿用原权限，别把用户特意收紧的 0600 放宽成 0644。
	perm := os.FileMode(0o644)
	if stat, statErr := os.Stat(path); statErr == nil && stat.Mode().IsRegular() {
		perm = stat.Mode().Perm()
	}
	if err := s.volume.WriteAtomic(path, []byte(detail.Content), perm); err != nil {
		// 写失败是可重试的（磁盘满、权限临时变化等），重试按钮要能出现。
		return "", &app.UIError{Kind: app.ErrorWrite, Message: "Export failed", Path: path, Detail: err.Error(), Retryable: true, Cause: err}
	}
	return path, nil
}

// sanitizeFileName 保留 Unicode 字母与数字（中文名不再整体变 _，
// review 建议项），仅替换路径分隔符、控制字符与文件系统保留字符。
func sanitizeFileName(name string) string {
	var out strings.Builder
	for _, r := range name {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			out.WriteRune(r)
		case r == '-', r == '_', r == '.', r == ' ':
			out.WriteRune(r)
		default:
			out.WriteByte('_')
		}
	}
	return strings.Trim(out.String(), ". ")
}

// ImportProfileFile 从 path 读取 hosts 文本并创建 profile。
// 名称取文件名去扩展名；内容校验与 CreateProfile 一致。
//
// 返回逐项结果（#36）：内容不是合法 hosts 文本时算"跳过"（不建
// profile，但给出原因）；读不到文件或写入失败算"失败"（同时返回
// error）。同名不覆盖已有 profile，而是追加后缀并标记 Renamed。
func (s *Service) ImportProfileFile(ctx context.Context, path string) (app.ProfileImportResult, error) {
	result := app.ProfileImportResult{Path: path}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if !strings.HasSuffix(strings.ToLower(path), ".hosts") {
		result.Status = app.ProfileImportFailed
		result.Reason = "not a .hosts file"
		return result, &app.UIError{Kind: app.ErrorValidation, Message: "Choose a .hosts file", Path: path}
	}
	data, err := s.volume.ReadFile(path)
	if err != nil {
		result.Status = app.ProfileImportFailed
		// 原因里带上底层错误（权限不足 / 文件不存在 / 是目录……），
		// 否则逐项结果只有一句"读不到"，用户无从下手。
		result.Reason = "cannot read the file: " + err.Error()
		return result, &app.UIError{Kind: app.ErrorInvalidPath, Message: "Cannot read the file", Path: path, Detail: err.Error(), Cause: err}
	}
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if strings.TrimSpace(name) == "" {
		name = "Imported"
	}
	detail, err := s.CreateProfile(ctx, name, string(data))
	renamed := false
	if isProfileNameInUse(err) {
		// 导入是文件驱动的批量入口：同名文件不视为用户输入冲突，
		// 自动追加明确后缀，避免静默覆盖或整批失败。
		all, listErr := s.loadAllProfiles()
		if listErr != nil {
			result.Status = app.ProfileImportFailed
			result.Reason = listErr.Error()
			return result, fmt.Errorf("import %s: %w", path, listErr)
		}
		name = uniqueImportedProfileName(name, all)
		renamed = true
		detail, err = s.CreateProfile(ctx, name, string(data))
	}
	if err != nil {
		// 内容被校验拒绝属于"跳过"：文件本身合法，只是 hosts 文本不合法。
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

// isValidationError 判断错误是否是内容/参数校验类错误（可跳过的拒绝）。
func isValidationError(err error) bool {
	var uiErr *app.UIError
	return errors.As(err, &uiErr) && uiErr.Kind == app.ErrorValidation
}

// validationReason 把校验错误转成一句可读的跳过原因：优先用第一条
// 具体诊断（如某一行解析失败），否则用错误摘要。
func validationReason(err error) string {
	var uiErr *app.UIError
	if !errors.As(err, &uiErr) {
		return err.Error()
	}
	reason := uiErr.Message
	if reason == "" {
		reason = string(uiErr.Kind)
	}
	for _, line := range strings.Split(uiErr.Detail, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return reason + ": " + line
		}
	}
	return reason
}

func uniqueImportedProfileName(base string, all []storage.Profile) string {
	// 与 CreateProfile 的 EqualFold 重名判断保持一致，避免仅大小写不同
	// 导致回退后的候选名再次冲突。
	taken := map[string]bool{}
	for _, profile := range all {
		taken[strings.ToLower(profile.Name)] = true
	}
	candidate := base + " (imported)"
	for i := 2; taken[strings.ToLower(candidate)]; i++ {
		candidate = fmt.Sprintf("%s (imported %d)", base, i)
	}
	return candidate
}
