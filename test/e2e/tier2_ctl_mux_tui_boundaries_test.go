package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ============================================================================
// F20 Tier 2: ctl/<pid>/meta.json boundaries
// ============================================================================

func TestTier2_F20_DirectExecAndNoSessionHostCreateNoCtlDir(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "DIRECT_NO_CTL"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	// 1) Non-TTY direct-exec.
	_, stderr, code := env.runAide(t, env.Root, "--agent", "claude")
	if code != 0 {
		t.Fatalf("direct exec failed (%d): %s", code, stderr)
	}
	if pids := listCtlPIDs(t, env); len(pids) != 0 {
		t.Errorf("direct-exec created ctl dirs: %v", pids)
	}

	// 2) Interactive TTY with --no-session-host.
	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--no-session-host", "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	if pids := listCtlPIDs(t, env); len(pids) != 0 {
		t.Errorf("--no-session-host created ctl dirs: %v", pids)
	}
}

func TestTier2_F20_DeadPIDStaleCtlEntryPrunedOnSessionList(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	staleDir := filepath.Join(env.stateDir(), "ctl", "999998")
	if err := os.MkdirAll(staleDir, 0o700); err != nil {
		t.Fatalf("mkdir staleDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "meta.json"),
		[]byte(`{"schema_version":1,"pid":999998,"start_time":1,"aide_session_id":"dead-1","harness":"claude"}`), 0o600); err != nil {
		t.Fatalf("write stale meta.json: %v", err)
	}

	out, stderr, code := env.runAide(t, env.Root, "session", "list", "--format", "json")
	if code != 0 {
		t.Fatalf("session list failed (%d): %s", code, stderr)
	}
	if strings.Contains(out, "999998") {
		t.Errorf("session list returned dead PID 999998:\n%s", out)
	}
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Errorf("expected dead ctl/999998 directory to be pruned")
	}
}

func TestTier2_F20_LivePIDWithMismatchedStartTimePrunedAsReuseGuard(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	livePID := os.Getpid()
	reuseDir := filepath.Join(env.stateDir(), "ctl", fmt.Sprintf("%d", livePID))
	if err := os.MkdirAll(reuseDir, 0o700); err != nil {
		t.Fatalf("mkdir reuseDir: %v", err)
	}
	meta := fmt.Sprintf(`{"schema_version":1,"pid":%d,"start_time":1,"aide_session_id":"reused-pid","harness":"claude"}`, livePID)
	if err := os.WriteFile(filepath.Join(reuseDir, "meta.json"), []byte(meta), 0o600); err != nil {
		t.Fatalf("write meta.json: %v", err)
	}

	out, stderr, code := env.runAide(t, env.Root, "session", "list", "--format", "json")
	if code != 0 {
		t.Fatalf("session list failed (%d): %s", code, stderr)
	}
	if strings.Contains(out, "reused-pid") {
		t.Errorf("PID-reuse guard failed: reported mismatched start_time PID %d:\n%s", livePID, out)
	}
}

func TestTier2_F20_CorruptMetaJSONIgnoredAndPrunedSafely(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	badDir := filepath.Join(env.stateDir(), "ctl", "999997")
	if err := os.MkdirAll(badDir, 0o700); err != nil {
		t.Fatalf("mkdir badDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "meta.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("write corrupt meta.json: %v", err)
	}

	out, stderr, code := env.runAide(t, env.Root, "session", "list", "--format", "json")
	if code != 0 {
		t.Fatalf("session list crashed on corrupt meta.json (%d): %s", code, stderr)
	}
	var items []ctlMeta
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("session list JSON unmarshal failed: %v\nraw=%s", err, out)
	}
	if len(items) != 0 {
		t.Errorf("expected 0 sessions after ignoring corrupt meta.json, got %+v", items)
	}
	if _, err := os.Stat(badDir); !os.IsNotExist(err) {
		t.Errorf("expected dead-PID corrupt ctl/999997 directory to be pruned")
	}
}

func TestTier2_F20_SocketPathRemainsBelowMacOS104ByteLimit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	deepRepo := filepath.Join(env.Root, "nested", "org", "service", "repo")
	env.initGitRepo(t, deepRepo)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "SOCK_LEN_OK", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), deepRepo, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SOCK_LEN_OK", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if len(meta.Socket) >= 104 {
		t.Errorf("api.sock path length = %d (>= 104 sun_path limit): %q", len(meta.Socket), meta.Socket)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

// ============================================================================
// F21 Tier 2: api.sock & peer-PID ancestry boundaries
// ============================================================================

