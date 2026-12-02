package dnslifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type stubRunner struct {
	outputs map[string][]byte
	errs    map[string]error
}

func (r *stubRunner) Run(_ context.Context, name string, arguments ...string) ([]byte, error) {
	key := strings.TrimSpace(name + " " + strings.Join(arguments, " "))
	if err, ok := r.errs[key]; ok {
		return nil, err
	}
	if output, ok := r.outputs[key]; ok {
		return output, nil
	}
	return nil, errors.New("unexpected command: " + key)
}

func TestEncryptedDNSDetectorDetectsSCUtilMarker(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"/usr/sbin/scutil --dns": []byte(`resolver #1
  search domain[0] : lan
  nameserver[0] : 192.168.1.1
  flags   : Request A records <encrypted>
  reach   : 0x00020002 (Messages)
`),
	}}
	detector := NewEncryptedDNSDetectorWithRunner(runner, t.TempDir())

	state, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect(): %v", err)
	}
	if !state.Enabled {
		t.Fatal("expected encrypted DNS to be detected")
	}
	if !reflect.DeepEqual(state.Sources, []string{"scutil"}) {
		t.Fatalf("sources = %v, want [scutil]", state.Sources)
	}
}

func TestEncryptedDNSDetectorDetectsDoHServer(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"/usr/sbin/scutil --dns": []byte(`resolver #1
  nameserver[0] : https://cloudflare-dns.com/dns-query
  flags   : Request A records
`),
	}}
	detector := NewEncryptedDNSDetectorWithRunner(runner, t.TempDir())

	state, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect(): %v", err)
	}
	if !state.Enabled {
		t.Fatal("expected a DoH server to enable the encrypted DNS flag")
	}
	if !reflect.DeepEqual(state.Servers, []string{"https://cloudflare-dns.com/dns-query"}) {
		t.Fatalf("servers = %v", state.Servers)
	}
}

func TestEncryptedDNSDetectorDetectsResolverPlist(t *testing.T) {
	resolverDir := t.TempDir()
	plist := filepath.Join(resolverDir, "example.com.plist")
	if err := os.WriteFile(plist, []byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<key>encrypted</key>
	<true/>
</dict>
</plist>
`), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &stubRunner{outputs: map[string][]byte{
		"/usr/sbin/scutil --dns": []byte("resolver #1\n  nameserver[0] : 192.168.1.1\n"),
	}}
	detector := NewEncryptedDNSDetectorWithRunner(runner, resolverDir)

	state, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect(): %v", err)
	}
	if !state.Enabled {
		t.Fatal("expected encrypted DNS to be detected from the resolver plist")
	}
	if !reflect.DeepEqual(state.Sources, []string{"resolver-plist"}) {
		t.Fatalf("sources = %v, want [resolver-plist]", state.Sources)
	}
}

func TestEncryptedDNSDetectorReportsDisabled(t *testing.T) {
	runner := &stubRunner{outputs: map[string][]byte{
		"/usr/sbin/scutil --dns": []byte(`resolver #1
  nameserver[0] : 192.168.1.1
  flags   : Request A records
`),
	}}
	detector := NewEncryptedDNSDetectorWithRunner(runner, t.TempDir())

	state, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect(): %v", err)
	}
	if state.Enabled {
		t.Fatal("expected encrypted DNS to be disabled")
	}
	if len(state.Sources) != 0 {
		t.Fatalf("sources = %v, want none", state.Sources)
	}
}

func TestEncryptedDNSDetectorReportsCommandError(t *testing.T) {
	runner := &stubRunner{errs: map[string]error{
		"/usr/sbin/scutil --dns": errors.New("scutil exploded"),
	}}
	detector := NewEncryptedDNSDetectorWithRunner(runner, t.TempDir())

	if _, err := detector.Detect(context.Background()); err == nil {
		t.Fatal("expected the scutil failure to be reported")
	}
}
