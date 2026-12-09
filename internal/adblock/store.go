package adblock

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 磁盘布局，与源项目（src-tauri/crates/mhost-storage/src/adblock.rs）一致：
//
//	{root}/
//	  adblock.json              # State 整体序列化
//	  adblock-cache/{id}.txt    # 每个来源最近一次抓到的内容
//
// 两边共用一个存储目录时能互相看到对方的状态与缓存。
const (
	// StateFileName 是状态文件名。
	StateFileName = "adblock.json"
	// CustomBlockFileName 是自定义手动屏蔽域名的独立侧车文件名（#187）。
	// 不放进 adblock.json，以保持与原版 Rust mHost 的 schema 100% 兼容。
	CustomBlockFileName = "adblock-custom.json"
	// CacheDirName 是缓存目录名。
	CacheDirName = "adblock-cache"
	// CacheFileExtension 是缓存文件扩展名。
	CacheFileExtension = ".txt"
)

// Store 读写广告屏蔽的状态与来源缓存。
//
// 所有写入都走原子替换（临时文件 → rename → 读回验证），与项目里其他
// 持久化的做法一致：崩溃不会留下半截文件。
type Store struct {
	directory string
	// now 用来给损坏备份文件起名，测试里可以替换。
	now func() time.Time
}

// NewStore 创建存储。directory 是存放 adblock.json 的目录（不存在会在
// 首次写入时创建）。
func NewStore(directory string) *Store {
	return &Store{directory: directory, now: time.Now}
}

// Directory 返回存储目录。
func (s *Store) Directory() string { return s.directory }

// StatePath 返回状态文件的路径。
func (s *Store) StatePath() string {
	return filepath.Join(s.directory, StateFileName)
}

// CustomBlocksPath 返回自定义屏蔽域名侧车文件的路径（#187）。
func (s *Store) CustomBlocksPath() string {
	return filepath.Join(s.directory, CustomBlockFileName)
}

// CustomConfig 是独立侧车文件 adblock-custom.json 里存放的扩展配置（#187/#188）。
// 放在独立文件里，避免向 adblock.json 写入原版 Rust mHost 不认识的字段。
type CustomConfig struct {
	Domains       []string
	CNAMECloaking bool
}

type customBlocksDoc struct {
	Domains       []string `json:"domains"`
	CNAMECloaking *bool    `json:"cname_cloaking,omitempty"`
}

// LoadCustomConfig 读取自定义屏蔽域名与 CNAME 伪装检测开关。
// 文件缺失时返回空域名列表且 CNAMECloaking 默认为 true；文件损坏时返回默认配置 + warning。
func (s *Store) LoadCustomConfig() (CustomConfig, []Issue, error) {
	defaults := CustomConfig{Domains: []string{}, CNAMECloaking: true}
	data, err := os.ReadFile(s.CustomBlocksPath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return defaults, nil, nil
		}
		return defaults, nil, fmt.Errorf("read %s: %w", CustomBlockFileName, err)
	}
	var doc customBlocksDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return defaults, []Issue{{
			Code:     "custom_blocks_corrupt",
			Severity: SeverityWarning,
			Message:  "The custom blocked domains list could not be read and was skipped.",
			Detail:   err.Error(),
		}}, nil
	}
	cfg := defaults
	if doc.Domains != nil {
		cfg.Domains = doc.Domains
	}
	if doc.CNAMECloaking != nil {
		cfg.CNAMECloaking = *doc.CNAMECloaking
	}
	return cfg, nil, nil
}

// SaveCustomConfig 原子写入自定义屏蔽域名与 CNAME 伪装检测开关（不动 adblock.json）。
func (s *Store) SaveCustomConfig(cfg CustomConfig) error {
	if err := os.MkdirAll(s.directory, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", s.directory, err)
	}
	domains := cfg.Domains
	if domains == nil {
		domains = []string{}
	}
	cname := cfg.CNAMECloaking
	data, err := json.MarshalIndent(customBlocksDoc{
		Domains:       domains,
		CNAMECloaking: &cname,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", CustomBlockFileName, err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(s.CustomBlocksPath(), data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", CustomBlockFileName, err)
	}
	return nil
}

