package modal_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/modal"
)

func sendRuntimeKeys(m modal.RuntimeModel, keys ...tea.KeyPressMsg) modal.RuntimeModel {
	for _, k := range keys {
		m, _ = m.Update(k)
	}
	return m
}

func TestRuntimeModelGatewaysHarnessTrustEnvAndSecretRefs(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID:    "550e8400-e29b-41d4-a716-446655440000",
		Harness:          "claude",
		HarnessSessionID: "claude-sid-1",
		Gateway:          "gw-alpha",
		CWD:              "/tmp/proj",
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Available.Gateways = []sessionctl.GatewaySummary{
		{Name: "gw-alpha", Kind: "gateway", URL: "http://127.0.0.1:18111", Harnesses: []string{"claude"}, Active: true},
		{Name: "gw-beta", Kind: "gateway", URL: "http://127.0.0.1:18112", Harnesses: []string{"claude"}},
	}
	insp.Effective.TrustFiles = []sessionctl.TrustSummary{
		{Path: "/tmp/proj/.aide.yaml", Status: "untrusted"},
	}
	insp.Effective.SecretRefNames = []string{"MY_API_KEY"}

	untrustedBytes := []byte("capabilities:\n  - aws\n")
	deps := modal.RuntimeDeps{
		ListTrustReviews: func(_ context.Context) ([]modal.TrustFileReview, error) {
			return []modal.TrustFileReview{
				{
					Path:      "/tmp/proj/.aide.yaml",
					Status:    "untrusted",
					SHA256:    trust.FileHash("/tmp/proj/.aide.yaml", untrustedBytes),
					Summary:   "wants: aws capability",
					DiffLines: []string{"+ capabilities: [aws]"},
					RawBytes:  untrustedBytes,
				},
			}, nil
		},
		ListSecretStores: func() ([]string, error) { return []string{"work"}, nil },
		ListSecretKeys:   func(_ string) ([]string, error) { return []string{"api_key"}, nil },
	}

	draft := modal.NewDraftState(st, &insp, nil, "/tmp")
	th := tui.NewTheme()
	m := modal.NewRuntimeModel(draft, deps, th)
	m.SetTheme(th)

	// Run Init() commands synchronously.
	if cmd := m.Init(); cmd != nil {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, subCmd := range batch {
				if subCmd != nil {
					m, _ = m.Update(subCmd())
				}
			}
		} else {
			m, _ = m.Update(msg)
		}
	}

	overview := m.View(100, 30)
	for _, want := range []string{"Runtime Overview", "gw-alpha", "gw-beta", ".aide.yaml", "untrusted", "MY_API_KEY"} {
		if !strings.Contains(overview, want) {
			t.Fatalf("overview missing %q:\n%s", want, overview)
		}
	}

	// Toggle auto-approve via 'y'.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 'y', Text: "y"})
	if draft.ChangeSet.AutoApprove == nil || !*draft.ChangeSet.AutoApprove {
		t.Fatalf("expected AutoApprove=true, got %v", draft.ChangeSet.AutoApprove)
	}

	// Switch to Gateways section via 'g' and select gw-beta (index 3: default, none, gw-alpha, gw-beta).
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 'g', Text: "g"})
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyEnter})
	if draft.ChangeSet.Gateway != "gw-beta" {
		t.Fatalf("expected Gateway=gw-beta, got %q", draft.ChangeSet.Gateway)
	}
	if gwView := stripANSISeqs(m.View(100, 30)); !strings.Contains(gwView, "[staged] [this session only]") {
		t.Fatalf("expected explicit session scope pill on staged gateway:\n%s", gwView)
	}
	draft.ChangeSet.Scope = session.ScopeProfile
	m.Refresh()
	if gwProfileView := stripANSISeqs(m.View(100, 30)); !strings.Contains(gwProfileView, "[staged] [profile]") {
		t.Fatalf("expected explicit profile scope pill on staged gateway when ScopeProfile:\n%s", gwProfileView)
	}
	draft.ChangeSet.Scope = session.ScopeSession
	m.Refresh()
	prevGW := modal.BuildResumePreview(st, draft.ChangeSetPtr())
	if prevGW.FreshConversation || prevGW.HarnessSessionID != "claude-sid-1" {
		t.Fatalf("gateway switch broke conversation continuity: %+v", prevGW)
	}

	// Switch to Trust section via ']' -> ']' (Harnesses -> Trust) and stage trust approval.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"}, tea.KeyPressMsg{Code: ']', Text: "]"})
	if !strings.Contains(m.View(100, 30), "wants: aws capability") {
		t.Fatalf("trust view missing summary: %s", m.View(100, 30))
	}
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 't', Text: "t"})
	if len(draft.TrustApprovals) != 1 {
		t.Fatalf("expected 1 staged TrustApproval, got %d", len(draft.TrustApprovals))
	}
	if trustStagedView := stripANSISeqs(m.View(100, 30)); !strings.Contains(trustStagedView, "[APPROVED (staged)] [.aide.yaml]") {
		t.Fatalf("expected explicit .aide.yaml scope pill on staged trust approval:\n%s", trustStagedView)
	}

	// Reject provider secret in env input via 'a'.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 'a', Text: "a"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput=true during env input")
	}
	for _, r := range "ANTHROPIC_API_KEY" {
		m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyTab})
	for _, r := range "sk-bad" {
		m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(strings.ReplaceAll(stripANSISeqs(m.View(100, 30)), "\n", " "), "provider secret") {
		t.Fatalf("expected provider secret rejection error, got:\n%s", m.View(100, 30))
	}
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyEsc})

	// Enter Env/SOPS (']') and add valid SOPS secret ref via 'k'.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"}, tea.KeyPressMsg{Code: 'k', Text: "k"})
	for _, r := range "STAGING_TOK" {
		m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyTab})
	for _, r := range "work:api_key" {
		m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	ref, ok := draft.ChangeSet.SessionSecretRefs["STAGING_TOK"]
	if !ok || ref.Store != "work" || ref.Key != "api_key" {
		t.Fatalf("expected STAGING_TOK -> work:api_key, got %+v", draft.ChangeSet.SessionSecretRefs)
	}

	// Return to Overview (']') and switch to Harness section via 'H', then select codex.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"})
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 'H', Text: "H"})
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "codex" {
		m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if draft.ChangeSet.Harness != "codex" {
		t.Fatalf("expected Harness=codex, got %q", draft.ChangeSet.Harness)
	}
	if !strings.Contains(strings.ToLower(m.View(80, 24)), "transfers conversation") {
		t.Fatalf("expected transfer status in harness view: %s", m.View(80, 24))
	}
	// Toggling 't' switches to fresh conversation.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 't', Text: "t"})
	if !strings.Contains(strings.ToLower(m.View(80, 24)), "fresh conversation") {
		t.Fatalf("expected fresh conversation warning after toggling 't': %s", m.View(80, 24))
	}

	// 40x12 viewport stability.
	if out := m.View(40, 12); out == "" {
		t.Fatal("empty 40x12 view")
	}
}

