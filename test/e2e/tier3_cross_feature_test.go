package e2e_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ============================================================================
// Tier 3: Pairwise Cross-Feature Matrix (40 combinations covering F1-F35)
// ============================================================================

// Pair 01 (F1, F2): Zig build artifacts <-> static CGo linkage & smoke tests.
func TestTier3_Pair_01_F1_F2_ZigBuildScriptAndCGoStaticLinkage(t *testing.T) {
	t.Parallel()
	prefix := filepath.Join(repoRoot, ".cache", "libghostty-vt", runtime.GOOS+"-"+runtime.GOARCH)
	libPath := filepath.Join(prefix, "lib", "libghostty-vt.a")
	if _, err := os.Stat(libPath); err != nil {
		t.Skipf("cached libghostty-vt %q missing; run make libghostty-vt first", libPath)
	}

	mk := mustReadFile(t, filepath.Join(repoRoot, "Makefile"))
	pcWrapper := mustReadFile(t, filepath.Join(repoRoot, "scripts", "pkg-config-libghostty.sh"))
	if !strings.Contains(mk, "CGO_ENABLED=1") || !strings.Contains(mk, "pkg-config-libghostty.sh") || !strings.Contains(pcWrapper, "libghostty-vt.a") {
		t.Fatalf("Makefile / scripts/pkg-config-libghostty.sh missing static libghostty-vt CGo wiring")
	}

	verOut, err := exec.Command("go", "version", "-m", aideBin).CombinedOutput()
	if err != nil {
		t.Fatalf("go version -m %q failed: %v\n%s", aideBin, err, string(verOut))
	}
	if !strings.Contains(string(verOut), "CGO_ENABLED=1") || !strings.Contains(string(verOut), "go.mitchellh.com/libghostty") {
		t.Errorf("aide binary missing CGO_ENABLED=1 or libghostty dep:\n%s", string(verOut))
	}

	switch runtime.GOOS {
	case "darwin":
		out, oerr := exec.Command("otool", "-L", aideBin).CombinedOutput()
		if oerr != nil {
			t.Fatalf("otool -L failed: %v\n%s", oerr, string(out))
		}
		if strings.Contains(string(out), "libghostty") {
			t.Errorf("darwin binary links libghostty dynamically:\n%s", string(out))
		}
	case "linux":
		out, lerr := exec.Command("ldd", aideBin).CombinedOutput()
		if lerr == nil && strings.Contains(string(out), "libghostty") {
			t.Errorf("linux binary links libghostty dynamically:\n%s", string(out))
		}
	default:
	}

	for _, pkg := range []struct {
		dir string
		run string
	}{
		{"./internal/sessionhost", "TestLibGhosttyVTSmoke|TestPTYOpenSmoke"},
		{"./internal/tui", "TestCharmTUISmoke"},
	} {
		cmd := exec.Command("go", "test", pkg.dir, "-run", pkg.run)
		cmd.Dir = repoRoot
		cmd.Env = cgoBuildEnv(os.Environ())
		out, terr := cmd.CombinedOutput()
		if terr != nil || strings.Contains(string(out), "[no tests to run]") {
			t.Errorf("smoke tests %s (%s) failed or ran zero tests: %v\n%s", pkg.dir, pkg.run, terr, string(out))
		}
	}
}

// Pair 02 (F3, F4): Shared pinned Ghostty commit & 4 cross-targets across GoReleaser, release workflow & Nix flake.
func TestTier3_Pair_02_F3_F4_GoReleaserWorkflowAndNixFlakeParity(t *testing.T) {
	t.Parallel()
	script := mustReadFile(t, filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"))
	flake := mustReadFile(t, filepath.Join(repoRoot, "flake.nix"))
	relWF := mustReadFile(t, filepath.Join(repoRoot, ".github", "workflows", "release.yml"))
	doc := parseGoReleaserConfig(t)

	reScript := regexp.MustCompile(`GHOSTTY_COMMIT="([0-9a-f]{40})"`)
	reFlake := regexp.MustCompile(`ghosttyCommit\s*=\s*"([0-9a-f]{40})"`)
	mScript := reScript.FindStringSubmatch(script)
	mFlake := reFlake.FindStringSubmatch(flake)
	if len(mScript) != 2 || len(mFlake) != 2 || mScript[1] != mFlake[1] {
		t.Fatalf("Ghostty commit mismatch between script (%v) and flake.nix (%v)", mScript, mFlake)
	}

	if !strings.Contains(flake, `env.CGO_ENABLED = "1"`) || !strings.Contains(relWF, "macos-26") {
		t.Errorf("expected CGO_ENABLED=1 in flake.nix and macos-26 in release.yml")
	}

	seenTargets := make(map[string]bool)
	for _, b := range doc.Builds {
		envStr := strings.Join(b.Env, "\n")
		if strings.Contains(envStr, "CGO_ENABLED=1") && strings.Contains(envStr, "-DGHOSTTY_STATIC") {
			seenTargets[b.ID] = true
		}
	}
	for _, target := range []string{"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64"} {
		if !seenTargets[target] {
			t.Errorf(".goreleaser.yml missing CGo/static build target %q", target)
		}
	}
}

// Pair 03 (F1, F35, F4): Build pipeline script/Makefile surface <-> README, CONTRIBUTING & DESIGN docs.
func TestTier3_Pair_03_F1_F35_BuildPipelineAndDocsParity(t *testing.T) {
	t.Parallel()
	helpOut, err := exec.Command(filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"), "--help").CombinedOutput()
	if err != nil {
		t.Fatalf("build-libghostty-vt.sh --help failed: %v\n%s", err, string(helpOut))
	}
	mk := mustReadFile(t, filepath.Join(repoRoot, "Makefile"))
	readme := strings.ToLower(mustReadFile(t, filepath.Join(repoRoot, "README.md")))
	contrib := strings.ToLower(mustReadFile(t, filepath.Join(repoRoot, "CONTRIBUTING.md")))
	design := strings.ToLower(mustReadFile(t, filepath.Join(repoRoot, "DESIGN.md")))

	if !strings.Contains(string(helpOut), "--target") || !strings.Contains(mk, "libghostty-vt:") {
		t.Fatalf("script/Makefile missing libghostty-vt target surface")
	}
	allDocs := readme + "\n" + contrib + "\n" + design
	for _, tok := range []string{"zig", "libghostty", "cgo_enabled", "nix develop"} {
		if !strings.Contains(allDocs, tok) {
			t.Errorf("docs (README/CONTRIBUTING/DESIGN) missing build dependency reference %q", tok)
		}
	}
}

// Pair 04 (F5, F34): Custom preferences.tui_key <-> interactive sessionhost vs direct-exec routing.
func TestTier3_Pair_04_F5_F34_CustomTUIKeyInteractiveVsDirectExec(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "CUSTOM_KEY_ROUTE",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProjectConfig(t, repoDir, "preferences:\n  tui_key: \"ctrl+g\"\n")
	env.trustProject(t, repoDir)

	// 1. Interactive PTY intercepts 0x07 (Ctrl+G) and forwards 0x1D (Ctrl+]) to child.
	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CUSTOM_KEY_ROUTE", 10*time.Second); !ok {
		t.Fatalf("interactive session did not start:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte{0x1D, '\n'})
	if _, ok := sess.WaitForOutput("ECHO:\x1d", 5*time.Second); !ok {
		t.Errorf("expected default 0x1D to pass through when tui_key=ctrl+g:\n%q", sess.Snapshot())
	}
	if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
		t.Errorf("0x1D unexpectedly opened modal when tui_key=ctrl+g")
	}

	_ = sess.WriteBytes([]byte{0x07}) // Ctrl+G opens modal
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("0x07 (ctrl+g) did not open modal:\n%q", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc did not exit alt-screen")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("interactive session exit = (%d, %v), want (0, nil)", code, err)
	}

	// 2. --no-session-host on PTY forwards 0x07 straight to child.
	_ = os.Remove(logFile)
	direct := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--no-session-host", "--agent", "claude")
	if _, ok := direct.WaitForOutput("CUSTOM_KEY_ROUTE", 10*time.Second); !ok {
		t.Fatalf("--no-session-host session did not start")
	}
	_ = direct.WriteBytes([]byte{0x07, '\n'})
	if _, ok := direct.WaitForOutput("ECHO:\x07", 5*time.Second); !ok {
		t.Errorf("--no-session-host did not forward 0x07 directly to child")
	}
	if strings.Contains(direct.Snapshot(), "\x1b[?1049h") {
		t.Errorf("--no-session-host opened modal on 0x07")
	}
	_ = direct.WriteBytes([]byte("QUIT\n"))
	if code, err := direct.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("--no-session-host exit = (%d, %v), want (0, nil)", code, err)
	}

	// 3. Invalid preferences.tui_key fails closed on both interactive and piped paths.
	env.writeProjectConfig(t, repoDir, "preferences:\n  tui_key: \"alt+x\"\n")
	env.trustProject(t, repoDir)
	_, stderr, code := env.runAide(t, repoDir, "--no-session-host", "--agent", "claude")
	if code == 0 || !strings.Contains(stderr, "invalid preferences.tui_key") {
		t.Errorf("invalid tui_key should fail closed on direct path; code=%d stderr=%q", code, stderr)
	}
	badPTY := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	badCode, _ := badPTY.WaitExit(10 * time.Second)
	if badCode == 0 {
		t.Errorf("invalid tui_key should fail closed on PTY path, got exit 0")
	}
}

// Pair 05 (F6, F7): --no-session-host bypass <-> PassThrough PTY/VT supervisor (SIGWINCH, ctl/<pid>, hotkey).
func TestTier3_Pair_05_F6_F7_NoSessionHostVsPassThroughPTY(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:          "claude",
		EmitStdout:    "PT_VS_NOHOST",
		KeepAlive:     true,
		EchoStdin:     true,
		ReportWinsize: true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	// With --no-session-host: zero ctl/<pid> and 0x1D forwarded to child.
	noHost := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--no-session-host", "--agent", "claude")
	if _, ok := noHost.WaitForOutput("PT_VS_NOHOST", 10*time.Second); !ok {
		t.Fatalf("--no-session-host failed to start")
	}
	if pids := listCtlPIDs(t, env); len(pids) != 0 {
		t.Errorf("--no-session-host created ctl entries: %v", pids)
	}
	_ = noHost.WriteBytes([]byte{0x1D, '\n'})
	if _, ok := noHost.WaitForOutput("ECHO:\x1d", 5*time.Second); !ok {
		t.Errorf("--no-session-host did not forward 0x1D")
	}
	_ = noHost.WriteBytes([]byte("QUIT\n"))
	_, _ = noHost.WaitExit(10 * time.Second)

	// Without --no-session-host: PassThrough registers ctl/<pid>, forwards SIGWINCH resize, intercepts 0x1D.
	hosted := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := hosted.WaitForOutput("PT_VS_NOHOST", 10*time.Second); !ok {
		t.Fatalf("hosted session failed to start")
	}
	waitForCtlMeta(t, env, hosted.cmd.Process.Pid, 5*time.Second)

	if err := hosted.Resize(41, 117); err != nil {
		t.Fatalf("PTY Resize(41,117): %v", err)
	}
	if !waitForCondition(5*time.Second, func() bool {
		_ = hosted.WriteBytes([]byte("WINSIZE\n"))
		return strings.Contains(hosted.Snapshot(), "WINSIZE:41 117")
	}) {
		t.Errorf("PassThrough did not propagate SIGWINCH 41x117 to child:\n%s", hosted.Snapshot())
	}

	_ = hosted.WriteBytes([]byte{0x1D})
	if _, ok := hosted.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("PassThrough did not open modal on 0x1D")
	}
	_ = hosted.WriteBytes([]byte{0x1B})
	_, _ = hosted.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = hosted.WriteBytes([]byte("QUIT\n"))
	code, err := hosted.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Errorf("hosted exit = %d (err=%v)", code, err)
	}
}