// LoadCustomBlocks 读取自定义手动屏蔽域名列表。
func (s *Store) LoadCustomBlocks() ([]string, []Issue, error) {
	cfg, issues, err := s.LoadCustomConfig()
	return cfg.Domains, issues, err
}

// SaveCustomBlocks 原子写入自定义手动屏蔽域名列表，保留既有 CNAME 伪装设置。
func (s *Store) SaveCustomBlocks(domains []string) error {
	cfg, _, _ := s.LoadCustomConfig()
	cfg.Domains = domains
	return s.SaveCustomConfig(cfg)
}

// Load 读状态。
//
// 三种情况：
//
//   - 文件缺失：首次运行，返回默认状态，不算错；
//   - 文件损坏（不是 JSON 对象、字段类型不对）：把坏文件**改名保留**成
//     adblock.json.corrupt-<时间戳>，返回默认状态 + 一条 error 级问题。
//     源项目 PR #131 review finding 0.2 的教训：直接返回默认状态的话，
//     下一次保存就会把用户的白名单和来源列表静默清空；
//   - 文件读不出来（权限等）：返回错误。调用方要能看到「配置读不了」，
//     而不是拿到一份默认状态然后把用户的配置覆盖掉。
//
// 读进来的状态还会被检查一遍：**结构性问题**（非 UUID 的来源 id、不认识
// 的枚举值、负数）作为问题报出来，条目本身原样保留 —— 读的时候不该丢用户
// 配置。
//
// 「加载规则时才发现」的问题（来源没有缓存、缓存里没有规则、白名单条目
// 非法、来源没有 URL）**不在这里报**，由 CompileRules / Sync 报：它才是
// 决定引擎行为的那一次，两边都报会让界面显示重复的警告。
func (s *Store) Load() (State, []Issue, error) {
	data, err := os.ReadFile(s.StatePath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Default(), nil, nil
		}
		return Default(), nil, fmt.Errorf("read %s: %w", StateFileName, err)
	}

	state, err := decodeState(data)
	if err != nil {
		backup, backupErr := s.keepCorruptFileAside()
		issue := Issue{
			Code:     "corrupt_state",
			Severity: SeverityError,
			Message: fmt.Sprintf(
				"%s is corrupted (%v); it was moved aside to %s and ad blocking fell back to the default state",
				StateFileName, err, filepath.Base(backup),
			),
			Detail: "re-add the sources and whitelist on the Ad Blocking page, or restore the file by hand",
		}
		if backupErr != nil {
			issue.Message = fmt.Sprintf(
				"%s is corrupted (%v) and could not be moved aside (%v); ad blocking fell back to the default state",
				StateFileName, err, backupErr,
			)
			issue.Detail = "the next save will overwrite the corrupted file"
		}
		return Default(), []Issue{issue}, nil
	}
	return state, normalizeLoadedState(&state), nil
}

// decodeState 把字节解成状态。
//
// `null`、数组、字符串、数字、空文件都不是合法状态：Rust 侧反序列化到
// 结构体会直接报错，这里必须同样按损坏处理，否则会把「全零状态」当成
// 用户的配置写回去。
func decodeState(data []byte) (State, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return State{}, fmt.Errorf("not a JSON object: %s", truncateForMessage(trimmed))
	}
	var state State
	if err := json.Unmarshal(trimmed, &state); err != nil {
		return State{}, err
	}
	return state, nil
}