func TestRuntimeModelInspectNilAndOverviewAccountingAndGatewayReset(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		Profile:       "work",
		Gateway:       "gw-alpha",
		SessionEnv: map[string]string{
			"FOO": "1",
			"BAR": "2",
		},
		SessionSecretRefs: map[string]session.SecretRef{
			"FALLBACK_TOK": {Store: "work", Key: "tok"},
			"REMOVED_TOK":  {Store: "work", Key: "old"},
		},
	}
	// Construct DraftState directly with Inspect == nil.
	draft := &modal.DraftState{
		Baseline: st,
		Inspect:  nil,
		HomeDir:  t.TempDir(),
	}
	if err := draft.SetSessionEnv("FOO", "override"); err != nil {
		t.Fatalf("SetSessionEnv(FOO): %v", err)
	}
	if err := draft.SetSessionEnv("BAZ", "3"); err != nil {
		t.Fatalf("SetSessionEnv(BAZ): %v", err)
	}
	if err := draft.UnsetSessionEnv("BAR"); err != nil {
		t.Fatalf("UnsetSessionEnv(BAR): %v", err)
	}
	if err := draft.UnsetSessionSecretRef("REMOVED_TOK"); err != nil {
		t.Fatalf("UnsetSessionSecretRef(REMOVED_TOK): %v", err)
	}

	th := tui.NewTheme()
	m := modal.NewRuntimeModel(draft, modal.RuntimeDeps{}, th)
	view := m.View(80, 24)
	if !strings.Contains(view, "Session Env (2)") {
		t.Fatalf("expected deduplicated active Session Env (2) (FOO, BAZ), got:\n%s", view)
	}
	if !strings.Contains(view, "FALLBACK_TOK") || strings.Contains(view, "REMOVED_TOK") {
		t.Fatalf("expected FALLBACK_TOK without REMOVED_TOK, got:\n%s", view)
	}

	// Re-selecting baseline gateway displays reset message instead of switched.
	insp := modal.NewInspectFromSessionState(st)
	insp.Available.Gateways = []sessionctl.GatewaySummary{
		{Name: "gw-alpha", Kind: "gateway", Harnesses: []string{"claude"}, Active: true},
		{Name: "gw-beta", Kind: "gateway", Harnesses: []string{"claude"}},
	}
	d2 := modal.NewDraftState(st, &insp, nil, t.TempDir())
	m2 := modal.NewRuntimeModel(d2, modal.RuntimeDeps{}, th)
	m2 = sendRuntimeKeys(m2, tea.KeyPressMsg{Code: 'g', Text: "g"})
	// Select gw-beta (index 3: default, none, gw-alpha, gw-beta).
	m2 = sendRuntimeKeys(m2, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(m2.View(80, 24), "Gateway switched") {
		t.Fatalf("expected Gateway switched message, got:\n%s", m2.View(80, 24))
	}
	// Re-select baseline gw-alpha (index 2).
	m2 = sendRuntimeKeys(m2, tea.KeyPressMsg{Code: tea.KeyUp}, tea.KeyPressMsg{Code: tea.KeyEnter})
	if d2.ChangeSet.Gateway != "" {
		t.Fatalf("expected ChangeSet.Gateway cleared, got %q", d2.ChangeSet.Gateway)
	}
	outReset := m2.View(80, 24)
	if !strings.Contains(outReset, "Gateway reset to baseline") {
		t.Fatalf("expected Gateway reset to baseline message, got:\n%s", outReset)
	}
}

