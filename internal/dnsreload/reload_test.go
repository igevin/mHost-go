package dnsreload

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const dnsProfileJSON = `{
  "id": "33333333-3333-4333-8333-333333333333",
  "name": "DNS lab",
  "enabled": true,
  "protected": false,
  "tags": ["dns"],
  "rules": [
    {
      "id": "43333333-3333-4333-8333-333333333333",
      "ip": "192.0.2.10",
      "domains": ["example.com"],
      "enabled": true,
      "source": {"type": "Manual"}
    }
  ],
  "mode": "dns",
  "created_at": "2024-06-03T10:00:00Z",
  "updated_at": "2024-06-04T10:00:00Z"
}`

// brokenDNSProfileJSON 是一个内容坏了的 DNS Profile（ID 不是 UUID）。
const brokenDNSProfileJSON = `{
  "id": "not-a-uuid",
  "name": "broken",
  "enabled": true,
  "protected": false,
  "tags": [],
  "rules": [],
  "mode": "dns",
  "created_at": "2024-06-03T10:00:00Z",
  "updated_at": "2024-06-04T10:00:00Z"
}`

func writeProfile(t *testing.T, dir string, name string, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write profile: %v", err)
	}
}

func TestSourceLoadCompilesRules(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)

	source := NewSource(dir)
	ruleSet, err := source.Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if ruleSet.Len() != 1 {
		t.Fatalf("rules = %d, want 1", ruleSet.Len())
	}
	rule, ok := ruleSet.Lookup("example.com", "any")
	if !ok {
		t.Fatal("expected the rule to match example.com")
	}
	if rule.IP.String() != "192.0.2.10" {
		t.Fatalf("rule ip = %s, want 192.0.2.10", rule.IP)
	}
	if ruleSet.Version == "" {
		t.Fatal("expected a non-empty version")
	}
}

func TestSourceLoadIgnoresNonDNSProfiles(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", `{
  "id": "44444444-4444-4444-8444-444444444444",
  "name": "hosts",
  "enabled": true,
  "protected": false,
  "tags": [],
  "rules": [],
  "mode": "hosts",
  "created_at": "2024-06-03T10:00:00Z",
  "updated_at": "2024-06-04T10:00:00Z"
}`)

	ruleSet, err := NewSource(dir).Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if ruleSet.Len() != 0 {
		t.Fatalf("rules = %d, want 0", ruleSet.Len())
	}
}

func TestSourceLoadReportsUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "good.json", dnsProfileJSON)
	writeProfile(t, dir, "broken.json", "{not json")

	// 目录里放的都是 DNS Profile，坏文件意味着那个 Profile 的规则会
	// 静默消失，所以必须报错让调用方保留旧规则。
	if _, err := NewSource(dir).Load(); err == nil {
		t.Fatal("expected an error for the unreadable file")
	}
}

func TestSourceLoadReportsBrokenDNSProfile(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "good.json", dnsProfileJSON)
	writeProfile(t, dir, "broken-dns.json", brokenDNSProfileJSON)

	if _, err := NewSource(dir).Load(); err == nil {
		t.Fatal("expected an error for the broken DNS profile")
	}
}

func TestSourceVersionChangesWithContent(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)
	source := NewSource(dir)

	first, err := source.Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	second, err := source.Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if first.Version != second.Version {
		t.Fatalf("version changed without a content change: %q vs %q", first.Version, second.Version)
	}

	writeProfile(t, dir, "profile.json", strings.Replace(dnsProfileJSON, "192.0.2.10", "192.0.2.11", 1))
	third, err := source.Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if third.Version == first.Version {
		t.Fatalf("version did not change after the content changed: %q", third.Version)
	}
}

func TestSourceVersionIgnoresUnrelatedFiles(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)
	writeProfile(t, dir, "hosts.json", `{
  "id": "55555555-5555-4555-8555-555555555555",
  "name": "hosts",
  "enabled": true,
  "protected": false,
  "tags": [],
  "rules": [],
  "mode": "hosts",
  "created_at": "2024-06-03T10:00:00Z",
  "updated_at": "2024-06-04T10:00:00Z"
}`)
	source := NewSource(dir)

	first, err := source.Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	writeProfile(t, dir, "hosts.json", `{
  "id": "55555555-5555-4555-8555-555555555555",
  "name": "hosts renamed",
  "enabled": true,
  "protected": false,
  "tags": [],
  "rules": [],
  "mode": "hosts",
  "created_at": "2024-06-03T10:00:00Z",
  "updated_at": "2024-06-04T10:00:00Z"
}`)
	second, err := source.Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if first.Version != second.Version {
		t.Fatalf("version changed after an unrelated file changed: %q vs %q", first.Version, second.Version)
	}
}

func TestSourceFingerprintChangesWithFile(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)
	source := NewSource(dir)

	first, err := source.Fingerprint()
	if err != nil {
		t.Fatalf("Fingerprint(): %v", err)
	}
	writeProfile(t, dir, "profile.json", strings.Replace(dnsProfileJSON, "192.0.2.10", "192.0.2.11", 1))
	second, err := source.Fingerprint()
	if err != nil {
		t.Fatalf("Fingerprint(): %v", err)
	}
	if first == second {
		t.Fatal("fingerprint did not change after the file changed")
	}
}

func TestSourceWatchTriggersOnChange(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)
	source := NewSource(dir)

	changed := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() {
		_ = source.Watch(ctx, 10*time.Millisecond, func() {
			select {
			case changed <- struct{}{}:
			default:
			}
		})
	}()

	// 先等监视器拿到初始指纹，再改文件。
	time.Sleep(50 * time.Millisecond)
	writeProfile(t, dir, "profile.json", strings.Replace(dnsProfileJSON, "192.0.2.10", "192.0.2.11", 1))

	select {
	case <-changed:
	case <-time.After(3 * time.Second):
		t.Fatal("expected the watcher to report the change")
	}
}

func TestSourceWatchStopsWithContext(t *testing.T) {
	dir := t.TempDir()
	writeProfile(t, dir, "profile.json", dnsProfileJSON)
	source := NewSource(dir)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- source.Watch(ctx, 10*time.Millisecond, func() {})
	}()
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected the context error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("expected Watch to return after the context was cancelled")
	}
}