// Pair 06 (F7, F8): Bracketed paste state in PassThrough <-> ModalOpen VT draining & FormatterFormatVT restore.
func TestTier3_Pair_06_F7_F8_BracketedPasteAndModalVTDrainRestore(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	trigFile := filepath.Join(env.Root, "bg.trig")
	doneFile := filepath.Join(env.Root, "bg.done")
	script := fmt.Sprintf(`#!/bin/sh
printf 'PASTE_VT_READY\n'
(
  while [ ! -f %s ]; do sleep 0.05; done
  printf 'DRAINED_DURING_MODAL_1\nDRAINED_DURING_MODAL_2\n'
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
	if _, ok := sess.WaitForOutput("PASTE_VT_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	// Bracketed paste containing 0x1D must pass straight to child, NOT open modal.
	preOff := sess.SnapshotLen()
	_ = sess.SendBracketedPaste([]byte{'a', 0x1D, 'b'})
	_ = sess.WriteBytes([]byte{'\n'})
	if snap, ok := sess.WaitForOutputAfter("ECHO:", preOff, 5*time.Second); !ok || !strings.Contains(snap[preOff:], "ECHO:\x1b[200~a\x1db\x1b[201~") {
		t.Fatalf("bracketed paste did not reach child or lost 0x1D payload:\n%q", snap[preOff:])
	}
	if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
		t.Fatalf("bracketed paste with 0x1D wrongly opened modal")
	}

	// Bare 0x1D enters ModalOpen; emit child VT output while modal is open.
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("bare 0x1D did not open modal")
	}
	if err := os.WriteFile(trigFile, []byte("go"), 0o600); err != nil {
		t.Fatalf("write trigFile: %v", err)
	}
	if !waitForCondition(5*time.Second, func() bool {
		_, err := os.Stat(doneFile)
		return err == nil
	}) {
		t.Fatalf("child background output did not drain while ModalOpen active")
	}

	snapAlt := sess.Snapshot()
	idxAlt := strings.LastIndex(snapAlt, "\x1b[?1049h")
	if idxAlt >= 0 && strings.Contains(snapAlt[idxAlt:], "DRAINED_DURING_MODAL_1") {
		t.Errorf("child PTY leaked to outer stdout while ModalOpen was active")
	}

	// Esc restores VT screen containing lines emitted during ModalOpen.
	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc did not exit alt-screen")
	}
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxExit := strings.LastIndex(snap, "\x1b[?1049l")
		return idxExit >= 0 && strings.Contains(stripANSI(snap[idxExit:]), "DRAINED_DURING_MODAL_2")
	}) {
		t.Errorf("FormatterFormatVT restore missed child lines emitted during modal:\n%s", stripANSI(sess.Snapshot()))
	}

	// Post-Esc bracketed paste still protects 0x1D.
	postOff := sess.SnapshotLen()
	_ = sess.SendBracketedPaste([]byte{'x', 0x1D, 'y'})
	_ = sess.WriteBytes([]byte{'\n'})
	if snap, ok := sess.WaitForOutputAfter("ECHO:", postOff, 5*time.Second); !ok || !strings.Contains(snap[postOff:], "ECHO:\x1b[200~x\x1dy\x1b[201~") {
		t.Errorf("post-Esc bracketed paste did not echo expected payload:\n%q", snap[postOff:])
	}
	if strings.Count(sess.Snapshot(), "\x1b[?1049h") > 1 {
		t.Errorf("post-Esc bracketed paste with 0x1D opened modal")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
}

// Pair 07 (F8, F9): ModalOpen confirm -> Restarting -> repeated generation FD/memfd cleanup.
func TestTier3_Pair_07_F8_F9_ModalConfirmRestartAndFDLeakPrevention(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "MODAL_RST_GEN",
		KeepAlive:  true,
		EchoStdin:  true,
		CheckFD3:   true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("MODAL_RST_GEN", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	caps := []string{"k8s", "aws", "docker"}
	for i, c := range caps {
		wantGen := i + 2
		_, serr, scode := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--with", c)
		if scode != 0 {
			t.Fatalf("stage %s failed (%d): %s", c, scode, serr)
		}
		modalOff := sess.SnapshotLen()
		_ = sess.WriteBytes([]byte{0x1D})
		if _, ok := sess.WaitForOutputAfter("\x1b[?1049h", modalOff, 5*time.Second); !ok {
			t.Fatalf("modal open #%d timed out", i+1)
		}
		enterOff := sess.SnapshotLen()
		_ = sess.WriteBytes([]byte("\r"))
		if !waitForCondition(5*time.Second, func() bool {
			snap := sess.Snapshot()
			if len(snap) <= enterOff {
				return false
			}
			plain := strings.ToLower(stripANSI(snap[enterOff:]))
			return strings.Contains(plain, c) && (strings.Contains(plain, "confirm") || strings.Contains(plain, "y/n") || strings.Contains(plain, "--resume"))
		}) {
			t.Fatalf("confirmation gate #%d did not render:\n%s", i+1, stripANSI(sess.Snapshot()))
		}
		restartOff := sess.SnapshotLen()
		_ = sess.WriteBytes([]byte("y\r"))
		if _, ok := sess.WaitForRestartMarker(restartOff, "MODAL_RST_GEN", 10*time.Second); !ok {
			t.Fatalf("gen%d did not start after modal confirm", wantGen)
		}
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) != 4 {
		t.Fatalf("expected 4 generations across 3 modal restarts, got %d", len(gens))
	}
	if !strings.Contains(gens[3].Env["AIDE_CAPS"], "k8s") || !strings.Contains(gens[3].Env["AIDE_CAPS"], "docker") {
		t.Errorf("gen4 AIDE_CAPS = %q, want k8s + docker", gens[3].Env["AIDE_CAPS"])
	}
	if len(gens[3].OpenFDs) > len(gens[0].OpenFDs) {
		t.Errorf("open FD count grew across restarts: gen1=%v gen4=%v", gens[0].OpenFDs, gens[3].OpenFDs)
	}
}

// Pair 08 (F9, F11): Hot restarts update SessionState -> next-day aide --resume <uuid> restores full overrides.
func TestTier3_Pair_08_F9_F11_HotRestartThenNextDayAideResume(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	roDir := filepath.Join(env.Root, "extra-docs")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatalf("mkdir roDir: %v", err)
	}
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "RST_RES_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--profile", "work")
	if _, ok := sess.WaitForOutput("RST_RES_GEN", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	key := mustReadBridgeKey(t, env)
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)

	if _, serr, code := env.runAideStdin(t, repoDir, key, "session", "apply", "--pid", pidStr, "--with", "k8s", "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("apply #1 failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutputCount("RST_RES_GEN", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	if _, serr, code := env.runAideStdin(t, repoDir, key, "session", "apply", "--pid", pidStr, "--allow-read", roDir, "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("apply #2 failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutputCount("RST_RES_GEN", 3, 10*time.Second); !ok {
		t.Fatalf("gen3 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gensBefore := parseStubLogGenerations(t, logFile)
	if len(gensBefore) != 3 {
		t.Fatalf("expected 3 gens, got %d", len(gensBefore))
	}
	seededSID := argValueAfter(gensBefore[0].Args, "--session-id")

	// Next-day aide --resume <aide_session_id> in a fresh PTY.
	resumed := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--resume", meta.AideSessionID)
	if _, ok := resumed.WaitForOutput("RST_RES_GEN", 10*time.Second); !ok {
		t.Fatalf("resumed session did not start")
	}
	_ = resumed.WriteBytes([]byte("QUIT\n"))
	_, _ = resumed.WaitExit(10 * time.Second)

	gensAfter := parseStubLogGenerations(t, logFile)
	if len(gensAfter) != 4 {
		t.Fatalf("expected 4 total gens after --resume, got %d", len(gensAfter))
	}
	last := gensAfter[3]
	if argValueAfter(last.Args, "--resume") != seededSID {
		t.Errorf("resumed args missing --resume %q: %v", seededSID, last.Args)
	}
	if last.Env["AIDE_PROFILE"] != "work" || !strings.Contains(last.Env["AIDE_CAPS"], "k8s") {
		t.Errorf("resumed env lost profile/caps: profile=%q caps=%q", last.Env["AIDE_PROFILE"], last.Env["AIDE_CAPS"])
	}
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	st := readSessionState(t, files[0])
	if !slices.Contains(st.ExtraReadable, roDir) {
		t.Errorf("session state lost ExtraReadable %q: %+v", roDir, st.ExtraReadable)
	}
}

// Pair 09 (F10, F12): Zero-secret sessions/<uuid>.json (0600, SOPS refs) <-> diverse ResumeSpec harnesses.
func TestTier3_Pair_09_F10_F12_ZeroSecretSessionFileAndMultiHarnessResume(t *testing.T) {
	t.Parallel()
	cases := []struct {
		harness string
		wantArg string
	}{
		{"codex", "resume"},
		{"pi", "--session"},
		{"omp", "--resume="},
		{"agy", "--conversation"},
	}

	for _, tc := range cases {
		t.Run(tc.harness, func(t *testing.T) {
			t.Parallel()
			env := newE2EEnv(t)
			secretVal := syntheticSecret("pair09-" + tc.harness)
			seedSopsStore(t, env, "work", "api_tok", secretVal)
			logFile := filepath.Join(env.Root, tc.harness+".log")
			env.installStub(t, stubSpec{
				Name:            tc.harness,
				LogFile:         logFile,
				EmitStdout:      "S09_READY",
				UseEnvToken7577: "sid-p09-" + tc.harness,
			})
			env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
			env.writeGlobalConfig(t, fmt.Sprintf("default_profile: work\nagents:\n  %s:\n    binary: %s\n", tc.harness, tc.harness))
			env.writeProfile(t, "default", fmt.Sprintf("agent: %s\nsandbox: false\n", tc.harness))
			env.writeProfile(t, "work", fmt.Sprintf(`agent: %s
sandbox: false
credentials:
  tok:
    backend: age
    store: work
    key: api_tok
    env: [PAIR09_API_KEY]
    agents: [%s]
default_credentials: [tok]
`, tc.harness, tc.harness))

			sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", tc.harness)
			if _, ok := sess.WaitForOutput("S09_READY", 10*time.Second); !ok {
				t.Fatalf("%s gen1 failed to start", tc.harness)
			}
			_, _ = sess.WaitExit(10 * time.Second)

			files := listSessionFiles(t, env)
			if len(files) != 1 {
				t.Fatalf("expected 1 session file, got %v", files)
			}
			assertFileMode(t, filepath.Dir(files[0]), 0o700)
			assertFileMode(t, files[0], 0o600)
			raw := mustReadFile(t, files[0])
			if strings.Contains(raw, secretVal) {
				t.Fatalf("session file %q leaked plaintext SOPS secret!", files[0])
			}
			st := readSessionState(t, files[0])

			// Resume via aide --resume <aide_session_id> and verify SOPS re-decryption + ResumeSpec args.
			_ = os.Remove(logFile)
			res := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--resume", st.AideSessionID)
			_, _ = res.WaitExit(10 * time.Second)

			rlog := parseStubLog(t, logFile)
			if rlog.Env["PAIR09_API_KEY"] != secretVal {
				t.Errorf("%s resumed env PAIR09_API_KEY = %q, want decrypted secret", tc.harness, rlog.Env["PAIR09_API_KEY"])
			}
			joined := strings.Join(rlog.Args, " ")
			if !strings.Contains(joined, tc.wantArg) || !strings.Contains(joined, "sid-p09-"+tc.harness) {
				t.Errorf("%s resumed args = %q, want %q and sid-p09-%s", tc.harness, joined, tc.wantArg, tc.harness)
			}
		})
	}
}

// Pair 10 (F11, F13): aide hook session-track updates SessionState.HarnessSessionID for subsequent aide --resume.
func TestTier3_Pair_10_F11_F13_HookSessionTrackUpdatesIDForAideResume(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	script := fmt.Sprintf(`#!/bin/sh
{
  printf 'PID=%%s\n' "$$"
  i=0
  for a in "$@"; do printf 'ARG_%%d=%%s\n' "$i" "$a"; i=$((i+1)); done
} >> %s
printf 'HOOK_RES_READY\n'
while IFS= read -r line; do
  if [ "$line" = "FORK" ]; then
    printf '{"session_id":"sid-fork-999"}' | %s hook session-track
    printf 'FORK_TRACKED\n'
  fi
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(logFile), shellQuote(aideBin))
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("HOOK_RES_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte("FORK\n"))
	if _, ok := sess.WaitForOutput("FORK_TRACKED", 5*time.Second); !ok {
		t.Fatalf("hook session-track did not complete")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	_ = os.Remove(logFile)
	_, stderr, code := env.runAide(t, env.Root, "--resume", meta.AideSessionID)
	if code != 0 {
		t.Fatalf("aide --resume %s failed (%d): %s", meta.AideSessionID, code, stderr)
	}
	rlog := parseStubLog(t, logFile)
	if got := argValueAfter(rlog.Args, "--resume"); got != "sid-fork-999" {
		t.Errorf("aide --resume used %q, want sid-fork-999 (args=%v)", got, rlog.Args)
	}
}

// Pair 11 (F12, F13): StripConflictingArgs preserves flags while stripping initial prompt on hook-tracked restart.
func TestTier3_Pair_11_F12_F13_ArgStrippingWithHookTrackedID(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	script := fmt.Sprintf(`#!/bin/sh
{
  printf 'PID=%%s\n' "$$"
  i=0
  for a in "$@"; do printf 'ARG_%%d=%%s\n' "$i" "$a"; i=$((i+1)); done
} >> %s
printf 'STRIP_HOOK_GEN\n'
printf '{"session_id":"sid-after-clear"}' | %s hook session-track
printf 'HOOK_DONE\n'
while IFS= read -r line; do
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(logFile), shellQuote(aideBin))
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80,
		"--agent", "claude", "--", "--model", "opus", "--verbose", "initial prompt")
	if _, ok := sess.WaitForOutput("HOOK_DONE", 10*time.Second); !ok {
		t.Fatalf("gen1 did not finish hook")
	}
	key := mustReadBridgeKey(t, env)
	if _, serr, code := env.runAideStdin(t, env.Root, key, "restart", "--pid", strconv.Itoa(sess.cmd.Process.Pid), "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("restart failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutputCount("STRIP_HOOK_GEN", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 {
		t.Fatalf("expected 2 gens, got %d", len(gens))
	}
	g2 := strings.Join(gens[1].Args, " ")
	if !strings.Contains(g2, "--model opus") || !strings.Contains(g2, "--verbose") {
		t.Errorf("gen2 lost preserved flags: %v", gens[1].Args)
	}
	if argValueAfter(gens[1].Args, "--resume") != "sid-after-clear" {
		t.Errorf("gen2 missing --resume sid-after-clear: %v", gens[1].Args)
	}
	if slices.Contains(gens[1].Args, "initial prompt") {
		t.Errorf("gen2 failed to strip initial positional prompt: %v", gens[1].Args)
	}
}

// Pair 12 (F14, F15): Child innerToken tap + forged strip <-> signed outer OSC 7577 + clear=1 gating.
func TestTier3_Pair_12_F14_F15_ChildInnerTokenTapAndOuterOSC7577Clear1(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	logFile := filepath.Join(env.Root, "pi.log")
	env.installStub(t, stubSpec{
		Name:            "pi",
		LogFile:         logFile,
		UseEnvToken7577: "valid-inner-sid-12",
		EmitOSC7577Body: "pid=9:time=1700000000:argv=cGk=,--session,Zm9yZ2VkLXNpZC0xMg==:mac=deadbeefdeadbeef",
		EmitStdout:      "OSC_PAIR12_DONE",
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  pi:\n    binary: pi\n")
	env.writeProfile(t, "default", "agent: pi\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "pi")
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("pi session exited %d (err=%v)", code, err)
	}
	snap := sess.Snapshot()
	if strings.Contains(snap, "valid-inner-sid-12") || strings.Contains(snap, "Zm9yZ2VkLXNpZC0xMg==") {
		t.Errorf("child OSC 7577 sequences leaked to outer PTY:\n%q", snap)
	}

	log := parseStubLog(t, logFile)
	if log.Env["OSC7577_TOKEN"] == "" || log.Env["OSC7577_TOKEN"] == outerTok {
		t.Errorf("child OSC7577_TOKEN = %q, expected fresh innerToken != outerTok", log.Env["OSC7577_TOKEN"])
	}

	frames := parseOSCFrames([]byte(snap))
	var validStart, validClear bool
	for _, f := range frames {
		if f.Code != "7577" {
			continue
		}
		if !verifyOSC7577FrameMAC(f, outerTok) {
			t.Errorf("outer OSC 7577 frame failed MAC verification with outerToken: %+v", f)
		}
		if f.Fields["clear"] == "1" {
			validClear = true
		} else if f.Fields["argv"] != "" {
			validStart = true
		}
	}
	if !validStart || !validClear {
		t.Errorf("expected signed start & clear=1 outer OSC 7577 frames (start=%v clear=%v)", validStart, validClear)
	}

	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	st := readSessionState(t, files[0])
	if st.HarnessSessionID != "valid-inner-sid-12" {
		t.Errorf("session HarnessSessionID = %q, want valid-inner-sid-12", st.HarnessSessionID)
	}
}

// Pair 13 (F9, F14): Hot restart rotates innerToken so stale Gen1 innerToken is rejected in Gen2.
func TestTier3_Pair_13_F9_F14_HotRestartRotatesInnerToken(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	logFile := filepath.Join(env.Root, "pi.log")
	tok1File := filepath.Join(env.Root, "tok1.txt")

	bProg := base64.StdEncoding.EncodeToString([]byte("pi"))
	bFlag := base64.StdEncoding.EncodeToString([]byte("--session"))
	bStale := base64.StdEncoding.EncodeToString([]byte("stale-sid-from-gen1"))
	bFresh := base64.StdEncoding.EncodeToString([]byte("fresh-sid-from-gen2"))

	script := fmt.Sprintf(`#!/bin/sh
sha256_mac() {
  if command -v openssl >/dev/null 2>&1; then
    printf '%%s:%%s' "$1" "$2" | openssl dgst -sha256 -r | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    printf '%%s:%%s' "$1" "$2" | shasum -a 256 | awk '{print $1}'
  elif command -v sha256sum >/dev/null 2>&1; then
    printf '%%s:%%s' "$1" "$2" | sha256sum | awk '{print $1}'
  fi
}
{
  printf 'PID=%%s\n' "$$"
  printf 'ENV:OSC7577_TOKEN=%%s\n' "$OSC7577_TOKEN"
} >> %s
if [ ! -f %s ]; then
  printf '%%s' "$OSC7577_TOKEN" > %s
  printf 'GEN1_TOK\n'
else
  stale_tok=$(cat %s)
  ts=$(date +%%s)
  b1="pid=$$:time=$ts:argv=%s,%s,%s"
  m1=$(sha256_mac "$b1" "$stale_tok")
  printf '\033]7577;%%s:mac=%%s\033\\' "$b1" "$m1"
  b2="pid=$$:time=$ts:argv=%s,%s,%s"
  m2=$(sha256_mac "$b2" "$OSC7577_TOKEN")
  printf '\033]7577;%%s:mac=%%s\033\\' "$b2" "$m2"
  printf 'GEN2_TOK\n'
fi
while IFS= read -r line; do
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(logFile), shellQuote(tok1File), shellQuote(tok1File), shellQuote(tok1File),
		bProg, bFlag, bStale, bProg, bFlag, bFresh)
	if err := os.WriteFile(filepath.Join(env.BinDir, "pi"), []byte(script), 0o755); err != nil {
		t.Fatalf("write pi script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  pi:\n    binary: pi\n")
	env.writeProfile(t, "default", "agent: pi\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "pi")
	if _, ok := sess.WaitForOutput("GEN1_TOK", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	if _, serr, code := env.runAideStdin(t, env.Root, key, "restart", "--pid", strconv.Itoa(sess.cmd.Process.Pid), "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("restart failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutput("GEN2_TOK", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	if !waitForCondition(5*time.Second, func() bool {
		files := listSessionFiles(t, env)
		return len(files) == 1 && readSessionState(t, files[0]).HarnessSessionID == "fresh-sid-from-gen2"
	}) {
		t.Errorf("session state did not update to fresh-sid-from-gen2")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || gens[0].Env["OSC7577_TOKEN"] == gens[1].Env["OSC7577_TOKEN"] {
		t.Errorf("innerToken did not rotate across restart: %+v", gens)
	}
	if strings.Contains(sess.Snapshot(), "stale-sid-from-gen1") || strings.Contains(sess.Snapshot(), "fresh-sid-from-gen2") {
		t.Errorf("child OSC 7577 sequences leaked to stdout")
	}
}

// Pair 14 (F9, F15): Hot restart child exit never emits clear=1; only final normal user exit emits clear=1.
func TestTier3_Pair_14_F9_F15_HotRestartNeverEmitsClear1UntilFinalExit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "CLEAR_GATE_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CLEAR_GATE_GEN", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	if _, serr, code := env.runAideStdin(t, env.Root, key, "session", "apply", "--pid", strconv.Itoa(sess.cmd.Process.Pid), "--with", "k8s", "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("apply failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutputCount("CLEAR_GATE_GEN", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}

	// Before final exit, zero clear=1 frames may exist, and >=2 non-clear 7577 frames exist.
	midFrames := parseOSCFrames([]byte(sess.Snapshot()))
	nonClearMid := 0
	for _, f := range midFrames {
		if f.Code == "7577" {
			if f.Fields["clear"] == "1" {
				t.Fatalf("hot restart emitted premature clear=1: %+v", f)
			}
			nonClearMid++
		}
	}
	if nonClearMid < 2 {
		t.Errorf("expected >= 2 non-clear outer 7577 frames across restart, got %d", nonClearMid)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("final exit = %d (err=%v)", code, err)
	}
	hasClear := false
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["clear"] == "1" && verifyOSC7577FrameMAC(f, outerTok) {
			hasClear = true
		}
	}
	if !hasClear {
		t.Errorf("expected signed clear=1 on final normal user exit")
	}
}

// Pair 15 (F16, F23): aide session stage --open-tui / discard <-> OSC 7501 blocked/clear & modal state.
func TestTier3_Pair_15_F16_F23_SessionStageOpenTUIAndDiscardOSC7501(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "S7501_CLI", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("S7501_CLI", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	stageOff := sess.SnapshotLen()
	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--with", "k8s", "--open-tui"); code != 0 {
		t.Fatalf("stage --open-tui failed (%d): %s", code, serr)
	}
	if snap, ok := sess.WaitForOutputAfter("state=blocked", stageOff, 5*time.Second); !ok {
		t.Fatalf("missing OSC 7501 state=blocked")
	} else {
		hasBlocked7501 := false
		for _, f := range parseOSCFrames([]byte(snap[stageOff:])) {
			if f.Code == "7501" && f.Fields["state"] == "blocked" {
				hasBlocked7501 = true
				break
			}
		}
		if !hasBlocked7501 {
			t.Fatalf("expected parsed OSC 7501 state=blocked frame after stage")
		}
	}
	if _, ok := sess.WaitForOutputAfter("\x1b[?1049h", stageOff, 5*time.Second); !ok {
		t.Fatalf("modal did not open on --open-tui")
	}

	escOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte{0x1B}) // Esc keeps staged changes
	if _, ok := sess.WaitForOutputAfter("\x1b[?1049l", escOff, 5*time.Second); !ok {
		t.Fatalf("Esc did not close modal")
	}

	inspOut, _, icode := env.runAide(t, env.Root, "session", "inspect", "--pid", pidStr, "--format", "json")
	if icode != 0 {
		t.Fatalf("session inspect failed (%d): %s", icode, inspOut)
	}
	var insp struct {
		Staged struct {
			WithCaps []string `json:"with_caps"`
		} `json:"staged"`
	}
	if jerr := json.Unmarshal([]byte(inspOut), &insp); jerr != nil {
		t.Fatalf("unmarshal inspect JSON: %v\nraw=%s", jerr, inspOut)
	}
	if !slices.Contains(insp.Staged.WithCaps, "k8s") {
		t.Errorf("staged k8s lost after Esc: staged.with_caps=%v out=%s", insp.Staged.WithCaps, inspOut)
	}

	discardOff := sess.SnapshotLen()
	if _, derr, dcode := env.runAide(t, env.Root, "session", "discard", "--pid", pidStr); dcode != 0 {
		t.Fatalf("session discard failed (%d): %s", dcode, derr)
	}
	if snap, ok := sess.WaitForOutputAfter("state=clear", discardOff, 5*time.Second); !ok {
		t.Errorf("missing OSC 7501 state=clear after discard")
	} else {
		hasClear7501 := false
		for _, f := range parseOSCFrames([]byte(snap[discardOff:])) {
			if f.Code == "7501" && f.Fields["state"] == "clear" {
				hasClear7501 = true
				break
			}
		}
		if !hasClear7501 {
			t.Errorf("expected parsed OSC 7501 state=clear frame after discard")
		}
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
}

// Pair 16 (F17, F18): Unguarding multiplexer (default) preserves aide-control (always).
func TestTier3_Pair_16_F17_F18_AideControlPersistsWhenMultiplexerUnguarded(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	_, herdrSock, _ := muxIsolationPaths(t, env)
	createUnixListener(t, herdrSock)

	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	aideYAML := env.writeProjectConfig(t, repoDir, "capabilities: []\n")
	env.trustProject(t, repoDir)

	_ = os.MkdirAll(env.stateDir(), 0o700)
	bridgeKey := filepath.Join(env.stateDir(), "ui-bridge.key")
	_ = os.WriteFile(bridgeKey, []byte("probe-key"), 0o600)
	_ = os.MkdirAll(filepath.Join(env.stateDir(), "sessions"), 0o700)
	sessProbe := filepath.Join(env.stateDir(), "sessions", "tamper.json")
	_ = os.MkdirAll(filepath.Join(env.configDir(), "secrets"), 0o700)
	secProbe := filepath.Join(env.configDir(), "secrets", "work.enc.yaml")
	_ = os.WriteFile(secProbe, []byte("enc"), 0o600)
	_ = os.MkdirAll(env.dataDir(), 0o700)
	dataProbe := filepath.Join(env.dataDir(), "tamper")

	env.installStub(t, stubSpec{
		Name:            "claude",
		ProbeSockets:    []string{herdrSock},
		ProbeReadPaths:  []string{bridgeKey, secProbe},
		ProbeWritePaths: []string{bridgeKey, sessProbe, secProbe, dataProbe, aideYAML},
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox:\n  unguard:\n    - multiplexer\n")

	backend := sandboxBackend(t, env, repoDir)
	stdout, stderr, code := env.runAide(t, repoDir, "--agent", "claude")
	if code != 0 {
		t.Fatalf("launch failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "SOCK_OK:"+herdrSock) {
		t.Errorf("unguard: [multiplexer] should allow herdr socket; stdout:\n%s", stdout)
	}
	wants := []string{
		"READ_ERR:" + bridgeKey,
		"READ_ERR:" + secProbe,
		"WRITE_ERR:" + bridgeKey,
		"WRITE_ERR:" + sessProbe,
		"WRITE_ERR:" + secProbe,
		"WRITE_ERR:" + dataProbe,
	}
	if backend != "landlock" {
		wants = append(wants, "WRITE_ERR:"+aideYAML)
	}
	for _, want := range wants {
		if !strings.Contains(stdout, want) {
			t.Errorf("aide-control failed to enforce %q when multiplexer unguarded:\n%s", want, stdout)
		}
	}
	if backend == "landlock" {
		_, _, tamperCode := env.runAide(t, repoDir, "--agent", "claude")
		if tamperCode == 0 {
			t.Errorf("tampered .aide.yaml was not rejected by trust verification")
		}
	}
}

// Pair 17 (F17, F21): Defense-in-depth between OS sandbox aide-control and kernel peer-PID 403 rejection.
func TestTier3_Pair_17_F17_F21_AideControlAndPeerPID403DefenseInDepth(t *testing.T) {
	t.Parallel()

	t.Run("OS_Sandbox_Blocks_State_And_Socket", func(t *testing.T) {
		t.Parallel()
		requireLiveSandbox(t)
		env := newE2EEnv(t)
		_ = os.MkdirAll(env.stateDir(), 0o700)
		fakeSock := filepath.Join(env.stateDir(), "ctl", "1234", "api.sock")
		createUnixListener(t, fakeSock)
		env.installStub(t, stubSpec{
			Name:            "claude",
			ProbeSockets:    []string{fakeSock},
			ProbeWritePaths: []string{filepath.Join(env.stateDir(), "ui-bridge.key")},
			ProbeDeniedDirs: []string{filepath.Dir(fakeSock)},
		})
		env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\n")
		proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

		show := sandboxShowData(t, env, proj)
		stdout, stderr, code := env.runAide(t, proj, "--agent", "claude")
		if code != 0 {
			t.Fatalf("launch failed (%d): %s", code, stderr)
		}
		if !strings.Contains(stdout, "WRITE_ERR:") || !strings.Contains(stdout, "DIR_ERR:"+filepath.Dir(fakeSock)) {
			t.Errorf("OS sandbox did not block stateDir/ctl dir:\n%s", stdout)
		}
		if show.Backend != "landlock" {
			if !strings.Contains(stdout, "SOCK_ERR:"+fakeSock) {
				t.Errorf("OS sandbox did not block api.sock:\n%s", stdout)
			}
		} else {
			assertPathDeniedInShow(t, show, fakeSock)
		}
	})

	t.Run("Kernel_PeerPID_403_Without_Sandbox", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		curlBin := requireTool(t, "curl")
		outFile := filepath.Join(env.Root, "ancestry-res.txt")
		script := fmt.Sprintf(`#!/bin/sh
printf 'P17_ALIVE\n'
while IFS= read -r line; do
  if [ "$line" = "PROBE" ]; then
    sock=$(ls %s/*/api.sock 2>/dev/null | head -n1)
    c1=$(%s -s -o /dev/null -w '%%{http_code}' --unix-socket "$sock" http://aide.local/v1/inspect || true)
    c2=$(sh -c 'sh -c "%s -s -o /dev/null -w %%{http_code} --unix-socket \"$1\" http://aide.local/v1/inspect" _ "$1"' _ "$sock")
    printf 'DIRECT=%%s GC=%%s\n' "$c1" "$c2" > %s
    printf 'P17_PROBED\n'
  fi
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(filepath.Join(env.stateDir(), "ctl")), shellQuote(curlBin), curlBin, shellQuote(outFile))
		if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
			t.Fatalf("write stub: %v", err)
		}
		env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

		sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
		if _, ok := sess.WaitForOutput("P17_ALIVE", 10*time.Second); !ok {
			t.Fatalf("child did not start")
		}
		waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
		_ = sess.WriteBytes([]byte("PROBE\n"))
		if _, ok := sess.WaitForOutput("P17_PROBED", 5*time.Second); !ok {
			t.Fatalf("probe did not complete")
		}
		_ = sess.WriteBytes([]byte("QUIT\n"))
		_, _ = sess.WaitExit(10 * time.Second)

		if got := strings.TrimSpace(mustReadFile(t, outFile)); got != "DIRECT=403 GC=403" {
			t.Errorf("peer-PID ancestry rejection = %q, want DIRECT=403 GC=403", got)
		}
	})
}

// Pair 18 (F18, F19): Enabling one mux cap (--with tmux) unlocks only tmux socket/env; 5 others stay blocked/scrubbed.
func TestTier3_Pair_18_F18_F19_SingleMuxCapUnlocksOneWhileFiveStayBlockedAndScrubbed(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	setAllMuxEnvVars(env)
	tmuxDir, herdrSock, rexSock := muxIsolationPaths(t, env)
	tmuxSock := filepath.Join(tmuxDir, fmt.Sprintf("tmux-%d", os.Getuid()), "default")
	env.ExtraEnv["TMUX"] = tmuxSock + ",10,0"

	sockRoot := shortTempDir(t)
	wezSock := filepath.Join(sockRoot, "wezterm", "sock")
	zelSock := filepath.Join(sockRoot, "zellij", "z.sock")
	kitSock := filepath.Join(sockRoot, "kitty", "k.sock")
	env.ExtraEnv["WEZTERM_UNIX_SOCKET"] = wezSock
	env.ExtraEnv["ZELLIJ_SOCKET_DIR"] = filepath.Dir(zelSock)
	env.ExtraEnv["KITTY_LISTEN_ON"] = "unix:" + kitSock

	for _, s := range []string{tmuxSock, herdrSock, rexSock, wezSock, zelSock, kitSock} {
		createUnixListener(t, s)
	}
	logFile := filepath.Join(env.TmpDir, "claude.log")
	env.installStub(t, stubSpec{
		Name:            "claude",
		LogFile:         logFile,
		ProbeSockets:    []string{tmuxSock, herdrSock, rexSock, wezSock, zelSock, kitSock},
		ProbeDeniedDirs: []string{filepath.Dir(zelSock)},
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	show := sandboxShowData(t, env, proj, "--with", "tmux")
	stdout, stderr, code := env.runAide(t, proj, "--with", "tmux", "--agent", "claude")
	if code != 0 {
		t.Fatalf("--with tmux failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "SOCK_OK:"+tmuxSock) {
		t.Errorf("--with tmux did not unlock tmux socket:\n%s", stdout)
	}
	assertPathWritableInShow(t, show, tmuxSock)
	for _, blocked := range []string{herdrSock, rexSock, wezSock, zelSock, kitSock} {
		if show.Backend != "landlock" {
			if !strings.Contains(stdout, "SOCK_ERR:"+blocked) {
				t.Errorf("--with tmux leaked access to other mux socket %q:\n%s", blocked, stdout)
			}
		} else {
			assertPathDeniedInShow(t, show, blocked)
		}
	}
	if !strings.Contains(stdout, "DIR_ERR:"+filepath.Dir(zelSock)) {
		t.Errorf("--with tmux leaked zellij socket dir:\n%s", stdout)
	}
	log := parseStubLog(t, logFile)
	if log.Env["TMUX_PANE"] != "%3" {
		t.Errorf("TMUX_PANE = %q, want %%3", log.Env["TMUX_PANE"])
	}
	for _, scrubbed := range []string{"REX_BLOCK", "HERDR_PANE_ID", "WEZTERM_PANE", "ZELLIJ_PANE_ID", "KITTY_WINDOW_ID"} {
		if v, ok := log.Env[scrubbed]; ok {
			t.Errorf("unrelated mux env %s=%q leaked with --with tmux", scrubbed, v)
		}
	}
	if !strings.Contains(strings.ToLower(stderr), "tmux") {
		t.Errorf("expected tmux composition warning on stderr, got %q", stderr)
	}

	// Verify bivouac + herdr composition check does not error or break guard list.
	_, werr, wcode := env.runAide(t, proj, "--with", "bivouac", "--with", "herdr", "--agent", "claude")
	if wcode != 0 {
		t.Fatalf("--with bivouac --with herdr failed (%d): %s", wcode, werr)
	}
}

// Pair 19 (F19, F9): Hot restart applying --with rex restores host-captured REX_BLOCK & REX_SERVER into Gen2.
func TestTier3_Pair_19_F19_F9_HotRestartWithMuxCapRestoresScrubbedMuxEnv(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, _, rexSock := muxIsolationPaths(t, env)
	env.ExtraEnv["REX_BLOCK"] = "block:pair19-rex"
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "MUX_RST_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("MUX_RST_GEN", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	if _, serr, code := env.runAideStdin(t, env.Root, key, "session", "apply", "--pid", strconv.Itoa(sess.cmd.Process.Pid), "--with", "rex", "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("apply --with rex failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutputCount("MUX_RST_GEN", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 {
		t.Fatalf("expected 2 gens, got %d", len(gens))
	}
	if _, ok := gens[0].Env["REX_BLOCK"]; ok {
		t.Errorf("gen1 leaked REX_BLOCK before --with rex")
	}
	if gens[1].Env["REX_BLOCK"] != "block:pair19-rex" || gens[1].Env["REX_SERVER"] != "unix://"+rexSock {
		t.Errorf("gen2 did not restore REX_BLOCK/REX_SERVER: %+v", gens[1].Env)
	}
}

// Pair 20 (F20, F26): Concurrent multi-mux meta.json discovery <-> --pane targeting & ambiguity error.
func TestTier3_Pair_20_F20_F26_ConcurrentMultiMuxMetaDiscoveryAndTargeting(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "CONC_MUX", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	env.ExtraEnv["TMUX_PANE"] = "%10"
	env.ExtraEnv["KITTY_WINDOW_ID"] = "1"
	s1 := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := s1.WaitForOutput("CONC_MUX", 10*time.Second); !ok {
		t.Fatalf("s1 did not start")
	}
	waitForCtlMeta(t, env, s1.cmd.Process.Pid, 5*time.Second)

	delete(env.ExtraEnv, "TMUX_PANE")
	delete(env.ExtraEnv, "KITTY_WINDOW_ID")
	env.ExtraEnv["WEZTERM_PANE"] = "20"
	env.ExtraEnv["ZELLIJ_PANE_ID"] = "terminal_2"
	env.ExtraEnv["HERDR_PANE_ID"] = "hp-2"
	s2 := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := s2.WaitForOutputCount("CONC_MUX", 1, 10*time.Second); !ok {
		t.Fatalf("s2 did not start")
	}
	waitForCtlMeta(t, env, s2.cmd.Process.Pid, 5*time.Second)

	p1, p2 := strconv.Itoa(s1.cmd.Process.Pid), strconv.Itoa(s2.cmd.Process.Pid)
	_, ambErr, ambCode := env.runAide(t, repoDir, "session", "inspect")
	if ambCode == 0 || !strings.Contains(ambErr, p1) || !strings.Contains(ambErr, p2) {
		t.Errorf("untargeted inspect should fail with ambiguity listing %s and %s; code=%d err=%q", p1, p2, ambCode, ambErr)
	}

	for _, tc := range []struct {
		pane    string
		wantPID string
	}{
		{"%10", p1},
		{"1", p1},
		{"20", p2},
		{"terminal_2", p2},
		{"hp-2", p2},
	} {
		out, errOut, code := env.runAide(t, env.Root, "session", "inspect", "--pane", tc.pane, "--format", "json")
		if code != 0 {
			t.Errorf("--pane %s inspect failed; code=%d err=%q out=%s", tc.pane, code, errOut, out)
			continue
		}
		var insp struct {
			Meta ctlMeta `json:"meta"`
		}
		if jerr := json.Unmarshal([]byte(out), &insp); jerr != nil {
			t.Errorf("--pane %s unmarshal inspect JSON failed: %v\nout=%s", tc.pane, jerr, out)
			continue
		}
		if strconv.Itoa(insp.Meta.PID) != tc.wantPID {
			t.Errorf("--pane %s meta.pid = %d, want %s", tc.pane, insp.Meta.PID, tc.wantPID)
		}
	}

	_ = s1.WriteBytes([]byte("QUIT\n"))
	_ = s2.WriteBytes([]byte("QUIT\n"))
	if code, err := s1.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("s1 WaitExit = (%d, %v), want (0, nil)", code, err)
	}
	if code, err := s2.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("s2 WaitExit = (%d, %v), want (0, nil)", code, err)
	}
}

// Pair 21 (F20, F23): Dead PID & reused-PID start_time pruning <-> session list / inspect --cwd.
func TestTier3_Pair_21_F20_F23_DeadAndReusedPIDPruningWithInspectCWD(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "PRUNE_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	// Seed dead PID and reused live self-PID with ancient start_time=1.
	for _, seed := range []int{999991, os.Getpid()} {
		d := filepath.Join(env.stateDir(), "ctl", strconv.Itoa(seed))
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %q: %v", d, err)
		}
		meta := fmt.Sprintf(`{"schema_version":1,"pid":%d,"start_time":1,"aide_session_id":"stale-%d","harness":"claude","cwd":%q}`, seed, seed, repoDir)
		if err := os.WriteFile(filepath.Join(d, "meta.json"), []byte(meta), 0o600); err != nil {
			t.Fatalf("write stale meta: %v", err)
		}
	}

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("PRUNE_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	listOut, listErr, listCode := env.runAide(t, env.Root, "session", "list", "--format", "json")
	if listCode != 0 {
		t.Fatalf("session list failed (%d): %s", listCode, listErr)
	}
	var items []ctlMeta
	if err := json.Unmarshal([]byte(listOut), &items); err != nil {
		t.Fatalf("unmarshal session list: %v", err)
	}
	if len(items) != 1 || items[0].PID != sess.cmd.Process.Pid {
		t.Errorf("expected only live PID %d after pruning, got %+v", sess.cmd.Process.Pid, items)
	}
	if _, err := os.Stat(filepath.Join(env.stateDir(), "ctl", "999991")); !os.IsNotExist(err) {
		t.Errorf("dead PID ctl/999991 was not pruned")
	}

	inspOut, inspErr, inspCode := env.runAide(t, repoDir, "session", "inspect", "--format", "json")
	if inspCode != 0 || !strings.Contains(inspOut, strconv.Itoa(sess.cmd.Process.Pid)) {
		t.Errorf("CWD inspect failed after pruning (%d, err=%s): %s", inspCode, inspErr, inspOut)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
}

// Pair 22 (F21, F22): Sibling api.sock GET /v1/inspect (200) <-> POST /v1/apply HMAC validation.
func TestTier3_Pair_22_F21_F22_APISockSiblingInspect200AndApplyHMACProof(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "API_HMAC_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("API_HMAC_GEN", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	st, body, err := unixHTTPDo(meta.Socket, "GET", "/v1/inspect", nil, nil)
	if err != nil || st != 200 || !strings.Contains(string(body), "claude") {
		t.Fatalf("sibling GET /v1/inspect = (%d, %v): %s", st, err, string(body))
	}

	csBytes := []byte(`{"with_caps":["k8s"],"scope":"session"}`)
	key := mustReadBridgeKey(t, env)
	csHash := sha256Hex(csBytes)

	// Missing HMAC, wrong PID, and wrong body hash must all fail without restarting.
	for _, badHdr := range []map[string]string{
		nil,
		{"X-Aide-HMAC": computeBridgeHMAC(key, meta.PID+1, csHash)},
		{"X-Aide-HMAC": computeBridgeHMAC(key, meta.PID, sha256Hex([]byte(`{}`)))},
	} {
		code, _, herr := unixHTTPDo(meta.Socket, "POST", "/v1/apply", csBytes, badHdr)
		if herr == nil && code >= 200 && code < 300 {
			t.Errorf("invalid HMAC %v unexpectedly returned %d", badHdr, code)
		}
	}

	// Valid HMAC succeeds and restarts child.
	validSig := computeBridgeHMAC(key, meta.PID, csHash)
	okCode, okBody, okErr := unixHTTPDo(meta.Socket, "POST", "/v1/apply", csBytes, map[string]string{
		"X-Aide-HMAC": validSig,
	})
	if okErr != nil || okCode != 200 {
		t.Fatalf("valid POST /v1/apply = (%d, %v): %s", okCode, okErr, string(okBody))
	}
	if _, ok := sess.WaitForOutputCount("API_HMAC_GEN", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start after valid HMAC apply")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("expected gen2 with k8s, got %+v", gens)
	}
}

// Pair 23 (F22, F24): aide restart & --restart flags enforce bridge proof (exit 78 non-TTY, [y/N], --ui-bridge-stdin).
func TestTier3_Pair_23_F22_F24_RestartFlagsEnforceBridgeProofAndExit78(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.runGit(t, repoDir, "remote", "add", "origin", "https://github.com/acme/repo.git")
	extraDir := filepath.Join(env.Root, "ro-dir")
	_ = os.MkdirAll(extraDir, 0o755)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "RST_PROOF", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  gw-a:
    url: http://127.0.0.1:18301
    agents: [claude]
  gw-b:
    url: http://127.0.0.1:18302
    agents: [claude]
gateway_choice:
  claude: gw-a
`)

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("RST_PROOF", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	for _, cmdArgs := range [][]string{
		{"restart", "--pid", pidStr},
		{"cap", "enable", "k8s", "--restart", "--pid", pidStr},
		{"sandbox", "allow", extraDir, "--restart", "--pid", pidStr},
		{"gateway", "use", "gw-b", "--agent", "claude", "--repo", "--restart", "--pid", pidStr},
	} {
		out, errOut, code := env.runAideStdin(t, repoDir, "", cmdArgs...)
		if code != 78 {
			t.Errorf("%v non-TTY without bridge stdin exited %d, want 78 (out=%q err=%q)", cmdArgs, code, out, errOut)
		}
	}

	// Separate TTY answering 'n' aborts without restarting.
	pNo := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "cap", "enable", "aws", "--restart", "--pid", pidStr)
	if _, ok := pNo.WaitForOutput("[y/N]", 5*time.Second); !ok {
		t.Fatalf("expected [y/N] prompt on separate TTY:\n%s", pNo.Snapshot())
	}
	_ = pNo.WriteBytes([]byte("n\n"))
	if pNoCode, _ := pNo.WaitExit(5 * time.Second); pNoCode == 0 {
		t.Errorf("answering 'n' should exit non-zero, got 0")
	}
	if strings.Count(sess.Snapshot(), "RST_PROOF") != 1 {
		t.Errorf("answering 'n' unexpectedly restarted child")
	}

	// --ui-bridge-stdin restarts cleanly.
	key := mustReadBridgeKey(t, env)
	if _, serr, code := env.runAideStdin(t, repoDir, key, "cap", "enable", "k8s", "--restart", "--pid", pidStr, "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("cap enable --restart --ui-bridge-stdin failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutputCount("RST_PROOF", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
}

// Pair 24 (F23, F24): Staged ChangeSet via aide session stage interacts coherently with aide cap enable --restart.
func TestTier3_Pair_24_F23_F24_StageCLIInteractionWithCapEnableRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	extraRO := filepath.Join(env.Root, "staged-ro")
	_ = os.MkdirAll(extraRO, 0o755)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "COHERENT_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("COHERENT_GEN", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	if _, serr, code := env.runAide(t, repoDir, "session", "stage", "--pid", pidStr, "--allow-read", extraRO, "--scope", "session"); code != 0 {
		t.Fatalf("stage failed (%d): %s", code, serr)
	}
	inspOut, _, icode := env.runAide(t, repoDir, "session", "inspect", "--pid", pidStr, "--format", "json")
	if icode != 0 || !strings.Contains(inspOut, extraRO) {
		t.Errorf("staged extraRO missing from inspect JSON: %s", inspOut)
	}

	key := mustReadBridgeKey(t, env)
	if _, serr, code := env.runAideStdin(t, repoDir, key, "cap", "enable", "aws", "--restart", "--pid", pidStr, "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("cap enable --restart failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutputCount("COHERENT_GEN", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "aws") {
		t.Errorf("gen2 missing aws capability: %+v", gens)
	}
	if !strings.Contains(mustReadFile(t, filepath.Join(repoDir, ".aide.yaml")), "aws") {
		t.Errorf(".aide.yaml did not persist aws")
	}
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	st := readSessionState(t, files[0])
	if st.Version != 1 || st.Harness != "claude" {
		t.Errorf("inconsistent session state after cap enable --restart: %+v", st)
	}
	if !slices.Contains(st.ExtraReadable, extraRO) {
		t.Errorf("session state lost staged ExtraReadable %q: %+v", extraRO, st.ExtraReadable)
	}
}

// Pair 25 (F25, F26): aide mux rex install|remove + Lua check <-> --rex-block / --pane targeting.
func TestTier3_Pair_25_F25_F26_RexInstallLuaValidatedAndTargetsBlock(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	if _, serr, code := env.runAide(t, env.Root, "mux", "rex", "install"); code != 0 {
		t.Fatalf("aide mux rex install failed (%d): %s", code, serr)
	}
	assertFileMode(t, filepath.Join(env.stateDir(), "ui-bridge.key"), 0o600)
	luaPath := filepath.Join(env.ConfigHome, "rex", "aide.lua")
	lua := mustReadFile(t, luaPath)
	for _, tok := range []string{"resume.trust.aide", "aide_permissions", "aide_allow_path", "aide_runtime", "aide_restart"} {
		if !strings.Contains(lua, tok) {
			t.Errorf("aide.lua missing %q", tok)
		}
	}

	if _, err := exec.LookPath("rex"); err == nil {
		rexCfgDir := filepath.Join(env.ConfigHome, "rex")
		initLua := filepath.Join(rexCfgDir, "init.lua")
		initBody := fmt.Sprintf("package.path = %q .. ';' .. package.path\nrequire('aide').setup()\n", filepath.Join(rexCfgDir, "?.lua"))
		if werr := os.WriteFile(initLua, []byte(initBody), 0o600); werr != nil {
			t.Fatalf("write init.lua: %v", werr)
		}
		parsed, raw, chkCode := checkRexConfigJSON(t, env, initLua)
		if chkCode != 0 || parsed == nil {
			t.Errorf("rex config check failed (%d): %s", chkCode, raw)
		} else {
			diags, ok := parsed["diagnostics"].([]any)
			if !ok || len(diags) != 0 {
				t.Errorf("rex config check diagnostics = %v (ok=%v), want empty array:\n%s", diags, ok, raw)
			}
		}
	}

	env.ExtraEnv["REX_BLOCK"] = "block:pair25-target"
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "REX_P25_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("REX_P25_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	for _, args := range [][]string{
		{"session", "inspect", "--rex-block", "block:pair25-target", "--format", "json"},
		{"session", "inspect", "--pane", "block:pair25-target", "--format", "json"},
	} {
		out, errOut, code := env.runAide(t, env.Root, args...)
		if code != 0 || !strings.Contains(out, pidStr) {
			t.Errorf("aide %v failed (%d, err=%s): %s", args, code, errOut, out)
		}
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}

	if _, serr, code := env.runAide(t, env.Root, "mux", "rex", "remove"); code != 0 {
		t.Fatalf("aide mux rex remove failed (%d): %s", code, serr)
	}
	if _, err := os.Stat(luaPath); !os.IsNotExist(err) {
		t.Errorf("aide.lua still present after aide mux rex remove")
	}
}

// Pair 26 (F18, F26): Live isolated tmux server <-> multiplexer guard & meta.json pane targeting.
func TestTier3_Pair_26_F18_F26_LiveIsolatedTmuxMuxGuardAndPaneTarget(t *testing.T) {
	t.Parallel()
	requireTool(t, "tmux")
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	muxIsolationPaths(t, env)

	sockDir := shortTempDir(t)
	probeSock := filepath.Join(sockDir, "tm.sock")
	env.installStub(t, stubSpec{
		Name:         "claude",
		EmitStdout:   "TMUX_P26_LIVE",
		KeepAlive:    true,
		EchoStdin:    true,
		ProbeSockets: []string{probeSock},
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	// Start isolated tmux passing aide directly as initial pane command.
	tmuxSock, paneID := startIsolatedTmux(t, env, proj, fmt.Sprintf("%s --agent claude", shellQuote(aideBin)))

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
	out, errOut, code := env.runAide(t, env.Root, "session", "inspect", "--pane", paneID, "--format", "json")
	if code != 0 || !strings.Contains(out, strconv.Itoa(pid)) {
		t.Errorf("session inspect --pane %s failed (%d, err=%s): %s", paneID, code, errOut, out)
	}
	_ = exec.Command("tmux", "-S", tmuxSock, "send-keys", "-t", paneID, "QUIT", "Enter").Run()
	_ = waitForCondition(5*time.Second, func() bool { return len(listCtlPIDs(t, env)) == 0 })

	// Verify tmux socket blocked by default vs permitted with --with tmux.
	createUnixListener(t, probeSock)
	env.ExtraEnv["TMUX_TMPDIR"] = filepath.Dir(filepath.Dir(probeSock))
	env.ExtraEnv["TMUX"] = probeSock + ",1,0"
	env.installStub(t, stubSpec{Name: "claude", ProbeSockets: []string{probeSock}})
	showDef := sandboxShowData(t, env, proj)
	defOut, _, defCode := env.runAide(t, proj, "--agent", "claude")
	if defCode != 0 {
		t.Errorf("default sandbox launch failed: code=%d out=%s", defCode, defOut)
	}
	if showDef.Backend != "landlock" {
		if !strings.Contains(defOut, "SOCK_ERR:"+probeSock) {
			t.Errorf("default sandbox did not block tmux socket: out=%s", defOut)
		}
	} else {
		assertPathDeniedInShow(t, showDef, probeSock)
	}
	withOut, _, withCode := env.runAide(t, proj, "--with", "tmux", "--agent", "claude")
	if withCode != 0 || !strings.Contains(withOut, "SOCK_OK:"+probeSock) {
		t.Errorf("--with tmux did not unlock tmux socket: code=%d out=%s", withCode, withOut)
	}
}

// Pair 27 (F26, F22): 6-mux installers + --pane target <-> --ui-bridge-stdin apply.
func TestTier3_Pair_27_F26_F22_MuxInstallAndPaneTargetedBridgeApply(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	setupIsolatedHerdrEnv(t, env, "hp-pair27")
	env.ExtraEnv["WEZTERM_CONFIG_DIR"] = filepath.Join(env.ConfigHome, "wezterm")
	env.ExtraEnv["ZELLIJ_CONFIG_DIR"] = filepath.Join(env.ConfigHome, "zellij")
	env.ExtraEnv["KITTY_CONFIG_DIRECTORY"] = filepath.Join(env.ConfigHome, "kitty")

	for _, muxName := range []string{"herdr", "wezterm", "zellij", "kitty"} {
		if _, serr, code := env.runAide(t, env.Root, "mux", muxName, "install"); code != 0 {
			t.Fatalf("aide mux %s install failed (%d): %s", muxName, code, serr)
		}
		if len(findMuxAideMarkers(t, env, muxName)) == 0 {
			t.Errorf("aide mux %s install wrote no marker", muxName)
		}
		if _, serr, code := env.runAide(t, env.Root, "mux", muxName, "remove"); code != 0 {
			t.Fatalf("aide mux %s remove failed (%d): %s", muxName, code, serr)
		}
		if m := findMuxAideMarkers(t, env, muxName); len(m) != 0 {
			t.Errorf("aide mux %s remove left markers: %v", muxName, m)
		}
	}

	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "P27_HERDR", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("P27_HERDR", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	key := mustReadBridgeKey(t, env)
	if _, serr, code := env.runAideStdin(t, env.Root, key,
		"session", "apply", "--pane", "hp-pair27", "--with", "k8s", "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("pane-targeted apply failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutputCount("P27_HERDR", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("expected gen2 AIDE_CAPS with k8s, got %+v", gens)
	}
}

// Pair 28 (F27, F28): Shadow VT EPERM scan + Tab quick-stage -> Tab 1 state -> confirmed restart.
func TestTier3_Pair_28_F27_F28_EPERMTabQuickStageToTab1AndRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	sshKey := filepath.Join(env.Home, ".ssh", "id_ed25519")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStderr: "EPERM: operation not permitted: " + sshKey,
		EmitStdout: "P28_GEN",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 110, "--agent", "claude")
	if _, ok := sess.WaitForOutput("id_ed25519", 10*time.Second); !ok {
		t.Fatalf("stub did not emit EPERM line")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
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
		t.Fatalf("missing EPERM ssh banner:\n%s", stripANSI(sess.Snapshot()))
	}

	stageOff := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("\t"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= stageOff {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[stageOff:]))
		return strings.Contains(plain, "1 staged") || strings.Contains(plain, "staged: 1")
	}) {
		t.Fatalf("Tab quick-stage did not stage 1 change:\n%s", stripANSI(sess.Snapshot()))
	}

	tab2Off := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("4"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= tab2Off {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[tab2Off:]))
		return strings.Contains(plain, "runtime overview") || strings.Contains(plain, "agent & provider")
	}) {
		t.Fatalf("Tab 2 did not render before switching to Tab 1:\n%s", stripANSI(sess.Snapshot()))
	}

	tab1Off := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("3"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= tab1Off {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[tab1Off:]))
		return strings.Contains(plain, "active tools & integrations") && strings.Contains(plain, "ssh")
	}) {
		t.Fatalf("Tab 1 did not reflect quick-staged ssh:\n%s", stripANSI(sess.Snapshot()))
	}

	enterOff := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= enterOff {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[enterOff:]))
		return strings.Contains(plain, "ssh") && (strings.Contains(plain, "confirm") || strings.Contains(plain, "y/n") || strings.Contains(plain, "--resume"))
	}) {
		t.Fatalf("confirmation gate did not appear:\n%s", stripANSI(sess.Snapshot()))
	}
	restartOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForRestartMarker(restartOff, "P28_GEN", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "ssh") {
		t.Errorf("expected gen2 AIDE_CAPS to include ssh, got %+v", gens)
	}
}

// Pair 29 (F27, F16): EACCES unmapped path + external session stage <-> OSC 7501 blocked/clear round trip.
func TestTier3_Pair_29_F27_F16_EPERMPathAndExternalStageOSC7501RoundTrip(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	acmeDir := filepath.Join(env.Root, "acme-proto")
	_ = os.MkdirAll(acmeDir, 0o755)
	schemaFile := filepath.Join(acmeDir, "schema.json")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStderr: "EACCES: permission denied, open '" + schemaFile + "'",
		EmitStdout: "P29_GEN",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 110, "--agent", "claude")
	if _, ok := sess.WaitForOutput("acme-proto", 10*time.Second); !ok {
		t.Fatalf("stub did not emit EACCES")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--allow-read", acmeDir); code != 0 {
		t.Fatalf("stage --allow-read failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForOutput("state=blocked", 5*time.Second); !ok {
		t.Fatalf("missing OSC 7501 state=blocked")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "acme-proto") && (strings.Contains(plain, "1 staged") || strings.Contains(plain, "staged: 1"))
	}) {
		t.Fatalf("modal missing acme-proto / 1 staged:\n%s", stripANSI(sess.Snapshot()))
	}

	enterOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		return len(snap) > enterOff && strings.Contains(strings.ToLower(stripANSI(snap[enterOff:])), "acme-proto")
	}) {
		t.Fatalf("confirmation gate did not display acme-proto")
	}
	restartOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForOutputAfter("state=clear", restartOff, 5*time.Second); !ok {
		t.Errorf("missing OSC 7501 state=clear after modal apply")
	}
	if _, ok := sess.WaitForRestartMarker(restartOff, "P29_GEN", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
}

// Pair 30 (F28, F17): Tab 1 & session stage enforce aide-control and never_allow invariants while allowing multiplexer unguard.
func TestTier3_Pair_30_F28_F17_Tab1AndStageRejectAideControlAndNeverAllow(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	forbiddenDir := filepath.Join(env.Root, "forbidden-vault")
	_ = os.MkdirAll(forbiddenDir, 0o755)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "P30_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeSandboxConfig(t, fmt.Sprintf("never_allow: [%q]\n", forbiddenDir))
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("P30_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	if _, _, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--unguard", "aide-control"); code == 0 {
		t.Errorf("stage --unguard aide-control should fail")
	}
	if _, _, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--allow-write", forbiddenDir); code == 0 {
		t.Errorf("stage --allow-write never_allow dir should fail")
	}
	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--unguard", "multiplexer"); code != 0 {
		t.Errorf("stage --unguard multiplexer failed (%d): %s", code, serr)
	}

	modalOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutputAfter("\x1b[?1049h", modalOff, 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		return len(snap) > modalOff && strings.Contains(stripANSI(snap[modalOff:]), "space:toggle")
	}) {
		t.Fatalf("modal did not render Tab 1 Caps:\n%s", stripANSI(sess.Snapshot()))
	}
	pathsOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("]")) // Caps -> Paths
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		return len(snap) > pathsOff && strings.Contains(strings.ToLower(stripANSI(snap[pathsOff:])), "never_allow")
	}) {
		t.Fatalf("Tab 1 Paths did not render never_allow:\n%s", stripANSI(sess.Snapshot()))
	}
	guardsOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("]")) // Paths -> Guards
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= guardsOff {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[guardsOff:]))
		return strings.Contains(plain, "aide-control") && strings.Contains(plain, "always")
	}) {
		t.Errorf("Tab 1 Guards missing always-guard aide-control indicator:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc did not exit alt-screen")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
}

