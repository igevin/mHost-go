package desktop

import (
	"context"
	"strings"
	"testing"

	app "github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/dnssvc"
	"github.com/igevin/mHost-go/internal/storage"
)

func newTestDNSWorkbench(t *testing.T) *DNSWorkbenchModel {
	t.Helper()
	service := dnssvc.New(t.TempDir(), storage.NewOSVolume())
	model := NewDNSWorkbenchModel(service)
	model.Admin = service
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }
	return model
}

func TestDNSWorkbenchLoadSelectsFirstProfile(t *testing.T) {
	service := dnssvc.New(t.TempDir(), storage.NewOSVolume())
	if _, err := service.CreateDNSProfile(context.Background(), "Office", "1.2.3.4 intranet.example.com\n"); err != nil {
		t.Fatal(err)
	}
	model := NewDNSWorkbenchModel(service)
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }

	model.Load()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if len(model.Profiles) != 1 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
	if model.SelectedID == "" {
		t.Fatal("no profile selected")
	}
	if !strings.Contains(model.Editor.Buffer.String(), "intranet.example.com") {
		t.Fatalf("editor = %q", model.Editor.Buffer.String())
	}
}

func TestDNSWorkbenchEditSaveStoresTheRules(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	if model.Problem != nil {
		t.Fatalf("create problem = %+v", model.Problem)
	}
	if len(model.Profiles) != 1 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()

	model.Editor.Select(0, 0)
	model.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.SyncFromEditor()
	if !model.Modified() {
		t.Fatal("the draft should be modified")
	}
	model.Save()
	if model.Problem != nil {
		t.Fatalf("save problem = %+v", model.Problem)
	}
	if model.Modified() {
		t.Fatal("the draft is still modified after saving")
	}
	if !strings.Contains(model.editorContent(), "vpn.example.com") {
		t.Fatalf("editor = %q", model.editorContent())
	}
}

func TestDNSWorkbenchSaveRejectsBrokenContent(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()

	model.Editor.Select(0, 0)
	model.Editor.Insert("not-an-ip example.com\n")
	model.SyncFromEditor()
	model.Save()
	if model.Problem == nil {
		t.Fatal("saving broken content should be reported")
	}
	if model.Problem.Kind != app.ErrorValidation {
		t.Fatalf("problem = %+v", model.Problem)
	}
}

func TestDNSWorkbenchCreateUsesTheTemplate(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if !strings.Contains(model.editorContent(), "intranet.example.com") {
		t.Fatalf("a new profile should start from the template: %q", model.editorContent())
	}
}

func TestDNSWorkbenchCreateRejectsBlankName(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "  "
	model.ConfirmCreateProfile()
	if model.Problem == nil {
		t.Fatal("a blank name should be rejected")
	}
	if len(model.Profiles) != 0 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
}

func TestDNSWorkbenchToggleEnabled(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)

	model.ToggleProfileEnabled()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if model.Profiles[0].Enabled {
		t.Fatal("the profile should be disabled")
	}
}

func TestDNSWorkbenchRenameProfile(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)

	model.RequestRenameProfile()
	model.renameName = "Home"
	model.ConfirmRenameProfile()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if model.Profiles[0].Name != "Home" {
		t.Fatalf("name = %q", model.Profiles[0].Name)
	}
}

func TestDNSWorkbenchDuplicateProfile(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)

	model.DuplicateProfile()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if len(model.Profiles) != 2 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
}

func TestDNSWorkbenchDeleteProfile(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)

	model.RequestDeleteProfile()
	model.ConfirmDeleteProfile()
	if model.Problem != nil {
		t.Fatalf("problem = %+v", model.Problem)
	}
	if len(model.Profiles) != 0 {
		t.Fatalf("profiles = %+v", model.Profiles)
	}
}

func TestDNSWorkbenchDraftSurvivesProfileSwitch(t *testing.T) {
	model := newTestDNSWorkbench(t)
	model.Load()
	model.RequestCreateProfile()
	model.createName = "Office"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	model.Editor.Select(0, 0)
	model.Editor.Insert("5.6.7.8 vpn.example.com\n")
	model.SyncFromEditor()

	model.RequestCreateProfile()
	model.createName = "Home"
	model.ConfirmCreateProfile()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()

	model.SelectProfile(model.Profiles[1].ID)
	model.SyncFromEditor()
	model.SelectProfile(model.Profiles[0].ID)
	model.SyncFromEditor()
	if !strings.Contains(model.editorContent(), "vpn.example.com") {
		t.Fatalf("the draft was lost: %q", model.editorContent())
	}
	if !model.Modified() {
		t.Fatal("the draft should still be modified")
	}
}

func TestDNSDiagnosticsReportsTheBadLine(t *testing.T) {
	buffer := newDNSBuffer("1.2.3.4 good.example.com\n1.2.3.5 bad_domain\n")
	diagnostics := DNSDiagnostics(buffer)
	if len(diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", diagnostics)
	}
	if !strings.Contains(diagnostics[0].Message, "bad_domain") {
		t.Fatalf("message = %q", diagnostics[0].Message)
	}
}
