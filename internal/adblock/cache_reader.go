package adblock

import (
	"bytes"
	"net/netip"
	"strings"
)

// 缓存文件的专用读取器。
//
// # 为什么不用 hosts 解析器读缓存
//
// 缓存（adblock-cache/{id}.txt）是我们自己写出去的规范化文本
// （`0.0.0.0 <域名>` 每行一条，见 RenderCache），而 hosts 解析器是为「用户
// 写的、什么都可能出现的 hosts 文件」设计的：每行都要建一个 Rule 结构
// （IP、域名字段、注释指针）、切一次字段。实测 50 万行：
//
//	hosts 解析器：503ms / 286MB 瞬时分配
//	本读取器：    243ms /  53MB 瞬时分配
//
// 引擎每次重建规则集都要读一遍全部缓存（开关、来源变化、每次刷新），所以
// 这条路径的峰值内存值得省。
//
// 抓取到的**原始内容**仍然走 hosts 解析器（ParseHostsBlocklist）：那是
// 别人的文件，什么都可能出现，正确性优先于速度。
//
// # 语义
//
// 与 ParseHostsBlocklist 逐条一致，并由 cache_reader_test.go 的差分测试
// 钉住：空行与注释行不算错；行内注释去掉；第一个字段必须是 IP；一行里任何
// 一个域名非法就整行算错（一个错误、不产出域名）。
//
// 有两处**有意**的收紧，都是「更严格、且会让问题显形」的方向：
//
//   - 只把 ASCII 空白当分隔符。hosts 解析器用 strings.Fields（认 Unicode
//     空白），缓存里出现非 ASCII 空白时本读取器会把那个字段当域名校验、
//     判为解析错误 —— 手工改过的缓存会被报出来，而不是被悄悄接受；
//   - 域名按 RFC 1123 校验长度（标签 ≤ 63、整体 ≤ 253），hosts 解析器不管
//     长度。超长的域名在 DNS 协议里不可能出现。
//
// parseCanonicalCacheBytes 直接从原始缓存字节中解析并把纯域名紧密写入紧凑字符串
// arena，彻底避免 string(data) 整文件拷贝与 "0.0.0.0 " 前缀内存钉留（#189）。
func parseCanonicalCacheBytes(data []byte) ParseResult {
	if len(data) == 0 {
		return ParseResult{}
	}
	lineCount := bytes.Count(data, []byte{'\n'}) + 1
	// 估算纯域名总字节数：每行减去 "0.0.0.0 "（8 字节）与换行（1 字节）。
	estBytes := len(data) - lineCount*9
	if estBytes < 64 {
		estBytes = len(data)
	}
	var arena strings.Builder
	arena.Grow(estBytes)
	offsets := make([]int, 0, lineCount+1)
	offsets = append(offsets, 0)

	errorCount := 0
	for len(data) > 0 {
		line := data
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			line, data = data[:idx], data[idx+1:]
		} else {
			data = nil
		}
		// 快速路径：RenderCache 写出的绝大多数行都是标准 "0.0.0.0 <lowercase-domain>"。
		// checkDomainBytes 本身只接受 [a-z0-9-.]，自动拒绝大写、空白与注释符 '#'。
		if len(line) > 8 &&
			line[0] == '0' && line[1] == '.' && line[2] == '0' && line[3] == '.' &&
			line[4] == '0' && line[5] == '.' && line[6] == '0' && line[7] == ' ' {
			rest := line[8:]
			if checkDomainBytes(rest) {
				arena.Write(rest)
				offsets = append(offsets, arena.Len())
				continue
			}
		}

		// 慢路径：处理含注释、额外空白、大写、非 0.0.0.0 IP 或多域名的手工修改缓存。
		sline := trimASCIISpace(string(line))
		if sline == "" || sline[0] == '#' {
			continue
		}
		if sharp := strings.IndexByte(sline, '#'); sharp >= 0 {
			sline = trimASCIISpace(sline[:sharp])
			if sline == "" {
				continue
			}
		}
		address, position, ok := nextField(sline, 0)
		if !ok {
			continue
		}
		if address != "0.0.0.0" {
			if _, err := netip.ParseAddr(address); err != nil {
				errorCount++
				continue
			}
		}
		domainStart := position
		firstField, afterFirst, ok := nextField(sline, domainStart)
		if !ok {
			errorCount++
			continue
		}
		if _, _, hasMore := nextField(sline, afterFirst); !hasMore {
			lower := strings.ToLower(firstField)
			if checkDomain(lower) != nil {
				errorCount++
				continue
			}
			arena.WriteString(lower)
			offsets = append(offsets, arena.Len())
			continue
		}
		valid := true
		for cursor := domainStart; ; {
			field, next, ok := nextField(sline, cursor)
			if !ok {
				break
			}
			cursor = next
			if checkDomain(strings.ToLower(field)) != nil {
				valid = false
				break
			}
		}
		if !valid {
			errorCount++
			continue
		}
		for cursor := domainStart; ; {
			field, next, ok := nextField(sline, cursor)
			if !ok {
				break
			}
			cursor = next
			arena.WriteString(strings.ToLower(field))
			offsets = append(offsets, arena.Len())
		}
	}

	count := len(offsets) - 1
	if count == 0 {
		return ParseResult{ErrorCount: errorCount}
	}
	packed := arena.String()
	domains := make([]string, count)
	for i := 0; i < count; i++ {
		domains[i] = packed[offsets[i]:offsets[i+1]]
	}
	return ParseResult{Domains: domains, ErrorCount: errorCount}
}

