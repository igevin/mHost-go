package dnsserver

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/igevin/mHost-go/internal/dnsrule"
)

// corpus 是与 Phase 4 差分验收（#71）共用的规则语料。
type corpus struct {
	Version string       `json:"version"`
	Cases   []corpusCase `json:"cases"`
}

type corpusCase struct {
	Name   string       `json:"name"`
	Rules  []corpusRule `json:"rules"`
	Query  corpusQuery  `json:"query"`
	Expect corpusExpect `json:"expect"`
}

type corpusRule struct {
	Pattern string  `json:"pattern"`
	IP      *string `json:"ip"`
}

type corpusQuery struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type corpusExpect struct {
	Kind string `json:"kind"`
	IP   string `json:"ip"`
}

// loadCorpus 读取共享的规则语料。
func loadCorpus(t *testing.T) corpus {
	t.Helper()
	data, err := os.ReadFile("../../fixtures/dns/rules-corpus.json")
	if err != nil {
		t.Fatalf("read corpus: %v", err)
	}
	var loaded corpus
	if err := json.Unmarshal(data, &loaded); err != nil {
		t.Fatalf("decode corpus: %v", err)
	}
	if len(loaded.Cases) == 0 {
		t.Fatal("corpus is empty")
	}
	return loaded
}

func corpusRules(t *testing.T, items []corpusRule) *dnsrule.RuleSet {
	t.Helper()
	rules := make([]dnsrule.Rule, 0, len(items))
	for _, item := range items {
		pattern, err := dnsrule.ParsePattern(item.Pattern)
		if err != nil {
			t.Fatalf("ParsePattern(%q): %v", item.Pattern, err)
		}
		rule := dnsrule.Rule{ID: item.Pattern, Pattern: pattern}
		if item.IP != nil {
			address, err := netip.ParseAddr(*item.IP)
			if err != nil {
				t.Fatalf("parse address %q: %v", *item.IP, err)
			}
			rule.IP = address
		}
		rules = append(rules, rule)
	}
	return dnsrule.NewRuleSet("corpus", rules)
}

// canonicalName 给域名补上尾点：DNS 报文里的域名必须是完全限定名。
func canonicalName(name string) string {
	if strings.HasSuffix(name, ".") {
		return name
	}
	return name + "."
}

func corpusQueryType(t *testing.T, name string) dnsmessage.Type {
	t.Helper()
	switch name {
	case "A":
		return dnsmessage.TypeA
	case "AAAA":
		return dnsmessage.TypeAAAA
	case "MX":
		return dnsmessage.TypeMX
	default:
		t.Fatalf("unknown query type %q", name)
		return 0
	}
}

func TestCorpusBehaviour(t *testing.T) {
	loaded := loadCorpus(t)
	for _, testCase := range loaded.Cases {
		t.Run(testCase.Name, func(t *testing.T) {
			upstream := &fakeUpstream{response: answerPacket(t, "upstream.test.", "203.0.113.9", 30)}
			engine := NewEngine(EngineOptions{
				Rules:    corpusRules(t, testCase.Rules),
				Upstream: upstream,
			})

			query := queryPacket(t, 1, canonicalName(testCase.Query.Name), corpusQueryType(t, testCase.Query.Type), false)
			response, err := engine.Resolve(context.Background(), query)
			if err != nil {
				t.Fatalf("Resolve(): %v", err)
			}

			switch testCase.Expect.Kind {
			case "answer":
				var message dnsmessage.Message
				if err := message.Unpack(response); err != nil {
					t.Fatalf("unpack response: %v", err)
				}
				if len(message.Answers) != 1 {
					t.Fatalf("answers = %+v, want one", message.Answers)
				}
				address := ""
				switch body := message.Answers[0].Body.(type) {
				case *dnsmessage.AResource:
					address = netip.AddrFrom4(body.A).String()
				case *dnsmessage.AAAAResource:
					address = netip.AddrFrom16(body.AAAA).String()
				default:
					t.Fatalf("unexpected answer body %+v", body)
				}
				if address != testCase.Expect.IP {
					t.Fatalf("answer = %s, want %s", address, testCase.Expect.IP)
				}
				if upstream.callCount() != 0 {
					t.Fatalf("upstream was queried %d times, want 0", upstream.callCount())
				}
			case "upstream":
				if upstream.callCount() != 1 {
					t.Fatalf("upstream was queried %d times, want 1", upstream.callCount())
				}
			default:
				t.Fatalf("unknown expectation kind %q", testCase.Expect.Kind)
			}
		})
	}
}