// Pair 31 (F29, F10): Tab 2 gateway + auto-approve + SOPS credentials <-> zero-secret sessions/<uuid>.json.
func TestTier3_Pair_31_F29_F10_Tab2GatewaySwitchAndSecretRefSessionState(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	secretVal := syntheticSecret("pair31-gw")
	seedSopsStore(t, env, "work", "api_key", secretVal)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "P31_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
credentials:
  api:
    backend: age
    store: work
    key: api_key
    env: [PAIR31_TOKEN]
    agents: [claude]
default_credentials: [api]
gateways:
  gw-a:
    url: http://127.0.0.1:18311
    agents: [claude]
  gw-b:
    url: http://127.0.0.1:18312
    agents: [claude]
gateway_choice:
  claude: gw-a
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("P31_GEN", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--gateway", "gw-b", "--auto-approve=true"); code != 0 {
		t.Fatalf("stage failed (%d): %s", code, serr)
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	_ = sess.WriteBytes([]byte("4"))
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Contains(stripANSI(sess.Snapshot()), "gw-b")
	}) {
		t.Fatalf("Tab 2 did not render gw-b:\n%s", stripANSI(sess.Snapshot()))
	}
	enterOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		return len(snap) > enterOff && strings.Contains(strings.ToLower(stripANSI(snap[enterOff:])), "gw-b")
	}) {
		t.Fatalf("confirmation gate did not show gw-b")
	}
	restartOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForRestartMarker(restartOff, "P31_GEN", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 {
		t.Fatalf("expected 2 gens, got %d", len(gens))
	}
	if gens[1].Env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:18312" {
		t.Errorf("gen2 ANTHROPIC_BASE_URL = %q, want gw-b URL", gens[1].Env["ANTHROPIC_BASE_URL"])
	}
	if gens[1].Env["PAIR31_TOKEN"] != secretVal {
		t.Errorf("gen2 did not receive decrypted SOPS secret")
	}
	if !slices.Contains(gens[1].Args, "--dangerously-skip-permissions") {
		t.Errorf("gen2 missing --dangerously-skip-permissions: %v", gens[1].Args)
	}

	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	raw := mustReadFile(t, files[0])
	if strings.Contains(raw, secretVal) {
		t.Fatalf("session file leaked plaintext secret")
	}
	st := readSessionState(t, files[0])
	if st.Gateway != "gw-b" || st.AutoApprove == nil || !*st.AutoApprove {
		t.Errorf("session state unexpected: gateway=%q auto_approve=%v", st.Gateway, st.AutoApprove)
	}
}