func TestRuntimeModelColorModeSectionTabs(t *testing.T) {
	t.Parallel()
	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	st := session.State{Harness: "claude", Profile: "work"}
	insp := modal.NewInspectFromSessionState(st)
	draft := modal.NewDraftState(st, &insp, nil, t.TempDir())
	m := modal.NewRuntimeModel(draft, modal.RuntimeDeps{}, th)

	v80 := m.View(80, 24)
	assertBalancedANSI(t, "RuntimeModel 80x24", v80)
	for _, tab := range []string{"Overview", "Gateways", "Harness", "Trust", "Env/SOPS"} {
		if !strings.Contains(v80, tab) {
			t.Fatalf("80x24 color RuntimeModel missing tab %q:\n%s", tab, v80)
		}
	}

	v40 := m.View(40, 12)
	assertBalancedANSI(t, "RuntimeModel 40x12", v40)
	lines40 := strings.Split(v40, "\n")
	if len(lines40) < 3 {
		t.Fatalf("unexpected 40x12 lines: %q", v40)
	}
	if w := lipgloss.Width(lines40[0]); w > 40 {
		t.Fatalf("40x12 RuntimeModel section tabs width = %d > 40: %q", w, lines40[0])
	}
	for _, tab := range []string{"Over", "GW", "Harn", "Trust", "Env"} {
		if !strings.Contains(lines40[0], tab) {
			t.Fatalf("40x12 color RuntimeModel missing compact tab %q in %q", tab, lines40[0])
		}
	}
	if !strings.Contains(lines40[1], "Runtime Overview") {
		t.Fatalf("expected subheading on row 1 at 40x12, got %q", lines40[1])
	}
}

