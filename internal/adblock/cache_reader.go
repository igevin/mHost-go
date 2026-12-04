package adblock

import (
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
func parseCanonicalCache(content string) ParseResult {
	var domains []string
	errorCount := 0
	for len(content) > 0 {
		line := content
		if index := strings.IndexByte(content, '\n'); index >= 0 {
			line, content = content[:index], content[index+1:]
		} else {
			content = ""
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
		if _, err := netip.ParseAddr(address); err != nil {
			errorCount++
			continue
		}
		// 后面至少要有一个域名。
		domainStart := position
		if _, _, ok := nextField(line, domainStart); !ok {
			errorCount++
			continue
		}
		// 先整行校验：任何一个域名非法，整行算一个错误、不产出域名
		// （与 hosts 解析器一致）。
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
