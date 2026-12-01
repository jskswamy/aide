package modal_test

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/modal"
)

func TestRuntimeTab_TransferToggleAndRevertCleanup(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           "/tmp/proj",
	}
	inspect := &sessionctl.InspectResponse{
		Effective: sessionctl.InspectPolicy{Harness: "claude"},
		Available: sessionctl.InspectAvailable{
			Harnesses:            []string{"claude", "codex", "agy"},
			DefaultHarnessSwitch: "fresh",
		},
	}
	draft := modal.NewDraftState(st, inspect, nil, "/tmp")
	rt := modal.NewRuntimeModel(draft, modal.RuntimeDeps{}, tui.NewTheme())
	rt.SelectSection("harness")

	// Before switching, default header reflects "Fresh".
	viewIdle := rt.View(90, 20)
	if !strings.Contains(viewIdle, "Default on switch: Fresh") {
		t.Fatalf("idle view missing configured default:\n%s", viewIdle)
	}

	// Stage switch to codex: pre-selected mode comes from DefaultHarnessSwitch ("fresh").
	if err := draft.SetHarness("codex"); err != nil {
		t.Fatal(err)
	}
	rt.Refresh()
	if draft.EffectiveTransferMode() != "fresh" {
		t.Fatalf("EffectiveTransferMode = %q, want fresh", draft.EffectiveTransferMode())
	}

	// Press 't' to toggle to "transfer".
	rt, _ = rt.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'t'}})
	if draft.ChangeSet.TransferMode != "transfer" {
		t.Fatalf("after 't' toggle, TransferMode = %q, want transfer", draft.ChangeSet.TransferMode)
	}
	viewActive := rt.View(90, 20)
	if !strings.Contains(viewActive, "[● Transfer]") {
		t.Fatalf("active view missing [● Transfer]:\n%s", viewActive)
	}

	// Reverting back to baseline harness clears TransferMode too.
	if err := draft.SetHarness("claude"); err != nil {
		t.Fatal(err)
	}
	if draft.ChangeSet.Harness != "" || draft.ChangeSet.TransferMode != "" {
		t.Fatalf("expected Harness and TransferMode cleared on revert, got %+v", draft.ChangeSet)
	}
}
