package dnsserver

import (
	"fmt"
	"net/netip"
	"strings"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/igevin/mHost-go/internal/dnscache"
	"github.com/igevin/mHost-go/internal/dnsrule"
)

// parsedQuery 是一次查询里我们关心的部分。
type parsedQuery struct {
	Header   dnsmessage.Header
	Question dnsmessage.Question
	EDNS     *ednsInfo
}

// ednsInfo 是查询里的 EDNS0（OPT）信息。
type ednsInfo struct {
	// UDPSize 是客户端 advertised 的 UDP 载荷大小。
	UDPSize uint16
	// DO 是 DNSSEC OK 位。
	DO bool
}

// parseQuery 解析查询报文，取出头、问题与 EDNS0 信息。
func parseQuery(payload []byte) (parsedQuery, error) {
	return parseWireQuery(payload)
}

// familyForType 把查询类型映射成规则查找要的地址族。只有 A 与 AAAA
// 走规则，其它类型透传上游。
func familyForType(queryType dnsmessage.Type) (dnsrule.Family, bool) {
	switch queryType {
	case dnsmessage.TypeA:
		return dnsrule.FamilyIPv4, true
	case dnsmessage.TypeAAAA:
		return dnsrule.FamilyIPv6, true
	default:
		return dnsrule.FamilyAny, false
	}
}

// synthesizeRuleAnswer 按规则生成应答报文。
func synthesizeRuleAnswer(query parsedQuery, rule dnsrule.Rule, ttl uint32) ([]byte, error) {
	return synthesizeAddressAnswer(query, rule.IP, ttl)
}

// synthesizeAddressAnswer 按一个地址生成应答报文（规则应答与广告屏蔽的
// 0.0.0.0 应答共用）。
func synthesizeAddressAnswer(query parsedQuery, ip netip.Addr, ttl uint32) ([]byte, error) {
	message := dnsmessage.Message{
		Header: dnsmessage.Header{
			ID:                 query.Header.ID,
			Response:           true,
			Authoritative:      true,
			RecursionDesired:   query.Header.RecursionDesired,
			RecursionAvailable: true,
		},
		Questions: []dnsmessage.Question{query.Question},
	}
	address := ip.Unmap()
	switch {
	case address.Is4():
		message.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{
				Name:  query.Question.Name,
				Type:  dnsmessage.TypeA,
				Class: dnsmessage.ClassINET,
				TTL:   ttl,
			},
			Body: &dnsmessage.AResource{A: address.As4()},
		}}
	case address.Is6():
		message.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{
				Name:  query.Question.Name,
				Type:  dnsmessage.TypeAAAA,
				Class: dnsmessage.ClassINET,
				TTL:   ttl,
			},
			Body: &dnsmessage.AAAAResource{AAAA: address.As16()},
		}}
	default:
		return nil, fmt.Errorf("address %s has no usable family", ip)
	}
	packet, err := message.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack DNS response: %w", err)
	}
	if query.EDNS != nil {
		packet, err = appendOPT(packet, query.EDNS)
		if err != nil {
			return nil, fmt.Errorf("append EDNS0 record: %w", err)
		}
	}
	return packet, nil
}

// syntheticNegativeTTL 是合成否定应答里 SOA 的 TTL 与 MINIMUM（秒）。
//
// 刻意做成固定的短值，而不是跟着 ruleTTL 走：ruleTTL 是给正向规则应答的，
// 用户可以调大；否定应答的 TTL 决定「关掉屏蔽之后客户端还要多久才恢复」，
// 必须一直很短。
const syntheticNegativeTTL uint32 = 60

// 合成 SOA 里的名字用 RFC 2606 保留的 .invalid：它们永远不会解析到真实的
// 主机，客户端也不会拿它们去别处重试。
var (
	syntheticSOANameserver = dnsmessage.MustNewName("mhost.invalid.")
	syntheticSOAMailbox    = dnsmessage.MustNewName("hostmaster.mhost.invalid.")
)

