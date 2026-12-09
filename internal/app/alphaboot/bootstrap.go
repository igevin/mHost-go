// Package alphaboot 完成 Hosts-only Alpha 的首次启动准备（#25）：
// 定位数据目录 → v1 数据原地迁移（存储服务）→ 缺省 profile 兜底 →
// 构造真实 HostsService。返回迁移回执与扫描 issue 供 UI 展示。
package alphaboot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/igevin/mHost-go/internal/adblock"
	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/adblocksvc"
	"github.com/igevin/mHost-go/internal/app/datadir"
	"github.com/igevin/mHost-go/internal/app/dnssvc"
	"github.com/igevin/mHost-go/internal/app/hostssvc"
	"github.com/igevin/mHost-go/internal/app/version"
	"github.com/igevin/mHost-go/internal/dnsreload"
	"github.com/igevin/mHost-go/internal/dnsruntime"
	"github.com/igevin/mHost-go/internal/storage"
)

// DefaultHostsPath 是各平台系统 hosts 路径（Alpha 支持 darwin/linux）。
const DefaultHostsPath = "/etc/hosts"

// Result 是启动准备的结果。
type Result struct {
	DataDir   string            // 工作区根（v2 存储所在处）
	HostsPath string            // 系统 hosts 路径
	Service   *hostssvc.Service // 真实 HostsService
	// DNS 是真实 DNSService（#71）。DNS Profile 与 hosts Profile 共用
	// 同一份存储，只是模式与目录不同。
	DNS *dnssvc.Service
	// DNSRuntime 是 DNS 模式的运行时（本地 server、提权 proxy、系统
	// DNS 生命周期）。为 nil 表示这台机器上组装不起来（例如没有打包
	// 提权 helper），DNS 页就只有 Profile 管理。
	DNSRuntime *dnsruntime.Runtime
	// DNSRules 是规则热加载的控制器：UI 保存 Profile 与规则文件变化
	// 都走它。
	DNSRules *dnsreload.Controller
	// AdBlock 是广告屏蔽的服务（#109）。为 nil 表示状态文件读不出来，
	// 界面要说明原因而不是把开关藏起来。
	AdBlock   *adblocksvc.Service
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
	dnsService := dnssvc.New(dataDir, volume)

	profiles, err := hostsService.ListProfiles(ctx)
	if err != nil {
		return nil, err
	}
	if len(profiles) == 0 {
		if _, err := hostsService.CreateProfile(ctx, defaultProfileName, DefaultProfileContent); err != nil {
			return nil, err
		}
	}

	adBlockService, adBlockIssues := adBlock(dataDir)
	issues = append(issues, adBlockIssues...)

	var adBlockEngine *adblock.Engine
	var waitAdBlockReady func(context.Context) error
	if adBlockService != nil {
		adBlockEngine = adBlockService.Engine()
		waitAdBlockReady = adBlockService.WaitReady
		// 后台自动刷新跟着应用的生命周期走；Close 由界面在退出时调。
		adBlockService.StartAutoRefresh(ctx)
	}

	runtime, rules, ruleIssues, runtimeErr := dnsRuntime(dataDir, adBlockEngine, waitAdBlockReady)
	issues = append(issues, ruleIssues...)
	if runtimeErr != nil {
		// DNS 模式起不来不该挡住应用启动：记一条 issue，DNS 页只保留
		// Profile 管理。
		issues = append(issues, app.StorageIssue{
			Code: "dns_runtime_unavailable", Severity: app.SeverityWarning,
			Message: "DNS mode is unavailable in this build",
			Detail:  runtimeErr.Error(), Recoverable: true,
		})
	} else if adBlockService != nil && runtime != nil {
		// 广告屏蔽开关、白名单或启用来源发生变化时，若 DNS 模式正在运行，
		// 异步防抖刷新系统 DNS 缓存，确保 macOS mDNSResponder 立即生效（#183）。
		adBlockService.SetOnEffectiveChange(runtime.ScheduleSystemCacheFlush)
	}

	return &Result{
		DataDir:      dataDir,
		HostsPath:    hostsPath,
		Service:      hostsService,
		DNS:          dnsService,
		DNSRuntime:   runtime,
		DNSRules:     rules,
		AdBlock:      adBlockService,
		Migration:    migration,
		Issues:       issues,
		ImportedFrom: importedFrom,
	}, nil
}

