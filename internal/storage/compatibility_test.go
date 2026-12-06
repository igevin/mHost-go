package storage

import (
	"path/filepath"
	"reflect"
	"testing"
)

// 兼容回归测试：核对正式存储层对各版本、历史格式与损坏语料 fixture 的扫描语义。

func TestCompatibilityFixtures(t *testing.T) {
	tests := []struct {
		name             string
		wantVersion      int
		wantProfiles     int
		wantSnapshots    int
		wantIssues       []string
		wantAdBlock      bool
		wantDNSKind      OriginalDNSKind
		wantDNSServers   []string
		wantProfileModes map[string]ProfileMode
	}{
		{
			name:          "v1-hosts",
			wantVersion:   1,
			wantProfiles:  1,
			wantSnapshots: 0,
			wantProfileModes: map[string]ProfileMode{
				"11111111-1111-4111-8111-111111111111": ModeHosts,
			},
		},
		{
			name:          "v1-full",
			wantVersion:   1,
			wantProfiles:  2,
			wantSnapshots: 1,
			wantAdBlock:   true,
			wantProfileModes: map[string]ProfileMode{
				"11111111-1111-4111-8111-111111111111": ModeHosts,
				"33333333-3333-4333-8333-333333333333": ModeDNS,
			},
		},
		{
			name:           "v2-full",
			wantVersion:    2,
			wantProfiles:   2,
			wantSnapshots:  1,
			wantAdBlock:    true,
			wantDNSKind:    OriginalDNSManual,
			wantDNSServers: []string{"1.1.1.1", "8.8.8.8"},
		},
		{
			name:         "mixed-invalid",
			wantVersion:  2,
			wantProfiles: 1,
			wantIssues: []string{
				"profiles/dns/wrong-type.json",
				"profiles/hosts/broken.json",
				"profiles/hosts/missing-fields.json",
			},
		},
		{
			name:        "v2-legacy-empty",
			wantVersion: 2,
			wantDNSKind: OriginalDNSDHCPEmpty,
		},
		{
			name:           "v2-legacy-filtered",
			wantVersion:    2,
			wantDNSKind:    OriginalDNSManual,
			wantDNSServers: []string{"1.1.1.1"},
		},
		{
			name:        "v2-legacy-placeholder",
			wantVersion: 2,
			wantDNSKind: OriginalDNSDHCPEmpty,
		},
		{
			name:        "v2-tagged-dhcp",
			wantVersion: 2,
			wantDNSKind: OriginalDNSDHCPEmpty,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scan, err := NewStore(NewOSVolume()).Scan(fixturePath(t, tt.name))
			if err != nil {
				t.Fatalf("storage scan: %v", err)
			}
			if scan.Version != tt.wantVersion {
				t.Fatalf("version = %d, want %d", scan.Version, tt.wantVersion)
			}
			if len(scan.Profiles) != tt.wantProfiles {
				t.Fatalf("profiles = %d, want %d", len(scan.Profiles), tt.wantProfiles)
			}
			if len(scan.Snapshots) != tt.wantSnapshots {
				t.Fatalf("snapshots = %d, want %d", len(scan.Snapshots), tt.wantSnapshots)
			}
			if (scan.AdBlock != nil) != tt.wantAdBlock {
				t.Fatalf("adblock present = %v, want %v", scan.AdBlock != nil, tt.wantAdBlock)
			}
			if tt.wantDNSKind != "" {
				if scan.Manifest == nil || scan.Manifest.OriginalDNS == nil {
					t.Fatalf("expected original_dns, got manifest = %+v", scan.Manifest)
				}
				gotDNS := scan.Manifest.OriginalDNS
				if gotDNS.Kind != tt.wantDNSKind || !reflect.DeepEqual(gotDNS.Servers, tt.wantDNSServers) {
					t.Fatalf("original_dns = %+v, want kind %q servers %v", gotDNS, tt.wantDNSKind, tt.wantDNSServers)
				}
			}
			for id, wantMode := range tt.wantProfileModes {
				found := false
				for _, entry := range scan.Profiles {
					if entry.Profile.ID == id {
						found = true
						if entry.Profile.Mode != wantMode {
							t.Fatalf("profile %s mode = %q, want %q", id, entry.Profile.Mode, wantMode)
						}
					}
				}
				if !found {
					t.Fatalf("missing expected profile %s", id)
				}
			}
			gotIssues := make([]string, 0, len(scan.Issues))
			for _, issue := range scan.Issues {
				gotIssues = append(gotIssues, filepath.ToSlash(issue.Path))
			}
			wantIssues := tt.wantIssues
			if wantIssues == nil {
				wantIssues = []string{}
			}
			if !reflect.DeepEqual(gotIssues, wantIssues) {
				t.Fatalf("issue paths = %v, want %v", gotIssues, wantIssues)
			}
		})
	}
}
