package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestTier5_OSC7577_GatewayFlagRoundTrip(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "T5_GW_READY", KeepAlive: true, EchoStdin: true})
	seedSopsStore(t, env, "work", "gw_key", syntheticSecret("gw-corp-token"))

	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  corp:
    url: https://corp-gw.example.invalid/v1
    store: work
    key: gw_key
    agents: [claude]
`)

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--profile", "work", "--gateway", "corp")
	if _, ok := sess.WaitForOutput("T5_GW_READY", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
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

	var resumeArgv []string
	for _, enc := range strings.Split(startFrame.Fields["argv"], ",") {
		dec, err := decodeBase64Field(enc)
		if err != nil {
			t.Fatalf("decode argv part %q: %v", enc, err)
		}
		resumeArgv = append(resumeArgv, dec)
	}
	if slices.Contains(resumeArgv, "--credential") {
		t.Fatalf("OSC 7577 emitted nonexistent --credential flag: %v", resumeArgv)
	}
	gwIdx := slices.Index(resumeArgv, "--gateway")
	if gwIdx < 0 || gwIdx+1 >= len(resumeArgv) || resumeArgv[gwIdx+1] != "corp" {
		t.Fatalf("OSC 7577 argv missing --gateway corp: %v", resumeArgv)
	}

	_ = sess.cmd.Process.Signal(syscall.SIGHUP)
	if code, err := sess.WaitExit(10 * time.Second); code != 129 {
		t.Fatalf("SIGHUP exit = %d (err=%v), want 129", code, err)
	}
	_ = os.Remove(logFile)

	// Re-exec aide with exact emitted argv[1:] on a PTY.
	res := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, resumeArgv[1:]...)
	if _, ok := res.WaitForOutput("T5_GW_READY", 10*time.Second); !ok {
		t.Fatalf("resurrected session failed:\n%s", res.Snapshot())
	}
	_ = res.WriteBytes([]byte("QUIT\n"))
	if code, err := res.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("resurrected exit = %d (err=%v)", code, err)
	}
	rlog := parseStubLog(t, logFile)
	if !strings.HasPrefix(rlog.Env["ANTHROPIC_BASE_URL"], "https://corp-gw.example.invalid") {
		t.Errorf("resurrected ANTHROPIC_BASE_URL = %q, want corp URL", rlog.Env["ANTHROPIC_BASE_URL"])
	}
}

func TestTier5_GatewayChoiceNone_PreservesDefaultCredentialsOnRestartAndResume(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "T5_CRED_READY", KeepAlive: true, EchoStdin: true})
	plainSecret := syntheticSecret("plain-cred")
	seedSopsStore(t, env, "work", "plain_key", plainSecret)

	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  corp:
    url: https://corp-gw.example.invalid/v1
    store: work
    key: plain_key
    agents: [claude]
gateway_choice:
  claude: none
credentials:
  plain_tok:
    backend: age
    store: work
    key: plain_key
    env: [PLAIN_TOK]
    agents: [claude]
default_credentials: [plain_tok]
`)

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--profile", "work")
	if _, ok := sess.WaitForOutput("T5_CRED_READY", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Hot-restart Gen 2 adding extra_readable.
	extraDir := filepath.Join(env.Root, "extra-ro")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := env.runAideStdin(t, repoDir, mustReadBridgeKey(t, env),
		"session", "apply", "--pid", strconv.Itoa(meta.PID), "--allow-read", extraDir, "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("session apply failed (%d): stdout=%s stderr=%s", code, stdout, stderr)
	}
	if _, ok := sess.WaitForOutputCount("T5_CRED_READY", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start:\n%s", sess.Snapshot())
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if ecode, err := sess.WaitExit(10 * time.Second); err != nil || ecode != 0 {
		t.Fatalf("exit = %d (err=%v)", ecode, err)
	}

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 {
		t.Fatalf("expected 2 generations, got %d", len(gens))
	}
	if gens[0].Env["PLAIN_TOK"] != plainSecret {
		t.Errorf("Gen 1 PLAIN_TOK = %q, want %q", gens[0].Env["PLAIN_TOK"], plainSecret)
	}
	if gens[1].Env["PLAIN_TOK"] != plainSecret {
		t.Errorf("Gen 2 PLAIN_TOK = %q, want %q", gens[1].Env["PLAIN_TOK"], plainSecret)
	}

	// Resume session via aide --resume <uuid> and verify PLAIN_TOK is still injected.
	_ = os.Remove(logFile)
	res := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--resume", meta.AideSessionID)
	if _, ok := res.WaitForOutput("T5_CRED_READY", 10*time.Second); !ok {
		t.Fatalf("resumed session did not start:\n%s", res.Snapshot())
	}
	_ = res.WriteBytes([]byte("QUIT\n"))
	if ecode, err := res.WaitExit(10 * time.Second); err != nil || ecode != 0 {
		t.Fatalf("resumed exit = %d (err=%v)", ecode, err)
	}
	rlog := parseStubLog(t, logFile)
	if rlog.Env["PLAIN_TOK"] != plainSecret {
		t.Errorf("Resumed PLAIN_TOK = %q, want %q", rlog.Env["PLAIN_TOK"], plainSecret)
	}
}

func TestTier5_StageControl_Returns409DuringStateRestarting(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	if err := os.MkdirAll(env.BinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Trap SIGTERM for 400ms in Gen 1 so StateRestarting stays active long enough to probe POST /v1/stage.
	stubPath := filepath.Join(env.BinDir, "claude")
	stubScript := "#!/bin/sh\ntrap 'sleep 0.4; exit 0' TERM\nprintf 'T5_STAGE_GEN_READY\\n'\nwhile IFS= read -r line; do\n  [ \"$line\" = \"QUIT\" ] && exit 0\ndone\n"
	if err := os.WriteFile(stubPath, []byte(stubScript), 0o755); err != nil { // #nosec G306 -- executable test stub
		t.Fatal(err)
	}
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80)
	if _, ok := sess.WaitForOutput("T5_STAGE_GEN_READY", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Trigger POST /v1/apply asynchronously.
	applyDone := make(chan int, 1)
	go func() {
		_, _, code := env.runAideStdin(t, repoDir, mustReadBridgeKey(t, env),
			"session", "apply", "--pid", strconv.Itoa(meta.PID), "--with", "aws", "--ui-bridge-stdin")
		applyDone <- code
	}()

	// Poll GET /v1/inspect until host_state == "restarting".
	if !waitForCondition(3*time.Second, func() bool {
		code, body, err := unixHTTPDo(meta.Socket, http.MethodGet, "/v1/inspect", nil, nil)
		if err != nil || code != http.StatusOK {
			return false
		}
		var insp struct {
			HostState string `json:"host_state"`
		}
		return json.Unmarshal(body, &insp) == nil && insp.HostState == "restarting"
	}) {
		t.Fatal("host did not enter restarting state while Gen 1 trapped SIGTERM")
	}

	// Stage during restarting must return 409 Conflict (code=restarting).
	stageCode, stageBody, err := unixHTTPDo(meta.Socket, http.MethodPost, "/v1/stage",
		[]byte(`{"change_set":{"with_caps":["k8s"]}}`), map[string]string{"Content-Type": "application/json"})
	if err != nil {
		t.Fatalf("POST /v1/stage error: %v", err)
	}
	if stageCode != http.StatusConflict || !strings.Contains(string(stageBody), "restarting") {
		t.Fatalf("POST /v1/stage during restarting = (%d, %s), want 409 restarting", stageCode, string(stageBody))
	}

	if code := <-applyDone; code != 0 {
		t.Fatalf("session apply failed (%d)", code)
	}
	if _, ok := sess.WaitForOutputCount("T5_STAGE_GEN_READY", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start:\n%s", sess.Snapshot())
	}

	// Verify staged remains nil after Gen 2 starts.
	inspCode, inspBody, err := unixHTTPDo(meta.Socket, http.MethodGet, "/v1/inspect", nil, nil)
	if err != nil || inspCode != http.StatusOK {
		t.Fatalf("GET /v1/inspect after restart = (%d, %v)", inspCode, err)
	}
	var after struct {
		Generation int             `json:"generation"`
		Staged     json.RawMessage `json:"staged"`
	}
	if err := json.Unmarshal(inspBody, &after); err != nil {
		t.Fatal(err)
	}
	if after.Generation != 2 || (len(after.Staged) > 0 && string(after.Staged) != "null") {
		t.Errorf("after Gen 2 restart: generation=%d staged=%s, want gen=2 staged=null", after.Generation, string(after.Staged))
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if ecode, err := sess.WaitExit(10 * time.Second); err != nil || ecode != 0 {
		t.Fatalf("exit = %d (err=%v)", ecode, err)
	}
}

func TestTier5_SandboxBaseAndExtraPathsAdditive(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	extraW := filepath.Join(env.Root, "extra-w")
	extraR := filepath.Join(env.Root, "extra-r")
	extraD := filepath.Join(env.Root, "extra-d")
	for _, d := range []string{extraW, extraR, extraD} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "OK"})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox:
  network: outbound
  writable:
    - "{{ .project_root }}"
  writable_extra:
    - `+extraW+`
  readable:
    - `+env.Home+`
  readable_extra:
    - `+extraR+`
  denied:
    - "`+filepath.Join(env.Home, ".ssh")+`"
  denied_extra:
    - `+extraD+`
`)

	stdout, stderr, code := env.runAide(t, repoDir, "sandbox", "test", "--profile", "work")
	if code != 0 {
		t.Fatalf("sandbox test failed (%d): stdout=%s stderr=%s", code, stdout, stderr)
	}
	if runtime.GOOS == "darwin" {
		for _, want := range []string{repoDir, extraW, extraR, extraD} {
			if !strings.Contains(stdout, want) {
				t.Errorf("generated seatbelt profile missing %q:\n%s", want, stdout)
			}
		}
	}
}

func TestTier5_CapEnableRestartOnUntrustedProjectConfig(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "T5_CAP_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	// Pre-existing untrusted .aide.yaml (do NOT trust it).
	env.writeProjectConfig(t, repoDir, "capabilities:\n  - docker\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--ignore-project-config")
	if _, ok := sess.WaitForOutput("T5_CAP_READY", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	stdout, stderr, code := env.runAideStdin(t, repoDir, mustReadBridgeKey(t, env),
		"cap", "enable", "k8s", "--restart", "--pid", strconv.Itoa(meta.PID), "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("cap enable --restart failed (%d): stdout=%s stderr=%s", code, stdout, stderr)
	}
	if _, ok := sess.WaitForOutputCount("T5_CAP_READY", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start:\n%s", sess.Snapshot())
	}

	inspCode, inspBody, err := unixHTTPDo(meta.Socket, http.MethodGet, "/v1/inspect", nil, nil)
	if err != nil || inspCode != http.StatusOK {
		t.Fatalf("GET /v1/inspect = (%d, %v)", inspCode, err)
	}
	var insp struct {
		Generation int `json:"generation"`
		Effective  struct {
			ActiveCaps []struct {
				Name string `json:"name"`
			} `json:"active_caps"`
		} `json:"effective"`
	}
	if err := json.Unmarshal(inspBody, &insp); err != nil {
		t.Fatal(err)
	}
	var activeNames []string
	for _, c := range insp.Effective.ActiveCaps {
		activeNames = append(activeNames, c.Name)
	}
	if insp.Generation != 2 || !slices.Contains(activeNames, "k8s") {
		t.Errorf("expected Gen=2 with k8s active, got gen=%d active=%v", insp.Generation, activeNames)
	}
	if slices.Contains(activeNames, "docker") {
		t.Errorf("pre-existing untrusted docker cap must NOT be activated: active=%v", activeNames)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if ecode, err := sess.WaitExit(10 * time.Second); err != nil || ecode != 0 {
		t.Fatalf("exit = %d (err=%v)", ecode, err)
	}
}

func TestTier5_OSC7577_ReconcilesMidSessionGatewayAndHarnessSwitch(t *testing.T) {
	t.Parallel()

	t.Run("gateway_corp_to_other_and_harness_claude_to_codex", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		outerTok := syntheticToken(32)
		env.ExtraEnv["OSC7577_TOKEN"] = outerTok
		repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
		claudeLog := filepath.Join(env.Root, "claude.log")
		codexLog := filepath.Join(env.Root, "codex.log")
		env.installStub(t, stubSpec{Name: "claude", LogFile: claudeLog, EmitStdout: "T5_CLAUDE_READY", KeepAlive: true, EchoStdin: true})
		env.installStub(t, stubSpec{Name: "codex", LogFile: codexLog, EmitStdout: "T5_CODEX_READY", UseEnvToken7577: "t5-codex-sid-1", KeepAlive: true, EchoStdin: true})
		seedSopsStore(t, env, "work", "gw_key", syntheticSecret("gw-shared-token"))

		env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n  codex:\n    binary: codex\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
		env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  corp:
    url: https://corp-gw.example.invalid/v1
    store: work
    key: gw_key
    agents: [claude, codex]
  other:
    url: https://other-gw.example.invalid/v1
    store: work
    key: gw_key
    agents: [claude, codex]
`)

		sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--profile", "work", "--gateway", "corp", "--agent", "claude")
		if _, ok := sess.WaitForOutput("T5_CLAUDE_READY", 10*time.Second); !ok {
			t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
		}
		meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

		snapBefore := sess.SnapshotLen()
		stdout, stderr, code := env.runAideStdin(t, repoDir, mustReadBridgeKey(t, env),
			"session", "apply", "--pid", strconv.Itoa(meta.PID), "--gateway", "other", "--agent", "codex", "--ui-bridge-stdin")
		if code != 0 {
			t.Fatalf("session apply failed (%d): stdout=%s stderr=%s", code, stdout, stderr)
		}
		if _, ok := sess.WaitForOutputAfter("T5_CODEX_READY", snapBefore, 10*time.Second); !ok {
			t.Fatalf("gen2 codex did not start:\n%s", sess.Snapshot())
		}

		var gen2Frame *oscFrame
		if !waitForCondition(5*time.Second, func() bool {
			tail := sess.Snapshot()[snapBefore:]
			for _, f := range parseOSCFrames([]byte(tail)) {
				if f.Code == "7577" && f.Fields["clear"] != "1" && f.Fields["argv"] != "" {
					cf := f
					gen2Frame = &cf
					return true
				}
			}
			return false
		}) {
			t.Fatalf("missing Gen 2 outer OSC 7577 frame:\n%q", sess.Snapshot()[snapBefore:])
		}
		if !verifyOSC7577FrameMAC(*gen2Frame, outerTok) {
			t.Fatalf("Gen 2 OSC 7577 MAC verification failed")
		}

		var resumeArgv []string
		for _, enc := range strings.Split(gen2Frame.Fields["argv"], ",") {
			dec, err := decodeBase64Field(enc)
			if err != nil {
				t.Fatalf("decode argv part %q: %v", enc, err)
			}
			resumeArgv = append(resumeArgv, dec)
		}
		if slices.Contains(resumeArgv, "claude") || slices.Contains(resumeArgv, "corp") {
			t.Fatalf("Gen 2 OSC 7577 leaked stale Gen-1 flags: %v", resumeArgv)
		}
		agentIdx := slices.Index(resumeArgv, "--agent")
		gwIdx := slices.Index(resumeArgv, "--gateway")
		if agentIdx < 0 || agentIdx+1 >= len(resumeArgv) || resumeArgv[agentIdx+1] != "codex" {
			t.Fatalf("Gen 2 OSC 7577 missing --agent codex: %v", resumeArgv)
		}
		if gwIdx < 0 || gwIdx+1 >= len(resumeArgv) || resumeArgv[gwIdx+1] != "other" {
			t.Fatalf("Gen 2 OSC 7577 missing --gateway other: %v", resumeArgv)
		}

		if !waitForCondition(5*time.Second, func() bool {
			files := listSessionFiles(t, env)
			return len(files) == 1 && readSessionState(t, files[0]).HarnessSessionID == "t5-codex-sid-1"
		}) {
			t.Fatalf("Gen 2 codex did not persist t5-codex-sid-1 before SIGHUP")
		}

		_ = sess.cmd.Process.Signal(syscall.SIGHUP)
		if scode, err := sess.WaitExit(10 * time.Second); scode != 129 {
			t.Fatalf("SIGHUP exit = %d (err=%v), want 129", scode, err)
		}
		_ = os.Remove(claudeLog)
		_ = os.Remove(codexLog)

		// Re-exec aide with exact Gen 2 OSC 7577 argv[1:] and verify codex + other launch.
		res := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, resumeArgv[1:]...)
		if _, ok := res.WaitForOutput("T5_CODEX_READY", 10*time.Second); !ok {
			t.Fatalf("resumed codex session failed:\n%s", res.Snapshot())
		}
		_ = res.WriteBytes([]byte("QUIT\n"))
		if rcode, err := res.WaitExit(10 * time.Second); err != nil || rcode != 0 {
			t.Fatalf("resumed exit = %d (err=%v)", rcode, err)
		}
		if _, statErr := os.Stat(claudeLog); !os.IsNotExist(statErr) {
			t.Fatalf("resumed session unexpectedly invoked claude instead of codex")
		}
		rlog := parseStubLog(t, codexLog)
		if rlog.Env["AIDE_GATEWAY"] != "other" {
			t.Errorf("resumed codex AIDE_GATEWAY = %q, want other", rlog.Env["AIDE_GATEWAY"])
		}
	})

	t.Run("gateway_corp_to_none", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		outerTok := syntheticToken(32)
		env.ExtraEnv["OSC7577_TOKEN"] = outerTok
		repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
		claudeLog := filepath.Join(env.Root, "claude.log")
		env.installStub(t, stubSpec{Name: "claude", LogFile: claudeLog, EmitStdout: "T5_NONE_READY", KeepAlive: true, EchoStdin: true})
		seedSopsStore(t, env, "work", "gw_corp", syntheticSecret("gw-corp-token"))

		env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
		env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  corp:
    url: https://corp-gw.example.invalid/v1
    store: work
    key: gw_corp
    agents: [claude]
`)

		sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--profile", "work", "--gateway", "corp")
		if _, ok := sess.WaitForOutput("T5_NONE_READY", 10*time.Second); !ok {
			t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
		}
		meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

		snapBefore := sess.SnapshotLen()
		stdout, stderr, code := env.runAideStdin(t, repoDir, mustReadBridgeKey(t, env),
			"session", "apply", "--pid", strconv.Itoa(meta.PID), "--gateway", "none", "--ui-bridge-stdin")
		if code != 0 {
			t.Fatalf("session apply --gateway none failed (%d): stdout=%s stderr=%s", code, stdout, stderr)
		}
		if _, ok := sess.WaitForOutputAfter("T5_NONE_READY", snapBefore, 10*time.Second); !ok {
			t.Fatalf("gen2 did not start:\n%s", sess.Snapshot())
		}

		var gen2Frame *oscFrame
		if !waitForCondition(5*time.Second, func() bool {
			tail := sess.Snapshot()[snapBefore:]
			for _, f := range parseOSCFrames([]byte(tail)) {
				if f.Code == "7577" && f.Fields["clear"] != "1" && f.Fields["argv"] != "" {
					cf := f
					gen2Frame = &cf
					return true
				}
			}
			return false
		}) {
			t.Fatalf("missing Gen 2 outer OSC 7577 frame:\n%q", sess.Snapshot()[snapBefore:])
		}
		if !verifyOSC7577FrameMAC(*gen2Frame, outerTok) {
			t.Fatalf("Gen 2 OSC 7577 MAC verification failed")
		}

		var resumeArgv []string
		for _, enc := range strings.Split(gen2Frame.Fields["argv"], ",") {
			dec, err := decodeBase64Field(enc)
			if err != nil {
				t.Fatalf("decode argv part %q: %v", enc, err)
			}
			resumeArgv = append(resumeArgv, dec)
		}
		if slices.Contains(resumeArgv, "corp") {
			t.Fatalf("Gen 2 OSC 7577 leaked stale --gateway corp: %v", resumeArgv)
		}
		gwIdx := slices.Index(resumeArgv, "--gateway")
		if gwIdx < 0 || gwIdx+1 >= len(resumeArgv) || resumeArgv[gwIdx+1] != "none" {
			t.Fatalf("Gen 2 OSC 7577 missing --gateway none: %v", resumeArgv)
		}

		_ = sess.cmd.Process.Signal(syscall.SIGHUP)
		if scode, err := sess.WaitExit(10 * time.Second); scode != 129 {
			t.Fatalf("SIGHUP exit = %d (err=%v), want 129", scode, err)
		}
		_ = os.Remove(claudeLog)

		res := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, resumeArgv[1:]...)
		if _, ok := res.WaitForOutput("T5_NONE_READY", 10*time.Second); !ok {
			t.Fatalf("resumed session failed:\n%s", res.Snapshot())
		}
		_ = res.WriteBytes([]byte("QUIT\n"))
		if rcode, err := res.WaitExit(10 * time.Second); err != nil || rcode != 0 {
			t.Fatalf("resumed exit = %d (err=%v)", rcode, err)
		}
		rlog := parseStubLog(t, claudeLog)
		if rlog.Env["ANTHROPIC_BASE_URL"] != "" || rlog.Env["AIDE_GATEWAY"] != "login" {
			t.Errorf("resumed session reverted gateway: ANTHROPIC_BASE_URL=%q AIDE_GATEWAY=%q (want empty and login)", rlog.Env["ANTHROPIC_BASE_URL"], rlog.Env["AIDE_GATEWAY"])
		}
	})
}

func TestTier5_ConcurrentApplyControl_NoDoubleRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	if err := os.MkdirAll(env.BinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stubPath := filepath.Join(env.BinDir, "claude")
	stubScript := "#!/bin/sh\ntrap 'sleep 0.3; exit 0' TERM\nprintf 'T5_CONC_READY\\n'\nwhile IFS= read -r line; do\n  [ \"$line\" = \"QUIT\" ] && exit 0\ndone\n"
	if err := os.WriteFile(stubPath, []byte(stubScript), 0o755); err != nil { // #nosec G306 -- executable test stub
		t.Fatal(err)
	}
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80)
	if _, ok := sess.WaitForOutput("T5_CONC_READY", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Stage a ChangeSet and retrieve its canonical change_set_hash.
	stageCode, stageBody, err := unixHTTPDo(meta.Socket, http.MethodPost, "/v1/stage",
		[]byte(`{"change_set":{"with_caps":["k8s"]}}`), nil)
	if err != nil || stageCode != http.StatusOK {
		t.Fatalf("POST /v1/stage = (%d, %s, %v)", stageCode, string(stageBody), err)
	}
	var stageResp struct {
		ChangeSetHash string `json:"change_set_hash"`
	}
	if err := json.Unmarshal(stageBody, &stageResp); err != nil || stageResp.ChangeSetHash == "" {
		t.Fatalf("unmarshal stageResp (%s): %v", string(stageBody), err)
	}

	key := mustReadBridgeKey(t, env)
	reqBody, _ := json.Marshal(map[string]string{
		"change_set_hash": stageResp.ChangeSetHash,
	})
	macHex := computeBridgeHMAC(key, meta.PID, sha256Hex(reqBody))

	type applyResult struct {
		code int
		body string
		err  error
	}
	results := make([]applyResult, 2)
	var wg sync.WaitGroup
	startGate := make(chan struct{})
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startGate
			c, b, rerr := unixHTTPDo(meta.Socket, http.MethodPost, "/v1/apply", reqBody, map[string]string{
				"X-Aide-HMAC": macHex,
			})
			results[idx] = applyResult{code: c, body: string(b), err: rerr}
		}(i)
	}
	close(startGate)
	wg.Wait()

	var count200, count409 int
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("apply[%d] transport err: %v", i, r.err)
		}
		switch r.code {
		case http.StatusOK:
			count200++
			var ar struct {
				Generation int `json:"generation"`
			}
			if err := json.Unmarshal([]byte(r.body), &ar); err != nil || ar.Generation != 2 {
				t.Errorf("apply[%d] 200 body = %s, want generation 2", i, r.body)
			}
		case http.StatusConflict:
			count409++
		default:
			t.Errorf("apply[%d] unexpected status %d: %s", i, r.code, r.body)
		}
	}
	if count200 != 1 || count409 != 1 {
		t.Fatalf("concurrent staged apply counts = (200:%d, 409:%d), want (1, 1); results=%+v", count200, count409, results)
	}

	if _, ok := sess.WaitForOutputCount("T5_CONC_READY", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start:\n%s", sess.Snapshot())
	}

	inspCode, inspBody, err := unixHTTPDo(meta.Socket, http.MethodGet, "/v1/inspect", nil, nil)
	if err != nil || inspCode != http.StatusOK {
		t.Fatalf("GET /v1/inspect = (%d, %v)", inspCode, err)
	}
	var insp struct {
		Generation int `json:"generation"`
	}
	if err := json.Unmarshal(inspBody, &insp); err != nil {
		t.Fatal(err)
	}
	if insp.Generation != 2 {
		t.Fatalf("final generation after concurrent staged apply = %d, want 2", insp.Generation)
	}

	// Phase 2: concurrent explicit ChangeSet applies -> one 200 (gen=3), one 409, final gen=3.
	expBody := []byte(`{"change_set":{"with_caps":["docker"]}}`)
	expMAC := computeBridgeHMAC(key, meta.PID, sha256Hex(expBody))
	expRes := make([]applyResult, 2)
	var expWG sync.WaitGroup
	expGate := make(chan struct{})
	for i := range 2 {
		expWG.Add(1)
		go func(idx int) {
			defer expWG.Done()
			<-expGate
			c, b, rerr := unixHTTPDo(meta.Socket, http.MethodPost, "/v1/apply", expBody, map[string]string{
				"X-Aide-HMAC": expMAC,
			})
			expRes[idx] = applyResult{code: c, body: string(b), err: rerr}
		}(i)
	}
	close(expGate)
	expWG.Wait()

	var exp200, exp409 int
	for i, r := range expRes {
		if r.err != nil {
			t.Fatalf("explicit apply[%d] transport err: %v", i, r.err)
		}
		switch r.code {
		case http.StatusOK:
			exp200++
		case http.StatusConflict:
			exp409++
		default:
			t.Errorf("explicit apply[%d] unexpected status %d: %s", i, r.code, r.body)
		}
	}
	if exp200 != 1 || exp409 != 1 {
		t.Fatalf("concurrent explicit apply counts = (200:%d, 409:%d), want (1, 1); results=%+v", exp200, exp409, expRes)
	}
	if _, ok := sess.WaitForOutputCount("T5_CONC_READY", 3, 10*time.Second); !ok {
		t.Fatalf("gen3 did not start:\n%s", sess.Snapshot())
	}
	inspCode2, inspBody2, err := unixHTTPDo(meta.Socket, http.MethodGet, "/v1/inspect", nil, nil)
	if err != nil || inspCode2 != http.StatusOK {
		t.Fatalf("GET /v1/inspect phase 2 = (%d, %v)", inspCode2, err)
	}
	var insp2 struct {
		Generation int `json:"generation"`
	}
	if err := json.Unmarshal(inspBody2, &insp2); err != nil {
		t.Fatal(err)
	}
	if insp2.Generation != 3 {
		t.Fatalf("final generation after concurrent explicit apply = %d, want 3", insp2.Generation)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if ecode, err := sess.WaitExit(10 * time.Second); err != nil || ecode != 0 {
		t.Fatalf("exit = %d (err=%v)", ecode, err)
	}
}

func TestTier5_StageControl_NeverAllowProjectRootTemplate(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "T5_NA_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeSandboxConfig(t, "never_allow:\n  - \"{{ .project_root }}/topsecret\"\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80)
	if _, ok := sess.WaitForOutput("T5_NA_READY", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	blockedPayload, _ := json.Marshal(map[string]any{
		"change_set": map[string]any{
			"extra_writable": []string{filepath.Join(repoDir, "topsecret")},
		},
	})
	code, body, err := unixHTTPDo(meta.Socket, http.MethodPost, "/v1/stage", blockedPayload, nil)
	if err != nil {
		t.Fatalf("POST /v1/stage blocked err: %v", err)
	}
	if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "never_allow") {
		t.Fatalf("POST /v1/stage blocked = (%d, %s), want 422 never_allow", code, string(body))
	}

	allowedPayload, _ := json.Marshal(map[string]any{
		"change_set": map[string]any{
			"extra_writable": []string{filepath.Join(repoDir, "public")},
		},
	})
	okCode, okBody, err := unixHTTPDo(meta.Socket, http.MethodPost, "/v1/stage", allowedPayload, nil)
	if err != nil || okCode != http.StatusOK {
		t.Fatalf("POST /v1/stage allowed = (%d, %s, %v), want 200", okCode, string(okBody), err)
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	if ecode, err := sess.WaitExit(10 * time.Second); err != nil || ecode != 0 {
		t.Fatalf("exit = %d (err=%v)", ecode, err)
	}
}

func TestTier5_OSC7577_VariantReconcilesWithoutCapAndClearedVariant(t *testing.T) {
	t.Parallel()

	decodeGen2Argv := func(t *testing.T, snap, outerTok string) []string {
		t.Helper()
		var gen2Frame *oscFrame
		if !waitForCondition(5*time.Second, func() bool {
			for _, f := range parseOSCFrames([]byte(snap)) {
				if f.Code == "7577" && f.Fields["clear"] != "1" && f.Fields["argv"] != "" {
					cf := f
					gen2Frame = &cf
					return true
				}
			}
			return false
		}) {
			t.Fatalf("missing Gen 2 outer OSC 7577 frame:\n%q", snap)
		}
		if !verifyOSC7577FrameMAC(*gen2Frame, outerTok) {
			t.Fatalf("Gen 2 OSC 7577 MAC verification failed")
		}
		var out []string
		for _, enc := range strings.Split(gen2Frame.Fields["argv"], ",") {
			dec, err := decodeBase64Field(enc)
			if err != nil {
				t.Fatalf("decode argv part %q: %v", enc, err)
			}
			out = append(out, dec)
		}
		return out
	}

	t.Run("without_caps_drops_variant_and_resumes_cleanly", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		outerTok := syntheticToken(32)
		env.ExtraEnv["OSC7577_TOKEN"] = outerTok
		repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
		logFile := filepath.Join(env.Root, "claude.log")
		env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "T5_VAR_READY", KeepAlive: true, EchoStdin: true})
		env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: default\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

		sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--with", "python", "--variant", "python=uv")
		if _, ok := sess.WaitForOutput("T5_VAR_READY", 10*time.Second); !ok {
			t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
		}
		meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

		snapBefore := sess.SnapshotLen()
		stdout, stderr, code := env.runAideStdin(t, repoDir, mustReadBridgeKey(t, env),
			"session", "apply", "--pid", strconv.Itoa(meta.PID), "--without", "python", "--ui-bridge-stdin")
		if code != 0 {
			t.Fatalf("session apply --without python failed (%d): stdout=%s stderr=%s", code, stdout, stderr)
		}
		if _, ok := sess.WaitForOutputAfter("T5_VAR_READY", snapBefore, 10*time.Second); !ok {
			t.Fatalf("gen2 did not start:\n%s", sess.Snapshot())
		}

		var resumeArgv []string
		if !waitForCondition(5*time.Second, func() bool {
			tail := sess.Snapshot()[snapBefore:]
			for _, f := range parseOSCFrames([]byte(tail)) {
				if f.Code == "7577" && f.Fields["clear"] != "1" && f.Fields["argv"] != "" {
					resumeArgv = decodeGen2Argv(t, tail, outerTok)
					return true
				}
			}
			return false
		}) {
			t.Fatalf("missing Gen 2 OSC 7577 frame:\n%q", sess.Snapshot()[snapBefore:])
		}
		if slices.Contains(resumeArgv, "--variant") || slices.Contains(resumeArgv, "python=uv") {
			t.Fatalf("Gen 2 OSC 7577 leaked --variant for disabled capability: %v", resumeArgv)
		}
		if !slices.Contains(resumeArgv, "--without") {
			t.Fatalf("Gen 2 OSC 7577 missing --without python: %v", resumeArgv)
		}

		_ = sess.cmd.Process.Signal(syscall.SIGHUP)
		if scode, err := sess.WaitExit(10 * time.Second); scode != 129 {
			t.Fatalf("SIGHUP exit = %d (err=%v), want 129", scode, err)
		}

		res := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, resumeArgv[1:]...)
		if _, ok := res.WaitForOutput("T5_VAR_READY", 10*time.Second); !ok {
			t.Fatalf("resumed session with emitted argv %v failed:\n%s", resumeArgv[1:], res.Snapshot())
		}
		_ = res.WriteBytes([]byte("QUIT\n"))
		if rcode, err := res.WaitExit(10 * time.Second); err != nil || rcode != 0 {
			t.Fatalf("resumed exit = %d (err=%v)", rcode, err)
		}
	})

	t.Run("cleared_variant_dropped_from_osc7577_and_resumes_cleanly", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		outerTok := syntheticToken(32)
		env.ExtraEnv["OSC7577_TOKEN"] = outerTok
		repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
		logFile := filepath.Join(env.Root, "claude.log")
		env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "T5_CLR_READY", KeepAlive: true, EchoStdin: true})
		env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: default\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

		sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, "--with", "python", "--variant", "python=uv")
		if _, ok := sess.WaitForOutput("T5_CLR_READY", 10*time.Second); !ok {
			t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
		}
		meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

		snapBefore := sess.SnapshotLen()
		key := mustReadBridgeKey(t, env)
		body := []byte(`{"change_set":{"variants":{"python":[]}}}`)
		macHex := computeBridgeHMAC(key, meta.PID, sha256Hex(body))
		code, respBody, err := unixHTTPDo(meta.Socket, http.MethodPost, "/v1/apply", body, map[string]string{
			"X-Aide-HMAC": macHex,
		})
		if err != nil || code != http.StatusOK {
			t.Fatalf("POST /v1/apply cleared variant = (%d, %s, %v)", code, string(respBody), err)
		}
		if _, ok := sess.WaitForOutputAfter("T5_CLR_READY", snapBefore, 10*time.Second); !ok {
			t.Fatalf("gen2 did not start:\n%s", sess.Snapshot())
		}

		var resumeArgv []string
		if !waitForCondition(5*time.Second, func() bool {
			tail := sess.Snapshot()[snapBefore:]
			for _, f := range parseOSCFrames([]byte(tail)) {
				if f.Code == "7577" && f.Fields["clear"] != "1" && f.Fields["argv"] != "" {
					resumeArgv = decodeGen2Argv(t, tail, outerTok)
					return true
				}
			}
			return false
		}) {
			t.Fatalf("missing Gen 2 OSC 7577 frame:\n%q", sess.Snapshot()[snapBefore:])
		}
		if slices.Contains(resumeArgv, "--variant") || slices.Contains(resumeArgv, "python=uv") {
			t.Fatalf("Gen 2 OSC 7577 leaked cleared --variant: %v", resumeArgv)
		}

		_ = sess.cmd.Process.Signal(syscall.SIGHUP)
		if scode, err := sess.WaitExit(10 * time.Second); scode != 129 {
			t.Fatalf("SIGHUP exit = %d (err=%v), want 129", scode, err)
		}

		res := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, resumeArgv[1:]...)
		if _, ok := res.WaitForOutput("T5_CLR_READY", 10*time.Second); !ok {
			t.Fatalf("resumed session with emitted argv %v failed:\n%s", resumeArgv[1:], res.Snapshot())
		}
		rmeta, _ := waitForCtlMeta(t, env, res.cmd.Process.Pid, 5*time.Second)
		inspCode, inspBody, err := unixHTTPDo(rmeta.Socket, http.MethodGet, "/v1/inspect", nil, nil)
		if err != nil || inspCode != http.StatusOK {
			t.Fatalf("GET /v1/inspect on resumed session = (%d, %v)", inspCode, err)
		}
		var insp struct {
			State struct {
				Variants map[string][]string `json:"variants"`
			} `json:"state"`
		}
		if err := json.Unmarshal(inspBody, &insp); err != nil {
			t.Fatal(err)
		}
		if len(insp.State.Variants["python"]) != 0 {
			t.Errorf("resumed session unexpectedly restored cleared python variant: %v", insp.State.Variants)
		}

		_ = res.WriteBytes([]byte("QUIT\n"))
		if rcode, err := res.WaitExit(10 * time.Second); err != nil || rcode != 0 {
			t.Fatalf("resumed exit = %d (err=%v)", rcode, err)
		}
	})
}

func TestTier5_OSC7577_ProfileCapVariantResumesCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "T5_PROF_VAR_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\ncapabilities:\n  - python\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80)
	if _, ok := sess.WaitForOutput("T5_PROF_VAR_READY", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start:\n%s", sess.Snapshot())
	}
	meta, _ := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	snapBefore := sess.SnapshotLen()
	stdout, stderr, code := env.runAideStdin(t, repoDir, mustReadBridgeKey(t, env),
		"session", "apply", "--pid", strconv.Itoa(meta.PID), "--variant", "python=uv", "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("session apply --variant python=uv failed (%d): stdout=%s stderr=%s", code, stdout, stderr)
	}
	if _, ok := sess.WaitForOutputAfter("T5_PROF_VAR_READY", snapBefore, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start:\n%s", sess.Snapshot())
	}

	var gen2Frame *oscFrame
	if !waitForCondition(5*time.Second, func() bool {
		tail := sess.Snapshot()[snapBefore:]
		for _, f := range parseOSCFrames([]byte(tail)) {
			if f.Code == "7577" && f.Fields["clear"] != "1" && f.Fields["argv"] != "" {
				cf := f
				gen2Frame = &cf
				return true
			}
		}
		return false
	}) {
		t.Fatalf("missing Gen 2 OSC 7577 frame:\n%q", sess.Snapshot()[snapBefore:])
	}
	if !verifyOSC7577FrameMAC(*gen2Frame, outerTok) {
		t.Fatalf("Gen 2 OSC 7577 MAC verification failed")
	}
	var resumeArgv []string
	for _, enc := range strings.Split(gen2Frame.Fields["argv"], ",") {
		dec, err := decodeBase64Field(enc)
		if err != nil {
			t.Fatalf("decode argv part %q: %v", enc, err)
		}
		resumeArgv = append(resumeArgv, dec)
	}
	if slices.Contains(resumeArgv, "--variant") || slices.Contains(resumeArgv, "--with") {
		t.Fatalf("Gen 2 OSC 7577 emitted orphaned --variant/--with for profile capability: %v", resumeArgv)
	}

	_ = sess.cmd.Process.Signal(syscall.SIGHUP)
	if scode, err := sess.WaitExit(10 * time.Second); scode != 129 {
		t.Fatalf("SIGHUP exit = %d (err=%v), want 129", scode, err)
	}

	res := startPTY(t, aideBin, env.envSlice(), repoDir, 24, 80, resumeArgv[1:]...)
	if _, ok := res.WaitForOutput("T5_PROF_VAR_READY", 10*time.Second); !ok {
		t.Fatalf("resumed session with emitted argv %v failed:\n%s", resumeArgv[1:], res.Snapshot())
	}
	rmeta, _ := waitForCtlMeta(t, env, res.cmd.Process.Pid, 5*time.Second)
	inspCode, inspBody, err := unixHTTPDo(rmeta.Socket, http.MethodGet, "/v1/inspect", nil, nil)
	if err != nil || inspCode != http.StatusOK {
		t.Fatalf("GET /v1/inspect on resumed session = (%d, %v)", inspCode, err)
	}
	var insp struct {
		State struct {
			Variants map[string][]string `json:"variants"`
		} `json:"state"`
		Effective struct {
			ActiveCaps []struct {
				Name     string   `json:"name"`
				Variants []string `json:"variants"`
			} `json:"active_caps"`
		} `json:"effective"`
	}
	if err := json.Unmarshal(inspBody, &insp); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(insp.State.Variants["python"], []string{"uv"}) {
		t.Errorf("resumed state.variants[python] = %v, want [uv]", insp.State.Variants["python"])
	}
	foundPython := false
	for _, c := range insp.Effective.ActiveCaps {
		if c.Name == "python" {
			foundPython = true
			if !slices.Equal(c.Variants, []string{"uv"}) {
				t.Errorf("resumed effective.active_caps[python].variants = %v, want [uv]", c.Variants)
			}
		}
	}
	if !foundPython {
		t.Errorf("resumed effective.active_caps missing python: %+v", insp.Effective.ActiveCaps)
	}

	_ = res.WriteBytes([]byte("QUIT\n"))
	if rcode, err := res.WaitExit(10 * time.Second); err != nil || rcode != 0 {
		t.Fatalf("resumed exit = %d (err=%v)", rcode, err)
	}
}
