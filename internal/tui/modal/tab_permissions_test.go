package modal_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/modal"
)

func sendKeys(m modal.PermissionsModel, keys ...tea.KeyPressMsg) modal.PermissionsModel {
	for _, k := range keys {
		m, _ = m.Update(k)
	}
	return m
}

func TestPermissionsModelInteractionsAndSecurity(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
		WithCaps:      []string{"python"},
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.NeverAllow = []string{filepath.Join(home, ".ssh")}
	draft := modal.NewDraftState(st, &insp, nil, home)
	th := tui.NewTheme()

	m := modal.NewPermissionsModel(draft, capability.Builtins(), th)
	_ = m.Init()
	m.SetTheme(th)

	// View at 40x12 must not panic and must contain key sections.
	small := m.View(40, 12)
	if !strings.Contains(small, "Tools & Folders") || !strings.Contains(small, "Scope") {
		t.Fatalf("unexpected 40x12 view: %q", small)
	}

	// Cycle scope to .aide.yaml (project) via 's'.
	m = sendKeys(m, tea.KeyPressMsg{Code: 's', Text: "s"})
	if draft.EffectiveScope() != session.ScopeProject {
		t.Fatalf("Scope = %q, want project", draft.EffectiveScope())
	}

	// Filter for 'k8s' and toggle it on.
	m = sendKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput=true during capability filter")
	}
	for _, r := range "k8s" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if !draft.IsCapabilityEffective("k8s") {
		t.Fatal("expected k8s toggled active")
	}

	// Switch to Paths section via ']'.
	m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"})
	// Try adding NeverAllow path -> refused inline.
	m = sendKeys(m, tea.KeyPressMsg{Code: 'a', Text: "a"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput=true during path add")
	}
	for _, r := range "~/.ssh/id_ed25519" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(m.View(80, 24), "never_allow") {
		t.Fatalf("expected never_allow error in view: %q", m.View(80, 24))
	}
	// Cancel and add valid writable path.
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEsc}, tea.KeyPressMsg{Code: 'w', Text: "w"})
	for _, r := range filepath.Join(home, "extra-rw") {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(draft.ChangeSet.ExtraWritable) != 1 || len(draft.DirectoryGrants) != 1 {
		t.Fatalf("expected writable path + grant intent, paths=%v grants=%v", draft.ChangeSet.ExtraWritable, draft.DirectoryGrants)
	}

	// Switch to Guards section via ']' and attempt to toggle always guard aide-control.
	m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"})
	m = sendKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "aide-control" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if len(draft.ChangeSet.Unguard) != 0 {
		t.Fatalf("aide-control must not be unguarded: %v", draft.ChangeSet.Unguard)
	}
	if !strings.Contains(m.View(80, 24), "always-on") {
		t.Fatalf("expected always-on refusal banner: %q", m.View(80, 24))
	}

	// Filter for multiplexer (default guard) and toggle it.
	m = sendKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEsc}, tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "multiplexer" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if len(draft.ChangeSet.Unguard) != 1 || draft.ChangeSet.Unguard[0] != "multiplexer" {
		t.Fatalf("expected multiplexer in Unguard, got %v", draft.ChangeSet.Unguard)
	}

	// Switch to Network section via ']'.
	m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"})
	m = sendKeys(m, tea.KeyPressMsg{Code: 'm', Text: "m"})
	if draft.EffectiveNetworkMode() != "unrestricted" {
		t.Fatalf("network mode = %q, want unrestricted", draft.EffectiveNetworkMode())
	}

	// Invalid port 0 rejected; valid port 5432 accepted.
	m = sendKeys(m, tea.KeyPressMsg{Code: 'p', Text: "p"})
	m = sendKeys(m, tea.KeyPressMsg{Code: '0', Text: "0"}, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(m.View(80, 24), "65535") {
		t.Fatalf("expected port range validation error: %q", m.View(80, 24))
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEsc}, tea.KeyPressMsg{Code: 'p', Text: "p"})
	for _, r := range "5432" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(draft.ChangeSet.AllowPorts) != 1 || draft.ChangeSet.AllowPorts[0] != 5432 {
		t.Fatalf("AllowPorts = %v, want [5432]", draft.ChangeSet.AllowPorts)
	}

	// Verify 40x12 rendering works on every section.
	for range 4 {
		if out := m.View(40, 12); out == "" {
			t.Fatal("empty 40x12 view")
		}
		m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"})
	}
}

