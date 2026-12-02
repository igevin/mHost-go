// Package dnssvc 是 app.DNSService 的真实实现（issue #71）。
//
// DNS Profile 与 hosts Profile 共用同一份存储模型（storage.Profile），
// 只是模式不同：DNS Profile 落在数据目录的 profiles/dns/ 下，
// mode=dns。dnsreload 只扫这一层，所以落盘位置不是实现细节，而是
// 规则能被运行时看到的前提。
//
// 规则文本的解析与渲染在 internal/dnsprofile：界面与存储层用的是同一
// 套语义，用户在编辑器里看到的写法就是运行时编译的写法。
package dnssvc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/dnsprofile"
	"github.com/igevin/mHost-go/internal/storage"
)

// Service 实现 app.DNSService 与 app.DNSAdmin。
type Service struct {
	root   string
	volume storage.Volume
	now    func() time.Time
	newID  func() string

	mu     sync.Mutex
	issues []app.StorageIssue
}

// Option 定制 Service（测试固定时钟与 ID）。
type Option func(*Service)

// WithClock 固定时钟。
func WithClock(now func() time.Time) Option {
	return func(s *Service) { s.now = now }
}

// WithIDGenerator 固定 ID 生成器。
func WithIDGenerator(fn func() string) Option {
	return func(s *Service) { s.newID = fn }
}

// New 创建服务。root 是数据目录（profiles/dns 在其下）。
func New(root string, volume storage.Volume, opts ...Option) *Service {
	service := &Service{
		root:   root,
		volume: volume,
		now:    func() time.Time { return time.Now().UTC() },
		newID:  newUUID,
	}
	for _, opt := range opts {
		opt(service)
	}
	return service
}

// profilesDir 是 DNS Profile 的存储目录：数据目录下的 profiles/dns。
func (s *Service) profilesDir() string {
	return filepath.Join(s.root, storage.DirProfiles, string(storage.ModeDNS))
}

// StorageIssues 返回扫描过程中积累的 informational issue（损坏文件被
// 跳过等），供 UI 展示。
func (s *Service) StorageIssues() []app.StorageIssue {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]app.StorageIssue(nil), s.issues...)
}

// recordIssue 记录一条 issue（按 Code+Path 去重）。
func (s *Service) recordIssue(issue app.StorageIssue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.issues {
		if existing.Code == issue.Code && existing.Path == issue.Path {
			return
		}
	}
	s.issues = append(s.issues, issue)
}

// ListDNSProfiles 返回全部 DNS Profile（按名称排序）。
func (s *Service) ListDNSProfiles(ctx context.Context) ([]app.DNSProfile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	profiles, err := s.loadAllProfiles()
	if err != nil {
		return nil, err
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].Name < profiles[j].Name })
	out := make([]app.DNSProfile, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, s.toAppProfile(profile))
	}
	return out, nil
}

// LoadDNSProfile 返回 Profile 的规则文本与修订号。
func (s *Service) LoadDNSProfile(ctx context.Context, profileID string) (app.DNSProfileDetail, error) {
	if err := ctx.Err(); err != nil {
		return app.DNSProfileDetail{}, err
	}
	profile, err := s.loadProfile(profileID)
	if err != nil {
		return app.DNSProfileDetail{}, err
	}
	return app.DNSProfileDetail{
		DNSProfile: s.toAppProfile(profile),
		Content:    profileContent(profile),
	}, nil
}

// SaveDNSProfile 保存编辑后的规则文本。
//
// 文本里有解析错误时拒绝保存：存储内必须永远是合法规则，否则运行时
// 会静默丢掉写错的那些行。
func (s *Service) SaveDNSProfile(ctx context.Context, profileID string, content string, baseRevision uint64) (app.DNSProfileDetail, error) {
	if err := ctx.Err(); err != nil {
		return app.DNSProfileDetail{}, err
	}
	profile, err := s.loadProfile(profileID)
	if err != nil {
		return app.DNSProfileDetail{}, err
	}
	if profileRevision(profile) != baseRevision {
		return app.DNSProfileDetail{}, app.ErrStaleOperation
	}
	parsed := dnsprofile.Parse(content)
	if len(parsed.Errors) > 0 {
		return app.DNSProfileDetail{}, parseErrorsError(parsed.Errors)
	}
	profile.Rules = rulesToStorageWithExisting(parsed.Rules, profile.Rules)
	profile.UpdatedAt = s.now()
	if err := s.writeProfile(profile); err != nil {
		return app.DNSProfileDetail{}, err
	}
	return app.DNSProfileDetail{
		DNSProfile: s.toAppProfile(profile),
		Content:    profileContent(profile),
	}, nil
}

