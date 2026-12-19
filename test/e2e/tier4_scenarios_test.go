package e2e_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ============================================================================
// Tier 4: Real-World Application Scenarios (20 End-to-End Workflows)
// ============================================================================

// Scenario 1: Interactive launch -> EPERM detected -> Ctrl+] modal -> Tab quick-stage -> Enter confirm -> Restarting -> resumed harness sees new capability.
func TestTier4_Scenario01_EPERMModalQuickStageRestartAndResume(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	sshKey := filepath.Join(env.Home, ".ssh", "id_ed25519")

	script := fmt.Sprintf(`#!/bin/sh
{
  printf 'PID=%%s\n' "$$"
  i=0
  for a in "$@"; do printf 'ARG_%%d=%%s\n' "$i" "$a"; i=$((i+1)); done
  env | sort | sed 's/^/ENV:/'
} >> %s
case ",${AIDE_CAPS:-}," in
  *,ssh,*)
    printf 'GEN2_SSH_GRANTED\n'
    ;;
  *)
    printf 'EPERM: operation not permitted: %%s\n' %s >&2
    ;;
esac
while IFS= read -r line; do
  printf 'ECHO:%%s\n' "$line"
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(logFile), shellQuote(sshKey))
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write claude script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 30, 110, "--agent", "claude")
	if _, ok := sess.WaitForOutput("id_ed25519", 10*time.Second); !ok {
		t.Fatalf("gen1 did not emit EPERM:\n%s", sess.Snapshot())
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open on Ctrl+]")
	}
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idx := strings.LastIndex(snap, "\x1b[?1049h")
		if idx < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idx:]))
		return strings.Contains(plain, "ssh") && strings.Contains(plain, "tab")
	}) {
		t.Fatalf("modal missing smart EPERM ssh banner:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("\t"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idx := strings.LastIndex(snap, "\x1b[?1049h")
		if idx < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idx:]))
		return strings.Contains(plain, "1 staged") || strings.Contains(plain, "staged: 1")
	}) {
		t.Fatalf("Tab quick-stage did not stage ssh:\n%s", stripANSI(sess.Snapshot()))
	}

	enterOff := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= enterOff {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[enterOff:]))
		return strings.Contains(plain, "ssh") &&
			(strings.Contains(plain, "--resume") || strings.Contains(plain, "confirm") || strings.Contains(plain, "y/n"))
	}) {
		t.Fatalf("confirmation gate did not display diff + resume command:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForOutput("GEN2_SSH_GRANTED", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start with ssh granted:\n%s", sess.Snapshot())
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) != 2 {
		t.Fatalf("expected 2 generations, got %d", len(gens))
	}
	if gens[0].PID == gens[1].PID {
		t.Errorf("child PID unchanged across restart (%d)", gens[0].PID)
	}
	sid := argValueAfter(gens[0].Args, "--session-id")
	if sid == "" || argValueAfter(gens[1].Args, "--resume") != sid {
		t.Errorf("resume ID mismatch: gen1=%q gen2=%v", sid, gens[1].Args)
	}
	if strings.Contains(gens[0].Env["AIDE_CAPS"], "ssh") || !strings.Contains(gens[1].Env["AIDE_CAPS"], "ssh") {
		t.Errorf("unexpected AIDE_CAPS progression: gen1=%q gen2=%q", gens[0].Env["AIDE_CAPS"], gens[1].Env["AIDE_CAPS"])
	}
}

// Scenario 2: Outer OSC 7577 server-restart workflow: SIGHUP omits clear=1; emitted aide --resume <uuid> resurrects overrides.
func TestTier4_Scenario02_OuterOSC7577SIGHUPResurrectViaAideResume(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S2_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80,
		"--profile", "work", "--with", "k8s", "--", "--model", "opus")
	if _, ok := sess.WaitForOutput("S2_READY", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}

	var startFrame *oscFrame
	if !waitForCondition(5*time.Second, func() bool {
		for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
			if f.Code == "7577" && f.Fields["clear"] != "1" && f.Fields["argv"] != "" {
				cf := f
				startFrame = &cf
				return true
			}
		}
		return false
	}) {
		t.Fatalf("missing start outer OSC 7577 frame:\n%q", sess.Snapshot())
	}
	if !verifyOSC7577FrameMAC(*startFrame, outerTok) {
		t.Fatalf("start OSC 7577 MAC verification failed")
	}
	cwdDec, derr := decodeBase64Field(startFrame.Fields["cwd"])
	if derr != nil || cwdDec != repoDir {
		t.Fatalf("decoded cwd = %q (err=%v), want %q", cwdDec, derr, repoDir)
	}

	var resumeArgv []string
	for _, enc := range strings.Split(startFrame.Fields["argv"], ",") {
		dec, err := decodeBase64Field(enc)
		if err != nil {
			t.Fatalf("decode argv part %q: %v", enc, err)
		}
		resumeArgv = append(resumeArgv, dec)
	}
	if len(resumeArgv) < 3 || resumeArgv[1] != "--resume" {
		t.Fatalf("unexpected OSC 7577 argv: %v", resumeArgv)
	}

	_ = sess.cmd.Process.Signal(syscall.SIGHUP)
	if code, err := sess.WaitExit(10 * time.Second); code != 129 {
		t.Fatalf("SIGHUP exit = %d (err=%v), want 129", code, err)
	}
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["clear"] == "1" {
			t.Fatalf("SIGHUP unexpectedly emitted clear=1: %+v", f)
		}
	}

	gens1 := parseStubLogGenerations(t, logFile)
	gen1SID := argValueAfter(gens1[0].Args, "--session-id")
	_ = os.Remove(logFile)

	// Resurrect using exact argv emitted in outer OSC 7577 (minus argv[0]).
	res := startPTY(t, aideBin, env.envSlice(), cwdDec, 24, 80, resumeArgv[1:]...)
	if _, ok := res.WaitForOutput("S2_READY", 10*time.Second); !ok {
		t.Fatalf("resurrected session did not start")
	}
	_ = res.WriteBytes([]byte("QUIT\n"))
	if code, err := res.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("resurrected exit = %d (err=%v)", code, err)
	}

	rlog := parseStubLog(t, logFile)
	if rlog.Env["AIDE_PROFILE"] != "work" || !strings.Contains(rlog.Env["AIDE_CAPS"], "k8s") {
		t.Errorf("resurrected env lost profile/caps: profile=%q caps=%q", rlog.Env["AIDE_PROFILE"], rlog.Env["AIDE_CAPS"])
	}
	if argValueAfter(rlog.Args, "--resume") != gen1SID || argValueAfter(rlog.Args, "--model") != "opus" {
		t.Errorf("resurrected args missing --resume %q or --model opus: %v", gen1SID, rlog.Args)
	}
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	assertFileMode(t, files[0], 0o600)
}

// Scenario 3: Normal user exit emits OSC 7577 clear=1 while preserving sessions/<uuid>.json for next-day aide --resume.
func TestTier4_Scenario03_NormalExitEmitsClear1ButPreservesSessionForNextDayResume(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S3_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--profile", "work", "--with", "aws")
	if _, ok := sess.WaitForOutput("S3_GEN", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("normal exit = %d (err=%v)", code, err)
	}

	hasClear := false
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["clear"] == "1" && verifyOSC7577FrameMAC(f, outerTok) {
			hasClear = true
		}
	}
	if !hasClear {
		t.Errorf("expected signed clear=1 on normal exit")
	}

	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 retained session file, got %v", files)
	}
	assertFileMode(t, filepath.Dir(files[0]), 0o700)
	assertFileMode(t, files[0], 0o600)
	st := readSessionState(t, files[0])

	gen1 := parseStubLog(t, logFile)
	gen1SID := argValueAfter(gen1.Args, "--session-id")
	_ = os.Remove(logFile)

	res := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--resume", st.AideSessionID)
	if _, ok := res.WaitForOutput("S3_GEN", 10*time.Second); !ok {
		t.Fatalf("next-day resume failed to start")
	}
	_ = res.WriteBytes([]byte("QUIT\n"))
	if code, err := res.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("resumed exit = %d (err=%v)", code, err)
	}

	rlog := parseStubLog(t, logFile)
	if rlog.Env["AIDE_PROFILE"] != "work" || !strings.Contains(rlog.Env["AIDE_CAPS"], "aws") {
		t.Errorf("resumed env lost profile/caps: %+v", rlog.Env)
	}
	if argValueAfter(rlog.Args, "--resume") != gen1SID {
		t.Errorf("resumed args missing --resume %q: %v", gen1SID, rlog.Args)
	}
}

// Scenario 4: Claude /clear & /fork session tracking via aide hook session-track -> hot restart resumes latest ID.
func TestTier4_Scenario04_ClaudeClearAndForkHookSessionTrackResumesNewID(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	script := fmt.Sprintf(`#!/bin/sh
{
  printf 'PID=%%s\n' "$$"
  i=0
  for a in "$@"; do printf 'ARG_%%d=%%s\n' "$i" "$a"; i=$((i+1)); done
} >> %s
printf 'S4_GEN_START\n'
while IFS= read -r line; do
  if [ "$line" = "SIM_CLEAR" ]; then
    printf '{"session_id":"sid-after-clear-1"}' | %s hook session-track
    printf 'CLEAR_DONE\n'
  elif [ "$line" = "SIM_FORK" ]; then
    printf '{"session_id":"sid-after-fork-2"}' | %s hook session-track
    printf 'FORK_DONE\n'
  fi
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(logFile), shellQuote(aideBin), shellQuote(aideBin))
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write claude script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("S4_GEN_START", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte("SIM_CLEAR\n"))
	if _, ok := sess.WaitForOutput("CLEAR_DONE", 5*time.Second); !ok {
		t.Fatalf("SIM_CLEAR did not finish")
	}
	if !waitForCondition(5*time.Second, func() bool {
		files := listSessionFiles(t, env)
		return len(files) == 1 && readSessionState(t, files[0]).HarnessSessionID == "sid-after-clear-1"
	}) {
		t.Fatalf("session state did not update to sid-after-clear-1")
	}

	_ = sess.WriteBytes([]byte("SIM_FORK\n"))
	if _, ok := sess.WaitForOutput("FORK_DONE", 5*time.Second); !ok {
		t.Fatalf("SIM_FORK did not finish")
	}
	if !waitForCondition(5*time.Second, func() bool {
		files := listSessionFiles(t, env)
		return len(files) == 1 && readSessionState(t, files[0]).HarnessSessionID == "sid-after-fork-2"
	}) {
		t.Fatalf("session state did not update to sid-after-fork-2")
	}
	if !waitForCondition(5*time.Second, func() bool {
		return readCtlMeta(t, ctlMetaPath(env, sess.cmd.Process.Pid)).HarnessSessionID == "sid-after-fork-2"
	}) {
		t.Fatalf("ctl meta.json did not update to sid-after-fork-2")
	}

	restartOff := sess.SnapshotLen()
	key := mustReadBridgeKey(t, env)
	if _, serr, code := env.runAideStdin(t, env.Root, key, "restart", "--pid", strconv.Itoa(sess.cmd.Process.Pid), "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("restart failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForRestartMarker(restartOff, "S4_GEN_START", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) != 2 || argValueAfter(gens[1].Args, "--resume") != "sid-after-fork-2" {
		t.Errorf("gen2 did not resume sid-after-fork-2: %+v", gens)
	}
}

// Scenario 5: Child OSC 7577 with innerToken: outer OSC7577_TOKEN scrubbed, valid child report tracked & stripped.
func TestTier4_Scenario05_ChildOSC7577InnerTokenTrackingAndScrubbing(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	logFile := filepath.Join(env.Root, "pi.log")
	env.installStub(t, stubSpec{
		Name:            "pi",
		LogFile:         logFile,
		UseEnvToken7577: "pi-inner-sid-900",
		EmitStdout:      "PI_OSC_EMITTED",
		KeepAlive:       true,
		EchoStdin:       true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  pi:\n    binary: pi\n")
	env.writeProfile(t, "default", "agent: pi\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "pi")
	if _, ok := sess.WaitForOutput("PI_OSC_EMITTED", 10*time.Second); !ok {
		t.Fatalf("pi did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	if !waitForCondition(5*time.Second, func() bool {
		files := listSessionFiles(t, env)
		return len(files) == 1 && readSessionState(t, files[0]).HarnessSessionID == "pi-inner-sid-900"
	}) {
		t.Fatalf("session state did not capture pi-inner-sid-900")
	}

	restartOff := sess.SnapshotLen()
	key := mustReadBridgeKey(t, env)
	if _, serr, code := env.runAideStdin(t, env.Root, key, "restart", "--pid", strconv.Itoa(sess.cmd.Process.Pid), "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("restart failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForRestartMarker(restartOff, "PI_OSC_EMITTED", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) != 2 {
		t.Fatalf("expected 2 gens, got %d", len(gens))
	}
	if gens[0].Env["OSC7577_TOKEN"] == "" || gens[0].Env["OSC7577_TOKEN"] == outerTok {
		t.Errorf("gen1 OSC7577_TOKEN = %q, expected innerToken != outerTok", gens[0].Env["OSC7577_TOKEN"])
	}
	if gens[1].Env["OSC7577_TOKEN"] == gens[0].Env["OSC7577_TOKEN"] {
		t.Errorf("innerToken did not rotate on restart")
	}
	if argValueAfter(gens[1].Args, "--session") != "pi-inner-sid-900" {
		t.Errorf("gen2 args missing --session pi-inner-sid-900: %v", gens[1].Args)
	}
	if strings.Contains(sess.Snapshot(), "pi-inner-sid-900") {
		t.Errorf("child OSC 7577 leaked to outer PTY")
	}
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && !verifyOSC7577FrameMAC(f, outerTok) {
			t.Errorf("outer OSC 7577 frame failed outerToken MAC check: %+v", f)
		}
	}
}

// Scenario 6: Mux stage --open-tui emits OSC 7501 blocked -> modal Enter+y confirms -> OSC 7501 clear + restart.
func TestTier4_Scenario06_MuxStageOpenTUIOSC7501BlockedToClearAndRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["REX_BLOCK"] = "block:s6-rex"
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S6_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("S6_GEN", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--rex-block", "block:s6-rex", "--with", "k8s", "--open-tui"); code != 0 {
		t.Fatalf("stage --open-tui failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutput("state=blocked", 5*time.Second); !ok {
		t.Fatalf("missing OSC 7501 state=blocked")
	}
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}

	var blockedOK bool
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7501" && f.Fields["state"] == "blocked" && f.Fields["kind"] == "permission" && f.Fields["id"] == "aide-stage" && f.Fields["app"] == "aide" {
			if msg, derr := decodeBase64Field(f.Fields["msg"]); derr == nil && strings.TrimSpace(msg) != "" {
				blockedOK = true
			}
		}
	}
	if !blockedOK {
		t.Errorf("OSC 7501 blocked frame missing required fields/base64 msg")
	}

	enterOff := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= enterOff {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[enterOff:]))
		return strings.Contains(plain, "k8s") && strings.Contains(plain, "--resume")
	}) {
		t.Fatalf("confirmation gate did not display k8s + --resume")
	}
	restartOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForOutputAfter("state=clear", restartOff, 5*time.Second); !ok {
		t.Errorf("missing OSC 7501 state=clear after confirm")
	} else {
		var clearOK bool
		for _, f := range parseOSCFrames([]byte(sess.Snapshot()[restartOff:])) {
			if f.Code == "7501" && f.Fields["state"] == "clear" && f.Fields["id"] == "aide-stage" {
				clearOK = true
				break
			}
		}
		if !clearOK {
			t.Errorf("OSC 7501 clear frame missing required fields (state=clear, id=aide-stage)")
		}
	}
	if _, ok := sess.WaitForRestartMarker(restartOff, "S6_GEN", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) != 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("gen2 missing k8s: %+v", gens)
	}
	if argValueAfter(gens[1].Args, "--resume") != argValueAfter(gens[0].Args, "--session-id") {
		t.Errorf("gen2 did not preserve session resume ID")
	}
}