func TestPermissionsModelVariantValidation(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
		WithCaps:      []string{"python"},
	}
	insp := modal.NewInspectFromSessionState(st)
	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())

	// Filter to python, confirm filter, press 'v' for variant input.
	m = sendKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "python" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: 'v', Text: "v"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput=true for variants")
	}

	// Unknown variant rejected inline, listing valid variants, keeping focus.
	for _, r := range "bogus" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.IsCapturingInput() {
		t.Fatal("expected focus kept on invalid variant")
	}
	view := strings.ReplaceAll(m.View(80, 24), "\n", " ")
	if !strings.Contains(view, "unknown variant") || !strings.Contains(view, "uv") {
		t.Fatalf("expected inline error listing valid variants, got:\n%s", view)
	}
	if len(draft.ChangeSet.Variants["python"]) != 0 {
		t.Fatalf("bogus variant leaked into ChangeSet: %v", draft.ChangeSet.Variants)
	}

	// Cancel, re-open, enter valid variant 'uv'.
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEsc}, tea.KeyPressMsg{Code: 'v', Text: "v"})
	for _, r := range "uv" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := draft.ChangeSet.Variants["python"]; len(got) != 1 || got[0] != "uv" {
		t.Fatalf("expected Variants[python]=[uv], got %v", draft.ChangeSet.Variants)
	}

	// Empty input clears variants cleanly.
	m = sendKeys(m, tea.KeyPressMsg{Code: 'v', Text: "v"}, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.IsCapturingInput() {
		t.Fatal("expected focus released after empty variant submit")
	}
	if len(draft.ChangeSet.Variants) != 0 {
		t.Fatalf("expected empty variant input to clear Variants, got %v", draft.ChangeSet.Variants)
	}
}

func TestPermissionsModelColorModeSectionTabs(t *testing.T) {
	t.Parallel()
	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	st := session.State{Harness: "claude", CWD: t.TempDir()}
	insp := modal.NewInspectFromSessionState(st)
	draft := modal.NewDraftState(st, &insp, nil, t.TempDir())
	m := modal.NewPermissionsModel(draft, capability.Builtins(), th)

	for _, dims := range [][2]int{{40, 12}, {80, 24}} {
		out := m.View(dims[0], dims[1])
		assertBalancedANSI(t, "PermissionsModel", out)
		lines := strings.Split(out, "\n")
		if len(lines) < 3 {
			t.Fatalf("unexpected lines at %dx%d: %q", dims[0], dims[1], out)
		}
		if w := lipgloss.Width(lines[0]); w > dims[0] {
			t.Fatalf("section tabs width %d > %d: %q", w, dims[0], lines[0])
		}
		for _, tab := range []string{"Caps", "Paths", "Guards", "Network"} {
			if !strings.Contains(lines[0], tab) {
				t.Fatalf("color PermissionsModel %dx%d missing tab %q in %q", dims[0], dims[1], tab, lines[0])
			}
		}
	}
}