// --- profile 存储 ---

func (s *Service) loadAllProfiles() ([]storage.Profile, error) {
	names, err := s.volume.ReadDir(s.profilesDir())
	if err != nil {
		return nil, err
	}
	var profiles []storage.Profile
	for _, name := range names {
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		profile, err := s.readProfileFile(filepath.Join(s.profilesDir(), name))
		if err != nil {
			// 单个损坏文件不拖垮列表，但记录 issue 让用户可见。
			s.recordIssue(app.StorageIssue{
				Code: "dns_profile_unreadable", Severity: app.SeverityError, Path: name,
				Message: fmt.Sprintf("DNS profile file %s is unreadable or invalid and was skipped", name),
				Detail:  err.Error(), Recoverable: true,
			})
			continue
		}
		if profile.Mode != storage.ModeDNS {
			continue
		}
		profiles = append(profiles, profile)
	}
	return profiles, nil
}

func (s *Service) loadProfile(profileID string) (storage.Profile, error) {
	if !validUUID(profileID) {
		return storage.Profile{}, notFoundError(profileID)
	}
	profile, err := s.readProfileFile(filepath.Join(s.profilesDir(), profileID+".json"))
	if err != nil {
		return storage.Profile{}, notFoundError(profileID)
	}
	if profile.Mode != storage.ModeDNS {
		return storage.Profile{}, notFoundError(profileID)
	}
	return profile, nil
}

func (s *Service) readProfileFile(path string) (storage.Profile, error) {
	data, err := s.volume.ReadFile(path)
	if err != nil {
		return storage.Profile{}, err
	}
	var profile storage.Profile
	if err := json.Unmarshal(data, &profile); err != nil {
		return storage.Profile{}, err
	}
	return profile, nil
}

func (s *Service) writeProfile(profile storage.Profile) error {
	data, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		return err
	}
	return s.volume.WriteAtomic(filepath.Join(s.profilesDir(), profile.ID+".json"), data, storage.FilePerm)
}

func (s *Service) toAppProfile(profile storage.Profile) app.DNSProfile {
	return app.DNSProfile{
		ID:        profile.ID,
		Name:      profile.Name,
		Enabled:   profile.Enabled,
		Protected: profile.Protected,
		RuleCount: countEnabledRules(profile),
		Revision:  profileRevision(profile),
	}
}

// profileRevision 用 UpdatedAt 纳秒时间戳作为乐观锁修订号（与 hosts
// 一致）。
func profileRevision(profile storage.Profile) uint64 {
	return uint64(profile.UpdatedAt.UnixNano())
}

func countEnabledRules(profile storage.Profile) int {
	count := 0
	for _, rule := range profile.Rules {
		if rule.Enabled && rule.IP != nil && len(rule.Domains) > 0 {
			count++
		}
	}
	return count
}