// Pair 32 (F29, F9): Tab 2 untrusted .aide.yaml notice & pre-kill validation abort in Restarting.
func TestTier3_Pair_32_F29_F9_Tab2UntrustedAideYAMLAndCorruptConfigAbort(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "P32_LIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("P32_LIVE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Write untrusted valid .aide.yaml -> Tab 2 notices it.
	env.writeProjectConfig(t, repoDir, "capabilities:\n  - aws\n")
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	tab2Off := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("4"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= tab2Off {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[tab2Off:]))
		return strings.Contains(plain, "untrusted")
	}) {
		t.Errorf("Tab 2 missing untrusted .aide.yaml notice:\n%s", stripANSI(sess.Snapshot()))
	}
	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc did not exit alt-screen")
	}

	// Corrupt .aide.yaml -> Restarting validation fails BEFORE signaling child.
	env.writeProjectConfig(t, repoDir, "capabilities: [\n  bad: ::::")
	key := mustReadBridgeKey(t, env)
	if _, _, code := env.runAideStdin(t, repoDir, key, "restart", "--pid", pidStr, "--ui-bridge-stdin"); code == 0 {
		t.Errorf("restart should fail on corrupt .aide.yaml")
	}
	_ = sess.WriteBytes([]byte("STILL_GEN1\n"))
	if _, ok := sess.WaitForOutput("ECHO:STILL_GEN1", 5*time.Second); !ok {
		t.Fatalf("child killed despite invalid .aide.yaml")
	}

	// Fix and trust .aide.yaml -> restart succeeds and applies aws.
	env.writeProjectConfig(t, repoDir, "capabilities:\n  - aws\n")
	env.trustProject(t, repoDir)
	restartOff := sess.SnapshotLen()
	if _, serr, code := env.runAideStdin(t, repoDir, key, "restart", "--pid", pidStr, "--ui-bridge-stdin"); code != 0 {
		t.Fatalf("restart after fixing .aide.yaml failed (%d): %s", code, serr)
	}
	if _, ok := sess.WaitForRestartMarker(restartOff, "P32_LIVE", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start after fixing .aide.yaml")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "aws") {
		t.Errorf("gen2 missing trusted .aide.yaml aws cap: %+v", gens)
	}
}