func assertBalancedANSI(t *testing.T, label, s string) {
	t.Helper()
	for lineIdx, line := range strings.Split(s, "\n") {
		inSGR := false
		for i := 0; i < len(line); {
			if line[i] != '\x1b' {
				i++
				continue
			}
			if i+1 >= len(line) || line[i+1] != '[' {
				t.Fatalf("%s line %d: invalid ESC in %q", label, lineIdx, line)
			}
			j := i + 2
			for j < len(line) && line[j] >= 0x20 && line[j] <= 0x3F {
				j++
			}
			if j >= len(line) || line[j] < 0x40 || line[j] > 0x7E {
				t.Fatalf("%s line %d: unterminated CSI in %q", label, lineIdx, line)
			}
			if line[j] == 'm' {
				params := line[i+2 : j]
				inSGR = params != "" && params != "0"
			}
			i = j + 1
		}
		if inSGR {
			t.Fatalf("%s line %d: missing \\x1b[0m in %q", label, lineIdx, line)
		}
	}
}

func TestPermissionsModelLongPathsPreserveTail(t *testing.T) {
	t.Parallel()
	home := "/Users/alice/test-home"
	longPrefix := "/var/folders/ab/cdefghijklmnopqrstuvwxyz012345/T/TestTier1_F28_Tab1DisplaysReadableWritableDeniedPathsAndGuards123456789/001"
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.ReadablePaths = []string{longPrefix + "/ro-docs", filepath.Join(home, "home-docs")}
	insp.Effective.WritablePaths = []string{longPrefix + "/rw-build"}
	insp.Effective.DeniedPaths = []string{longPrefix + "/secret-bin"}

	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())
	m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"})

	out := m.View(88, 24)
	for _, want := range []string{"ro-docs", "~/home-docs", "rw-build", "secret-bin"} {
		if !strings.Contains(out, want) {
			t.Fatalf("Tab 1 Paths view missing %q in:\n%s", want, out)
		}
	}
}

func TestPermissionsModel_UpdateTab_RemovePath_NeverAllow_And_RemovePort(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	rwDir := filepath.Join(home, "rw-custom")
	neverDir := filepath.Join(home, ".ssh")
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
		ExtraWritable: []string{rwDir},
		AllowPorts:    []int{8443},
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.NeverAllow = []string{neverDir}
	insp.Effective.AllowPorts = []int{443, 8443}
	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())

	// Exercise UpdateTab polymorphism & WindowSizeMsg.
	var tm modal.TabModel = m
	tm, _ = tm.UpdateTab(tea.WindowSizeMsg{Width: 90, Height: 26})
	tm, _ = tm.UpdateTab(tea.KeyPressMsg{Code: ']', Text: "]"}) // Paths section
	var ok bool
	m, ok = tm.(modal.PermissionsModel)
	if !ok {
		t.Fatalf("expected PermissionsModel, got %T", tm)
	}

	// 1. Add deny path via 'x'.
	m = sendKeys(m, tea.KeyPressMsg{Code: 'x', Text: "x"})
	for _, r := range filepath.Join(home, "deny-dir") {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(draft.ChangeSet.ExtraDenied) != 1 {
		t.Fatalf("expected ExtraDenied populated, got %v", draft.ChangeSet.ExtraDenied)
	}

	// 2. Selecting a never_allow path and pressing 'd' surfaces protected error.
	m = sendKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range ".ssh" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !strings.Contains(m.View(90, 26), "protected by never_allow") {
		t.Fatalf("expected protected by never_allow error:\n%s", m.View(90, 26))
	}

	// 3. Selecting rw-custom and pressing Backspace demotes it to denied.
	m = sendKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"}, tea.KeyPressMsg{Code: tea.KeyEsc}, tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "rw-custom" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter}, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if len(draft.ChangeSet.ExtraDenied) < 2 {
		t.Fatalf("expected rw-custom demoted to ExtraDenied, got %v", draft.ChangeSet.ExtraDenied)
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"}, tea.KeyPressMsg{Code: tea.KeyEsc})

	// 4. Switch to Network section (']', ']'): removing baseline port 443 refuses, removing staged port succeeds.
	m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"}, tea.KeyPressMsg{Code: ']', Text: "]"})
	m = sendKeys(m, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !strings.Contains(m.View(90, 26), "baseline config") {
		t.Fatalf("expected baseline config error on inherited port:\n%s", m.View(90, 26))
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: 'p', Text: "p"})
	for _, r := range "9000" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyDelete})
	_ = m.View(90, 26)
	for _, p := range draft.ChangeSet.AllowPorts {
		if p == 9000 {
			t.Errorf("expected staged port 9000 removed, AllowPorts=%v", draft.ChangeSet.AllowPorts)
		}
	}
}

