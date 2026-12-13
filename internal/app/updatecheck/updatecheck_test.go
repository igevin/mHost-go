package updatecheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIsNewer(t *testing.T) {
	tests := []struct {
		name    string
		current string
		latest  string
		want    bool
	}{
		{name: "equal", current: "0.2.4", latest: "0.2.4", want: false},
		{name: "equal with v prefix", current: "0.2.4", latest: "v0.2.4", want: false},
		{name: "both v prefix", current: "v0.2.4", latest: "V0.2.4", want: false},
		{name: "patch bump", current: "0.2.4", latest: "v0.2.5", want: true},
		{name: "minor bump", current: "0.2.4", latest: "v0.3.0", want: true},
		{name: "major bump", current: "0.2.4", latest: "v1.0.0", want: true},
		{name: "multi-digit segment", current: "0.2.9", latest: "v0.2.10", want: true},
		{name: "latest older patch", current: "0.2.5", latest: "v0.2.4", want: false},
		{name: "latest older minor", current: "0.3.0", latest: "v0.2.9", want: false},
		{name: "shorter current older", current: "0.3", latest: "v0.3.1", want: true},
		{name: "shorter current equal", current: "0.3", latest: "v0.3.0", want: false},
		{name: "shorter latest older", current: "0.3.1", latest: "v0.3", want: false},
		{name: "prerelease to stable", current: "0.2.4-alpha", latest: "v0.2.4", want: true},
		{name: "stable to prerelease", current: "0.2.4", latest: "v0.2.4-alpha", want: false},
		{name: "prerelease alpha to beta", current: "0.2.4-alpha", latest: "v0.2.4-beta", want: true},
		{name: "prerelease numeric bump", current: "0.2.4-alpha.1", latest: "v0.2.4-alpha.2", want: true},
		{name: "prerelease numeric vs alpha", current: "0.2.4-1", latest: "v0.2.4-alpha", want: true},
		{name: "build metadata ignored", current: "0.2.4+1", latest: "v0.2.4+2", want: false},
		{name: "whitespace trimmed", current: " 0.2.4 ", latest: " v0.2.5 ", want: true},
		{name: "empty current", current: "", latest: "v0.2.5", want: false},
		{name: "empty latest", current: "0.2.4", latest: "", want: false},
		{name: "malformed current", current: "dev", latest: "v0.2.5", want: false},
		{name: "malformed latest", current: "0.2.4", latest: "v0.2.x", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNewer(tc.current, tc.latest); got != tc.want {
				t.Fatalf("IsNewer(%q, %q) = %v, want %v", tc.current, tc.latest, got, tc.want)
			}
		})
	}
}

func TestCheckerReturnsNewerRelease(t *testing.T) {
	var gotAccept, gotAPIVersion, gotUA string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAccept = r.Header.Get("Accept")
		gotAPIVersion = r.Header.Get("X-GitHub-Api-Version")
		gotUA = r.Header.Get("User-Agent")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v0.2.5",
			"html_url": "https://github.com/igevin/mHost-go/releases/tag/v0.2.5",
			"name":     "mHost-go v0.2.5",
			"body":     "Bug fixes and improvements.",
		})
	}))
	defer server.Close()

	checker := NewCheckerWithOptions(Options{Endpoint: server.URL})
	release, err := checker.Check(context.Background(), "0.2.4")
	if err != nil {
		t.Fatalf("Check error = %v", err)
	}
	if release == nil {
		t.Fatal("Check returned nil release, want v0.2.5")
	}
	if release.Tag != "v0.2.5" || release.URL != "https://github.com/igevin/mHost-go/releases/tag/v0.2.5" ||
		release.Title != "mHost-go v0.2.5" || release.Body != "Bug fixes and improvements." {
		t.Fatalf("release = %+v", release)
	}
	if gotAccept != "application/vnd.github+json" {
		t.Fatalf("Accept = %q", gotAccept)
	}
	if gotAPIVersion != "2022-11-28" {
		t.Fatalf("X-GitHub-Api-Version = %q", gotAPIVersion)
	}
	if gotUA == "" {
		t.Fatal("User-Agent should not be empty")
	}
}

func TestCheckerReturnsNilWhenUpToDate(t *testing.T) {
	tests := []struct {
		name           string
		currentVersion string
		tagName        string
	}{
		{name: "same version", currentVersion: "0.2.4", tagName: "v0.2.4"},
		{name: "current ahead of latest", currentVersion: "0.3.0", tagName: "v0.2.4"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tag_name": tc.tagName,
					"html_url": "https://github.com/igevin/mHost-go/releases/tag/" + tc.tagName,
				})
			}))
			defer server.Close()

			checker := NewCheckerWithOptions(Options{Endpoint: server.URL})
			release, err := checker.Check(context.Background(), tc.currentVersion)
			if err != nil {
				t.Fatalf("Check error = %v", err)
			}
			if release != nil {
				t.Fatalf("Check returned %+v, want nil", release)
			}
		})
	}
}

func TestCheckerErrors(t *testing.T) {
	tests := []struct {
		name           string
		currentVersion string
		maxBytes       int64
		handler        http.HandlerFunc
		wantErrSubstr  string
	}{
		{
			name:           "empty current version",
			currentVersion: " ",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			},
			wantErrSubstr: "current version",
		},
		{
			name:           "non-2xx status",
			currentVersion: "0.2.4",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
			},
			wantErrSubstr: "403",
		},
		{
			name:           "invalid json",
			currentVersion: "0.2.4",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("{not-json"))
			},
			wantErrSubstr: "decode",
		},
		{
			name:           "missing tag name",
			currentVersion: "0.2.4",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tag_name": "",
					"html_url": "https://github.com/igevin/mHost-go/releases/tag/v0.2.5",
				})
			},
			wantErrSubstr: "tag_name",
		},
		{
			name:           "unsafe release url scheme",
			currentVersion: "0.2.4",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"tag_name": "v0.2.5",
					"html_url": "javascript:alert(1)",
				})
			},
			wantErrSubstr: "URL",
		},
		{
			name:           "oversized body",
			currentVersion: "0.2.4",
			maxBytes:       32,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(strings.Repeat("a", 64)))
			},
			wantErrSubstr: "exceeded",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()

			checker := NewCheckerWithOptions(Options{
				Endpoint: server.URL,
				MaxBytes: tc.maxBytes,
			})
			release, err := checker.Check(context.Background(), tc.currentVersion)
			if err == nil {
				t.Fatalf("expected error, got release=%+v", release)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErrSubstr)) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErrSubstr)
			}
		})
	}
}

func TestCheckerRespectsContextCancellation(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	checker := NewCheckerWithOptions(Options{Endpoint: server.URL})
	if _, err := checker.Check(ctx, "0.2.4"); err == nil {
		t.Fatal("expected context deadline error")
	}
	<-started
}
