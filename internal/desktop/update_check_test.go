package desktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/app/updatecheck"
)

type stubUpdateChecker struct {
	mu      sync.Mutex
	calls   int
	lastVer string
	fn      func(ctx context.Context, currentVersion string) (*updatecheck.LatestRelease, error)
}

func (s *stubUpdateChecker) Check(ctx context.Context, currentVersion string) (*updatecheck.LatestRelease, error) {
	s.mu.Lock()
	s.calls++
	s.lastVer = currentVersion
	fn := s.fn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, currentVersion)
	}
	return nil, nil
}

func (s *stubUpdateChecker) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func TestStartupUpdateCheckNotifiesAndDownloads(t *testing.T) {
	model := newNavShell(t)
	checker := &stubUpdateChecker{
		fn: func(_ context.Context, _ string) (*updatecheck.LatestRelease, error) {
			return &updatecheck.LatestRelease{
				Tag:   "v9.9.9",
				URL:   "https://github.com/igevin/mHost-go/releases/tag/v9.9.9",
				Title: "mHost-go v9.9.9",
				Body:  "Release notes here.",
			}, nil
		},
	}
	model.UpdateChecker = checker

	model.Start()
	if checker.callCount() != 1 {
		t.Fatalf("checker calls = %d, want 1", checker.callCount())
	}

	tester := ui.NewTester(model.View, 1120, 760)
	tester.Frame()
	if !tester.HasText("A new version (v9.9.9) is available.") {
		t.Fatalf("update notification missing: %q", tester.Texts())
	}

	if err := tester.Click("Download"); err != nil {
		t.Fatalf("click Download: %v", err)
	}
	tester.Frame()
	wantURLs := []string{"https://github.com/igevin/mHost-go/releases/tag/v9.9.9"}
	if !slices.Equal(tester.OpenedURLs(), wantURLs) {
		t.Fatalf("OpenedURLs = %v, want %v", tester.OpenedURLs(), wantURLs)
	}

	if err := tester.Click("Dismiss"); err != nil {
		t.Fatalf("click Dismiss: %v", err)
	}
	tester.Frame()
	if tester.HasText("A new version (v9.9.9) is available.") {
		t.Fatalf("update notification still shown after dismiss: %q", tester.Texts())
	}
}

func TestStartupUpdateCheckIsSilentOnFailureAndUpToDate(t *testing.T) {
	t.Run("network failure on startup stays silent", func(t *testing.T) {
		model := newNavShell(t)
		model.UpdateChecker = &stubUpdateChecker{
			fn: func(_ context.Context, _ string) (*updatecheck.LatestRelease, error) {
				return nil, errors.New("network unreachable")
			},
		}
		model.Start()

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		for _, text := range tester.Texts() {
			if strings.Contains(text, "Update check failed") || strings.Contains(text, "network unreachable") {
				t.Fatalf("startup check error leaked to UI: %q", text)
			}
		}
	})

	t.Run("up-to-date on startup shows no banner and reports in About", func(t *testing.T) {
		model := newNavShell(t)
		model.UpdateChecker = &stubUpdateChecker{
			fn: func(_ context.Context, _ string) (*updatecheck.LatestRelease, error) {
				return nil, nil
			},
		}
		model.Start()

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		if tester.HasText("You're up to date!") {
			t.Fatalf("up-to-date banner should not show outside About: %q", tester.Texts())
		}

		model.aboutOpen = true
		tester.Frame()
		if !tester.HasText("You're up to date!") {
			t.Fatalf("About dialog missing up-to-date message: %q", tester.Texts())
		}
	})
}