// checkDomainBytes 在零拷贝 []byte 上按与 checkDomain 完全一致的 RFC 1123 口径校验纯小写域名。
func checkDomainBytes(domain []byte) bool {
	if len(domain) == 0 || len(domain) > MaxDomainLength {
		return false
	}
	labelLen := 0
	hasNonNumeric := false
	var lastByte byte
	for i := 0; i < len(domain); i++ {
		c := domain[i]
		if c == '.' {
			if labelLen == 0 || labelLen > maxLabelLength || lastByte == '-' {
				return false
			}
			labelLen = 0
			lastByte = 0
			continue
		}
		if labelLen == 0 && c == '-' {
			return false
		}
		switch {
		case c >= 'a' && c <= 'z':
			hasNonNumeric = true
		case c == '-':
			hasNonNumeric = true
		case c >= '0' && c <= '9':
		default:
			return false
		}
		labelLen++
		lastByte = c
	}
	return hasNonNumeric && labelLen > 0 && labelLen <= maxLabelLength && lastByte != '-'
}

func parseCanonicalCache(content string) ParseResult {
	var domains []string
	if len(content) > 0 {
		domains = make([]string, 0, strings.Count(content, "\n")+1)
	}
	errorCount := 0
	for len(content) > 0 {
		line := content
		if index := strings.IndexByte(content, '\n'); index >= 0 {
			line, content = content[:index], content[index+1:]
		} else {
			content = ""
		}
		// 快速路径：RenderCache 写出的绝大多数行都是标准 "0.0.0.0 <lowercase-domain>"，
		// 无注释、无额外空白、单域名；跳过 netip.ParseAddr 与双趟扫描（#189）。
		if strings.HasPrefix(line, "0.0.0.0 ") {
			rest := line[len("0.0.0.0 "):]
			if len(rest) > 0 && isSimpleCanonicalToken(rest) {
				if checkDomain(rest) == nil {
					domains = append(domains, rest)
					continue
				}
			}
		}

		line = trimASCIISpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		if sharp := strings.IndexByte(line, '#'); sharp >= 0 {
			line = trimASCIISpace(line[:sharp])
			if line == "" {
				continue
			}
		}

		// 第一个字段必须是 IP。
		address, position, ok := nextField(line, 0)
		if !ok {
			// line 非空时取不到字段是不可能的；真发生了就当空行处理。
			continue
		}
		if address != "0.0.0.0" {
			if _, err := netip.ParseAddr(address); err != nil {
				errorCount++
				continue
			}
		}
		// 后面至少要有一个域名。
		domainStart := position
		firstField, afterFirst, ok := nextField(line, domainStart)
		if !ok {
			errorCount++
			continue
		}
		// 单域名行快速通道：不需要扫两遍字段。
		if _, _, hasMore := nextField(line, afterFirst); !hasMore {
			lower := strings.ToLower(firstField)
			if checkDomain(lower) != nil {
				errorCount++
				continue
			}
			domains = append(domains, lower)
			continue
		}
		// 多域名行：先整行校验，任何一个域名非法则整行算一个错误、不产出域名。
		valid := true
		for cursor := domainStart; ; {
			field, next, ok := nextField(line, cursor)
			if !ok {
				break
			}
			cursor = next
			if checkDomain(strings.ToLower(field)) != nil {
				valid = false
				break
			}
		}
		if !valid {
			errorCount++
			continue
		}
		// 校验过了，再把域名收进来。
		for cursor := domainStart; ; {
			field, next, ok := nextField(line, cursor)
			if !ok {
				break
			}
			cursor = next
			domains = append(domains, strings.ToLower(field))
		}
	}
	return ParseResult{Domains: domains, ErrorCount: errorCount}
}

// isSimpleCanonicalToken 判断 token 是否不含空白、注释符与大写字母，适合单趟快路径。
func isSimpleCanonicalToken(token string) bool {
	for i := 0; i < len(token); i++ {
		c := token[i]
		if c <= ' ' || c == '#' || (c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// nextField 从 position 开始取下一个以 ASCII 空白分隔的字段，返回字段与
// 下一个位置。没有字段时 ok 为 false。
func nextField(line string, position int) (string, int, bool) {
	for position < len(line) && isASCIISpace(line[position]) {
		position++
	}
	if position >= len(line) {
		return "", position, false
	}
	start := position
	for position < len(line) && !isASCIISpace(line[position]) {
		position++
	}
	return line[start:position], position, true
}

// isASCIISpace 判断是不是 ASCII 空白（空格、制表、回车、换行、垂直制表、
// 换页）。
func isASCIISpace(character byte) bool {
	switch character {
	case ' ', '\t', '\r', '\n', '\v', '\f':
		return true
	}
	return false
}

// trimASCIISpace 去掉首尾的 ASCII 空白。
func trimASCIISpace(line string) string {
	start := 0
	for start < len(line) && isASCIISpace(line[start]) {
		start++
	}
	end := len(line)
	for end > start && isASCIISpace(line[end-1]) {
		end--
	}
	return line[start:end]
}
