// Package adblock 是 DNS 模式下的广告屏蔽：状态与来源的持久化、远程
// blocklist 的抓取与解析。
//
// 这一层不碰查询路径（拦截引擎在 internal/adblock 的 matcher 里，由
// Phase 5 的下一个 issue 接线进 internal/dnsserver）。它只负责三件事：
//
//  1. 状态落盘：adblock.json（开关、来源、白名单、刷新设置）；
//  2. 来源缓存：adblock-cache/{source_id}.txt，每个来源最近一次抓到的内容；
//  3. 抓取与解析：HTTP GET + 两种 blocklist 格式的解析。
//
// # 与源项目的兼容性
//
// adblock.json 的格式与源项目（Rust 版 mHost）逐字段一致，同一个文件两个
// 应用都能读。源项目的模型在 src-tauri/crates/mhost-core/src/models.rs，
// 持久化在 src-tauri/crates/mhost-storage/src/adblock.rs。两条规矩必须守住，
// 踩了就会让另一个应用读不进来：
//
//   - 可空字段**总是写出来**（没值写 null）。源项目 issue #202 的教训：
//     跳过不写会让前端拿到 undefined，而前端类型写的是 `string | null`，
//     `undefined !== null` 的判断让错误横幅永久误报；
//   - 列表字段没值时写 `[]` 而不是 `null`：Rust 侧 `null` 反序列化到 Vec
//     是错误。
//
// 反过来，读的时候要宽容：缺字段、多了不认识的字段都能读（不认识的字段
// 原样保留，写回去时不丢 —— 两个应用共用一个文件，轮流保存不该让对方的
// 数据消失）。
//
// # 依赖方向
//
// 这个包只依赖标准库与 internal/hostsfile。它**不**依赖 internal/app：
// app 层要引用 adblock（界面接线），反向依赖会成环。
package adblock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Response 是命中屏蔽规则时的应答类型。
//
//	zero_address：回一个 0.0.0.0 的 A 记录（客户端通常重试后超时）
//	nxdomain：直接回 NXDOMAIN（更干脆，但有些客户端会把它显示成错误）
type Response string

const (
	ResponseZeroAddress Response = "zero_address"
	ResponseNXDomain    Response = "nxdomain"
)

// Format 是上游 blocklist 的文件格式。
//
//	hosts：经典 hosts 语法（`0.0.0.0 example.com`）
//	domains：一行一个裸域名（anti-AD 的 domains 版、oisd、Peter Lowe 等）
//	auto：不问用户，抓取时在两者之间探测（#147）
//
// **auto 与「不做运行时嗅探」并不矛盾。** 源项目 issue #213 修的是「嗅探
// 之后 0 条规则却不报错」的静默失败；这里的探测不会产生那种结果 —— 两个
// 解析器互斥（裸域名行喂 hosts 解析器、hosts 行喂 domains 解析器都会变成
// 错误行），选错永远是「0 条规则 + 一堆错误行」，而 0 条规则在刷新层是硬
// 失败（见 refresher）。探测只是在两个都不会静默通过的解释里挑一个更合理
// 的；状态里仍然记着格式，来源也可以继续显式声明 hosts / domains。
type Format string

const (
	FormatHosts   Format = "hosts"
	FormatDomains Format = "domains"
	// FormatAuto 只存在于本应用内部：**不落盘**。
	//
	// 状态文件要和源项目互通，而对方的 format 枚举只有 hosts / domains ——
	// 写进一个它不认识的枚举值会让它把整份文件当成损坏，连来源与白名单一起
	// 丢（#147 review）。所以 auto 存盘时写成空串，读回来（以及读到缺失 /
	// 空白的 format）都当成 auto。
	FormatAuto Format = "auto"
)

// MarshalJSON 把 auto 写成空串：落盘的值域只有 hosts / domains 与空串。
func (f Format) MarshalJSON() ([]byte, error) {
	if f == FormatAuto {
		return []byte(`""`), nil
	}
	return json.Marshal(string(f))
}

// Severity 是问题的严重度。
type Severity string

// 提醒与失败的区分（#147 review）。
//
// 解析警告（阈值、混合列表少读）不是失败：规则已经生效。但它一直写进
// `last_error`，界面只能把它渲染成「Last refresh failed: …」—— 用户会以为
// 刷新失败而反复重试。`last_error` 是与源项目共用的字段，不能改语义，所以
// 用一个稳定的前缀区分，界面按前缀选择说法。
const WarningPrefix = "Note: "

// WarningMessage 把一条提醒包成 last_error 的内容。
func WarningMessage(text string) string {
	if strings.HasPrefix(text, WarningPrefix) {
		return text
	}
	return WarningPrefix + text
}

// IsWarning 报告一条 last_error 是不是提醒（而不是失败）。
func IsWarning(text string) bool {
	return strings.HasPrefix(text, WarningPrefix)
}