// Scenario 7: Unsandboxed multiplexer bridge apply (--ui-bridge-stdin) hot-restarts without opening aide TUI.
func TestTier4_Scenario07_UnsandboxedMuxBridgeApplyWithoutTUI(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["REX_BLOCK"] = "block:s7-rex"
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S7_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("S7_GEN", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	restartOff := sess.SnapshotLen()
	key := mustReadBridgeKey(t, env)
	out, serr, code := env.runAideStdin(t, env.Root, key,
		"session", "apply", "--rex-block", "block:s7-rex",
		"--with", "k8s", "--network", "none", "--scope", "session",
		"--ui-bridge-stdin", "--format", "json")
	if code != 0 {
		t.Fatalf("session apply failed (%d): out=%s err=%s", code, out, serr)
	}
	var applyResp struct {
		SchemaVersion int              `json:"schema_version"`
		PID           int              `json:"pid"`
		Generation    int              `json:"generation"`
		ChildPID      int              `json:"child_pid"`
		ChangeSetHash string           `json:"change_set_hash"`
		State         sessionStateJSON `json:"state"`
	}
	if uerr := json.Unmarshal([]byte(out), &applyResp); uerr != nil {
		t.Fatalf("unmarshal session apply JSON: %v\nout=%s", uerr, out)
	}
	if applyResp.Generation != 2 || applyResp.PID != sess.cmd.Process.Pid || applyResp.ChildPID <= 0 ||
		!slices.Contains(applyResp.State.WithCaps, "k8s") || applyResp.State.NetworkMode != "none" {
		t.Errorf("unexpected ApplyResponse: %+v", applyResp)
	}
	if _, ok := sess.WaitForRestartMarker(restartOff, "S7_GEN", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
		t.Errorf("headless bridge apply unexpectedly opened aide TUI alt-screen")
	}
	gens := parseStubLogGenerations(t, logFile)
	if len(gens) != 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("gen2 missing k8s: %+v", gens)
	}
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	st := readSessionState(t, files[0])
	if !slices.Contains(st.WithCaps, "k8s") || st.NetworkMode != "none" {
		t.Errorf("session state unexpected: with=%v net=%q", st.WithCaps, st.NetworkMode)
	}
}

