package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/creack/pty"
	"github.com/jskswamy/aide/internal/approvalstore"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/trust"
)

func setupMutateRestartFixture(t *testing.T) (home, cfgHome, stateDir, repoDir string) {
	t.Helper()
	home, stateDir, repoDir = setupIsolatedSessionCtlEnv(t)
	cfgHome = os.Getenv("XDG_CONFIG_HOME")
	aideCfgDir := filepath.Join(cfgHome, "aide")
	profDir := filepath.Join(aideCfgDir, "profiles")
	if err := os.MkdirAll(profDir, 0o700); err != nil {
		t.Fatal(err)
	}
	globalYAML := "default_profile: default\nagents:\n  claude:\n    binary: claude\n"
	if err := os.WriteFile(filepath.Join(aideCfgDir, "config.yaml"), []byte(globalYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	profileYAML := `agent: claude
sandbox: false
gateways:
  gw-a:
    base_url: http://127.0.0.1:18081
    harnesses: [claude]
  gw-b:
    base_url: http://127.0.0.1:18082
    harnesses: [claude]
gateway_choice:
  claude: gw-a
`
	if err := os.WriteFile(filepath.Join(profDir, "default.yaml"), []byte(profileYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, cfgHome, stateDir, repoDir
}

func TestRestartCmd_BridgeStdinAndExit78(t *testing.T) {
	_, _, stateDir, repoDir := setupMutateRestartFixture(t)
	srv, ctrl, key := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{})
	pidStr := strconv.Itoa(srv.Meta().PID)

	// Non-TTY without --ui-bridge-stdin exits 78.
	root := buildRootCmd(nil)
	var out, errBuf bytes.Buffer
	root.SetIn(strings.NewReader(""))
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"restart", "--pid", pidStr})
	if code := runMain(root); code != 78 {
		t.Fatalf("non-TTY restart exited %d, want 78 (%s)", code, errBuf.String())
	}
	if len(ctrl.applyCalls) != 0 {
		t.Errorf("non-TTY restart unexpectedly applied")
	}

	// With --ui-bridge-stdin and --with k8s succeeds.
	root = buildRootCmd(nil)
	out.Reset()
	errBuf.Reset()
	root.SetIn(strings.NewReader(string(key)))
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"restart", "--pid", pidStr, "--with", "k8s", "--ui-bridge-stdin", "--format", "json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("restart --ui-bridge-stdin failed: %v (%s)", err, errBuf.String())
	}
	if len(ctrl.applyCalls) != 1 || ctrl.applyCalls[0].ChangeSet == nil || ctrl.applyCalls[0].ChangeSet.WithCaps[0] != "k8s" {
		t.Errorf("unexpected applyCalls: %+v", ctrl.applyCalls)
	}
}