const (
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

// Issue 是这一层要告诉界面的事：配置损坏、来源 id 非法、白名单条目非法
// 等。界面必须能看见它们 —— 这一层的失败如果静默，用户会以为广告被挡了。
type Issue struct {
	Code     string
	Severity Severity
	Message  string
	Detail   string
}

// Source 是一个远程屏蔽来源。
//
// 缓存内容在 adblock-cache/{source_id}.txt，与这里的记录成对出现：记录
// 说的是「这个来源上次抓得怎么样」，缓存是「上次抓到的规则」。
type Source struct {
	ID      string `json:"source_id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`
	// Response 是命中这个来源的规则时怎么应答。
	Response Response `json:"response"`
	// Format 是上游 blocklist 的格式，决定用哪个解析器。
	Format Format `json:"format"`
	// LastFetchedAt 是最近一次**成功**抓取的时间；从没成功过为 nil。
	LastFetchedAt *time.Time `json:"last_fetched_at"`
	// LastError 是最近一次抓取失败的原因；抓取成功时清空（解析警告也
	// 写在这里：规则是生效的，这条只是提醒）。
	LastError *string `json:"last_error"`
	// RuleCount 是最近一次成功抓取解析出的规则数。
	RuleCount int `json:"rule_count"`
	// ETag 是最近一次成功抓取拿到的 HTTP ETag。源项目用它做条件请求
	// （304）；本项目暂时不做条件请求，但字段必须原样读写，否则两边
	// 轮流保存会把对方的 ETag 抹掉。
	ETag *string `json:"etag"`
	// RulesLimitOverride 是这个来源单独放宽的规则数上限；nil 表示用全局
	// 默认值。
	RulesLimitOverride *int `json:"rules_limit_override"`
	// LastRefreshDurationMS 是最近一次抓取（成功或失败）花的毫秒数。
	LastRefreshDurationMS *int64 `json:"last_refresh_duration_ms"`
	// LastRefreshFailedAt 是最近一次抓取失败的时间；成功时清空。
	LastRefreshFailedAt *time.Time `json:"last_refresh_failed_at"`

	// extra 保存我们不认识的字段，写回时原样带出去。
	extra map[string]json.RawMessage
}

// State 是广告屏蔽的持久化状态（adblock.json 的全部内容）。
type State struct {
	Enabled bool `json:"enabled"`
	// Sources 是来源列表；没值时写成 []（不能是 null，见包注释）。
	Sources []Source `json:"sources"`
	// Whitelist 是白名单域名；没值时写成 []。
	Whitelist []string `json:"whitelist"`
	// AutoRefreshEnabled 是后台自动刷新开关。
	AutoRefreshEnabled bool `json:"auto_refresh_enabled"`
	// RefreshIntervalHours 是自动刷新的间隔小时数；0 表示不自动刷新
	// （不管 AutoRefreshEnabled 是什么）。
	RefreshIntervalHours int `json:"refresh_interval_hours"`

	// extra 保存我们不认识的字段，写回时原样带出去。
	extra map[string]json.RawMessage
}

// Default 是首次运行时的状态，与源项目的 AdBlockState::default() 一致：
// 广告屏蔽默认关闭（opt-in），自动刷新默认开、间隔 24 小时。
func Default() State {
	return State{
		Enabled:              false,
		Sources:              []Source{},
		Whitelist:            []string{},
		AutoRefreshEnabled:   true,
		RefreshIntervalHours: 24,
	}
}

// stateKnownKeys / sourceKnownKeys 是我们认识的字段名，用来把「不认识的
// 字段」挑出来原样保留。
var stateKnownKeys = map[string]bool{
	"enabled": true, "sources": true, "whitelist": true,
	"auto_refresh_enabled": true, "refresh_interval_hours": true,
}

var sourceKnownKeys = map[string]bool{
	"source_id": true, "name": true, "url": true, "enabled": true,
	"response": true, "format": true, "last_fetched_at": true,
	"last_error": true, "rule_count": true, "etag": true,
	"rules_limit_override": true, "last_refresh_duration_ms": true,
	"last_refresh_failed_at": true,
}

// UnmarshalJSON 读入状态，并把不认识的字段原样留下。
//
// 非对象（`null`、数组、字符串、数字）直接报错：源项目的 serde 对这些输入
// 是解析错误，整份文件按损坏处理。Go 这边如果放过去，会静默得到一个零值
// 状态 —— 它既不是 `Default()`，也不是用户写的东西。
func (s *State) UnmarshalJSON(data []byte) error {
	if err := requireJSONObject(data); err != nil {
		return err
	}
	type alias State
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*s = State(decoded)
	extra, err := unknownFields(data, stateKnownKeys)
	if err != nil {
		return err
	}
	s.extra = extra
	return nil
}

// MarshalJSON 写出状态：已知字段按结构体顺序，空列表写成 []，不认识的
// 字段追加在后面。
func (s State) MarshalJSON() ([]byte, error) {
	type alias State
	normalized := s
	if normalized.Sources == nil {
		normalized.Sources = []Source{}
	}
	if normalized.Whitelist == nil {
		normalized.Whitelist = []string{}
	}
	known, err := json.Marshal(alias(normalized))
	if err != nil {
		return nil, err
	}
	return appendExtraFields(known, s.extra)
}

// UnmarshalJSON 读入来源，并把不认识的字段原样留下。
//
// 非对象同样报错：`{"sources": [null]}` 在源项目里是解析错误（整份文件按
// 损坏处理），这里不能解成一个零值来源。
func (s *Source) UnmarshalJSON(data []byte) error {
	if err := requireJSONObject(data); err != nil {
		return err
	}
	type alias Source
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*s = Source(decoded)
	extra, err := unknownFields(data, sourceKnownKeys)
	if err != nil {
		return err
	}
	s.extra = extra
	return nil
}

// MarshalJSON 写出来源：可空字段总是写出来（没值写 null），时间统一成 UTC。
//
// 时间必须写 UTC：源项目用的是 chrono 的 DateTime<Utc>，写出来永远是
// `...Z`。Go 的 time.Time 会带着本地时区偏移写出去（`+08:00`），两个应用
// 轮流保存同一个文件时格式会来回变，人读着乱、diff 也乱。
func (s Source) MarshalJSON() ([]byte, error) {
	type alias Source
	normalized := s
	normalized.LastFetchedAt = utcOrNil(s.LastFetchedAt)
	normalized.LastRefreshFailedAt = utcOrNil(s.LastRefreshFailedAt)
	known, err := json.Marshal(alias(normalized))
	if err != nil {
		return nil, err
	}
	return appendExtraFields(known, s.extra)
}

// utcOrNil 把时间转成 UTC；nil 原样返回。
func utcOrNil(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	utc := value.UTC()
	return &utc
}

// requireJSONObject 要求输入是一个 JSON 对象。
func requireJSONObject(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("expected a JSON object, got %s", truncateForMessage(trimmed))
	}
	return nil
}

