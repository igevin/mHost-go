// Package alphaboot 完成 Hosts-only Alpha 的首次启动准备（#25）：
// 定位数据目录 → v1 数据原地迁移（存储服务）→ 缺省 profile 兜底 →
// 构造真实 HostsService。返回迁移回执与扫描 issue 供 UI 展示。
package alphaboot

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/datadir"
	"github.com/igevin/mHost-go/internal/app/hostssvc"
	"github.com/igevin/mHost-go/internal/app/version"
	"github.com/igevin/mHost-go/internal/storage"
)

// DefaultHostsPath 是各平台系统 hosts 路径（Alpha 支持 darwin/linux）。
const DefaultHostsPath = "/etc/hosts"

// Result 是启动准备的结果。
type Result struct {
	DataDir   string             // 工作区根（v2 存储所在处）
	HostsPath string             // 系统 hosts 路径
	Service   *hostssvc.Service  // 真实 HostsService
	Migration *app.WriteReceipt  // 非 nil 表示本次启动完成了 v1→v2 迁移
	Issues    []app.StorageIssue // 扫描/迁移产生的 informational issue
	// ImportedFrom 非空表示本次启动把该目录里的历史数据复制到了
	// 自己的数据目录（#66：一次性导入历史共享目录）。
	ImportedFrom string
}

// Options 覆盖启动默认值（测试注入临时目录与 hosts 文件）。
type Options struct {
	DataDir string // 默认 os.UserConfigDir()/mHost-go
	// LegacyDataDirs 是历史共享目录的候选路径（默认
	// datadir.LegacyCandidates()）。只在用默认数据目录时做一次性导入，
	// 源目录只读、不写。
	LegacyDataDirs []string
	HostsPath      string // 默认 /etc/hosts；MHOST_HOSTS_PATH 环境变量优先
	SkipMigration  bool
}

// DefaultProfileContent 是空存储时创建的兜底 profile 内容。
const DefaultProfileContent = `# mHost 默认 profile
# 每行一条规则：IP 域名 [注释]；# 开头为注释行
127.0.0.1 localhost
`

const defaultProfileName = "默认"

