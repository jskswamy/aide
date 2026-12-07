package dashboard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/usage"
)

var (
	modalSGRColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)
	modalZoneRE     = regexp.MustCompile(`\x1b\[\d+z`)
)

func writeModalTestConfig(t *testing.T, configDir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "default_profile: default\nagents:\n  claude:\n    binary: claude\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	profYAML := "agent: claude\n"
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte(profYAML), 0o600); err != nil {
		t.Fatal(err)
	}
}

func modalStubDeps() Deps {
	return Deps{
		DiscoverAgeKey: func() (*secrets.AgeIdentity, error) {
			return &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: "/tmp/keys.txt"}, nil
		},
		DiscoverRecipients: func() ([]secrets.AgeRecipient, error) {
			return []secrets.AgeRecipient{{PublicKey: "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p", Source: "keys.txt"}}, nil
		},
		DiscoverYubiKey: func() ([]string, error) {
			return nil, nil
		},
		ScanAgents: func() []string { return []string{"claude"} },
		LoadProvisionPlan: func(_ context.Context, _, _, _, profile string, _ bool) (ProvisionSnapshot, error) {
			return ProvisionSnapshot{ProfileName: profile, AgentName: "claude"}, nil
		},
		LoadDoctor: func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
			return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, nil), nil
		},
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     time.Now().UTC(),
					Report:        usage.Report{Scope: scope, TotalCostUSD: 1.23, TotalTokens: 100},
				},
			}
		},
	}
}

func newTestDashboard(t *testing.T, configDir string, cols, rows int, route Route, deps Deps) Model {
	t.Helper()
	return NewModel(Config{
		ConfigDir:    configDir,
		CWD:          configDir,
		HomeDir:      configDir,
		Cols:         cols,
		Rows:         rows,
		InitialRoute: route,
		Output:       io.Discard,
		Deps:         deps,
	})
}

func mustModalModel(t *testing.T, tm tea.Model) Model {
	t.Helper()
	m, ok := tm.(Model)
	if !ok {
		t.Fatalf("unexpected model type %T", tm)
	}
	return m
}

func drainCmd(t *testing.T, m Model, cmd tea.Cmd) (Model, bool) {
	t.Helper()
	quit := false
	for depth := 0; cmd != nil && depth < 16; depth++ {
		msg := cmd()
		if msg == nil {
			break
		}
		if _, isQuit := msg.(tea.QuitMsg); isQuit {
			quit = true
			break
		}
		if bm, isBatch := msg.(tea.BatchMsg); isBatch {
			var next tea.Cmd
			for _, sub := range bm {
				if sub == nil {
					continue
				}
				var subQuit bool
				m, subQuit = drainCmd(t, m, sub)
				if subQuit {
					quit = true
				}
			}
			cmd = next
			continue
		}
		var nextModel tea.Model
		nextModel, cmd = m.Update(msg)
		m = mustModalModel(t, nextModel)
	}
	return m, quit
}

func TestReviewModalViewportsAndZoneScanBeforeCompositor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("COLORFGBG", "0;15")

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	for _, sz := range [][2]int{{80, 24}, {40, 12}, {18, 8}} {
		m := newTestDashboard(t, cfgDir, sz[0], sz[1], RouteProfileOverview, modalStubDeps())

		// Stage a normal edit and a privilege-widening warning edit.
		yoloTrue := true
		if err := m.state.stage.Mutate(func(draft *config.Config) error {
			ctx := draft.Contexts["default"]
			ctx.Agent = "codex"
			ctx.Yolo = &yoloTrue
			draft.Contexts["default"] = ctx
			return nil
		}); err != nil {
			t.Fatalf("Mutate: %v", err)
		}

		// Open Review & Save via 'w'.
		next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
		m = mustModalModel(t, next)
		if !m.review.Active() {
			t.Fatalf("size=%dx%d: expected review modal active after 'w'", sz[0], sz[1])
		}

		view := m.View().Content
		if strings.TrimSpace(view) == "" {
			t.Fatalf("size=%dx%d: empty view", sz[0], sz[1])
		}
		if modalSGRColorRE.MatchString(view) {
			t.Fatalf("size=%dx%d: NO_COLOR=1 emitted SGR color:\n%q", sz[0], sz[1], view)
		}
		if modalZoneRE.MatchString(view) {
			t.Fatalf("size=%dx%d: raw bubblezone markers leaked through compositor:\n%q", sz[0], sz[1], view)
		}

		lines := strings.Split(view, "\n")
		if len(lines) > sz[1] {
			t.Fatalf("size=%dx%d: height clipped: %d > %d", sz[0], sz[1], len(lines), sz[1])
		}
		for i, line := range lines {
			if w := lipgloss.Width(line); w > sz[0] {
				t.Fatalf("size=%dx%d: line %d width %d > %d: %q", sz[0], sz[1], i, w, sz[0], line)
			}
		}

		if sz[0] >= 40 {
			idxWarn := strings.Index(view, "yolo: true")
			idxNormal := strings.Index(view, `"claude" -> "codex"`)
			if idxWarn < 0 || idxNormal < 0 || idxWarn > idxNormal {
				t.Fatalf("size=%dx%d: expected warning pinned above normal diff (warn=%d normal=%d):\n%s", sz[0], sz[1], idxWarn, idxNormal, view)
			}
		}
	}
}

func TestReviewModalValidationDisablesCommit(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	m := newTestDashboard(t, cfgDir, 80, 24, RouteProfileOverview, modalStubDeps())
	if err := m.state.stage.Mutate(func(draft *config.Config) error {
		draft.DefaultContext = "nonexistent-profile"
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}

	next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, next)
	if !m.review.Active() || len(m.review.valErrs) == 0 {
		t.Fatalf("expected review modal with validation errors, got active=%v errs=%v", m.review.Active(), m.review.valErrs)
	}

	// Pressing Enter must NOT start commit when validation errors exist.
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, next)
	if m.saving || cmd != nil {
		t.Fatalf("expected Enter to be disabled when validation errors exist (saving=%v cmd=%v)", m.saving, cmd)
	}
	if !strings.Contains(m.View().Content, "validation error") {
		t.Fatalf("expected validation error banner in review modal:\n%s", m.View().Content)
	}
}