func TestTier2_F21_UnknownEndpointAndMethodReturn404Or405(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "API_ERR_OK", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("API_ERR_OK", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	st1, _, err1 := unixHTTPDo(meta.Socket, "GET", "/v1/does-not-exist", nil, nil)
	if err1 != nil || (st1 != 404 && st1 != 400) {
		t.Errorf("GET /v1/does-not-exist = (%d, %v), want 404/400", st1, err1)
	}
	st2, _, err2 := unixHTTPDo(meta.Socket, "DELETE", "/v1/inspect", nil, nil)
	if err2 != nil || (st2 != 405 && st2 != 404 && st2 != 400) {
		t.Errorf("DELETE /v1/inspect = (%d, %v), want 405/404/400", st2, err2)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F21_MalformedPOSTStageBodyReturns400WithoutCrashing(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "API_BADJSON_OK", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("API_BADJSON_OK", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	st, _, err := unixHTTPDo(meta.Socket, "POST", "/v1/stage", []byte("{invalid-json"), nil)
	if err != nil || (st < 400 || st >= 500) {
		t.Errorf("POST /v1/stage malformed JSON = (%d, %v), want 4xx", st, err)
	}
	st2, _, err2 := unixHTTPDo(meta.Socket, "GET", "/v1/inspect", nil, nil)
	if err2 != nil || st2 != 200 {
		t.Errorf("host unhealthy after 400: GET /v1/inspect = (%d, %v)", st2, err2)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F21_SandboxedChildDeniedStateAndAPISock(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	ctlSockGlob := filepath.Join(env.stateDir(), "ctl")
	env.installStub(t, stubSpec{
		Name:            "claude",
		EmitStdout:      "SBX_API_CHECK",
		ProbeReadPaths:  []string{filepath.Join(env.stateDir(), "ui-bridge.key")},
		ProbeWritePaths: []string{ctlSockGlob},
		KeepAlive:       true,
		EchoStdin:       true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	sess := startPTY(t, aideBin, env.envSlice(), proj, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SBX_API_CHECK", 10*time.Second); !ok {
		t.Fatalf("sandboxed claude did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	out := sess.Snapshot()
	if strings.Contains(out, "READ_OK:") || strings.Contains(out, "WRITE_OK:") {
		t.Errorf("sandboxed child breached aide state dir:\n%s", out)
	}
}

func TestTier2_F21_APISockRemovedOnCleanExit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "SOCK_CLEAN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SOCK_CLEAN", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if !waitForCondition(3*time.Second, func() bool {
		_, err := os.Stat(meta.Socket)
		return os.IsNotExist(err)
	}) {
		t.Errorf("api.sock %q left behind after exit", meta.Socket)
	}
}

func TestTier2_F21_ConcurrentSiblingInspectRequestsSafe(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "CONC_SOCK", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CONC_SOCK", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, _, err := unixHTTPDo(meta.Socket, "GET", "/v1/inspect", nil, nil)
			if err != nil {
				errs <- err
				return
			}
			if st != 200 {
				errs <- fmt.Errorf("unexpected status %d", st)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent GET /v1/inspect failed: %v", err)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

// ============================================================================
// F22 Tier 2: ui-bridge.key HMAC & exit 78 boundaries
// ============================================================================

func TestTier2_F22_EmptyUIBridgeStdinRejectedWithoutRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "EMPTY_KEY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("EMPTY_KEY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, _, code := env.runAideStdin(t, env.Root, "",
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--with", "k8s", "--ui-bridge-stdin")
	if code == 0 {
		t.Errorf("empty --ui-bridge-stdin unexpectedly succeeded")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("empty stdin restarted child (%d gens)", len(gens))
	}
}

func TestTier2_F22_TrailingNewlineInUIBridgeStdinAccepted(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "NL_KEY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("NL_KEY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env) + "\n"
	_, stderr, code := env.runAideStdin(t, env.Root, key,
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--with", "k8s", "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("--ui-bridge-stdin with trailing newline failed (%d): %s", code, stderr)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F22_NonTTYRestartWithoutBridgeStdinExits78(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "RST_78", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("RST_78", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, _, code := env.runAideStdin(t, env.Root, "", "restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid))
	if code != 78 {
		t.Errorf("non-TTY aide restart exited %d, want 78", code)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("expected 1 generation, got %d", len(gens))
	}
}

func TestTier2_F22_NonTTYCapEnableRestartWithoutBridgeStdinExits78(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "CAP_78", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CAP_78", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, _, code := env.runAideStdin(t, repoDir, "",
		"cap", "enable", "k8s", "--restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid))
	if code != 78 {
		t.Errorf("non-TTY cap enable --restart exited %d, want 78", code)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F22_SameTTYInvocationInsideTargetPTYRejected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	resultFile := filepath.Join(env.Root, "same-tty.txt")
	pidFile := filepath.Join(env.Root, "aide.pid")
	script := fmt.Sprintf(`#!/bin/sh
printf 'SAMETTY_READY\n'
while IFS= read -r line; do
  if [ "$line" = "TRY_APPLY" ]; then
    p=$(cat %s)
    %s session apply --pid "$p" --with k8s
    printf 'RC=%%d\n' "$?" > %s
    printf 'TRY_DONE\n'
  fi
  [ "$line" = "ALIVE_CHECK" ] && printf 'ECHO:ALIVE_CHECK\n'
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(pidFile), shellQuote(aideBin), shellQuote(resultFile))
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write claude script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SAMETTY_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d", sess.cmd.Process.Pid)), 0o600); err != nil {
		t.Fatalf("write pidFile: %v", err)
	}

	_ = sess.WriteBytes([]byte("TRY_APPLY\n"))
	if _, ok := sess.WaitForOutput("TRY_DONE", 5*time.Second); !ok {
		t.Fatalf("same-TTY apply hung or TRY_DONE did not arrive:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("ALIVE_CHECK\n"))
	if _, ok := sess.WaitForOutput("ECHO:ALIVE_CHECK", 5*time.Second); !ok {
		t.Fatalf("target child unresponsive after rejected same-TTY apply")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	rawRC := strings.TrimSpace(mustReadFile(t, resultFile))
	if !strings.HasPrefix(rawRC, "RC=") {
		t.Fatalf("unexpected resultFile contents: %q", rawRC)
	}
	rc, err := strconv.Atoi(strings.TrimPrefix(rawRC, "RC="))
	if err != nil || rc == 0 {
		t.Errorf("same-TTY child invocation exited %q (err=%v), want non-zero rejection", rawRC, err)
	}
	if strings.Count(sess.Snapshot(), "SAMETTY_READY") != 1 {
		t.Errorf("same-TTY invocation unexpectedly restarted child")
	}
}

// ============================================================================
// F23 Tier 2: aide session boundaries
// ============================================================================

func TestTier2_F23_AmbiguousProjectRootTargetErrorsListingPIDsAndPanes(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "AMBIG_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	env.ExtraEnv["TMUX_PANE"] = "%101"
	s1 := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := s1.WaitForOutput("AMBIG_READY", 10*time.Second); !ok {
		t.Fatalf("s1 did not start")
	}
	waitForCtlMeta(t, env, s1.cmd.Process.Pid, 5*time.Second)

	env.ExtraEnv["TMUX_PANE"] = "%102"
	s2 := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := s2.WaitForOutput("AMBIG_READY", 10*time.Second); !ok {
		t.Fatalf("s2 did not start")
	}
	waitForCtlMeta(t, env, s2.cmd.Process.Pid, 5*time.Second)

	stdout, stderr, code := env.runAide(t, repoDir, "session", "inspect")
	if code == 0 {
		t.Errorf("expected ambiguous session inspect to fail, got 0 (stdout=%q)", stdout)
	}
	if !strings.Contains(stderr, fmt.Sprintf("%d", s1.cmd.Process.Pid)) ||
		!strings.Contains(stderr, fmt.Sprintf("%d", s2.cmd.Process.Pid)) ||
		!strings.Contains(stderr, "%101") ||
		!strings.Contains(stderr, "%102") {
		t.Errorf("ambiguous target error should list both PIDs and pane IDs %%101/%%102 in stderr, got stderr=%q stdout=%q", stderr, stdout)
	}

	_ = s1.WriteBytes([]byte("QUIT\n"))
	_ = s2.WriteBytes([]byte("QUIT\n"))
	_, _ = s1.WaitExit(10 * time.Second)
	_, _ = s2.WaitExit(10 * time.Second)
}

func TestTier2_F23_ZeroMatchingSessionsErrorsClearly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	for _, args := range [][]string{
		{"session", "inspect", "--pid", "999995"},
		{"session", "inspect", "--pane", "%nonexistent"},
		{"session", "inspect", "--cwd", env.Root},
	} {
		_, _, code := env.runAide(t, env.Root, args...)
		if code == 0 {
			t.Errorf("aide %v unexpectedly succeeded with 0 sessions", args)
		}
	}
}

func TestTier2_F23_InvalidPIDAndInvalidScopeRejected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "INV_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	for _, args := range [][]string{
		{"session", "inspect", "--pid", "not-a-number"},
		{"session", "inspect", "--pid", "-1"},
	} {
		if _, _, code := env.runAide(t, env.Root, args...); code == 0 {
			t.Errorf("aide %v should fail on invalid PID", args)
		}
	}

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("INV_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	if _, _, code := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--with", "k8s", "--scope", "invalid-scope"); code == 0 {
		t.Errorf("session stage accepted invalid --scope")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F23_DiscardWhenNothingStagedIsIdempotent(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "DISC_IDEMP", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("DISC_IDEMP", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, stderr, code := env.runAide(t, env.Root, "session", "discard", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid))
	if code != 0 {
		t.Errorf("idempotent discard failed (%d): %s", code, stderr)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F23_SessionListEmptyStateReturnsCleanJSON(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	out, stderr, code := env.runAide(t, env.Root, "session", "list", "--format", "json")
	if code != 0 {
		t.Fatalf("session list on empty state failed (%d): %s", code, stderr)
	}
	var items []ctlMeta
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("session list empty JSON unmarshal failed: %v\nraw=%s", err, out)
	}
	if len(items) != 0 {
		t.Errorf("expected 0 items, got %d", len(items))
	}
}

// ============================================================================
// F24 Tier 2: aide restart & --restart boundaries
// ============================================================================

func TestTier2_F24_GatewayUseRestartWithoutAgentFailsCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, _, code := env.runAide(t, env.Root, "gateway", "use", "gw-b", "--restart")
	if code == 0 {
		t.Errorf("gateway use --restart without --agent should fail")
	}
}

func TestTier2_F24_CapEnableUnknownCapWithRestartDoesNotRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "CAP_BAD", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CAP_BAD", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	_, _, code := env.runAideStdin(t, repoDir, key,
		"cap", "enable", "nonexistent-cap-xyz", "--restart",
		"--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code == 0 {
		t.Errorf("cap enable unknown cap --restart unexpectedly succeeded")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("unknown cap restarted child (%d gens)", len(gens))
	}
}

func TestTier2_F24_SandboxNetworkInvalidModeWithRestartDoesNotRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "NET_BAD", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("NET_BAD", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	_, _, code := env.runAideStdin(t, repoDir, key,
		"sandbox", "network", "bogus-mode", "--restart",
		"--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code == 0 {
		t.Errorf("sandbox network bogus-mode --restart succeeded")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("invalid network mode restarted child (%d gens)", len(gens))
	}
}

func TestTier2_F24_AideRestartWithNoActiveSessionFailsCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, _, code := env.runAide(t, env.Root, "restart")
	if code == 0 {
		t.Errorf("aide restart with no active session should fail")
	}
}

func TestTier2_F24_SandboxAllowRestartNonTTYWithoutBridgeExits78(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	extraDir := filepath.Join(env.Root, "extra-ro")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatalf("mkdir extraDir: %v", err)
	}
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "SBX_78", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SBX_78", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, _, code := env.runAideStdin(t, repoDir, "",
		"sandbox", "allow", extraDir, "--restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid))
	if code != 78 {
		t.Errorf("non-TTY sandbox allow --restart exited %d, want 78", code)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

// ============================================================================
// F25 Tier 2: Native Rex integration boundaries
// ============================================================================

func TestTier2_F25_RexInstallIsIdempotentAcrossRepeatedRuns(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	for i := range 2 {
		if _, stderr, code := env.runAide(t, env.Root, "mux", "rex", "install"); code != 0 {
			t.Fatalf("aide mux rex install #%d failed (%d): %s", i+1, code, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(env.ConfigHome, "rex", "aide.lua")); err != nil {
		t.Fatalf("missing aide.lua after repeated install: %v", err)
	}
}

func TestTier2_F25_RexInstallPreservesExistingUIBridgeKey(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)
	if err := os.MkdirAll(env.stateDir(), 0o700); err != nil {
		t.Fatalf("mkdir stateDir: %v", err)
	}
	existingKey := syntheticToken(32)
	keyPath := filepath.Join(env.stateDir(), "ui-bridge.key")
	if err := os.WriteFile(keyPath, []byte(existingKey), 0o600); err != nil {
		t.Fatalf("write ui-bridge.key: %v", err)
	}

	if _, stderr, code := env.runAide(t, env.Root, "mux", "rex", "install"); code != 0 {
		t.Fatalf("aide mux rex install failed (%d): %s", code, stderr)
	}
	if got := mustReadBridgeKey(t, env); got != existingKey {
		t.Errorf("aide mux rex install overwrote existing ui-bridge.key")
	}
}

func TestTier2_F25_RexRemoveWhenNotInstalledIsSafeNoOp(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)
	_, stderr, code := env.runAide(t, env.Root, "mux", "rex", "remove")
	if code != 0 {
		t.Errorf("aide mux rex remove on clean env exited %d: %s", code, stderr)
	}
}

func TestTier2_F25_RexConfigCheckReportsZeroComplaints(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	if _, stderr, code := env.runAide(t, env.Root, "mux", "rex", "install"); code != 0 {
		t.Fatalf("aide mux rex install failed (%d): %s", code, stderr)
	}
	rexCfgDir := filepath.Join(env.ConfigHome, "rex")
	initLua := filepath.Join(rexCfgDir, "init.lua")
	initBody := fmt.Sprintf("package.path = %q .. ';' .. package.path\nrequire('aide').setup()\n",
		filepath.Join(rexCfgDir, "?.lua"))
	if err := os.WriteFile(initLua, []byte(initBody), 0o600); err != nil {
		t.Fatalf("write init.lua: %v", err)
	}

	parsed, raw, chkCode := checkRexConfigJSON(t, env, initLua)
	if chkCode != 0 {
		t.Fatalf("rex config check failed (%d):\n%s", chkCode, raw)
	}
	diags, ok := parsed["diagnostics"].([]any)
	if !ok {
		t.Fatalf("rex config check JSON missing diagnostics array:\n%s", raw)
	}
	if len(diags) > 0 {
		t.Errorf("rex config check reported diagnostics: %v", diags)
	}
	if valid, hasValid := parsed["valid"].(bool); hasValid && !valid {
		t.Errorf("rex config check reported valid=false:\n%s", raw)
	}
}

func TestTier2_F25_RexInstallRespectsIsolatedXDGConfigHome(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	if _, stderr, code := env.runAide(t, env.Root, "mux", "rex", "install"); code != 0 {
		t.Fatalf("aide mux rex install failed (%d): %s", code, stderr)
	}
	isolatedPath := filepath.Join(env.ConfigHome, "rex", "aide.lua")
	if _, err := os.Stat(isolatedPath); err != nil {
		t.Fatalf("expected aide.lua inside isolated ConfigHome %q: %v", isolatedPath, err)
	}
}

// ============================================================================
// F26 Tier 2: 6-Mux boundaries
// ============================================================================

func TestTier2_F26_UnknownMuxNameRejected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, _, code := env.runAide(t, env.Root, "mux", "unknownmux", "install")
	if code == 0 {
		t.Errorf("expected aide mux unknownmux install to fail")
	}
}

func TestTier2_F26_AllSixMuxInstallIdempotentAndRemoveSafeWhenAbsent(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)
	env.ExtraEnv["WEZTERM_CONFIG_DIR"] = filepath.Join(env.ConfigHome, "wezterm")
	env.ExtraEnv["ZELLIJ_CONFIG_DIR"] = filepath.Join(env.ConfigHome, "zellij")
	env.ExtraEnv["KITTY_CONFIG_DIRECTORY"] = filepath.Join(env.ConfigHome, "kitty")

	for _, muxName := range []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"} {
		for range 2 {
			if _, stderr, code := env.runAide(t, env.Root, "mux", muxName, "install"); code != 0 {
				t.Errorf("aide mux %s install failed (%d): %s", muxName, code, stderr)
			}
		}
		if markers := findMuxAideMarkers(t, env, muxName); len(markers) == 0 {
			t.Errorf("aide mux %s install wrote no integration file/marker", muxName)
		}
		for range 2 {
			if _, stderr, code := env.runAide(t, env.Root, "mux", muxName, "remove"); code != 0 {
				t.Errorf("aide mux %s remove failed (%d): %s", muxName, code, stderr)
			}
		}
		if markers := findMuxAideMarkers(t, env, muxName); len(markers) != 0 {
			t.Errorf("aide mux %s remove left integration markers behind: %v", muxName, markers)
		}
	}
}

func TestTier2_F26_HerdrLegacyHERDRPANEEnvFallback(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	setupIsolatedHerdrEnv(t, env, "")
	env.ExtraEnv["HERDR_PANE"] = "legacy-hp-9"
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "HERDR_LEGACY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("HERDR_LEGACY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if meta.Panes.HerdrPane != "legacy-hp-9" {
		t.Errorf("meta.Panes.HerdrPane = %q, want legacy-hp-9", meta.Panes.HerdrPane)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F26_IsolatedRexServerStartsWithGeneratedLua(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	if _, stderr, code := env.runAide(t, env.Root, "mux", "rex", "install"); code != 0 {
		t.Fatalf("aide mux rex install failed (%d): %s", code, stderr)
	}
	rexCfgDir := filepath.Join(env.ConfigHome, "rex")
	initLua := filepath.Join(rexCfgDir, "init.lua")
	initBody := fmt.Sprintf("package.path = %q .. ';' .. package.path\nrequire('aide').setup()\n",
		filepath.Join(rexCfgDir, "?.lua"))
	if err := os.WriteFile(initLua, []byte(initBody), 0o600); err != nil {
		t.Fatalf("write init.lua: %v", err)
	}

	sockPath, readLog := startIsolatedRexServer(t, env, initLua)
	if _, err := os.Stat(sockPath); err != nil {
		t.Fatalf("isolated rex server socket missing: %v", err)
	}

	rexBin := requireTool(t, "rex")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	statusCmd := exec.CommandContext(ctx, rexBin, "-S", "unix://"+sockPath, "--autostart=false", "server", "status")
	statusCmd.Env = env.envSlice()
	if statusOut, serr := statusCmd.CombinedOutput(); serr != nil {
		t.Errorf("rex server status failed: %v\n%s", serr, string(statusOut))
	}

	keymapCmd := exec.CommandContext(ctx, rexBin, "-S", "unix://"+sockPath, "--autostart=false", "keymap", "--json")
	keymapCmd.Env = env.envSlice()
	kmOut, kerr := keymapCmd.CombinedOutput()
	if kerr != nil {
		t.Errorf("rex keymap --json failed (Lua load error?): %v\n%s", kerr, string(kmOut))
	} else {
		var kmDoc map[string]any
		if jerr := json.Unmarshal(kmOut, &kmDoc); jerr != nil {
			t.Errorf("rex keymap --json invalid JSON: %v\n%s", jerr, string(kmOut))
		} else {
			if diags, ok := kmDoc["diagnostics"].([]any); ok && len(diags) > 0 {
				t.Errorf("live rex server reported Lua diagnostics: %v", diags)
			}
			if cfgMap, ok := kmDoc["config"].(map[string]any); !ok || cfgMap["exists"] != true {
				t.Errorf("live rex server config not marked exists=true: %v", kmDoc["config"])
			}
		}
	}

	srvLog := readLog()
	if strings.Contains(strings.ToLower(srvLog), "syntax error") || strings.Contains(srvLog, " ERROR ") {
		t.Errorf("isolated rex server logs show Lua/server errors:\n%s", srvLog)
	}
}

func TestTier2_F26_TmuxInstallAndRemovePreservesUserConfig(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)
	tmuxCfgDir := filepath.Join(env.ConfigHome, "tmux")
	if err := os.MkdirAll(tmuxCfgDir, 0o700); err != nil {
		t.Fatalf("mkdir tmuxCfgDir: %v", err)
	}
	tmuxConf := filepath.Join(tmuxCfgDir, "tmux.conf")
	marker := "# user-tmux-setting-keep"
	if err := os.WriteFile(tmuxConf, []byte(marker+"\n"), 0o600); err != nil {
		t.Fatalf("write tmux.conf: %v", err)
	}

	if _, stderr, code := env.runAide(t, env.Root, "mux", "tmux", "install"); code != 0 {
		t.Fatalf("aide mux tmux install failed (%d): %s", code, stderr)
	}
	if markers := findMuxAideMarkers(t, env, "tmux"); len(markers) == 0 {
		t.Errorf("aide mux tmux install wrote no integration file/marker")
	}
	if !strings.Contains(mustReadFile(t, tmuxConf), marker) {
		t.Errorf("tmux install clobbered user tmux.conf marker")
	}
	if _, stderr, code := env.runAide(t, env.Root, "mux", "tmux", "remove"); code != 0 {
		t.Fatalf("aide mux tmux remove failed (%d): %s", code, stderr)
	}
	if markers := findMuxAideMarkers(t, env, "tmux"); len(markers) != 0 {
		t.Errorf("aide mux tmux remove left integration markers behind: %v", markers)
	}
	if !strings.Contains(mustReadFile(t, tmuxConf), marker) {
		t.Errorf("tmux remove clobbered user tmux.conf marker")
	}
}

func TestTier2_F26_WeztermZellijKittyLiveBinaryChecksIfPresent(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["WEZTERM_CONFIG_DIR"] = filepath.Join(env.ConfigHome, "wezterm")
	env.ExtraEnv["ZELLIJ_CONFIG_DIR"] = filepath.Join(env.ConfigHome, "zellij")
	env.ExtraEnv["KITTY_CONFIG_DIRECTORY"] = filepath.Join(env.ConfigHome, "kitty")

	for _, name := range []string{"wezterm", "zellij", "kitty"} {
		if _, stderr, code := env.runAide(t, env.Root, "mux", name, "install"); code != 0 {
			t.Fatalf("aide mux %s install failed (%d): %s", name, code, stderr)
		}
		if markers := findMuxAideMarkers(t, env, name); len(markers) == 0 {
			t.Errorf("aide mux %s install wrote no integration file/marker", name)
		}
	}

	// Run live binary smoke check if any of these three binaries exists on PATH.
	foundAny := false
	for _, bin := range []string{"wezterm", "zellij", "kitty"} {
		p, err := exec.LookPath(bin)
		if err != nil || p == "" {
			continue
		}
		foundAny = true
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(ctx, p, "--version")
		cmd.Env = env.envSlice()
		out, cerr := cmd.CombinedOutput()
		cancel()
		if cerr != nil {
			t.Errorf("%s --version smoke check failed: %v\n%s", bin, cerr, string(out))
		}
	}
	if !foundAny {
		t.Skip("wezterm/zellij/kitty binaries absent on host; install artifact checks passed")
	}
}

// ============================================================================
// F27 Tier 2: Modal backdrop & EPERM scanner boundaries
// ============================================================================

func TestTier2_F27_EPERMPushedPast60LineScrollbackStillFlagged(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	sshPath := filepath.Join(env.Home, ".ssh", "id_ed25519")
	var sb strings.Builder
	sb.WriteString("#!/bin/sh\n")
	fmt.Fprintf(&sb, "printf 'EPERM: operation not permitted: %%s\\n' %s\n", shellQuote(sshPath))
	sb.WriteString("i=1\nwhile [ $i -le 85 ]; do\n  printf 'CLEAN_FILLER_%d\\n' \"$i\"\n  i=$((i + 1))\ndone\n")
	sb.WriteString("printf 'TAIL_READY\\n'\nwhile IFS= read -r line; do [ \"$line\" = \"QUIT\" ] && break; done\n")
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(sb.String()), 0o755); err != nil {
		t.Fatalf("write claude script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAIL_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not finish filler output")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "tools & folders") || strings.Contains(plain, "scope")
	}) {
		t.Fatalf("modal did not render:\n%s", stripANSI(sess.Snapshot()))
	}

	idxAlt := strings.LastIndex(sess.Snapshot(), "\x1b[?1049h")
	modalText := strings.ToLower(stripANSI(sess.Snapshot()[idxAlt:]))
	if !strings.Contains(modalText, "id_ed25519") || !strings.Contains(modalText, "ssh") {
		t.Errorf("expected full-generation EPERM >60 lines back to remain flagged in banner:\n%s", modalText)
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F27_CleanOutputHasNoEPERMBanner(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALL_CLEAN_OUTPUT", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALL_CLEAN_OUTPUT", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "active tools & integrations") || strings.Contains(plain, "scope (") || strings.Contains(plain, "scope:")
	}) {
		t.Fatalf("modal content did not render:\n%s", stripANSI(sess.Snapshot()))
	}

	idxAlt := strings.LastIndex(sess.Snapshot(), "\x1b[?1049h")
	modalText := strings.ToLower(stripANSI(sess.Snapshot()[idxAlt:]))
	if strings.Contains(modalText, "eperm") || strings.Contains(modalText, "quick-stage") {
		t.Errorf("clean output falsely triggered EPERM banner:\n%s", modalText)
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F27_DockerSockVsDotDockerMappingBoundary(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	dockerCfg := filepath.Join(env.Home, ".docker", "config.json")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStderr: "EPERM: operation not permitted: " + dockerCfg,
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("config.json", 10*time.Second); !ok {
		t.Fatalf("claude did not emit docker path")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "docker") && strings.Contains(plain, "tab")
	}) {
		t.Errorf("expected ~/.docker/config.json to suggest docker cap:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F27_GNUPGPathSuggestsGPGCapability(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	gpgPath := filepath.Join(env.Home, ".gnupg", "pubring.kbx")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStderr: "Permission denied: " + gpgPath,
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("pubring.kbx", 10*time.Second); !ok {
		t.Fatalf("claude did not emit gnupg path")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Contains(strings.ToLower(stripANSI(sess.Snapshot())), "gpg")
	}) {
		t.Errorf("expected ~/.gnupg path to suggest gpg:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F27_MultipleEPERMPathsInTailHandledCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	sshPath := filepath.Join(env.Home, ".ssh", "id_rsa")
	awsPath := filepath.Join(env.Home, ".aws", "credentials")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStderr: "EPERM: " + sshPath + "\nEACCES: " + awsPath,
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("credentials", 10*time.Second); !ok {
		t.Fatalf("claude did not emit EPERM lines")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "ssh") || strings.Contains(plain, "aws")
	}) {
		t.Errorf("multi-EPERM banner missing ssh/aws suggestion:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

// ============================================================================
// F28 Tier 2: Tab 1 Permissions & Sandbox boundaries
// ============================================================================

func TestTier2_F28_SmallPTY40x12RendersTab1WithoutPanic(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "SMALL_TAB1", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 12, 40, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SMALL_TAB1", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal failed to open at 40x12")
	}
	_ = sess.WriteBytes([]byte("3"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("40x12 modal exit = %d (err=%v)", code, err)
	}
}

func TestTier2_F28_SIGWINCHResizeWhileModalOpenDoesNotCrashVT(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "RESIZE_MODAL", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("RESIZE_MODAL", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.Resize(30, 120)
	time.Sleep(80 * time.Millisecond)
	_ = sess.Resize(16, 60)
	time.Sleep(80 * time.Millisecond)

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("AFTER_RESIZE\n"))
	if _, ok := sess.WaitForOutput("ECHO:AFTER_RESIZE", 5*time.Second); !ok {
		t.Errorf("child unresponsive after modal SIGWINCH")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F28_StageInvalidNetworkModeRejected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "NET_STAGE_BAD", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("NET_STAGE_BAD", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, _, code := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--network", "bogus-net")
	if code == 0 {
		t.Errorf("stage accepted invalid network mode")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F28_StageDuplicateCapIsIdempotent(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "DUP_CAP", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("DUP_CAP", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	pidStr := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	for range 2 {
		if _, stderr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--with", "k8s"); code != 0 {
			t.Fatalf("stage k8s failed (%d): %s", code, stderr)
		}
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func hasUnguardedControl(v any) bool {
	switch tv := v.(type) {
	case map[string]any:
		for k, val := range tv {
			if strings.Contains(strings.ToLower(k), "unguard") {
				b, _ := json.Marshal(val)
				if strings.Contains(strings.ToLower(string(b)), "aide-control") {
					return true
				}
			}
			if hasUnguardedControl(val) {
				return true
			}
		}
	case []any:
		for _, item := range tv {
			if hasUnguardedControl(item) {
				return true
			}
		}
	}
	return false
}

func TestTier2_F28_AideControlGuardCannotBeDisabledViaSessionStage(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "GUARD_LOCK", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("GUARD_LOCK", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	pidStr := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	_, _, code := env.runAide(t, env.Root,
		"session", "stage", "--pid", pidStr, "--unguard", "aide-control")
	if code == 0 {
		t.Errorf("session stage --unguard aide-control unexpectedly exited 0")
	}

	inspectOut, inspectErr, inspectCode := env.runAide(t, env.Root,
		"session", "inspect", "--pid", pidStr, "--format", "json")
	if inspectCode != 0 {
		t.Fatalf("session inspect failed (%d): %s", inspectCode, inspectErr)
	}
	var inspectDoc map[string]any
	if err := json.Unmarshal([]byte(inspectOut), &inspectDoc); err != nil {
		t.Fatalf("unmarshal session inspect JSON: %v\n%s", err, inspectOut)
	}
	if hasUnguardedControl(inspectDoc) {
		t.Errorf("aide-control appeared in staged/active unguard state:\n%s", inspectOut)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

// ============================================================================
// F29 Tier 2: Tab 2 Runtime & Route boundaries
// ============================================================================

func TestTier2_F29_HarnessSwitchFlagsFreshConversationInGate(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "HSW_CLAUDE", KeepAlive: true, EchoStdin: true})
	env.installStub(t, stubSpec{Name: "codex", EmitStdout: "HSW_CODEX", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n  codex:\n    binary: codex\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("HSW_CLAUDE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Default harness switch transfers conversation via initial catch-up prompt.
	_, stderr, code := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--agent", "codex")
	if code != 0 {
		t.Fatalf("stage --agent codex failed (%d): %s", code, stderr)
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("\r"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "codex") && strings.Contains(plain, "transfers conversation")
	}) {
		t.Errorf("confirmation gate did not show conversation transfer on default harness switch:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	time.Sleep(100 * time.Millisecond)
	closeOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutputAfter("\x1b[?1049l", closeOff, 5*time.Second)

	// Explicit --transfer fresh flags fresh conversation in the confirmation gate.
	_, stderr, code = env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--agent", "codex", "--transfer", "fresh")
	if code != 0 {
		t.Fatalf("stage --agent codex --transfer fresh failed (%d): %s", code, stderr)
	}

	modal2Off := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutputAfter("\x1b[?1049h", modal2Off, 5*time.Second)
	enterFresh := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("\r"))

	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= enterFresh {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[enterFresh:]))
		return strings.Contains(plain, "codex") && strings.Contains(plain, "fresh conversation")
	}) {
		t.Errorf("confirmation gate did not flag fresh conversation with --transfer fresh:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	time.Sleep(100 * time.Millisecond)
	closeOff = sess.SnapshotLen()
	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutputAfter("\x1b[?1049l", closeOff, 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F29_MissingSopsKeyAbortsRestartLeavingChildAlive(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	secretVal := syntheticSecret("abort-sops")
	seedSopsStore(t, env, "work", "tok", secretVal)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "SOPS_ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
credentials:
  work_tok:
    backend: age
    store: work
    key: tok
    env: [TOK]
    agents: [claude]
default_credentials: [work_tok]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SOPS_ALIVE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Rotate secret ciphertext on disk so sessionSecretCache misses before deleting age key file.
	_ = os.Remove(filepath.Join(env.configDir(), "secrets", "work.enc.yaml"))
	seedSopsStore(t, env, "work", "tok", secretVal+"-rotated")
	_ = os.Remove(env.ExtraEnv["SOPS_AGE_KEY_FILE"])

	key := mustReadBridgeKey(t, env)
	_, _, code := env.runAideStdin(t, env.Root, key,
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--with", "k8s", "--ui-bridge-stdin")
	if code == 0 {
		t.Errorf("expected apply to fail when SOPS key is missing")
	}

	_ = sess.WriteBytes([]byte("STILL_OK\n"))
	if _, ok := sess.WaitForOutput("ECHO:STILL_OK", 5*time.Second); !ok {
		t.Fatalf("child killed despite SOPS validation error")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("expected 1 generation, got %d", len(gens))
	}
}

func TestTier2_F29_CorruptProjectYAMLAbortsRestartLeavingChildAlive(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "YAML_ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("YAML_ALIVE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	env.writeProjectConfig(t, repoDir, "capabilities: [\n  invalid yaml: ::::")

	key := mustReadBridgeKey(t, env)
	_, _, code := env.runAideStdin(t, repoDir, key,
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code == 0 {
		t.Errorf("expected restart to fail on corrupt .aide.yaml")
	}

	_ = sess.WriteBytes([]byte("YAML_STILL_OK\n"))
	if _, ok := sess.WaitForOutput("ECHO:YAML_STILL_OK", 5*time.Second); !ok {
		t.Fatalf("child died despite invalid .aide.yaml")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F29_StageUnknownGatewayRejected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "GW_BAD", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("GW_BAD", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, _, code := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--gateway", "no-such-gw")
	if code == 0 {
		t.Errorf("stage accepted unknown gateway")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F29_AutoApproveToggleStagedAndAppliedOnRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "AUTO_APP", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("AUTO_APP", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	_, stderr, code := env.runAideStdin(t, env.Root, key,
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--auto-approve=true", "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("apply --auto-approve=true failed (%d): %s", code, stderr)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "AUTO_APP") >= 2
	}) {
		t.Fatalf("child did not restart")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(strings.Join(gens[1].Args, " "), "--dangerously-skip-permissions") {
		t.Errorf("expected gen2 claude args to include --dangerously-skip-permissions, got %v", gens)
	}
}

// ============================================================================
// F30 Tier 2: Tab 3 Usage & Diagnostics boundaries
// ============================================================================

func TestTier2_F30_CCUsageStubNonZeroExitDegradesGracefully(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	ccLog := filepath.Join(env.Root, "ccusage-err.log")
	installCCUsageStub(t, env, ccusageStubSpec{LogFile: ccLog, ExitCode: 2})
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "CC_ERR", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CC_ERR", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("5"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return (strings.Contains(plain, "policy") || strings.Contains(plain, "diagnos")) &&
			(strings.Contains(plain, "unavailable") || strings.Contains(plain, "ccusage stub error"))
	}) {
		t.Errorf("Tab 3 failed to render policy/diagnostics/error state on ccusage failure:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("Tab 3 crashed on ccusage error: code=%d err=%v", code, err)
	}
	if _, err := os.Stat(ccLog); err != nil {
		t.Errorf("ccusage stub was not invoked from Tab 3: %v", err)
	}
}

func TestTier2_F30_CCUsageZeroTotalsHandledCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	ccLog := filepath.Join(env.Root, "ccusage-zero.log")
	zeroScript := fmt.Sprintf("#!/bin/sh\nprintf 'ARGS=%%s\\n' \"$*\" >> %s\nprintf '{\"daily\":[],\"totals\":{\"inputTokens\":0,\"outputTokens\":0,\"cacheCreationTokens\":0,\"cacheReadTokens\":0,\"totalTokens\":0,\"totalCost\":0}}\\n'\n", shellQuote(ccLog))
	if err := os.WriteFile(filepath.Join(env.BinDir, "ccusage"), []byte(zeroScript), 0o755); err != nil {
		t.Fatalf("write zero ccusage: %v", err)
	}
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "CC_ZERO", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CC_ZERO", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("5"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "$0.00") || strings.Contains(plain, "0.00") || strings.Contains(plain, "0 tokens")
	}) {
		t.Errorf("Tab 3 failed to render $0.00 / 0.00 / 0 tokens usage:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if _, err := os.Stat(ccLog); err != nil {
		t.Errorf("ccusage zero stub was not invoked from Tab 3: %v", err)
	}
}

func TestTier2_F30_Tab3DiagnoseRedactsSecretsAndOSC7577Token(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["PATH"] = envPathWithout(env, "ccusage")
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	secretVal := syntheticSecret("tab3-redact")
	seedSopsStore(t, env, "work", "api_key", secretVal)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "DIAG_REDACT", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
credentials:
  work_key:
    backend: age
    store: work
    key: api_key
    env: [SECRET_KEY]
    agents: [claude]
default_credentials: [work_key]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("DIAG_REDACT", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("5"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte("d"))

	if !waitForCondition(5*time.Second, func() bool {
		return len(findDiagnoseReports(t, env)) >= 1
	}) {
		t.Fatalf("no diagnose report generated on Tab 3 'd'")
	}

	report := mustReadFile(t, findDiagnoseReports(t, env)[0])
	if strings.Contains(report, secretVal) || strings.Contains(report, outerTok) {
		t.Errorf("diagnose report leaked secret or OSC7577_TOKEN")
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F30_Tab3DiagnoseDirAndReportPermissions(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["PATH"] = envPathWithout(env, "ccusage")
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "DIAG_PERMS", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("DIAG_PERMS", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("5"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte("d"))

	if !waitForCondition(5*time.Second, func() bool {
		return len(findDiagnoseReports(t, env)) >= 1
	}) {
		t.Fatalf("no diagnose report created")
	}

	assertFileMode(t, filepath.Join(env.cacheDir(), "diagnose"), 0o700)
	assertFileMode(t, findDiagnoseReports(t, env)[0], 0o600)

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F30_MultipleDKeypressesNeverRestartChild(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["PATH"] = envPathWithout(env, "ccusage")
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "DIAG_MULTI", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("DIAG_MULTI", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("5"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte("d"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte("d"))
	time.Sleep(150 * time.Millisecond)

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("multiple Tab 3 'd' presses restarted child (%d gens)", len(gens))
	}
}

// ============================================================================
// F31 Tier 2: Tab 4 Active Sessions boundaries
// ============================================================================

func TestTier2_F31_Tab4SingleSelfSessionShownCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB4_SELF", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB4_SELF", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("["))

	pidStr := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Contains(stripANSI(sess.Snapshot()), pidStr)
	}) {
		t.Errorf("Tab 4 missing self PID %s", pidStr)
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F31_Tab4SkipsCorruptMetaJSONWithoutCrashing(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	badDir := filepath.Join(env.stateDir(), "ctl", "999996")
	if err := os.MkdirAll(badDir, 0o700); err != nil {
		t.Fatalf("mkdir badDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "meta.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write corrupt meta.json: %v", err)
	}
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB4_BADJSON", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB4_BADJSON", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("["))
	pidStr := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Contains(stripANSI(sess.Snapshot()), pidStr)
	}) {
		t.Errorf("Tab 4 crashed or omitted live PID %s on corrupt meta.json", pidStr)
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F31_Tab4DropsPeerAfterPeerExits(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB4_PEER_EXIT", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	s1 := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	s2 := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := s1.WaitForOutput("TAB4_PEER_EXIT", 10*time.Second); !ok {
		t.Fatalf("s1 did not start")
	}
	if _, ok := s2.WaitForOutput("TAB4_PEER_EXIT", 10*time.Second); !ok {
		t.Fatalf("s2 did not start")
	}
	waitForCtlMeta(t, env, s1.cmd.Process.Pid, 5*time.Second)
	waitForCtlMeta(t, env, s2.cmd.Process.Pid, 5*time.Second)

	pid1Str := fmt.Sprintf("%d", s1.cmd.Process.Pid)
	pid2Str := fmt.Sprintf("%d", s2.cmd.Process.Pid)
	_ = s2.WriteBytes([]byte("QUIT\n"))
	_, _ = s2.WaitExit(10 * time.Second)

	_ = s1.WriteBytes([]byte{0x1D})
	_, _ = s1.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = s1.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = s1.WriteBytes([]byte("["))

	if !waitForCondition(5*time.Second, func() bool {
		snap := s1.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		return strings.Contains(stripANSI(snap[idxAlt:]), pid1Str)
	}) {
		t.Fatalf("Tab 4 did not render own PID %s:\n%s", pid1Str, stripANSI(s1.Snapshot()))
	}

	idxAlt := strings.LastIndex(s1.Snapshot(), "\x1b[?1049h")
	if strings.Contains(stripANSI(s1.Snapshot()[idxAlt:]), pid2Str) {
		t.Errorf("Tab 4 still lists exited peer PID %s", pid2Str)
	}

	_ = s1.WriteBytes([]byte{0x1B})
	_, _ = s1.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = s1.WriteBytes([]byte("QUIT\n"))
	_, _ = s1.WaitExit(10 * time.Second)
}

func TestTier2_F31_Tab4DisplaysMuxPaneIDs(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["TMUX_PANE"] = "%33"
	env.ExtraEnv["HERDR_PANE_ID"] = "hp-tab4"
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB4_MUX", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB4_MUX", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("["))
	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(sess.Snapshot())
		return strings.Contains(plain, "%33") || strings.Contains(plain, "hp-tab4")
	}) {
		t.Errorf("Tab 4 missing mux pane IDs:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F31_Tab4SmallTerminal40x12RendersCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB4_SM", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 12, 40, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB4_SM", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("["))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("Tab 4 small PTY exit = %d (err=%v)", code, err)
	}
}

// ============================================================================
// F32 Tier 2: Modal footer, restart gate & theme boundaries
// ============================================================================

func TestTier2_F32_EnterWithZeroStagedChangesDoesNotRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "ZERO_STAGE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ZERO_STAGE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "active tools & integrations") || strings.Contains(plain, "scope (") || strings.Contains(plain, "scope:")
	}) {
		t.Fatalf("modal content did not render:\n%s", stripANSI(sess.Snapshot()))
	}
	_ = sess.WriteBytes([]byte("\r"))
	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("modal did not close")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("Enter with 0 staged changes restarted child (%d gens)", len(gens))
	}
}

func TestTier2_F32_NoColorStripsANSISGRColorsInModal(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["NO_COLOR"] = "1"
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "NOCOLOR_MODAL", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("NOCOLOR_MODAL", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "active tools & integrations") || strings.Contains(plain, "scope (") || strings.Contains(plain, "scope:") ||
			strings.Contains(plain, "staged") || strings.Contains(plain, "runtime")
	}) {
		t.Fatalf("modal content did not render under NO_COLOR=1:\n%s", stripANSI(sess.Snapshot()))
	}

	snap := sess.Snapshot()
	idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
	modalSlice := snap[idxAlt:]
	if hasANSISGRColor(modalSlice) {
		t.Errorf("NO_COLOR=1 modal emitted SGR color codes:\n%q", modalSlice)
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F32_HotkeyInsideModalForwardsLiteralByteToChild(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "FWD_HOTKEY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("FWD_HOTKEY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	_ = sess.WriteBytes([]byte{0x1D}) // Second Ctrl+] closes modal and forwards 0x1D
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("second Ctrl+] did not close modal")
	}
	_ = sess.WriteBytes([]byte("\nQUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	raw := mustReadFile(t, logFile)
	if !strings.Contains(raw, "\x1d") {
		t.Errorf("child did not receive literal 0x1D forwarded from ModalOpen:\n%q", raw)
	}
}

func TestTier2_F32_BracketedPasteWithCtrlRightBracketDoesNotOpenModal(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "PASTE_SAFE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("PASTE_SAFE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.SendBracketedPaste([]byte("hello\x1dworld"))
	_ = sess.WriteBytes([]byte("AFTER_PASTE\n"))
	if _, ok := sess.WaitForOutput("AFTER_PASTE", 5*time.Second); !ok {
		t.Fatalf("paste echo did not arrive")
	}

	if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
		t.Errorf("bracketed paste containing 0x1D falsely opened modal")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier2_F32_MultipleOpenCloseCyclesPreserveChildState(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "CYCLE_OK", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CYCLE_OK", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	for i := range 3 {
		_ = sess.WriteBytes([]byte{0x1D})
		if _, ok := sess.WaitForOutputCount("\x1b[?1049h", i+1, 5*time.Second); !ok {
			t.Fatalf("cycle %d failed to enter modal", i+1)
		}
		_ = sess.WriteBytes([]byte{0x1B})
		if _, ok := sess.WaitForOutputCount("\x1b[?1049l", i+1, 5*time.Second); !ok {
			t.Fatalf("cycle %d failed to exit modal", i+1)
		}
		ping := fmt.Sprintf("PING_%d", i+1)
		_ = sess.WriteBytes([]byte(ping + "\n"))
		if _, ok := sess.WaitForOutput("ECHO:"+ping, 5*time.Second); !ok {
			t.Fatalf("child failed echo on cycle %d", i+1)
		}
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

// ============================================================================
// F33 Tier 2: Standalone TUI boundaries
// ============================================================================

func TestTier2_F33_AideConfigNonTTYPipedStdioFailsCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	stdout, stderr, code := env.runAideStdin(t, env.Root, "", "config")
	if code == 0 {
		t.Errorf("aide config without TTY unexpectedly exited 0 (stdout=%q)", stdout)
	}
	if !strings.Contains(strings.ToLower(stdout+stderr), "tty") &&
		!strings.Contains(strings.ToLower(stdout+stderr), "terminal") {
		t.Errorf("expected clear TTY error from non-TTY aide config, got stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestTier2_F33_AideConfigNonInteractiveFlagFailsCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, stderr, code := env.runAide(t, env.Root, "config", "--non-interactive")
	if code == 0 {
		t.Errorf("aide config --non-interactive unexpectedly succeeded (stderr=%q)", stderr)
	}
}

func TestTier2_F33_AideInitUINonTTYFailsCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, stderr, code := env.runAideStdin(t, env.Root, "", "init", "--ui")
	if code == 0 {
		t.Errorf("aide init --ui without TTY unexpectedly succeeded (stderr=%q)", stderr)
	}
}

func TestTier2_F33_AideConfigWithoutConfigAutoSelectsOnboarding(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 110, "config")
	if !waitForCondition(10*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "first-run setup")
	}) {
		t.Fatalf("aide config with no config.yaml did not open First-Run Setup modal:\n%s", stripANSI(sess.Snapshot()))
	}
	// Close First-Run Setup modal (Esc), wait for Overview canvas, then quit on 'q'.
	escOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte{0x1B})
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= escOff {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[escOff:]))
		return strings.Contains(plain, "profile summary")
	}) {
		t.Fatalf("Esc did not dismiss First-Run Setup to SPA:\n%s", stripANSI(sess.Snapshot()))
	}
	_ = sess.WriteBytes([]byte("q"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("aide config exit = %d (err=%v)", code, err)
	}
}

func TestTier2_F33_AideConfigSmallPTY40x12AndNoColorRenderCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["NO_COLOR"] = "1"
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 12, 40, "config")
	if !waitForCondition(10*time.Second, func() bool {
		return len(strings.TrimSpace(stripANSI(sess.Snapshot()))) > 0
	}) {
		t.Fatalf("aide config rendered empty output on 40x12")
	}
	if hasANSISGRColor(sess.Snapshot()) {
		t.Errorf("NO_COLOR=1 aide config emitted SGR color sequences")
	}
	_ = sess.WriteBytes([]byte("q"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("aide config 40x12 NO_COLOR exit = %d (err=%v)", code, err)
	}
}

// ============================================================================
// F35 Tier 2: Documentation parity boundaries
// ============================================================================

func TestTier2_F35_LiveSandboxGuardsJSONParityWithDocsSandbox(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	out, stderr, code := env.runAide(t, env.Root, "sandbox", "guards", "--format", "json")
	if code != 0 {
		t.Fatalf("aide sandbox guards --format json failed (%d): %s", code, stderr)
	}
	var guards []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(out), &guards); err != nil {
		t.Fatalf("unmarshal guards JSON: %v", err)
	}
	doc := mustReadFile(t, filepath.Join(repoRoot, "docs", "sandbox.md"))
	for _, g := range guards {
		if !strings.Contains(doc, g.Name) {
			t.Errorf("docs/sandbox.md missing live guard %q (%s)", g.Name, g.Type)
		}
	}
}

func TestTier2_F35_LiveCapListJSONMuxParityWithDocsCapabilities(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	out, stderr, code := env.runAide(t, env.Root, "cap", "list", "--format", "json")
	if code != 0 {
		t.Fatalf("aide cap list --format json failed (%d): %s", code, stderr)
	}
	var caps []struct {
		Name   string `json:"name"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal([]byte(out), &caps); err != nil {
		t.Fatalf("unmarshal cap list JSON: %v", err)
	}
	doc := mustReadFile(t, filepath.Join(repoRoot, "docs", "capabilities.md"))
	for _, muxCap := range []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"} {
		found := false
		for _, c := range caps {
			if c.Name == muxCap {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("live aide cap list missing mux capability %q", muxCap)
		}
		if !strings.Contains(doc, "`"+muxCap+"`") {
			t.Errorf("docs/capabilities.md missing live capability `%s`", muxCap)
		}
	}
}

func TestTier2_F35_LiveCLIHelpParityWithDocsCLIReference(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	cliDoc := mustReadFile(t, filepath.Join(repoRoot, "docs", "cli-reference.md"))

	rootOut, _, rootCode := env.runAide(t, env.Root, "--help")
	if rootCode != 0 {
		t.Fatalf("aide --help failed")
	}
	for _, sub := range []string{"session", "restart", "mux", "config"} {
		if !strings.Contains(rootOut, sub) {
			t.Errorf("aide --help missing subcommand %q", sub)
		}
		if !strings.Contains(cliDoc, "aide "+sub) {
			t.Errorf("docs/cli-reference.md missing subcommand %q", "aide "+sub)
		}
	}
	for _, rootFlag := range []string{"--resume", "--no-session-host"} {
		if !strings.Contains(rootOut, rootFlag) {
			t.Errorf("aide --help missing flag %q", rootFlag)
		}
		if !strings.Contains(cliDoc, rootFlag) {
			t.Errorf("docs/cli-reference.md missing flag %q", rootFlag)
		}
	}
}

func TestTier2_F35_ConfigSchemaTUIKeyParityWithDocsConfiguration(t *testing.T) {
	t.Parallel()
	schema := mustReadFile(t, filepath.Join(repoRoot, "schemas", "config.schema.json"))
	cfgDoc := mustReadFile(t, filepath.Join(repoRoot, "docs", "configuration.md"))

	if !strings.Contains(schema, "tui_key") {
		t.Fatalf("schemas/config.schema.json missing tui_key")
	}
	if !strings.Contains(cfgDoc, "tui_key") || !strings.Contains(strings.ToLower(cfgDoc), "ctrl+]") {
		t.Errorf("docs/configuration.md out of sync with schemas/config.schema.json for tui_key")
	}
}

func TestTier2_F35_NoStalePreM1ClaimsAcrossAllSixDocFiles(t *testing.T) {
	t.Parallel()
	docPaths := []string{
		filepath.Join(repoRoot, "README.md"),
		filepath.Join(repoRoot, "DESIGN.md"),
		filepath.Join(repoRoot, "docs", "cli-reference.md"),
		filepath.Join(repoRoot, "docs", "configuration.md"),
		filepath.Join(repoRoot, "docs", "sandbox.md"),
		filepath.Join(repoRoot, "docs", "capabilities.md"),
	}
	stalePhrases := []string{
		"11 guards active by default",
		"11 guards active out of the box",
		"13 built-in guards",
		"24 built-in capabilities",
	}
	for _, p := range docPaths {
		lower := strings.ToLower(mustReadFile(t, p))
		for _, stale := range stalePhrases {
			if strings.Contains(lower, stale) {
				t.Errorf("%s still contains stale claim %q", p, stale)
			}
		}
	}
}