// Prepare 执行启动准备。任何一步失败返回 error（UI 展示后退出）。
func Prepare(ctx context.Context, opts Options) (*Result, error) {
	dataDir := opts.DataDir
	if dataDir == "" {
		base, err := datadir.Default()
		if err != nil {
			return nil, &app.UIError{Kind: app.ErrorInvalidPath, Message: "Cannot locate the user config directory", Cause: err}
		}
		dataDir = base
	}
	hostsPath := opts.HostsPath
	if hostsPath == "" {
		hostsPath = os.Getenv("MHOST_HOSTS_PATH")
	}
	if hostsPath == "" {
		hostsPath = DefaultHostsPath
	}

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, &app.UIError{Kind: app.ErrorPermission, Message: "Cannot create the data directory", Path: dataDir, Cause: err}
	}

	var migration *app.WriteReceipt
	var issues []app.StorageIssue
	var importedFrom string

	if !opts.SkipMigration {
		// #66：只在使用默认数据目录时导入一次历史共享目录的数据。
		// 显式指定 MHOST_DATA_DIR 的用户不需要这份导入。
		if opts.DataDir == "" {
			legacyDirs := opts.LegacyDataDirs
			if len(legacyDirs) == 0 {
				candidates, err := datadir.LegacyCandidates()
				if err != nil {
					return nil, &app.UIError{Kind: app.ErrorInvalidPath, Message: "Cannot locate the user config directory", Cause: err}
				}
				legacyDirs = candidates
			}
			importedFrom, issues = importLegacyData(storage.NewStore(storage.NewOSVolume()), legacyDirs, dataDir)
		}

		storageService := storage.NewService()
		// 无 manifest = 全新安装，跳过存储检查与迁移
		if _, err := os.Stat(filepath.Join(dataDir, storage.FileManifest)); err == nil {
			workspace, err := storageService.InspectWritable(ctx, dataDir)
			if err != nil {
				return nil, err
			}
			issues = append(issues, workspace.Summary.Issues...)
			if workspace.StorageVersion < 2 {
				plan, err := storageService.PreviewMigration(ctx, workspace.ID)
				if err != nil {
					return nil, err
				}
				issues = append(issues, plan.Blockers...)
				if len(plan.Blockers) == 0 {
					receipt, err := storageService.ApplyMigration(ctx, workspace.ID, plan.ID)
					if receipt.Results != nil {
						migration = &receipt
					}
					for _, result := range receipt.Results {
						if result.Issue != nil {
							issues = append(issues, *result.Issue)
						}
					}
					if err != nil {
						// 迁移失败：回执已带出问题明细，整体失败由 UI 决定重试/退出
						return &Result{DataDir: dataDir, HostsPath: hostsPath, Migration: migration, Issues: issues, ImportedFrom: importedFrom}, err
					}
				}
			}
		} else if os.IsNotExist(err) {
			// 全新安装：写出最小 v2 manifest，让存储扫描/快照页可用
			manifest := storage.Manifest{
				Version:     2,
				AppVersion:  version.Version,
				UpdatedAt:   time.Now().UTC(),
				DNSEnabled:  boolPtr(false),
				OriginalDNS: &storage.OriginalDNS{Kind: storage.OriginalDNSDHCPEmpty},
			}
			data, err := json.MarshalIndent(manifest, "", "  ")
			if err != nil {
				return nil, err
			}
			volume := storage.NewOSVolume()
			if err := volume.WriteAtomic(filepath.Join(dataDir, storage.FileManifest), data, storage.FilePerm); err != nil {
				return nil, &app.UIError{Kind: app.ErrorWrite, Message: "Cannot initialize the data directory", Path: dataDir, Cause: err}
			}
		} else {
			return nil, &app.UIError{Kind: app.ErrorPermission, Message: "Cannot read the data directory", Path: dataDir, Cause: err}
		}
	}

	volume := storage.NewOSVolume()
	// apply 备份目录必须与存储层 backups/ 分开：两者 index.json 格式不同
	//（数组 vs 对象），共用会让迁移后的首次 Apply 因索引解析失败而整体
	// 不可用（review 必须修复项）。
	hostsService := hostssvc.New(dataDir, hostsPath, filepath.Join(dataDir, "apply-backups"), volume)

	profiles, err := hostsService.ListProfiles(ctx)
	if err != nil {
		return nil, err
	}
	if len(profiles) == 0 {
		if _, err := hostsService.CreateProfile(ctx, defaultProfileName, DefaultProfileContent); err != nil {
			return nil, err
		}
	}

	return &Result{
		DataDir:      dataDir,
		HostsPath:    hostsPath,
		Service:      hostsService,
		Migration:    migration,
		Issues:       issues,
		ImportedFrom: importedFrom,
	}, nil
}