// profileContent 把存储规则渲染为 DNS 规则文本。
func profileContent(profile storage.Profile) string {
	rules := make([]dnsprofile.Rule, 0, len(profile.Rules))
	for _, rule := range profile.Rules {
		if rule.IP == nil {
			comment := "#"
			if rule.Comment != nil && *rule.Comment != "" {
				text := *rule.Comment
				if !strings.HasPrefix(text, "#") {
					text = "# " + text
				}
				comment = text
			}
			rules = append(rules, dnsprofile.Rule{Enabled: false, Comment: &comment, CommentOnly: true})
			continue
		}
		if !rule.Enabled {
			text := "# " + rule.IP.String()
			if len(rule.Domains) > 0 {
				text += " " + strings.Join(rule.Domains, " ")
			}
			if rule.Comment != nil && *rule.Comment != "" {
				text += " # " + *rule.Comment
			}
			rules = append(rules, dnsprofile.Rule{Enabled: false, Comment: &text, CommentOnly: true})
			continue
		}
		rules = append(rules, dnsprofile.Rule{
			IP:      *rule.IP,
			Domains: append([]string(nil), rule.Domains...),
			Enabled: true,
			Comment: rule.Comment,
		})
	}
	return dnsprofile.Format(rules)
}

// rulesToStorageWithExisting 把解析出的文本规则转为存储模型。
//
// 规则身份按 (IP, domains) 匹配旧规则并沿用其 ID 与 Source：规则被改
// 写时不该换身份（订阅/广告拦截溯源不能被静默改写）。注释规则没有
// 稳定身份，始终新建。
func rulesToStorageWithExisting(parsed []dnsprofile.Rule, existing []storage.HostRule) []storage.HostRule {
	type key struct {
		ip      string
		domains string
	}
	pool := map[key][]int{}
	for i, rule := range existing {
		if rule.IP == nil {
			continue
		}
		k := key{ip: rule.IP.String(), domains: strings.Join(rule.Domains, ",")}
		pool[k] = append(pool[k], i)
	}

	rules := make([]storage.HostRule, 0, len(parsed))
	for _, rule := range parsed {
		if rule.CommentOnly {
			comment := ""
			if rule.Comment != nil {
				comment = *rule.Comment
			}
			rules = append(rules, storage.HostRule{
				ID:      newUUID(),
				Domains: []string{},
				Enabled: false,
				Comment: &comment,
				Source:  storage.RuleSource{Type: "Manual"},
			})
			continue
		}
		id, source := newUUID(), storage.RuleSource{Type: "Manual"}
		k := key{ip: rule.IP.String(), domains: strings.Join(rule.Domains, ",")}
		if queue := pool[k]; len(queue) > 0 {
			old := existing[queue[0]]
			pool[k] = queue[1:]
			id, source = old.ID, old.Source
		}
		address := rule.IP
		rules = append(rules, storage.HostRule{
			ID:      id,
			IP:      &address,
			Domains: append([]string(nil), rule.Domains...),
			Enabled: rule.Enabled,
			Comment: rule.Comment,
			Source:  source,
		})
	}
	return rules
}

// parseErrorsError 把解析错误汇总成一个可展示的校验错误。
func parseErrorsError(errs []dnsprofile.Error) error {
	lines := make([]string, 0, len(errs))
	for _, err := range errs {
		lines = append(lines, err.Error())
	}
	return &app.UIError{
		Kind:    app.ErrorValidation,
		Message: fmt.Sprintf("Content has %d parse error(s); fix them before saving", len(errs)),
		Detail:  strings.Join(lines, "\n"),
	}
}

func notFoundError(profileID string) error {
	return &app.UIError{
		Kind:    app.ErrorNotFound,
		Message: fmt.Sprintf("No DNS profile with ID %q", profileID),
	}
}

// validUUID 做格式校验（8-4-4-4-12 十六进制）。
func validUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, c := range value {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}

// newUUID 生成随机 UUID v4。
func newUUID() string {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic(err)
	}
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	var buf [36]byte
	hex.Encode(buf[0:8], id[0:4])
	buf[8] = '-'
	hex.Encode(buf[9:13], id[4:6])
	buf[13] = '-'
	hex.Encode(buf[14:18], id[6:8])
	buf[18] = '-'
	hex.Encode(buf[19:23], id[8:10])
	buf[23] = '-'
	hex.Encode(buf[24:36], id[10:16])
	return string(buf[:])
}

// addressOf 取规则的 IP（存储模型里 IP 是指针）。
func addressOf(rule storage.HostRule) (netip.Addr, bool) {
	if rule.IP == nil {
		return netip.Addr{}, false
	}
	return *rule.IP, true
}
