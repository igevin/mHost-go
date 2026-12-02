package dnsreload

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/igevin/mHost-go/internal/dnsrule"
)

// fakeSetter 记录收到的规则集。
type fakeSetter struct {
	mu    sync.Mutex
	rules []*dnsrule.RuleSet
}

func (f *fakeSetter) SetRules(rules *dnsrule.RuleSet) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = append(f.rules, rules)
}

func (f *fakeSetter) last() *dnsrule.RuleSet {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.rules) == 0 {
		return nil
	}
	return f.rules[len(f.rules)-1]
}

func TestControllerReloadReplacesRules(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)
	engine := &fakeSetter{}
	controller := NewController(NewSource(dir), engine)

	if err := controller.Reload(); err != nil {
		t.Fatalf("Reload(): %v", err)
	}
	rules := engine.last()
	if rules == nil || rules.Len() != 1 {
		t.Fatalf("engine rules = %+v, want one rule", rules)
	}

	writeProfile(t, dir, "profile.json", strings.Replace(dnsProfileJSON, "192.0.2.10", "192.0.2.11", 1))
	if err := controller.Reload(); err != nil {
		t.Fatalf("Reload(): %v", err)
	}
	updated := engine.last()
	if updated.Version == rules.Version {
		t.Fatalf("version did not change: %q", updated.Version)
	}
}

func TestControllerReloadKeepsOldRulesOnBrokenFile(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)
	engine := &fakeSetter{}
	controller := NewController(NewSource(dir), engine)

	if err := controller.Reload(); err != nil {
		t.Fatalf("Reload(): %v", err)
	}
	first := engine.last()

	writeProfile(t, dir, "broken-dns.json", brokenDNSProfileJSON)
	err := controller.Reload()
	if err == nil {
		t.Fatal("expected an error for the broken profile")
	}
	if engine.last() != first {
		t.Fatal("expected the old rules to be kept when a profile file is broken")
	}
}

func TestControllerWatchReloadsOnChange(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)
	engine := &fakeSetter{}
	controller := NewController(NewSource(dir), engine)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = controller.Watch(ctx, 10*time.Millisecond, nil) }()

	time.Sleep(50 * time.Millisecond)
	writeProfile(t, dir, "profile.json", strings.Replace(dnsProfileJSON, "192.0.2.10", "192.0.2.11", 1))

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if engine.last() != nil && strings.Contains(engine.last().Version, "fs-") {
			rules := engine.last()
			if rule, ok := rules.Lookup("example.com", "any"); ok && rule.IP.String() == "192.0.2.11" {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected the watcher to reload the changed rules")
}

func TestControllerWatchReportsReloadErrors(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)
	engine := &fakeSetter{}
	controller := NewController(NewSource(dir), engine)

	failures := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		_ = controller.Watch(ctx, 10*time.Millisecond, func(err error) {
			select {
			case failures <- err:
			default:
			}
		})
	}()

	time.Sleep(50 * time.Millisecond)
	writeProfile(t, dir, "broken-dns.json", brokenDNSProfileJSON)

	select {
	case err := <-failures:
		if err == nil {
			t.Fatal("expected a reload error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("expected the watcher to report the reload error")
	}
}

func TestSourceLoadReportsBadDomainWithoutLosingRules(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", strings.Replace(dnsProfileJSON, `"example.com"`, `"not a domain"`, 1))

	ruleSet, err := NewSource(dir).Load()
	if err == nil {
		t.Fatal("expected an error for the invalid domain")
	}
	if ruleSet == nil {
		t.Fatal("expected a rule set to be returned")
	}
	if ruleSet.Len() != 0 {
		t.Fatalf("rules = %d, want 0", ruleSet.Len())
	}
}

func TestControllerReloadUpdatesRulesAndReportsBadDomain(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", strings.Replace(dnsProfileJSON, `"example.com"`, `"not a domain"`, 1))
	engine := &fakeSetter{}
	controller := NewController(NewSource(dir), engine)

	err := controller.Reload()
	if err == nil {
		t.Fatal("expected the bad domain to be reported")
	}
	if engine.last() == nil {
		t.Fatal("expected the rules to be updated even though one domain is invalid")
	}
}

func TestControllerReloadTreatsAMissingDirectoryAsEmpty(t *testing.T) {
	// 目录还不存在（用户还没建过 DNS Profile）是正常的空状态，不是坏
	// 文件：报成错误会让每次启动都挂一条假 issue，监视器也会一死，
	// 外部改动规则文件再也不会被重载。
	engine := &fakeSetter{}
	controller := NewController(NewSource(filepath.Join(t.TempDir(), "missing")), engine)
	if err := controller.Reload(); err != nil {
		t.Fatalf("Reload(): %v", err)
	}
	if engine.last() == nil || engine.last().Len() != 0 {
		t.Fatalf("engine rules = %+v, want none", engine.last())
	}
}

func TestControllerReloadFailsWhenAProfileFileIsBroken(t *testing.T) {
	// 目录里的文件坏了才是致命问题：那个 Profile 的规则会静默消失，
	// 旧规则必须留着。
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	controller := NewController(NewSource(dir), &fakeSetter{})
	if err := controller.Reload(); err == nil {
		t.Fatal("expected an error for a broken profile file")
	}
}

func TestControllerReloadIgnoresUnrelatedFiles(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write notes: %v", err)
	}
	engine := &fakeSetter{}
	if err := NewController(NewSource(dir), engine).Reload(); err != nil {
		t.Fatalf("Reload(): %v", err)
	}
	if engine.last() == nil || engine.last().Len() != 1 {
		t.Fatalf("engine rules = %+v, want one rule", engine.last())
	}
}
