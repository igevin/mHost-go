package adblock

import (
	"sync"
	"sync/atomic"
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
	// CNAMETarget 非空表示本次拦截是由上游应答中的 CNAME 伪装目标触发（#188）。
	CNAMETarget string
}

type sequencedEvent struct {
	seq   uint64
	event ActivityEvent
}

type eventSlotRing struct {
	entries []sequencedEvent
	head    int
	count   int
}

func newEventSlotRing(capacity int) eventSlotRing {
	return eventSlotRing{
		entries: make([]sequencedEvent, capacity),
	}
}

func (r *eventSlotRing) push(item sequencedEvent) {
	if len(r.entries) == 0 {
		return
	}
	r.entries[r.head] = item
	r.head = (r.head + 1) % len(r.entries)
	if r.count < len(r.entries) {
		r.count++
	}
}

// atNewest 返回倒数第 offset 条（offset=0 为最新）。
func (r *eventSlotRing) atNewest(offset int) sequencedEvent {
	capacity := len(r.entries)
	idx := (r.head - 1 - offset + capacity) % capacity
	return r.entries[idx]
}

func (r *eventSlotRing) reset() {
	clear(r.entries)
	r.head = 0
	r.count = 0
}

// activityRing 是固定容量的并发安全内存环形缓冲区。
//
// 拦截记录与白名单放行记录分桶存储：白名单后缀（如 example.com）可能高频
// 命中，分桶后白名单最多占总容量的 1/5（默认 60/300），不会把真正的拦截
// 记录挤出缓冲区（PR #193 review）。
type activityRing struct {
	capacity int
	version  atomic.Uint64

	mu      sync.Mutex
	seq     uint64
	blocks  eventSlotRing
	allowed eventSlotRing
}

func newActivityRing(capacity int) *activityRing {
	if capacity <= 0 {
		capacity = DefaultActivityCapacity
	}
	allowedCap := capacity / 5
	if allowedCap < 1 {
		allowedCap = 1
	}
	return &activityRing{
		capacity: capacity,
		blocks:   newEventSlotRing(capacity),
		allowed:  newEventSlotRing(allowedCap),
	}
}

func (r *activityRing) record(event ActivityEvent) {
	if r == nil || r.capacity <= 0 {
		return
	}
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	}
	r.mu.Lock()
	r.seq++
	item := sequencedEvent{seq: r.seq, event: event}
	if event.Reason == ReasonWhitelist {
		r.allowed.push(item)
	} else {
		r.blocks.push(item)
	}
	r.mu.Unlock()
	r.version.Add(1)
}

func (r *activityRing) currentVersion() uint64 {
	if r == nil {
		return 0
	}
	return r.version.Load()
}

// snapshot 返回按写入倒序（最新在前）合并拷贝出的活动记录切片，长度不超过 capacity。
func (r *activityRing) snapshot() []ActivityEvent {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	total := r.blocks.count + r.allowed.count
	if total == 0 {
		return nil
	}
	if total > r.capacity {
		total = r.capacity
	}
	out := make([]ActivityEvent, 0, total)
	bi, ai := 0, 0
	for len(out) < total {
		hasBlock := bi < r.blocks.count
		hasAllowed := ai < r.allowed.count
		switch {
		case hasBlock && hasAllowed:
			b := r.blocks.atNewest(bi)
			a := r.allowed.atNewest(ai)
			if b.seq >= a.seq {
				out = append(out, b.event)
				bi++
			} else {
				out = append(out, a.event)
				ai++
			}
		case hasBlock:
			out = append(out, r.blocks.atNewest(bi).event)
			bi++
		case hasAllowed:
			out = append(out, r.allowed.atNewest(ai).event)
			ai++
		default:
			return out
		}
	}
	return out
}

func (r *activityRing) clear() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.blocks.reset()
	r.allowed.reset()
	r.mu.Unlock()
	r.version.Add(1)
}