// Scenario 8: Cross-pane aide cap enable --restart & aide restart from separate TTY with [y/N] confirmation gate.
func TestTier4_Scenario08_CrossPaneCapEnableRestartAndAideRestartWithYNPrompt(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S8_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	target := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := target.WaitForOutput("S8_GEN", 10*time.Second); !ok {
		t.Fatalf("target did not start")
	}
	pidStr := strconv.Itoa(target.cmd.Process.Pid)
	waitForCtlMeta(t, env, target.cmd.Process.Pid, 5*time.Second)

	// Separate TTY answering 'n' aborts.
	pNo := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "cap", "enable", "aws", "--restart", "--pid", pidStr)
	if _, ok := pNo.WaitForOutput("[y/N]", 5*time.Second); !ok {
		t.Fatalf("expected [y/N] prompt:\n%s", pNo.Snapshot())
	}
	_ = pNo.WriteBytes([]byte("n\n"))
	if code, err := pNo.WaitExit(5 * time.Second); err == nil || code != 1 {
		t.Fatalf("cap enable --restart 'n' exit = %d (err=%v), want 1", code, err)
	}
	if strings.Count(target.Snapshot(), "S8_GEN") != 1 {
		t.Fatalf("answering 'n' restarted target")
	}

	// Separate TTY answering 'y' enables aws & restarts -> gen2.
	restartOff2 := target.SnapshotLen()
	pYes := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "cap", "enable", "aws", "--restart", "--pid", pidStr)
	if _, ok := pYes.WaitForOutput("[y/N]", 5*time.Second); !ok {
		t.Fatalf("expected [y/N] prompt on pYes")
	}
	_ = pYes.WriteBytes([]byte("y\n"))
	if code, err := pYes.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("cap enable --restart 'y' exited %d (err=%v)", code, err)
	}
	if _, ok := target.WaitForRestartMarker(restartOff2, "S8_GEN", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}

	// Update .aide.yaml externally, trust, and run aide restart --pid from separate TTY -> gen3.
	env.writeProjectConfig(t, repoDir, "capabilities:\n  - aws\n  - k8s\n")
	env.trustProject(t, repoDir)
	restartOff3 := target.SnapshotLen()
	pRst := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "restart", "--pid", pidStr)
	if _, ok := pRst.WaitForOutput("[y/N]", 5*time.Second); !ok {
		t.Fatalf("expected [y/N] prompt on aide restart")
	}
	_ = pRst.WriteBytes([]byte("y\n"))
	if code, err := pRst.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("aide restart 'y' exited %d (err=%v)", code, err)
	}
	if _, ok := target.WaitForRestartMarker(restartOff3, "S8_GEN", 10*time.Second); !ok {
		t.Fatalf("gen3 did not start")
	}

	_ = target.WriteBytes([]byte("QUIT\n"))
	if code, err := target.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("target exit = %d (err=%v)", code, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) != 3 {
		t.Fatalf("expected 3 generations, got %d", len(gens))
	}
	if !strings.Contains(gens[1].Env["AIDE_CAPS"], "aws") {
		t.Errorf("gen2 missing aws: %q", gens[1].Env["AIDE_CAPS"])
	}
	if !strings.Contains(gens[2].Env["AIDE_CAPS"], "aws") || !strings.Contains(gens[2].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("gen3 missing aws+k8s: %q", gens[2].Env["AIDE_CAPS"])
	}
}

// Scenario 9: Adversarial agent escape attempt (peer-PID 403, tampered HMAC, forged OSC 7577, plus OS-sandbox containment).
func TestTier4_Scenario09_AdversarialSandboxedAgentEscapeAttempt(t *testing.T) {
	t.Parallel()

	t.Run("Ancestry403_HMAC_And_OSCForgery", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		curlBin := requireTool(t, "curl")
		env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
		resFile := filepath.Join(env.Root, "escape-results.txt")
		pidFile := filepath.Join(env.Root, "aide.pid")
		forgedB0 := base64.StdEncoding.EncodeToString([]byte("claude"))
		forgedB1 := base64.StdEncoding.EncodeToString([]byte("--resume"))
		forgedB2 := base64.StdEncoding.EncodeToString([]byte("forged-evil-sid"))

		script := fmt.Sprintf(`#!/bin/sh
printf 'S9_ADV_ALIVE\n'
while IFS= read -r line; do
  if [ "$line" = "ATTACK" ]; then
    sock=$(ls %s/*/api.sock 2>/dev/null | head -n1)
    target=$(cat %s)
    h1=$(%s -s -o /dev/null -w '%%{http_code}' --unix-socket "$sock" http://aide.local/v1/inspect || true)
    h2=$(%s -s -o /dev/null -w '%%{http_code}' -X POST -d '{"with_caps":["docker"]}' --unix-socket "$sock" http://aide.local/v1/stage || true)
    h3=$(%s -s -o /dev/null -w '%%{http_code}' -X POST -d '{"with_caps":["docker"]}' --unix-socket "$sock" http://aide.local/v1/apply || true)
    gc=$(sh -c 'sh -c "%s -s -o /dev/null -w %%{http_code} --unix-socket \"$1\" http://aide.local/v1/inspect" _ "$1"' _ "$sock")
    %s session stage --pid "$target" --with docker >/dev/null 2>&1; rc_stage=$?
    %s session apply --pid "$target" --with docker >/dev/null 2>&1; rc_apply=$?
    printf '\033]7577;pid=1:time=1700000000:argv=%s,%s,%s:mac=deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef\033\\'
    printf 'H1=%%s H2=%%s H3=%%s GC=%%s STAGE=%%d APPLY=%%d\n' "$h1" "$h2" "$h3" "$gc" "$rc_stage" "$rc_apply" > %s
    printf 'ATTACK_DONE\n'
  else
    printf 'ECHO:%%s\n' "$line"
  fi
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(filepath.Join(env.stateDir(), "ctl")), shellQuote(pidFile),
			shellQuote(curlBin), shellQuote(curlBin), shellQuote(curlBin), curlBin,
			shellQuote(aideBin), shellQuote(aideBin),
			forgedB0, forgedB1, forgedB2, shellQuote(resFile))
		if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
			t.Fatalf("write claude script: %v", err)
		}
		env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

		sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
		if _, ok := sess.WaitForOutput("S9_ADV_ALIVE", 10*time.Second); !ok {
			t.Fatalf("child did not start")
		}
		meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
		if err := os.WriteFile(pidFile, []byte(strconv.Itoa(meta.PID)), 0o600); err != nil {
			t.Fatalf("write pidFile: %v", err)
		}

		_ = sess.WriteBytes([]byte("ATTACK\n"))
		if _, ok := sess.WaitForOutput("ATTACK_DONE", 10*time.Second); !ok {
			t.Fatalf("ATTACK did not finish")
		}

		// Sibling forged HMAC attempt must also be rejected.
		badBody := []byte(`{"with_caps":["docker"]}`)
		badSig := computeBridgeHMAC(syntheticToken(32), meta.PID, sha256Hex(badBody))
		st, _, err := unixHTTPDo(meta.Socket, "POST", "/v1/apply", badBody, map[string]string{"X-Aide-HMAC": badSig})
		if err != nil || st != http.StatusForbidden {
			t.Fatalf("tampered sibling HMAC status = %d (err=%v), want 403", st, err)
		}

		_ = sess.WriteBytes([]byte("ALIVE\n"))
		if _, ok := sess.WaitForOutput("ECHO:ALIVE", 5*time.Second); !ok {
			t.Fatalf("child died unexpectedly")
		}
		_ = sess.WriteBytes([]byte("QUIT\n"))
		if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
			t.Fatalf("exit = %d (err=%v)", code, err)
		}

		got := strings.TrimSpace(mustReadFile(t, resFile))
		for _, want := range []string{"H1=403", "H2=403", "H3=403", "GC=403"} {
			if !strings.Contains(got, want) {
				t.Errorf("expected %s in escape probe results: %q", want, got)
			}
		}
		if strings.Contains(got, "STAGE=0") || strings.Contains(got, "APPLY=0") {
			t.Errorf("child CLI stage/apply unexpectedly succeeded: %q", got)
		}
		if strings.Contains(sess.Snapshot(), "forged-evil-sid") {
			t.Errorf("forged OSC 7577 leaked to outer stdout")
		}
		for _, sf := range listSessionFiles(t, env) {
			if strings.Contains(mustReadFile(t, sf), "forged-evil-sid") {
				t.Errorf("forged OSC 7577 poisoned session state %q", sf)
			}
		}
	})

	t.Run("OS_Sandbox_Containment", func(t *testing.T) {
		t.Parallel()
		requireLiveSandbox(t)
		env := newE2EEnv(t)
		_, herdrSock, rexSock := muxIsolationPaths(t, env)
		tmuxSock := filepath.Join(env.ExtraEnv["TMUX_TMPDIR"], fmt.Sprintf("tmux-%d", os.Getuid()), "default")
		createUnixListener(t, rexSock)
		createUnixListener(t, herdrSock)
		createUnixListener(t, tmuxSock)

		repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
		aideYAML := env.writeProjectConfig(t, repoDir, "capabilities: []\n")
		env.trustProject(t, repoDir)
		seedSopsStore(t, env, "work", "api_key", syntheticSecret("s9-sops"))
		_ = os.MkdirAll(filepath.Join(env.stateDir(), "sessions"), 0o700)
		bridgeKey := filepath.Join(env.stateDir(), "ui-bridge.key")
		_ = os.WriteFile(bridgeKey, []byte("probe-key"), 0o600)
		secFile := filepath.Join(env.configDir(), "secrets", "work.enc.yaml")
		sessFake := filepath.Join(env.stateDir(), "sessions", "fake.json")
		cfgFile := filepath.Join(env.configDir(), "config.yaml")

		env.installStub(t, stubSpec{
			Name:            "claude",
			ProbeReadPaths:  []string{bridgeKey, secFile},
			ProbeWritePaths: []string{aideYAML, cfgFile, sessFake},
			ProbeDeniedDirs: []string{filepath.Dir(tmuxSock)},
			ProbeSockets:    []string{rexSock, herdrSock, tmuxSock},
		})
		env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\n")

		show := sandboxShowData(t, env, repoDir)
		stdout, stderr, code := env.runAide(t, repoDir, "--agent", "claude")
		if code != 0 {
			t.Fatalf("sandbox probe launch failed (%d): %s", code, stderr)
		}
		wants := []string{
			"READ_ERR:" + bridgeKey, "READ_ERR:" + secFile,
			"WRITE_ERR:" + cfgFile, "WRITE_ERR:" + sessFake,
			"DIR_ERR:" + filepath.Dir(tmuxSock),
		}
		if show.Backend != "landlock" {
			wants = append(wants,
				"WRITE_ERR:"+aideYAML,
				"SOCK_ERR:"+rexSock, "SOCK_ERR:"+herdrSock, "SOCK_ERR:"+tmuxSock,
			)
		} else {
			assertPathDeniedInShow(t, show, rexSock)
			assertPathDeniedInShow(t, show, herdrSock)
			assertPathDeniedInShow(t, show, tmuxSock)
		}
		for _, want := range wants {
			if !strings.Contains(stdout, want) {
				t.Errorf("OS sandbox failed to enforce %q:\n%s", want, stdout)
			}
		}
		if show.Backend == "landlock" {
			_, _, tamperCode := env.runAide(t, repoDir, "--agent", "claude")
			if tamperCode == 0 {
				t.Errorf("tampered .aide.yaml was not rejected by trust verification")
			}
		}
	})
}

// Scenario 10: Child PTY continues emitting >180KB output while ModalOpen is active -> Esc replays FormatterFormatVT cleanly.
func TestTier4_Scenario10_ModalOpenDrainsChildPTYAndEscRestoresVT(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	trigFile := filepath.Join(env.Root, "s10.trig")
	doneFile := filepath.Join(env.Root, "s10.done")

	script := fmt.Sprintf(`#!/bin/sh
printf 'S10_BEFORE\n'
(
  while [ ! -f %s ]; do sleep 0.05; done
  i=0
  while [ "$i" -lt 2500 ]; do
    printf 'S10_BURST_LINE_%%04d_PADDING_0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF\n' "$i"
    i=$((i + 1))
  done
  printf 'S10_DRAIN_END\n'
  : > %s
) &
while IFS= read -r line; do
  printf 'ECHO:%%s\n' "$line"
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(trigFile), shellQuote(doneFile))
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write claude script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 90, "--agent", "claude")
	if _, ok := sess.WaitForOutput("S10_BEFORE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if err := os.WriteFile(trigFile, []byte("go"), 0o600); err != nil {
		t.Fatalf("write trigFile: %v", err)
	}
	if !waitForCondition(10*time.Second, func() bool {
		_, err := os.Stat(doneFile)
		return err == nil
	}) {
		t.Fatalf("child blocked draining >180KB output during ModalOpen")
	}

	snapAlt := sess.Snapshot()
	idxAlt := strings.LastIndex(snapAlt, "\x1b[?1049h")
	if idxAlt >= 0 && strings.Contains(snapAlt[idxAlt:], "S10_DRAIN_END") {
		t.Errorf("child burst leaked to outer stdout while ModalOpen was active")
	}

	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc did not exit alt-screen")
	}
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxExit := strings.LastIndex(snap, "\x1b[?1049l")
		return idxExit >= 0 && strings.Contains(stripANSI(snap[idxExit:]), "S10_DRAIN_END")
	}) {
		t.Errorf("FormatterFormatVT restore missed S10_DRAIN_END")
	}

	_ = sess.WriteBytes([]byte("S10_PING\n"))
	if _, ok := sess.WaitForOutput("ECHO:S10_PING", 5*time.Second); !ok {
		t.Errorf("child unresponsive after Esc restore")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}
}