func TestMutateCommandsWithRestartFlag(t *testing.T) {
	_, _, stateDir, repoDir := setupMutateRestartFixture(t)
	srv, ctrl, key := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{})
	pidStr := strconv.Itoa(srv.Meta().PID)
	projFile := filepath.Join(repoDir, ".aide.yaml")
	extraDir := filepath.Join(repoDir, "extra")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Validation failures must NOT exit 78 and must NOT touch .aide.yaml or Apply.
	for _, badArgs := range [][]string{
		{"cap", "enable", "nonexistent-cap-xyz", "--restart", "--pid", pidStr},
		{"sandbox", "network", "bogus-mode", "--restart", "--pid", pidStr},
		{"gateway", "use", "gw-b", "--restart", "--pid", pidStr},
	} {
		root := buildRootCmd(nil)
		var errBuf bytes.Buffer
		root.SetIn(strings.NewReader(""))
		root.SetErr(&errBuf)
		root.SetArgs(badArgs)
		code := runMain(root)
		if code == 0 || code == 78 {
			t.Errorf("%v returned exit code %d, want normal error != 0 and != 78", badArgs, code)
		}
	}

	// 2. Non-TTY --restart without --ui-bridge-stdin must exit 78 BEFORE writing .aide.yaml.
	for _, cmdArgs := range [][]string{
		{"cap", "enable", "k8s", "--restart", "--pid", pidStr},
		{"sandbox", "allow", extraDir, "--restart", "--pid", pidStr},
		{"sandbox", "deny", extraDir, "--restart", "--pid", pidStr},
		{"sandbox", "network", "none", "--restart", "--pid", pidStr},
		{"gateway", "use", "gw-b", "--agent", "claude", "--restart", "--pid", pidStr},
	} {
		root := buildRootCmd(nil)
		root.SetIn(strings.NewReader(""))
		root.SetArgs(cmdArgs)
		if code := runMain(root); code != 78 {
			t.Errorf("%v non-TTY exited %d, want 78", cmdArgs, code)
		}
	}
	if _, err := os.Stat(projFile); !os.IsNotExist(err) {
		t.Errorf("exit-78 --restart unexpectedly wrote .aide.yaml")
	}
	if len(ctrl.applyCalls) != 0 {
		t.Errorf("exit-78 --restart unexpectedly called Apply")
	}

	// 3. Valid --ui-bridge-stdin on all commands persists, trusts newly created .aide.yaml
	// only after Apply succeeds, and calls Apply appropriately.
	for _, cmdArgs := range [][]string{
		{"cap", "enable", "k8s", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"cap", "disable", "k8s", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"sandbox", "allow", extraDir, "--write", "--no-agent-grant", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"sandbox", "allow", extraDir, "--write", "--remove", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"sandbox", "deny", extraDir, "--no-agent-grant", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"sandbox", "network", "none", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"gateway", "use", "gw-b", "--agent", "claude", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
	} {
		root := buildRootCmd(nil)
		var out, errBuf bytes.Buffer
		root.SetIn(strings.NewReader(string(key)))
		root.SetOut(&out)
		root.SetErr(&errBuf)
		root.SetArgs(cmdArgs)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v failed: %v (stderr=%s)", cmdArgs, err, errBuf.String())
		}
	}
	if len(ctrl.applyCalls) != 7 {
		t.Fatalf("expected 7 Apply calls, got %d", len(ctrl.applyCalls))
	}
	if ctrl.applyCalls[0].ChangeSet == nil || len(ctrl.applyCalls[0].ChangeSet.WithCaps) != 1 || ctrl.applyCalls[0].ChangeSet.WithCaps[0] != "k8s" {
		t.Errorf("call #0 ChangeSet = %+v, want WithCaps=[k8s] (new .aide.yaml)", ctrl.applyCalls[0].ChangeSet)
	}
	for i := 1; i < 6; i++ {
		if ctrl.applyCalls[i].ChangeSet != nil {
			t.Errorf("call #%d ChangeSet = %+v, want nil (reload mutated config)", i, ctrl.applyCalls[i].ChangeSet)
		}
	}
	if ctrl.applyCalls[6].ChangeSet == nil || ctrl.applyCalls[6].ChangeSet.Gateway != "gw-b" {
		t.Errorf("gateway call ChangeSet = %+v, want Gateway=gw-b", ctrl.applyCalls[6].ChangeSet)
	}
	rawProj, err := os.ReadFile(projFile)
	if err != nil {
		t.Fatalf("read .aide.yaml: %v", err)
	}
	if !strings.Contains(string(rawProj), "none") {
		t.Errorf(".aide.yaml missing network none:\n%s", string(rawProj))
	}
	if fc, cerr := trust.DefaultStore().CheckFile(projFile); cerr != nil || fc.Status != trust.Trusted {
		t.Errorf(".aide.yaml trust status = (%v, %v), want Trusted after successful restart", fc.Status, cerr)
	}
}

