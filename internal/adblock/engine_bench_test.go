package adblock

import (
	"fmt"
	"strings"
	"testing"
)

// 引擎重建（Sync）的开销基准。只在 `go test -bench` 时跑，CI 不跑。
//
// 数字是实测值，用来支撑两个设计决定：
//
//   - 缓存用专用读取器而不是 hosts 解析器（50 万条规则：361MB → 119MB 瞬时
//     分配，698ms → 471ms）；
//   - 扁平集合而不是反转域 trie（见 engine.go 的说明）。
//
// 重新量：
//
//	go test ./internal/adblock/ -run XXX -bench BenchmarkSync -benchtime 1x -benchmem

// benchCache 造一份 n 条规则的规范化缓存文本。
func benchCache(n int) string {
	var builder strings.Builder
	for index := 0; index < n; index++ {
		fmt.Fprintf(&builder, "0.0.0.0 ad%d.tracker%d.example.com\n", index%97, index)
	}
	return builder.String()
}

// benchSync 造一个带 n 条规则的来源，反复重建引擎。
func benchSync(b *testing.B, n int) {
	store := NewStore(b.TempDir())
	id := "11111111-1111-4111-8111-111111111111"
	if err := store.WriteCache(id, []byte(benchCache(n))); err != nil {
		b.Fatalf("write cache: %v", err)
	}
	state := Default()
	state.Enabled = true
	state.Sources = append(state.Sources, Source{
		ID:       id,
		Name:     "big",
		Enabled:  true,
		Response: ResponseZeroAddress,
	})
	engine := NewEngine()
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		engine.Sync(store, state)
	}
}

func BenchmarkSync100k(b *testing.B) { benchSync(b, 100_000) }
func BenchmarkSync500k(b *testing.B) { benchSync(b, 500_000) }

// benchRuleDomains 造 n 条规则域名。
func benchRuleDomains(n int) []string {
	domains := make([]string, 0, n)
	for index := 0; index < n; index++ {
		domains = append(domains, fmt.Sprintf("ad%d.tracker%d.example.com", index%97, index))
	}
	return domains
}

// BenchmarkSetWhitelist500k 增量换白名单：50 万条屏蔽规则原样沿用，只换
// 白名单集合（#138）。对比 BenchmarkSync500k 的全量重建。
func BenchmarkSetWhitelist500k(b *testing.B) {
	engine := NewEngine()
	engine.Apply(Rules{ZeroAddress: benchRuleDomains(500_000)}, true)
	whitelist := []string{"ads1.example.com", "ads2.example.com"}
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		engine.SetWhitelist(whitelist)
	}
}

// BenchmarkSetEnabled500k 增量切开关：同样不碰规则集。
func BenchmarkSetEnabled500k(b *testing.B) {
	engine := NewEngine()
	engine.Apply(Rules{ZeroAddress: benchRuleDomains(500_000)}, true)
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		engine.SetEnabled(index%2 == 0)
	}
}