// normalizeLoadedState 检查读进来的状态，报出需要用户知道的问题，并把
// 兜底值填回去。
//
// 只兜底、不删条目：读的时候丢条目等于静默删用户配置。
//
// 枚举的两种「不对」要分开看：
//
//   - 字段缺失（空字符串）：按默认值处理，不报问题。手工编辑过的文件、
//     源项目更早的版本都可能没有这个键；
//   - 字段有值但我们不认识：报 error 级问题。文件多半是更新的版本写的，
//     用户该知道自己的配置被降级解读了。
//
// 未知的 response 兜底成 zero_address —— 它是「继续拦」的那一侧：猜错
// 格式只是拦得不一样，猜成放行就等于广告屏蔽悄悄失效了。
func normalizeLoadedState(state *State) []Issue {
	var issues []Issue

	// 负数夹到 0 并报出来。源项目的 refresh_interval_hours 是 u32、
	// rule_count 是 usize，负数在那里是解析错误（整份文件按损坏处理）；
	// 这里选择「坏值可见、又不丢整份配置」：夹到 0 之后存回去也不会写出
	// 负数，界面照样能看到一条警告。
	if state.RefreshIntervalHours < 0 {
		issues = append(issues, Issue{
			Code:     "negative_refresh_interval",
			Severity: SeverityWarning,
			Message: fmt.Sprintf(
				"the refresh interval is %d hours, which cannot be negative; it was reset to 0 (automatic refresh off)",
				state.RefreshIntervalHours,
			),
			Detail: "set the interval on the Ad Blocking page",
		})
		state.RefreshIntervalHours = 0
	}

	for index := range state.Sources {
		source := &state.Sources[index]
		if source.RuleCount < 0 {
			issues = append(issues, Issue{
				Code:     "negative_rule_count",
				Severity: SeverityWarning,
				Message: fmt.Sprintf(
					"source %q reports %d rules, which cannot be negative; it was reset to 0",
					source.Name, source.RuleCount,
				),
				Detail: "refresh the source to recount its rules",
			})
			source.RuleCount = 0
		}
		// 空 URL 不在这里报：它影响的是「加载规则」，由 CompileRules / Sync
		// 报（与白名单同一口径，避免界面显示重复的警告）。
		if !isUUID(source.ID) {
			issues = append(issues, Issue{
				Code:     "invalid_source_id",
				Severity: SeverityError,
				Message: fmt.Sprintf(
					"source %q has an id that is not a UUID (%q); its cache file is never read",
					source.Name, source.ID,
				),
				Detail: "remove and re-add the source on the Ad Blocking page",
			})
		}
		switch source.Response {
		case ResponseZeroAddress, ResponseNXDomain:
		case "":
			source.Response = ResponseZeroAddress
		default:
			issues = append(issues, Issue{
				Code:     "unknown_response",
				Severity: SeverityError,
				Message: fmt.Sprintf(
					"source %q uses an unknown response %q; falling back to %q",
					source.Name, source.Response, ResponseZeroAddress,
				),
				Detail: "the file was probably written by a newer version of the app",
			})
			source.Response = ResponseZeroAddress
		}
		switch source.Format {
		case FormatHosts, FormatDomains:
		case "":
			source.Format = FormatHosts
		default:
			issues = append(issues, Issue{
				Code:     "unknown_format",
				Severity: SeverityError,
				Message: fmt.Sprintf(
					"source %q uses an unknown blocklist format %q; falling back to %q",
					source.Name, source.Format, FormatHosts,
				),
				Detail: "the file was probably written by a newer version of the app",
			})
			source.Format = FormatHosts
		}
	}
	// 白名单的非法条目**不在这里报**：`CompileRules` / `Sync` 会报（它才是
	// 真正决定引擎行为的那一次），两处都报会让界面显示重复的警告。
	return issues
}

// SweepTemporaries 清掉本包原子写留下的临时文件，返回删掉的文件数。
//
// 进程在 rename 之前被杀掉，临时文件就留在存储目录或缓存目录里，永远没人
// 删。启动时扫一遍（接线在 #109）。
//
// **只删本包自己的临时文件**，而且判定是按「我们自己的命名」精确匹配的：
//
//	状态目录：.adblock.json.tmp-*
//	缓存目录：.<来源 id>.txt.tmp-*
//
// 不能用「隐藏文件 + 含 `.tmp-`」这种宽判定：`internal/storage` 的原子写
// 临时文件叫 `.tmp-<hex>`（volume.go），两个组件如果落在同一个目录，宽判定
// 会把**别人正在写**的临时文件删掉，那次写入就会失败（用户看到的是一条
// 莫名其妙的保存错误）。损坏备份（`adblock.json.corrupt-*`）、缓存文件、
// 用户自己的文件同样都不动。目录不存在不算错。
//
// 另一个前提：清扫在**启动时**做，而本应用同一时刻只有一个实例在写自己的
// 状态（DNS 模式有互斥检测），所以不会删到另一个实例刚建的临时文件。
func (s *Store) SweepTemporaries() (int, error) {
	removed := 0
	targets := []struct {
		directory string
		matches   func(name string) bool
	}{
		{directory: s.directory, matches: isStateTemporaryName},
		{directory: filepath.Join(s.directory, CacheDirName), matches: isCacheTemporaryName},
	}
	for _, target := range targets {
		entries, err := os.ReadDir(target.directory)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return removed, fmt.Errorf("read %s: %w", target.directory, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !target.matches(entry.Name()) {
				continue
			}
			path := filepath.Join(target.directory, entry.Name())
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return removed, fmt.Errorf("delete the leftover temporary file %s: %w", entry.Name(), err)
			}
			removed++
		}
	}
	return removed, nil
}

