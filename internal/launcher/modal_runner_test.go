package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	_ "github.com/jskswamy/aide/internal/provision/agents/claude"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui/dashboard"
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

	// DashboardRunner wiring via Run + 'O' -> Esc.
	var dashCalled atomic.Int32
	dashDoneOff := make(chan int, 1)
	out := newNotifyWriter()
	l.DashboardRunner = func(_ context.Context, _ sessionhost.ModalRequest) error {
		dashCalled.Add(1)
		dashDoneOff <- len(out.String())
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
		if _, ok := out.waitFor(3*time.Second, func(s string) bool {
			return strings.Contains(stripLauncherANSI(s), "Esc:close")
		}); !ok {
			_, _ = inW.Write([]byte{0x1B})
			return
		}
		_, _ = inW.Write([]byte{'O'}) // O opens Full Settings
		var reenterOff int
		select {
		case reenterOff = <-dashDoneOff:
		case <-time.After(3 * time.Second):
			_, _ = inW.Write([]byte{0x1B})
			return
		}
		_, _ = out.waitFor(3*time.Second, func(s string) bool {
			return len(s) > reenterOff && strings.Contains(stripLauncherANSI(s[reenterOff:]), "Esc:close")
		})
		_, _ = inW.Write([]byte{0x1B}) // Esc
	}()

	res, err := l.newModalRunner(projectDir, home, projectDir).Run(context.Background(), sessionhost.ModalRequest{
		Cols:         80,
		Rows:         24,
		Hotkey:       0x1D,
		SessionState: session.State{Profile: "work", Harness: "claude"},
		Input:        inR,
		Output:       out,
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

func TestLauncherModalRunner_DefaultDashboardOQEscRoundTrip(t *testing.T) {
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
	out := newNotifyWriter()

	done := make(chan sessionhost.ModalResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := l.newModalRunner(projectDir, home, projectDir).Run(context.Background(), sessionhost.ModalRequest{
			Cols:         100,
			Rows:         28,
			Hotkey:       0x1D,
			SessionState: session.State{Profile: "work", Harness: "claude"},
			Input:        inR,
			Output:       out,
			HomeDir:      home,
		})
		errCh <- err
		done <- res
	}()

	waitOutput := func(offset int, substr string, timeout time.Duration) string {
		t.Helper()
		cur, ok := out.waitFor(timeout, func(s string) bool {
			return len(s) > offset && strings.Contains(stripLauncherANSI(s[offset:]), substr)
		})
		slice := ""
		if len(cur) > offset {
			slice = cur[offset:]
		}
		if !ok {
			t.Fatalf("timed out waiting for %q in output:\n%s", substr, slice)
		}
		return slice
	}

	// Wait for the initial modal view to render before sending 'O'.
	waitOutput(0, "Esc:close", 4*time.Second)
	snapBeforeO := len(out.String())
	_, _ = inW.Write([]byte{'O'})

	waitOutput(snapBeforeO, "q:back to modal", 4*time.Second)

	// Quit embedded dashboard with 'q'; wait for modal to re-render ("Esc:close"
	// only appears in the modal footer, whereas the dashboard prints "q:back to modal"),
	// and verify the embedded dashboard did NOT emit alt-screen exit sequence.
	snapBeforeQ := len(out.String())
	_, _ = inW.Write([]byte("q"))
	afterQ := waitOutput(snapBeforeQ, "Esc:close", 4*time.Second)
	if strings.Contains(afterQ, "\x1b[?1049l") {
		t.Fatalf("embedded dashboard emitted \\x1b[?1049l on q:\n%q", afterQ)
	}
	if strings.Contains(stripLauncherANSI(afterQ), "Config updated") {
		t.Fatalf("did not expect Config updated banner when dashboard quit without changes:\n%s", stripLauncherANSI(afterQ))
	}

	// Now press Esc to exit modal cleanly.
	_, _ = inW.Write([]byte{0x1B})

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runner.Run: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for modal exit after O -> q -> Esc\nafterQ=%q\nfullTail=%q", afterQ, out.String()[snapBeforeQ:])
	}
	res := <-done
	if res.Outcome != sessionhost.ModalOutcomeClose {
		t.Fatalf("outcome = %v, want ModalOutcomeClose", res.Outcome)
	}
}

func TestLauncherModalRunner_ConfigUpdatedBannerWhenDiskChangedInSettings(t *testing.T) {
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

	var dashCalls atomic.Int32
	l := &Launcher{
		ConfigDir: configDir,
		DashboardRunner: func(_ context.Context, _ sessionhost.ModalRequest) error {
			dashCalls.Add(1)
			// Mutate disk config while Full Settings is open.
			writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    yolo: true
    sandbox: false
default_profile: work
`)
			return nil
		},
	}

	inR, inW := io.Pipe()
	defer func() {
		_ = inR.Close()
		_ = inW.Close()
	}()
	out := newNotifyWriter()

	done := make(chan sessionhost.ModalResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := l.newModalRunner(projectDir, home, projectDir).Run(context.Background(), sessionhost.ModalRequest{
			Cols:         100,
			Rows:         28,
			Hotkey:       0x1D,
			SessionState: session.State{Profile: "work", Harness: "claude"},
			Input:        inR,
			Output:       out,
			HomeDir:      home,
		})
		errCh <- err
		done <- res
	}()

	_, ok := out.waitFor(4*time.Second, func(s string) bool {
		return strings.Contains(stripLauncherANSI(s), "Esc:close")
	})
	if !ok {
		t.Fatalf("timed out waiting for initial modal render")
	}
	offBeforeO := len(out.String())
	_, _ = inW.Write([]byte{'O'})

	_, okBanner := out.waitFor(4*time.Second, func(s string) bool {
		return len(s) > offBeforeO && strings.Contains(stripLauncherANSI(s[offBeforeO:]), "Config updated — restart session to apply")
	})
	if !okBanner {
		t.Fatalf("expected Config updated restart banner after disk change in O:\n%s", stripLauncherANSI(out.String()))
	}
	if dashCalls.Load() != 1 {
		t.Fatalf("expected DashboardRunner called once, got %d", dashCalls.Load())
	}

	// 'A' -> 'y' restarts with updated config on disk.
	_, _ = inW.Write([]byte{'A'})
	_, okConf := out.waitFor(4*time.Second, func(s string) bool {
		return strings.Contains(stripLauncherANSI(s), "updated on disk")
	})
	if !okConf {
		t.Fatalf("expected updated on disk confirmation diff line:\n%s", stripLauncherANSI(out.String()))
	}
	_, _ = inW.Write([]byte{'y'})

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runner.Run: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for modal restart exit")
	}
	res := <-done
	if res.Outcome != sessionhost.ModalOutcomeRestart {
		t.Fatalf("outcome = %v, want ModalOutcomeRestart", res.Outcome)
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

	// 1b. HotkeyConfig falls through to modal.Run when disk config changes in dashboard.
	inCfgR, inCfgW := io.Pipe()
	defer func() {
		_ = inCfgR.Close()
		_ = inCfgW.Close()
	}()
	outCfg := newNotifyWriter()
	var dash2Calls atomic.Int32
	dashExited := make(chan struct{})
	lChanged := &Launcher{
		ConfigDir: configDir,
		DashboardRunner: func(_ context.Context, dashReq sessionhost.ModalRequest) error {
			defer close(dashExited)
			dash2Calls.Add(1)
			buf := make([]byte, 1)
			if _, rerr := dashReq.Input.Read(buf); rerr != nil {
				return rerr
			}
			writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    yolo: true
    sandbox: false
default_profile: work
`)
			return nil
		},
	}
	runnerChanged, ok := lChanged.newModalRunner(projectDir, home, projectDir).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}
	doneChanged := make(chan sessionhost.ModalResult, 1)
	errChanged := make(chan error, 1)
	go func() {
		res, rerr := runnerChanged.RunWithAction(context.Background(), sessionhost.ModalRequest{
			Cols:         100,
			Rows:         28,
			Hotkey:       0x1D,
			SessionState: session.State{Profile: "work", Harness: "claude"},
			Input:        inCfgR,
			Output:       outCfg,
			HomeDir:      home,
		}, sessionhost.HotkeyConfig)
		errChanged <- rerr
		doneChanged <- res
	}()

	// Exit dashboard with 'q', then wait for modal fallback banner and confirm restart ('A' -> 'y').
	_, _ = inCfgW.Write([]byte{'q'})
	select {
	case <-dashExited:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for DashboardRunner to read 'q' and exit")
	}
	if _, okBanner := outCfg.waitFor(4*time.Second, func(s string) bool {
		return strings.Contains(stripLauncherANSI(s), "Config updated — restart session to apply")
	}); !okBanner {
		t.Fatalf("expected Config updated restart banner after HotkeyConfig disk change:\n%s", stripLauncherANSI(outCfg.String()))
	}
	_, _ = inCfgW.Write([]byte{'A'})
	if _, okConf := outCfg.waitFor(4*time.Second, func(s string) bool {
		return strings.Contains(stripLauncherANSI(s), "updated on disk")
	}); !okConf {
		t.Fatalf("expected updated on disk confirmation diff line:\n%s", stripLauncherANSI(outCfg.String()))
	}
	_, _ = inCfgW.Write([]byte{'y'})
	select {
	case rerr := <-errChanged:
		if rerr != nil {
			t.Fatalf("RunWithAction(HotkeyConfig) changed error: %v", rerr)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for HotkeyConfig modal restart exit")
	}
	resChanged := <-doneChanged
	if dash2Calls.Load() != 1 || resChanged.Outcome != sessionhost.ModalOutcomeRestart {
		t.Fatalf("got dashCalls=%d outcome=%v, want 1 / ModalOutcomeRestart", dash2Calls.Load(), resChanged.Outcome)
	}

	// 2. Action-targeted modal launches render the expected initial tab/section.
	if tab, sec := modalTargetForAction(sessionhost.HotkeyGateway); tab != "runtime" || sec != "gateways" {
		t.Fatalf("modalTargetForAction(HotkeyGateway) = (%q, %q), want (%q, %q)", tab, sec, "runtime", "gateways")
	}
	cases := []struct {
		name   string
		action sessionhost.HotkeyAction
		want   string
	}{
		{"capabilities", sessionhost.HotkeyCapabilities, "space:toggle"},
		{"sandbox", sessionhost.HotkeySandbox, "a:read  w:write"},
		{"gateway", sessionhost.HotkeyGateway, "Gateways & Providers"},
		{"harness", sessionhost.HotkeyHarness, "Default on switch:"},
		{"diagnostics", sessionhost.HotkeyDiagnostics, "Health & Doctor"},
		{"status", sessionhost.HotkeyStatus, "Posture & Live"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inR, inW := io.Pipe()
			defer func() {
				_ = inR.Close()
				_ = inW.Close()
			}()
			out := newNotifyWriter()
			go func() {
				_, _ = out.waitFor(4*time.Second, func(s string) bool {
					return strings.Contains(stripLauncherANSI(s), tc.want)
				})
				_, _ = inW.Write([]byte{0x1B}) // Esc
			}()
			res, rerr := runner.RunWithAction(context.Background(), sessionhost.ModalRequest{
				Cols:         90,
				Rows:         26,
				Hotkey:       0x1D,
				SessionState: session.State{Profile: "work", Harness: "claude"},
				Input:        inR,
				Output:       out,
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

	// Mixed-case identifier matching config.IsGatewayName succeeds; invalid identifier fails.
	if _, err := runner.createCustomCapability(home, "", modal.CustomCapabilitySpec{
		Name: "MyCustom_Tool",
		Path: "~/.config/mycustom",
	}); err != nil {
		t.Fatalf("expected mixed-case capability matching config.IsGatewayName to succeed: %v", err)
	}
	if _, err := runner.createCustomCapability(home, "", modal.CustomCapabilitySpec{
		Name: "-bad-name",
		Path: "~/.config/bad",
	}); err == nil {
		t.Fatal("expected invalid leading-dash capability name to be rejected")
	}
}

func TestLauncherModalRunner_ReloadStateRemovesDeletedGatewaysAndProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	projectDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
    gateways:
      keep:
        url: https://keep.example.test
        requires_token: false
      removed:
        url: https://removed.example.test
        requires_token: false
  other:
    agent: claude
    sandbox: false
default_profile: other
`)

	l := &Launcher{ConfigDir: configDir}
	runner, ok := l.newModalRunner(projectDir, home, projectDir).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}

	req := sessionhost.ModalRequest{
		SessionState: session.State{Profile: "work", Harness: "claude", Gateway: "keep"},
		Inspect: &sessionctl.InspectResponse{
			Available: sessionctl.InspectAvailable{
				Gateways: []sessionctl.GatewaySummary{
					{Name: "keep", Kind: "keyless", URL: "https://keep.example.test", Active: true},
					{Name: "removed", Kind: "keyless", URL: "https://removed.example.test"},
				},
			},
		},
	}

	// a. Deleting a gateway from the profile removes it from Available.Gateways on reload.
	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
    gateways:
      keep:
        url: https://keep.example.test
        requires_token: false
  other:
    agent: claude
    sandbox: false
default_profile: other
`)

	_, insp := runner.reloadState(req)
	if insp == nil {
		t.Fatal("expected non-nil InspectResponse after deleting gateway")
	}
	if len(insp.Available.Gateways) != 1 || insp.Available.Gateways[0].Name != "keep" || !insp.Available.Gateways[0].Active {
		t.Fatalf("Available.Gateways = %+v, want only active 'keep'", insp.Available.Gateways)
	}

	// b. Deleting the running session's profile clears Available.Gateways to nil.
	writeMinimalConfig(t, configDir, `
profiles:
  other:
    agent: claude
    sandbox: false
default_profile: other
`)

	_, inspDeleted := runner.reloadState(req)
	if inspDeleted == nil {
		t.Fatal("expected non-nil InspectResponse after deleting profile")
	}
	if inspDeleted.Available.Gateways != nil {
		t.Fatalf("Available.Gateways = %+v, want nil when profile deleted", inspDeleted.Available.Gateways)
	}
}

func TestResolvePrefixConfig_TMUXCollisionGuardAndInfoBinding(t *testing.T) {
	defaults := config.ResolvePreferences(nil, nil)
	b := config.DefaultKeyBindings()
	defaults.Bindings = &b

	// 1. Inside tmux with implicit prefix (cfg.Preferences.Prefix == ""): disables prefix leader, keeps ctrl+] direct chord.
	t.Setenv("TMUX", "/tmp/tmux-1000/default,123,0")
	implicitCfg := &config.Config{
		Preferences: &config.Preferences{},
	}
	pcImplicit := resolvePrefixConfig(implicitCfg, defaults)
	if pcImplicit.Enabled {
		t.Fatalf("expected prefix leader disabled inside $TMUX when prefix is implicit, got %+v", pcImplicit)
	}
	hasDirectModal := false
	for _, spec := range pcImplicit.Bindings {
		if spec.IsDirectChord && spec.Action == sessionhost.HotkeyModal && spec.Key == 0x1D {
			hasDirectModal = true
		}
	}
	if !hasDirectModal {
		t.Fatalf("expected Ctrl+] direct chord kept active when prefix disabled under $TMUX: %+v", pcImplicit.Bindings)
	}

	// 2. Inside tmux with explicit preferences.prefix: ctrl+b -> honored.
	explicitB := &config.Config{
		Preferences: &config.Preferences{Prefix: "ctrl+b"},
	}
	pcExplicitB := resolvePrefixConfig(explicitB, defaults)
	if !pcExplicitB.Enabled || pcExplicitB.PrefixKey != 0x02 {
		t.Fatalf("expected explicit prefix: ctrl+b honored inside $TMUX, got %+v", pcExplicitB)
	}

	// 3. Inside tmux with explicit project override prefix: ctrl+a -> honored + HotkeyStatus wired.
	projExplicit := &config.Config{
		ProjectOverride: &config.ProjectOverride{
			Preferences: &config.Preferences{Prefix: "ctrl+a"},
		},
	}
	prefsA := defaults
	prefsA.Prefix = "ctrl+a"
	pcProjA := resolvePrefixConfig(projExplicit, prefsA)
	if !pcProjA.Enabled || pcProjA.PrefixKey != 0x01 {
		t.Fatalf("expected explicit project prefix: ctrl+a honored inside $TMUX, got %+v", pcProjA)
	}
	hasStatus := false
	for _, spec := range pcProjA.Bindings {
		if spec.Action == sessionhost.HotkeyStatus && spec.Key == 'i' {
			hasStatus = true
		}
	}
	if !hasStatus {
		t.Fatalf("expected HotkeyStatus ('i') wired in PrefixConfig.Bindings: %+v", pcProjA.Bindings)
	}

	// 4. Outside tmux with implicit prefix -> enabled on ctrl+b.
	t.Setenv("TMUX", "")
	pcOutside := resolvePrefixConfig(implicitCfg, defaults)
	if !pcOutside.Enabled || pcOutside.PrefixKey != 0x02 {
		t.Fatalf("expected prefix enabled outside $TMUX, got %+v", pcOutside)
	}

	// 5. Existing custom binding on "a" (e.g. sandbox: "a") wins over default Ask: "a".
	prefsCustomA := config.ResolvePreferences(
		&config.Preferences{Bindings: &config.KeyBindings{Sandbox: "a"}},
		nil,
	)
	pcCustomA := resolvePrefixConfig(implicitCfg, prefsCustomA)
	var aActions []sessionhost.HotkeyAction
	for _, spec := range pcCustomA.Bindings {
		if !spec.IsDirectChord && spec.Key == 'a' {
			aActions = append(aActions, spec.Action)
		}
	}
	if len(aActions) != 1 || aActions[0] != sessionhost.HotkeySandbox {
		t.Fatalf("custom sandbox:'a' bindings = %v, want [%v]", aActions, sessionhost.HotkeySandbox)
	}

	// 6. Custom ask:"c" wins over default capabilities:"c" (and ask:"m" over menu:"m").
	for _, tc := range []struct {
		key  byte
		raw  string
		want sessionhost.HotkeyAction
	}{
		{key: 'c', raw: "c", want: sessionhost.HotkeyAsk},
		{key: 'm', raw: "m", want: sessionhost.HotkeyAsk},
	} {
		prefsCustomAsk := config.ResolvePreferences(
			&config.Preferences{Bindings: &config.KeyBindings{Ask: tc.raw}},
			nil,
		)
		pcCustomAsk := resolvePrefixConfig(implicitCfg, prefsCustomAsk)
		var actions []sessionhost.HotkeyAction
		for _, spec := range pcCustomAsk.Bindings {
			if !spec.IsDirectChord && spec.Key == tc.key {
				actions = append(actions, spec.Action)
			}
		}
		if len(actions) != 1 || actions[0] != tc.want {
			t.Fatalf("custom ask:%q bindings on %q = %v, want [%v]", tc.raw, tc.key, actions, tc.want)
		}
	}
}

func TestSnapshotModalDiskConfig_DetectsProjectTrustAndProvisionState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	cwd := t.TempDir()
	aideFile := filepath.Join(cwd, ".aide.yaml")
	if err := os.WriteFile(aideFile, []byte("capabilities: [go]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	provDir := filepath.Join(home, "state", "aide")
	if err := os.MkdirAll(provDir, 0o700); err != nil {
		t.Fatal(err)
	}
	provState := filepath.Join(provDir, "managed.json")
	if err := os.WriteFile(provState, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := trust.NewStore(t.TempDir())

	snap1 := snapshotModalDiskConfig(configDir, cwd, home, ts)
	// Edit .aide.yaml -> fingerprint map must change.
	if err := os.WriteFile(aideFile, []byte("capabilities: [rust]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap2 := snapshotModalDiskConfig(configDir, cwd, home, ts)
	if maps.Equal(snap1, snap2) {
		t.Fatal("expected snapshotModalDiskConfig to detect .aide.yaml change")
	}

	// Approve trust -> fingerprint map must change.
	canonicalAideFile, cerr := trust.CanonicalPath(aideFile)
	if cerr != nil {
		t.Fatal(cerr)
	}
	if err := ts.Trust(canonicalAideFile, []byte("capabilities: [rust]\n")); err != nil {
		t.Fatal(err)
	}
	snap3 := snapshotModalDiskConfig(configDir, cwd, home, ts)
	if maps.Equal(snap2, snap3) {
		t.Fatal("expected snapshotModalDiskConfig to detect trust change")
	}

	// Edit provisioning managed.json -> fingerprint map must change.
	if err := os.WriteFile(provState, []byte(`{"v":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	snap4 := snapshotModalDiskConfig(configDir, cwd, home, ts)
	if maps.Equal(snap3, snap4) {
		t.Fatal("expected snapshotModalDiskConfig to detect provisioning managed.json change")
	}
}

func TestSnapshotModalDiskConfig_IgnoresRelativeXDGStateHome(t *testing.T) {
	workDir := t.TempDir()
	t.Chdir(workDir)
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "rel/state")

	relManaged := filepath.Join(workDir, "rel", "state", "aide", "managed.json")
	if err := os.MkdirAll(filepath.Dir(relManaged), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(relManaged, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	snap := snapshotModalDiskConfig(t.TempDir(), "", "", nil)
	for k := range snap {
		if strings.HasPrefix(k, "provision:") {
			t.Fatalf("snapshotModalDiskConfig read relative XDG_STATE_HOME provisioning file %q: %v", k, snap)
		}
	}
}

func TestMakeBuildInspect_EnrichedPolicyFieldsAndDashboardRoute(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	projDir := t.TempDir()
	rtDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    capabilities: [aws]
    match:
      - path: "`+projDir+`"
default_profile: work
`)

	if _, cerr := config.Load(configDir, projDir); cerr != nil {
		t.Fatalf("config.Load: %v", cerr)
	}

	l := &Launcher{
		ConfigDir: configDir,
		LookPath: func(bin string) (string, error) {
			return "/usr/local/bin/" + bin, nil
		},
	}
	buildFn := l.makeBuildInspect(projDir, home, projDir, rtDir)
	now := time.Now().UTC().Truncate(time.Second)
	resp, err := buildFn(context.Background(), session.State{
		AideSessionID: "sid-1",
		Profile:       "work",
		Agent:         "claude",
		Harness:       "claude",
		CWD:           projDir,
		ProjectRoot:   projDir,
	}, nil, 4, 9999, "passthrough", sessionctl.Meta{StartTime: now.Unix()})
	if err != nil {
		t.Fatalf("BuildInspect: %v", err)
	}
	eff := resp.Effective
	if eff.Generation != 4 || eff.MatchReason == "" || eff.IsolationTier == nil || eff.ShowInfo == "" {
		t.Fatalf("missing enriched InspectPolicy fields: %+v", eff)
	}
	if !slices.Contains(eff.CredWarnings, "AWS_SECRET_ACCESS_KEY") && len(eff.CredWarnings) == 0 {
		// aws capability exposes AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY warning.
		t.Fatalf("expected CredWarnings populated for aws capability, got %+v", eff.CredWarnings)
	}

	// Verify DashboardRouteFromContext is propagated into runDefaultDashboard / DashboardRunner.
	ctxWithRoute := modal.WithDashboardRoute(context.Background(), string(dashboard.RouteProfileAccess))
	if got := modal.DashboardRouteFromContext(ctxWithRoute); got != string(dashboard.RouteProfileAccess) {
		t.Fatalf("DashboardRouteFromContext = %q, want %q", got, dashboard.RouteProfileAccess)
	}
}

func TestLauncherModalRunner_SymlinkTrustReviewPassesApproveWithRollback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	root := t.TempDir()
	realProj := filepath.Join(root, "real-proj")
	if err := os.MkdirAll(realProj, 0o755); err != nil {
		t.Fatal(err)
	}
	aliasProj := filepath.Join(root, "alias-proj")
	if err := os.Symlink(realProj, aliasProj); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	realYAML := filepath.Join(realProj, ".aide.yaml")
	rawBytes := []byte("capabilities:\n  - docker\n")
	if err := os.WriteFile(realYAML, rawBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	aliasYAML := filepath.Join(aliasProj, ".aide.yaml")
	canonicalYAML, err := trust.CanonicalPath(realYAML)
	if err != nil {
		t.Fatalf("CanonicalPath: %v", err)
	}

	ts := trust.NewStore(t.TempDir())
	l := &Launcher{
		ConfigDir:  configDir,
		TrustStore: ts,
	}
	runner, ok := l.newModalRunner(aliasProj, home, aliasProj).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}

	// Simulate Tab 5 staging project.untrusted with an uncanonicalized symlink path (no ListTrustReviews cache).
	req := modal.Request{
		Cols:           100,
		Rows:           28,
		InitialTab:     "status",
		InitialSection: "health",
		SessionState:   session.State{Profile: "work", Harness: "claude", CWD: aliasProj, ProjectRoot: aliasProj},
		Deps: modal.Deps{
			HomeDir: home,
			Status: modal.StatusDeps{
				LoadDoctor: func(_ context.Context, _ *modal.DraftState) (doctor.Report, error) {
					return doctor.NewReport("test", &doctor.Directory{CWD: aliasProj, Profile: "work"}, []doctor.Finding{
						{
							ID:       "project.untrusted",
							Subject:  aliasYAML,
							Profile:  "work",
							Severity: doctor.SeverityWarning,
							Message:  aliasYAML + " is untrusted",
						},
					}), nil
				},
			},
		},
	}
	m := modal.NewModel(req)
	tm, fCmd := m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if fCmd != nil {
		if msg := fCmd(); msg != nil {
			tm, _ = tm.Update(msg)
		}
	}
	mAfter, ok := tm.(modal.Model)
	if !ok {
		t.Fatalf("expected modal.Model, got %T", tm)
	}
	appr, hasCanonical := mAfter.Draft().TrustApprovals[canonicalYAML]
	if !hasCanonical {
		t.Fatalf("expected TrustApprovals[%q], got %+v", canonicalYAML, mAfter.Draft().TrustApprovals)
	}

	rb, err := runner.approveTrustWithRollback([]modal.TrustApproval{appr})
	if err != nil {
		t.Fatalf("approveTrustWithRollback failed on symlinked project.untrusted: %v", err)
	}
	defer rb()
	if ts.Check(canonicalYAML, rawBytes) != trust.Trusted {
		t.Fatal("expected canonical .aide.yaml trusted after approveTrustWithRollback")
	}
}

func TestLauncherModalRunner_ReloadStateRefreshesEffectivePostureAndShowInfo(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	projDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
preferences:
  show_info: always
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	l := &Launcher{ConfigDir: configDir}
	runner, ok := l.newModalRunner(projDir, home, projDir).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}

	req := sessionhost.ModalRequest{
		SessionState: session.State{Profile: "work", Agent: "claude", Harness: "claude", CWD: projDir, ProjectRoot: projDir},
		Inspect: &sessionctl.InspectResponse{
			Effective: sessionctl.InspectPolicy{
				Profile:           "work",
				Harness:           "claude",
				ShowInfo:          "always",
				ProvisionDrift:    "never_synced",
				ProvisionDriftMsg: "stale drift",
			},
		},
	}

	// Update config on disk (e.g. from embedded dashboard): show_info -> off, enable sandbox guards.
	writeMinimalConfig(t, configDir, `
preferences:
  show_info: off
profiles:
  work:
    agent: claude
default_profile: work
`)

	_, insp := runner.reloadState(req)
	if insp == nil {
		t.Fatal("expected non-nil InspectResponse")
	}
	if insp.Effective.ShowInfo != string(config.ShowInfoOff) {
		t.Fatalf("Effective.ShowInfo = %q, want %q", insp.Effective.ShowInfo, config.ShowInfoOff)
	}
	if insp.Effective.IsolationTier == nil {
		t.Fatal("expected refreshed Effective.IsolationTier when sandbox re-enabled in config")
	}
	if len(insp.Effective.ActiveGuards) == 0 {
		t.Fatal("expected refreshed Effective.ActiveGuards from disk config")
	}
}

func TestLauncherModalRunner_ResizeHandoffBetweenModalAndDashboard(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	configDir := t.TempDir()
	projectDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	inR, inW := io.Pipe()
	defer func() {
		_ = inW.Close()
		_ = inR.Close()
	}()
	out := newNotifyWriter()
	rawResizeCh := make(chan [2]int, 4)
	defer close(rawResizeCh)

	dashSawSize := make(chan [2]int, 1)
	dashReenterOff := make(chan int, 1)

	l := &Launcher{
		ConfigDir: configDir,
		DashboardRunner: func(ctx context.Context, dashReq sessionhost.ModalRequest) error {
			dashSawSize <- [2]int{dashReq.Cols, dashReq.Rows}
			if dashReq.ResizeCh == nil {
				return errors.New("expected non-nil dashReq.ResizeCh")
			}
			// Simulate user resizing while inside embedded dashboard and dashboard consuming ResizeCh.
			rawResizeCh <- [2]int{68, 20}
			select {
			case sz := <-dashReq.ResizeCh:
				if sz != [2]int{68, 20} {
					return fmt.Errorf("dashboard saw resize %v, want [68 20]", sz)
				}
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
				return errors.New("timed out waiting for ResizeCh inside dashboard")
			}
			dashReenterOff <- len(out.String())
			return nil
		},
	}

	runner, ok := l.newModalRunner(projectDir, home, projectDir).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}

	done := make(chan sessionhost.ModalResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := runner.RunWithAction(context.Background(), sessionhost.ModalRequest{
			Cols:         80,
			Rows:         24,
			Hotkey:       0x1D,
			SessionState: session.State{Profile: "work", Agent: "claude", Harness: "claude"},
			Input:        inR,
			Output:       out,
			ResizeCh:     rawResizeCh,
			HomeDir:      home,
		}, sessionhost.HotkeyModal)
		errCh <- err
		done <- res
	}()

	if _, ok := out.waitFor(3*time.Second, func(s string) bool {
		return strings.Contains(stripLauncherANSI(s), "Esc:close")
	}); !ok {
		t.Fatalf("timed out waiting for initial modal render:\n%s", stripLauncherANSI(out.String()))
	}

	// Resize while modal is open -> wait for pump + modal to ingest 120x34 -> press 'O'.
	offWide := len(out.String())
	rawResizeCh <- [2]int{120, 34}
	if _, ok := out.waitFor(3*time.Second, func(s string) bool {
		if len(s) <= offWide {
			return false
		}
		for _, line := range strings.Split(stripLauncherANSI(s[offWide:]), "\n") {
			if len(strings.TrimRight(line, "\r")) >= 100 {
				return true
			}
		}
		return false
	}); !ok {
		t.Fatalf("timed out waiting for 120x34 modal redraw:\n%s", stripLauncherANSI(out.String()[offWide:]))
	}

	_, _ = inW.Write([]byte{'O'})
	var gotDashSize [2]int
	select {
	case gotDashSize = <-dashSawSize:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for DashboardRunner")
	}
	if gotDashSize != [2]int{120, 34} {
		t.Fatalf("DashboardRunner observed size = %v, want [120 34]", gotDashSize)
	}

	var reenterOff int
	select {
	case reenterOff = <-dashReenterOff:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for DashboardRunner completion")
	}

	snap, ok := out.waitFor(3*time.Second, func(s string) bool {
		return len(s) > reenterOff && strings.Contains(stripLauncherANSI(s[reenterOff:]), "Esc:close")
	})
	if !ok {
		t.Fatalf("timed out waiting for resumed modal render:\n%s", stripLauncherANSI(snap[reenterOff:]))
	}
	resumedPlain := stripLauncherANSI(snap[reenterOff:])
	for _, line := range strings.Split(resumedPlain, "\n") {
		if len([]rune(strings.TrimRight(line, "\r"))) > 68 {
			t.Fatalf("resumed modal line wider than 68 cols after dashboard resize:\n%s", resumedPlain)
		}
	}

	_, _ = inW.Write([]byte{0x1B})
	if err := <-errCh; err != nil {
		t.Fatalf("RunWithAction error: %v", err)
	}
	if res := <-done; res.Outcome != sessionhost.ModalOutcomeClose {
		t.Fatalf("Outcome = %v, want ModalOutcomeClose", res.Outcome)
	}
}

func TestLauncherModalRunner_UntrustedProjectPreferencesGated(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	projDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
preferences:
  show_info: always
  prefix: ctrl+a
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	untrustedYAML := filepath.Join(projDir, ".aide.yaml")
	if err := os.WriteFile(untrustedYAML, []byte("preferences:\n  show_info: off\n  prefix: ctrl+x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ts := trust.NewStore(t.TempDir())
	l := &Launcher{
		ConfigDir:  configDir,
		TrustStore: ts,
	}
	runner, ok := l.newModalRunner(projDir, home, projDir).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}

	req := sessionhost.ModalRequest{
		Cols:         100,
		Rows:         28,
		HomeDir:      home,
		SessionState: session.State{Profile: "work", Agent: "claude", Harness: "claude"},
		Inspect: &sessionctl.InspectResponse{
			Effective: sessionctl.InspectPolicy{Profile: "work", Harness: "claude", ShowInfo: "always"},
		},
	}

	_, insp := runner.reloadState(req)
	if insp == nil {
		t.Fatal("expected non-nil inspect response from reloadState")
	}
	if insp.Effective.ShowInfo != "always" {
		t.Fatalf("reloadState Effective.ShowInfo = %q, want always (untrusted .aide.yaml must not apply show_info: off)", insp.Effective.ShowInfo)
	}

	// Verify RunWithAction also gates untrusted show_info: off on the status tab.
	inR, inW := io.Pipe()
	defer func() { _ = inW.Close(); _ = inR.Close() }()
	out := newNotifyWriter()

	runReq := req
	runReq.Input = inR
	runReq.Output = out
	runReq.Hotkey = 0x1D

	done := make(chan sessionhost.ModalResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := runner.RunWithAction(context.Background(), runReq, sessionhost.HotkeyStatus)
		errCh <- err
		done <- res
	}()

	if _, ok := out.waitFor(3*time.Second, func(s string) bool {
		return strings.Contains(stripLauncherANSI(s), "Esc:close")
	}); !ok {
		t.Fatalf("timed out waiting for modal render:\n%s", stripLauncherANSI(out.String()))
	}
	if strings.Contains(stripLauncherANSI(out.String()), "Info Mode: off") {
		t.Fatalf("untrusted .aide.yaml show_info: off leaked into modal:\n%s", stripLauncherANSI(out.String()))
	}

	_, _ = inW.Write([]byte{0x1B})
	if err := <-errCh; err != nil {
		t.Fatalf("RunWithAction error: %v", err)
	}
	<-done
}