// importLegacyData 把历史共享目录里的数据复制到本应用自己的目录
// （#66）。只复制，不移动、不删除：源项目 mHost 还在用那个目录，
// 删掉它等于删掉别人的数据。
//
// legacyDirs 是历史目录的候选路径，按优先级取第一个像存储目录的。
// 复制成功返回来源目录；没有可导入的数据时返回空串；跳过或失败时
// 返回一条可见的 warning issue（用户不该在毫无提示的情况下看到
// 一个空的 profile 列表）。
func importLegacyData(store *storage.Store, legacyDirs []string, target string) (string, []app.StorageIssue) {
	if target == "" {
		return "", nil
	}
	legacy, _, issues := pickLegacyDir(legacyDirs, target)
	if legacy == "" {
		return "", issues
	}

	state, hasState := readImportState(target)
	handled := hasState && state.Source == legacy

	// 这个共享目录已经处理过了：不再重复提示，也不再重复导入。
	if handled {
		switch state.Status {
		case importStatusImported, importStatusSkipped:
			return "", nil
		}
	}

	// 目标目录里已经有数据：不覆盖用户现有数据。上一次导入失败
	// 待重试时例外——但那时也要先把旧数据挪到备份目录，绝不直接
	// 删掉用户自己的 profile。
	backupPath := ""
	if dirHasUserData(target) {
		if !(handled && state.Status == importStatusPending) {
			if err := writeImportState(target, legacy, importStatusSkipped); err != nil {
				return "", importIssue(legacy, err)
			}
			return "", []app.StorageIssue{{
				Code:        "legacy_import_skipped",
				Severity:    app.SeverityWarning,
				Path:        legacy,
				Message:     fmt.Sprintf("Found existing data in %s, but it was not imported: %s already contains data. Both directories stay untouched.", legacy, target),
				Recoverable: true,
			}}
		}
		backup, err := backupDataDir(target)
		if err != nil {
			return "", importFailed(legacy, target, fmt.Errorf("cannot back up the existing data directory: %w", err))
		}
		backupPath = backup
	}

	// 先复制到临时目录，再改名到位：中途被杀不会留下半个数据目录
	// （半个目录里有 manifest，下一次启动就不会再导入了）。
	tmp := target + importTempSuffix
	if err := os.RemoveAll(tmp); err != nil {
		return "", importFailed(legacy, target, err)
	}
	if err := store.CopyTree(legacy, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return "", importFailed(legacy, target, err)
	}
	// 导入的内容必须是自己认得的存储目录：源应用正在写文件时可能
	// 拷到一半，manifest 也可能不是本应用支持的版本。校验不过就
	// 丢掉副本，保留下次重试的机会。
	if _, err := store.Scan(tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return "", importFailed(legacy, target, fmt.Errorf("the copied data is not a usable storage directory: %w", err))
	}
	if backupPath == "" {
		if err := os.RemoveAll(target); err != nil {
			_ = os.RemoveAll(tmp)
			return "", importFailed(legacy, target, err)
		}
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.RemoveAll(tmp)
		if backupPath != "" {
			// 装回去：不能因为导入失败就把用户的数据留在备份里
			_ = os.Rename(backupPath, target)
		}
		return "", importFailed(legacy, target, err)
	}
	// 导入成功：记下结论，下次启动静默（不再提示「没有导入」）。
	if err := writeImportState(target, legacy, importStatusImported); err != nil {
		return legacy, importIssue(legacy, err)
	}
	if backupPath != "" {
		return legacy, []app.StorageIssue{{
			Code:        "legacy_import_backup",
			Severity:    app.SeverityWarning,
			Path:        backupPath,
			Message:     fmt.Sprintf("The previous content of %s was moved to %s before importing; nothing was deleted.", target, backupPath),
			Recoverable: true,
		}}
	}
	return legacy, nil
}

// pickLegacyDir 在候选里挑出第一个像存储目录的（带 manifest.json）。
// 没有候选是存储目录时，挑第一个有内容的，并给出一条可见提示：
// 共享目录不是存储目录时用户必须知道，否则他只会以为数据丢了。
func pickLegacyDir(legacyDirs []string, target string) (string, string, []app.StorageIssue) {
	fallback := ""
	for _, dir := range legacyDirs {
		if dir == "" || dir == target {
			continue
		}
		if manifestExists(dir) {
			return dir, fallback, nil
		}
		if fallback == "" {
			if files, err := dirHasFiles(dir); err != nil {
				return "", "", []app.StorageIssue{{
					Code:        "legacy_unreadable",
					Severity:    app.SeverityWarning,
					Path:        dir,
					Message:     fmt.Sprintf("Cannot read %s: %v. Nothing was imported.", dir, err),
					Recoverable: true,
				}}
			} else if files {
				fallback = dir
			}
		}
	}
	if fallback == "" {
		return "", "", nil
	}
	state, hasState := readImportState(target)
	if hasState && state.Source == fallback && state.Status == importStatusNotStorage {
		return "", fallback, nil
	}
	if err := writeImportState(target, fallback, importStatusNotStorage); err != nil {
		return "", fallback, []app.StorageIssue{importIssue(fallback, err)[0]}
	}
	return "", fallback, []app.StorageIssue{{
		Code:        "legacy_not_storage",
		Severity:    app.SeverityWarning,
		Path:        fallback,
		Message:     fmt.Sprintf("Found files in %s but no manifest.json; nothing was imported. This app stores its data in %s.", fallback, target),
		Recoverable: true,
	}}
}