func TestReviewModalBlocksMouseClickThrough(t *testing.T) {
	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	m := newTestDashboard(t, cfgDir, 100, 28, RouteProfileOverview, modalStubDeps())
	if err := m.state.stage.Mutate(func(draft *config.Config) error {
		ctx := draft.Contexts["default"]
		ctx.Agent = "codex"
		draft.Contexts["default"] = ctx
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}

	// Render once so bubblezone registers sidebar route coordinates.
	_ = m.View().Content
	WaitZoneForTest(t, SidebarRouteZoneIDForTest(RouteProfileGeneral))

	// Open Review modal.
	next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, next)
	if !m.review.Active() {
		t.Fatal("expected review modal open")
	}

	// Click across sidebar & topbar — must NOT switch route!
	for _, y := range []int{0, 3, 5, 7} {
		for x := 1; x < 95; x += 10 {
			next, _ = m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
			m = mustModalModel(t, next)
			if m.ActiveRoute() != RouteProfileOverview {
				t.Fatalf("click at (%d, %d) leaked through Review modal and switched route to %q", x, y, m.ActiveRoute())
			}
		}
	}

	// Wheel scroll must be handled cleanly without closing modal or switching routes.
	next, _ = m.Update(tea.MouseWheelMsg{X: 40, Y: 12, Button: tea.MouseWheelDown})
	m = mustModalModel(t, next)
	if !m.review.Active() || m.ActiveRoute() != RouteProfileOverview {
		t.Fatalf("unexpected state after wheel scroll: active=%v route=%q", m.review.Active(), m.ActiveRoute())
	}
}

func TestTwoPhaseCommitHappyPathAndSecretZeroing(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	var prepareCalled atomic.Int32
	deps := modalStubDeps()
	deps.PrepareSecretKeys = func(_ string, kv map[string][]byte, recipients []string, _ *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		prepareCalled.Add(1)
		if string(kv["anthropic_token"]) != "sk-secret-value" {
			return nil, [32]byte{}, false, errors.New("unexpected secret value")
		}
		if len(recipients) != 1 {
			return nil, [32]byte{}, false, errors.New("expected 1 recipient for new store")
		}
		return []byte("sops-encrypted-payload\n"), [32]byte{}, false, nil
	}

	m := newTestDashboard(t, cfgDir, 90, 26, RouteProfileOverview, deps)
	if err := m.state.stage.Mutate(func(draft *config.Config) error {
		ctx := draft.Contexts["default"]
		ctx.Agent = "codex"
		ctx.Gateways = map[string]config.GatewayConfig{
			"anthropic": {Preset: "anthropic", Store: "default", Key: "anthropic_token"},
		}
		draft.Contexts["default"] = ctx
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}
	if err := m.state.stage.StageSecret("default", "anthropic_token", []byte("sk-secret-value")); err != nil {
		t.Fatalf("StageSecret: %v", err)
	}

	// Open Review & Save ('w') and press Enter to commit.
	next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, next)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, next)
	if !m.saving || cmd == nil {
		t.Fatalf("expected commit to start (saving=%v cmd=%v)", m.saving, cmd)
	}

	m, quit := drainCmd(t, m, cmd)
	if quit {
		t.Fatal("did not expect quit on normal save")
	}
	if m.saving || m.review.Active() {
		t.Fatalf("expected modal closed after commit (saving=%v review=%v)", m.saving, m.review.Active())
	}
	if prepareCalled.Load() != 1 {
		t.Fatalf("PrepareSecretKeys calls = %d, want 1", prepareCalled.Load())
	}
	if m.state.stage.Dirty() {
		t.Fatal("expected stage clean after commit")
	}
	if len(m.state.stage.PendingSecretKeys()) != 0 {
		t.Fatalf("expected pendingSecrets cleared/zeroed, got %v", m.state.stage.PendingSecretKeys())
	}

	// Verify secrets/ dir is 0o700 and store file is 0o600.
	secDirInfo, err := os.Stat(filepath.Join(cfgDir, "secrets"))
	if err != nil {
		t.Fatalf("stat secrets dir: %v", err)
	}
	if perm := secDirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("secrets dir mode = %o, want 0700", perm)
	}
	storePath := filepath.Join(cfgDir, "secrets", "default.enc.yaml")
	storeInfo, err := os.Stat(storePath)
	if err != nil {
		t.Fatalf("stat secret store: %v", err)
	}
	if perm := storeInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("secret store mode = %o, want 0600", perm)
	}
	gotEnc, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read secret store: %v", err)
	}
	if string(gotEnc) != "sops-encrypted-payload\n" {
		t.Fatalf("secret store contents = %q, want mocked payload", string(gotEnc))
	}

	// Verify YAML persisted.
	loaded, err := config.Load(cfgDir, cfgDir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if loaded.Contexts["default"].Agent != "codex" {
		t.Fatalf("saved default.Agent = %q, want codex", loaded.Contexts["default"].Agent)
	}
}