// importLegacyData 把历史共享目录里的数据复制到本应用自己的目录
// （#66）。只复制，不移动、不删除：源项目 mHost 还在用那个目录，
// 删掉它等于删掉别人的数据。
//
// legacyDirs 是历史目录的候选路径（macOS 一个，Linux 两个）。按顺序
// 试：只有自己读得懂的候选才会被导入；读不懂的候选记为「不可用」，
// 不再挡着后面的候选。复制成功返回来源目录；没有可导入的数据时返回
// 空串；跳过或失败时返回一条可见的 warning issue（用户不该在毫无
// 提示的情况下看到一个空的 profile 列表）。
func importLegacyData(store *storage.Store, legacyDirs []string, target string) (string, []app.StorageIssue) {
	if target == "" {
		return "", nil
	}
	// 清掉上次中断留下的临时目录（里面是一份历史数据的副本，留着
	// 既占地方又不容易被用户发现）。
	_ = os.RemoveAll(target + importTempSuffix)

	states := readImportStates(target)
	var notices []app.StorageIssue
	var importIssues []app.StorageIssue
	var sources []string

	seen := make(map[string]bool, len(legacyDirs))
	for _, dir := range legacyDirs {
		if dir == "" || dir == target || seen[dir] {
			continue
		}
		seen[dir] = true
		// 已经处理完的来源不再重复提示，也不再尝试导入。
		if state, known := states[dir]; known && importStateTerminal(state) {
			continue
		}
		if !manifestExists(dir) {
			files, err := dirHasFiles(dir)
			if err != nil {
				// 读不出来的目录：提示一次，但下次启动仍然重试（权限
				// 恢复、挂载回来之后数据还是能迁过来）。
				alreadyWarned := states[dir] == importStatusUnreadable
				if !alreadyWarned {
					if stateErr := writeImportState(target, dir, importStatusUnreadable); stateErr != nil {
						notices = append(notices, importIssue(dir, stateErr)[0])
						continue
					}
					notices = append(notices, app.StorageIssue{
						Code:        "legacy_unreadable",
						Severity:    app.SeverityWarning,
						Path:        dir,
						Message:     fmt.Sprintf("Cannot read %s: %v. Nothing was imported; it will be retried on the next launch.", dir, err),
						Recoverable: true,
					})
				}
				continue
			}
			if !files {
				continue
			}
			// 有文件但不是存储目录：用户必须知道，否则他只会以为数据丢了。
			// 提示一次即可；源应用之后补上 manifest，仍能正常导入。
			if states[dir] == importStatusNotStorage {
				continue
			}
			if err := writeImportState(target, dir, importStatusNotStorage); err != nil {
				notices = append(notices, importIssue(dir, err)[0])
				continue
			}
			notices = append(notices, app.StorageIssue{
				Code:        "legacy_not_storage",
				Severity:    app.SeverityWarning,
				Path:        dir,
				Message:     fmt.Sprintf("Found files in %s but no manifest.json; nothing was imported. This app stores its data in %s.", dir, target),
				Recoverable: true,
			})
			continue
		}
		sources = append(sources, dir)
	}

	for _, source := range sources {
		// 来源目录自己都读不成存储目录：记下来，继续试下一个候选。
		// 版本不受支持是终态（重试也不会变好）；读取/解析失败可能是
		// 瞬时的（源应用正在写文件），按可重试处理，下次启动再试。
		if _, err := store.Scan(source); err != nil {
			status := importStatusPending
			message := fmt.Sprintf("Cannot read %s as a storage directory (%v); it will be imported on the next launch.", source, err)
			if errors.Is(err, storage.ErrUnsupportedStorageVersion) {
				status = importStatusRejected
				message = fmt.Sprintf("%s uses a storage version this app cannot read (%v); nothing was imported from it.", source, err)
			}
			if stateErr := writeImportState(target, source, status); stateErr != nil {
				return "", append(notices, importIssue(source, stateErr)[0])
			}
			notices = append(notices, app.StorageIssue{
				Code:        "legacy_unusable",
				Severity:    app.SeverityWarning,
				Path:        source,
				Message:     message,
				Recoverable: true,
			})
			continue
		}
		imported, issues := importFromSource(store, source, target, states[source])
		if imported != "" {
			return imported, append(notices, append(importIssues, issues...)...)
		}
		// 这个候选没能导入：记下问题，继续试后面的候选——不能让一个
		// 失败的候选把后面的真数据饿死。
		importIssues = append(importIssues, issues...)
		if dirHasUserData(target) {
			// 数据目录已经有数据，后面的候选也都会被跳过，没必要再试
			break
		}
	}
	return "", append(notices, importIssues...)
}

