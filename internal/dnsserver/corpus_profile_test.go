package dnsserver

import (
	"context"
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/igevin/mHost-go/internal/dnsprofile"
	"github.com/igevin/mHost-go/internal/dnsrule"
	"github.com/igevin/mHost-go/internal/storage"
)

// TestCorpusBehaviourThroughProfileText 是 Phase 4 差分验收（#71）的
// 可执行部分：把共享语料先写成 DNS Profile 的规则文本（用户在编辑器
// 里写的东西），再走一遍「文本 → 解析 → 存储模型 → 规则集 → 查询」
// 的完整链路，结果必须与语料一致。
//
// 这条链路正是界面与运行时之间唯一的缝：界面说合法的写法，运行时
// 必须认；运行时认的写法，界面也不能拦。差分语料把两边的语义钉在
// 同一份期望上。
func TestCorpusBehaviourThroughProfileText(t *testing.T) {
	loaded := loadCorpus(t)
	for _, testCase := range loaded.Cases {
		t.Run(testCase.Name, func(t *testing.T) {
			text := corpusProfileText(t, testCase.Rules)
			parsed := dnsprofile.Parse(text)
			if len(parsed.Errors) != 0 {
				t.Fatalf("the profile text must parse cleanly: %+v", parsed.Errors)
			}
			profile := storage.Profile{
				ID:      "11111111-1111-4111-8111-111111111111",
				Name:    "corpus",
				Enabled: true,
				Mode:    storage.ModeDNS,
				Rules:   corpusStorageRules(t, parsed.Rules),
			}
			rules, err := dnsrule.Compile("corpus", []storage.Profile{profile})
			if err != nil {
				t.Fatalf("Compile(): %v", err)
			}

			upstream := answerUpstream("203.0.113.9", 30)
			engine := NewEngine(EngineOptions{Rules: rules, Upstream: upstream})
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

// corpusProfileText 把语料里的规则写成 DNS Profile 的规则文本。
func corpusProfileText(t *testing.T, items []corpusRule) string {
	t.Helper()
	rules := make([]dnsprofile.Rule, 0, len(items))
	for _, item := range items {
		if item.IP == nil {
			// 没有 IP 的规则在文本模型里就是注释行：不参与编译，查询
			// 交给上游。
			comment := "# " + item.Pattern
			rules = append(rules, dnsprofile.Rule{Enabled: false, Comment: &comment, CommentOnly: true})
			continue
		}
		address, err := netip.ParseAddr(*item.IP)
		if err != nil {
			t.Fatalf("parse address %q: %v", *item.IP, err)
		}
		rules = append(rules, dnsprofile.Rule{IP: address, Domains: []string{item.Pattern}, Enabled: true})
	}
	return dnsprofile.Format(rules)
}

// corpusStorageRules 把解析出的文本规则转成存储模型。
func corpusStorageRules(t *testing.T, rules []dnsprofile.Rule) []storage.HostRule {
	t.Helper()
	out := make([]storage.HostRule, 0, len(rules))
	for i, rule := range rules {
		if rule.CommentOnly {
			out = append(out, storage.HostRule{
				ID:      "rule-" + string(rune('a'+i)),
				Domains: []string{},
				Enabled: false,
				Source:  storage.RuleSource{Type: "Manual"},
			})
			continue
		}
		address := rule.IP
		out = append(out, storage.HostRule{
			ID:      "rule-" + string(rune('a'+i)),
			IP:      &address,
			Domains: append([]string(nil), rule.Domains...),
			Enabled: true,
			Source:  storage.RuleSource{Type: "Manual"},
		})
	}
	return out
}
