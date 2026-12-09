package dnsserver

import (
	"fmt"
	"net/netip"
	"sync/atomic"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/igevin/mHost-go/internal/adblock"
	"github.com/igevin/mHost-go/internal/dnsrule"
)

const (
	// typeSVCB 与 typeHTTPS 是 RFC 9460 的服务绑定记录类型。
	// 现代 macOS / Safari / Chrome 会与 A/AAAA 并发发起 HTTPS(65) 查询，
	// 其 ipv4hint/ipv6hint 与 TargetName 可能绕过仅针对 A/AAAA 的拦截，
	// 或持续将已屏蔽域名泄露给上游 DNS（#183）。
	typeSVCB  dnsmessage.Type = 64
	typeHTTPS dnsmessage.Type = 65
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
// 于规则）。即使本地规则只配置了 IPv4，该域名的 AAAA/HTTPS/SVCB 查询同样
// 不受广告屏蔽拦截，避免误杀手写域名。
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
// # 拦截类型：A / AAAA / HTTPS / SVCB
//
// 除了地址记录 A/AAAA 外，同时拦截 RFC 9460 的 HTTPS(65) 与 SVCB(64)，
// 堵住 ipv4hint/ipv6hint 绕过与上游查询泄露；MX/TXT 等其他记录照常透传上游。
// 命中 zero_address 时，非 A 查询（AAAA/HTTPS/SVCB）统一返回带短 TTL SOA 的
// NXDOMAIN，与 AAAA 口径一致。

// isAdBlockQueryType 报告该查询类型是否参与广告屏蔽拦截。
func isAdBlockQueryType(queryType dnsmessage.Type) bool {
	switch queryType {
	case dnsmessage.TypeA, dnsmessage.TypeAAAA, typeSVCB, typeHTTPS:
		return true
	default:
		return false
	}
}

// adBlockQueryTypeLabel 返回用于活动日志展示的标准 DNS 记录类型名。
// dnsmessage.Type(65).String() 返回 "Type65"，这里显式转成 "HTTPS" / "SVCB"。
func adBlockQueryTypeLabel(queryType dnsmessage.Type) string {
	switch queryType {
	case dnsmessage.TypeA:
		return "A"
	case dnsmessage.TypeAAAA:
		return "AAAA"
	case typeHTTPS:
		return "HTTPS"
	case typeSVCB:
		return "SVCB"
	default:
		return queryType.String()
	}
}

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
// 交给缓存与上游。localRuleChecked/hasLocalRule 复用 answerFromRules 的单趟
// 扫描结果，避免 A/AAAA 热路径重复遍历本地规则集。
//
// bypassCNAME 在查询命中本地 DNS 规则或广告白名单时为 true，用于告知后续的
// CNAME 伪装检测直接放行（#188）。
func (e *Engine) answerFromAdBlock(parsed parsedQuery, localRuleChecked, hasLocalRule bool) (answer []byte, ok bool, bypassCNAME bool, err error) {
	engine := e.adBlock.engine.Load()
	if engine == nil {
		return nil, false, true, nil
	}
	// 关着的时候立刻返回：省掉构造查询名与进引擎的开销。关闭是常态，这条
	// 路径要尽量短。
	if !engine.Enabled() {
		return nil, false, true, nil
	}
	// 只有 A / AAAA / HTTPS / SVCB 走广告屏蔽。
	if !isAdBlockQueryType(parsed.Question.Type) {
		return nil, false, true, nil
	}
	// 本地 DNS 规则优先于广告屏蔽（#155/#183）：只要任意地址族的本地规则
	// 覆盖了这个域名，其 AAAA / HTTPS / SVCB 查询同样不该被广告屏蔽错杀。
	if localRuleChecked {
		if hasLocalRule {
			return nil, false, true, nil
		}
	} else if rules := e.Rules(); rules != nil {
		if _, matched := rules.Lookup(parsed.Question.Name.String(), dnsrule.FamilyAny); matched {
			return nil, false, true, nil
		}
	}
	// 引擎自己会规范化（转小写、去尾点），这里把原始名字给它就行。
	decision := engine.CheckDecision(parsed.Question.Name.String())
	if decision.Reason == adblock.ReasonZeroAddress ||
		decision.Reason == adblock.ReasonNXDomain ||
		decision.Reason == adblock.ReasonWhitelist {
		engine.RecordActivity(adblock.ActivityEvent{
			Domain:      decision.Domain,
			QueryType:   adBlockQueryTypeLabel(parsed.Question.Type),
			Action:      decision.Action,
			Reason:      decision.Reason,
			MatchedRule: decision.MatchedRule,
		})
	}
	if decision.Reason == adblock.ReasonWhitelist {
		return nil, false, true, nil
	}
	if decision.Action == adblock.ActionNone {
		return nil, false, false, nil
	}
	answer, err = e.buildAdBlockAnswer(parsed, decision.Action)
	return answer, true, false, err
}

// answerFromAdBlockCNAME 检查上游或缓存应答中的 Answer CNAME 链是否指向被屏蔽域名（#188）。
//
// 仅在广告屏蔽开启、CNAME 伪装开关开启、未命中本地 DNS 规则且原始查询名未命中白名单时触发。
// 畸形/截断/循环指针报文安全回退（返回 ok=false，不拦截也不 panic）。
func (e *Engine) answerFromAdBlockCNAME(parsed parsedQuery, response []byte, bypassCNAME bool) ([]byte, bool, error) {
	if bypassCNAME {
		return nil, false, nil
	}
	engine := e.adBlock.engine.Load()
	if engine == nil || !engine.Enabled() || !engine.CNAMECloaking() {
		return nil, false, nil
	}
	if !isAdBlockQueryType(parsed.Question.Type) {
		return nil, false, nil
	}
	targets, err := extractAnswerCNAMEs(response)
	if err != nil || len(targets) == 0 {
		return nil, false, nil
	}
	decision, cnameTarget := engine.CheckCNAMEChain(targets)
	if decision.Action == adblock.ActionNone {
		return nil, false, nil
	}
	engine.RecordActivity(adblock.ActivityEvent{
		Domain:      adblock.CanonicalQueryDomain(parsed.Question.Name.String()),
		QueryType:   adBlockQueryTypeLabel(parsed.Question.Type),
		Action:      decision.Action,
		Reason:      decision.Reason,
		MatchedRule: decision.MatchedRule,
		CNAMETarget: cnameTarget,
	})
	answer, err := e.buildAdBlockAnswer(parsed, decision.Action)
	return answer, true, err
}

// buildAdBlockAnswer 按广告屏蔽裁决动作构造最终 DNS 应答报文。
func (e *Engine) buildAdBlockAnswer(parsed parsedQuery, action adblock.Action) ([]byte, error) {
	switch action {
	case adblock.ActionNXDomain:
		answer, err := nxdomainResponse(parsed)
		if err != nil {
			return nil, fmt.Errorf("build ad block NXDOMAIN answer: %w", err)
		}
		return answer, nil
	case adblock.ActionZeroAddress:
		// 0.0.0.0 是 IPv4：只有 A 查询能回它。AAAA / HTTPS / SVCB 命中
		// zero_address 规则时统一回带短 TTL SOA 的 NXDOMAIN，避免客户端通过
		// NOERROR 空答案或 HTTPS ipv4hint/ipv6hint 绕过拦截（#154/#183）。
		if parsed.Question.Type != dnsmessage.TypeA {
			answer, err := nxdomainResponse(parsed)
			if err != nil {
				return nil, fmt.Errorf("build ad block NXDOMAIN answer: %w", err)
			}
			return answer, nil
		}
		answer, err := synthesizeAddressAnswer(parsed, netip.AddrFrom4([4]byte{}), e.ruleTTL)
		if err != nil {
			return nil, fmt.Errorf("build ad block answer: %w", err)
		}
		return answer, nil
	default:
		return nil, nil
	}
}
