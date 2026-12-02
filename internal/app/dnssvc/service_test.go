package dnssvc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/storage"
)

func newService(t *testing.T) *Service {
	t.Helper()
	root := t.TempDir()
	return New(root, storage.NewOSVolume())
}

func TestListDNSProfilesIsEmptyWithoutProfiles(t *testing.T) {
	service := newService(t)
	profiles, err := service.ListDNSProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 0 {
		t.Fatalf("profiles = %+v", profiles)
	}
}

func TestCreateDNSProfileStoresInDNSMode(t *testing.T) {
	service := newService(t)
	detail, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 intranet.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Name != "Office" {
		t.Fatalf("name = %q", detail.Name)
	}
	if detail.RuleCount != 1 {
		t.Fatalf("rule count = %d", detail.RuleCount)
	}
	// 规则必须落在 DNS 模式的目录里：dnsreload 只扫这一层。
	path := filepath.Join(service.root, storage.DirProfiles, string(storage.ModeDNS), detail.ID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the profile was not written to the DNS directory: %v", err)
	}
	var profile storage.Profile
	if err := json.Unmarshal(data, &profile); err != nil {
		t.Fatal(err)
	}
	if profile.Mode != storage.ModeDNS {
		t.Fatalf("mode = %q", profile.Mode)
	}
	if len(profile.Rules) != 1 || profile.Rules[0].IP == nil {
		t.Fatalf("rules = %+v", profile.Rules)
	}
	if profile.Rules[0].IP.String() != "1.2.3.4" {
		t.Fatalf("ip = %v", profile.Rules[0].IP)
	}
	if len(profile.Rules[0].Domains) != 1 || profile.Rules[0].Domains[0] != "intranet.example.com" {
		t.Fatalf("domains = %v", profile.Rules[0].Domains)
	}
}