func TestRuntimeModel_UpdateTab_UpdateEnv_And_RemoveSelectedEnv(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		SessionEnv: map[string]string{
			"FOO": "1",
		},
		SessionSecretRefs: map[string]session.SecretRef{
			"MY_SECRET": {Store: "work", Key: "tok"},
		},
	}
	insp := modal.NewInspectFromSessionState(st)
	draft := modal.NewDraftState(st, &insp, nil, t.TempDir())
	m := modal.NewRuntimeModel(draft, modal.RuntimeDeps{}, tui.NewTheme())

	var tm modal.TabModel = m
	tm, _ = tm.UpdateTab(tea.WindowSizeMsg{Width: 90, Height: 26})
	// Navigate '[' from Overview wraps to Env/SOPS section.
	tm, _ = tm.UpdateTab(tea.KeyPressMsg{Code: '[', Text: "["})
	var ok bool
	m, ok = tm.(modal.RuntimeModel)
	if !ok {
		t.Fatalf("expected RuntimeModel, got %T", tm)
	}

	// Press 'x' on first item (FOO) and 'd' on second item (MY_SECRET).
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 'x', Text: "x"})
	if len(draft.ChangeSet.UnsetSessionEnv) != 1 || draft.ChangeSet.UnsetSessionEnv[0] != "FOO" {
		t.Fatalf("expected FOO in UnsetSessionEnv, got %v", draft.ChangeSet.UnsetSessionEnv)
	}
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if len(draft.ChangeSet.UnsetSecretRefs) != 1 || draft.ChangeSet.UnsetSecretRefs[0] != "MY_SECRET" {
		t.Fatalf("expected MY_SECRET in UnsetSecretRefs, got %v", draft.ChangeSet.UnsetSecretRefs)
	}
	if strings.Contains(m.View(90, 26), "MY_SECRET") {
		t.Fatalf("expected MY_SECRET removed from view:\n%s", m.View(90, 26))
	}
}

