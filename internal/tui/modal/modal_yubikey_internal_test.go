package modal

import (
	"context"
	"errors"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/convsearch"
	"github.com/jskswamy/aide/internal/tui/permchat"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	"github.com/jskswamy/aide/pkg/conversation"
)

func mustModalModel(t *testing.T, next tea.Model) Model {
	t.Helper()
	m, ok := next.(Model)
	if !ok {
		t.Fatalf("expected modal.Model, got %T", next)
	}
	return m
}

func TestModal_BackgroundYubiKeyUnlockSwitchesTabAndGuardsPasteMouse(t *testing.T) {
	t.Run("sessions async YubiKey unlock switches to Switch tab and guards paste/mouse", func(t *testing.T) {
		noColor := true
		theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
		m := NewModel(Request{
			Cols:         88,
			Rows:         24,
			InitialTab:   "permissions",
			SessionState: session.State{Profile: "work", Harness: "claude", CWD: "/work"},
		})
		cs := convsearch.New(convsearch.Config{
			Theme:              theme,
			ProfileName:        "work",
			CurrentCWD:         "/work",
			AvailableHarnesses: []string{"claude"},
			DefaultHarness:     "claude",
			Width:              80,
			Height:             20,
			AskFunc: func(_ context.Context, _, _ string, _ []conversation.Session, _ bool) (agentquery.AskResult, error) {
				return agentquery.AskResult{}, errors.New("yubikey not found: please insert token")
			},
		})
		m.sessions.convSearch = &cs
		defer m.sessions.convSearch.CloseSession()
		m.sessions.section = sessionsSecActive
		m.tabBar.SelectByID(tabIDPermissions)

		// Submit a query so convsearch is inFlight, then trigger its async AskDoneMsg.
		cs, _ = cs.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
		cs, _ = cs.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
		cs, cmd := cs.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m.sessions.convSearch = &cs
		var askDone tea.Msg
		if cmd != nil {
			if batch, ok := cmd().(tea.BatchMsg); ok {
				for _, c := range batch {
					if c == nil {
						continue
					}
					msg := c()
					if convsearch.IsAsyncMsg(msg) {
						askDone = msg
						break
					}
				}
			}
		}
		if askDone == nil {
			t.Fatal("expected async AskDoneMsg from convsearch")
		}

		// Deliver async msg while on Permissions tab with Sessions on Active section.
		next, _ := m.Update(askDone)
		m = mustModalModel(t, next)
		if !m.sessions.HasActiveYubiKeyModal() {
			t.Fatal("expected sessions YubiKey modal to be active")
		}
		if m.activeTabID() != tabIDSwitch {
			t.Fatalf("activeTabID() = %q, want %q", m.activeTabID(), tabIDSwitch)
		}
		if !m.sessions.InHistorySection() {
			t.Fatal("expected sessions section to switch to history so YubiKey modal is visible")
		}

		// Mouse events must be swallowed while child YubiKey modal is active.
		beforeTab := m.activeTabID()
		next, mouseCmd := m.Update(tea.MouseClickMsg{X: 1, Y: 1, Button: tea.MouseLeft})
		m = mustModalModel(t, next)
		if mouseCmd != nil || m.activeTabID() != beforeTab {
			t.Fatalf("expected mouse click swallowed while YubiKey modal active; tab=%q cmd=%v", m.activeTabID(), mouseCmd)
		}

		// Paste events must be forwarded to the active YubiKey child (not dropped).
		next, _ = m.Update(tea.PasteMsg{Content: "654321"})
		m = mustModalModel(t, next)
		if !m.sessions.HasActiveYubiKeyModal() {
			t.Fatal("expected YubiKey modal to stay active after paste")
		}
	})

	t.Run("ask async YubiKey unlock switches to Ask tab and forwards paste", func(t *testing.T) {
		errLocked := errors.New("store locked")
		release := make(chan struct{})
		defer close(release)

		noColor := true
		theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
		m := NewModel(Request{
			Cols:         88,
			Rows:         24,
			InitialTab:   "permissions",
			SessionState: session.State{Profile: "work", Harness: "claude", CWD: "/work"},
		})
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
		m.ask.chat = &pc
		defer m.ask.chat.CancelAndDrainYubiKey()
		m.tabBar.SelectByID(tabIDPermissions)

		// Start an ask and collect its async askDoneMsg.
		pc, _ = pc.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
		pc, cmd := pc.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m.ask.chat = &pc
		var askDone tea.Msg
		deadline := time.After(time.Second)
		if cmd != nil {
			if batch, ok := cmd().(tea.BatchMsg); ok {
				for _, c := range batch {
					if c == nil {
						continue
					}
					select {
					case <-deadline:
						t.Fatal("timed out waiting for permchat askDoneMsg")
					default:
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

		// Deliver async msg while on Permissions tab.
		next, _ := m.Update(askDone)
		m = mustModalModel(t, next)
		if !m.ask.chat.HasActiveYubiKeyModal() {
			t.Fatal("expected ask YubiKey modal to be active")
		}
		if m.activeTabID() != tabIDAsk {
			t.Fatalf("activeTabID() = %q, want %q", m.activeTabID(), tabIDAsk)
		}

		// Route an unmatched PromptMsg for the ask session -> verify paste forwards to ask.
		next, _ = m.Update(yubikey.PromptMsg{
			Prompt: yubikey.Prompt{Kind: yubikey.PromptRequestValue, PluginName: "yubikey", Prompt: "PIN", Secret: true},
		})
		m = mustModalModel(t, next)
		next, _ = m.Update(tea.PasteMsg{Content: "999999"})
		m = mustModalModel(t, next)
		if !m.activeChildHasYubiKeyModal() {
			t.Fatal("expected activeChildHasYubiKeyModal() to remain true after paste")
		}
	})
}