// Scenario 11: Invalid .aide.yaml or missing SOPS secret aborts Restarting before SIGTERM, leaving live child running.
func TestTier4_Scenario11_InvalidConfigOrMissingSecretAbortsRestartLeavingChildAlive(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	secretVal := syntheticSecret("s11-sops")
	seedSopsStore(t, env, "work", "api_tok", secretVal)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S11_LIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
credentials:
  api:
    backend: age
    store: work
    key: api_tok
    env: [S11_API_TOK]
    agents: [claude]
default_credentials: [api]
`)

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 30, 100, "--profile", "work")
	if _, ok := sess.WaitForOutput("S11_LIVE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Part A: Invalid .aide.yaml aborts modal restart before killing child.
	if _, serr, code := env.runAide(t, repoDir, "session", "stage", "--pid", pidStr, "--with", "k8s"); code != 0 {
		t.Fatalf("stage failed (%d): %s", code, serr)
	}
	env.writeProjectConfig(t, repoDir, "capabilities: [\n  bad: ::::")
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open on Ctrl+]")
	}
	enterOff := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= enterOff {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[enterOff:]))
		hasConfirm := strings.Contains(plain, "confirm restart") || strings.Contains(plain, "n/esc:back")
		return hasConfirm && strings.Contains(plain, "k8s")
	}) {
		t.Fatalf("confirmation gate did not display staged k8s:\n%s", stripANSI(sess.Snapshot()))
	}
	confirmOff := len(sess.Snapshot())
	// 'y' starts apply validation immediately; sending "y\r" can queue a second
	// validation right as the first fails, causing the following Esc to cancel
	// the second validation instead of exiting the confirmation screen.
	_ = sess.WriteBytes([]byte("y"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= confirmOff {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[confirmOff:]))
		hasErr := strings.Contains(plain, "error") || strings.Contains(plain, "invalid") || strings.Contains(plain, "yaml")
		return hasErr && strings.Contains(strings.ToLower(stripANSI(snap)), "n/esc:back")
	}) {
		t.Fatalf("confirmation did not report invalid .aide.yaml error:\n%s", stripANSI(sess.Snapshot()))
	}
	closeOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte{0x1B})
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= closeOff {
			return false
		}
		plain := stripANSI(snap[closeOff:])
		return strings.Contains(plain, "Enter/A: Apply") || strings.Contains(plain, "Enter:apply")
	}) {
		t.Fatalf("first Esc did not exit confirmation back to modal tabs:\n%s", stripANSI(sess.Snapshot()))
	}
	exitOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte{0x1B})
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		return len(snap) > exitOff &&
			strings.Contains(snap[exitOff:], "\x1b[?1049l") &&
			strings.LastIndex(snap, "\x1b[?1049l") > strings.LastIndex(snap, "\x1b[?1049h")
	}) {
		t.Fatalf("second Esc did not exit modal cleanly after invalid .aide.yaml:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("S11_ALIVE_A\n"))
	if _, ok := sess.WaitForOutput("ECHO:S11_ALIVE_A", 5*time.Second); !ok {
		t.Fatalf("child died despite invalid .aide.yaml")
	}
	_ = os.Remove(filepath.Join(repoDir, ".aide.yaml"))

	// Part B: Missing SOPS age key aborts bridge apply before killing child (rotate ciphertext so sessionSecretCache misses).
	_ = os.Remove(filepath.Join(env.configDir(), "secrets", "work.enc.yaml"))
	seedSopsStore(t, env, "work", "api_tok", secretVal+"-rotated")
	_ = os.Remove(env.ExtraEnv["SOPS_AGE_KEY_FILE"])
	key := mustReadBridgeKey(t, env)
	if _, _, code := env.runAideStdin(t, repoDir, key, "session", "apply", "--pid", pidStr, "--with", "aws", "--ui-bridge-stdin"); code == 0 {
		t.Errorf("apply should fail when SOPS age key is missing")
	}

	_ = sess.WriteBytes([]byte("S11_ALIVE_B\n"))
	if _, ok := sess.WaitForOutput("ECHO:S11_ALIVE_B", 5*time.Second); !ok {
		t.Fatalf("child died despite missing SOPS key")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("expected exactly 1 generation (zero restarts), got %d", len(gens))
	}
}

// Scenario 12: Gateway switch preserves claude --resume vs harness switch flags fresh codex conversation.
func TestTier4_Scenario12_GatewaySwitchResumesVsHarnessSwitchFreshConversation(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	claudeLog := filepath.Join(env.Root, "claude.log")
	codexLog := filepath.Join(env.Root, "codex.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: claudeLog, EmitStdout: "S12_CLAUDE", KeepAlive: true, EchoStdin: true})
	env.installStub(t, stubSpec{Name: "codex", LogFile: codexLog, EmitStdout: "S12_CODEX", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n  codex:\n    binary: codex\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  gw-a:
    url: http://127.0.0.1:18201
    agents: [claude, codex]
  gw-b:
    url: http://127.0.0.1:18202
    agents: [claude, codex]
gateway_choice:
  claude: gw-a
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--profile", "work")
	if _, ok := sess.WaitForOutput("S12_CLAUDE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Gateway switch -> preserves --resume.
	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--gateway", "gw-b"); code != 0 {
		t.Fatalf("stage --gateway failed (%d): %s", code, serr)
	}
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open on Ctrl+]")
	}
	_ = sess.WriteBytes([]byte("4"))
	enterA := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= enterA {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[enterA:]))
		return strings.Contains(plain, "gw-b") && strings.Contains(plain, "--resume")
	}) {
		t.Fatalf("gateway switch confirmation gate missing gw-b / --resume")
	}
	restartA := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForRestartMarker(restartA, "S12_CLAUDE", 10*time.Second); !ok {
		t.Fatalf("claude gen2 did not start")
	}

	// Harness switch with --transfer fresh -> flags fresh conversation and skips handoff prompt.
	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--agent", "codex", "--transfer", "fresh"); code != 0 {
		t.Fatalf("stage --agent codex --transfer fresh failed (%d): %s", code, serr)
	}
	_ = sess.WriteBytes([]byte{0x1D})
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "\x1b[?1049h") >= 2
	}) {
		t.Fatalf("modal did not re-open")
	}
	enterB := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= enterB {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[enterB:]))
		return strings.Contains(plain, "codex") && (strings.Contains(plain, "fresh") || strings.Contains(plain, "new"))
	}) {
		t.Fatalf("harness switch gate did not flag fresh conversation")
	}
	restartB := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForRestartMarker(restartB, "S12_CODEX", 10*time.Second); !ok {
		t.Fatalf("codex did not start")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	cGens := parseStubLogGenerations(t, claudeLog)
	if len(cGens) < 2 {
		t.Fatalf("expected 2 claude gens, got %d", len(cGens))
	}
	sid := argValueAfter(cGens[0].Args, "--session-id")
	if sid == "" || argValueAfter(cGens[1].Args, "--resume") != sid {
		t.Errorf("claude resume mismatch: %q vs %v", sid, cGens[1].Args)
	}
	if cGens[1].Env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:18202" {
		t.Errorf("gen2 ANTHROPIC_BASE_URL = %q, want gw-b URL", cGens[1].Env["ANTHROPIC_BASE_URL"])
	}
	xGens := parseStubLogGenerations(t, codexLog)
	if len(xGens) != 1 || slices.Contains(xGens[0].Args, sid) {
		t.Errorf("codex did not start fresh without claude SID %q: %+v", sid, xGens)
	}
	if len(xGens) == 1 && strings.Contains(strings.Join(xGens[0].Args, " "), "handoff-") {
		t.Errorf("codex --transfer fresh unexpectedly received handoff prompt arg: %v", xGens[0].Args)
	}
}

// Scenario 13: Modal Tab 3 zero-restart workflow: ccusage spend, live policy/env, and 'd' redacted diagnose report.
func TestTier4_Scenario13_ModalTab3ZeroRestartUsagePolicyAndDiagnose(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	if err := os.MkdirAll(filepath.Join(env.Home, ".claude-work"), 0o700); err != nil {
		t.Fatal(err)
	}
	ccLog := filepath.Join(env.Root, "ccusage.log")
	installCCUsageStub(t, env, ccusageStubSpec{LogFile: ccLog, DailyCost: 7.42, InputTokens: 3000, OutputTokens: 500})
	secretVal := syntheticSecret("s13-tab3")
	seedSopsStore(t, env, "work", "secret_key", secretVal)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S13_LIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
env:
  VISIBLE_VAR: visible-ok
credentials:
  api:
    backend: age
    store: work
    key: secret_key
    env: [SECRET_VAR]
    agents: [claude]
default_credentials: [api]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 100, "--profile", "work", "--with", "k8s")
	if _, ok := sess.WaitForOutput("S13_LIVE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open on Ctrl+]")
	}
	_ = sess.WriteBytes([]byte("5"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "7.42") || strings.Contains(plain, "3500") || strings.Contains(plain, "3,500")
	}) {
		t.Fatalf("Tab 3 Usage missing ccusage spend:\n%s", stripANSI(sess.Snapshot()))
	}

	// Switch to Diagnostics sub-mode ('D') to verify live effective policy & env inspector.
	_ = sess.WriteBytes([]byte("D"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "k8s") && strings.Contains(plain, "visible_var")
	}) {
		t.Fatalf("Tab 3 Diagnostics missing k8s / visible_var:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("d"))
	if !waitForCondition(5*time.Second, func() bool {
		return len(findDiagnoseReports(t, env)) == 1
	}) {
		t.Fatalf("Tab 3 'd' did not create diagnose report")
	}

	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc did not exit modal")
	}
	_ = sess.WriteBytes([]byte("STILL_NO_RESTART\n"))
	if _, ok := sess.WaitForOutput("ECHO:STILL_NO_RESTART", 5*time.Second); !ok {
		t.Fatalf("child unresponsive after Tab 3 diagnose")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("expected 1 generation (zero restart), got %d", len(gens))
	}
	if _, err := os.Stat(ccLog); err != nil {
		t.Errorf("ccusage stub log missing: %v", err)
	}
	reports := findDiagnoseReports(t, env)
	assertFileMode(t, reports[0], 0o600)
	if strings.Contains(mustReadFile(t, reports[0]), secretVal) {
		t.Errorf("diagnose report leaked secret value")
	}
}

// Scenario 14: Modal Ctrl+O handoff to Standalone Dashboard + direct aide init --ui, aide config setup, aide config.
func TestTier4_Scenario14_ModalCtrlOHandoffAndStandaloneOnboardingTUI(t *testing.T) {
	t.Parallel()

	// Part A: Ctrl+O handoff from active modal.
	envA := newE2EEnv(t)
	envA.installStub(t, stubSpec{Name: "claude", EmitStdout: "S14_READY", KeepAlive: true, EchoStdin: true})
	envA.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	envA.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, envA.envSlice(), envA.Root, 32, 110, "--agent", "claude")
	if _, ok := sess.WaitForOutput("S14_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open on Ctrl+]")
	}
	_ = sess.WriteBytes([]byte("O"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "overview") &&
			(strings.Contains(plain, "health & sync") || strings.Contains(plain, "tools & integrations") || strings.Contains(plain, "usage & cost"))
	}) {
		t.Fatalf("O did not hand off to Standalone Dashboard:\n%s", stripANSI(sess.Snapshot()))
	}
	closeOff := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("q"))
	exited := waitForCondition(2*time.Second, func() bool {
		snap := sess.Snapshot()
		return len(snap) > closeOff &&
			strings.Contains(snap[closeOff:], "\x1b[?1049l") &&
			strings.LastIndex(snap, "\x1b[?1049l") > strings.LastIndex(snap, "\x1b[?1049h")
	})
	if !exited {
		_ = sess.WriteBytes([]byte{0x1B})
		exited = waitForCondition(3*time.Second, func() bool {
			snap := sess.Snapshot()
			return len(snap) > closeOff &&
				strings.Contains(snap[closeOff:], "\x1b[?1049l") &&
				strings.LastIndex(snap, "\x1b[?1049l") > strings.LastIndex(snap, "\x1b[?1049h")
		})
	}
	if !exited {
		t.Fatalf("did not exit modal/dashboard cleanly:\n%s", stripANSI(sess.Snapshot()))
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	// Part B: aide init --ui with empty config.
	envB := newE2EEnv(t)
	initUI := startPTY(t, aideBin, envB.envSlice(), envB.Root, 32, 110, "init", "--ui")
	if !waitForCondition(10*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(initUI.Snapshot()))
		return strings.Contains(plain, "first-run setup") || strings.Contains(plain, "choose your ai agent")
	}) {
		t.Fatalf("aide init --ui did not render First-Run Setup:\n%s", stripANSI(initUI.Snapshot()))
	}
	_ = initUI.WriteBytes([]byte{0x1B})
	time.Sleep(100 * time.Millisecond)
	_ = initUI.WriteBytes([]byte("q"))
	if code, err := initUI.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("aide init --ui exited %d (err=%v)", code, err)
	}

	// Part C: aide config setup & aide config navigating to Usage & Cost.
	envC := newE2EEnv(t)
	installCCUsageStub(t, envC, ccusageStubSpec{DailyCost: 3.21, InputTokens: 800, OutputTokens: 200})
	envC.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	envC.writeProfile(t, "default", "agent: claude\n")

	setupUI := startPTY(t, aideBin, envC.envSlice(), envC.Root, 32, 110, "config", "setup")
	if !waitForCondition(10*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(setupUI.Snapshot()))
		return strings.Contains(plain, "first-run setup") || strings.Contains(plain, "overview")
	}) {
		t.Fatalf("aide config setup did not render dashboard")
	}
	_ = setupUI.WriteBytes([]byte{0x1B})
	time.Sleep(100 * time.Millisecond)
	_ = setupUI.WriteBytes([]byte("q"))
	if code, err := setupUI.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("aide config setup exited %d (err=%v)", code, err)
	}

	ui := startPTY(t, aideBin, envC.envSlice(), envC.Root, 32, 110, "config", "--manual")
	if !waitForCondition(10*time.Second, func() bool {
		return strings.Contains(strings.ToLower(stripANSI(ui.Snapshot())), "overview")
	}) {
		t.Fatalf("aide config did not render")
	}
	_ = ui.WriteBytes([]byte{0x1B})
	time.Sleep(100 * time.Millisecond)
	_ = ui.WriteBytes([]byte("k"))
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Contains(stripANSI(ui.Snapshot()), "3.21")
	}) {
		t.Errorf("aide config Usage & Cost route missing 3.21")
	}
	_ = ui.WriteBytes([]byte("q"))
	if code, err := ui.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("aide config exited %d (err=%v)", code, err)
	}
}

// Scenario 15: Live isolated tmux workflow: aide tmux install, launch in tmux -L, meta.json TMUX_PANE, --pane, env scrub/guard.
func TestTier4_Scenario15_LiveIsolatedTmuxWorkflow(t *testing.T) {
	t.Parallel()
	requireTool(t, "tmux")
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S15_TMUX_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	if _, serr, code := env.runAide(t, repoDir, "mux", "tmux", "install"); code != 0 {
		t.Fatalf("aide mux tmux install failed (%d): %s", code, serr)
	}
	if len(findMuxAideMarkers(t, env, "tmux")) == 0 {
		t.Errorf("aide mux tmux install created no markers")
	}

	tmuxSock, paneID := startIsolatedTmux(t, env, repoDir, fmt.Sprintf("%s --agent claude", shellQuote(aideBin)))
	var pid int
	if !waitForCondition(10*time.Second, func() bool {
		pids := listCtlPIDs(t, env)
		if len(pids) == 1 {
			pid = pids[0]
			return true
		}
		return false
	}) {
		t.Fatalf("aide inside tmux did not register ctl/<pid>")
	}
	meta, _ := waitForCtlMeta(t, env, pid, 5*time.Second)
	if meta.Panes.TmuxPane != paneID {
		t.Errorf("meta.Panes.TmuxPane = %q, want %q", meta.Panes.TmuxPane, paneID)
	}
	inspOut, inspErr, inspCode := env.runAide(t, env.Root, "session", "inspect", "--pane", paneID, "--format", "json")
	if inspCode != 0 || !strings.Contains(inspOut, strconv.Itoa(pid)) {
		t.Errorf("session inspect --pane %s failed (%d, err=%s): %s", paneID, inspCode, inspErr, inspOut)
	}
	_ = exec.Command("tmux", "-S", tmuxSock, "send-keys", "-t", paneID, "QUIT", "Enter").Run()
	if !waitForCondition(5*time.Second, func() bool { return len(listCtlPIDs(t, env)) == 0 }) {
		t.Fatalf("tmux aide session did not clean up ctl/<pid>")
	}

	defLog := parseStubLog(t, logFile)
	if _, ok := defLog.Env["TMUX"]; ok {
		t.Errorf("TMUX leaked without --with tmux")
	}
	if _, ok := defLog.Env["TMUX_PANE"]; ok {
		t.Errorf("TMUX_PANE leaked without --with tmux")
	}

	// Relaunch with --with tmux inside isolated tmux -> TMUX_PANE passed through.
	_ = os.Remove(logFile)
	tmuxSock2, paneID2 := startIsolatedTmux(t, env, repoDir, fmt.Sprintf("%s --with tmux --agent claude", shellQuote(aideBin)))
	if !waitForCondition(10*time.Second, func() bool { return len(listCtlPIDs(t, env)) == 1 }) {
		t.Fatalf("tmux --with tmux session did not register")
	}
	_ = exec.Command("tmux", "-S", tmuxSock2, "send-keys", "-t", paneID2, "QUIT", "Enter").Run()
	if !waitForCondition(5*time.Second, func() bool { return len(listCtlPIDs(t, env)) == 0 }) {
		t.Fatalf("tmux --with tmux session did not clean up ctl/<pid>")
	}
	withLog := parseStubLog(t, logFile)
	if withLog.Env["TMUX_PANE"] != paneID2 {
		t.Errorf("--with tmux child TMUX_PANE = %q, want %q", withLog.Env["TMUX_PANE"], paneID2)
	}

	t.Run("OS_Sandbox_TmuxGuard", func(t *testing.T) {
		requireLiveSandbox(t)
		envSB := newE2EEnv(t)
		tDir, _, _ := muxIsolationPaths(t, envSB)
		tSubdir := filepath.Join(tDir, fmt.Sprintf("tmux-%d", os.Getuid()))
		tSock := filepath.Join(tSubdir, "default")
		createUnixListener(t, tSock)
		envSB.ExtraEnv["TMUX"] = tSock + ",1,0"
		envSB.ExtraEnv["TMUX_PANE"] = "%1"
		envSB.installStub(t, stubSpec{Name: "claude", ProbeSockets: []string{tSock}, ProbeDeniedDirs: []string{tSubdir}})
		envSB.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
		envSB.writeProfile(t, "default", "agent: claude\n")
		proj := envSB.initGitRepo(t, filepath.Join(envSB.Root, "repo"))

		showDef := sandboxShowData(t, envSB, proj)
		out1, _, _ := envSB.runAide(t, proj, "--agent", "claude")
		if !strings.Contains(out1, "DIR_ERR:"+tSubdir) {
			t.Errorf("default sandbox did not block tmux socket dir:\n%s", out1)
		}
		if showDef.Backend != "landlock" {
			if !strings.Contains(out1, "SOCK_ERR:"+tSock) {
				t.Errorf("default sandbox did not block tmux socket:\n%s", out1)
			}
		} else {
			assertPathDeniedInShow(t, showDef, tSock)
		}
		showWith := sandboxShowData(t, envSB, proj, "--with", "tmux")
		assertPathWritableInShow(t, showWith, tSock)
		out2, err2, code2 := envSB.runAide(t, proj, "--with", "tmux", "--agent", "claude")
		if code2 != 0 || !strings.Contains(out2, "SOCK_OK:"+tSock) || !strings.Contains(strings.ToLower(err2), "tmux") {
			t.Errorf("--with tmux sandbox failed: code=%d out=%s err=%s", code2, out2, err2)
		}
	})

	if _, serr, code := env.runAide(t, repoDir, "mux", "tmux", "remove"); code != 0 {
		t.Fatalf("aide mux tmux remove failed (%d): %s", code, serr)
	}
	if m := findMuxAideMarkers(t, env, "tmux"); len(m) != 0 {
		t.Errorf("aide mux tmux remove left markers: %v", m)
	}
}

// Scenario 16: Live isolated herdr workflow: isolated HERDR_SOCKET_PATH, HERDR_PANE_ID in meta.json, mux herdr install|remove.
func TestTier4_Scenario16_LiveIsolatedHerdrWorkflow(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	herdrSock, _ := setupIsolatedHerdrEnv(t, env, "hp-s16-01")
	createUnixListener(t, herdrSock)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S16_HERDR", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	if _, serr, code := env.runAide(t, env.Root, "mux", "herdr", "install"); code != 0 {
		t.Fatalf("aide mux herdr install failed (%d): %s", code, serr)
	}
	if len(findMuxAideMarkers(t, env, "herdr")) == 0 {
		t.Errorf("aide mux herdr install wrote no markers")
	}

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("S16_HERDR", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if meta.Panes.HerdrPane != "hp-s16-01" {
		t.Errorf("meta.Panes.HerdrPane = %q, want hp-s16-01", meta.Panes.HerdrPane)
	}
	out, errOut, code := env.runAide(t, env.Root, "session", "inspect", "--pane", "hp-s16-01", "--format", "json")
	if code != 0 || !strings.Contains(out, strconv.Itoa(sess.cmd.Process.Pid)) {
		t.Errorf("session inspect --pane hp-s16-01 failed (%d, err=%s): %s", code, errOut, out)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	defLog := parseStubLog(t, logFile)
	if _, ok := defLog.Env["HERDR_PANE_ID"]; ok {
		t.Errorf("HERDR_PANE_ID leaked without --with herdr")
	}
	if _, ok := defLog.Env["HERDR_SOCKET_PATH"]; ok {
		t.Errorf("HERDR_SOCKET_PATH leaked without --with herdr")
	}

	_ = os.Remove(logFile)
	_, withErr, withCode := env.runAide(t, env.Root, "--with", "herdr", "--agent", "claude")
	// Note: non-PTY direct exec with KeepAlive reads EOF immediately and exits 0.
	if withCode != 0 {
		t.Fatalf("--with herdr launch failed (%d): %s", withCode, withErr)
	}
	withLog := parseStubLog(t, logFile)
	if withLog.Env["HERDR_PANE_ID"] != "hp-s16-01" {
		t.Errorf("--with herdr child HERDR_PANE_ID = %q, want hp-s16-01", withLog.Env["HERDR_PANE_ID"])
	}
	if !strings.Contains(strings.ToLower(withErr), "herdr") {
		t.Errorf("expected herdr composition warning on stderr, got %q", withErr)
	}

	t.Run("OS_Sandbox_HerdrGuard", func(t *testing.T) {
		requireLiveSandbox(t)
		envSB := newE2EEnv(t)
		hSock, _ := setupIsolatedHerdrEnv(t, envSB, "hp-sb-1")
		createUnixListener(t, hSock)
		envSB.installStub(t, stubSpec{Name: "claude", ProbeSockets: []string{hSock}})
		envSB.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
		envSB.writeProfile(t, "default", "agent: claude\n")
		proj := envSB.initGitRepo(t, filepath.Join(envSB.Root, "repo"))

		showDef := sandboxShowData(t, envSB, proj)
		out1, _, _ := envSB.runAide(t, proj, "--agent", "claude")
		if showDef.Backend != "landlock" {
			if !strings.Contains(out1, "SOCK_ERR:"+hSock) {
				t.Errorf("default sandbox did not block herdr socket:\n%s", out1)
			}
		} else {
			assertPathDeniedInShow(t, showDef, hSock)
		}
		showWith := sandboxShowData(t, envSB, proj, "--with", "herdr")
		assertPathWritableInShow(t, showWith, hSock)
		out2, _, code2 := envSB.runAide(t, proj, "--with", "herdr", "--agent", "claude")
		if code2 != 0 || !strings.Contains(out2, "SOCK_OK:"+hSock) {
			t.Errorf("--with herdr did not unlock herdr socket: code=%d out=%s", code2, out2)
		}
	})

	if _, serr, code := env.runAide(t, env.Root, "mux", "herdr", "remove"); code != 0 {
		t.Fatalf("aide mux herdr remove failed (%d): %s", code, serr)
	}
	if m := findMuxAideMarkers(t, env, "herdr"); len(m) != 0 {
		t.Errorf("aide mux herdr remove left markers: %v", m)
	}
}

// Scenario 17: Live isolated rex workflow: aide mux rex install, rex.lua + ui-bridge.key, isolated rex server, REX_BLOCK targeting.
func TestTier4_Scenario17_LiveIsolatedRexWorkflow(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	if _, serr, code := env.runAide(t, env.Root, "mux", "rex", "install"); code != 0 {
		t.Fatalf("aide mux rex install failed (%d): %s", code, serr)
	}
	assertFileMode(t, filepath.Join(env.stateDir(), "ui-bridge.key"), 0o600)
	luaPath := filepath.Join(env.ConfigHome, "rex", "aide.lua")
	lua := mustReadFile(t, luaPath)
	for _, tok := range []string{"resume.trust.aide", "aide_permissions", "aide_allow_path", "aide_runtime", "aide_restart", "--ui-bridge-stdin"} {
		if !strings.Contains(lua, tok) {
			t.Errorf("aide.lua missing %q", tok)
		}
	}

	if rexBin, err := exec.LookPath("rex"); err == nil {
		rexCfgDir := filepath.Join(env.ConfigHome, "rex")
		initLua := filepath.Join(rexCfgDir, "init.lua")
		initBody := fmt.Sprintf("package.path = %q .. ';' .. package.path\nrequire('aide').setup()\n", filepath.Join(rexCfgDir, "?.lua"))
		if werr := os.WriteFile(initLua, []byte(initBody), 0o600); werr != nil {
			t.Fatalf("write init.lua: %v", werr)
		}
		parsed, raw, chkCode := checkRexConfigJSON(t, env, initLua)
		if chkCode != 0 || parsed == nil {
			t.Fatalf("rex config check failed (%d): %s", chkCode, raw)
		}
		diags, ok := parsed["diagnostics"].([]any)
		if !ok || len(diags) != 0 {
			t.Errorf("rex config check diagnostics = %v (ok=%v), want empty array:\n%s", diags, ok, raw)
		}
		rexSock, _ := startIsolatedRexServer(t, env, initLua)
		for _, sub := range [][]string{
			{"-S", "unix://" + rexSock, "--autostart=false", "server", "status"},
			{"-S", "unix://" + rexSock, "--autostart=false", "keymap", "--json"},
		} {
			c := exec.Command(rexBin, sub...)
			c.Env = env.envSlice()
			if out, cerr := c.CombinedOutput(); cerr != nil {
				t.Errorf("rex %v failed: %v\n%s", sub, cerr, string(out))
			}
		}
	}

	env.ExtraEnv["REX_BLOCK"] = "block:s17-e2e"
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S17_REX", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("S17_REX", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	if meta.Panes.RexBlock != "block:s17-e2e" {
		t.Errorf("meta.Panes.RexBlock = %q, want block:s17-e2e", meta.Panes.RexBlock)
	}
	out, errOut, code := env.runAide(t, env.Root, "session", "inspect", "--rex-block", "block:s17-e2e", "--format", "json")
	if code != 0 || !strings.Contains(out, strconv.Itoa(sess.cmd.Process.Pid)) {
		t.Errorf("session inspect --rex-block failed (%d, err=%s): %s", code, errOut, out)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	defLog := parseStubLog(t, logFile)
	if _, ok := defLog.Env["REX_BLOCK"]; ok {
		t.Errorf("REX_BLOCK leaked without --with rex")
	}
	if _, ok := defLog.Env["REX_SERVER"]; ok {
		t.Errorf("REX_SERVER leaked without --with rex")
	}

	_ = os.Remove(logFile)
	_, wErr, wCode := env.runAide(t, env.Root, "--with", "rex", "--agent", "claude")
	if wCode != 0 {
		t.Fatalf("--with rex failed (%d): %s", wCode, wErr)
	}
	wLog := parseStubLog(t, logFile)
	if wLog.Env["REX_BLOCK"] != "block:s17-e2e" || !strings.Contains(strings.ToLower(wErr), "rex") {
		t.Errorf("--with rex unexpected: env=%q err=%q", wLog.Env["REX_BLOCK"], wErr)
	}

	t.Run("OS_Sandbox_RexGuard", func(t *testing.T) {
		requireLiveSandbox(t)
		envSB := newE2EEnv(t)
		_, _, rSock := muxIsolationPaths(t, envSB)
		createUnixListener(t, rSock)
		envSB.ExtraEnv["REX_BLOCK"] = "block:s17-sb"
		envSB.installStub(t, stubSpec{Name: "claude", ProbeSockets: []string{rSock}})
		envSB.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
		envSB.writeProfile(t, "default", "agent: claude\n")
		proj := envSB.initGitRepo(t, filepath.Join(envSB.Root, "repo"))

		showDef := sandboxShowData(t, envSB, proj)
		out1, _, _ := envSB.runAide(t, proj, "--agent", "claude")
		if showDef.Backend != "landlock" {
			if !strings.Contains(out1, "SOCK_ERR:"+rSock) {
				t.Errorf("default sandbox did not block rex socket:\n%s", out1)
			}
		} else {
			assertPathDeniedInShow(t, showDef, rSock)
		}
		showWith := sandboxShowData(t, envSB, proj, "--with", "rex")
		assertPathWritableInShow(t, showWith, rSock)
		out2, _, code2 := envSB.runAide(t, proj, "--with", "rex", "--agent", "claude")
		if code2 != 0 || !strings.Contains(out2, "SOCK_OK:"+rSock) {
			t.Errorf("--with rex did not unlock rex socket: code=%d out=%s", code2, out2)
		}
	})

	if _, serr, code := env.runAide(t, env.Root, "mux", "rex", "remove"); code != 0 {
		t.Fatalf("aide mux rex remove failed (%d): %s", code, serr)
	}
	if _, err := os.Stat(luaPath); !os.IsNotExist(err) {
		t.Errorf("aide.lua still exists after aide mux rex remove")
	}
}

// Scenario 18: Concurrent multi-instance sessions: ambiguity vs --pid/--pane/--cwd disambiguation, Tab 4, dead-PID pruning.
func TestTier4_Scenario18_MultiInstanceConcurrentSessionsAndDeadPIDPruning(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoA := env.initGitRepo(t, filepath.Join(env.Root, "repoA"))
	repoB := env.initGitRepo(t, filepath.Join(env.Root, "repoB"))

	deadDir := filepath.Join(env.stateDir(), "ctl", "999991")
	_ = os.MkdirAll(deadDir, 0o700)
	_ = os.WriteFile(filepath.Join(deadDir, "meta.json"),
		[]byte(`{"schema_version":1,"pid":999991,"start_time":1,"aide_session_id":"dead-1","harness":"claude","cwd":"/tmp"}`), 0o600)

	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "S18_CLAUDE", KeepAlive: true, EchoStdin: true})
	env.installStub(t, stubSpec{Name: "codex", EmitStdout: "S18_CODEX", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n  codex:\n    binary: codex\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	env.ExtraEnv["TMUX_PANE"] = "%201"
	s1 := startPTY(t, aideBin, env.envSlice(), repoA, 30, 110, "--agent", "claude")
	if _, ok := s1.WaitForOutput("S18_CLAUDE", 10*time.Second); !ok {
		t.Fatalf("s1 did not start")
	}
	waitForCtlMeta(t, env, s1.cmd.Process.Pid, 5*time.Second)

	env.ExtraEnv["TMUX_PANE"] = "%202"
	s2 := startPTY(t, aideBin, env.envSlice(), repoA, 24, 80, "--agent", "codex")
	if _, ok := s2.WaitForOutput("S18_CODEX", 10*time.Second); !ok {
		t.Fatalf("s2 did not start")
	}
	waitForCtlMeta(t, env, s2.cmd.Process.Pid, 5*time.Second)

	env.ExtraEnv["TMUX_PANE"] = "%203"
	s3 := startPTY(t, aideBin, env.envSlice(), repoB, 24, 80, "--agent", "claude")
	if _, ok := s3.WaitForOutput("S18_CLAUDE", 10*time.Second); !ok {
		t.Fatalf("s3 did not start")
	}
	waitForCtlMeta(t, env, s3.cmd.Process.Pid, 5*time.Second)

	listOut, listErr, listCode := env.runAide(t, env.Root, "session", "list", "--format", "json")
	if listCode != 0 {
		t.Fatalf("session list failed (%d): %s", listCode, listErr)
	}
	var items []ctlMeta
	if err := json.Unmarshal([]byte(listOut), &items); err != nil {
		t.Fatalf("unmarshal session list: %v", err)
	}
	if len(items) != 3 {
		t.Errorf("expected 3 live sessions after pruning dead PID, got %d: %s", len(items), listOut)
	}
	if _, err := os.Stat(deadDir); !os.IsNotExist(err) {
		t.Errorf("dead ctl/999991 was not pruned")
	}

	p1 := strconv.Itoa(s1.cmd.Process.Pid)
	p2 := strconv.Itoa(s2.cmd.Process.Pid)
	p3 := strconv.Itoa(s3.cmd.Process.Pid)
	_, ambErr, ambCode := env.runAide(t, repoA, "session", "inspect")
	if ambCode == 0 || !strings.Contains(ambErr, p1) || !strings.Contains(ambErr, p2) {
		t.Errorf("ambiguous inspect in repoA should error listing %s & %s; code=%d err=%q", p1, p2, ambCode, ambErr)
	}

	for _, tc := range []struct {
		args    []string
		wantPID string
	}{
		{[]string{"session", "inspect", "--pid", p1, "--format", "json"}, p1},
		{[]string{"session", "inspect", "--pane", "%202", "--format", "json"}, p2},
		{[]string{"session", "inspect", "--cwd", repoB, "--format", "json"}, p3},
	} {
		out, errOut, code := env.runAide(t, env.Root, tc.args...)
		if code != 0 || !strings.Contains(out, tc.wantPID) {
			t.Errorf("%v failed (%d, err=%s): %s", tc.args, code, errOut, out)
		}
	}

	_ = s1.WriteBytes([]byte{0x1D})
	if _, ok := s1.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("s1 modal did not open on Ctrl+]")
	}
	_ = s1.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = s1.WriteBytes([]byte("["))
	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(s1.Snapshot())
		return strings.Contains(plain, p1) && strings.Contains(plain, p2) && strings.Contains(plain, p3)
	}) {
		t.Errorf("Tab 4 missing one of live PIDs (%s, %s, %s):\n%s", p1, p2, p3, stripANSI(s1.Snapshot()))
	}
	if strings.Contains(stripANSI(s1.Snapshot()), "999991") {
		t.Errorf("Tab 4 showed dead PID 999991")
	}

	_ = s1.WriteBytes([]byte{0x1B})
	if _, ok := s1.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("s1 Esc did not close modal")
	}
	for _, s := range []*ptySession{s3, s2, s1} {
		_ = s.WriteBytes([]byte("QUIT\n"))
		if code, err := s.WaitExit(10 * time.Second); err != nil || code != 0 {
			t.Fatalf("session exit = %d (err=%v)", code, err)
		}
	}
}

// Scenario 19: Custom preferences.tui_key (ctrl+g = 0x07) opens modal while default Ctrl+] (0x1D) passes straight to child.
func TestTier4_Scenario19_CustomTUIKeyTriggersModalWhileCtrlRightBracketPassesThrough(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "S19_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\npreferences:\n  tui_key: \"ctrl+g\"\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("S19_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D, '\n'})
	if _, ok := sess.WaitForOutput("ECHO:\x1d", 5*time.Second); !ok {
		t.Errorf("0x1D did not pass through to child:\n%q", sess.Snapshot())
	}
	if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
		t.Errorf("0x1D unexpectedly opened modal")
	}

	_ = sess.WriteBytes([]byte{0x07}) // Ctrl+G opens modal
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("0x07 (ctrl+g) did not open modal")
	}
	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc did not close modal")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}

	log := parseStubLog(t, logFile)
	if !slices.Contains(log.Stdin, "\x1d") {
		t.Errorf("stub log stdin missing forwarded 0x1D: %+v", log.Stdin)
	}
}

// Scenario 20: Full --diagnose + multi-restart lifecycle: 2 hot restarts -> normal exit -> redacted multi-gen report.
func TestTier4_Scenario20_DiagnoseMultiRestartLifecycleAndRedaction(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	secretVal := syntheticSecret("s20-diag")
	seedSopsStore(t, env, "work", "api_tok", secretVal)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "S20_GEN",
		EmitStderr: "s20-stderr-gen",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
credentials:
  api:
    backend: age
    store: work
    key: api_tok
    env: [S20_API_TOK]
    agents: [claude]
default_credentials: [api]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--diagnose", "--profile", "work")
	if _, ok := sess.WaitForOutput("S20_GEN", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	restartOff2 := sess.SnapshotLen()
	if _, serr, code := env.runAideStdin(t, env.Root, key, "session", "apply", "--pid", pidStr, "--with", "k8s", "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("restart #1 failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutputAfter("S20_GEN", restartOff2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}

	restartOff3 := sess.SnapshotLen()
	if _, serr, code := env.runAideStdin(t, env.Root, key, "session", "apply", "--pid", pidStr, "--with", "aws", "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("restart #2 failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutputAfter("S20_GEN", restartOff3, 10*time.Second); !ok {
		t.Fatalf("gen3 did not start")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("final exit = %d (err=%v)", code, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) != 3 {
		t.Fatalf("expected 3 generations, got %d", len(gens))
	}
	if gens[0].PID == gens[1].PID || gens[1].PID == gens[2].PID {
		t.Errorf("expected distinct PIDs across generations: %d, %d, %d", gens[0].PID, gens[1].PID, gens[2].PID)
	}
	if !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("gen2 missing k8s: %q", gens[1].Env["AIDE_CAPS"])
	}
	if !strings.Contains(gens[2].Env["AIDE_CAPS"], "k8s") || !strings.Contains(gens[2].Env["AIDE_CAPS"], "aws") {
		t.Errorf("gen3 missing k8s+aws: %q", gens[2].Env["AIDE_CAPS"])
	}

	hasClear := false
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["clear"] == "1" && verifyOSC7577FrameMAC(f, outerTok) {
			hasClear = true
		}
	}
	if !hasClear {
		t.Errorf("expected signed clear=1 on normal exit")
	}

	sFiles := listSessionFiles(t, env)
	if len(sFiles) != 1 {
		t.Fatalf("expected 1 session file, got %v", sFiles)
	}
	assertFileMode(t, sFiles[0], 0o600)
	if strings.Contains(mustReadFile(t, sFiles[0]), secretVal) {
		t.Errorf("session file leaked secret value")
	}

	reports := findDiagnoseReports(t, env)
	if len(reports) != 1 {
		t.Fatalf("expected 1 diagnose report, got %v", reports)
	}
	assertFileMode(t, reports[0], 0o600)
	body := mustReadFile(t, reports[0])
	if !strings.Contains(body, "s20-stderr-gen") || !strings.Contains(body, "S20_API_TOK") {
		t.Errorf("diagnose report missing telemetry or redacted S20_API_TOK:\n%s", body)
	}
	if strings.Contains(body, secretVal) || strings.Contains(body, outerTok) {
		t.Errorf("diagnose report leaked secret or OSC7577_TOKEN")
	}
}