// unknownFields 把 data 里不属于 known 的字段挑出来。
func unknownFields(data []byte, known map[string]bool) (map[string]json.RawMessage, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	var extra map[string]json.RawMessage
	for key, value := range raw {
		if known[key] {
			continue
		}
		if extra == nil {
			extra = make(map[string]json.RawMessage, len(raw))
		}
		extra[key] = value
	}
	return extra, nil
}

// appendExtraFields 把不认识的字段追加到一个 JSON 对象后面。
//
// 已知字段的顺序由结构体决定（json.Marshal 的输出），这里只做尾部追加，
// 键按字典序排好，输出稳定、文件能 diff。已知字段优先：extra 里万一出现
// 同名键（不可能，但便宜地防一手）不会顶掉已知字段。
func appendExtraFields(known []byte, extra map[string]json.RawMessage) ([]byte, error) {
	if len(extra) == 0 {
		return known, nil
	}
	keys := make([]string, 0, len(extra))
	for key := range extra {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	trimmed := bytes.TrimRight(known, " \t\r\n")
	if len(trimmed) == 0 || trimmed[len(trimmed)-1] != '}' {
		return nil, fmt.Errorf("adblock: expected a JSON object, got %s", known)
	}
	head := trimmed[:len(trimmed)-1]
	// 空对象不需要前置逗号。
	separator := ","
	if len(bytes.TrimSpace(head)) <= 1 {
		separator = ""
	}

	var buffer bytes.Buffer
	buffer.Write(head)
	buffer.WriteString(separator)
	for index, key := range keys {
		if index > 0 {
			buffer.WriteString(",")
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		buffer.Write(encodedKey)
		buffer.WriteString(":")
		buffer.Write(extra[key])
	}
	buffer.WriteString("}")
	return buffer.Bytes(), nil
}

// FindSource 按 id 找来源。没有找到时返回 nil。
func (s *State) FindSource(id string) *Source {
	for index := range s.Sources {
		if s.Sources[index].ID == id {
			return &s.Sources[index]
		}
	}
	return nil
}

// MaxDomainLength 是域名的最大长度（RFC 1035 §2.3.4）。
const MaxDomainLength = 253

// maxLabelLength 是单个标签的最大长度（RFC 1035 §2.3.4）。
const maxLabelLength = 63

// NormalizeDomain 校验并规范化一个域名（白名单条目、domains 格式的规则
// 都走这里）。
//
// 规范化：去掉首尾空白、转小写、**去掉结尾的一个点**。
//
// 为什么去尾点而不是拒绝：DNS 里的域名带尾点是合法的 FQDN 写法，用户照着
// `dig` 的输出抄一个 `example.com.` 进来很自然。引擎是字面匹配，带尾点的
// 条目永远匹配不上 —— 与其让用户困惑「我明明加进白名单了」，不如收下并
// 规范化。源项目在这里是直接拒绝（它的 issue #196），本项目选择更宽容的
// 行为；两边对同一个文件的读写不受影响（规范化后写回去的是裸域名）。
//
// 校验按 RFC 1123：只允许字母/数字/连字符/点；标签不能以连字符开头或结尾、
// 不能为空、长度不超过 63；整体长度不超过 253；不能带通配符、路径或空白。
func NormalizeDomain(raw string) (string, error) {
	domain := strings.ToLower(strings.TrimSpace(raw))
	domain = strings.TrimSuffix(domain, ".")
	if err := checkDomain(domain); err != nil {
		return "", fmt.Errorf("domain %q %w", raw, err)
	}
	return domain, nil
}

// checkDomain 校验一个**已经规范化**（小写、无空白、无尾点）的域名。
//
// 单趟扫描、不分配内存：引擎装规则时要对几十万条域名各查一遍，这里的开销
// 直接决定重建规则集要多久。
//
// 错误信息里说的是「这个域名怎么了」，调用方自己决定要不要带上原始输入。
func checkDomain(domain string) error {
	if domain == "" {
		return errDomainEmpty
	}
	if len(domain) > MaxDomainLength {
		return fmt.Errorf("length %d exceeds the limit %d", len(domain), MaxDomainLength)
	}

	labelLength := 0
	labelStartsWithDash := false
	previousWasDash := false
	hasNonNumeric := false
	for index := 0; index < len(domain); index++ {
		character := domain[index]
		switch {
		case character == '*':
			return errDomainWildcard
		case character == '/' || character == '\\' || character == ':':
			// ':' 只会出现在 URL（scheme）或 host:port 里，都不是域名。
			return errDomainPath
		case character == ' ' || character == '\t' || character == '\r' || character == '\n':
			return errDomainWhitespace
		case character == '.':
			if labelLength == 0 {
				return errDomainEmptyLabel
			}
			if previousWasDash {
				return errDomainLabelDash
			}
			labelLength = 0
			labelStartsWithDash = false
			previousWasDash = false
		case character == '-':
			if labelLength == 0 {
				labelStartsWithDash = true
			}
			previousWasDash = true
			labelLength++
			hasNonNumeric = true
		case character >= '0' && character <= '9':
			previousWasDash = false
			labelLength++
		case character >= 'a' && character <= 'z':
			previousWasDash = false
			labelLength++
			hasNonNumeric = true
		default:
			return errDomainInvalid
		}
		if labelLength > maxLabelLength {
			return fmt.Errorf("has a label longer than %d characters", maxLabelLength)
		}
		if labelStartsWithDash && labelLength > 1 {
			// 标签开头是 '-'：只在这一位上判，避免与「标签以 '-' 结尾」混淆。
			return errDomainLabelDash
		}
	}
	if labelLength == 0 {
		return errDomainEmptyLabel
	}
	if previousWasDash {
		return errDomainLabelDash
	}
	if !hasNonNumeric {
		// 纯数字加点的外形是 IP 地址，不是域名（与 hostsfile.IsValidDomain
		// 的口径一致）。
		return errDomainInvalid
	}
	return nil
}

// 校验失败的固定原因。错误信息是给人看的，测试也按它们断言。
var (
	errDomainEmpty      = errors.New("is empty")
	errDomainWildcard   = errors.New("contains a wildcard; subdomains are matched automatically")
	errDomainPath       = errors.New("looks like a URL or path")
	errDomainWhitespace = errors.New("contains whitespace")
	errDomainEmptyLabel = errors.New("has an empty label")
	errDomainLabelDash  = errors.New("has a label starting or ending with '-'")
	errDomainInvalid    = errors.New("is not a valid domain name")
)

// NormalizeWhitelist 校验整份白名单。
//
// 非法条目是**非致命**的：其余条目照常生效，非法条目作为 warning 级问题
// 报出来（不能静默丢弃 —— 用户会以为白名单生效了）。
//
// 返回的列表去重并保持原有顺序。
func NormalizeWhitelist(entries []string) ([]string, []Issue) {
	normalized := make([]string, 0, len(entries))
	var issues []Issue
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		domain, err := NormalizeDomain(entry)
		if err != nil {
			issues = append(issues, Issue{
				Code:     "invalid_whitelist_entry",
				Severity: SeverityWarning,
				Message:  fmt.Sprintf("whitelist entry %q was ignored: %v", entry, err),
			})
			continue
		}
		if seen[domain] {
			continue
		}
		seen[domain] = true
		normalized = append(normalized, domain)
	}
	return normalized, issues
}