func TestTwoPhaseCommitExternalEditConflictReloadForceCancel(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	m := newTestDashboard(t, cfgDir, 90, 26, RouteProfileOverview, modalStubDeps())
	if err := m.state.stage.Mutate(func(draft *config.Config) error {
		ctx := draft.Contexts["default"]
		ctx.Agent = "codex"
		draft.Contexts["default"] = ctx
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}

	// Simulate an external CLI adding profiles/external.yaml on disk.
	extPath := filepath.Join(cfgDir, "profiles", "external.yaml")
	if err := os.WriteFile(extPath, []byte("agent: gemini\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Attempt commit -> must detect conflict BEFORE writing a single byte.
	next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, next)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, next)
	m, _ = drainCmd(t, m, cmd)

	if m.review.mode != reviewModeConflict {
		t.Fatalf("expected reviewModeConflict, got %v", m.review.mode)
	}
	if !strings.Contains(m.View().Content, "External Edit Conflict") {
		t.Fatalf("expected conflict modal view:\n%s", m.View().Content)
	}
	// Disk must still have claude (not overwritten).
	diskBefore, err := config.Load(cfgDir, cfgDir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if diskBefore.Contexts["default"].Agent != "claude" {
		t.Fatalf("disk was modified despite conflict: agent=%q", diskBefore.Contexts["default"].Agent)
	}

	// [Esc] cancels conflict modal and keeps draft intact.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = mustModalModel(t, next)
	if m.review.Active() {
		t.Fatal("expected Esc to close conflict modal")
	}
	if !m.state.stage.Dirty() || m.state.stage.Draft().Contexts["default"].Agent != "codex" {
		t.Fatal("expected draft preserved after Esc from conflict")
	}

	// Re-open, trigger conflict again, and press [F] Force Overwrite.
	next, _ = m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, next)
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, next)
	m, _ = drainCmd(t, m, cmd)
	if m.review.mode != reviewModeConflict {
		t.Fatalf("expected conflict again, got %v", m.review.mode)
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	m = mustModalModel(t, next)
	m, _ = drainCmd(t, m, cmd)
	if m.review.Active() || m.state.stage.Dirty() {
		t.Fatalf("expected force overwrite to succeed and close modal (active=%v dirty=%v)", m.review.Active(), m.state.stage.Dirty())
	}
	diskAfterForce, err := config.Load(cfgDir, cfgDir)
	if err != nil {
		t.Fatalf("config.Load after force: %v", err)
	}
	if diskAfterForce.Contexts["default"].Agent != "codex" {
		t.Fatalf("expected force overwrite to persist codex, got %q", diskAfterForce.Contexts["default"].Agent)
	}

	// Test [R] Reload from disk (discards draft).
	if err := m.state.stage.Mutate(func(draft *config.Config) error {
		ctx := draft.Contexts["default"]
		ctx.Agent = "gemini"
		draft.Contexts["default"] = ctx
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, next)
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, next)
	m, _ = drainCmd(t, m, cmd)
	if m.review.mode != reviewModeConflict {
		t.Fatalf("expected conflict before reload, got %v", m.review.mode)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	m = mustModalModel(t, next)
	if m.review.Active() || m.state.stage.Dirty() {
		t.Fatalf("expected [R] to close modal and clear dirty (active=%v dirty=%v)", m.review.Active(), m.state.stage.Dirty())
	}
	if m.state.stage.Draft().Contexts["default"].Agent != "claude" {
		t.Fatalf("expected reloaded disk agent claude, got %q", m.state.stage.Draft().Contexts["default"].Agent)
	}
}

func TestTwoPhaseCommitPhase2FailureLIFORollback(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	// Pre-populate an existing secrets store so we can verify LIFO restoration.
	secDir := filepath.Join(cfgDir, "secrets")
	if err := os.MkdirAll(secDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(secDir, "default.enc.yaml")
	origSecret := []byte("original-encrypted-store\n")
	if err := os.WriteFile(storePath, origSecret, 0o600); err != nil {
		t.Fatal(err)
	}

	// Create a non-empty directory at profiles/broken.yaml so WriteConfigWithRollback fails in Phase 2.
	brokenDir := filepath.Join(cfgDir, "profiles", "broken.yaml")
	if err := os.MkdirAll(brokenDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "blocker"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	deps := modalStubDeps()
	deps.PrepareSecretKeys = func(path string, _ map[string][]byte, _ []string, _ *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, [32]byte{}, false, err
		}
		return []byte("new-encrypted-store\n"), sha256.Sum256(raw), true, nil
	}

	m := newTestDashboard(t, cfgDir, 90, 26, RouteProfileOverview, deps)
	if err := m.state.stage.Mutate(func(draft *config.Config) error {
		ctx := draft.Contexts["default"]
		ctx.Gateways = map[string]config.GatewayConfig{
			"anthropic": {Preset: "anthropic", Store: "default", Key: "anthropic_token"},
		}
		draft.Contexts["default"] = ctx
		draft.Contexts["broken"] = config.Context{Agent: "claude"}
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}
	if err := m.state.stage.StageSecret("default", "anthropic_token", []byte("sk-rollback-test")); err != nil {
		t.Fatalf("StageSecret: %v", err)
	}

	next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, next)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, next)
	m, _ = drainCmd(t, m, cmd)

	if m.saving {
		t.Fatal("expected saving=false after Phase 2 failure")
	}
	if !m.review.Active() || m.review.commitErr == "" {
		t.Fatalf("expected review modal open with error banner, got active=%v err=%q", m.review.Active(), m.review.commitErr)
	}
	// Secret store must be rolled back to original bytes.
	afterBytes, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("read store after rollback: %v", err)
	}
	if !bytes.Equal(afterBytes, origSecret) {
		t.Fatalf("secret store not rolled back: got %q, want %q", string(afterBytes), string(origSecret))
	}
	// Draft and pending secret must remain intact for retry.
	if !m.state.stage.Dirty() || !m.state.stage.HasPendingSecret("default", "anthropic_token") {
		t.Fatal("expected draft and pending secret preserved after Phase 2 rollback")
	}
}

func TestYubiKeyClientUIPromptDisplayMessageAndEscCancel(t *testing.T) {
	t.Parallel()

	t.Run("RequestValueSubmitAndDisplayMessageNonBlocking", func(t *testing.T) {
		t.Parallel()
		cfgDir := t.TempDir()
		writeModalTestConfig(t, cfgDir)

		var gotPIN string
		deps := modalStubDeps()
		deps.PrepareSecretKeys = func(_ string, _ map[string][]byte, _ []string, ui *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
			// DisplayMessage must return nil immediately without blocking.
			if err := ui.DisplayMessage("yubikey", "Touch your YubiKey"); err != nil {
				return nil, [32]byte{}, false, err
			}
			pin, err := ui.RequestValue("yubikey", "Enter PIN", true)
			if err != nil {
				return nil, [32]byte{}, false, err
			}
			gotPIN = pin
			return []byte("encrypted-with-yubikey\n"), [32]byte{}, false, nil
		}

		m := newTestDashboard(t, cfgDir, 90, 26, RouteProfileOverview, deps)
		if err := m.state.stage.Mutate(func(draft *config.Config) error {
			ctx := draft.Contexts["default"]
			ctx.Gateways = map[string]config.GatewayConfig{
				"anthropic": {Preset: "anthropic", Store: "default", Key: "anthropic_token"},
			}
			draft.Contexts["default"] = ctx
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := m.state.stage.StageSecret("default", "anthropic_token", []byte("sk-yk")); err != nil {
			t.Fatal(err)
		}

		next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
		m = mustModalModel(t, next)
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = mustModalModel(t, next)

		// Drive until we receive the RequestValue prompt (DisplayMessage event may arrive first).
		for i := 0; i < 6 && m.yubikey.prompt.kind != commitPromptRequestValue; i++ {
			if cmd == nil {
				t.Fatal("expected waitCommitCmd")
			}
			msg := cmd()
			next, cmd = m.Update(msg)
			m = mustModalModel(t, next)
		}
		if m.yubikey.prompt.kind != commitPromptRequestValue {
			t.Fatalf("expected commitPromptRequestValue, got %v", m.yubikey.prompt.kind)
		}
		if m.yubikey.kvInput.EchoMode() != textinput.EchoPassword {
			t.Fatalf("expected EchoPassword for secret RequestValue, got %v", m.yubikey.kvInput.EchoMode())
		}

		// Type PIN and submit.
		for _, r := range "123456" {
			next, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
			m = mustModalModel(t, next)
		}
		next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = mustModalModel(t, next)
		if m.yubikey.kvInput.EchoMode() != textinput.EchoNormal || m.yubikey.kvInput.Value() != "" {
			t.Fatalf("expected kvInput reset after PIN submit (echo=%v val=%q)", m.yubikey.kvInput.EchoMode(), m.yubikey.kvInput.Value())
		}

		// Drain remaining commitDoneMsg.
		m, _ = drainCmd(t, m, cmd)
		if gotPIN != "123456" {
			t.Fatalf("gotPIN = %q, want 123456", gotPIN)
		}
		if m.saving || m.review.Active() || m.state.stage.Dirty() {
			t.Fatalf("expected commit success (saving=%v review=%v dirty=%v)", m.saving, m.review.Active(), m.state.stage.Dirty())
		}
	})

	t.Run("EscCancelsRequestValueWithZeroDiskWrites", func(t *testing.T) {
		t.Parallel()
		cfgDir := t.TempDir()
		writeModalTestConfig(t, cfgDir)

		deps := modalStubDeps()
		deps.PrepareSecretKeys = func(_ string, _ map[string][]byte, _ []string, ui *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
			_, err := ui.RequestValue("yubikey", "Enter PIN", true)
			return nil, [32]byte{}, false, err
		}

		m := newTestDashboard(t, cfgDir, 90, 26, RouteProfileOverview, deps)
		if err := m.state.stage.Mutate(func(draft *config.Config) error {
			ctx := draft.Contexts["default"]
			ctx.Agent = "codex"
			ctx.Gateways = map[string]config.GatewayConfig{
				"anthropic": {Preset: "anthropic", Store: "default", Key: "anthropic_token"},
			}
			draft.Contexts["default"] = ctx
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := m.state.stage.StageSecret("default", "anthropic_token", []byte("sk-cancel")); err != nil {
			t.Fatal(err)
		}

		next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
		m = mustModalModel(t, next)
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = mustModalModel(t, next)

		// Receive RequestValue prompt.
		msg := cmd()
		next, cmd = m.Update(msg)
		m = mustModalModel(t, next)
		if m.yubikey.prompt.kind != commitPromptRequestValue {
			t.Fatalf("expected RequestValue prompt, got %v", m.yubikey.prompt.kind)
		}

		// Press Esc -> cancels prompt cleanly with zero disk writes.
		next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		m = mustModalModel(t, next)
		m, _ = drainCmd(t, m, cmd)

		if m.saving {
			t.Fatal("expected saving=false after Esc cancel")
		}
		if _, err := os.Stat(filepath.Join(cfgDir, "secrets", "default.enc.yaml")); !os.IsNotExist(err) {
			t.Fatal("expected zero secret disk writes after Esc cancel")
		}
		loaded, err := config.Load(cfgDir, cfgDir)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Contexts["default"].Agent != "claude" {
			t.Fatalf("expected zero YAML disk writes after Esc cancel, got agent=%q", loaded.Contexts["default"].Agent)
		}
		if !m.state.stage.Dirty() {
			t.Fatal("expected draft preserved after Esc cancel")
		}
	})
}

func TestCtrlCWhileSavingCancelsDrainsAndZeroesSecrets(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	promptReached := make(chan struct{})
	deps := modalStubDeps()
	deps.PrepareSecretKeys = func(_ string, _ map[string][]byte, _ []string, ui *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		close(promptReached)
		_, err := ui.RequestValue("yubikey", "Enter PIN", true)
		return nil, [32]byte{}, false, err
	}

	m := newTestDashboard(t, cfgDir, 90, 26, RouteProfileOverview, deps)
	if err := m.state.stage.Mutate(func(draft *config.Config) error {
		ctx := draft.Contexts["default"]
		ctx.Gateways = map[string]config.GatewayConfig{
			"anthropic": {Preset: "anthropic", Store: "default", Key: "anthropic_token"},
		}
		draft.Contexts["default"] = ctx
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.state.stage.StageSecret("default", "anthropic_token", []byte("sk-ctrlc")); err != nil {
		t.Fatal(err)
	}

	next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, next)
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, next)
	if !m.saving || m.commitSess == nil {
		t.Fatal("expected saving=true")
	}
	sess := m.commitSess

	select {
	case <-promptReached:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for commit goroutine to enter RequestValue")
	}

	// Press Ctrl+C while m.saving == true.
	next, quitCmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = mustModalModel(t, next)

	if quitCmd == nil {
		t.Fatal("expected tea.Quit command on Ctrl+C while saving")
	}
	if _, isQuit := quitCmd().(tea.QuitMsg); !isQuit {
		t.Fatal("expected QuitMsg from Ctrl+C while saving")
	}
	if m.saving {
		t.Fatal("expected m.saving=false after Ctrl+C drain")
	}
	if len(m.state.stage.PendingSecretKeys()) != 0 {
		t.Fatal("expected pendingSecrets zeroed on Ctrl+C while saving")
	}
	// Goroutine must have finished cleanly (doneCh closed).
	select {
	case <-sess.doneCh:
	default:
		t.Fatal("expected commit goroutine doneCh closed after Ctrl+C drain")
	}
}

func TestCrossTabDirtyGuardsAndBanners(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	m := newTestDashboard(t, cfgDir, 100, 28, RouteProfileOverview, modalStubDeps())
	if err := m.state.stage.Mutate(func(draft *config.Config) error {
		ctx := draft.Contexts["default"]
		ctx.Agent = "codex"
		draft.Contexts["default"] = ctx
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Top bar shows unsaved count pill.
	if !strings.Contains(m.View().Content, "unsaved") {
		t.Fatalf("expected unsaved pill in top bar:\n%s", m.View().Content)
	}

	// 1. q when dirty opens Exit-on-Dirty modal instead of quitting.
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	m = mustModalModel(t, next)
	if cmd != nil || m.review.mode != reviewModeExitDirty {
		t.Fatalf("expected q on dirty stage to open reviewModeExitDirty (mode=%v cmd=%v)", m.review.mode, cmd)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = mustModalModel(t, next)
	if m.review.Active() {
		t.Fatal("expected Esc to close exit-dirty modal")
	}

	// 2. Esc unwinds FocusCanvas -> FocusSidebar; Esc on base FocusSidebar is a strict no-op (use q to quit).
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = mustModalModel(t, next)
	if cmd != nil || m.ActiveFocus() != FocusSidebar {
		t.Fatalf("expected first Esc from FocusCanvas to move to FocusSidebar (focus=%v cmd=%v)", m.ActiveFocus(), cmd)
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = mustModalModel(t, next)
	if cmd != nil || m.review.Active() || m.ActiveFocus() != FocusSidebar {
		t.Fatalf("expected Esc on base FocusSidebar to be a no-op (focus=%v active=%v cmd=%v)", m.ActiveFocus(), m.review.Active(), cmd)
	}

	// 3. Ctrl+R when dirty opens Reload-on-Dirty modal.
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = mustModalModel(t, next)
	if cmd != nil || m.review.mode != reviewModeReloadDirty {
		t.Fatalf("expected Ctrl+R on dirty stage to open reviewModeReloadDirty (mode=%v cmd=%v)", m.review.mode, cmd)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = mustModalModel(t, next)

	// 4. Health & Sync and Usage & Cost show saved disk config banner with N uncommitted changes.
	_ = m.activateRoute(RouteSystemHealth, true)
	m.health.tab = HealthTabSync
	provView := m.View().Content
	if !strings.Contains(provView, "saved disk config") {
		t.Fatalf("expected dirty banner on Health & Sync:\n%s", provView)
	}
	_ = m.activateRoute(RouteSystemUsage, true)
	usageView := m.View().Content
	if !strings.Contains(usageView, "Showing saved disk config") {
		t.Fatalf("expected dirty banner on Usage & Cost:\n%s", usageView)
	}

	// 5. First-Run Setup pre-apply guard intercepts BEFORE touching disk.
	_ = m.activateRoute(RouteProfileOverview, true)
	m.setup.resetForOpen(true)
	m.setup.step = setupStepReview
	m.setup.selectedHarness = "gemini"
	m.pushModal(modalFirstRunSetup)

	next, cmd = m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = mustModalModel(t, next)
	m, _ = drainCmd(t, m, cmd)
	if m.review.mode != reviewModeOnboardGuard {
		t.Fatalf("expected reviewModeOnboardGuard on dirty setup apply, got %v", m.review.mode)
	}

	// Cancel with Esc -> disk must NOT be overwritten!
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = mustModalModel(t, next)
	if m.review.Active() {
		t.Fatal("expected Esc to close setup guard modal")
	}
	loaded, err := config.Load(cfgDir, cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Contexts["default"].Agent != "claude" {
		t.Fatalf("setup wrote to disk despite user cancelling guard: agent=%q", loaded.Contexts["default"].Agent)
	}

	// Trigger again and confirm with 'd' -> discards staged edits & applies setup.
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = mustModalModel(t, next)
	m, _ = drainCmd(t, m, cmd)
	if m.review.mode != reviewModeOnboardGuard {
		t.Fatalf("expected reviewModeOnboardGuard, got %v", m.review.mode)
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	m = mustModalModel(t, next)
	m, _ = drainCmd(t, m, cmd)
	loadedAfter, err := config.Load(cfgDir, cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	if loadedAfter.Contexts["default"].Agent != "gemini" {
		t.Fatalf("expected setup apply after guard confirm to write gemini, got %q", loadedAfter.Contexts["default"].Agent)
	}
}

func TestCommitSessionRejectsTraversalStoreName(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)
	m := newTestDashboard(t, cfgDir, 100, 28, RouteProfileGeneral, modalStubDeps())

	prepareCalled := false
	s := &commitSession{
		promptCh:             make(chan commitPrompt),
		eventCh:              make(chan commitEvent, 16),
		replyCh:              make(chan commitReply),
		cancelCh:             make(chan struct{}),
		doneCh:               make(chan struct{}),
		resultCh:             make(chan commitResult, 1),
		commitCfg:            m.state.stage.Draft().Clone(),
		commitSecrets:        map[SecretKey][]byte{{Store: "../outside", Key: "tok"}: []byte("secret")},
		baselineFingerprints: m.state.stage.Fingerprints(),
		configDir:            cfgDir,
		configPath:           filepath.Join(cfgDir, "config.yaml"),
		homeDir:              cfgDir,
		prepareFn: func(_ string, _ map[string][]byte, _ []string, _ *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
			prepareCalled = true
			return nil, [32]byte{}, false, nil
		},
	}

	res := s.execute()
	if res.err == nil || !strings.Contains(res.err.Error(), "invalid secret store name") {
		t.Fatalf("expected invalid secret store name error, got %+v", res)
	}
	if prepareCalled {
		t.Fatalf("prepareFn must not be called for traversal store name")
	}
	outsidePath := filepath.Join(cfgDir, "outside.enc.yaml")
	if _, err := os.Stat(outsidePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected file created outside secrets/: %s (err=%v)", outsidePath, err)
	}
}

func TestYubiKeyEscCancelsEvenWhenPrepareReturnsUnwrappedError(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	deps := modalStubDeps()
	deps.PrepareSecretKeys = func(_ string, _ map[string][]byte, _ []string, ui *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		_, err := ui.RequestValue("yubikey", "Enter PIN", true)
		if err != nil {
			// Simulate an age plugin returning a generic error that does NOT wrap errCommitCancelled.
			return nil, [32]byte{}, false, errors.New("age-plugin-yubikey exited with status 1")
		}
		return []byte("sops-data"), [32]byte{}, false, nil
	}

	m := newTestDashboard(t, cfgDir, 100, 28, RouteProfileGeneral, deps)
	if err := m.state.stage.Mutate(func(draft *config.Config) error {
		ctx := draft.Contexts["default"]
		ctx.Gateways = map[string]config.GatewayConfig{
			"anthropic": {URL: "https://api.anthropic.com", API: "anthropic-messages", Store: "default", Key: "anthropic_token"},
		}
		draft.Contexts["default"] = ctx
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}
	if err := m.state.stage.StageSecret("default", "anthropic_token", []byte("sk-esc-test")); err != nil {
		t.Fatalf("StageSecret: %v", err)
	}

	// Open review modal and start commit.
	next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, next)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, next)
	if !m.saving || cmd == nil {
		t.Fatalf("expected commit to start")
	}

	// Deliver PIN prompt.
	msg := cmd()
	next, cmd = m.Update(msg)
	m = mustModalModel(t, next)
	if m.yubikey.prompt.kind != commitPromptRequestValue {
		t.Fatalf("expected PIN prompt, got %v", m.yubikey.prompt.kind)
	}

	// Press Esc -> must call sess.Cancel() AND sendReply, so execute() reports errCommitCancelled.
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = mustModalModel(t, next)

	// Drain until commitDoneMsg arrives.
	m, _ = drainCmd(t, m, cmd)
	if m.saving {
		t.Fatalf("expected saving=false after Esc cancel")
	}
	if !strings.Contains(m.review.commitErr, "Commit cancelled") {
		t.Fatalf("expected 'Commit cancelled' in review modal error, got %q", m.review.commitErr)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "secrets", "default.enc.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled commit must not write secrets/default.enc.yaml")
	}
}

func TestForceOverwriteStillCatchesPhase1To2SecretStoreChange(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	secretsDir := filepath.Join(cfgDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(secretsDir, "default.enc.yaml")
	initialData := []byte("initial-encrypted-store\n")
	if err := os.WriteFile(storePath, initialData, 0o600); err != nil {
		t.Fatal(err)
	}
	externalUpdate := []byte("externally-modified-during-phase1\n")

	deps := modalStubDeps()
	deps.PrepareSecretKeys = func(path string, _ map[string][]byte, _ []string, _ *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		orig, err := os.ReadFile(path)
		if err != nil {
			return nil, [32]byte{}, false, err
		}
		preHash := sha256.Sum256(orig)
		// Mutate the store on disk between Phase 1 read and Phase 2 write.
		if werr := os.WriteFile(path, externalUpdate, 0o600); werr != nil {
			return nil, [32]byte{}, false, werr
		}
		return []byte("new-encrypted-store\n"), preHash, true, nil
	}

	m := newTestDashboard(t, cfgDir, 100, 28, RouteProfileGeneral, deps)
	if err := m.state.stage.Mutate(func(draft *config.Config) error {
		ctx := draft.Contexts["default"]
		ctx.Gateways = map[string]config.GatewayConfig{
			"anthropic": {URL: "https://api.anthropic.com", API: "anthropic-messages", Store: "default", Key: "anthropic_token"},
		}
		draft.Contexts["default"] = ctx
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.state.stage.StageSecret("default", "anthropic_token", []byte("sk-force-test")); err != nil {
		t.Fatal(err)
	}

	// Execute with forceOverwrite=true: config fingerprints are skipped, but Phase 1->2
	// secret store hash verification MUST still catch the concurrent modification!
	sess := startCommitSession(commitSessionParams{
		stage:              m.state.stage,
		configDir:          cfgDir,
		configPath:         filepath.Join(cfgDir, "config.yaml"),
		homeDir:            cfgDir,
		forceOverwrite:     true,
		prepareFn:          deps.PrepareSecretKeys,
		discoverRecipients: deps.DiscoverRecipients,
	})
	res := <-sess.resultCh
	if !res.conflict {
		t.Fatalf("expected conflict=true even with forceOverwrite=true when .enc.yaml changed between Phase 1 and Phase 2, got %+v", res)
	}
	gotBytes, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, externalUpdate) {
		t.Fatalf("forceOverwrite clobbered externally modified secret store: got %q, want %q", gotBytes, externalUpdate)
	}
}

func TestPhase2RejectsSymlinkedSecretStore(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	outsideTarget := filepath.Join(t.TempDir(), "victim.yaml")
	victimContent := []byte("do-not-overwrite\n")
	if err := os.WriteFile(outsideTarget, victimContent, 0o600); err != nil {
		t.Fatal(err)
	}
	secretsDir := filepath.Join(cfgDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(secretsDir, "default.enc.yaml")
	if err := os.Symlink(outsideTarget, symlinkPath); err != nil {
		t.Fatal(err)
	}

	deps := modalStubDeps()
	deps.PrepareSecretKeys = func(_ string, _ map[string][]byte, _ []string, _ *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		return []byte("new-encrypted-store\n"), sha256.Sum256(victimContent), true, nil
	}

	m := newTestDashboard(t, cfgDir, 100, 28, RouteProfileGeneral, deps)
	if err := m.state.stage.StageSecret("default", "anthropic_token", []byte("sk-symlink")); err != nil {
		t.Fatal(err)
	}

	sess := startCommitSession(commitSessionParams{
		stage:              m.state.stage,
		configDir:          cfgDir,
		configPath:         filepath.Join(cfgDir, "config.yaml"),
		homeDir:            cfgDir,
		prepareFn:          deps.PrepareSecretKeys,
		discoverRecipients: deps.DiscoverRecipients,
	})
	res := <-sess.resultCh
	if res.err == nil || !strings.Contains(res.err.Error(), "symlink") {
		t.Fatalf("expected symlink rejection error in Phase 2, got %+v", res)
	}
	got, err := os.ReadFile(outsideTarget)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, victimContent) {
		t.Fatalf("symlink target was modified: got %q, want %q", got, victimContent)
	}
}

type funcWriter struct {
	fn func([]byte) (int, error)
}

func (f *funcWriter) Write(p []byte) (int, error) { return f.fn(p) }

func TestRunContextCancelZeroesSecretsAndAbortsCommit(t *testing.T) {
	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	// Pre-configure an authenticated gateway so we can stage a secret and start a commit.
	profYAML := "agent: claude\ngateways:\n  anthropic:\n    preset: anthropic\n    url: https://api.anthropic.com\n    api: anthropic-messages\n    store: default\n    key: anthropic_token\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte(profYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	commitStarted := make(chan struct{})
	deps := modalStubDeps()
	deps.PrepareSecretKeys = func(_ string, _ map[string][]byte, _ []string, ui *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		close(commitStarted)
		// Block waiting on interactive prompt until cancelled by Run's context cleanup.
		_, err := ui.RequestValue("yubikey", "PIN", true)
		if err != nil {
			return nil, [32]byte{}, false, err
		}
		return []byte("should-never-be-written"), [32]byte{}, false, nil
	}

	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()

	var outMu sync.Mutex
	var outBuf bytes.Buffer
	outNotify := make(chan struct{}, 1)
	outW := &funcWriter{fn: func(p []byte) (int, error) {
		outMu.Lock()
		n, err := outBuf.Write(p)
		outMu.Unlock()
		select {
		case outNotify <- struct{}{}:
		default:
		}
		return n, err
	}}
	waitOut := func(sub string) {
		t.Helper()
		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		for {
			outMu.Lock()
			s := outBuf.String()
			outMu.Unlock()
			if strings.Contains(s, sub) {
				return
			}
			select {
			case <-outNotify:
			case <-deadline.C:
				t.Fatalf("timed out waiting for %q in output:\n%s", sub, s)
			}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- Run(ctx, Config{
			ConfigDir:    cfgDir,
			CWD:          cfgDir,
			HomeDir:      cfgDir,
			Cols:         100,
			Rows:         28,
			InitialRoute: RouteProfileProviders,
			Embedded:     true,
			Input:        pr,
			Output:       outW,
			Deps:         deps,
		})
	}()

	// Drive the UI deterministically: wait for AI Providers & Keys, press 'K' to open
	// masked API Key modal, enter secret, press 'w' -> Enter to commit.
	waitOut("AI Providers")
	waitOut("anthropic")
	if _, err := io.WriteString(pw, "K"); err != nil {
		t.Fatalf("write K: %v", err)
	}
	waitOut("Set API Key")
	if _, err := io.WriteString(pw, "sk-cancel-secret\r"); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	waitOut("key staged")
	if _, err := io.WriteString(pw, "w"); err != nil {
		t.Fatalf("write w: %v", err)
	}
	waitOut("Review & Save")
	if _, err := io.WriteString(pw, "\r"); err != nil {
		t.Fatalf("write enter commit: %v", err)
	}

	select {
	case <-commitStarted:
	case <-time.After(5 * time.Second):
		outMu.Lock()
		snap := outBuf.String()
		outMu.Unlock()
		cancel()
		t.Fatalf("timed out waiting for commit to start inside Run; out:\n%s", snap)
	}

	// Cancel Run's context while commitSession is blocked in Phase 1.
	cancel()

	select {
	case err := <-runErrCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() returned unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Run to exit after ctx cancel")
	}

	// Phase 2 must NOT have written secrets/default.enc.yaml to disk.
	storePath := filepath.Join(cfgDir, "secrets", "default.enc.yaml")
	if _, err := os.Stat(storePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("context-cancelled Run wrote secret store to disk: %s (err=%v)", storePath, err)
	}

	// Verify setupModal.gwSecretValue byte-slice zeroing on cancel, error, and completion.
	om := newSetupModal(newDashboardState(Config{ConfigDir: cfgDir, CWD: cfgDir, HomeDir: cfgDir}), deps, buildDashboardTheme(), false)
	om.gwSecretValue = []byte("sk-onboard-secret")
	backing := om.gwSecretValue
	om.clearSecretValue()
	if om.gwSecretValue != nil {
		t.Fatalf("expected gwSecretValue nil after clearSecretValue")
	}
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("backing byte %d not zeroed: %x", i, b)
		}
	}
}

func TestSavingLockBlocksMutationsRoutesAndAsyncReloads(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeModalTestConfig(t, cfgDir)

	promptReached := make(chan struct{})
	deps := modalStubDeps()
	deps.PrepareSecretKeys = func(_ string, _ map[string][]byte, _ []string, ui *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		close(promptReached)
		_, err := ui.RequestValue("yubikey", "PIN", true)
		return nil, [32]byte{}, false, err
	}

	m := newTestDashboard(t, cfgDir, 100, 28, RouteProfileGeneral, deps)
	_ = m.state.stage.Mutate(func(draft *config.Config) error {
		ctx := draft.Contexts["default"]
		ctx.Gateways = map[string]config.GatewayConfig{
			"anthropic": {Preset: "anthropic", Store: "default", Key: "anthropic_token"},
		}
		draft.Contexts["default"] = ctx
		return nil
	})
	_ = m.state.stage.StageSecret("default", "anthropic_token", []byte("sk-lock"))

	next, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, next)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, next)
	if !m.saving || cmd == nil {
		t.Fatal("expected m.saving=true during commit")
	}

	select {
	case <-promptReached:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for promptReached")
	}

	// While saving == true, mutateStage MUST refuse edits.
	if err := m.state.mutateStage(func(draft *config.Config) error {
		draft.DefaultContext = "other"
		return nil
	}); err == nil {
		t.Fatal("expected mutateStage to error while saving == true")
	}

	// Route jumps, profile switcher, and async configReloadedMsg/onboardAppliedMsg MUST be locked/dropped.
	next, _ = m.Update(navigateRouteMsg{route: RouteSystemUsage, focus: FocusCanvas})
	m = mustModalModel(t, next)
	if m.ActiveRoute() != RouteProfileGeneral {
		t.Fatalf("route changed during saving lock: got %q", m.ActiveRoute())
	}
	next, _ = m.Update(openModalRequestMsg{kind: modalProfileSwitcher})
	m = mustModalModel(t, next)
	if len(m.modalStack) != 0 {
		t.Fatalf("modal opened during saving lock: %+v", m.modalStack)
	}
	next, _ = m.Update(configReloadedMsg{})
	m = mustModalModel(t, next)
	if !m.state.stage.Dirty() {
		t.Fatal("configReloadedMsg wiped dirty draft while saving == true")
	}
	next, _ = m.Update(onboardAppliedMsg{summary: "should ignore"})
	m = mustModalModel(t, next)
	if !m.state.stage.Dirty() {
		t.Fatal("onboardAppliedMsg mutated stage while saving == true")
	}

	// Clean up running session.
	m.cancelCommitAndDrain()
	_ = cmd
}

func TestComputeUnenforcedLandlockDenies(t *testing.T) {
	root := t.TempDir()
	tmpSub := filepath.Join(root, "tmp")
	home := filepath.Join(root, "home")
	proj := filepath.Join(home, "proj")
	subDeny := filepath.Join(proj, "secrets")
	outsideDeny := filepath.Join(home, "outside-secret")
	for _, dir := range []string{tmpSub, subDeny, outsideDeny} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TMPDIR", tmpSub)

	pol := &config.SandboxPolicy{
		WritableExtra: []string{proj},
		DeniedExtra:   []string{subDeny, outsideDeny},
	}
	cfg := &config.Config{}
	ctx := config.Context{}
	overlaps := computeUnenforcedLandlockDenies(cfg, ctx, pol, home, proj)
	hasSecrets := false
	for _, o := range overlaps {
		if strings.Contains(o, "outside-secret") {
			t.Fatalf("unexpected non-overlapping deny in overlaps: %v", overlaps)
		}
		if strings.Contains(o, "secrets") {
			hasSecrets = true
		}
	}
	if !hasSecrets {
		t.Fatalf("overlaps = %v, expected entry for proj/secrets", overlaps)
	}
}

func TestCommitSession_YubiKeyOnlyRecipientCreatesNewStore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
	home := t.TempDir()
	xdgCfg := filepath.Join(home, ".config")
	cfgDir := filepath.Join(xdgCfg, "aide")
	writeModalTestConfig(t, cfgDir)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdgCfg)
	t.Setenv("SOPS_AGE_KEY", "")
	t.Setenv("SOPS_AGE_KEY_FILE", "")

	ykRecip := "age1yubikey1q000000000000000000000000000000000000000000000000000abcdef"
	binDir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' '" + ykRecip + "'\n"
	if err := os.WriteFile(filepath.Join(binDir, "age-plugin-yubikey"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	var gotRecips []string
	deps := Deps{
		PrepareSecretKeys: func(_ string, kv map[string][]byte, recipients []string, _ *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
			gotRecips = slices.Clone(recipients)
			if string(kv["anthropic_token"]) != "sk-yk-new-store" {
				t.Errorf("unexpected secret value %q", kv["anthropic_token"])
			}
			return []byte("sops-yk-new-store\n"), [32]byte{}, false, nil
		},
	}

	m := newTestDashboard(t, cfgDir, 100, 28, RouteProfileGeneral, deps)
	if err := m.state.stage.StageSecret("default", "anthropic_token", []byte("sk-yk-new-store")); err != nil {
		t.Fatal(err)
	}

	// Default nil discoverRecipients on commitSessionParams falls back to discoverAllRecipients.
	sess := startCommitSession(commitSessionParams{
		stage:      m.state.stage,
		configDir:  cfgDir,
		configPath: filepath.Join(cfgDir, "config.yaml"),
		homeDir:    home,
		prepareFn:  deps.PrepareSecretKeys,
	})
	res := <-sess.resultCh
	if res.err != nil {
		t.Fatalf("commit with YubiKey-only recipient failed: %v", res.err)
	}
	if !slices.Equal(gotRecips, []string{ykRecip}) {
		t.Fatalf("PrepareSecretKeys recipients = %v, want [%s]", gotRecips, ykRecip)
	}
	storeBytes, err := os.ReadFile(filepath.Join(cfgDir, "secrets", "default.enc.yaml"))
	if err != nil || string(storeBytes) != "sops-yk-new-store\n" {
		t.Fatalf("created store = (%q, %v), want sops-yk-new-store", string(storeBytes), err)
	}

	// Model-level startCommit & stageValidateDeps also combine Deps.DiscoverYubiKey.
	cfgDir2 := filepath.Join(t.TempDir(), "aide2")
	writeModalTestConfig(t, cfgDir2)
	var modelGotRecips []string
	deps2 := modalStubDeps()
	deps2.DiscoverRecipients = func() ([]secrets.AgeRecipient, error) { return nil, nil }
	deps2.DiscoverYubiKey = func() ([]string, error) { return []string{ykRecip}, nil }
	deps2.PrepareSecretKeys = func(_ string, _ map[string][]byte, recipients []string, _ *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		modelGotRecips = slices.Clone(recipients)
		return []byte("sops-model-yk\n"), [32]byte{}, false, nil
	}
	m2 := newTestDashboard(t, cfgDir2, 100, 28, RouteProfileGeneral, deps2)
	if err := m2.state.stage.StageSecret("default", "anthropic_token", []byte("sk-model-yk")); err != nil {
		t.Fatal(err)
	}
	if valErrs := m2.state.stage.Validate(m2.stageValidateDeps()); len(valErrs) != 0 {
		t.Fatalf("stageValidateDeps() with DiscoverYubiKey returned unexpected errors: %v", valErrs)
	}
	nextM, cmd := m2.startCommit(false, reviewAfterStay)
	m2 = mustModalModel(t, nextM)
	m2, _ = drainCmd(t, m2, cmd)
	if m2.review.commitErr != "" {
		t.Fatalf("m2.startCommit failed: %s", m2.review.commitErr)
	}
	if !slices.Equal(modelGotRecips, []string{ykRecip}) {
		t.Fatalf("model startCommit recipients = %v, want [%s]", modelGotRecips, ykRecip)
	}
}
