package dnsserver

import (
	"encoding/binary"
	"fmt"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// 这份文件自己按 wire format 解析查询报文，而不是用 dnsmessage 的
// Parser：dnsmessage 不认识 EDNS0 的 OPT 记录（unpack/pack 都报
// “not available yet”），而 EDNS0 透传是本阶段的明确要求。
//
// 自己解析的另一个好处：转发上游时可以直接把原始报文原样发出去，
// 上游的应答也能原样回给客户端，EDNS0、未知记录类型都不用操心。

const (
	// headerSize 是 DNS 报文头的长度。
	headerSize = 12
	// typeCNAME 是 CNAME 记录类型（RFC 1035）。
	typeCNAME = 5
	// typeOPT 是 EDNS0 的记录类型。
	typeOPT = 41
	// maxNamePointers 是名字里允许跟随的压缩指针上限，防止死循环。
	maxNamePointers = 16
)

// parseWireQuery 解析查询报文：取出事务 ID、问题与 EDNS0 信息。
func parseWireQuery(payload []byte) (parsedQuery, error) {
	if len(payload) < headerSize {
		return parsedQuery{}, fmt.Errorf("DNS query too short: %d bytes", len(payload))
	}
	flags := binary.BigEndian.Uint16(payload[2:4])
	if flags&0x8000 != 0 {
		return parsedQuery{}, fmt.Errorf("not a DNS query")
	}
	questions := int(binary.BigEndian.Uint16(payload[4:6]))
	answers := int(binary.BigEndian.Uint16(payload[6:8]))
	authorities := int(binary.BigEndian.Uint16(payload[8:10]))
	additionals := int(binary.BigEndian.Uint16(payload[10:12]))

	parsed := parsedQuery{
		Header: dnsmessage.Header{
			ID:               binary.BigEndian.Uint16(payload[0:2]),
			Response:         false,
			RecursionDesired: flags&0x0100 != 0,
		},
	}

	offset := headerSize
	var question dnsmessage.Question
	for index := 0; index < questions; index++ {
		name, next, err := readWireName(payload, offset)
		if err != nil {
			return parsedQuery{}, fmt.Errorf("parse DNS question name: %w", err)
		}
		if next+4 > len(payload) {
			return parsedQuery{}, fmt.Errorf("truncated DNS question")
		}
		queryType := dnsmessage.Type(binary.BigEndian.Uint16(payload[next : next+2]))
		queryClass := dnsmessage.Class(binary.BigEndian.Uint16(payload[next+2 : next+4]))
		offset = next + 4
		if index == 0 {
			question = dnsmessage.Question{
				Name:  dnsmessage.MustNewName(name),
				Type:  queryType,
				Class: queryClass,
			}
		}
	}
	if questions == 0 {
		return parsedQuery{}, fmt.Errorf("DNS query has no question")
	}
	parsed.Question = question

	// 答案段与权威段在查询里通常是空的，但客户端可能带上，记录跳过即可。
	for index := 0; index < answers+authorities; index++ {
		next, err := skipWireRecord(payload, offset)
		if err != nil {
			return parsedQuery{}, fmt.Errorf("skip DNS record: %w", err)
		}
		offset = next
	}

	for index := 0; index < additionals; index++ {
		recordType, recordClass, recordTTL, next, err := readWireRecordHeader(payload, offset)
		if err != nil {
			return parsedQuery{}, fmt.Errorf("parse DNS additional: %w", err)
		}
		offset = next
		if recordType != typeOPT || parsed.EDNS != nil {
			continue
		}
		parsed.EDNS = &ednsInfo{
			UDPSize: uint16(recordClass),
			DO:      recordTTL&0x8000 != 0,
		}
	}
	return parsed, nil
}

// readWireName 读出一个域名，返回域名文本与名字之后的偏移。
func readWireName(payload []byte, offset int) (string, int, error) {
	labels := make([]string, 0, 4)
	next := -1
	for pointers := 0; pointers < maxNamePointers; pointers++ {
		if offset >= len(payload) {
			return "", 0, fmt.Errorf("truncated name")
		}
		length := int(payload[offset])
		switch {
		case length == 0:
			offset++
			if next < 0 {
				next = offset
			}
			if len(labels) == 0 {
				return ".", next, nil
			}
			return strings.Join(labels, ".") + ".", next, nil
		case length&0xC0 == 0xC0:
			if offset+1 >= len(payload) {
				return "", 0, fmt.Errorf("truncated compression pointer")
			}
			if next < 0 {
				next = offset + 2
			}
			offset = int(binary.BigEndian.Uint16(payload[offset:offset+2]) & 0x3FFF)
		case length&0xC0 != 0:
			return "", 0, fmt.Errorf("invalid DNS label length byte 0x%02x", length)
		default:
			offset++
			if offset+length > len(payload) {
				return "", 0, fmt.Errorf("truncated label")
			}
			labels = append(labels, string(payload[offset:offset+length]))
			offset += length
		}
	}
	return "", 0, fmt.Errorf("too many compression pointers")
}

// readWireRecordHeader 读出一条记录的固定字段，返回类型、类、TTL 与
// 数据之后的偏移。
func readWireRecordHeader(payload []byte, offset int) (uint16, uint16, uint32, int, error) {
	_, next, err := readWireName(payload, offset)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if next+10 > len(payload) {
		return 0, 0, 0, 0, fmt.Errorf("truncated record header")
	}
	recordType := binary.BigEndian.Uint16(payload[next : next+2])
	recordClass := binary.BigEndian.Uint16(payload[next+2 : next+4])
	recordTTL := binary.BigEndian.Uint32(payload[next+4 : next+8])
	dataLength := int(binary.BigEndian.Uint16(payload[next+8 : next+10]))
	end := next + 10 + dataLength
	if end > len(payload) {
		return 0, 0, 0, 0, fmt.Errorf("truncated record data")
	}
	return recordType, recordClass, recordTTL, end, nil
}

// skipWireRecord 跳过一条记录，返回记录之后的偏移。
func skipWireRecord(payload []byte, offset int) (int, error) {
	_, _, _, next, err := readWireRecordHeader(payload, offset)
	if err != nil {
		return 0, err
	}
	return next, nil
}

// extractAnswerCNAMEs 从 DNS 应答报文的 Answer 段提取全部 CNAME 目标域名（#188）。
//
// 正确处理压缩指针与多跳链，保留 maxNamePointers 跳转上限防护；
// 报文截断、RDATA 越界或存在循环指针时返回 error，不 panic、不死循环。
func extractAnswerCNAMEs(payload []byte) ([]string, error) {
	if len(payload) < headerSize {
		return nil, fmt.Errorf("DNS response too short: %d bytes", len(payload))
	}
	questions := int(binary.BigEndian.Uint16(payload[4:6]))
	answers := int(binary.BigEndian.Uint16(payload[6:8]))
	if answers == 0 {
		return nil, nil
	}

	offset := headerSize
	for index := 0; index < questions; index++ {
		_, next, err := readWireName(payload, offset)
		if err != nil {
			return nil, fmt.Errorf("parse question name: %w", err)
		}
		if next+4 > len(payload) {
			return nil, fmt.Errorf("truncated question")
		}
		offset = next + 4
	}

	var targets []string
	for index := 0; index < answers; index++ {
		_, next, err := readWireName(payload, offset)
		if err != nil {
			return nil, fmt.Errorf("parse answer name: %w", err)
		}
		if next+10 > len(payload) {
			return nil, fmt.Errorf("truncated answer header")
		}
		recordType := binary.BigEndian.Uint16(payload[next : next+2])
		dataLength := int(binary.BigEndian.Uint16(payload[next+8 : next+10]))
		rdataStart := next + 10
		rdataEnd := rdataStart + dataLength
		if rdataEnd > len(payload) {
			return nil, fmt.Errorf("truncated answer data")
		}
		if recordType == typeCNAME {
			target, targetEnd, err := readWireName(payload, rdataStart)
			if err != nil {
				return nil, fmt.Errorf("parse CNAME target: %w", err)
			}
			if targetEnd > rdataEnd {
				return nil, fmt.Errorf("CNAME target exceeds RDLENGTH")
			}
			targets = append(targets, target)
		}
		offset = rdataEnd
	}
	return targets, nil
}

// rcodeSuccess 与 rcodeNameError 是应答码里我们需要区分的两种。
const (
	rcodeSuccess   = 0
	rcodeNameError = 3
)

// parseResponseQuestion 解析应答报文的事务 ID、QR 位与第一个问题。
func parseResponseQuestion(payload []byte) (id uint16, isResponse bool, question dnsmessage.Question, err error) {
	if len(payload) < headerSize {
		return 0, false, dnsmessage.Question{}, fmt.Errorf("DNS response too short: %d bytes", len(payload))
	}
	flags := binary.BigEndian.Uint16(payload[2:4])
	id = binary.BigEndian.Uint16(payload[0:2])
	questions := int(binary.BigEndian.Uint16(payload[4:6]))
	if questions == 0 {
		return 0, false, dnsmessage.Question{}, fmt.Errorf("DNS response has no question")
	}
	name, next, err := readWireName(payload, headerSize)
	if err != nil {
		return 0, false, dnsmessage.Question{}, fmt.Errorf("parse response question name: %w", err)
	}
	if next+4 > len(payload) {
		return 0, false, dnsmessage.Question{}, fmt.Errorf("truncated response question")
	}
	question = dnsmessage.Question{
		Name:  dnsmessage.MustNewName(name),
		Type:  dnsmessage.Type(binary.BigEndian.Uint16(payload[next : next+2])),
		Class: dnsmessage.Class(binary.BigEndian.Uint16(payload[next+2 : next+4])),
	}
	return id, flags&0x8000 != 0, question, nil
}

// parseResponseInfo 解析应答报文，返回应答码、截断位、答案条数与答案里的
// 最小 TTL。
func parseResponseInfo(payload []byte) (rcode uint16, truncated bool, answers int, minimumTTL uint32, ok bool) {
	if len(payload) < headerSize {
		return 0, false, 0, 0, false
	}
	flags := binary.BigEndian.Uint16(payload[2:4])
	rcode = flags & 0x000F
	truncated = flags&0x0200 != 0
	questions := int(binary.BigEndian.Uint16(payload[4:6]))
	answerCount := int(binary.BigEndian.Uint16(payload[6:8]))
	authorities := int(binary.BigEndian.Uint16(payload[8:10]))

	offset := headerSize
	for index := 0; index < questions; index++ {
		_, next, err := readWireName(payload, offset)
		if err != nil {
			return 0, false, 0, 0, false
		}
		if next+4 > len(payload) {
			return 0, false, 0, 0, false
		}
		offset = next + 4
	}
	minimumTTL = 0xFFFFFFFF
	for index := 0; index < answerCount; index++ {
		_, _, ttl, next, err := readWireRecordHeader(payload, offset)
		if err != nil {
			return 0, false, 0, 0, false
		}
		offset = next
		if ttl < minimumTTL {
			minimumTTL = ttl
		}
	}
	for index := 0; index < authorities; index++ {
		next, err := skipWireRecord(payload, offset)
		if err != nil {
			return 0, false, 0, 0, false
		}
		offset = next
	}
	return rcode, truncated, answerCount, minimumTTL, true
}

// rewriteTTLs 把应答里各条记录的 TTL 改成剩余时间（取原值与剩余时间里
// 小的那个）。
//
// 缓存里的应答是按上游给的 TTL 存的，回给客户端时 TTL 已经是旧值：客户端
// 会把它再多缓存一个完整周期，规则或记录的生效时间最长翻倍。
func rewriteTTLs(payload []byte, remaining time.Duration) ([]byte, error) {
	if len(payload) < headerSize {
		return nil, fmt.Errorf("DNS response too short: %d bytes", len(payload))
	}
	questions := int(binary.BigEndian.Uint16(payload[4:6]))
	answers := int(binary.BigEndian.Uint16(payload[6:8]))
	authorities := int(binary.BigEndian.Uint16(payload[8:10]))
	additionals := int(binary.BigEndian.Uint16(payload[10:12]))

	seconds := uint32(remaining / time.Second)
	if remaining > 0 && seconds == 0 {
		seconds = 1
	}

	offset := headerSize
	for index := 0; index < questions; index++ {
		_, next, err := readWireName(payload, offset)
		if err != nil {
			return nil, fmt.Errorf("parse question name: %w", err)
		}
		if next+4 > len(payload) {
			return nil, fmt.Errorf("truncated question")
		}
		offset = next + 4
	}

	rewritten := make([]byte, len(payload))
	copy(rewritten, payload)
	for index := 0; index < answers+authorities+additionals; index++ {
		_, next, err := readWireName(payload, offset)
		if err != nil {
			return nil, fmt.Errorf("parse record name: %w", err)
		}
		if next+10 > len(payload) {
			return nil, fmt.Errorf("truncated record header")
		}
		recordType := binary.BigEndian.Uint16(payload[next : next+2])
		if recordType != typeOPT {
			ttl := binary.BigEndian.Uint32(payload[next+4 : next+8])
			if seconds < ttl {
				binary.BigEndian.PutUint32(rewritten[next+4:next+8], seconds)
			}
		}
		dataLength := int(binary.BigEndian.Uint16(payload[next+8 : next+10]))
		end := next + 10 + dataLength
		if end > len(payload) {
			return nil, fmt.Errorf("truncated record data")
		}
		offset = end
	}
	return rewritten, nil
}

// appendOPT 给应答报文补上 OPT 记录：报文头的附加记录数加一，末尾追加
// 一条 EDNS0 记录。OPT 永远是附加段最后一条，所以直接追加即可。
func appendOPT(packet []byte, info *ednsInfo) ([]byte, error) {
	if len(packet) < headerSize {
		return nil, fmt.Errorf("DNS response too short: %d bytes", len(packet))
	}
	count := binary.BigEndian.Uint16(packet[10:12])
	binary.BigEndian.PutUint16(packet[10:12], count+1)

	size := info.UDPSize
	if size < 512 {
		size = 512
	}
	if size > 4096 {
		size = 4096
	}
	var ttl uint32
	if info.DO {
		ttl |= 0x8000
	}
	record := make([]byte, 0, 11)
	record = append(record, 0x00) // 根域名
	record = binary.BigEndian.AppendUint16(record, typeOPT)
	record = binary.BigEndian.AppendUint16(record, size)
	record = binary.BigEndian.AppendUint32(record, ttl)
	record = binary.BigEndian.AppendUint16(record, 0) // RDLENGTH

	extended := make([]byte, 0, len(packet)+len(record))
	extended = append(extended, packet...)
	extended = append(extended, record...)
	return extended, nil
}