// Pair 33 (F30, F6): Tab 3 ccusage + 'd' zero-restart diagnose report <-> root --diagnose post-mortem report.
func TestTier3_Pair_33_F30_F6_Tab3CCUsageAndRedactedDiagnoseZeroRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	if err := os.MkdirAll(filepath.Join(env.Home, ".claude-work"), 0o700); err != nil {
		t.Fatal(err)
	}
	secretVal := syntheticSecret("pair33-diag")
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	seedSopsStore(t, env, "work", "api_tok", secretVal)
	ccLog := filepath.Join(env.Root, "cc.log")
	installCCUsageStub(t, env, ccusageStubSpec{LogFile: ccLog, DailyCost: 6.54, InputTokens: 2000, OutputTokens: 400})
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "P33_LIVE",
		EmitStderr: "p33-diag-err-line",
		KeepAlive:  true,
		EchoStdin:  true,
		ExitCode:   2,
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
    env: [PAIR33_API_TOK]
    agents: [claude]
default_credentials: [api]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--diagnose", "--profile", "work")
	if _, ok := sess.WaitForOutput("P33_LIVE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	_ = sess.WriteBytes([]byte("5"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(sess.Snapshot())
		return strings.Contains(plain, "6.54") || strings.Contains(plain, "2400") || strings.Contains(plain, "2,400")
	}) {
		t.Fatalf("Tab 3 did not render ccusage summary:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("d"))
	if !waitForCondition(5*time.Second, func() bool {
		return len(findDiagnoseReports(t, env)) >= 1
	}) {
		t.Fatalf("Tab 3 'd' did not write diagnose report")
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("STILL_GEN1\n"))
	if _, ok := sess.WaitForOutput("ECHO:STILL_GEN1", 5*time.Second); !ok {
		t.Fatalf("child unresponsive after Tab 3 'd' + Esc")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, _ := sess.WaitExit(10 * time.Second)
	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}

	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("expected 1 generation (zero restart), got %d", len(gens))
	}
	reports := findDiagnoseReports(t, env)
	if len(reports) < 1 {
		t.Fatalf("expected diagnose report(s), got 0")
	}
	for _, rp := range reports {
		assertFileMode(t, rp, 0o600)
		body := mustReadFile(t, rp)
		if strings.Contains(body, secretVal) || strings.Contains(body, outerTok) {
			t.Errorf("diagnose report %q leaked secret or OSC7577_TOKEN", rp)
		}
	}
}

