package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// ============================================================================
// F20: Per-instance ctl/<pid>/meta.json
// ============================================================================

func TestTier1_F20_MetaJSONCreatedWith0600PermsIn0700Dir(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "META_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("META_READY", 10*time.Second); !ok {
		t.Fatalf("claude stub did not start:\n%s", sess.Snapshot())
	}

	pid := sess.cmd.Process.Pid
	_, metaPath := waitForCtlMeta(t, env, pid, 5*time.Second)
	meta := readCtlMeta(t, metaPath)

	assertFileMode(t, filepath.Join(env.stateDir(), "ctl"), 0o700)
	assertFileMode(t, filepath.Dir(metaPath), 0o700)
	assertFileMode(t, metaPath, 0o600)

	if meta.SchemaVersion != 1 {
		t.Errorf("meta.SchemaVersion = %d, want 1", meta.SchemaVersion)
	}
	if meta.PID != pid {
		t.Errorf("meta.PID = %d, want %d", meta.PID, pid)
	}
	if meta.StartTime <= 0 {
		t.Errorf("meta.StartTime = %d, want > 0", meta.StartTime)
	}
	if meta.AideSessionID == "" {
		t.Errorf("meta.AideSessionID is empty")
	}
	if meta.Socket == "" || !strings.HasSuffix(meta.Socket, filepath.Join("ctl", fmt.Sprintf("%d", pid), "api.sock")) {
		t.Errorf("meta.Socket = %q, want .../ctl/%d/api.sock", meta.Socket, pid)
	}
	if meta.CWD != repoDir || meta.ProjectRoot != repoDir {
		t.Errorf("meta cwd/project_root = (%q, %q), want (%q, %q)", meta.CWD, meta.ProjectRoot, repoDir, repoDir)
	}
	if meta.Profile != "work" || meta.Harness != "claude" {
		t.Errorf("meta profile/harness = (%q, %q), want (work, claude)", meta.Profile, meta.Harness)
	}
	if meta.TTY == "" {
		t.Errorf("meta.TTY is empty")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F20_MetaJSONRemovedCleanlyOnExit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "CLEAN_EXIT_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CLEAN_EXIT_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	pid := sess.cmd.Process.Pid
	_, metaPath := waitForCtlMeta(t, env, pid, 5*time.Second)

	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	if !waitForCondition(3*time.Second, func() bool {
		_, serr := os.Stat(filepath.Dir(metaPath))
		return os.IsNotExist(serr)
	}) {
		t.Errorf("ctl/%d directory still exists after clean exit", pid)
	}
}