func TestCreateDNSProfileRejectsBlankName(t *testing.T) {
	service := newService(t)
	_, err := service.CreateDNSProfile(context.Background(), "   ", "")
	var uiErr *app.UIError
	if !errors.As(err, &uiErr) || uiErr.Kind != app.ErrorValidation {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateDNSProfileRejectsDuplicateName(t *testing.T) {
	service := newService(t)
	if _, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n"); err != nil {
		t.Fatal(err)
	}
	_, err := service.CreateDNSProfile(context.Background(), "office", "1.2.3.4 b.example.com\n")
	var uiErr *app.UIError
	if !errors.As(err, &uiErr) || uiErr.Kind != app.ErrorValidation {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateDNSProfileRejectsBrokenContent(t *testing.T) {
	service := newService(t)
	_, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 bad_domain\n")
	var uiErr *app.UIError
	if !errors.As(err, &uiErr) || uiErr.Kind != app.ErrorValidation {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(uiErr.Detail, "line 1") {
		t.Fatalf("detail = %q", uiErr.Detail)
	}
}

func TestLoadDNSProfileReturnsContent(t *testing.T) {
	service := newService(t)
	created, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 intranet.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	detail, err := service.LoadDNSProfile(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Content != "1.2.3.4 intranet.example.com\n" {
		t.Fatalf("content = %q", detail.Content)
	}
	if detail.Revision == 0 {
		t.Fatal("revision should not be zero")
	}
}

func TestLoadDNSProfileIgnoresHostsProfiles(t *testing.T) {
	service := newService(t)
	// hosts 模式的 profile 不该被 DNS 视图读到。
	hostsProfile := storage.Profile{ID: "11111111-1111-4111-8111-111111111111", Name: "Hosts", Enabled: true, Mode: storage.ModeHosts}
	writeProfile(t, filepath.Join(service.root, storage.DirProfiles, string(storage.ModeHosts)), hostsProfile)
	_, err := service.LoadDNSProfile(context.Background(), hostsProfile.ID)
	var uiErr *app.UIError
	if !errors.As(err, &uiErr) || uiErr.Kind != app.ErrorNotFound {
		t.Fatalf("err = %v", err)
	}
}

func TestSaveDNSProfileStoresTheRules(t *testing.T) {
	service := newService(t)
	created, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	detail, err := service.SaveDNSProfile(context.Background(), created.ID, "1.2.3.4 a.example.com\n5.6.7.8 b.example.com\n", created.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if detail.RuleCount != 2 {
		t.Fatalf("rule count = %d", detail.RuleCount)
	}
}

func TestSaveDNSProfileRejectsStaleRevision(t *testing.T) {
	service := newService(t)
	created, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.SaveDNSProfile(context.Background(), created.ID, "1.2.3.4 a.example.com\n", created.Revision+1)
	if !errors.Is(err, app.ErrStaleOperation) {
		t.Fatalf("err = %v", err)
	}
}

func TestSaveDNSProfileRejectsBrokenContent(t *testing.T) {
	service := newService(t)
	created, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.SaveDNSProfile(context.Background(), created.ID, "1.2.3.4 bad_domain\n", created.Revision)
	var uiErr *app.UIError
	if !errors.As(err, &uiErr) || uiErr.Kind != app.ErrorValidation {
		t.Fatalf("err = %v", err)
	}
}

func TestListDNSProfilesSortsByName(t *testing.T) {
	service := newService(t)
	if _, err := service.CreateDNSProfile(context.Background(), "Zulu", "1.2.3.4 a.example.com\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateDNSProfile(context.Background(), "Alpha", "1.2.3.4 b.example.com\n"); err != nil {
		t.Fatal(err)
	}
	profiles, err := service.ListDNSProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 2 || profiles[0].Name != "Alpha" || profiles[1].Name != "Zulu" {
		t.Fatalf("profiles = %+v", profiles)
	}
}

func TestListDNSProfilesSkipsBrokenFiles(t *testing.T) {
	service := newService(t)
	dir := filepath.Join(service.root, storage.DirProfiles, string(storage.ModeDNS))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	profiles, err := service.ListDNSProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 0 {
		t.Fatalf("profiles = %+v", profiles)
	}
	if len(service.StorageIssues()) == 0 {
		t.Fatal("the broken file should be reported as an issue")
	}
}

func TestRenameDNSProfile(t *testing.T) {
	service := newService(t)
	created, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	detail, err := service.RenameDNSProfile(context.Background(), created.ID, "Home")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Name != "Home" {
		t.Fatalf("name = %q", detail.Name)
	}
}

func TestSetDNSProfileEnabled(t *testing.T) {
	service := newService(t)
	created, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	detail, err := service.SetDNSProfileEnabled(context.Background(), created.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Enabled {
		t.Fatal("the profile should be disabled")
	}
}

func TestDeleteDNSProfile(t *testing.T) {
	service := newService(t)
	created, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.DeleteDNSProfile(context.Background(), created.ID); err != nil {
		t.Fatal(err)
	}
	profiles, err := service.ListDNSProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 0 {
		t.Fatalf("profiles = %+v", profiles)
	}
}

func TestDuplicateDNSProfileCopiesRules(t *testing.T) {
	service := newService(t)
	created, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	detail, err := service.DuplicateDNSProfile(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.ID == created.ID {
		t.Fatal("the copy should have its own ID")
	}
	if detail.Name != "Office copy" {
		t.Fatalf("name = %q", detail.Name)
	}
	if detail.RuleCount != 1 {
		t.Fatalf("rule count = %d", detail.RuleCount)
	}
}

func TestExportDNSProfileWritesADNSFile(t *testing.T) {
	service := newService(t)
	created, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path, err := service.ExportDNSProfile(context.Background(), created.ID, dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(path) != ".dns" {
		t.Fatalf("path = %q", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "1.2.3.4 a.example.com\n" {
		t.Fatalf("content = %q", data)
	}
}

func TestImportDNSProfileFile(t *testing.T) {
	service := newService(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "office.dns")
	if err := os.WriteFile(path, []byte("1.2.3.4 a.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := service.ImportDNSProfileFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != app.ProfileImportImported {
		t.Fatalf("result = %+v", result)
	}
	if result.Name != "office" {
		t.Fatalf("name = %q", result.Name)
	}
}

func TestImportDNSProfileFileSkipsBrokenContent(t *testing.T) {
	service := newService(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "broken.dns")
	if err := os.WriteFile(path, []byte("1.2.3.4 bad_domain\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := service.ImportDNSProfileFile(context.Background(), path)
	if err != nil {
		t.Fatalf("a broken file should be skipped, not fail the import: %v", err)
	}
	if result.Status != app.ProfileImportSkipped {
		t.Fatalf("result = %+v", result)
	}
}

func TestImportDNSProfileFileRejectsOtherExtensions(t *testing.T) {
	service := newService(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "office.hosts")
	if err := os.WriteFile(path, []byte("1.2.3.4 a.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := service.ImportDNSProfileFile(context.Background(), path)
	if err == nil {
		t.Fatal("expected the import to be refused")
	}
	if result.Status != app.ProfileImportFailed {
		t.Fatalf("result = %+v", result)
	}
}

// writeProfile 把一个 profile 直接写到目录里（用于构造前置状态）。
func writeProfile(t *testing.T, dir string, profile storage.Profile) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, profile.ID+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDuplicateDNSProfileAvoidsCaseInsensitiveConflicts(t *testing.T) {
	// 复制出来的名字不能和已有名字只差大小写：判重是大小写不敏感的，
	// 那样会出现两个 “Office copy”，此后新建/重命名都会被判 “already used”。
	service := newService(t)
	office, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 a.example.com\n")
	if err != nil {
		t.Fatal(err)
	}
	first, err := service.DuplicateDNSProfile(context.Background(), office.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Name != "Office copy" {
		t.Fatalf("name = %q", first.Name)
	}
	second, err := service.DuplicateDNSProfile(context.Background(), office.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.EqualFold(second.Name, first.Name) {
		t.Fatalf("the copies share a name: %q and %q", first.Name, second.Name)
	}
}
