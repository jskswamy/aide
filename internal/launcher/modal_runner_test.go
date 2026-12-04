package launcher

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
	_ "github.com/jskswamy/aide/internal/provision/agents/claude"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui/modal"
)

var launcherANSIRE = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func stripLauncherANSI(s string) string {
	return launcherANSIRE.ReplaceAllString(s, "")
}

func TestLauncher_LaunchWiresDefaultModalRunner(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	cwd := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	var capturedCfg sessionhost.Config
	l := &Launcher{
		ConfigDir:   configDir,
		LookPath:    func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive: true,
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if capturedCfg.ModalRunner == nil {
		t.Fatal("expected Launch to wire shCfg.ModalRunner")
	}
	if _, ok := capturedCfg.ModalRunner.(*launcherModalRunner); !ok {
		t.Fatalf("expected *launcherModalRunner, got %T", capturedCfg.ModalRunner)
	}
	if capturedCfg.ModalRunnerWithAction == nil {
		t.Fatal("expected Launch to wire shCfg.ModalRunnerWithAction")
	}
}

func TestLauncherModalRunner_TrustReviewRollbackAndTamperCheck(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	projectDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	aideYAML := filepath.Join(projectDir, ".aide.yaml")
	origBytes := []byte("capabilities:\n  - docker\n")
	if err := os.WriteFile(aideYAML, origBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	ts := trust.NewStore(t.TempDir())
	l := &Launcher{
		ConfigDir:  configDir,
		TrustStore: ts,
	}
	runner, ok := l.newModalRunner(projectDir, home, projectDir).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}

	// 1. ListTrustReviews returns untrusted .aide.yaml with canonical path & SHA256.
	reviews, err := runner.listTrustReviews(context.Background())
	if err != nil {
		t.Fatalf("listTrustReviews: %v", err)
	}
	if len(reviews) != 1 || reviews[0].Status != "untrusted" {
		t.Fatalf("unexpected reviews: %+v", reviews)
	}
	rev := reviews[0]
	if !strings.Contains(rev.Summary, "docker") || len(rev.DiffLines) == 0 {
		t.Fatalf("expected trust review summary & diff lines, got %+v", rev)
	}

	// 2. approveTrustWithRollback approves & rolls back cleanly.
	approvals := []modal.TrustApproval{{
		Path:     rev.Path,
		SHA256:   rev.SHA256,
		Contents: rev.RawBytes,
	}}
	rb, err := runner.approveTrustWithRollback(approvals)
	if err != nil {
		t.Fatalf("approveTrustWithRollback: %v", err)
	}
	if ts.Check(rev.Path, origBytes) != trust.Trusted {
		t.Fatal("expected file trusted before rollback")
	}
	rb()
	if ts.Check(rev.Path, origBytes) != trust.Untrusted {
		t.Fatal("expected file reverted to untrusted after rollback")
	}

	// 3. Denied status also rolls back to Denied.
	if err := ts.Deny(rev.Path); err != nil {
		t.Fatal(err)
	}
	rbDenied, err := runner.approveTrustWithRollback(approvals)
	if err != nil {
		t.Fatalf("approveTrustWithRollback from denied: %v", err)
	}
	if ts.Check(rev.Path, origBytes) != trust.Trusted {
		t.Fatal("expected file trusted before denied rollback")
	}
	rbDenied()
	if ts.Check(rev.Path, origBytes) != trust.Denied {
		t.Fatal("expected file reverted to denied after rollback")
	}

	// 4. Tampering on disk after review rejects approval via SHA256 check.
	if err := os.WriteFile(aideYAML, []byte("capabilities:\n  - ssh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.approveTrustWithRollback(approvals); err == nil || !strings.Contains(err.Error(), "changed on disk") {
		t.Fatalf("expected SHA-256 mismatch error on disk tamper, got %v", err)
	}
}

func TestLauncherModalRunner_SecretStoresAndZeroPlaintext(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	cwd := t.TempDir()

	td := repoTestdataDir(t)
	secretsDir := filepath.Join(configDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	encData, err := os.ReadFile(filepath.Join(td, "test-secrets.enc.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "work.enc.yaml"), encData, 0o600); err != nil {
		t.Fatal(err)
	}

	l := &Launcher{ConfigDir: configDir}
	runner, ok := l.newModalRunner(cwd, home, cwd).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}

	stores, err := runner.listSecretStores()
	if err != nil {
		t.Fatalf("listSecretStores: %v", err)
	}
	if len(stores) != 1 || stores[0] != "work" {
		t.Fatalf("stores = %v, want [work]", stores)
	}

	keys, err := runner.listSecretKeys("work")
	if err != nil {
		t.Fatalf("listSecretKeys: %v", err)
	}
	if len(keys) == 0 {
		t.Fatal("expected key names from encrypted YAML without decryption")
	}

	if _, err := runner.listSecretKeys("../evil"); err == nil {
		t.Fatal("expected path traversal store name rejected")
	}
}

func TestLauncherModalRunner_DirectoryGrantsAndDashboardHook(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	projectDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	extraDir := t.TempDir()
	l := &Launcher{ConfigDir: configDir}
	runner, ok := l.newModalRunner(projectDir, home, projectDir).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}

	// ScopeSession must NOT mutate Claude settings.
	if err := runner.applyDirectoryGrants(context.Background(), "work", &session.ChangeSet{Scope: session.ScopeSession}, []modal.DirectoryGrantIntent{{Path: extraDir, Write: true}}); err != nil {
		t.Fatalf("ScopeSession applyDirectoryGrants error = %v", err)
	}
	claudeSettings := filepath.Join(projectDir, ".claude", "settings.local.json")
	if _, err := os.Stat(claudeSettings); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ScopeSession should not write %s", claudeSettings)
	}

	// ScopeProject grants directory into Claude project settings.
	if err := runner.applyDirectoryGrants(context.Background(), "work", &session.ChangeSet{Scope: session.ScopeProject}, []modal.DirectoryGrantIntent{{Path: extraDir, Write: true}}); err != nil {
		t.Fatalf("ScopeProject applyDirectoryGrants error = %v", err)
	}
	raw, err := os.ReadFile(claudeSettings)
	if err != nil {
		t.Fatalf("expected %s written: %v", claudeSettings, err)
	}
	if !strings.Contains(string(raw), extraDir) {
		t.Fatalf("expected %s in %s, got:\n%s", extraDir, claudeSettings, string(raw))
	}

	// Revoke removes it cleanly.
	if err := runner.applyDirectoryGrants(context.Background(), "work", &session.ChangeSet{Scope: session.ScopeProject}, []modal.DirectoryGrantIntent{{Path: extraDir, Revoke: true}}); err != nil {
		t.Fatalf("revoke applyDirectoryGrants error = %v", err)
	}
	rawAfter, err := os.ReadFile(claudeSettings)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAfter), extraDir) {
		t.Fatalf("expected %s revoked from %s, got:\n%s", extraDir, claudeSettings, string(rawAfter))
	}

	// DashboardRunner wiring via Run + Ctrl+O -> Esc.
	var dashCalled atomic.Int32
	l.DashboardRunner = func(_ context.Context, _ sessionhost.ModalRequest) error {
		dashCalled.Add(1)
		return nil
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = inR.Close()
		_ = inW.Close()
	}()
	go func() {
		_, _ = inW.Write([]byte{0x0F}) // Ctrl+O
		// Wait briefly for dashboard callback before sending Esc.
		for dashCalled.Load() == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		_, _ = inW.Write([]byte{0x1B}) // Esc
	}()

	res, err := l.newModalRunner(projectDir, home, projectDir).Run(context.Background(), sessionhost.ModalRequest{
		Cols:         80,
		Rows:         24,
		Hotkey:       0x1D,
		SessionState: session.State{Profile: "work", Harness: "claude"},
		Input:        inR,
		Output:       io.Discard,
		HomeDir:      home,
	})
	if err != nil {
		t.Fatalf("runner.Run: %v", err)
	}
	if dashCalled.Load() != 1 || res.Outcome != sessionhost.ModalOutcomeClose {
		t.Fatalf("got dashCalled=%d outcome=%v, want 1 / Close", dashCalled.Load(), res.Outcome)
	}
	_ = config.DefaultProfileName // keep config import explicit
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestLauncherModalRunner_DefaultDashboardCtrlOQEscRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("NO_COLOR", "1")
	configDir := t.TempDir()
	projectDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	l := &Launcher{ConfigDir: configDir, Version: "test"}
	inR, inW := io.Pipe()
	defer func() {
		_ = inR.Close()
		_ = inW.Close()
	}()
	var out syncBuffer

	done := make(chan sessionhost.ModalResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := l.newModalRunner(projectDir, home, projectDir).Run(context.Background(), sessionhost.ModalRequest{
			Cols:         100,
			Rows:         28,
			Hotkey:       0x1D,
			SessionState: session.State{Profile: "work", Harness: "claude"},
			Input:        inR,
			Output:       &out,
			HomeDir:      home,
		})
		errCh <- err
		done <- res
	}()

	waitOutput := func(offset int, substr string, timeout time.Duration) string {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			cur := out.String()
			if len(cur) > offset && strings.Contains(stripLauncherANSI(cur[offset:]), substr) {
				return cur[offset:]
			}
			time.Sleep(10 * time.Millisecond)
		}
		cur := out.String()
		slice := ""
		if len(cur) > offset {
			slice = cur[offset:]
		}
		t.Fatalf("timed out waiting for %q in output:\n%s", substr, slice)
		return ""
	}

	// Wait for the initial modal view to render before sending Ctrl+O.
	waitOutput(0, "Esc:close", 4*time.Second)
	snapBeforeCtrlO := len(out.String())
	_, _ = inW.Write([]byte{0x0F})

	waitOutput(snapBeforeCtrlO, "Profiles & Match Rules", 4*time.Second)

	// Quit embedded dashboard with 'q'; wait for modal to re-render ("Esc:close"
	// only appears in the modal footer, whereas the dashboard prints "q/Esc/Ctrl+C:back to modal"),
	// and verify the embedded dashboard did NOT emit alt-screen exit sequence.
	snapBeforeQ := len(out.String())
	_, _ = inW.Write([]byte("q"))
	afterQ := waitOutput(snapBeforeQ, "Esc:close", 4*time.Second)
	if strings.Contains(afterQ, "\x1b[?1049l") {
		t.Fatalf("embedded dashboard emitted \\x1b[?1049l on q:\n%q", afterQ)
	}

	// Now press Esc to exit modal cleanly.
	_, _ = inW.Write([]byte{0x1B})

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runner.Run: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for modal exit after Ctrl+O -> q -> Esc\nafterQ=%q\nfullTail=%q", afterQ, out.String()[snapBeforeQ:])
	}
	res := <-done
	if res.Outcome != sessionhost.ModalOutcomeClose {
		t.Fatalf("outcome = %v, want ModalOutcomeClose", res.Outcome)
	}
}