// isStateTemporaryName 判断是不是本包写状态或侧车文件时的临时文件：
// `.adblock.json.tmp-<随机>` 或 `.adblock-custom.json.tmp-<随机>`。
func isStateTemporaryName(name string) bool {
	return strings.HasPrefix(name, "."+StateFileName+".tmp-") ||
		strings.HasPrefix(name, "."+CustomBlockFileName+".tmp-")
}

// isCacheTemporaryName 判断是不是本包写缓存文件时的临时文件：
// `.<来源 id>.txt.tmp-<随机>`。
func isCacheTemporaryName(name string) bool {
	prefix, _, found := strings.Cut(name, ".tmp-")
	if !found || !strings.HasPrefix(prefix, ".") || !strings.HasSuffix(prefix, CacheFileExtension) {
		return false
	}
	// `.txt` 前面必须是来源 id（UUID），不能是别的组件的 `.tmp-xxx.txt`。
	return isUUID(strings.TrimSuffix(strings.TrimPrefix(prefix, "."), CacheFileExtension))
}

// keepCorruptFileAside 把坏文件改名保留，返回备份路径。
//
// 文件名带微秒时间戳；万一撞名（同一微秒内两次损坏、或者时钟回拨）就加
// 计数器，绝不覆盖上一份备份 —— 上一份也是用户的配置。
func (s *Store) keepCorruptFileAside() (string, error) {
	stamp := s.now().UTC()
	base := fmt.Sprintf("%s.corrupt-%s%06d", StateFileName, stamp.Format("20060102150405"), stamp.Nanosecond()/1000)
	candidate := filepath.Join(s.directory, base)
	for counter := 1; counter <= 1024; counter++ {
		if _, err := os.Stat(candidate); errors.Is(err, fs.ErrNotExist) {
			break
		}
		candidate = filepath.Join(s.directory, fmt.Sprintf("%s-%d", base, counter))
	}
	if err := os.Rename(s.StatePath(), candidate); err != nil {
		return candidate, fmt.Errorf("move the corrupted %s aside: %w", StateFileName, err)
	}
	return candidate, nil
}

// Save 原子地写状态，并读回验证。
//
// 状态里带着非 UUID 的来源 id 时**照样写**：写盘本身不危险 —— 危险的是
// 拿它拼路径，而所有拼路径的地方都先过 isUUID（CachePath）。这里拒绝的
// 话，用户会陷入死局：Load 保留了那条坏条目（不能静默删用户配置），Save
// 又不让写，于是连「关掉广告屏蔽」都做不到。坏条目由 Load 报出来、由界面
// 引导用户删掉重加。
func (s *Store) Save(state State) error {
	if err := os.MkdirAll(s.directory, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", s.directory, err)
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", StateFileName, err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic(s.StatePath(), data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", StateFileName, err)
	}
	return nil
}

// CachePath 返回一个来源的缓存文件路径。
//
// source_id 来自磁盘（adblock.json 可能被篡改），拼路径之前必须是 UUID
// —— #117 在快照索引上踩过同一个坑：不校验就等于允许读到存储目录之外。
func (s *Store) CachePath(sourceID string) (string, error) {
	if !isUUID(sourceID) {
		return "", fmt.Errorf("source id %q is not a UUID", sourceID)
	}
	return filepath.Join(s.directory, CacheDirName, sourceID+CacheFileExtension), nil
}

