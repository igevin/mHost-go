package adblock

import (
	"sync"
	"time"
)

// DefaultActivityCapacity 是内存环形拦截日志的默认容量（#186）。
// 纯内存、零磁盘写入、内存开销恒定。
const DefaultActivityCapacity = 300

// Reason 说明一次广告屏蔽裁决的具体原因。
type Reason uint8

const (
	// ReasonDisabled 表示广告屏蔽当前处于关闭状态。
	ReasonDisabled Reason = iota
	// ReasonWhitelist 表示域名命中白名单并被放行。
	ReasonWhitelist
	// ReasonNXDomain 表示域名命中 NXDOMAIN 拦截规则。
	ReasonNXDomain
	// ReasonZeroAddress 表示域名命中 0.0.0.0 拦截规则。
	ReasonZeroAddress
	// ReasonNoMatch 表示开关已开启且未命中任何拦截或白名单规则。
	ReasonNoMatch
)

// String 返回裁决原因的可读名字。
func (r Reason) String() string {
	switch r {
	case ReasonDisabled:
		return "disabled"
	case ReasonWhitelist:
		return "whitelist"
	case ReasonNXDomain:
		return "nxdomain"
	case ReasonZeroAddress:
		return "zero_address"
	case ReasonNoMatch:
		return "no_match"
	default:
		return "unknown"
	}
}

// Decision 是一次域名裁决的完整结果，用于查询路径记录与域名测试器解释（#186）。
type Decision struct {
	// Domain 是规范化后的查询域名（小写、无尾点）。
	Domain string
	// Action 是实际执行动作。
	Action Action
	// Reason 是裁决原因。
	Reason Reason
	// MatchedRule 是命中的具体规则域名（例如查 pixel.ads.example.com 时
	// 命中父级规则 ads.example.com）；未命中或关闭时为空。
	MatchedRule string
	// Enabled 是本次评估时引擎的开关状态。
	Enabled bool
}

// ActivityEvent 记录一次 DNS 查询路径上实际发生的广告屏蔽裁决（拦截或白名单放行）。
type ActivityEvent struct {
	Time        time.Time
	Domain      string
	QueryType   string
	Action      Action
	Reason      Reason
	MatchedRule string
}

// activityRing 是固定容量的并发安全内存环形缓冲区。
type activityRing struct {
	mu      sync.Mutex
	entries []ActivityEvent
	head    int // 下一个写入位置
	count   int // 当前有效条数（不超过 len(entries)）
}

func newActivityRing(capacity int) *activityRing {
	if capacity <= 0 {
		capacity = DefaultActivityCapacity
	}
	return &activityRing{
		entries: make([]ActivityEvent, capacity),
	}
}

func (r *activityRing) record(event ActivityEvent) {
	if r == nil || len(r.entries) == 0 {
		return
	}
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	}
	r.mu.Lock()
	r.entries[r.head] = event
	r.head = (r.head + 1) % len(r.entries)
	if r.count < len(r.entries) {
		r.count++
	}
	r.mu.Unlock()
}

// snapshot 返回按时间倒序（最新在前）拷贝出的活动记录切片。
func (r *activityRing) snapshot() []ActivityEvent {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count == 0 {
		return nil
	}
	out := make([]ActivityEvent, r.count)
	capacity := len(r.entries)
	for i := 0; i < r.count; i++ {
		idx := (r.head - 1 - i + capacity) % capacity
		out[i] = r.entries[idx]
	}
	return out
}

func (r *activityRing) clear() {
	if r == nil {
		return
	}
	r.mu.Lock()
	clear(r.entries)
	r.head = 0
	r.count = 0
	r.mu.Unlock()
}