func TestLauncherModalRunner_RunWithActionRoutingAndDirectConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("NO_COLOR", "1")
	configDir := t.TempDir()
	projectDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	// 1. HotkeyConfig invokes DashboardRunner directly and returns ModalOutcomeClose.
	var dashCalls atomic.Int32
	l := &Launcher{
		ConfigDir: configDir,
		DashboardRunner: func(_ context.Context, _ sessionhost.ModalRequest) error {
			dashCalls.Add(1)
			return nil
		},
	}
	runner, ok := l.newModalRunner(projectDir, home, projectDir).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}
	cfgRes, err := runner.RunWithAction(context.Background(), sessionhost.ModalRequest{
		Cols:         80,
		Rows:         24,
		SessionState: session.State{Profile: "work", Harness: "claude"},
		Output:       io.Discard,
		HomeDir:      home,
	}, sessionhost.HotkeyConfig)
	if err != nil {
		t.Fatalf("RunWithAction(HotkeyConfig): %v", err)
	}
	if dashCalls.Load() != 1 || cfgRes.Outcome != sessionhost.ModalOutcomeClose {
		t.Fatalf("got dashCalls=%d outcome=%v, want 1 / Close", dashCalls.Load(), cfgRes.Outcome)
	}

	// 2. Action-targeted modal launches render the expected initial tab/section.
	cases := []struct {
		name   string
		action sessionhost.HotkeyAction
		want   string
	}{
		{"capabilities", sessionhost.HotkeyCapabilities, "space:toggle"},
		{"sandbox", sessionhost.HotkeySandbox, "a:read  w:write"},
		{"gateway", sessionhost.HotkeyGateway, "Auto-approve"},
		{"harness", sessionhost.HotkeyHarness, "Default on switch:"},
		{"diagnostics", sessionhost.HotkeyDiagnostics, "Usage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inR, inW := io.Pipe()
			defer func() {
				_ = inR.Close()
				_ = inW.Close()
			}()
			var out syncBuffer
			go func() {
				time.Sleep(50 * time.Millisecond)
				_, _ = inW.Write([]byte{0x1B}) // Esc
			}()
			res, rerr := runner.RunWithAction(context.Background(), sessionhost.ModalRequest{
				Cols:         90,
				Rows:         26,
				Hotkey:       0x1D,
				SessionState: session.State{Profile: "work", Harness: "claude"},
				Input:        inR,
				Output:       &out,
				HomeDir:      home,
			}, tc.action)
			if rerr != nil {
				t.Fatalf("RunWithAction(%v): %v", tc.action, rerr)
			}
			if res.Outcome != sessionhost.ModalOutcomeClose {
				t.Fatalf("outcome = %v, want Close", res.Outcome)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("action %v output missing %q:\n%s", tc.action, tc.want, out.String())
			}
		})
	}
}