// importFromSource 把一个来源目录的数据导入目标目录。来源目录已经
// 确认是本应用读得懂的存储目录。
func importFromSource(store *storage.Store, source, target, state string) (string, []app.StorageIssue) {
	// 导入会替换整个数据目录：先记住各来源目录已有的结论（备份会
	// 把数据目录改名走，那时就读不到了），替换后合并写回，否则别的
	// 候选的「已提示过」会被一起删掉，提示就会每次启动都刷一遍。
	states := readImportStates(target)

	// 目标目录里已经有数据：不覆盖用户现有数据。上一次导入失败待
	// 重试时例外——但那时也要先把旧数据挪到备份目录，绝不直接删掉
	// 用户自己的 profile。
	backupPath := ""
	if dirHasUserData(target) {
		if state != importStatusPending {
			if err := writeImportState(target, source, importStatusSkipped); err != nil {
				return "", importIssue(source, err)
			}
			return "", []app.StorageIssue{{
				Code:        "legacy_import_skipped",
				Severity:    app.SeverityWarning,
				Path:        source,
				Message:     fmt.Sprintf("Found existing data in %s, but it was not imported: %s already contains data. Both directories stay untouched.", source, target),
				Recoverable: true,
			}}
		}
		backup, err := backupDataDir(target)
		if err != nil {
			return "", importFailed(source, target, fmt.Errorf("cannot back up the existing data directory: %w", err))
		}
		backupPath = backup
	}

	// 先复制到临时目录，再改名到位：中途被杀不会留下半个数据目录
	// （半个目录里有 manifest，下一次启动就不会再导入了）。
	// 只搬本应用认识的条目：来源目录里的备份目录（索引格式未必
	// 一致）留在原地，搬进来会让后续写入解码失败。
	tmp := target + importTempSuffix
	if err := os.RemoveAll(tmp); err != nil {
		return "", failWithBackup(source, target, backupPath, err)
	}
	if err := store.CopyEntries(source, tmp, storage.ImportEntries); err != nil {
		_ = os.RemoveAll(tmp)
		return "", failWithBackup(source, target, backupPath, err)
	}
	// 导入的内容必须是自己认得的存储目录：源应用正在写文件时可能
	// 拷到一半。校验不过就丢掉副本，保留下次重试的机会。
	if _, err := store.Scan(tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return "", failWithBackup(source, target, backupPath, fmt.Errorf("the copied data is not a usable storage directory: %w", err))
	}
	if backupPath == "" {
		if err := os.RemoveAll(target); err != nil {
			_ = os.RemoveAll(tmp)
			return "", importFailed(source, target, err)
		}
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.RemoveAll(tmp)
		return "", failWithBackup(source, target, backupPath, err)
	}
	// 导入成功：记下结论，下次启动静默（不再提示「没有导入」）。
	states[source] = importStatusImported
	if err := writeImportStates(target, states); err != nil {
		return source, importIssue(source, err)
	}
	if backupPath != "" {
		return source, []app.StorageIssue{{
			Code:        "legacy_import_backup",
			Severity:    app.SeverityWarning,
			Path:        backupPath,
			Message:     fmt.Sprintf("The previous content of %s was moved to %s before importing; nothing was deleted.", target, backupPath),
			Recoverable: true,
		}}
	}
	return source, nil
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

// failWithBackup 处理「已经备份过数据目录」之后的失败：把备份装回
// 数据目录，装不回去时把备份路径写进 issue——用户原来的数据不能
// 因为一次导入失败就消失得无声无息。
func failWithBackup(source, target, backupPath string, err error) []app.StorageIssue {
	if backupPath == "" {
		return importFailed(source, target, err)
	}
	if restoreErr := restoreBackup(backupPath, target); restoreErr != nil {
		return append(importFailed(source, target, err), app.StorageIssue{
			Code:        "legacy_import_restore_failed",
			Severity:    app.SeverityWarning,
			Path:        backupPath,
			Message:     fmt.Sprintf("Cannot restore %s into %s (%v); your previous data is still in %s.", backupPath, target, restoreErr, backupPath),
			Recoverable: true,
		})
	}
	return importFailed(source, target, err)
}

// restoreBackup 把备份目录挪回数据目录。装不回去时把错误带出去：
// 用户原来的数据滞留在备份目录里，必须让他知道路径。
func restoreBackup(backupPath, target string) error {
	return os.Rename(backupPath, target)
}

// importTempSuffix 是导入过程中的临时目录后缀。
const importTempSuffix = ".importing"

// importStateFile 记录各历史目录的处理结论，放在数据目录里（点开头，
// 不参与存储扫描）。有了它，「已经导入过」「因为目标已有数据而
// 跳过」「不是存储目录」「不可用」「失败待重试」这些状态才能跨启动
// 保留，一次性提示才不会变成每次启动都刷屏。
const importStateFile = ".import-state"

// 导入状态取值。
const (
	importStatusImported   = "imported"
	importStatusSkipped    = "skipped"
	importStatusNotStorage = "not_storage"
	importStatusUnreadable = "unreadable"
	importStatusRejected   = "rejected"
	importStatusPending    = "pending"
)

// importStateTerminal 判断状态是否终态：终态的来源不再重试，也不再
// 提示。pending（失败待重试）与 unreadable（读不出来）都还可以再试。
func importStateTerminal(status string) bool {
	switch status {
	case importStatusImported, importStatusSkipped, importStatusRejected:
		return true
	}
	return false
}

// importStates 是各历史目录的处理结论（来源目录 → 状态）。
type importStates map[string]string

// readImportStates 读取导入状态；没有状态文件时返回空表。
func readImportStates(target string) importStates {
	data, err := os.ReadFile(filepath.Join(target, importStateFile))
	if err != nil {
		return importStates{}
	}
	var states importStates
	if err := json.Unmarshal(data, &states); err != nil {
		return importStates{}
	}
	if states == nil {
		return importStates{}
	}
	return states
}

// writeImportState 记录某个来源目录的处理结论（失败不致命：状态文件
// 只是提示与重试的依据，丢了最坏是重复提示一次）。
func writeImportState(target, source, status string) error {
	states := readImportStates(target)
	states[source] = status
	return writeImportStates(target, states)
}

// writeImportStates 写入各来源目录的处理结论。
func writeImportStates(target string, states importStates) error {
	if err := os.MkdirAll(target, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(states)
	if err != nil {
		return err
	}
	return storage.NewOSVolume().WriteAtomic(filepath.Join(target, importStateFile), data, storage.FilePerm)
}

// importFailed 标记「失败待重试」，并返回可见的 warning issue。
func importFailed(source, target string, err error) []app.StorageIssue {
	if stateErr := writeImportState(target, source, importStatusPending); stateErr != nil {
		err = fmt.Errorf("%w (also cannot record the retry state: %v)", err, stateErr)
	}
	return []app.StorageIssue{{
		Code:        "legacy_import_failed",
		Severity:    app.SeverityWarning,
		Path:        source,
		Message:     fmt.Sprintf("Cannot import existing data from %s: %v. The data is still there; it will be imported on the next launch.", source, err),
		Recoverable: true,
	}}
}

// importIssue 把导入失败包装成可见的 warning issue。
func importIssue(source string, err error) []app.StorageIssue {
	return []app.StorageIssue{{
		Code:        "legacy_import_failed",
		Severity:    app.SeverityWarning,
		Path:        source,
		Message:     fmt.Sprintf("Cannot import existing data from %s: %v", source, err),
		Recoverable: true,
	}}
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

// dirHasUserData 判断目录里有没有本应用的用户数据。只认本应用认识的
// 数据条目（manifest.json、profiles/ 等）：.DS_Store 这类系统残留
// 不算——否则在 Finder 里点进目录就会让导入被永久跳过。
func dirHasUserData(dir string) bool {
	for _, entry := range storage.ImportEntries {
		if _, err := os.Stat(filepath.Join(dir, entry)); err == nil {
			return true
		}
	}
	return false
}

// manifestExists 判断目录里有没有 manifest.json（是存储目录的标志）。
func manifestExists(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, storage.FileManifest))
	return err == nil
}

func boolPtr(v bool) *bool { return &v }