// HasCache 报告该来源的缓存文件是否存在（不读取文件内容）。
func (s *Store) HasCache(sourceID string) bool {
	path, err := s.CachePath(sourceID)
	if err != nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// ReadCache 读一个来源的缓存内容。从没抓过（文件不存在）时 ok 为 false。
func (s *Store) ReadCache(sourceID string) (string, bool, error) {
	data, ok, err := s.readCacheBytes(sourceID)
	if err != nil || !ok {
		return "", ok, err
	}
	return string(data), true, nil
}

// readCacheBytes 以原始字节读出来源缓存，避免无谓的 string(data) 整文件拷贝（#189）。
func (s *Store) readCacheBytes(sourceID string) ([]byte, bool, error) {
	path, err := s.CachePath(sourceID)
	if err != nil {
		return nil, false, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read cache %s: %w", filepath.Base(path), err)
	}
	return data, true, nil
}

// WriteCache 原子地写一个来源的缓存内容，并读回验证。
func (s *Store) WriteCache(sourceID string, content []byte) error {
	path, err := s.CachePath(sourceID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", CacheDirName, err)
	}
	if err := writeFileAtomic(path, content, 0o600); err != nil {
		return fmt.Errorf("write cache %s: %w", filepath.Base(path), err)
	}
	return nil
}

// DeleteCache 删除一个来源的缓存文件。幂等：文件不存在不算错。
func (s *Store) DeleteCache(sourceID string) error {
	path, err := s.CachePath(sourceID)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete cache %s: %w", filepath.Base(path), err)
	}
	return nil
}

// writeFileAtomic 原子替换：临时文件 → fsync → rename → 读回验证。
//
// 读回验证不是装饰：rename 成功不等于内容对（磁盘满、文件系统异常、被
// 别的进程同时替换，都会让「命令成功」和「文件正确」脱节）。项目里所有
// 改系统状态的写入都遵守这条规矩（DNS 接管、恢复、备份）。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create a temporary file: %w", err)
	}
	temporaryPath := temporary.Name()
	// 任何一步失败都要清掉临时文件：留一个 .tmp 在缓存目录里，下一次
	// 扫描会把它当成来源的缓存。
	cleanup := func() { _ = os.Remove(temporaryPath) }

	expectedSum := sha256.Sum256(data)
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		cleanup()
		return fmt.Errorf("write the temporary file: %w", err)
	}
	if err := temporary.Chmod(perm); err != nil {
		_ = temporary.Close()
		cleanup()
		return fmt.Errorf("set permissions on the temporary file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		cleanup()
		return fmt.Errorf("sync the temporary file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close the temporary file: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		cleanup()
		return fmt.Errorf("replace %s: %w", filepath.Base(path), err)
	}

	// 流式 SHA-256 读回验证（32KB 缓冲）：保留写后校验安全不变量，同时消除
	// 大缓存写盘时 os.ReadFile 带来的双倍堆内存峰值（#189）。
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("read %s back: %w", filepath.Base(path), err)
	}
	defer func() { _ = file.Close() }()
	hasher := sha256.New()
	buffer := make([]byte, 32*1024)
	writtenBytes, err := io.CopyBuffer(hasher, file, buffer)
	if err != nil {
		return fmt.Errorf("read %s back: %w", filepath.Base(path), err)
	}
	if writtenBytes != int64(len(data)) || !bytes.Equal(hasher.Sum(nil), expectedSum[:]) {
		return fmt.Errorf("read %s back: content differs from what was written", filepath.Base(path))
	}
	return nil
}

// isUUID 判断一个字符串是不是 UUID（8-4-4-4-12 的十六进制）。
//
// 口径与 internal/storage 的 validUUID 一致：凡是
// 由磁盘上的 id 拼路径的地方，都必须先过这一关。
func isUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for index := 0; index < len(value); index++ {
		character := value[index]
		switch index {
		case 8, 13, 18, 23:
			if character != '-' {
				return false
			}
		default:
			if !isHexDigit(character) {
				return false
			}
		}
	}
	return true
}

// isHexDigit 判断是不是十六进制数字（大小写都算）。
func isHexDigit(character byte) bool {
	switch {
	case character >= '0' && character <= '9':
		return true
	case character >= 'a' && character <= 'f':
		return true
	case character >= 'A' && character <= 'F':
		return true
	}
	return false
}

// truncateForMessage 把过长的内容截短，好放进错误信息里。
func truncateForMessage(data []byte) string {
	const limit = 40
	if len(data) <= limit {
		return string(data)
	}
	return string(data[:limit]) + "…"
}