// backupDataDir 把数据目录挪到带时间戳的备份目录（导入要覆盖它时
// 用）。返回备份路径；目录不存在时返回空串。
func backupDataDir(target string) (string, error) {
	if !dirHasUserData(target) {
		return "", nil
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	backup := fmt.Sprintf("%s.backup-%s", target, stamp)
	for i := 1; ; i++ {
		if _, err := os.Stat(backup); os.IsNotExist(err) {
			break
		}
		if i > 50 {
			return "", fmt.Errorf("too many backups next to %s", target)
		}
		backup = fmt.Sprintf("%s.backup-%s-%d", target, stamp, i)
	}
	if err := os.Rename(target, backup); err != nil {
		return "", err
	}
	return backup, nil
}

// importTempSuffix 是导入过程中的临时目录后缀。
const importTempSuffix = ".importing"

// importStateFile 记录共享目录的处理结论，放在数据目录里（点开头，
// 不参与存储扫描）。有了它，「已经导入过」「因为目标已有数据而
// 跳过」「不是存储目录」「失败待重试」四种状态才能跨启动保留，
// 一次性提示才不会变成每次启动都刷屏。
const importStateFile = ".import-state"

// 导入状态取值。
const (
	importStatusImported   = "imported"
	importStatusSkipped    = "skipped"
	importStatusNotStorage = "not_storage"
	importStatusPending    = "pending"
)

// importState 是共享目录的处理结论。
type importState struct {
	Source string `json:"source"`
	Status string `json:"status"`
}

// readImportState 读取导入状态；没有状态文件时返回 false。
func readImportState(target string) (importState, bool) {
	data, err := os.ReadFile(filepath.Join(target, importStateFile))
	if err != nil {
		return importState{}, false
	}
	var state importState
	if err := json.Unmarshal(data, &state); err != nil {
		return importState{}, false
	}
	return state, true
}

// writeImportState 记录导入状态（失败不致命：状态文件只是提示与
// 重试的依据，丢了最坏是重复提示一次）。
func writeImportState(target, source, status string) error {
	if err := os.MkdirAll(target, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(importState{Source: source, Status: status})
	if err != nil {
		return err
	}
	return storage.NewOSVolume().WriteAtomic(filepath.Join(target, importStateFile), data, storage.FilePerm)
}

// importFailed 标记「失败待重试」，并返回可见的 warning issue。
func importFailed(legacy, target string, err error) []app.StorageIssue {
	if stateErr := writeImportState(target, legacy, importStatusPending); stateErr != nil {
		err = fmt.Errorf("%w (also cannot record the retry state: %v)", err, stateErr)
	}
	return []app.StorageIssue{{
		Code:        "legacy_import_failed",
		Severity:    app.SeverityWarning,
		Path:        legacy,
		Message:     fmt.Sprintf("Cannot import existing data from %s: %v. The data is still there; it will be imported on the next launch.", legacy, err),
		Recoverable: true,
	}}
}

// importIssue 把导入失败包装成可见的 warning issue。
func importIssue(legacy string, err error) []app.StorageIssue {
	return []app.StorageIssue{{
		Code:        "legacy_import_failed",
		Severity:    app.SeverityWarning,
		Path:        legacy,
		Message:     fmt.Sprintf("Cannot import existing data from %s: %v", legacy, err),
		Recoverable: true,
	}}
}

// dirEmptyOrMissing 判断目录不存在或没有内容。
func dirEmptyOrMissing(dir string) bool {
	files, err := dirHasFiles(dir)
	return err == nil && !files
}

// dirHasFiles 判断目录里有没有内容。读不出来时返回错误，不能当成
// 「有内容」——那会让提示的原因与真实原因不符。
func dirHasFiles(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return len(entries) > 0, nil
}

// dirHasUserData 判断目录里有没有用户数据。本应用自己的状态文件
// 不算用户数据：它只记录「共享目录处理到哪一步了」。
func dirHasUserData(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Name() == importStateFile {
			continue
		}
		return true
	}
	return false
}

// manifestExists 判断目录里有没有 manifest.json（是存储目录的标志）。
func manifestExists(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, storage.FileManifest))
	return err == nil
}

func boolPtr(v bool) *bool { return &v }