func TestSettingsMenuCheckForUpdatesAndAboutStates(t *testing.T) {
	t.Run("Settings menu Check for Updates opens About with available release", func(t *testing.T) {
		model := newNavShell(t)
		model.UpdateChecker = &stubUpdateChecker{
			fn: func(_ context.Context, _ string) (*updatecheck.LatestRelease, error) {
				return &updatecheck.LatestRelease{
					Tag:   "v9.9.9",
					URL:   "https://github.com/igevin/mHost-go/releases/tag/v9.9.9",
					Title: "mHost-go v9.9.9",
				}, nil
			},
		}

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		if err := tester.Click("Settings"); err != nil {
			t.Fatal(err)
		}
		if err := tester.ChooseMenuItem("Check for Updates…"); err != nil {
			t.Fatalf("ChooseMenuItem: %v", err)
		}
		tester.Frame()

		if !model.aboutOpen {
			t.Fatal("About dialog should open when Check for Updates is chosen")
		}
		if !tester.HasText("mHost-go v9.9.9 is available.") {
			t.Fatalf("About dialog missing available release text: %q", tester.Texts())
		}
		if err := tester.Click("Download"); err != nil {
			t.Fatalf("click Download in About: %v", err)
		}
		wantURLs := []string{"https://github.com/igevin/mHost-go/releases/tag/v9.9.9"}
		if !slices.Equal(tester.OpenedURLs(), wantURLs) {
			t.Fatalf("OpenedURLs = %v, want %v", tester.OpenedURLs(), wantURLs)
		}
	})

	t.Run("opening About mHost-go does not trigger network check when idle", func(t *testing.T) {
		model := newNavShell(t)
		checker := &stubUpdateChecker{}
		model.UpdateChecker = checker

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		if err := tester.Click("Settings"); err != nil {
			t.Fatal(err)
		}
		if err := tester.ChooseMenuItem("About mHost-go…"); err != nil {
			t.Fatalf("ChooseMenuItem: %v", err)
		}
		tester.Frame()

		if !model.aboutOpen {
			t.Fatal("About dialog should open")
		}
		if checker.callCount() != 0 {
			t.Fatalf("checker calls = %d, want 0 when opening About", checker.callCount())
		}
	})

	t.Run("open URL failure surfaces shell problem", func(t *testing.T) {
		model := newNavShell(t)
		model.UpdateChecker = &stubUpdateChecker{
			fn: func(_ context.Context, _ string) (*updatecheck.LatestRelease, error) {
				return &updatecheck.LatestRelease{
					Tag: "v9.9.9",
					URL: "https://github.com/igevin/mHost-go/releases/tag/v9.9.9",
				}, nil
			},
		}
		model.Start()

		tester := ui.NewTester(model.View, 1120, 760)
		tester.FailOpenURL(errors.New("no browser configured"))
		tester.Frame()
		if err := tester.Click("Download"); err != nil {
			t.Fatalf("click Download: %v", err)
		}
		tester.Frame()
		if !tester.HasText("Could not open the release page in your browser.") {
			t.Fatalf("open URL failure banner missing: %q", tester.Texts())
		}
	})

	t.Run("manual check error surfaces in About", func(t *testing.T) {
		model := newNavShell(t)
		model.UpdateChecker = &stubUpdateChecker{
			fn: func(_ context.Context, _ string) (*updatecheck.LatestRelease, error) {
				return nil, errors.New("API rate limit exceeded")
			},
		}
		model.aboutOpen = true
		model.CheckForUpdates()

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		if !tester.HasText("Update check failed: API rate limit exceeded") {
			t.Fatalf("About dialog missing error text: %q", tester.Texts())
		}
	})

	t.Run("checking state shows progress indicator", func(t *testing.T) {
		model := newNavShell(t)
		gate := make(chan struct{})
		done := make(chan struct{})
		model.Async = func(fn func()) { go fn() }
		model.UpdateChecker = &stubUpdateChecker{
			fn: func(ctx context.Context, _ string) (*updatecheck.LatestRelease, error) {
				defer close(done)
				select {
				case <-gate:
				case <-ctx.Done():
				}
				return nil, ctx.Err()
			},
		}
		model.aboutOpen = true
		model.CheckForUpdates()

		tester := ui.NewTester(model.View, 1120, 760)
		tester.Frame()
		if !tester.HasText("Checking for updates…") {
			t.Fatalf("About dialog missing checking indicator: %q", tester.Texts())
		}
		_ = model.Close()
		close(gate)
		<-done
	})
}

func TestUpdateCheckCancelsOnClose(t *testing.T) {
	model := newNavShell(t)
	cancelled := make(chan struct{})
	done := make(chan struct{})
	model.Async = func(fn func()) { go fn() }
	model.UpdateChecker = &stubUpdateChecker{
		fn: func(ctx context.Context, _ string) (*updatecheck.LatestRelease, error) {
			defer close(done)
			<-ctx.Done()
			close(cancelled)
			return nil, ctx.Err()
		},
	}

	model.CheckForUpdates()
	if err := model.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	<-cancelled
	<-done
}
