package desktop

import (
	"context"
	"fmt"

	"github.com/egoist/mygo/ui"
	"github.com/igevin/mHost-go/internal/app/updatecheck"
	"github.com/igevin/mHost-go/internal/app/version"
)

// UpdateChecker checks whether a newer application release is available.
type UpdateChecker interface {
	Check(ctx context.Context, currentVersion string) (*updatecheck.LatestRelease, error)
}

type updateCheckStatus int

const (
	updateStatusIdle updateCheckStatus = iota
	updateStatusChecking
	updateStatusUpToDate
	updateStatusAvailable
	updateStatusError
)

// CheckForUpdates starts a user-initiated update check.
func (m *AlphaModel) CheckForUpdates() {
	m.startUpdateCheck(false)
}

func (m *AlphaModel) startUpdateCheck(silent bool) {
	if m.closed.Load() {
		return
	}
	if m.UpdateChecker == nil {
		if !silent {
			m.updateStatus = updateStatusError
			m.updateErr = fmt.Errorf("update checker is unavailable")
		}
		return
	}
	if m.updateStatus == updateStatusChecking {
		if !silent {
			m.updateSilent = false
			m.updateNoticeDismissed = false
		}
		return
	}

	m.updateMu.Lock()
	if m.updateCancel != nil {
		m.updateCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.updateCancel = cancel
	m.updateSeq++
	seq := m.updateSeq
	m.updateMu.Unlock()

	m.updateStatus = updateStatusChecking
	m.updateSilent = silent
	m.updateErr = nil
	if !silent {
		m.updateNoticeDismissed = false
	}

	checker := m.UpdateChecker
	async := m.Async
	if async == nil {
		async = func(fn func()) { go fn() }
	}
	dispatch := m.Dispatch
	if dispatch == nil {
		dispatch = func(fn func()) { fn() }
	}

	async(func() {
		defer cancel()
		release, err := checker.Check(ctx, version.Version)
		if m.closed.Load() {
			return
		}
		dispatch(func() {
			if m.closed.Load() {
				return
			}
			m.updateMu.Lock()
			stale := seq != m.updateSeq
			m.updateMu.Unlock()
			if stale {
				return
			}
			if err != nil {
				if m.updateSilent {
					m.updateStatus = updateStatusIdle
					m.updateErr = nil
					return
				}
				m.updateStatus = updateStatusError
				m.updateErr = err
				return
			}
			if release != nil {
				m.latestRelease = release
				m.updateStatus = updateStatusAvailable
				m.updateErr = nil
				return
			}
			m.latestRelease = nil
			m.updateStatus = updateStatusUpToDate
			m.updateErr = nil
		})
	})
}

func (m *AlphaModel) cancelUpdateCheck() {
	m.updateMu.Lock()
	cancel := m.updateCancel
	m.updateCancel = nil
	m.updateMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *AlphaModel) openExternalURL(rawURL string) {
	if rawURL == "" {
		return
	}
	m.pendingOpenURL = rawURL
}

func (m *AlphaModel) flushPendingOpenURL(c *ui.Context) {
	if m.pendingOpenURL == "" {
		return
	}
	target := m.pendingOpenURL
	m.pendingOpenURL = ""
	m.openURLWithContext(c, target)
}

func (m *AlphaModel) openURLWithContext(c *ui.Context, rawURL string) {
	if rawURL == "" {
		return
	}
	c.OpenURLThen(rawURL, func(err error) {
		if m.closed.Load() {
			return
		}
		if err != nil {
			m.setShellProblem("Could not open the release page in your browser.", err)
		}
	})
}

func (m *AlphaModel) updateNotification() *Notification {
	if m.updateStatus != updateStatusAvailable || m.latestRelease == nil || m.updateNoticeDismissed {
		return nil
	}
	release := m.latestRelease
	return &Notification{
		ID:          "shell.update_available",
		Key:         "update:" + release.Tag,
		Severity:    SeverityNotice,
		Message:     fmt.Sprintf("A new version (%s) is available.", release.Tag),
		Detail:      release.Body,
		ActionLabel: "Download",
		Action:      func() { m.openExternalURL(release.URL) },
		Dismiss:     func() { m.updateNoticeDismissed = true },
	}
}

func releaseDisplayLabel(release *updatecheck.LatestRelease) string {
	if release.Title != "" {
		return release.Title
	}
	return release.Tag
}

func (m *AlphaModel) aboutUpdateSection(c *ui.Context) {
	theme := c.Theme()
	switch m.updateStatus {
	case updateStatusChecking:
		ui.Text(c, "Checking for updates…").FontSize(fontSecondary).TextColor(theme.TextMuted)
	case updateStatusUpToDate:
		ui.Text(c, "You're up to date!").FontSize(fontSecondary).TextColor(theme.Success)
	case updateStatusAvailable:
		if m.latestRelease != nil {
			ui.Text(c, releaseDisplayLabel(m.latestRelease)+" is available.").FontSize(fontSecondary).TextColor(theme.Accent)
		}
	case updateStatusError:
		if m.updateErr != nil {
			ui.Text(c, "Update check failed: "+m.updateErr.Error()).FontSize(fontCaption).TextColor(theme.Danger)
		}
	}

	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		if m.updateStatus == updateStatusAvailable && m.latestRelease != nil {
			if ui.Button(c, "Download").Clicked() {
				m.openURLWithContext(c, m.latestRelease.URL)
			}
		}
		checkLabel := "Check for Updates"
		checking := m.updateStatus == updateStatusChecking
		if checking {
			checkLabel = "Checking…"
		}
		if m.UpdateChecker != nil || m.updateStatus != updateStatusIdle {
			if ui.Button(c, checkLabel).Disabled(checking).Clicked() {
				m.CheckForUpdates()
			}
		}
		if ui.Button(c, "Close").Clicked() {
			m.aboutOpen = false
		}
	})
}