// negativeSOA 生成否定应答 authority 段里那条 SOA。
//
// RFC 2308：客户端的负缓存时长 = min(SOA.TTL, SOA.MINIMUM)。两个都填同一个
// 短值，负缓存时间才是我们说了算的。
func negativeSOA(name dnsmessage.Name) dnsmessage.Resource {
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{
			Name:  name,
			Type:  dnsmessage.TypeSOA,
			Class: dnsmessage.ClassINET,
			TTL:   syntheticNegativeTTL,
		},
		Body: &dnsmessage.SOAResource{
			NS:      syntheticSOANameserver,
			MBox:    syntheticSOAMailbox,
			Serial:  1,
			Refresh: 3600,
			Retry:   600,
			Expire:  86400,
			MinTTL:  syntheticNegativeTTL,
		},
	}
}

// nxdomainResponse 生成 NXDOMAIN 应答。
//
// 广告屏蔽的 NXDOMAIN 来源、AAAA 查询命中 IPv4 规则都走这里。
//
// authority 段必须带 SOA：没有 SOA 时客户端按自己的默认值缓存 NXDOMAIN，
// 用户关掉屏蔽之后仍然解析不了，要等缓存过期或手动 flush（真机反馈 #156）。
func nxdomainResponse(query parsedQuery) ([]byte, error) {
	message := dnsmessage.Message{
		Header: dnsmessage.Header{
			ID:                 query.Header.ID,
			Response:           true,
			Authoritative:      true,
			RecursionDesired:   query.Header.RecursionDesired,
			RecursionAvailable: true,
			RCode:              dnsmessage.RCodeNameError,
		},
		Questions:   []dnsmessage.Question{query.Question},
		Authorities: []dnsmessage.Resource{negativeSOA(query.Question.Name)},
	}
	packet, err := message.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack DNS response: %w", err)
	}
	if query.EDNS != nil {
		packet, err = appendOPT(packet, query.EDNS)
		if err != nil {
			return nil, fmt.Errorf("append EDNS0 record: %w", err)
		}
	}
	return packet, nil
}

// servfailResponse 生成 SERVFAIL 应答。
//
// 不带 SOA：RFC 2308 的负缓存只覆盖 NXDOMAIN 与 NODATA，SERVFAIL 表达的是
// 「这次查询失败了」，客户端不会按 SOA 缓存它。
func servfailResponse(query parsedQuery) ([]byte, error) {
	message := dnsmessage.Message{
		Header: dnsmessage.Header{
			ID:                 query.Header.ID,
			Response:           true,
			RecursionDesired:   query.Header.RecursionDesired,
			RecursionAvailable: true,
			RCode:              dnsmessage.RCodeServerFailure,
		},
		Questions: []dnsmessage.Question{query.Question},
	}
	packet, err := message.Pack()
	if err != nil {
		return nil, fmt.Errorf("pack DNS response: %w", err)
	}
	if query.EDNS != nil {
		packet, err = appendOPT(packet, query.EDNS)
		if err != nil {
			return nil, fmt.Errorf("append EDNS0 record: %w", err)
		}
	}
	return packet, nil
}

// withID 把应答报文里的事务 ID 改成请求的 ID。缓存里的应答是别的查询
// 存下来的，回包前必须改回请求的 ID。
func withID(response []byte, id uint16) ([]byte, error) {
	if len(response) < 2 {
		return nil, fmt.Errorf("DNS response is too short: %d bytes", len(response))
	}
	copied := make([]byte, len(response))
	copy(copied, response)
	copied[0] = byte(id >> 8)
	copied[1] = byte(id)
	return copied, nil
}

// cacheKey 是查询在缓存里的键。
func cacheKey(query parsedQuery) dnscache.Key {
	key := dnscache.Key{
		Name:  strings.ToLower(query.Question.Name.String()),
		Type:  uint16(query.Question.Type),
		Class: uint16(query.Question.Class),
	}
	if query.EDNS != nil {
		key.DO = query.EDNS.DO
		key.UDPSize = query.EDNS.UDPSize
	}
	return key
}
