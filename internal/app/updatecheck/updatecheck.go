// Package updatecheck queries GitHub Releases to check whether a newer
// version of mHost-go is available.
package updatecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/igevin/mHost-go/internal/app/version"
)

const (
	// DefaultEndpoint is the GitHub Releases API endpoint for mHost-go.
	DefaultEndpoint = "https://api.github.com/repos/igevin/mHost-go/releases/latest"
	// DefaultTimeout bounds a single release check request.
	DefaultTimeout = 30 * time.Second
	// DefaultMaxBytes caps the response body to guard against oversized payloads.
	DefaultMaxBytes int64 = 8 * 1024 * 1024
)

// LatestRelease describes an available release found on GitHub Releases.
type LatestRelease struct {
	Tag   string
	URL   string
	Title string
	Body  string
}

// Options configures a Checker. Zero-value fields use package defaults.
type Options struct {
	Endpoint  string
	UserAgent string
	Timeout   time.Duration
	MaxBytes  int64
	Client    *http.Client
}

// Checker fetches the latest GitHub Release and compares it against the
// running application version.
type Checker struct {
	endpoint  string
	userAgent string
	timeout   time.Duration
	maxBytes  int64
	client    *http.Client
}

// NewChecker returns a Checker configured with package defaults.
func NewChecker() *Checker {
	return NewCheckerWithOptions(Options{})
}

// NewCheckerWithOptions returns a Checker configured with opts.
func NewCheckerWithOptions(opts Options) *Checker {
	endpoint := strings.TrimSpace(opts.Endpoint)
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	userAgent := strings.TrimSpace(opts.UserAgent)
	if userAgent == "" {
		userAgent = "mHost-go/" + version.Version
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{}
	}
	ownClient := *client
	if ownClient.Timeout == 0 {
		ownClient.Timeout = timeout
	}
	return &Checker{
		endpoint:  endpoint,
		userAgent: userAgent,
		timeout:   timeout,
		maxBytes:  maxBytes,
		client:    &ownClient,
	}
}

type githubReleaseResponse struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Name    string `json:"name"`
	Body    string `json:"body"`
}

// Check queries the configured release endpoint and returns the release if it
// is strictly newer than currentVersion, or nil when already up to date.
func (c *Checker) Check(ctx context.Context, currentVersion string) (*LatestRelease, error) {
	if strings.TrimSpace(currentVersion) == "" {
		return nil, errors.New("current version is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build release check request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch latest release: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read release response: %w", err)
	}
	if int64(len(body)) > c.maxBytes {
		return nil, fmt.Errorf("release response exceeded %d bytes", c.maxBytes)
	}

	var gh githubReleaseResponse
	if err := json.Unmarshal(body, &gh); err != nil {
		return nil, fmt.Errorf("decode GitHub release JSON: %w", err)
	}
	if strings.TrimSpace(gh.TagName) == "" {
		return nil, errors.New("GitHub release response missing tag_name")
	}
	if err := validateReleaseURL(gh.HTMLURL); err != nil {
		return nil, err
	}

	if !IsNewer(currentVersion, gh.TagName) {
		return nil, nil
	}
	return &LatestRelease{
		Tag:   gh.TagName,
		URL:   gh.HTMLURL,
		Title: gh.Name,
		Body:  gh.Body,
	}, nil
}

func validateReleaseURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("invalid release URL %q", raw)
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return fmt.Errorf("unsupported release URL scheme %q", parsed.Scheme)
	}
	return nil
}

type parsedVersion struct {
	core       []uint64
	prerelease []string
}

// IsNewer reports whether latest is strictly newer than current.
// Leading "v"/"V" prefixes, whitespace, and "+build" metadata are ignored.
func IsNewer(current, latest string) bool {
	c, ok := parseVersion(current)
	if !ok {
		return false
	}
	l, ok := parseVersion(latest)
	if !ok {
		return false
	}
	return compareVersions(l, c) > 0
}

func parseVersion(raw string) (parsedVersion, bool) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if s == "" {
		return parsedVersion{}, false
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	corePart, prePart, hasPre := strings.Cut(s, "-")
	if corePart == "" {
		return parsedVersion{}, false
	}
	segments := strings.Split(corePart, ".")
	core := make([]uint64, len(segments))
	for i, seg := range segments {
		if !isDigits(seg) {
			return parsedVersion{}, false
		}
		n, err := strconv.ParseUint(seg, 10, 64)
		if err != nil {
			return parsedVersion{}, false
		}
		core[i] = n
	}

	var prerelease []string
	if hasPre {
		if prePart == "" {
			return parsedVersion{}, false
		}
		prerelease = strings.Split(prePart, ".")
		for _, id := range prerelease {
			if id == "" {
				return parsedVersion{}, false
			}
		}
	}
	return parsedVersion{core: core, prerelease: prerelease}, true
}

func compareVersions(a, b parsedVersion) int {
	maxLen := max(len(a.core), len(b.core))
	for i := range maxLen {
		var av, bv uint64
		if i < len(a.core) {
			av = a.core[i]
		}
		if i < len(b.core) {
			bv = b.core[i]
		}
		if av != bv {
			if av > bv {
				return 1
			}
			return -1
		}
	}
	return comparePrerelease(a.prerelease, b.prerelease)
}

func comparePrerelease(a, b []string) int {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	// A stable release (no prerelease) has higher precedence than a prerelease.
	if len(a) == 0 {
		return 1
	}
	if len(b) == 0 {
		return -1
	}
	minLen := min(len(a), len(b))
	for i := range minLen {
		if cmp := comparePreID(a[i], b[i]); cmp != 0 {
			return cmp
		}
	}
	if len(a) == len(b) {
		return 0
	}
	if len(a) > len(b) {
		return 1
	}
	return -1
}

func comparePreID(a, b string) int {
	aNum, aIsNum := parseUintStrict(a)
	bNum, bIsNum := parseUintStrict(b)
	switch {
	case aIsNum && bIsNum:
		if aNum == bNum {
			return 0
		}
		if aNum > bNum {
			return 1
		}
		return -1
	case aIsNum && !bIsNum:
		return -1
	case !aIsNum && bIsNum:
		return 1
	default:
		return strings.Compare(a, b)
	}
}

func parseUintStrict(s string) (uint64, bool) {
	if !isDigits(s) {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