func TestTier1_F20_MetaJSONCapturesAllSixMuxPaneFields(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["REX_BLOCK"] = "block:01a10dd6-ce31-760a-a9e5-c273c73fdd7e"
	env.ExtraEnv["HERDR_PANE_ID"] = "hp-101"
	env.ExtraEnv["TMUX_PANE"] = "%9"
	env.ExtraEnv["WEZTERM_PANE"] = "42"
	env.ExtraEnv["ZELLIJ_PANE_ID"] = "terminal_7"
	env.ExtraEnv["KITTY_WINDOW_ID"] = "18"
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "PANES_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("PANES_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if meta.Panes.RexBlock != env.ExtraEnv["REX_BLOCK"] {
		t.Errorf("panes.rex_block = %q, want %q", meta.Panes.RexBlock, env.ExtraEnv["REX_BLOCK"])
	}
	if meta.Panes.HerdrPane != env.ExtraEnv["HERDR_PANE_ID"] {
		t.Errorf("panes.herdr_pane = %q, want %q", meta.Panes.HerdrPane, env.ExtraEnv["HERDR_PANE_ID"])
	}
	if meta.Panes.TmuxPane != env.ExtraEnv["TMUX_PANE"] {
		t.Errorf("panes.tmux_pane = %q, want %q", meta.Panes.TmuxPane, env.ExtraEnv["TMUX_PANE"])
	}
	if meta.Panes.WeztermPane != env.ExtraEnv["WEZTERM_PANE"] {
		t.Errorf("panes.wezterm_pane = %q, want %q", meta.Panes.WeztermPane, env.ExtraEnv["WEZTERM_PANE"])
	}
	if meta.Panes.ZellijPane != env.ExtraEnv["ZELLIJ_PANE_ID"] {
		t.Errorf("panes.zellij_pane = %q, want %q", meta.Panes.ZellijPane, env.ExtraEnv["ZELLIJ_PANE_ID"])
	}
	if meta.Panes.KittyWindow != env.ExtraEnv["KITTY_WINDOW_ID"] {
		t.Errorf("panes.kitty_window = %q, want %q", meta.Panes.KittyWindow, env.ExtraEnv["KITTY_WINDOW_ID"])
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F20_MetaJSONContainsZeroPlaintextSecrets(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	secretVal := syntheticSecret("meta-secret")
	seedSopsStore(t, env, "work", "api_token", secretVal)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "SECRET_META_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
credentials:
  work_api:
    backend: age
    store: work
    key: api_token
    env: [WORK_TOKEN]
    agents: [claude]
default_credentials: [work_api]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SECRET_META_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_, metaPath := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	rawMeta := mustReadFile(t, metaPath)
	if strings.Contains(rawMeta, secretVal) {
		t.Errorf("meta.json leaked plaintext secret value")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F20_MetaJSONRecordsSeededHarnessSessionID(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "SID_META_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SID_META_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) == 0 {
		t.Fatalf("no stub generations logged")
	}
	seededSID := argValueAfter(gens[0].Args, "--session-id")
	if seededSID == "" {
		t.Fatalf("claude did not receive --session-id: %v", gens[0].Args)
	}
	if meta.HarnessSessionID != seededSID {
		t.Errorf("meta.HarnessSessionID = %q, want %q", meta.HarnessSessionID, seededSID)
	}
}

// ============================================================================
// F21: api.sock & peer-PID ancestry rejection
// ============================================================================

func TestTier1_F21_APISockCreatedWith0600PermsAndSiblingInspect200(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "SOCK_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SOCK_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	assertFileMode(t, meta.Socket, 0o600)

	status, body, err := unixHTTPDo(meta.Socket, "GET", "/v1/inspect", nil, nil)
	if err != nil {
		t.Fatalf("GET /v1/inspect failed: %v", err)
	}
	if status != 200 {
		t.Fatalf("GET /v1/inspect status = %d, want 200 (body=%s)", status, string(body))
	}
	var payload map[string]any
	if jerr := json.Unmarshal(body, &payload); jerr != nil {
		t.Fatalf("GET /v1/inspect invalid JSON: %v\nbody=%s", jerr, string(body))
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F21_ChildProcessDialingAPISockGets403EvenWithoutSandbox(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	curlBin := requireTool(t, "curl")

	resultFile := filepath.Join(env.Root, "child-dial.txt")
	childScript := fmt.Sprintf(`#!/bin/sh
printf 'CHILD_ALIVE\n'
while IFS= read -r line; do
  if [ "$line" = "PROBE" ]; then
    sock=$(ls %s/*/api.sock 2>/dev/null | head -n1)
    code=$(%s -s -o /dev/null -w '%%{http_code}' --unix-socket "$sock" http://aide.local/v1/inspect || true)
    printf 'CHILD_HTTP=%%s\n' "$code" > %s
    printf 'PROBE_DONE\n'
  fi
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(filepath.Join(env.stateDir(), "ctl")), shellQuote(curlBin), shellQuote(resultFile))

	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(childScript), 0o755); err != nil {
		t.Fatalf("write claude script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CHILD_ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte("PROBE\n"))
	if _, ok := sess.WaitForOutput("PROBE_DONE", 5*time.Second); !ok {
		t.Fatalf("child probe did not complete:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	got := strings.TrimSpace(mustReadFile(t, resultFile))
	if got != "CHILD_HTTP=403" {
		t.Errorf("child api.sock HTTP status = %q, want CHILD_HTTP=403", got)
	}
}

func TestTier1_F21_GrandchildSubprocessDialingAPISockGets403(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	curlBin := requireTool(t, "curl")

	resultFile := filepath.Join(env.Root, "grandchild-dial.txt")
	childScript := fmt.Sprintf(`#!/bin/sh
printf 'GC_READY\n'
while IFS= read -r line; do
  if [ "$line" = "PROBE" ]; then
    sock=$(ls %s/*/api.sock 2>/dev/null | head -n1)
    sh -c 'sh -c "%s -s -o /dev/null -w %%{http_code} --unix-socket \"$1\" http://aide.local/v1/inspect" _ "$1"' _ "$sock" > %s
    printf 'GC_DONE\n'
  fi
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(filepath.Join(env.stateDir(), "ctl")), curlBin, shellQuote(resultFile))

	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(childScript), 0o755); err != nil {
		t.Fatalf("write claude script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("GC_READY", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte("PROBE\n"))
	if _, ok := sess.WaitForOutput("GC_DONE", 5*time.Second); !ok {
		t.Fatalf("grandchild probe did not finish")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	got := strings.TrimSpace(mustReadFile(t, resultFile))
	if got != "403" {
		t.Errorf("grandchild api.sock HTTP status = %q, want 403", got)
	}
}

func TestTier1_F21_ChildInvokingAideSessionCLIGetsRejected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	resultFile := filepath.Join(env.Root, "child-cli-probe.txt")
	pidFile := filepath.Join(env.Root, "aide.pid")
	childScript := fmt.Sprintf(`#!/bin/sh
printf 'CLI_READY\n'
while IFS= read -r line; do
  if [ "$line" = "PROBE" ]; then
    target=$(cat %s)
    out=$(%s session inspect --pid "$target" 2>&1)
    rc=$?
    printf 'RC=%%d\nOUT=%%s\n' "$rc" "$out" > %s
    printf 'CLI_DONE\n'
  fi
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(pidFile), shellQuote(aideBin), shellQuote(resultFile))

	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(childScript), 0o755); err != nil {
		t.Fatalf("write claude script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CLI_READY", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d", sess.cmd.Process.Pid)), 0o600); err != nil {
		t.Fatalf("write pidFile: %v", err)
	}

	_ = sess.WriteBytes([]byte("PROBE\n"))
	if _, ok := sess.WaitForOutput("CLI_DONE", 5*time.Second); !ok {
		t.Fatalf("child probe timed out")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	got := mustReadFile(t, resultFile)
	if strings.HasPrefix(got, "RC=0\n") {
		t.Errorf("child process was allowed to inspect its own aide host via api.sock:\n%s", got)
	}
}

func TestTier1_F21_SiblingInspectReflectsActiveCapabilitiesAndZeroSecrets(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	secretVal := syntheticSecret("inspect-sec")
	seedSopsStore(t, env, "work", "db_pass", secretVal)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "INSPECT_SOCK_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
credentials:
  work_db:
    backend: age
    store: work
    key: db_pass
    env: [DB_PASS]
    agents: [claude]
default_credentials: [work_db]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude", "--with", "docker")
	if _, ok := sess.WaitForOutput("INSPECT_SOCK_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	status, body, err := unixHTTPDo(meta.Socket, "GET", "/v1/inspect", nil, nil)
	if err != nil || status != 200 {
		t.Fatalf("GET /v1/inspect = (%d, %v): %s", status, err, string(body))
	}
	filteredBody := stripAvailableJSON(body)
	if !strings.Contains(filteredBody, "docker") {
		t.Errorf("/v1/inspect active/non-available fields missing capability docker:\n%s", string(body))
	}
	if strings.Contains(string(body), secretVal) {
		t.Errorf("/v1/inspect leaked plaintext secret value")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) == 0 || !strings.Contains(gens[0].Env["AIDE_CAPS"], "docker") {
		t.Errorf("child gen1 AIDE_CAPS missing docker: %+v", gens)
	}
}

// ============================================================================
// F22: ui-bridge.key HMAC proof & exit 78
// ============================================================================

func TestTier1_F22_UIBridgeKeyCreatedWith0600Perms(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "KEY_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("KEY_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	keyPath := filepath.Join(env.stateDir(), "ui-bridge.key")
	assertFileMode(t, env.stateDir(), 0o700)
	assertFileMode(t, keyPath, 0o600)
	if len(mustReadBridgeKey(t, env)) < 16 {
		t.Errorf("ui-bridge.key unexpectedly short")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F22_ApplyWithValidUIBridgeStdinRestartsChild(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "BRIDGE_GEN",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("BRIDGE_GEN", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	_, stderr, code := env.runAideStdin(t, env.Root, key,
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--with", "k8s", "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("session apply --ui-bridge-stdin failed (%d): %s", code, stderr)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "BRIDGE_GEN") >= 2
	}) {
		t.Fatalf("gen2 did not start after apply:\n%s", sess.Snapshot())
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 {
		t.Fatalf("expected >= 2 generations, got %d", len(gens))
	}
	if gens[0].PID == gens[1].PID {
		t.Errorf("child PID did not change across restart (%d)", gens[0].PID)
	}
	if !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("gen2 AIDE_CAPS = %q, want k8s", gens[1].Env["AIDE_CAPS"])
	}
}

func TestTier1_F22_NonTTYApplyWithoutUIBridgeStdinExits78WithoutRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "NO_RESTART_LIVE",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("NO_RESTART_LIVE", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	stdout, stderr, code := env.runAideStdin(t, env.Root, "",
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--with", "k8s")
	if code != 78 {
		t.Errorf("non-TTY apply without --ui-bridge-stdin exited %d, want 78 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if !strings.Contains(strings.ToLower(stderr+stdout), "stage") {
		t.Errorf("exit 78 output should hint to use 'aide session stage', got stdout=%q stderr=%q", stdout, stderr)
	}

	_ = sess.WriteBytes([]byte("ALIVE_CHECK\n"))
	if _, ok := sess.WaitForOutput("ECHO:ALIVE_CHECK", 5*time.Second); !ok {
		t.Fatalf("child died after rejected non-TTY apply")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) != 1 {
		t.Errorf("expected exactly 1 generation (no restart), got %d", len(gens))
	}
}

func TestTier1_F22_InvalidOrTamperedHMACRejectedWithoutRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "HMAC_GUARD_LIVE",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("HMAC_GUARD_LIVE", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// 1) Tampered --ui-bridge-stdin key.
	wrongKey := syntheticToken(32)
	_, _, cliCode := env.runAideStdin(t, env.Root, wrongKey,
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--with", "k8s", "--ui-bridge-stdin")
	if cliCode == 0 {
		t.Errorf("expected tampered --ui-bridge-stdin key to be rejected")
	}

	// 2) Direct POST /v1/apply to api.sock without valid HMAC proof.
	badSig := computeBridgeHMAC(wrongKey, meta.PID, sha256Hex([]byte(`{"with_caps":["k8s"]}`)))
	status, _, err := unixHTTPDo(meta.Socket, "POST", "/v1/apply", []byte(`{"with_caps":["k8s"]}`), map[string]string{
		"X-Aide-HMAC": badSig,
	})
	if err == nil && status >= 200 && status < 300 {
		t.Errorf("direct POST /v1/apply with invalid HMAC returned %d, want non-2xx", status)
	}

	_ = sess.WriteBytes([]byte("STILL_GEN1\n"))
	if _, ok := sess.WaitForOutput("ECHO:STILL_GEN1", 5*time.Second); !ok {
		t.Fatalf("child terminated after rejected HMAC")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("expected 1 generation (no restart on invalid HMAC), got %d", len(gens))
	}
}

func TestTier1_F22_SeparateTTYApplyPromptsYNAndRestartsOnlyOnYes(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "TARGET_LIVE",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	target := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := target.WaitForOutput("TARGET_LIVE", 10*time.Second); !ok {
		t.Fatalf("target session did not start")
	}
	waitForCtlMeta(t, env, target.cmd.Process.Pid, 5*time.Second)

	// Separate TTY answering 'n' must abort without restarting.
	promptNo := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80,
		"session", "apply", "--pid", fmt.Sprintf("%d", target.cmd.Process.Pid), "--with", "k8s")
	if _, ok := promptNo.WaitForOutput("[y/N]", 5*time.Second); !ok {
		t.Fatalf("expected [y/N] confirmation prompt on separate TTY:\n%s", promptNo.Snapshot())
	}
	_ = promptNo.WriteBytes([]byte("n\n"))
	_, _ = promptNo.WaitExit(5 * time.Second)

	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Fatalf("expected no restart when answering 'n', got %d gens", len(gens))
	}

	// Separate TTY answering 'y' must restart with k8s.
	promptYes := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80,
		"session", "apply", "--pid", fmt.Sprintf("%d", target.cmd.Process.Pid), "--with", "k8s")
	if _, ok := promptYes.WaitForOutput("[y/N]", 5*time.Second); !ok {
		t.Fatalf("expected [y/N] confirmation prompt on second separate TTY:\n%s", promptYes.Snapshot())
	}
	_ = promptYes.WriteBytes([]byte("y\n"))
	code, err := promptYes.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("separate-TTY apply 'y' exited %d (err=%v):\n%s", code, err, promptYes.Snapshot())
	}

	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(target.Snapshot(), "TARGET_LIVE") >= 2
	}) {
		t.Fatalf("target did not restart after separate-TTY 'y' confirmation")
	}

	_ = target.WriteBytes([]byte("QUIT\n"))
	_, _ = target.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("expected gen2 with k8s after 'y' confirmation, got %+v", gens)
	}
}

// ============================================================================
// F23: aide session {list|inspect|stage|apply|discard}
// ============================================================================

func TestTier1_F23_SessionListJSONAndTextShowsActiveSession(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "LIST_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("LIST_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	jsonOut, jsonErr, jsonCode := env.runAide(t, env.Root, "session", "list", "--format", "json")
	if jsonCode != 0 {
		t.Fatalf("aide session list --format json failed (%d): %s", jsonCode, jsonErr)
	}
	var items []ctlMeta
	if err := json.Unmarshal([]byte(jsonOut), &items); err != nil {
		t.Fatalf("unmarshal session list JSON: %v\nraw=%s", err, jsonOut)
	}
	if len(items) != 1 || items[0].PID != sess.cmd.Process.Pid {
		t.Errorf("session list items = %+v, want 1 item with PID %d", items, sess.cmd.Process.Pid)
	}

	txtOut, txtErr, txtCode := env.runAide(t, env.Root, "session", "list")
	if txtCode != 0 {
		t.Fatalf("aide session list failed (%d): %s", txtCode, txtErr)
	}
	if !strings.Contains(txtOut, fmt.Sprintf("%d", sess.cmd.Process.Pid)) || !strings.Contains(txtOut, "claude") {
		t.Errorf("session list text missing PID/harness:\n%s", txtOut)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F23_SessionInspectWithTargetFlagsAndFormatJSON(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.ExtraEnv["TMUX_PANE"] = "%77"
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "INSPECT_CLI_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude", "--with", "aws")
	if _, ok := sess.WaitForOutput("INSPECT_CLI_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	for _, targetArgs := range [][]string{
		{"--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid)},
		{"--pane", "%77"},
		{"--cwd", repoDir},
	} {
		args := append([]string{"session", "inspect"}, targetArgs...)
		args = append(args, "--format", "json")
		out, errOut, code := env.runAide(t, env.Root, args...)
		if code != 0 {
			t.Fatalf("aide %v failed (%d): %s", args, code, errOut)
		}
		var doc map[string]any
		if uerr := json.Unmarshal([]byte(out), &doc); uerr != nil {
			t.Fatalf("invalid JSON from %v: %v\n%s", args, uerr, out)
		}
		if sv, ok := doc["schema_version"].(float64); !ok || int(sv) != 1 {
			t.Errorf("%v schema_version = %v, want 1", args, doc["schema_version"])
		}
		filteredOut := stripAvailableJSON([]byte(out))
		if !strings.Contains(filteredOut, "aws") {
			t.Errorf("%v active/non-available JSON fields missing capability aws:\n%s", args, out)
		}
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) == 0 || !strings.Contains(gens[0].Env["AIDE_CAPS"], "aws") {
		t.Errorf("child gen1 AIDE_CAPS missing aws: %+v", gens)
	}
}

func TestTier1_F23_SessionStageEmitsOSC7501AndSupportsOpenTUI(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	extraDir := filepath.Join(env.Root, "extra-ro")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatalf("mkdir extraDir: %v", err)
	}
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "STAGE_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("STAGE_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	out, errOut, code := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--with", "k8s", "--allow-read", extraDir, "--format", "json")
	if code != 0 {
		t.Fatalf("session stage failed (%d): %s", code, errOut)
	}
	if !strings.Contains(out, "k8s") {
		t.Errorf("session stage JSON missing k8s:\n%s", out)
	}

	if _, ok := sess.WaitForOutput("\x1b]7501;", 5*time.Second); !ok {
		t.Fatalf("expected OSC 7501 status sequence after stage:\n%q", sess.Snapshot())
	}
	frames := parseOSCFrames([]byte(sess.Snapshot()))
	foundBlocked := false
	for _, f := range frames {
		if f.Code == "7501" && f.Fields["state"] == "blocked" && f.Fields["kind"] == "permission" {
			foundBlocked = true
		}
	}
	if !foundBlocked {
		t.Errorf("missing OSC 7501 blocked/permission frame; frames=%+v", frames)
	}

	// Verify --open-tui transitions modal onto alt-screen without restarting child.
	_, errOut2, code2 := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--with", "aws", "--open-tui")
	if code2 != 0 {
		t.Fatalf("session stage --open-tui failed (%d): %s", code2, errOut2)
	}
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Errorf("expected modal alt-screen enter after --open-tui")
	}
	_ = sess.WriteBytes([]byte{0x1B}) // Esc restores child
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F23_SessionDiscardClearsStagedChangesAndEmitsClearOSC7501(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "DISCARD_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("DISCARD_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	pidStr := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	_, serr, scode := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--with", "k8s")
	if scode != 0 {
		t.Fatalf("stage failed (%d): %s", scode, serr)
	}
	_, derr, dcode := env.runAide(t, env.Root, "session", "discard", "--pid", pidStr)
	if dcode != 0 {
		t.Fatalf("discard failed (%d): %s", dcode, derr)
	}

	if !waitForCondition(5*time.Second, func() bool {
		for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
			if f.Code == "7501" && f.Fields["state"] == "clear" {
				return true
			}
		}
		return false
	}) {
		t.Errorf("expected OSC 7501 state=clear after discard; snap=%q", sess.Snapshot())
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F23_SessionApplyPersistsSessionScopeToSessionJSON(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	extraRW := filepath.Join(env.Root, "extra-rw")
	if err := os.MkdirAll(extraRW, 0o755); err != nil {
		t.Fatalf("mkdir extraRW: %v", err)
	}
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "SCOPE_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SCOPE_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	_, stderr, code := env.runAideStdin(t, env.Root, key,
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--with", "k8s", "--allow-write", extraRW, "--network", "none",
		"--auto-approve=true", "--scope", "session", "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("session apply failed (%d): %s", code, stderr)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "SCOPE_READY") >= 2
	}) {
		t.Fatalf("child did not restart")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	raw := mustReadFile(t, files[0])
	if !strings.Contains(raw, "k8s") || !strings.Contains(raw, extraRW) {
		t.Errorf("session JSON missing session-scoped overrides:\n%s", raw)
	}
	// Session scope must NOT create .aide.yaml in env.Root.
	if _, err := os.Stat(filepath.Join(env.Root, ".aide.yaml")); !os.IsNotExist(err) {
		t.Errorf("--scope session unexpectedly created .aide.yaml")
	}
}

// ============================================================================
// F24: aide restart & --restart flags
// ============================================================================

func TestTier1_F24_AideRestartReloadsUpdatedProjectConfig(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "RESTART_CMD",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("RESTART_CMD", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	env.writeProjectConfig(t, repoDir, "capabilities:\n  - aws\n")
	env.trustProject(t, repoDir)

	key := mustReadBridgeKey(t, env)
	_, stderr, code := env.runAideStdin(t, repoDir, key,
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("aide restart failed (%d): %s", code, stderr)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "RESTART_CMD") >= 2
	}) {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "aws") {
		t.Errorf("expected gen2 AIDE_CAPS to include aws, got %+v", gens)
	}
}

func TestTier1_F24_CapEnableAndDisableWithRestartFlag(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "CAP_RESTART",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CAP_RESTART", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	pidStr := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	_, stderr, code := env.runAideStdin(t, repoDir, key,
		"cap", "enable", "k8s", "--restart", "--pid", pidStr, "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("aide cap enable --restart failed (%d): %s", code, stderr)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "CAP_RESTART") >= 2
	}) {
		t.Fatalf("gen2 did not start after cap enable --restart")
	}

	_, stderr2, code2 := env.runAideStdin(t, repoDir, key,
		"cap", "disable", "k8s", "--restart", "--pid", pidStr, "--ui-bridge-stdin")
	if code2 != 0 {
		t.Fatalf("aide cap disable --restart failed (%d): %s", code2, stderr2)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "CAP_RESTART") >= 3
	}) {
		t.Fatalf("gen3 did not start after cap disable --restart")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 3 {
		t.Fatalf("expected 3 generations, got %d", len(gens))
	}
	if !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("gen2 AIDE_CAPS = %q, want k8s", gens[1].Env["AIDE_CAPS"])
	}
	if strings.Contains(gens[2].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("gen3 AIDE_CAPS = %q, k8s should be disabled", gens[2].Env["AIDE_CAPS"])
	}
}

func TestTier1_F24_SandboxAllowAndDenyWithRestartFlag(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	extraDir := filepath.Join(env.Root, "shared-data")
	denyDir := filepath.Join(repoDir, "private-sub")
	for _, d := range []string{extraDir, denyDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %q: %v", d, err)
		}
	}
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "SBX_RESTART",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SBX_RESTART", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	pidStr := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	_, stderr, code := env.runAideStdin(t, repoDir, key,
		"sandbox", "allow", extraDir, "--write", "--restart", "--pid", pidStr, "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("aide sandbox allow --restart failed (%d): %s", code, stderr)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "SBX_RESTART") >= 2
	}) {
		t.Fatalf("gen2 did not start after sandbox allow --restart")
	}

	_, stderr2, code2 := env.runAideStdin(t, repoDir, key,
		"sandbox", "deny", denyDir, "--restart", "--pid", pidStr, "--ui-bridge-stdin")
	if code2 != 0 {
		t.Fatalf("aide sandbox deny --restart failed (%d): %s", code2, stderr2)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "SBX_RESTART") >= 3
	}) {
		t.Fatalf("gen3 did not start after sandbox deny --restart")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	projCfg := mustReadFile(t, filepath.Join(repoDir, ".aide.yaml"))
	if !strings.Contains(projCfg, extraDir) || !strings.Contains(projCfg, denyDir) {
		t.Errorf(".aide.yaml missing allow/deny updates:\n%s", projCfg)
	}
}

func TestTier1_F24_SandboxNetworkWithRestartFlag(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "NET_RESTART",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("NET_RESTART", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	_, stderr, code := env.runAideStdin(t, repoDir, key,
		"sandbox", "network", "none", "--restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("aide sandbox network --restart failed (%d): %s", code, stderr)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "NET_RESTART") >= 2
	}) {
		t.Fatalf("gen2 did not start after sandbox network --restart")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	projCfg := mustReadFile(t, filepath.Join(repoDir, ".aide.yaml"))
	if !strings.Contains(projCfg, "none") {
		t.Errorf(".aide.yaml missing network mode none:\n%s", projCfg)
	}
}

func TestTier1_F24_GatewayUseWithRestartFlag(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.runGit(t, repoDir, "remote", "add", "origin", "https://github.com/acme/repo.git")
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "GW_RESTART",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  gw-a:
    url: http://127.0.0.1:18081
    agents: [claude]
  gw-b:
    url: http://127.0.0.1:18082
    agents: [claude]
gateway_choice:
  claude: gw-a
`)

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("GW_RESTART", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	_, stderr, code := env.runAideStdin(t, repoDir, key,
		"gateway", "use", "gw-b", "--agent", "claude", "--repo", "--restart",
		"--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("aide gateway use --restart failed (%d): %s", code, stderr)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "GW_RESTART") >= 2
	}) {
		t.Fatalf("gen2 did not start after gateway use --restart")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 {
		t.Fatalf("expected >= 2 generations, got %d", len(gens))
	}
	if gens[1].Env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:18082" {
		t.Errorf("gen2 ANTHROPIC_BASE_URL = %q, want http://127.0.0.1:18082", gens[1].Env["ANTHROPIC_BASE_URL"])
	}
}

// ============================================================================
// F25: Native Rex integration (aide mux rex install|remove)
// ============================================================================

func TestTier1_F25_RexInstallWritesValidLuaAndBridgeKey(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	stdout, stderr, code := env.runAide(t, env.Root, "mux", "rex", "install")
	if code != 0 {
		t.Fatalf("aide mux rex install failed (%d): stdout=%q stderr=%q", code, stdout, stderr)
	}

	keyPath := filepath.Join(env.stateDir(), "ui-bridge.key")
	assertFileMode(t, keyPath, 0o600)

	luaPath := filepath.Join(env.ConfigHome, "rex", "aide.lua")
	if _, err := os.Stat(luaPath); err != nil {
		t.Fatalf("expected aide.lua at %q: %v", luaPath, err)
	}
}

func TestTier1_F25_RexLuaContainsResumeTrustRuleAnd12PreservedFlags(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	_, stderr, code := env.runAide(t, env.Root, "mux", "rex", "install")
	if code != 0 {
		t.Fatalf("aide mux rex install failed (%d): %s", code, stderr)
	}

	lua := mustReadFile(t, filepath.Join(env.ConfigHome, "rex", "aide.lua"))
	if !strings.Contains(lua, `resume.trust.aide`) || !strings.Contains(lua, `rex.match.uuid`) {
		t.Errorf("aide.lua missing resume.trust.aide rule:\n%s", lua)
	}

	requiredFlags := []string{
		"--with", "--without", "--variant", "--profile",
		"--agent", "--gateway", "--auto-approve", "--no-auto-approve",
		"--clean-env", "--unrestricted-network",
		"-N", "--ignore-project-config",
	}
	for _, flag := range requiredFlags {
		if !strings.Contains(lua, flag) {
			t.Errorf("aide.lua missing preserved flag %q", flag)
		}
	}
	for _, retired := range []string{"--context", "--auth", "--yolo", "--no-yolo"} {
		if strings.Contains(lua, fmt.Sprintf("[%q]", retired)) {
			t.Errorf("aide.lua unexpectedly contains retired flag %q", retired)
		}
	}
}

func TestTier1_F25_RexLuaDefinesFourCustomActionsWithBridgeStdin(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	_, stderr, code := env.runAide(t, env.Root, "mux", "rex", "install")
	if code != 0 {
		t.Fatalf("aide mux rex install failed (%d): %s", code, stderr)
	}

	lua := mustReadFile(t, filepath.Join(env.ConfigHome, "rex", "aide.lua"))
	for _, tok := range []string{
		"aide_permissions",
		"aide_allow_path",
		"aide_runtime",
		"aide_restart",
		"rex.ui.pick",
		"rex.ui.input",
		"ui-bridge.key",
		"--ui-bridge-stdin",
	} {
		if !strings.Contains(lua, tok) {
			t.Errorf("aide.lua missing expected token %q", tok)
		}
	}
}

func TestTier1_F25_RexConfigCheckValidatesGeneratedLua(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	_, stderr, code := env.runAide(t, env.Root, "mux", "rex", "install")
	if code != 0 {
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
	if !strings.Contains(raw, "resume.trust.aide") {
		t.Errorf("rex config check output missing resume.trust.aide:\n%s", raw)
	}
	if parsed == nil {
		t.Errorf("rex config check did not emit valid JSON:\n%s", raw)
	}
}

func TestTier1_F25_RexRemoveCleansUpAideLuaPreservingUnrelatedInit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	rexCfgDir := filepath.Join(env.ConfigHome, "rex")
	if err := os.MkdirAll(rexCfgDir, 0o700); err != nil {
		t.Fatalf("mkdir rexCfgDir: %v", err)
	}
	initLua := filepath.Join(rexCfgDir, "init.lua")
	customMarker := "-- user-custom-rex-config-keep"
	if err := os.WriteFile(initLua, []byte(customMarker+"\n"), 0o600); err != nil {
		t.Fatalf("write init.lua: %v", err)
	}

	if _, stderr, code := env.runAide(t, env.Root, "mux", "rex", "install"); code != 0 {
		t.Fatalf("aide mux rex install failed (%d): %s", code, stderr)
	}
	if _, stderr, code := env.runAide(t, env.Root, "mux", "rex", "remove"); code != 0 {
		t.Fatalf("aide mux rex remove failed (%d): %s", code, stderr)
	}

	luaPath := filepath.Join(rexCfgDir, "aide.lua")
	if _, err := os.Stat(luaPath); !os.IsNotExist(err) {
		t.Errorf("aide.lua still exists after aide mux rex remove")
	}
	if !strings.Contains(mustReadFile(t, initLua), customMarker) {
		t.Errorf("aide mux rex remove clobbered unrelated init.lua content")
	}
}

// ============================================================================
// F26: 6-Mux pane targeting & native integrations
// ============================================================================

func TestTier1_F26_RexPaneTargetingAndMuxAlias(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)
	env.ExtraEnv["REX_BLOCK"] = "block:e2e-rex-target"
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "MUX_REX_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("MUX_REX_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	for _, args := range [][]string{
		{"session", "inspect", "--rex-block", "block:e2e-rex-target", "--format", "json"},
		{"session", "inspect", "--pane", "block:e2e-rex-target", "--format", "json"},
	} {
		out, errOut, code := env.runAide(t, env.Root, args...)
		if code != 0 || !strings.Contains(out, fmt.Sprintf("%d", sess.cmd.Process.Pid)) {
			t.Errorf("aide %v failed (%d, err=%s): %s", args, code, errOut, out)
		}
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if _, errOut, code := env.runAide(t, env.Root, "mux", "rex", "install"); code != 0 {
		t.Fatalf("aide mux rex install failed (%d): %s", code, errOut)
	}
	rexLua := filepath.Join(env.ConfigHome, "rex", "aide.lua")
	if _, err := os.Stat(rexLua); err != nil {
		t.Errorf("aide mux rex install did not create aide.lua: %v", err)
	}
	if _, errOut, code := env.runAide(t, env.Root, "mux", "rex", "remove"); code != 0 {
		t.Fatalf("aide mux rex remove failed (%d): %s", code, errOut)
	}
	if _, err := os.Stat(rexLua); !os.IsNotExist(err) {
		t.Errorf("aide mux rex remove did not remove aide.lua")
	}
}

func TestTier1_F26_HerdrPaneTargetingAndIntegration(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	setupIsolatedHerdrEnv(t, env, "hp-e2e-42")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "MUX_HERDR_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("MUX_HERDR_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if meta.Panes.HerdrPane != "hp-e2e-42" {
		t.Errorf("meta.Panes.HerdrPane = %q, want hp-e2e-42", meta.Panes.HerdrPane)
	}

	out, errOut, code := env.runAide(t, env.Root, "session", "inspect", "--pane", "hp-e2e-42", "--format", "json")
	if code != 0 || !strings.Contains(out, fmt.Sprintf("%d", sess.cmd.Process.Pid)) {
		t.Errorf("session inspect --pane hp-e2e-42 failed (%d, err=%s): %s", code, errOut, out)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if _, errOut, code := env.runAide(t, env.Root, "mux", "herdr", "install"); code != 0 {
		t.Fatalf("aide mux herdr install failed (%d): %s", code, errOut)
	}
	if markers := findMuxAideMarkers(t, env, "herdr"); len(markers) == 0 {
		t.Errorf("aide mux herdr install wrote no integration file/marker under isolated herdr config")
	}
	if _, errOut, code := env.runAide(t, env.Root, "mux", "herdr", "remove"); code != 0 {
		t.Fatalf("aide mux herdr remove failed (%d): %s", code, errOut)
	}
	if markers := findMuxAideMarkers(t, env, "herdr"); len(markers) != 0 {
		t.Errorf("aide mux herdr remove left integration markers behind: %v", markers)
	}
}

func TestTier1_F26_TmuxLiveIsolatedSessionTargetingAndIntegration(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "MUX_TMUX_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	launchCmd := fmt.Sprintf("%s --agent claude", shellQuote(aideBin))
	tmuxSock, paneID := startIsolatedTmux(t, env, env.Root, launchCmd)

	var pid int
	if !waitForCondition(10*time.Second, func() bool {
		pids := listCtlPIDs(t, env)
		if len(pids) == 1 {
			pid = pids[0]
			return true
		}
		return false
	}) {
		out, _ := exec.Command("tmux", "-S", tmuxSock, "capture-pane", "-p", "-t", paneID).CombinedOutput()
		t.Fatalf("aide inside isolated tmux did not register ctl/<pid>; pane:\n%s", string(out))
	}

	meta, _ := waitForCtlMeta(t, env, pid, 5*time.Second)
	if meta.Panes.TmuxPane != paneID {
		t.Errorf("meta.Panes.TmuxPane = %q, want %q", meta.Panes.TmuxPane, paneID)
	}

	out, errOut, code := env.runAide(t, env.Root, "session", "inspect", "--pane", paneID, "--format", "json")
	if code != 0 || !strings.Contains(out, fmt.Sprintf("%d", pid)) {
		t.Errorf("session inspect --pane %s failed (%d, err=%s): %s", paneID, code, errOut, out)
	}

	// Cleanly quit claude inside tmux pane.
	_ = exec.Command("tmux", "-S", tmuxSock, "send-keys", "-t", paneID, "QUIT", "Enter").Run()

	if _, errOut, code := env.runAide(t, env.Root, "mux", "tmux", "install"); code != 0 {
		t.Fatalf("aide mux tmux install failed (%d): %s", code, errOut)
	}
	if markers := findMuxAideMarkers(t, env, "tmux"); len(markers) == 0 {
		t.Errorf("aide mux tmux install wrote no integration file/marker under isolated tmux config")
	}
	if _, errOut, code := env.runAide(t, env.Root, "mux", "tmux", "remove"); code != 0 {
		t.Fatalf("aide mux tmux remove failed (%d): %s", code, errOut)
	}
	if markers := findMuxAideMarkers(t, env, "tmux"); len(markers) != 0 {
		t.Errorf("aide mux tmux remove left integration markers behind: %v", markers)
	}
}

func TestTier1_F26_WeztermPaneTargetingAndIntegration(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["WEZTERM_PANE"] = "42"
	env.ExtraEnv["WEZTERM_CONFIG_DIR"] = filepath.Join(env.ConfigHome, "wezterm")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "MUX_WEZTERM_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("MUX_WEZTERM_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if meta.Panes.WeztermPane != "42" {
		t.Errorf("meta.Panes.WeztermPane = %q, want 42", meta.Panes.WeztermPane)
	}

	out, errOut, code := env.runAide(t, env.Root, "session", "inspect", "--pane", "42", "--format", "json")
	if code != 0 || !strings.Contains(out, fmt.Sprintf("%d", sess.cmd.Process.Pid)) {
		t.Errorf("session inspect --pane 42 failed (%d, err=%s): %s", code, errOut, out)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if _, errOut, code := env.runAide(t, env.Root, "mux", "wezterm", "install"); code != 0 {
		t.Fatalf("aide mux wezterm install failed (%d): %s", code, errOut)
	}
	if markers := findMuxAideMarkers(t, env, "wezterm"); len(markers) == 0 {
		t.Errorf("aide mux wezterm install wrote no integration file/marker under isolated wezterm config")
	}
	if _, errOut, code := env.runAide(t, env.Root, "mux", "wezterm", "remove"); code != 0 {
		t.Fatalf("aide mux wezterm remove failed (%d): %s", code, errOut)
	}
	if markers := findMuxAideMarkers(t, env, "wezterm"); len(markers) != 0 {
		t.Errorf("aide mux wezterm remove left integration markers behind: %v", markers)
	}
}

func TestTier1_F26_ZellijPaneTargetingAndIntegration(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["ZELLIJ_PANE_ID"] = "terminal_9"
	env.ExtraEnv["ZELLIJ_CONFIG_DIR"] = filepath.Join(env.ConfigHome, "zellij")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "MUX_ZELLIJ_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("MUX_ZELLIJ_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if meta.Panes.ZellijPane != "terminal_9" {
		t.Errorf("meta.Panes.ZellijPane = %q, want terminal_9", meta.Panes.ZellijPane)
	}

	out, errOut, code := env.runAide(t, env.Root, "session", "inspect", "--pane", "terminal_9", "--format", "json")
	if code != 0 || !strings.Contains(out, fmt.Sprintf("%d", sess.cmd.Process.Pid)) {
		t.Errorf("session inspect --pane terminal_9 failed (%d, err=%s): %s", code, errOut, out)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if _, errOut, code := env.runAide(t, env.Root, "mux", "zellij", "install"); code != 0 {
		t.Fatalf("aide mux zellij install failed (%d): %s", code, errOut)
	}
	if markers := findMuxAideMarkers(t, env, "zellij"); len(markers) == 0 {
		t.Errorf("aide mux zellij install wrote no integration file/marker under isolated zellij config")
	}
	if _, errOut, code := env.runAide(t, env.Root, "mux", "zellij", "remove"); code != 0 {
		t.Fatalf("aide mux zellij remove failed (%d): %s", code, errOut)
	}
	if markers := findMuxAideMarkers(t, env, "zellij"); len(markers) != 0 {
		t.Errorf("aide mux zellij remove left integration markers behind: %v", markers)
	}
}

func TestTier1_F26_KittyWindowTargetingAndIntegration(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["KITTY_WINDOW_ID"] = "17"
	env.ExtraEnv["KITTY_CONFIG_DIRECTORY"] = filepath.Join(env.ConfigHome, "kitty")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "MUX_KITTY_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("MUX_KITTY_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if meta.Panes.KittyWindow != "17" {
		t.Errorf("meta.Panes.KittyWindow = %q, want 17", meta.Panes.KittyWindow)
	}

	out, errOut, code := env.runAide(t, env.Root, "session", "inspect", "--pane", "17", "--format", "json")
	if code != 0 || !strings.Contains(out, fmt.Sprintf("%d", sess.cmd.Process.Pid)) {
		t.Errorf("session inspect --pane 17 failed (%d, err=%s): %s", code, errOut, out)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if _, errOut, code := env.runAide(t, env.Root, "mux", "kitty", "install"); code != 0 {
		t.Fatalf("aide mux kitty install failed (%d): %s", code, errOut)
	}
	if markers := findMuxAideMarkers(t, env, "kitty"); len(markers) == 0 {
		t.Errorf("aide mux kitty install wrote no integration file/marker under isolated kitty config")
	}
	if _, errOut, code := env.runAide(t, env.Root, "mux", "kitty", "remove"); code != 0 {
		t.Fatalf("aide mux kitty remove failed (%d): %s", code, errOut)
	}
	if markers := findMuxAideMarkers(t, env, "kitty"); len(markers) != 0 {
		t.Errorf("aide mux kitty remove left integration markers behind: %v", markers)
	}
}

func TestTier1_F25_DoctorDetectsStaleRexFlagsAndClearsAfterInstall(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	luaPath := filepath.Join(env.ConfigHome, "rex", "aide.lua")
	if err := os.MkdirAll(filepath.Dir(luaPath), 0o755); err != nil {
		t.Fatal(err)
	}
	staleLua := "rex.set(\"resume.trust.aide\", {\n  flags = {\n    [\"--context\"] = { \"keep\", values = 1 },\n    [\"--yolo\"] = \"keep\",\n  },\n})\n"
	if err := os.WriteFile(luaPath, []byte(staleLua), 0o600); err != nil {
		t.Fatal(err)
	}

	type doctorReport struct {
		Findings []struct {
			ID       string `json:"id"`
			Severity string `json:"severity"`
			Fix      struct {
				Argv []string `json:"argv"`
			} `json:"fix"`
		} `json:"findings"`
	}

	stdout, stderr, code := env.runAide(t, env.Root, "doctor", "--format", "json")
	if code != 0 {
		t.Fatalf("aide doctor --format json failed (%d): stdout=%q stderr=%q", code, stdout, stderr)
	}
	var rep doctorReport
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatalf("decode doctor json: %v\n%s", err, stdout)
	}
	foundStale := false
	for _, f := range rep.Findings {
		if f.ID == "mux.rex.stale_flags" {
			foundStale = true
			if f.Severity != "warning" {
				t.Errorf("mux.rex.stale_flags severity = %q, want warning", f.Severity)
			}
			if !slices.Equal(f.Fix.Argv, []string{"aide", "mux", "rex", "install"}) {
				t.Errorf("mux.rex.stale_flags fix.argv = %v, want [aide mux rex install]", f.Fix.Argv)
			}
		}
	}
	if !foundStale {
		t.Fatalf("expected mux.rex.stale_flags finding in doctor output, got: %+v", rep.Findings)
	}

	if out, errOut, ic := env.runAide(t, env.Root, "mux", "rex", "install"); ic != 0 {
		t.Fatalf("aide mux rex install failed (%d): stdout=%q stderr=%q", ic, out, errOut)
	}

	stdout2, stderr2, code2 := env.runAide(t, env.Root, "doctor", "--format", "json")
	if code2 != 0 {
		t.Fatalf("aide doctor --format json after install failed (%d): stdout=%q stderr=%q", code2, stdout2, stderr2)
	}
	var rep2 doctorReport
	if err := json.Unmarshal([]byte(stdout2), &rep2); err != nil {
		t.Fatalf("decode doctor json after install: %v\n%s", err, stdout2)
	}
	for _, f := range rep2.Findings {
		if f.ID == "mux.rex.stale_flags" {
			t.Fatalf("mux.rex.stale_flags still reported after aide mux rex install: %+v", f)
		}
	}
}