// Pair 34 (F30, F21): Modal Tab 3 live policy/env inspector matches GET /v1/inspect over api.sock.
func TestTier3_Pair_34_F30_F21_Tab3InspectorMatchesLiveInspectAPI(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["PATH"] = envPathWithout(env, "ccusage")
	secretVal := syntheticSecret("pair34-hidden")
	seedSopsStore(t, env, "work", "api_tok", secretVal)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "P34_LIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
env:
  E2E_EXPOSED_VAR: visible-123
credentials:
  api:
    backend: age
    store: work
    key: api_tok
    env: [PAIR34_SECRET_VAR]
    agents: [claude]
default_credentials: [api]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 100, "--profile", "work", "--with", "k8s")
	if _, ok := sess.WaitForOutput("P34_LIVE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	st, apiBody, err := unixHTTPDo(meta.Socket, "GET", "/v1/inspect", nil, nil)
	if err != nil || st != 200 {
		t.Fatalf("GET /v1/inspect = (%d, %v): %s", st, err, string(apiBody))
	}
	if !strings.Contains(stripAvailableJSON(apiBody), "k8s") || strings.Contains(string(apiBody), secretVal) {
		t.Errorf("/v1/inspect unexpected: %s", string(apiBody))
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	_ = sess.WriteBytes([]byte("5"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "usage") && strings.Contains(plain, "diagnostics")
	}) {
		t.Fatalf("Tab 3 Usage did not render:\n%s", stripANSI(sess.Snapshot()))
	}
	_ = sess.WriteBytes([]byte("D"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "k8s") && strings.Contains(plain, "e2e_exposed_var")
	}) {
		t.Errorf("Tab 3 inspector missing k8s / E2E_EXPOSED_VAR:\n%s", stripANSI(sess.Snapshot()))
	}
	if strings.Contains(sess.Snapshot(), secretVal) {
		t.Errorf("Tab 3 leaked SOPS secret")
	}

	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc did not exit alt-screen")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
}