func TestPermissionsModel_NeverAllowProjectRootTemplate(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	projRoot := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           projRoot,
		ProjectRoot:   projRoot,
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.NeverAllow = []string{"{{ .project_root }}/topsecret"}
	draft := modal.NewDraftState(st, &insp, nil, home)

	if err := draft.AddPath(modal.PathKindWrite, filepath.Join(projRoot, "topsecret")); err == nil {
		t.Fatal("DraftState.AddPath should reject {{ .project_root }}/topsecret")
	}

	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())
	m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"}, tea.KeyPressMsg{Code: 'w', Text: "w"})
	for _, r := range filepath.Join(projRoot, "topsecret", "file.txt") {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(m.View(80, 24), "never_allow") {
		t.Fatalf("expected inline never_allow rejection for {{ .project_root }}/topsecret, got:\n%s", m.View(80, 24))
	}
	if len(draft.ChangeSet.ExtraWritable) != 0 {
		t.Fatalf("blocked project_root path leaked into ExtraWritable: %v", draft.ChangeSet.ExtraWritable)
	}
}

func TestPermissionsModel_NeverAllowRuntimeDirTemplate(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	projRoot := t.TempDir()
	rtDir := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           projRoot,
		ProjectRoot:   projRoot,
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.NeverAllow = []string{"{{ .runtime_dir }}/tok"}
	draft := modal.NewDraftState(st, &insp, nil, home)
	draft.RuntimeDir = rtDir

	if err := draft.AddPath(modal.PathKindWrite, filepath.Join(rtDir, "tok")); err == nil {
		t.Fatal("DraftState.AddPath should reject {{ .runtime_dir }}/tok")
	}

	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())
	m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"}, tea.KeyPressMsg{Code: 'w', Text: "w"})
	for _, r := range filepath.Join(rtDir, "tok", "secret") {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(m.View(80, 24), "never_allow") {
		t.Fatalf("expected inline never_allow rejection for {{ .runtime_dir }}/tok, got:\n%s", m.View(80, 24))
	}
	if len(draft.ChangeSet.ExtraWritable) != 0 {
		t.Fatalf("blocked runtime_dir path leaked into ExtraWritable: %v", draft.ChangeSet.ExtraWritable)
	}

	// Verify NewModel forwards Deps.RuntimeDir into DraftState and ScanEPERMWithVars.
	var out bytes.Buffer
	full := modal.NewModel(modal.Request{
		PlainBackdrop: "open " + filepath.Join(rtDir, "tok") + ": EPERM",
		Cols:          80,
		Rows:          24,
		SessionState:  st,
		Output:        &out,
		Deps: modal.Deps{
			Inspect:    &insp,
			HomeDir:    home,
			RuntimeDir: rtDir,
		},
	})
	if got := full.Draft().RuntimeDir; got != rtDir {
		t.Fatalf("NewModel Draft().RuntimeDir = %q, want %q", got, rtDir)
	}
	if err := full.Draft().AddPath(modal.PathKindRead, filepath.Join(rtDir, "tok")); err == nil {
		t.Fatal("full.Draft().AddPath should reject {{ .runtime_dir }}/tok")
	}
	updated, _ := full.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if fm, ok := updated.(modal.Model); ok && len(fm.Draft().ChangeSet.ExtraReadable) != 0 {
		t.Fatalf("Tab quick-stage leaked blocked runtime_dir path: %v", fm.Draft().ChangeSet.ExtraReadable)
	}
	_ = lipgloss.Width(full.View().Content)
}

