package dashboard

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/permchat"
)

func mustDashboardModel(t *testing.T, next tea.Model) Model {
	t.Helper()
	m, ok := next.(Model)
	if !ok {
		t.Fatalf("expected dashboard.Model, got %T", next)
	}
	return m
}

func TestDashboard_BackgroundYubiKeyUnlockSwitchesRouteAndForwardsPaste(t *testing.T) {
	errLocked := errors.New("store locked")
	release := make(chan struct{})
	defer close(release)

	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	pc := permchat.New(permchat.Config{
		Theme:       theme,
		ProfileName: "work",
		Harness:     "claude",
		Config:      &config.Config{},
		Width:       80,
		Height:      20,
		AskFunc: func(_ context.Context, _ string, _ session.Scope, _ bool) (agentquery.AskResult, error) {
			return agentquery.AskResult{}, errLocked
		},
		ExtractLockedStore: func(err error) (permchat.LockedStoreInfo, bool) {
			if errors.Is(err, errLocked) {
				return permchat.LockedStoreInfo{StoreName: "work", StorePath: "/cfg/secrets/work.enc.yaml", Err: err}, true
			}
			return permchat.LockedStoreInfo{}, false
		},
		UnlockStore: func(ctx context.Context, _ string) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
				return nil
			}
		},
	})
	defer pc.CancelAndDrainYubiKey()

	// Start an ask and capture its async askDoneMsg.
	pc, _ = pc.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	pc, cmd := pc.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	var askDone tea.Msg
	if cmd != nil {
		if batch, ok := cmd().(tea.BatchMsg); ok {
			for _, c := range batch {
				if c == nil {
					continue
				}
				msg := c()
				if permchat.IsAsyncMsg(msg) {
					askDone = msg
					break
				}
			}
		}
	}
	if askDone == nil {
		t.Fatal("expected async askDoneMsg from permchat")
	}

	m := Model{
		theme:         theme,
		state:         &dashboardState{},
		activeProfile: "work",
		route:         RouteProfileOverview,
		focus:         FocusSidebar,
		drawerOpen:    true,
		permChat:      &pc,
		width:         100,
		height:        30,
	}

	// Background async YubiKey activation must switch route to RouteProfileChat,
	// focus canvas, and close drawer so the prompt is visible.
	next, _ := m.Update(askDone)
	m = mustDashboardModel(t, next)
	if !m.permChat.HasActiveYubiKeyModal() {
		t.Fatal("expected permChat YubiKey modal to be active")
	}
	if m.route != RouteProfileChat {
		t.Fatalf("m.route = %q, want %q", m.route, RouteProfileChat)
	}
	if m.focus != FocusCanvas {
		t.Fatalf("m.focus = %v, want FocusCanvas", m.focus)
	}
	if m.drawerOpen {
		t.Fatal("expected drawerOpen to be false when YubiKey modal activates")
	}

	// Mouse clicks must be swallowed while YubiKey modal is active.
	next, mouseCmd := m.Update(tea.MouseClickMsg{X: 2, Y: 2, Button: tea.MouseLeft})
	m = mustDashboardModel(t, next)
	if mouseCmd != nil || m.route != RouteProfileChat {
		t.Fatalf("expected mouse click swallowed while YubiKey modal active; route=%q cmd=%v", m.route, mouseCmd)
	}

	// PasteMsg must be forwarded to permChat (not dropped by dashboard).
	next, _ = m.Update(tea.PasteMsg{Content: "123456"})
	m = mustDashboardModel(t, next)
	if !m.permChat.HasActiveYubiKeyModal() {
		t.Fatal("expected permChat YubiKey modal to stay active after paste")
	}

	// Regression: even when an overlay is open on modalStack (e.g. command palette),
	// View() must render the active YubiKey prompt instead of hiding it behind the modal.
	m.pushModal(modalCommandPalette)
	rendered := m.View().Content
	if !strings.Contains(rendered, "Unlocking work") || !strings.Contains(rendered, "Touch your YubiKey") {
		t.Fatalf("expected View() to render YubiKey unlock prompt above modalStack overlay, got:\n%s", rendered)
	}
	if strings.Contains(rendered, "Command Palette") {
		t.Fatalf("expected modalStack overlay to be suppressed while YubiKey unlock prompt is active, got:\n%s", rendered)
	}

	// Regression: even if m.route is a non-chat route while HasActiveYubiKeyModal()
	// is true, View() must still render the active YubiKey prompt directly.
	m.route = RouteProfileTools
	renderedNonChat := m.View().Content
	if !strings.Contains(renderedNonChat, "Unlocking work") || !strings.Contains(renderedNonChat, "Touch your YubiKey") {
		t.Fatalf("expected View() to render YubiKey unlock prompt even when m.route=%q, got:\n%s", m.route, renderedNonChat)
	}
}