// Pair 35 (F31, F20): Tab 4 Active Sessions <-> ctl/*/meta.json live peers, staged badges, dead-PID pruning.
func TestTier3_Pair_35_F31_F20_Tab4ActiveSessionsWithDeadPIDAndPeerExit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	deadDir := filepath.Join(env.stateDir(), "ctl", "999992")
	_ = os.MkdirAll(deadDir, 0o700)
	_ = os.WriteFile(filepath.Join(deadDir, "meta.json"),
		[]byte(`{"schema_version":1,"pid":999992,"start_time":1,"aide_session_id":"dead-999992","harness":"claude","cwd":"/tmp"}`), 0o600)

	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "P35_LIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	env.ExtraEnv["TMUX_PANE"] = "%21"
	s1 := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 110, "--agent", "claude")
	if _, ok := s1.WaitForOutput("P35_LIVE", 10*time.Second); !ok {
		t.Fatalf("s1 did not start")
	}
	waitForCtlMeta(t, env, s1.cmd.Process.Pid, 5*time.Second)

	env.ExtraEnv["TMUX_PANE"] = "%22"
	s2 := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 110, "--agent", "claude")
	if _, ok := s2.WaitForOutput("P35_LIVE", 10*time.Second); !ok {
		t.Fatalf("s2 did not start")
	}
	waitForCtlMeta(t, env, s2.cmd.Process.Pid, 5*time.Second)

	pid1 := strconv.Itoa(s1.cmd.Process.Pid)
	pid2 := strconv.Itoa(s2.cmd.Process.Pid)
	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pid2, "--with", "k8s"); code != 0 {
		t.Fatalf("stage s2 failed (%d): %s", code, serr)
	}

	_ = s1.WriteBytes([]byte{0x1D})
	if _, ok := s1.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal #1 did not open")
	}
	_ = s1.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = s1.WriteBytes([]byte("["))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(s1.Snapshot()))
		return strings.Contains(plain, pid1) && strings.Contains(plain, pid2) &&
			strings.Contains(plain, "%22") && (strings.Contains(plain, "staged") || strings.Contains(plain, "pending"))
	}) {
		t.Fatalf("Tab 4 missing live peers/staged badge:\n%s", stripANSI(s1.Snapshot()))
	}
	if strings.Contains(stripANSI(s1.Snapshot()), "999992") {
		t.Errorf("Tab 4 displayed dead PID 999992")
	}

	// Close s2 and re-enter Tab 4 -> s2 dropped.
	_ = s2.WriteBytes([]byte("QUIT\n"))
	if code, err := s2.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("s2 WaitExit = (%d, %v), want (0, nil)", code, err)
	}
	_ = s1.WriteBytes([]byte{0x1B})
	if _, ok := s1.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc #1 did not exit alt-screen")
	}
	modal2Off := s1.SnapshotLen()
	_ = s1.WriteBytes([]byte{0x1D})
	if _, ok := s1.WaitForOutputAfter("\x1b[?1049h", modal2Off, 5*time.Second); !ok {
		t.Fatalf("modal #2 did not open")
	}
	_ = s1.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = s1.WriteBytes([]byte("["))
	if !waitForCondition(5*time.Second, func() bool {
		snap := s1.Snapshot()
		idx := strings.LastIndex(snap, "\x1b[?1049h")
		if idx < 0 {
			return false
		}
		plain := stripANSI(snap[idx:])
		return strings.Contains(plain, pid1) && !strings.Contains(plain, pid2)
	}) {
		t.Errorf("Tab 4 still lists exited peer PID %s", pid2)
	}

	esc2Off := s1.SnapshotLen()
	_ = s1.WriteBytes([]byte{0x1B})
	if _, ok := s1.WaitForOutputAfter("\x1b[?1049l", esc2Off, 5*time.Second); !ok {
		t.Fatalf("Esc #2 did not exit alt-screen")
	}
	_ = s1.WriteBytes([]byte("QUIT\n"))
	if code, err := s1.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("s1 WaitExit = (%d, %v), want (0, nil)", code, err)
	}
}

