package dnsserver

import (
	"fmt"
	"net/netip"
	"sync/atomic"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/igevin/mHost-go/internal/adblock"
)

// 广告屏蔽接进查询路径。
//
// # 查询顺序
//
//	本地 DNS 规则 → 广告屏蔽 → 缓存 → 上游
//
// 本地规则排在**广告屏蔽之前**（#155）：本地规则是用户逐条手写的明确意图，
// 广告屏蔽是批量过滤，批量过滤盖住明确意图时用户无从察觉。一条本地规则
// 相当于「带地址的白名单」—— 与广告屏蔽自己的语义一致（白名单本来就优先
// 于规则）。代价是：用户给广告域名写了本地规则时，广告屏蔽对它失效，这是
// 显式的语义选择。
//
// 广告屏蔽排在**缓存之前**，这是与源项目的一处有意差别。源项目的顺序是
// 「先查缓存、再判广告」，所以一个在开启屏蔽之前被缓存的域名，在 TTL 内
// 仍然返回旧答案 —— 用户看到的是「我明明开了屏蔽，广告还在」。广告检查是
// 内存里的后缀匹配（实测百纳秒级），换来「开了就立刻生效」。
//
// 也正因为排在缓存之前，广告规则变化时**不需要清缓存**：被拦的域名根本
// 不会去查缓存；关掉之后走缓存/上游，拿到的是本来就该拿的答案。广告屏蔽
// 自己的应答也不进缓存（否则关掉之后还要等 TTL 才恢复）。
//
// # 只拦 A/AAAA
//
// 与源项目一致：其他类型（MX、TXT、HTTPS/SVCB 等）照常透传上游。广告域名
// 的 A/AAAA 被拦之后，浏览器已经拿不到地址了。

// adBlockHolder 持有当前的广告屏蔽引擎。
//
// 引擎本身是并发安全的（原子快照），这里只需要一个原子指针：换引擎与读
// 引擎都不加锁，查询路径上不多任何一次互斥。
type adBlockHolder struct {
	engine atomic.Pointer[adblock.Engine]
}

// SetAdBlock 换掉广告屏蔽引擎。传 nil 表示不接广告屏蔽。
func (e *Engine) SetAdBlock(engine *adblock.Engine) {
	e.adBlock.engine.Store(engine)
}

// AdBlock 返回当前的广告屏蔽引擎（可能为 nil）。
func (e *Engine) AdBlock() *adblock.Engine {
	return e.adBlock.engine.Load()
}

// answerFromAdBlock 按广告屏蔽规则作答。没命中（放行）时返回 ok=false，
// 交给本地规则、缓存与上游。
func (e *Engine) answerFromAdBlock(parsed parsedQuery) ([]byte, bool, error) {
	engine := e.adBlock.engine.Load()
	if engine == nil {
		return nil, false, nil
	}
	// 关着的时候立刻返回：省掉构造查询名与进引擎的开销。关闭是常态，这条
	// 路径要尽量短。
	if !engine.Enabled() {
		return nil, false, nil
	}
	// 只有 A/AAAA 走广告屏蔽。
	if _, supported := familyForType(parsed.Question.Type); !supported {
		return nil, false, nil
	}
	// 引擎自己会规范化（转小写、去尾点），这里把原始名字给它就行。
	switch engine.Check(parsed.Question.Name.String()) {
	case adblock.ActionNone:
		return nil, false, nil
	case adblock.ActionNXDomain:
		answer, err := nxdomainResponse(parsed)
		if err != nil {
			return nil, true, fmt.Errorf("build ad block NXDOMAIN answer: %w", err)
		}
		return answer, true, nil
	case adblock.ActionZeroAddress:
		// 0.0.0.0 是 IPv4：只有 A 查询能回它。AAAA 查询命中 IPv4 规则时回
		// NXDOMAIN，而不是「NoError + 空答案」—— 后者在 RFC 2308 语义里是
		// 「名字存在但没有这个类型的记录」，客户端会继续去别处解析，屏蔽
		// 意图被完全绕开（源项目 PR #154 review P1）。
		if parsed.Question.Type != dnsmessage.TypeA {
			answer, err := nxdomainResponse(parsed)
			if err != nil {
				return nil, true, fmt.Errorf("build ad block NXDOMAIN answer: %w", err)
			}
			return answer, true, nil
		}
		answer, err := synthesizeAddressAnswer(parsed, netip.AddrFrom4([4]byte{}), e.ruleTTL)
		if err != nil {
			return nil, true, fmt.Errorf("build ad block answer: %w", err)
		}
		return answer, true, nil
	default:
		return nil, false, nil
	}
}