func TestLauncherModalRunner_CreateCustomCapability(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	projectDir := t.TempDir()

	initCfg := &config.Config{
		ProfileSchema:  true,
		DefaultContext: "work",
		Agents: map[string]config.AgentDef{
			"claude": {Binary: "claude"},
		},
		Contexts: map[string]config.Context{
			"work": {Agent: "claude"},
		},
	}
	if err := config.WriteConfigTo(initCfg, filepath.Join(configDir, "config.yaml")); err != nil {
		t.Fatalf("WriteConfigTo: %v", err)
	}

	l := &Launcher{ConfigDir: configDir}
	runner, ok := l.newModalRunner(projectDir, home, projectDir).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}

	// Reject built-in collision.
	if _, err := runner.createCustomCapability(home, "", modal.CustomCapabilitySpec{
		Name:  "ssh",
		Path:  "~/custom-ssh",
		Write: false,
	}); err == nil {
		t.Fatal("expected built-in capability collision error")
	}

	// Reject aide-control write path.
	if _, err := runner.createCustomCapability(home, "", modal.CustomCapabilitySpec{
		Name:  "bad-ctrl",
		Path:  "~/.config/aide",
		Write: true,
	}); err == nil {
		t.Fatal("expected aide-control path rejection")
	}

	// Valid custom writable capability persists to sandbox.yaml and loads back.
	created, err := runner.createCustomCapability(home, "", modal.CustomCapabilitySpec{
		Name:  "rex-custom",
		Path:  filepath.Join(home, ".config", "rex"),
		Write: true,
	})
	if err != nil {
		t.Fatalf("createCustomCapability: %v", err)
	}
	if created.Name != "rex-custom" || len(created.Writable) != 1 || created.Writable[0] != "~/.config/rex" {
		t.Fatalf("unexpected created capability: %+v", created)
	}

	loaded, err := config.Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	def, exists := loaded.Capabilities["rex-custom"]
	if !exists || len(def.Writable) != 1 || def.Writable[0] != "~/.config/rex" {
		t.Fatalf("persisted capability missing or wrong: %+v (exists=%v)", def, exists)
	}

	// Duplicate custom capability name is rejected.
	if _, err := runner.createCustomCapability(home, "", modal.CustomCapabilitySpec{
		Name:  "rex-custom",
		Path:  "~/.config/rex",
		Write: true,
	}); err == nil {
		t.Fatal("expected duplicate custom capability error")
	}
}