func TestPermissionsModel_CapsDetailWrappedWithoutTruncation(t *testing.T) {
	t.Parallel()
	st := session.State{Harness: "claude", CWD: t.TempDir()}
	insp := modal.NewInspectFromSessionState(st)
	insp.Available.Capabilities = nil
	draft := modal.NewDraftState(st, &insp, nil, t.TempDir())
	reg := map[string]capability.Capability{
		"custom-cap": {
			Name:        "custom-cap",
			Description: "Distributed graph issue tracker for AI agents, powered by local embedded database storage.",
		},
	}
	m := modal.NewPermissionsModel(draft, reg, tui.NewTheme())
	view := m.View(70, 16)
	if !strings.Contains(view, "embedded database storage.") {
		t.Fatalf("expected wrapped 2-line capability detail without truncation in view:\n%s", view)
	}
}

func TestPermissionsModel_GuardsOrderDescriptionBoxAndNetworkPicker(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{Harness: "claude", CWD: home}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.AllowPorts = []int{443, 8443}
	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())

	// Switch to Guards via ']', ']': configurable guards appear first, [always, locked] last, and 2-line desc renders.
	m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"}, tea.KeyPressMsg{Code: ']', Text: "]"})
	guardView := m.View(88, 22)
	// First item should be a default guard (aide-secrets) and NOT base/always.
	idxDefault := strings.Index(guardView, "aide-secrets")
	idxAlways := strings.Index(guardView, "[always, locked]")
	if idxDefault < 0 || idxAlways < 0 || idxDefault > idxAlways {
		t.Fatalf("expected configurable guard before [always, locked] in Guards view:\n%s", guardView)
	}
	// Description box should render aide-secrets description below the list (not inline on the row).
	if !strings.Contains(guardView, "Blocks access to aide's encrypted secrets") {
		t.Fatalf("expected 2-line guard description box in Guards view:\n%s", guardView)
	}

	// Switch to Network via 'l' (consistent section navigation, no h/l hijack!).
	m = sendKeys(m, tea.KeyPressMsg{Code: 'l', Text: "l"})
	if !m.InNetworkSection() {
		t.Fatal("expected 'l' from Guards to enter Network section")
	}
	netOut := m.View(88, 22)
	plainNetOut := stripANSISeqs(netOut)
	for _, want := range []string{
		"(•) Outbound (filtered)",
		"( ) Unrestricted",
		"( ) Offline (none)",
		"Allowed Outbound Ports",
		"443",
		"[baseline]",
	} {
		if !strings.Contains(plainNetOut, want) {
			t.Fatalf("Network outbound view missing %q:\n%s", want, plainNetOut)
		}
	}

	// 'h' in Network switches back to Guards (not hijacked!), and 'l' returns to Network.
	m = sendKeys(m, tea.KeyPressMsg{Code: 'h', Text: "h"})
	if m.InNetworkSection() {
		t.Fatal("expected 'h' in Network to leave Network section")
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: 'l', Text: "l"})
	if !m.InNetworkSection() {
		t.Fatal("expected 'l' to return to Network section")
	}

	// Select Unrestricted via Down+Enter -> shows unrestricted info line.
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyEnter})
	if draft.EffectiveNetworkMode() != "unrestricted" {
		t.Fatalf("expected unrestricted mode, got %q", draft.EffectiveNetworkMode())
	}
	if v := m.View(88, 22); !strings.Contains(v, "All outbound and inbound ports are permitted") {
		t.Fatalf("expected unrestricted info line:\n%s", v)
	}

	// Select Offline (none) via Down+Enter -> shows offline info line.
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyEnter})
	if draft.EffectiveNetworkMode() != "none" {
		t.Fatalf("expected none mode, got %q", draft.EffectiveNetworkMode())
	}
	if v := m.View(88, 22); !strings.Contains(v, "All external network traffic is blocked") {
		t.Fatalf("expected none info line:\n%s", v)
	}
}