func TestRuntimeModel_TrustOnTheFlyHash_DefaultGateway_And_SOPSDiscovery(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	aideYAML := filepath.Join(home, "proj", ".aide.yaml")
	if err := os.MkdirAll(filepath.Dir(aideYAML), 0o755); err != nil {
		t.Fatal(err)
	}
	yamlContent := strings.Join([]string{
		"capabilities:",
		"  - aws",
		"  - docker",
		"sandbox:",
		"  network:",
		"    mode: outbound",
		"mcp_servers:",
		"  - context7",
	}, "\n") + "\n"
	if err := os.WriteFile(aideYAML, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           filepath.Dir(aideYAML),
	}
	insp := modal.NewInspectFromSessionState(st)
	// Deliberately provide only Path & Status (empty SHA256 & RawBytes) to test on-the-fly computation!
	insp.Effective.TrustFiles = []sessionctl.TrustSummary{
		{Path: aideYAML, Status: "untrusted"},
	}

	deps := modal.RuntimeDeps{
		ListSecretStores: func() ([]string, error) { return []string{"default", "work"}, nil },
		ListSecretKeys: func(store string) ([]string, error) {
			if store == "default" {
				return []string{"anthropic_token"}, nil
			}
			return []string{"corp_key"}, nil
		},
	}

	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewRuntimeModel(draft, deps, tui.NewTheme())
	if cmd := m.Init(); cmd != nil {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub != nil {
					m, _ = m.Update(sub())
				}
			}
		} else {
			m, _ = m.Update(msg)
		}
	}

	// Overview shows tilde-collapsed trust path, 2 stores, and interactive rows.
	ov := m.View(100, 24)
	for _, want := range []string{"~/proj/.aide.yaml", "2 stores (default, work)", "Requests: capabilities"} {
		if !strings.Contains(ov, want) {
			t.Fatalf("Overview missing %q:\n%s", want, ov)
		}
	}

	// Gateways with empty Baseline.Gateway shows default [x].
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 'g', Text: "g"})
	gwView := stripANSISeqs(m.View(100, 24))
	if !strings.Contains(gwView, "[x] default") || !strings.Contains(gwView, "[profile]") {
		t.Fatalf("expected default gateway checked when Baseline.Gateway is empty:\n%s", gwView)
	}
	// Quick-jump keys y/g/H/t must NOT hijack when in Gateways ('g' goes to top of FilterList, not switching section).
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 't', Text: "t"})
	if !strings.Contains(m.View(100, 24), "select gateway") {
		t.Fatalf("'t' in Gateways should not jump to Trust:\n%s", m.View(100, 24))
	}

	// Jump to Trust via ']' -> ']' and verify full card (more than 4 file lines!) + on-the-fly SHA256 approval.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"}, tea.KeyPressMsg{Code: ']', Text: "]"})
	trustView := stripANSISeqs(m.View(100, 26))
	for _, want := range []string{
		"~/proj/.aide.yaml [UNTRUSTED]",
		"Why untrusted:",
		"Requests: capabilities, mcp_servers, sandbox",
		"context7",
		"Approve & Trust .aide.yaml",
	} {
		if !strings.Contains(trustView, want) {
			t.Fatalf("Trust card missing %q:\n%s", want, trustView)
		}
	}
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	ap, ok := draft.TrustApprovals[aideYAML]
	if !ok || ap.SHA256 == "" || len(ap.Contents) == 0 {
		t.Fatalf("expected on-the-fly TrustApproval with SHA256 & Contents, got %+v (ok=%v)", ap, ok)
	}
	if wantHash := trust.FileHash(aideYAML, []byte(yamlContent)); ap.SHA256 != wantHash {
		// On macOS /var -> /private/var canonical path may differ, so also check canonical.
		if can, err := trust.CanonicalPath(aideYAML); err != nil || ap.SHA256 != trust.FileHash(can, []byte(yamlContent)) {
			t.Fatalf("TrustApproval SHA256 = %q, want %q", ap.SHA256, wantHash)
		}
	}

	// Move to Env/SOPS via ']' and verify discovered SOPS items appear & toggle with Enter.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"})
	envView := stripANSISeqs(m.View(100, 24))
	if !strings.Contains(envView, "default:anthropic_token -> ANTHROPIC_TOKEN") {
		t.Fatalf("expected discovered SOPS entry in Env/SOPS:\n%s", envView)
	}
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	ref, ok := draft.ChangeSet.SessionSecretRefs["ANTHROPIC_TOKEN"]
	if !ok || ref.Store != "default" || ref.Key != "anthropic_token" {
		t.Fatalf("expected ANTHROPIC_TOKEN -> default:anthropic_token staged, got %+v", draft.ChangeSet.SessionSecretRefs)
	}
	if afterEnv := stripANSISeqs(m.View(100, 24)); !strings.Contains(afterEnv, "[x] default:anthropic_token -> ANTHROPIC_TOKEN") ||
		!strings.Contains(afterEnv, "[SOPS staged] [this session only]") {
		t.Fatalf("expected checked SOPS entry + explicit session scope after Enter:\n%s", afterEnv)
	}
}

