package adblock

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Rust/Go 差分测试：同一份语料，Go 引擎对每个查询的动作与计数器必须与
// 源项目的 Rust 引擎（mHost ef1502e，mhost-dns crate 的 adblock.rs）一致。
//
// golden 由 tools/rust-adblock-harness/generate.sh 生成（见
// fixtures/adblock/rust-golden）。
//
// 语料只覆盖两边**必须一致**的范围：合法的小写域名、不带尾点。Go 引擎对
// 查询名多做了一步规范化（转小写、去尾点），源项目假定调用方已经规范化
// —— 这两处有意的差别由 engine_test.go 的单元测试锁定，不放进差分语料。

// corpus 是一份语料解析出来的规则与查询。
type corpus struct {
	zero      []string
	nxdomain  []string
	whitelist []string
	queries   []string
}

// parseCorpus 解析语料：每行 `zero|nx|wl|query <域名>`，`#` 开头是注释。
func parseCorpus(t *testing.T, content string) corpus {
	t.Helper()
	var parsed corpus
	for number, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kind, domain, found := strings.Cut(line, " ")
		if !found {
			t.Fatalf("corpus line %d is malformed: %q", number+1, line)
		}
		switch kind {
		case "zero":
			parsed.zero = append(parsed.zero, domain)
		case "nx":
			parsed.nxdomain = append(parsed.nxdomain, domain)
		case "wl":
			parsed.whitelist = append(parsed.whitelist, domain)
		case "query":
			parsed.queries = append(parsed.queries, domain)
		default:
			t.Fatalf("corpus line %d has an unknown directive %q", number+1, kind)
		}
	}
	return parsed
}

// goActions 用 Go 引擎跑一遍语料，返回每个查询的动作与最终计数器。
func goActions(parsed corpus) ([]string, Stats) {
	engine := NewEngine()
	engine.Apply(Rules{
		ZeroAddress: parsed.zero,
		NXDomain:    parsed.nxdomain,
		Whitelist:   parsed.whitelist,
	}, true)

	actions := make([]string, 0, len(parsed.queries))
	for _, query := range parsed.queries {
		actions = append(actions, engine.Check(query).String())
	}
	return actions, engine.Stats()
}

// parseGolden 解析 golden：每个查询一行动作，最后一行是 `stats a b c d`。
func parseGolden(t *testing.T, content string) ([]string, Stats) {
	t.Helper()
	var actions []string
	var stats Stats
	seenStats := false
	for number, line := range strings.Split(strings.TrimSpace(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "stats ") {
			if seenStats {
				t.Fatalf("golden line %d: a second stats line", number+1)
			}
			seenStats = true
			var zero, nxdomain, whitelist, misses uint64
			if _, err := fmt.Sscanf(line, "stats %d %d %d %d", &zero, &nxdomain, &whitelist, &misses); err != nil {
				t.Fatalf("golden line %d: %v", number+1, err)
			}
			stats = Stats{
				HitsZeroAddress: zero,
				HitsNXDomain:    nxdomain,
				HitsWhitelist:   whitelist,
				Misses:          misses,
			}
			continue
		}
		if seenStats {
			t.Fatalf("golden line %d: an action after the stats line", number+1)
		}
		actions = append(actions, line)
	}
	if !seenStats {
		t.Fatal("golden has no stats line")
	}
	return actions, stats
}

func TestEngineMatchesTheSourceProject(t *testing.T) {
	corpusDir := filepath.Join("..", "..", "fixtures", "adblock", "corpus")
	goldenDir := filepath.Join("..", "..", "fixtures", "adblock", "rust-golden")

	entries, err := os.ReadDir(corpusDir)
	if err != nil {
		t.Fatalf("read the corpus directory: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".txt") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".txt")
		t.Run(name, func(t *testing.T) {
			corpusContent, err := os.ReadFile(filepath.Join(corpusDir, entry.Name()))
			if err != nil {
				t.Fatalf("read the corpus: %v", err)
			}
			goldenContent, err := os.ReadFile(filepath.Join(goldenDir, entry.Name()))
			if err != nil {
				t.Fatalf("read the golden (regenerate with tools/rust-adblock-harness/generate.sh): %v", err)
			}

			parsed := parseCorpus(t, string(corpusContent))
			wantActions, wantStats := parseGolden(t, string(goldenContent))
			gotActions, gotStats := goActions(parsed)

			if len(gotActions) != len(wantActions) {
				t.Fatalf("actions = %d, want %d", len(gotActions), len(wantActions))
			}
			for index := range wantActions {
				if gotActions[index] != wantActions[index] {
					t.Fatalf("query %q: action = %s, want %s (the source project's answer)",
						parsed.queries[index], gotActions[index], wantActions[index])
				}
			}
			if gotStats != wantStats {
				t.Fatalf("stats = %+v, want %+v", gotStats, wantStats)
			}
		})
	}
}

// TestDifferentialCorpusIsNotEmpty 语料与 golden 必须成对存在，而且不能是
// 空壳：差分测试的价值全在语料量上。
func TestDifferentialCorpusIsNotEmpty(t *testing.T) {
	corpusDir := filepath.Join("..", "..", "fixtures", "adblock", "corpus")
	goldenDir := filepath.Join("..", "..", "fixtures", "adblock", "rust-golden")

	corpora, err := os.ReadDir(corpusDir)
	if err != nil {
		t.Fatalf("read the corpus directory: %v", err)
	}
	if len(corpora) == 0 {
		t.Fatal("there is no corpus at all")
	}
	totalQueries := 0
	for _, entry := range corpora {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".txt") {
			continue
		}
		content, err := os.ReadFile(filepath.Join(corpusDir, entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		parsed := parseCorpus(t, string(content))
		if len(parsed.queries) == 0 {
			t.Fatalf("%s has no queries", entry.Name())
		}
		if len(parsed.zero)+len(parsed.nxdomain)+len(parsed.whitelist) == 0 {
			t.Fatalf("%s has no rules", entry.Name())
		}
		totalQueries += len(parsed.queries)
		if _, err := os.Stat(filepath.Join(goldenDir, entry.Name())); err != nil {
			t.Fatalf("golden for %s is missing: %v", entry.Name(), err)
		}
	}
	if totalQueries < 500 {
		t.Fatalf("the corpus has only %d queries; the differential would be too weak", totalQueries)
	}
}