// Pair 36 (F32, F33): Ctrl+O hands off from modal footer to 5-area standalone dashboard and returns without killing child.
func TestTier3_Pair_36_F32_F33_CtrlOModalToDashboardHandoffAndReturn(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "P36_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 110, "--agent", "claude")
	if _, ok := sess.WaitForOutput("P36_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", strconv.Itoa(sess.cmd.Process.Pid), "--with", "k8s"); code != 0 {
		t.Fatalf("stage failed (%d): %s", code, serr)
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "1 staged") || strings.Contains(plain, "staged: 1")
	}) {
		t.Fatalf("footer missing 1 staged before Ctrl+O")
	}

	_ = sess.WriteBytes([]byte("O"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "overview") &&
			(strings.Contains(plain, "tools & integrations") || strings.Contains(plain, "usage & cost")) &&
			strings.Contains(plain, "health & sync")
	}) {
		t.Fatalf("O did not open standalone SPA dashboard:\n%s", stripANSI(sess.Snapshot()))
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
		t.Fatalf("did not exit modal/dashboard cleanly")
	}

	_ = sess.WriteBytes([]byte("AFTER_CTRL_O\n"))
	if _, ok := sess.WaitForOutput("ECHO:AFTER_CTRL_O", 5*time.Second); !ok {
		t.Errorf("child unresponsive after Ctrl+O handoff return")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("Ctrl+O handoff unexpectedly restarted child (%d gens)", len(gens))
	}
}

// Pair 37 (F33, F10): Standalone aide config & CLI commands coexist cleanly with persisted sessions/<uuid>.json.
func TestTier3_Pair_37_F33_F10_StandaloneConfigAndCLICoexistWithSessions(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	installCCUsageStub(t, env, ccusageStubSpec{DailyCost: 5.55, InputTokens: 1000, OutputTokens: 250})
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "P37_RESUME", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sDir := filepath.Join(env.stateDir(), "sessions")
	if err := os.MkdirAll(sDir, 0o700); err != nil {
		t.Fatalf("mkdir sessions: %v", err)
	}
	uuid := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	ts := time.Now().UTC().Format(time.RFC3339)
	sFile := filepath.Join(sDir, uuid+".json")
	if err := os.WriteFile(sFile, []byte(fmt.Sprintf(
		`{"version":1,"aide_session_id":%q,"created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude","harness_session_id":"h-coexist-37"}`,
		uuid, ts, ts, env.Root, env.Root)), 0o600); err != nil {
		t.Fatalf("write session file: %v", err)
	}

	ui := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 110, "config", "--manual")
	if !waitForCondition(10*time.Second, func() bool {
		return strings.Contains(strings.ToLower(stripANSI(ui.Snapshot())), "overview")
	}) {
		t.Fatalf("aide config did not render")
	}
	_ = ui.WriteBytes([]byte{0x1B})
	time.Sleep(100 * time.Millisecond)
	_ = ui.WriteBytes([]byte("k"))
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Contains(stripANSI(ui.Snapshot()), "5.55")
	}) {
		t.Errorf("aide config usage route did not display ccusage 5.55")
	}
	_ = ui.WriteBytes([]byte("q"))
	if code, err := ui.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("aide config quit exited %d (err=%v)", code, err)
	}

	_, dErr, dCode := env.runAide(t, env.Root, "doctor")
	if dCode != 0 {
		t.Fatalf("aide doctor failed (%d): %s", dCode, dErr)
	}
	assertFileMode(t, sFile, 0o600)

	res := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--resume", uuid)
	if _, ok := res.WaitForOutput("P37_RESUME", 10*time.Second); !ok {
		t.Fatalf("--resume after aide config failed")
	}
	_ = res.WriteBytes([]byte("QUIT\n"))
	_, _ = res.WaitExit(10 * time.Second)

	rlog := parseStubLog(t, logFile)
	if argValueAfter(rlog.Args, "--resume") != "h-coexist-37" {
		t.Errorf("resumed args = %v, want --resume h-coexist-37", rlog.Args)
	}
}

// Pair 38 (F34, F32): Custom preferences.tui_key (ctrl+k = 0x0B) drives modal open/forward/Ctrl+O/restart gate.
func TestTier3_Pair_38_F34_F32_CustomTUIKeyDrivesModalGateAndLiteralForward(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "P38_GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\npreferences:\n  tui_key: \"ctrl+k\"\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("P38_GEN", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Default 0x1D must pass straight to child.
	_ = sess.WriteBytes([]byte{0x1D, '\n'})
	if _, ok := sess.WaitForOutput("ECHO:\x1d", 5*time.Second); !ok {
		t.Errorf("0x1D did not pass through when tui_key=ctrl+k")
	}

	// Configured 0x0B opens modal; pressing 0x0B inside modal closes & forwards literal 0x0B.
	_ = sess.WriteBytes([]byte{0x0B})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("0x0B (ctrl+k) did not open modal")
	}
	_ = sess.WriteBytes([]byte{0x0B, '\n'})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("0x0B inside modal did not close modal")
	}
	if _, ok := sess.WaitForOutput("ECHO:\x0b", 5*time.Second); !ok {
		t.Errorf("0x0B inside modal did not forward literal 0x0B to child")
	}

	// Stage k8s, re-open with 0x0B, test Ctrl+O handoff + restart gate.
	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--with", "k8s"); code != 0 {
		t.Fatalf("stage failed (%d): %s", code, serr)
	}
	_ = sess.WriteBytes([]byte{0x0B})
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "\x1b[?1049h") >= 2
	}) {
		t.Fatalf("re-open with 0x0B failed")
	}
	enterOff := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		return len(snap) > enterOff && strings.Contains(strings.ToLower(stripANSI(snap[enterOff:])), "k8s")
	}) {
		t.Fatalf("restart gate missing k8s")
	}
	restartOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForRestartMarker(restartOff, "P38_GEN", 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}
	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("gen2 missing k8s: %+v", gens)
	}
}

// Pair 39 (F35, F25, F26): docs/cli-reference.md & docs/capabilities.md match live rex/mux/session/restart CLI & JSON.
func TestTier3_Pair_39_F35_F25_F26_DocsParityWithLiveMuxAndSessionCLI(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	cliDoc := mustReadFile(t, filepath.Join(repoRoot, "docs", "cli-reference.md"))
	capDoc := strings.ToLower(mustReadFile(t, filepath.Join(repoRoot, "docs", "capabilities.md")))

	for _, args := range [][]string{
		{"session", "--help"},
		{"session", "stage", "--help"},
		{"session", "apply", "--help"},
		{"restart", "--help"},
		{"rex", "--help"},
		{"mux", "--help"},
	} {
		out, errOut, code := env.runAide(t, env.Root, args...)
		if code != 0 {
			t.Fatalf("aide %v failed (%d): %s", args, code, errOut)
		}
		if strings.Contains(strings.Join(args, " "), "stage") {
			for _, f := range []string{"--rex-block", "--pane", "--open-tui"} {
				if !strings.Contains(out, f) || !strings.Contains(cliDoc, f) {
					t.Errorf("flag %q missing from live help or docs/cli-reference.md", f)
				}
			}
		}
		if strings.Contains(strings.Join(args, " "), "apply") {
			if !strings.Contains(out, "--ui-bridge-stdin") || !strings.Contains(cliDoc, "--ui-bridge-stdin") {
				t.Errorf("--ui-bridge-stdin missing from live help or docs/cli-reference.md")
			}
		}
	}

	capOut, capErr, capCode := env.runAide(t, env.Root, "cap", "list", "--format", "json")
	if capCode != 0 {
		t.Fatalf("cap list failed (%d): %s", capCode, capErr)
	}
	for _, muxCap := range []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"} {
		if !strings.Contains(capOut, muxCap) || !strings.Contains(capDoc, "`"+muxCap+"`") {
			t.Errorf("mux cap %q missing from live cap list or docs/capabilities.md", muxCap)
		}
	}
}

// Pair 40 (F12, F29): Tab 2 gateway switch preserves claude --resume <sid> vs harness switch starts fresh codex.
func TestTier3_Pair_40_F12_F29_Tab2GatewaySwitchVsHarnessSwitchResume(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	claudeLog := filepath.Join(env.Root, "claude.log")
	codexLog := filepath.Join(env.Root, "codex.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: claudeLog, EmitStdout: "P40_CLAUDE", KeepAlive: true, EchoStdin: true})
	env.installStub(t, stubSpec{Name: "codex", LogFile: codexLog, EmitStdout: "P40_CODEX", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n  codex:\n    binary: codex\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  gw-a:
    url: http://127.0.0.1:18401
    agents: [claude, codex]
  gw-b:
    url: http://127.0.0.1:18402
    agents: [claude, codex]
gateway_choice:
  claude: gw-a
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--profile", "work")
	if _, ok := sess.WaitForOutput("P40_CLAUDE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	pidStr := strconv.Itoa(sess.cmd.Process.Pid)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Part A: Gateway switch on same harness preserves --resume <sid>.
	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--gateway", "gw-b"); code != 0 {
		t.Fatalf("stage --gateway failed (%d): %s", code, serr)
	}
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	_ = sess.WriteBytes([]byte("4"))
	enterA := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		return len(snap) > enterA && strings.Contains(strings.ToLower(stripANSI(snap[enterA:])), "--resume")
	}) {
		t.Fatalf("gateway switch gate did not show --resume:\n%s", stripANSI(sess.Snapshot()))
	}
	restartOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForRestartMarker(restartOff, "P40_CLAUDE", 10*time.Second); !ok {
		t.Fatalf("claude gen2 did not start")
	}

	// Part B: Harness switch transfers conversation by default and launches codex without claude's SID.
	if _, serr, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--agent", "codex"); code != 0 {
		t.Fatalf("stage --agent codex failed (%d): %s", code, serr)
	}
	modal2Off := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutputAfter("\x1b[?1049h", modal2Off, 5*time.Second); !ok {
		t.Fatalf("modal did not open for harness switch")
	}
	enterB := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= enterB {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[enterB:]))
		return strings.Contains(plain, "codex") && strings.Contains(plain, "transfers conversation")
	}) {
		t.Fatalf("harness switch gate did not show conversation transfer:\n%s", stripANSI(sess.Snapshot()))
	}
	restartBOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForRestartMarker(restartBOff, "P40_CODEX", 10*time.Second); !ok {
		t.Fatalf("codex gen3 did not start")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("WaitExit = (%d, %v), want (0, nil)", code, err)
	}

	cGens := parseStubLogGenerations(t, claudeLog)
	if len(cGens) < 2 {
		t.Fatalf("expected 2 claude gens, got %d", len(cGens))
	}
	sid1 := argValueAfter(cGens[0].Args, "--session-id")
	if sid1 == "" || argValueAfter(cGens[1].Args, "--resume") != sid1 {
		t.Errorf("gateway switch broke resume: gen1=%q gen2=%v", sid1, cGens[1].Args)
	}
	if cGens[1].Env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:18402" {
		t.Errorf("gen2 ANTHROPIC_BASE_URL = %q, want gw-b URL", cGens[1].Env["ANTHROPIC_BASE_URL"])
	}

	xGens := parseStubLogGenerations(t, codexLog)
	if len(xGens) != 1 || slices.Contains(xGens[0].Args, sid1) {
		t.Errorf("codex should launch without claude SID %q; got %+v", sid1, xGens)
	}
	if len(xGens) == 1 && !strings.Contains(strings.Join(xGens[0].Args, " "), "handoff-") {
		t.Errorf("codex default harness switch missing catch-up handoff prompt arg; args=%v", xGens[0].Args)
	}
}
