// Package dnscache 实现 DNS 应答缓存。
//
// 缓存按上游返回的 TTL 过期；否定应答（NXDOMAIN 之类）单独用更短的
// TTL，免得一个不存在的域名被缓存太久。规则集版本变化时整块缓存作废
// （见 Clear），避免旧规则下的应答继续被回出去。
package dnscache

import (
	"sync"
	"time"
)

// Key 是一次查询的缓存键：域名加上查询类型与类别，以及 EDNS0 的两个
// 影响应答内容的参数。
//
// DO 位与客户端 advertised 的 UDP 载荷大小必须进键：缓存里存的是完整
// 应答报文（含 OPT 记录），DNSSEC 数据与请求不匹配时不能互拿。
type Key struct {
	Name    string
	Type    uint16
	Class   uint16
	DO      bool
	UDPSize uint16
}

// Options 是缓存的可选项。
type Options struct {
	// Now 是取当前时间用的函数，测试可注入假时钟。
	Now func() time.Time
	// MaxEntries 是缓存的最大条目数，0 表示不限制。
	MaxEntries int
	// MaxTTL 是单条应答的最长缓存时间，0 表示不限制。
	MaxTTL time.Duration
	// NegativeTTL 是否定应答的缓存时间，0 表示不缓存否定应答。
	NegativeTTL time.Duration
}

type entry struct {
	response  []byte
	expiresAt time.Time
}

// Cache 是线程安全的 DNS 应答缓存。
type Cache struct {
	mu      sync.Mutex
	entries map[Key]entry
	now     func() time.Time
	options Options
}

// New 创建缓存。
func New(options Options) *Cache {
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &Cache{
		entries: make(map[Key]entry),
		now:     now,
		options: options,
	}
}

// Get 查找缓存的应答。过期条目会被顺手丢掉。
func (c *Cache) Get(key Key) ([]byte, bool) {
	payload, _, ok := c.GetWithTTL(key)
	return payload, ok
}

// GetWithTTL 查找缓存的应答，并给出它还能活多久。回包时要用这个剩余
// 时间把应答里的 TTL 改小，不然客户端会把结果再多缓存一个完整周期。
func (c *Cache) GetWithTTL(key Key) ([]byte, time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	found, ok := c.entries[key]
	if !ok {
		return nil, 0, false
	}
	remaining := found.expiresAt.Sub(c.now())
	if remaining <= 0 {
		delete(c.entries, key)
		return nil, 0, false
	}
	return cloneBytes(found.response), remaining, true
}

// Put 缓存一条应答。ttl 不为正时不缓存。
func (c *Cache) Put(key Key, response []byte, ttl time.Duration) {
	c.store(key, response, ttl, false)
}

// PutNegative 缓存一条否定应答。TTL 取传入值与 NegativeTTL 的较小者；
// NegativeTTL 为 0 时不缓存否定应答。
func (c *Cache) PutNegative(key Key, response []byte, ttl time.Duration) {
	c.store(key, response, ttl, true)
}

// Clear 清空缓存。规则集版本变化时调用。
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[Key]entry)
}

// Len 返回缓存里的条目数（含已过期但还没被清理的）。
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *Cache) store(key Key, response []byte, ttl time.Duration, negative bool) {
	if ttl <= 0 {
		return
	}
	if negative {
		if c.options.NegativeTTL <= 0 {
			return
		}
		if ttl > c.options.NegativeTTL {
			ttl = c.options.NegativeTTL
		}
	} else if c.options.MaxTTL > 0 && ttl > c.options.MaxTTL {
		ttl = c.options.MaxTTL
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictLocked()
	c.entries[key] = entry{
		response:  cloneBytes(response),
		expiresAt: c.now().Add(ttl),
	}
}

// evictLocked 在缓存满了时腾位置：先丢已过期的，再丢最早过期的。
func (c *Cache) evictLocked() {
	if c.options.MaxEntries <= 0 || len(c.entries) < c.options.MaxEntries {
		return
	}
	now := c.now()
	for key, found := range c.entries {
		if !found.expiresAt.After(now) {
			delete(c.entries, key)
		}
	}
	for len(c.entries) >= c.options.MaxEntries {
		oldestKey, oldestExpiry, found := Key{}, time.Time{}, false
		for key, item := range c.entries {
			if !found || item.expiresAt.Before(oldestExpiry) {
				oldestKey, oldestExpiry, found = key, item.expiresAt, true
			}
		}
		if !found {
			return
		}
		delete(c.entries, oldestKey)
	}
}

func cloneBytes(payload []byte) []byte {
	if payload == nil {
		return nil
	}
	copied := make([]byte, len(payload))
	copy(copied, payload)
	return copied
}