func TestGatewayUseRestart_UnsetAndCrossHarnessGuard(t *testing.T) {
	_, cfgHome, stateDir, repoDir := setupMutateRestartFixture(t)
	// Initialize git repo + origin so --repo preference tests work too.
	if out, err := exec.Command("git", "-C", repoDir, "init").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", repoDir, "remote", "add", "origin", "https://github.com/acme/repo.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v\n%s", err, out)
	}

	srv, ctrl, key := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{})
	pidStr := strconv.Itoa(srv.Meta().PID)

	// 1. Cross-harness guard: --agent codex --restart targeting a claude session must fail cleanly
	// BEFORE prompt/exit-78/stdin-read and BEFORE mutating config.
	profPath := filepath.Join(cfgHome, "aide", "profiles", "default.yaml")
	beforeProf, err := os.ReadFile(profPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, inStr := range []string{"", string(key)} {
		root := buildRootCmd(nil)
		var out, errBuf bytes.Buffer
		root.SetIn(strings.NewReader(inStr))
		root.SetOut(&out)
		root.SetErr(&errBuf)
		root.SetArgs([]string{"gateway", "use", "none", "--agent", "codex", "--restart", "--pid", pidStr})
		if inStr != "" {
			root.SetArgs([]string{"gateway", "use", "none", "--agent", "codex", "--restart", "--pid", pidStr, "--ui-bridge-stdin"})
		}
		code := runMain(root)
		if code == 0 || code == 78 {
			t.Fatalf("cross-harness gateway use returned exit code %d, want normal error != 0 and != 78 (stderr=%s)", code, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "claude") || !strings.Contains(errBuf.String(), "codex") {
			t.Errorf("cross-harness error = %q, want both claude and codex mentioned", errBuf.String())
		}
	}
	if len(ctrl.applyCalls) != 0 {
		t.Fatalf("cross-harness mismatch unexpectedly called Apply: %+v", ctrl.applyCalls)
	}
	afterProf, err := os.ReadFile(profPath)
	if err != nil || string(afterProf) != string(beforeProf) {
		t.Errorf("cross-harness mismatch mutated profile config")
	}

	// 2. gateway use gw-b --agent claude --restart -> gateway use --unset --agent claude --restart
	// must emit Gateway="gw-b" then Gateway="none" (when no fallback choice remains), clearing sticky state.
	for _, args := range [][]string{
		{"gateway", "use", "gw-b", "--agent", "claude", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"gateway", "use", "--unset", "--agent", "claude", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
	} {
		root := buildRootCmd(nil)
		var out, errBuf bytes.Buffer
		root.SetIn(strings.NewReader(string(key)))
		root.SetOut(&out)
		root.SetErr(&errBuf)
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
	}
	if len(ctrl.applyCalls) != 2 {
		t.Fatalf("expected 2 Apply calls, got %d", len(ctrl.applyCalls))
	}
	if ctrl.applyCalls[0].ChangeSet == nil || ctrl.applyCalls[0].ChangeSet.Gateway != "gw-b" {
		t.Errorf("apply[0] Gateway = %+v, want gw-b", ctrl.applyCalls[0].ChangeSet)
	}
	if ctrl.applyCalls[1].ChangeSet == nil || ctrl.applyCalls[1].ChangeSet.Gateway != "none" {
		t.Errorf("apply[1] (--unset) Gateway = %+v, want none", ctrl.applyCalls[1].ChangeSet)
	}
	// Verify ChangeSet.Apply clears a sticky Gateway="gw-b" on session.State.
	stAfterSet, err := ctrl.applyCalls[0].ChangeSet.Apply(ctrl.inspectResp.State)
	if err != nil || stAfterSet.Gateway != "gw-b" {
		t.Fatalf("Apply(gw-b) = (%q, %v), want gw-b", stAfterSet.Gateway, err)
	}
	stAfterUnset, err := ctrl.applyCalls[1].ChangeSet.Apply(stAfterSet)
	if err != nil || stAfterUnset.Gateway != "none" {
		t.Fatalf("Apply(--unset) = (%q, %v), want none", stAfterUnset.Gateway, err)
	}

	// 3. With a profile choice gw-a still active, setting --repo gw-b then --unset --repo --restart
	// resolves post-unset gateway back to profile's gw-a instead of none.
	for _, args := range [][]string{
		{"gateway", "use", "gw-a", "--agent", "claude"},
		{"gateway", "use", "gw-b", "--agent", "claude", "--repo", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"gateway", "use", "--unset", "--agent", "claude", "--repo", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
	} {
		root := buildRootCmd(nil)
		var out, errBuf bytes.Buffer
		root.SetIn(strings.NewReader(string(key)))
		root.SetOut(&out)
		root.SetErr(&errBuf)
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
	}
	if len(ctrl.applyCalls) != 4 {
		t.Fatalf("expected 4 Apply calls, got %d", len(ctrl.applyCalls))
	}
	if ctrl.applyCalls[3].ChangeSet == nil || ctrl.applyCalls[3].ChangeSet.Gateway != "gw-a" {
		t.Errorf("apply[3] (--unset --repo with profile gw-a) Gateway = %+v, want gw-a", ctrl.applyCalls[3].ChangeSet)
	}
}

func TestRestartFlags_InvalidHMAC_NoCreateNoTrustAndRollback(t *testing.T) {
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	_, _, stateDir, repoDir := setupMutateRestartFixture(t)
	srv, ctrl, validKey := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{})
	pidStr := strconv.Itoa(srv.Meta().PID)
	projFile := filepath.Join(repoDir, ".aide.yaml")
	extraDir := filepath.Join(repoDir, "extra")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wrongKey := strings.Repeat("0", 64)

	// 1. In a clean repo without .aide.yaml, wrong 64-char key via --ui-bridge-stdin on
	// cap enable/disable and sandbox allow/deny/network must return HTTP 403, NOT leave
	// .aide.yaml behind, and add ZERO trust entries.
	for _, cmdArgs := range [][]string{
		{"cap", "enable", "k8s", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"cap", "disable", "k8s", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"sandbox", "allow", extraDir, "--write", "--no-agent-grant", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"sandbox", "deny", extraDir, "--no-agent-grant", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
		{"sandbox", "network", "none", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
	} {
		root := buildRootCmd(nil)
		var out, errBuf bytes.Buffer
		root.SetIn(strings.NewReader(wrongKey))
		root.SetOut(&out)
		root.SetErr(&errBuf)
		root.SetArgs(cmdArgs)
		err := root.Execute()
		if err == nil || !strings.Contains(err.Error(), "403") {
			t.Fatalf("%v with wrong key = %v, want HTTP 403 error", cmdArgs, err)
		}
		if _, statErr := os.Stat(projFile); !os.IsNotExist(statErr) {
			t.Fatalf("%v left .aide.yaml on disk after 403", cmdArgs)
		}
		trustDir := filepath.Join(approvalstore.DefaultRoot(), "trust")
		if entries, rerr := os.ReadDir(trustDir); rerr == nil && len(entries) != 0 {
			t.Fatalf("%v created trust entries on 403: %v", cmdArgs, entries)
		}
	}
	if len(ctrl.applyCalls) != 0 {
		t.Errorf("wrong key unexpectedly succeeded in Apply: %+v", ctrl.applyCalls)
	}

	// 2. With a pre-existing trusted .aide.yaml, wrong key returns 403, rolls back .aide.yaml
	// to its original content, and does NOT trust the rejected content.
	origContent := []byte("capabilities:\n  - docker\n")
	if err := os.WriteFile(projFile, origContent, 0o600); err != nil {
		t.Fatal(err)
	}
	store := trust.DefaultStore()
	fcOrig, err := store.CheckFile(projFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(fcOrig.Path, fcOrig.Contents); err != nil {
		t.Fatal(err)
	}

	root := buildRootCmd(nil)
	var out, errBuf bytes.Buffer
	root.SetIn(strings.NewReader(wrongKey))
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"cap", "enable", "k8s", "--restart", "--pid", pidStr, "--ui-bridge-stdin"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("cap enable on existing trusted .aide.yaml with wrong key = %v, want 403", err)
	}
	gotAfter, err := os.ReadFile(projFile)
	if err != nil || string(gotAfter) != string(origContent) {
		t.Fatalf(".aide.yaml after 403 rollback = %q, want %q", string(gotAfter), string(origContent))
	}
	if fcCheck, err := store.CheckFile(projFile); err != nil || fcCheck.Status != trust.Trusted {
		t.Errorf("original .aide.yaml lost trust status: (%v, %v)", fcCheck.Status, err)
	}
	if status := store.Check(fcOrig.Path, []byte("capabilities:\n  - docker\n  - k8s\n")); status == trust.Trusted {
		t.Errorf("rejected k8s content remained trusted")
	}

	// 3. With a pre-existing UNTRUSTED .aide.yaml, valid key succeeds without auto-trusting it
	// AND propagates the requested mutation in ChangeSet so Gen 2 applies it without trusting
	// pre-existing unreviewed rules.
	if err := store.Untrust(fcOrig.Path, fcOrig.Contents); err != nil {
		t.Fatal(err)
	}
	ctrl.mu.Lock()
	ctrl.applyCalls = nil
	ctrl.mu.Unlock()
	for _, tc := range []struct {
		args  []string
		check func(t *testing.T, cs *session.ChangeSet)
	}{
		{
			args: []string{"cap", "enable", "k8s", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
			check: func(t *testing.T, cs *session.ChangeSet) {
				t.Helper()
				if cs == nil || len(cs.WithCaps) != 1 || cs.WithCaps[0] != "k8s" {
					t.Errorf("cap enable on untrusted .aide.yaml ChangeSet = %+v, want WithCaps=[k8s]", cs)
				}
			},
		},
		{
			args: []string{"cap", "disable", "k8s", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
			check: func(t *testing.T, cs *session.ChangeSet) {
				t.Helper()
				if cs == nil || len(cs.WithoutCaps) != 1 || cs.WithoutCaps[0] != "k8s" {
					t.Errorf("cap disable on untrusted .aide.yaml ChangeSet = %+v, want WithoutCaps=[k8s]", cs)
				}
			},
		},
		{
			args: []string{"sandbox", "allow", extraDir, "--write", "--no-agent-grant", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
			check: func(t *testing.T, cs *session.ChangeSet) {
				t.Helper()
				if cs == nil || len(cs.ExtraWritable) != 1 || cs.ExtraWritable[0] != extraDir {
					t.Errorf("sandbox allow on untrusted .aide.yaml ChangeSet = %+v, want ExtraWritable=[%s]", cs, extraDir)
				}
			},
		},
		{
			args: []string{"sandbox", "deny", extraDir, "--no-agent-grant", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
			check: func(t *testing.T, cs *session.ChangeSet) {
				t.Helper()
				if cs == nil || len(cs.ExtraDenied) != 1 || cs.ExtraDenied[0] != extraDir {
					t.Errorf("sandbox deny on untrusted .aide.yaml ChangeSet = %+v, want ExtraDenied=[%s]", cs, extraDir)
				}
			},
		},
		{
			args: []string{"sandbox", "network", "none", "--restart", "--pid", pidStr, "--ui-bridge-stdin"},
			check: func(t *testing.T, cs *session.ChangeSet) {
				t.Helper()
				if cs == nil || cs.NetworkMode != "none" {
					t.Errorf("sandbox network on untrusted .aide.yaml ChangeSet = %+v, want NetworkMode=none", cs)
				}
			},
		},
	} {
		root = buildRootCmd(nil)
		out.Reset()
		errBuf.Reset()
		root.SetIn(strings.NewReader(string(validKey)))
		root.SetOut(&out)
		root.SetErr(&errBuf)
		root.SetArgs(tc.args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v on existing untrusted .aide.yaml failed: %v (stderr=%s)", tc.args, err, errBuf.String())
		}
		if fcCheck, err := store.CheckFile(projFile); err != nil || fcCheck.Status == trust.Trusted {
			t.Errorf("%v: pre-existing untrusted .aide.yaml must NOT be auto-trusted (status=%v, err=%v)", tc.args, fcCheck.Status, err)
		}
		ctrl.mu.Lock()
		last := ctrl.applyCalls[len(ctrl.applyCalls)-1]
		ctrl.mu.Unlock()
		tc.check(t, last.ChangeSet)
	}
}

func TestCapAndSandboxRestart_IncludesStagedSummaryInPrompt(t *testing.T) {
	_, _, stateDir, repoDir := setupMutateRestartFixture(t)
	srv, ctrl, _ := startMockSessionServer(t, stateDir, repoDir, "/dev/ttys99999", sessionctl.Panes{})
	ctrl.mu.Lock()
	ctrl.inspectResp.Staged = &session.ChangeSet{
		ExtraReadable: []string{"/tmp/staged-ro-check"},
	}
	ctrl.mu.Unlock()

	ptmx, pts, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = pts.Close() }()
	_, _ = ptmx.Write([]byte("n\n"))

	root := buildRootCmd(nil)
	root.SetIn(pts)
	root.SetOut(pts)
	var errBuf bytes.Buffer
	root.SetErr(&errBuf)
	root.SetArgs([]string{"cap", "enable", "k8s", "--restart", "--pid", strconv.Itoa(srv.Meta().PID)})
	if err := root.Execute(); err == nil {
		t.Fatal("expected abort error on 'n'")
	}
	gotErr := errBuf.String()
	if !strings.Contains(gotErr, "k8s") || !strings.Contains(gotErr, "/tmp/staged-ro-check") {
		t.Errorf("prompt missing staged summary or command summary:\n%s", gotErr)
	}
}

func TestSandboxEnvRestart_TrustAndRollback(t *testing.T) {
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	_, _, stateDir, repoDir := setupMutateRestartFixture(t)
	srv, ctrl, validKey := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{})
	pidStr := strconv.Itoa(srv.Meta().PID)
	projFile := filepath.Join(repoDir, ".aide.yaml")
	wrongKey := strings.Repeat("0", 64)

	run := func(key string, args ...string) (string, error) {
		root := buildRootCmd(nil)
		var out, errBuf bytes.Buffer
		root.SetIn(strings.NewReader(key))
		root.SetOut(&out)
		root.SetErr(&errBuf)
		root.SetArgs(args)
		err := root.Execute()
		return out.String() + errBuf.String(), err
	}

	// 1. Failed --env --restart on a clean repo must roll back .aide.yaml and leave no trust entry.
	if _, err := run(wrongKey, "sandbox", "allow", "--env", "APP_ENV", "--restart", "--pid", pidStr, "--ui-bridge-stdin"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 on wrong key, got: %v", err)
	}
	if _, err := os.Stat(projFile); !os.IsNotExist(err) {
		t.Fatalf("expected .aide.yaml removed after failed --env --restart")
	}

	// 2. Successful --env --restart on a clean repo trusts .aide.yaml before restart.
	if out, err := run(string(validKey), "sandbox", "allow", "--env", "APP_ENV", "--restart", "--pid", pidStr, "--ui-bridge-stdin"); err != nil {
		t.Fatalf("sandbox allow --env --restart failed: %v\n%s", err, out)
	}
	fc, err := trust.DefaultStore().CheckFile(projFile)
	if err != nil || fc.Status != trust.Trusted {
		t.Fatalf("expected newly created .aide.yaml to be trusted, got status=%v err=%v", fc.Status, err)
	}
	if len(ctrl.applyCalls) != 1 {
		t.Fatalf("expected 1 Apply call, got %d", len(ctrl.applyCalls))
	}

	// 3. Modify .aide.yaml externally so it becomes untrusted; both --env --restart and
	// --env --remove --restart must refuse and roll back without calling Apply.
	origUntrusted := "sandbox:\n  env_allow:\n    - APP_ENV\n"
	if err := os.WriteFile(projFile, []byte(origUntrusted), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = trust.DefaultStore().Untrust(fc.Path, fc.Contents)

	if _, err := run(string(validKey), "sandbox", "deny", "--env", "SECRET_*", "--restart", "--pid", pidStr, "--ui-bridge-stdin"); err == nil || !strings.Contains(err.Error(), "untrusted") {
		t.Fatalf("expected untrusted error for deny --env --restart, got: %v", err)
	}
	if _, err := run(string(validKey), "sandbox", "allow", "--env", "--remove", "APP_ENV", "--restart", "--pid", pidStr, "--ui-bridge-stdin"); err == nil || !strings.Contains(err.Error(), "untrusted") {
		t.Fatalf("expected untrusted error for allow --env --remove --restart, got: %v", err)
	}
	if len(ctrl.applyCalls) != 1 {
		t.Fatalf("expected no additional Apply calls on untrusted .aide.yaml, got %d", len(ctrl.applyCalls))
	}
}