func TestRuntimeModelOverhaul_UnclippedOverviewAndDetailCardAndTrustDivider(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		Gateway:       "gw-alpha",
		CWD:           "/tmp/proj",
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Available.Gateways = []sessionctl.GatewaySummary{
		{Name: "gw-alpha", Kind: "gateway", Harnesses: []string{"claude"}, Active: true},
	}
	insp.Effective.TrustFiles = []sessionctl.TrustSummary{
		{Path: "/tmp/proj/.aide.yaml", Status: "untrusted"},
	}
	deps := modal.RuntimeDeps{
		ListSecretStores: func() ([]string, error) {
			return []string{"default", "personal", "staging", "work"}, nil
		},
		ListSecretKeys: func(_ string) ([]string, error) { return nil, nil },
	}
	draft := modal.NewDraftState(st, &insp, nil, "/tmp")

	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	m := modal.NewRuntimeModel(draft, deps, th)
	if cmd := m.Init(); cmd != nil {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub != nil {
					m, _ = m.Update(sub())
				}
			}
		} else {
			m, _ = m.Update(msg)
		}
	}

	ov70 := m.View(70, 20)
	assertBalancedANSI(t, "RuntimeModel 70x20", ov70)
	for _, want := range []string{"[Enter/y: toggle]", "[Enter/e: manage]", "--dangerously-skip-permissions", "▎ "} {
		if !strings.Contains(ov70, want) {
			t.Fatalf("70x20 overview missing %q:\n%s", want, ov70)
		}
	}

	// Move overview cursor to row 4 (Env/SOPS) -> detail card shows full store list.
	m = sendRuntimeKeys(m,
		tea.KeyPressMsg{Code: tea.KeyDown},
		tea.KeyPressMsg{Code: tea.KeyDown},
		tea.KeyPressMsg{Code: tea.KeyDown},
		tea.KeyPressMsg{Code: tea.KeyDown},
	)
	ovRow4 := m.View(70, 20)
	if !strings.Contains(ovRow4, "default, personal, staging, work") {
		t.Fatalf("expected full SOPS store list in row 4 detail card:\n%s", ovRow4)
	}

	// Trust section shows divider between trust list and card.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 't', Text: "t"})
	trustView := m.View(70, 20)
	if !strings.Contains(trustView, strings.Repeat("─", 40)) {
		t.Fatalf("expected horizontal divider in Trust section:\n%s", trustView)
	}
}

func TestRuntimeModel_PasteRoutesToActiveFilterBar(t *testing.T) {
	t.Parallel()
	st := session.State{Harness: "claude", Gateway: "gw-alpha", CWD: "/tmp/proj"}
	insp := modal.NewInspectFromSessionState(st)
	insp.Available.Gateways = []sessionctl.GatewaySummary{
		{Name: "gw-alpha"},
		{Name: "gw-beta"},
	}
	draft := modal.NewDraftState(st, &insp, nil, t.TempDir())
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	m := modal.NewRuntimeModel(draft, modal.RuntimeDeps{}, th)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	// Switch to Gateways section.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 'g', Text: "g"})

	// When not filtering, PasteMsg is ignored cleanly.
	m, _ = m.Update(tea.PasteMsg{Content: "beta"})
	if m.IsCapturingInput() {
		t.Fatal("PasteMsg must not activate input capture when not filtering")
	}

	// Activate filter bar with '/', paste "beta", and verify list narrows to gw-beta.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput=true while filtering Gateways")
	}
	m, _ = m.Update(tea.PasteMsg{Content: "beta"})
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	gwView := stripANSISeqs(m.View(80, 24))
	if !strings.Contains(gwView, "filter: beta") || !strings.Contains(gwView, "gw-beta") || strings.Contains(gwView, "gw-alpha") {
		t.Fatalf("expected pasted filter 'beta' to narrow Gateways list:\n%s", gwView)
	}
}