func TestPermissionsModel_ControlPlaneAndGuardFeedback(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	projRoot := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           projRoot,
		ProjectRoot:   projRoot,
	}
	insp := modal.NewInspectFromSessionState(st)
	draft := modal.NewDraftState(st, &insp, nil, home)

	// DraftState.AddPath rejects control-plane paths directly.
	if err := draft.AddPath(modal.PathKindWrite, "~/.config/aide/config.yaml"); err == nil || !strings.Contains(err.Error(), "aide-control") {
		t.Fatalf("DraftState.AddPath(~/.config/aide/config.yaml) = %v, want aide-control error", err)
	}
	if err := draft.AddPath(modal.PathKindRead, "~/.local/state/aide"); err == nil || !strings.Contains(err.Error(), "aide-control") {
		t.Fatalf("DraftState.AddPath(~/.local/state/aide) = %v, want aide-control error", err)
	}

	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())
	// Switch to Paths section via ']'.
	m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"})

	// 1. Adding ~/.config/aide/config.yaml as writable shows immediate aide-control banner and keeps input focused.
	m = sendKeys(m, tea.KeyPressMsg{Code: 'w', Text: "w"})
	for _, r := range "~/.config/aide/config.yaml" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.IsCapturingInput() {
		t.Fatal("expected input to remain focused after aide-control rejection")
	}
	view := strings.ReplaceAll(m.View(90, 24), "\n", " ")
	if !strings.Contains(view, "aide-control") || !strings.Contains(view, "aide config") {
		t.Fatalf("expected aide-control explanation in view, got:\n%s", view)
	}
	if len(draft.ChangeSet.ExtraWritable) != 0 {
		t.Fatalf("control-plane path leaked into ExtraWritable: %v", draft.ChangeSet.ExtraWritable)
	}

	// 2. Cancel, then add <project>/.git/hooks as writable -> succeeds and shows project-secrets guard warning.
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEsc}, tea.KeyPressMsg{Code: 'w', Text: "w"})
	for _, r := range filepath.Join(projRoot, ".git", "hooks") {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	viewWarn := strings.ReplaceAll(m.View(90, 24), "\n", " ")
	if !strings.Contains(viewWarn, "project-secrets") || !strings.Contains(viewWarn, ".git/hooks") {
		t.Fatalf("expected project-secrets guard warning in view, got:\n%s", viewWarn)
	}

	// 3. Add ~/.config/aide as readable -> succeeds and shows already-readable notice.
	m = sendKeys(m, tea.KeyPressMsg{Code: 'a', Text: "a"})
	for _, r := range "~/.config/aide" {
		m = sendKeys(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	viewRead := strings.ReplaceAll(m.View(90, 24), "\n", " ")
	if !strings.Contains(viewRead, "already readable by default") {
		t.Fatalf("expected already-readable notice in view, got:\n%s", viewRead)
	}
}

func TestPermissionsModelOverhaul_OneLineHeaderAndCapGrantsLine2(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	reg := map[string]capability.Capability{
		"custom-grant": {
			Name:        "custom-grant",
			Description: "Short desc",
			Writable:    []string{filepath.Join(home, "rw-dir")},
			Readable:    []string{filepath.Join(home, "ro-dir")},
			EnvAllow:    []string{"MY_TOKEN"},
		},
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Available.Capabilities = nil
	draft := modal.NewDraftState(st, &insp, nil, home)

	noColor := false
	thColor := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	m := modal.NewPermissionsModel(draft, reg, thColor)
	out80 := m.View(80, 24)
	assertBalancedANSI(t, "PermissionsModel 80x24", out80)
	lines80 := strings.Split(stripANSISeqs(out80), "\n")
	if !strings.Contains(lines80[0], "Caps") {
		t.Fatalf("expected section tabs on row 0 at 80 cols, got %q", lines80[0])
	}
	if !strings.Contains(lines80[1], "Tools & Folders") {
		t.Fatalf("expected subheading on row 1 at 80 cols, got %q", lines80[1])
	}
	if !strings.Contains(lines80[2], "Scope (s):") {
		t.Fatalf("expected explicit Scope (s): bar on row 2 at 80 cols, got %q", lines80[2])
	}
	if !strings.Contains(out80, "[High Access]") {
		t.Fatalf("expected [High Access] indicator on custom writable-outside-project cap:\n%s", out80)
	}
	if !strings.Contains(out80, "rw: ~/rw-dir") || !strings.Contains(out80, "ro: ~/ro-dir") || !strings.Contains(out80, "env: MY_TOKEN") {
		t.Fatalf("expected capability grants summary on detail line 2:\n%s", out80)
	}

	// Narrow (50 cols) keeps clean separate rows for section tabs, subheading, and scope.
	out50 := m.View(50, 14)
	lines50 := strings.Split(stripANSISeqs(out50), "\n")
	if !strings.Contains(lines50[0], "Caps") || !strings.Contains(lines50[1], "Tools & Folders") || !strings.Contains(lines50[2], "Scope (s):") {
		t.Fatalf("expected Section -> Subheading -> Scope rows at 50 cols:\n%s", out50)
	}
}

func TestPermissionsModel_InheritedLocalServicesAllowSummary(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	reg := capability.MergedRegistry(map[string]capability.Capability{
		"a-my-pg": {
			Name:        "a-my-pg",
			Description: "Local Postgres dev",
			Extends:     "local-services",
			EnvAllow:    []string{"PGHOST"},
		},
	})
	insp := modal.NewInspectFromSessionState(st)
	insp.Available.Capabilities = nil
	draft := modal.NewDraftState(st, &insp, nil, home)

	noColor := false
	thColor := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	m := modal.NewPermissionsModel(draft, reg, thColor)
	out := stripANSISeqs(m.View(120, 28))
	if !strings.Contains(out, "allow: ipc-sysv-shm") {
		t.Errorf("expected inherited allow rules in Quick Menu detail:\n%s", out)
	}
	if !strings.Contains(out, "env: PGHOST") || !strings.Contains(out, "[High Access]") {
		t.Errorf("expected env and [High Access] in Quick Menu detail:\n%s", out)
	}
}

func TestPermissionsModel_PasteRoutesToActiveFilterBar(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{Harness: "claude", CWD: filepath.Join(home, "proj")}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.ReadablePaths = []string{
		filepath.Join(home, "alpha"),
		filepath.Join(home, "beta"),
	}
	draft := modal.NewDraftState(st, &insp, nil, home)
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	m := modal.NewPermissionsModel(draft, capability.Builtins(), th)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	// When not filtering, PasteMsg is ignored cleanly.
	m, _ = m.Update(tea.PasteMsg{Content: "git"})
	if m.IsCapturingInput() {
		t.Fatal("PasteMsg must not activate input capture when not filtering")
	}

	// 1. Caps section: '/' activates filter bar, PasteMsg populates it.
	m = sendKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput=true while filtering Caps")
	}
	m, _ = m.Update(tea.PasteMsg{Content: "git"})
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	capsView := stripANSISeqs(m.View(80, 24))
	if !strings.Contains(capsView, "filter: git") || !strings.Contains(capsView, "github") {
		t.Fatalf("expected pasted filter 'git' in Caps view:\n%s", capsView)
	}

	// 2. Paths section (ExternalFilter=true): PasteMsg must also trigger syncPathTree.
	m = sendKeys(m, tea.KeyPressMsg{Code: ']', Text: "]"})
	m = sendKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	m, _ = m.Update(tea.PasteMsg{Content: "alpha"})
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	pathsView := stripANSISeqs(m.View(80, 24))
	if !strings.Contains(pathsView, "filter: alpha") || !strings.Contains(pathsView, "alpha") || strings.Contains(pathsView, "beta") {
		t.Fatalf("expected pasted filter 'alpha' to narrow path tree:\n%s", pathsView)
	}
}