func TestRuntimeModel_TrustCardSanitizesUntrustedAideYAML(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	aidePath := filepath.Join(dir, ".aide.yaml")
	malicious := strings.Join([]string{
		"profile: default\rfake-overwrite",
		"extra_writable:",
		"  - /tmp/\x1b[8mhidden-secret\x1b[0m",
		"  - \x1b]8;;https://evil.example\x1b\\click\x1b]8;;\x1b\\",
		"  - \x1b_Gi=1,a=q\x1b\\kitty-apc",
	}, "\n") + "\n"
	if err := os.WriteFile(aidePath, []byte(malicious), 0o600); err != nil {
		t.Fatalf("write .aide.yaml: %v", err)
	}

	st := session.State{Harness: "claude", CWD: dir}
	insp := modal.NewInspectFromSessionState(st)
	draft := modal.NewDraftState(st, &insp, nil, dir)

	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	m := modal.NewRuntimeModel(draft, modal.RuntimeDeps{
		ListTrustReviews: func(_ context.Context) ([]modal.TrustFileReview, error) {
			return []modal.TrustFileReview{
				{
					Path:     aidePath,
					Status:   "untrusted",
					Summary:  "Requests: \rspoof \x1b[8mconceal \x1b]8;;https://evil\x1b\\link\x1b]8;;\x1b\\ \x1b_Gi=1,a=q\x1b\\",
					RawBytes: []byte(malicious),
				},
			}, nil
		},
	}, th)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 90, Height: 26})
	if cmd := m.Init(); cmd != nil {
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub != nil {
					m, _ = m.Update(sub())
				}
			}
		} else {
			m, _ = m.Update(msg)
		}
	}

	// Switch to Trust section and render the trust review card.
	m = sendRuntimeKeys(m, tea.KeyPressMsg{Code: 't', Text: "t"})
	view := m.View(90, 26)
	for _, forbidden := range []string{"\r", "\x1b[8m", "\x1b]8;", "\x1b_"} {
		if strings.Contains(view, forbidden) {
			t.Fatalf("trust card leaked forbidden sequence %q in output:\n%q", forbidden, view)
		}
	}
	if !strings.Contains(view, "kitty-apc") {
		t.Fatalf("expected sanitized content to remain visible in trust card:\n%s", view)
	}
}

func TestRuntimeModel_AutoApproveOnNeverUsesStatusOKGreen(t *testing.T) {
	t.Parallel()
	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	st := session.State{
		Harness: "claude",
		Profile: "work",
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.AutoApprove = true
	draft := modal.NewDraftState(st, &insp, nil, t.TempDir())
	m := modal.NewRuntimeModel(draft, modal.RuntimeDeps{}, th)

	// Move cursor off row 0 so labelStyle & valStyle both render row 0 cleanly,
	// AND check with cursor on row 0 as well.
	for _, cursorDown := range []bool{false, true} {
		cur := m
		if cursorDown {
			cur = sendRuntimeKeys(cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
		}
		raw := cur.View(100, 26)
		var yoloLine string
		for _, line := range strings.Split(raw, "\n") {
			if strings.Contains(stripANSISeqs(line), "Auto-approve (--auto-approve):") {
				yoloLine = line
				break
			}
		}
		if yoloLine == "" {
			t.Fatalf("missing Auto-approve (--auto-approve) line:\n%s", raw)
		}
		if strings.Contains(yoloLine, "\x1b[38;5;2m") || strings.Contains(yoloLine, "\x1b[1;38;5;2m") || strings.Contains(yoloLine, "\x1b[32m") {
			t.Fatalf("Auto-approve (--auto-approve): on must NOT render with StatusOK green (cursorDown=%v):\n%q", cursorDown, yoloLine)
		}
		if !strings.Contains(yoloLine, "\x1b[38;5;3m") && !strings.Contains(yoloLine, "\x1b[1;38;5;3m") && !strings.Contains(yoloLine, "\x1b[33m") {
			t.Fatalf("Auto-approve (--auto-approve): on should render with StatusWarn amber/yellow (cursorDown=%v):\n%q", cursorDown, yoloLine)
		}
	}
}
