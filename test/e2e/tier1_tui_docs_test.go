package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func envPathWithout(env *e2eEnv, binary string) string {
	var kept []string
	kept = append(kept, env.BinDir)
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, binary)); err == nil {
			continue
		}
		kept = append(kept, dir)
	}
	return strings.Join(kept, string(os.PathListSeparator))
}

// ============================================================================
// F27: Modal backdrop & smart EPERM banner
// ============================================================================

func TestTier1_F27_ModalOpensWithDimmedVTBackdrop(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "BACKDROP_LINE_ALPHA\nBACKDROP_LINE_BETA",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("BACKDROP_LINE_BETA", 10*time.Second); !ok {
		t.Fatalf("claude did not emit backdrop lines")
	}

	_ = sess.WriteBytes([]byte{0x1D}) // Ctrl+]
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("expected alt-screen enter on Ctrl+]:\n%q", sess.Snapshot())
	}
	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(sess.Snapshot())
		return strings.Contains(plain, "Tools & Folders") || strings.Contains(plain, "Agent & Provider")
	}) {
		t.Errorf("modal content did not render over backdrop:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B}) // Esc
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F27_EPERMOnSSHSuggestsSSHCapAndTabQuickStages(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	sshPath := filepath.Join(env.Home, ".ssh", "id_ed25519")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "EPERM: operation not permitted: " + sshPath,
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("id_ed25519", 10*time.Second); !ok {
		t.Fatalf("stub did not emit EPERM line")
	}

	_ = sess.WriteBytes([]byte{0x1D}) // Ctrl+]
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "ssh") && strings.Contains(plain, "tab")
	}) {
		t.Fatalf("expected smart EPERM banner suggesting ssh + Tab:\n%s", stripANSI(sess.Snapshot()))
	}

	// Tab quick-stages without immediately restarting.
	_ = sess.WriteBytes([]byte("\t"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "1 staged") || strings.Contains(plain, "staged: 1")
	}) {
		t.Errorf("expected Tab quick-stage to stage 1 change:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F27_OperationNotPermittedOnKubeSuggestsK8sAndHelm(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	kubePath := filepath.Join(env.Home, ".kube", "config")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStderr: "open " + kubePath + ": Operation not permitted",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("Operation not permitted", 10*time.Second); !ok {
		t.Fatalf("stub did not emit Operation not permitted")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "k8s") || strings.Contains(plain, "helm")
	}) {
		t.Errorf("expected smart banner suggesting k8s/helm for ~/.kube/config:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F27_ReadOnlyFileSystemOnAWSSuggestsAWS(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	awsPath := filepath.Join(env.Home, ".aws", "credentials")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStderr: "write " + awsPath + ": Read-only file system",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("Read-only file system", 10*time.Second); !ok {
		t.Fatalf("stub did not emit Read-only file system")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "aws") && strings.Contains(plain, "tab")
	}) {
		t.Errorf("expected smart banner suggesting aws + Tab:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F27_UnmappedPathTriggersPathGrantQuickStage(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	customPath := filepath.Join(env.Root, "acme-proto", "schema.json")
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStderr: "EACCES: permission denied, open '" + customPath + "'",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 110, "--agent", "claude")
	if _, ok := sess.WaitForOutput("acme-proto", 10*time.Second); !ok {
		t.Fatalf("stub did not emit EACCES path")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "acme-proto") && strings.Contains(plain, "tab")
	}) {
		t.Fatalf("expected path quick-stage banner for acme-proto:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("\t"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "1 staged") || strings.Contains(plain, "staged: 1")
	}) {
		t.Errorf("expected Tab quick-stage to stage path grant:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

// ============================================================================
// F28: Modal Tab 1: Permissions & Sandbox
// ============================================================================

func TestTier1_F28_Tab1RendersCapabilitiesScopePathsGuardsAndNetwork(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB1_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB1_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("1"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "tools & folders") &&
			(strings.Contains(plain, "caps") || strings.Contains(plain, "scope")) &&
			strings.Contains(plain, "network")
	}) {
		t.Errorf("Tab 1 missing Tools & Folders/Caps/Network view:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F28_Tab1ShowsActiveAndAvailableCapabilities(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB1_CAPS", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude", "--with", "python")
	if _, ok := sess.WaitForOutput("TAB1_CAPS", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("1"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "python") && (strings.Contains(plain, "aws") || strings.Contains(plain, "k8s"))
	}) {
		t.Errorf("Tab 1 did not list active python and available capabilities:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F28_Tab1DisplaysReadableWritableDeniedPathsAndGuards(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	roDir := filepath.Join(env.Root, "ro-docs")
	rwDir := filepath.Join(env.Root, "rw-build")
	denyDir := filepath.Join(env.Root, "secret-bin")
	for _, d := range []string{roDir, rwDir, denyDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %q: %v", d, err)
		}
	}
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB1_PATHS", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", fmt.Sprintf(`agent: claude
sandbox:
  readable: [%q]
  writable: [%q]
  denied: [%q]
`, roDir, rwDir, denyDir))

	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	sess := startPTY(t, aideBin, env.envSlice(), proj, 34, 110, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB1_PATHS", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("space:toggle", 5*time.Second)
	_ = sess.WriteBytes([]byte("]")) // Caps -> Paths

	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(sess.Snapshot())
		return strings.Contains(plain, "ro-docs") && strings.Contains(plain, "rw-build") && strings.Contains(plain, "secret-bin")
	}) {
		t.Errorf("Tab 1 Paths sub-section missing configured readable/writable/denied paths:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("]")) // Paths -> Guards
	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(sess.Snapshot())
		return strings.Contains(plain, "multiplexer")
	}) {
		t.Errorf("Tab 1 Guards sub-section missing default multiplexer guard:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F28_Tab1DisplaysNetworkModeAndAllowPorts(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB1_NET", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox:\n  network:\n    mode: outbound\n    allow_ports: [5432]\n")

	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	sess := startPTY(t, aideBin, env.envSlice(), proj, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB1_NET", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("space:toggle", 5*time.Second)
	_ = sess.WriteBytes([]byte("[")) // Caps -> Network

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "outbound") && strings.Contains(plain, "5432")
	}) {
		t.Errorf("Tab 1 missing network mode outbound / port 5432:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F28_Tab1ReflectsStagedOverridesAndRestartAppliesThem(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	extraRO := filepath.Join(env.Root, "staged-ro")
	if err := os.MkdirAll(extraRO, 0o755); err != nil {
		t.Fatalf("mkdir extraRO: %v", err)
	}
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "TAB1_APPLY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB1_APPLY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, errOut, code := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
		"--with", "k8s", "--allow-read", extraRO, "--network", "none", "--scope", "session")
	if code != 0 {
		t.Fatalf("stage failed (%d): %s", code, errOut)
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("1"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "k8s") && strings.Contains(plain, "staged")
	}) {
		t.Fatalf("Tab 1 did not show staged k8s:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("\r"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte("y\r"))
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "TAB1_APPLY") >= 2
	}) {
		t.Fatalf("child did not restart after confirming staged Tab 1 changes:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("expected gen2 AIDE_CAPS to include k8s, got %+v", gens)
	}
}

// ============================================================================
// F29: Modal Tab 2: Runtime & Route
// ============================================================================

func TestTier1_F29_Tab2RendersAutoApproveGatewayAndEnvControls(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB2_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  gw-one:
    base_url: http://127.0.0.1:18101
    harnesses: [claude]
gateway_choice:
  claude: gw-one
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB2_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("2"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "agent & provider") &&
			strings.Contains(plain, "gateway") &&
			strings.Contains(plain, "gw-one")
	}) {
		t.Errorf("Tab 2 missing Agent & Provider/Gateway content:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F29_Tab2ShowsMultipleGatewaysAndActiveRoute(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB2_GWS", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  gw-alpha:
    base_url: http://127.0.0.1:18111
    harnesses: [claude]
  gw-beta:
    base_url: http://127.0.0.1:18112
    harnesses: [claude]
gateway_choice:
  claude: gw-alpha
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB2_GWS", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("2"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(sess.Snapshot())
		return strings.Contains(plain, "gw-alpha") && strings.Contains(plain, "gw-beta")
	}) {
		t.Errorf("Tab 2 missing gw-alpha / gw-beta:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F29_Tab2GatewaySwitchPreservesResumeIDAcrossRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "TAB2_GW_SW", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
gateways:
  gw-alpha:
    base_url: http://127.0.0.1:18121
    harnesses: [claude]
  gw-beta:
    base_url: http://127.0.0.1:18122
    harnesses: [claude]
gateway_choice:
  claude: gw-alpha
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB2_GW_SW", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, errOut, code := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--gateway", "gw-beta")
	if code != 0 {
		t.Fatalf("stage --gateway failed (%d): %s", code, errOut)
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("2"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte("\r"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte("y\r"))

	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "TAB2_GW_SW") >= 2
	}) {
		t.Fatalf("child did not restart on gateway switch")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 {
		t.Fatalf("expected >= 2 gens, got %d", len(gens))
	}
	gen1SID := argValueAfter(gens[0].Args, "--session-id")
	gen2Resume := argValueAfter(gens[1].Args, "--resume")
	if gen1SID == "" || gen2Resume != gen1SID {
		t.Errorf("gateway switch broke resume ID: gen1=%q gen2=%q", gen1SID, gen2Resume)
	}
	if gens[1].Env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:18122" {
		t.Errorf("gen2 ANTHROPIC_BASE_URL = %q, want gw-beta URL", gens[1].Env["ANTHROPIC_BASE_URL"])
	}
}

func TestTier1_F29_Tab2DisplaysUntrustedProjectConfigNotice(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	repoDir := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.writeProjectConfig(t, repoDir, "capabilities:\n  - aws\n") // intentionally untrusted
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB2_UNTRUSTED", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), repoDir, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("Skip for this launch", 10*time.Second); !ok {
		t.Fatalf("expected untrusted .aide.yaml trust prompt:\n%s", sess.Snapshot())
	}
	if err := sess.WriteBytes([]byte("s\n")); err != nil {
		t.Fatalf("WriteBytes skip trust prompt: %v", err)
	}
	if _, ok := sess.WaitForOutput("TAB2_UNTRUSTED", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("2"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "untrusted")
	}) {
		t.Errorf("Tab 2 missing untrusted .aide.yaml review notice:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F29_Tab2SessionEnvAndSecretRefsNeverStorePlaintext(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	secretVal := syntheticSecret("tab2-sops")
	seedSopsStore(t, env, "work", "api_key", secretVal)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB2_SECRETS", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
credentials:
  work_key:
    backend: age
    store: work
    key: api_key
    env: [MY_API_KEY]
    agents: [claude]
default_credentials: [work_key]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB2_SECRETS", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("2"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "env") || strings.Contains(plain, "secret") || strings.Contains(plain, "sops")
	}) {
		t.Errorf("Tab 2 missing session env / secret ref section:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	for _, sf := range listSessionFiles(t, env) {
		if strings.Contains(mustReadFile(t, sf), secretVal) {
			t.Errorf("session file %q leaked plaintext secret", sf)
		}
	}
}

// ============================================================================
// F30: Modal Tab 3: Usage & Diagnostics
// ============================================================================

func TestTier1_F30_Tab3DisplaysCCUsageJSONSummary(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	ccLog := filepath.Join(env.Root, "ccusage.log")
	installCCUsageStub(t, env, ccusageStubSpec{
		LogFile:      ccLog,
		DailyCost:    4.56,
		InputTokens:  1200,
		OutputTokens: 300,
		Model:        "claude-sonnet-4-20250514",
	})
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB3_USAGE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB3_USAGE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("3"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(sess.Snapshot())
		return strings.Contains(plain, "4.56") || strings.Contains(plain, "1500") || strings.Contains(plain, "1,500")
	}) {
		t.Errorf("Tab 3 did not display ccusage summary:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if _, err := os.Stat(ccLog); err != nil {
		t.Errorf("ccusage stub was not invoked from Tab 3: %v", err)
	}
}

func TestTier1_F30_Tab3DegradesGracefullyWhenCCUsageMissing(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["PATH"] = envPathWithout(env, "ccusage")
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB3_NOCC", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB3_NOCC", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("3"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "ccusage") && (strings.Contains(plain, "not found") || strings.Contains(plain, "install"))
	}) {
		t.Errorf("Tab 3 did not show graceful missing ccusage hint:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F30_Tab3ShowsLiveEffectivePolicyAndEnvInspector(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["PATH"] = envPathWithout(env, "ccusage")
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB3_POLICY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\nenv:\n  E2E_EXPOSED_VAR: visible-123\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 100, "--agent", "claude", "--with", "k8s")
	if _, ok := sess.WaitForOutput("TAB3_POLICY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("3"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return (strings.Contains(plain, "policy") || strings.Contains(plain, "sandbox")) &&
			(strings.Contains(plain, "k8s") || strings.Contains(plain, "e2e_exposed_var"))
	}) {
		t.Errorf("Tab 3 missing live policy/env inspector:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F30_Tab3PressingDWritesRedactedDiagnoseReportWithoutRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["PATH"] = envPathWithout(env, "ccusage")
	secretVal := syntheticSecret("diag-tab3")
	seedSopsStore(t, env, "work", "api_tok", secretVal)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "TAB3_DIAG", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", `agent: claude
sandbox: false
credentials:
  work_tok:
    backend: age
    store: work
    key: api_tok
    env: [SECRET_API_TOK]
    agents: [claude]
default_credentials: [work_tok]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB3_DIAG", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("3"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte("d"))

	if !waitForCondition(5*time.Second, func() bool {
		return len(findDiagnoseReports(t, env)) >= 1
	}) {
		t.Fatalf("pressing 'd' on Tab 3 did not create diagnose report:\n%s", stripANSI(sess.Snapshot()))
	}

	reports := findDiagnoseReports(t, env)
	assertFileMode(t, reports[0], 0o600)
	if strings.Contains(mustReadFile(t, reports[0]), secretVal) {
		t.Errorf("Tab 3 diagnose report leaked secret value")
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("pressing 'd' on Tab 3 unexpectedly restarted child (%d generations)", len(gens))
	}
}

func TestTier1_F30_Tab3ZeroRestartLeavesChildResponsiveAfterEsc(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["PATH"] = envPathWithout(env, "ccusage")
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB3_PING", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB3_PING", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("3"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte("d"))
	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)

	_ = sess.WriteBytes([]byte("ZERO_RESTART_OK\n"))
	if _, ok := sess.WaitForOutput("ECHO:ZERO_RESTART_OK", 5*time.Second); !ok {
		t.Errorf("child unresponsive after Tab 3 diagnose + Esc")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

// ============================================================================
// F31: Modal Tab 4: Active Sessions
// ============================================================================

func TestTier1_F31_Tab4ListsCurrentSessionFromMetaJSON(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB4_ONE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB4_ONE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("4"))

	pidStr := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(sess.Snapshot())
		return strings.Contains(plain, pidStr) && strings.Contains(plain, "claude")
	}) {
		t.Errorf("Tab 4 missing active session PID %s:\n%s", pidStr, stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F31_Tab4ListsConcurrentSecondSessionWithPaneIDs(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB4_SESS", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	env.ExtraEnv["TMUX_PANE"] = "%11"
	sess1 := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess1.WaitForOutput("TAB4_SESS", 10*time.Second); !ok {
		t.Fatalf("sess1 did not start")
	}
	waitForCtlMeta(t, env, sess1.cmd.Process.Pid, 5*time.Second)

	env.ExtraEnv["TMUX_PANE"] = "%22"
	env.ExtraEnv["REX_BLOCK"] = "block:tab4-peer"
	sess2 := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess2.WaitForOutput("TAB4_SESS", 10*time.Second); !ok {
		t.Fatalf("sess2 did not start")
	}
	waitForCtlMeta(t, env, sess2.cmd.Process.Pid, 5*time.Second)

	_ = sess1.WriteBytes([]byte{0x1D})
	_, _ = sess1.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess1.WriteBytes([]byte("4"))

	pid1 := fmt.Sprintf("%d", sess1.cmd.Process.Pid)
	pid2 := fmt.Sprintf("%d", sess2.cmd.Process.Pid)
	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(sess1.Snapshot())
		return strings.Contains(plain, pid1) && strings.Contains(plain, pid2)
	}) {
		t.Errorf("Tab 4 did not list both concurrent sessions (%s, %s):\n%s", pid1, pid2, stripANSI(sess1.Snapshot()))
	}

	_ = sess1.WriteBytes([]byte{0x1B})
	_, _ = sess1.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess1.WriteBytes([]byte("QUIT\n"))
	_ = sess2.WriteBytes([]byte("QUIT\n"))
	_, _ = sess1.WaitExit(10 * time.Second)
	_, _ = sess2.WaitExit(10 * time.Second)
}

func TestTier1_F31_Tab4ShowsStagedChangeIndicator(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB4_STAGED", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB4_STAGED", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, errOut, code := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--with", "k8s")
	if code != 0 {
		t.Fatalf("stage failed (%d): %s", code, errOut)
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("4"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "staged") || strings.Contains(plain, "pending")
	}) {
		t.Errorf("Tab 4 missing staged indicator:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F31_Tab4IgnoresDeadPIDMetaJSON(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	staleDir := filepath.Join(env.stateDir(), "ctl", "999999")
	if err := os.MkdirAll(staleDir, 0o700); err != nil {
		t.Fatalf("mkdir stale ctl: %v", err)
	}
	staleJSON := `{"schema_version":1,"pid":999999,"start_time":1,"aide_session_id":"dead-uuid","harness":"codex","cwd":"/tmp"}`
	if err := os.WriteFile(filepath.Join(staleDir, "meta.json"), []byte(staleJSON), 0o600); err != nil {
		t.Fatalf("write stale meta.json: %v", err)
	}

	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "TAB4_PRUNE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB4_PRUNE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("4"))

	pidStr := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Contains(stripANSI(sess.Snapshot()), pidStr)
	}) {
		t.Fatalf("Tab 4 did not render live PID %s", pidStr)
	}
	if strings.Contains(stripANSI(sess.Snapshot()), "999999") {
		t.Errorf("Tab 4 displayed dead PID 999999:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F31_Tab4ReadOnlyViewRestoresCleanlyOnEsc(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "TAB4_RO", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB4_RO", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("4"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc from Tab 4 did not exit alt-screen")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("Tab 4 unexpectedly triggered restart (%d gens)", len(gens))
	}
}

// ============================================================================
// F32: Modal footer, restart gate & Ctrl+O
// ============================================================================

func TestTier1_F32_FooterDisplaysStagedCountAcrossStageAndDiscard(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "FOOTER_COUNT", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("FOOTER_COUNT", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	pidStr := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	_, serr, scode := env.runAide(t, env.Root, "session", "stage", "--pid", pidStr, "--with", "k8s")
	if scode != 0 {
		t.Fatalf("stage failed (%d): %s", scode, serr)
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
		return strings.Contains(plain, "1 staged") || strings.Contains(plain, "staged: 1")
	}) {
		t.Errorf("footer missing 1 staged count:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_, derr, dcode := env.runAide(t, env.Root, "session", "discard", "--pid", pidStr)
	if dcode != 0 {
		t.Fatalf("discard failed (%d): %s", dcode, derr)
	}

	// Re-open modal after discard and verify staged count cleared (0 staged / no 1 staged).
	_ = sess.WriteBytes([]byte{0x1D})
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "\x1b[?1049h") >= 2
	}) {
		t.Fatalf("modal did not re-open after discard")
	}
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		if idxAlt < 0 {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		hasModal := strings.Contains(plain, "tools & folders") || strings.Contains(plain, "agent & provider") ||
			strings.Contains(plain, "0 staged") || strings.Contains(plain, "staged: 0")
		return hasModal && !strings.Contains(plain, "1 staged") && !strings.Contains(plain, "staged: 1")
	}) {
		t.Errorf("footer still showed 1 staged (or did not clear) after discard:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	_ = waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "\x1b[?1049l") >= 2
	})
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F32_EnterShowsDiffAndResumeCmdBeforeConfirm(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "GATE_DIFF", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("GATE_DIFF", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, serr, scode := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--with", "k8s")
	if scode != 0 {
		t.Fatalf("stage failed (%d): %s", scode, serr)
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
		return strings.Contains(plain, "tools & folders") || strings.Contains(plain, "1 staged")
	}) {
		t.Fatalf("modal did not render before Enter:\n%s", stripANSI(sess.Snapshot()))
	}

	enterOffset := len(sess.Snapshot())
	_ = sess.WriteBytes([]byte("\r"))

	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if len(snap) <= enterOffset {
			return false
		}
		plain := strings.ToLower(stripANSI(snap[enterOffset:]))
		return strings.Contains(plain, "k8s") &&
			(strings.Contains(plain, "--resume") || strings.Contains(plain, "confirm") || strings.Contains(plain, "y/n"))
	}) {
		t.Errorf("Enter restart gate missing diff/resume confirmation after Enter:\n%s", stripANSI(sess.Snapshot()))
	}

	// Cancelling confirmation must NOT restart child.
	_ = sess.WriteBytes([]byte{0x1B})
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	if gens := parseStubLogGenerations(t, logFile); len(gens) != 1 {
		t.Errorf("cancelled confirmation restarted child (%d gens)", len(gens))
	}
}

func TestTier1_F32_ConfirmingHumanRestartGateRestartsChild(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "GATE_EXEC", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("GATE_EXEC", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	_, serr, scode := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--with", "aws")
	if scode != 0 {
		t.Fatalf("stage failed (%d): %s", scode, serr)
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("\r"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte("y\r"))

	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "GATE_EXEC") >= 2
	}) {
		t.Fatalf("child did not restart after confirming restart gate")
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 || !strings.Contains(gens[1].Env["AIDE_CAPS"], "aws") {
		t.Errorf("expected gen2 with aws after restart gate confirmation, got %+v", gens)
	}
}

func TestTier1_F32_EscRestoresChildVTOutputEmittedDuringModalOpen(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	script := `#!/bin/sh
printf 'BEFORE_MODAL\n'
while IFS= read -r line; do
  if [ "$line" = "BG_BURST" ]; then
    sleep 0.25
    printf 'DURING_MODAL_VT_LINE\n'
  fi
  [ "$line" = "QUIT" ] && break
done
`
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write claude script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("BEFORE_MODAL", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte("BG_BURST\n"))
	_ = sess.WriteBytes([]byte{0x1D}) // Enter ModalOpen before DURING_MODAL_VT_LINE fires
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	time.Sleep(450 * time.Millisecond)

	snapBeforeEsc := sess.Snapshot()
	idxAlt := strings.LastIndex(snapBeforeEsc, "\x1b[?1049h")
	if idxAlt >= 0 && strings.Contains(snapBeforeEsc[idxAlt:], "DURING_MODAL_VT_LINE") {
		t.Errorf("child PTY leaked directly to stdout while ModalOpen was active")
	}

	_ = sess.WriteBytes([]byte{0x1B}) // Esc triggers FormatterFormatVT replay
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc did not leave alt-screen")
	}
	if !waitForCondition(5*time.Second, func() bool {
		after := sess.Snapshot()
		idxExit := strings.LastIndex(after, "\x1b[?1049l")
		return idxExit >= 0 && strings.Contains(stripANSI(after[idxExit:]), "DURING_MODAL_VT_LINE")
	}) {
		t.Errorf("FormatterFormatVT restore after Esc missed DURING_MODAL_VT_LINE:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

func TestTier1_F32_CtrlOHandsOffToStandaloneDashboard(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "CTRL_O_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CTRL_O_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("O"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "overview") &&
			(strings.Contains(plain, "tools & integrations") || strings.Contains(plain, "health & sync") || strings.Contains(plain, "usage & cost"))
	}) {
		t.Errorf("O did not hand off to Standalone Dashboard:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("q"))
	time.Sleep(150 * time.Millisecond)
	_ = sess.WriteBytes([]byte{0x1B})
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

// ============================================================================
// F33: Standalone TUI (aide config, aide setup, aide init --ui)
// ============================================================================

func TestTier1_F33_AideConfigOpensFiveAreaDashboardAndQuitsOnQ(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 110, "config")
	if !waitForCondition(10*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "overview") &&
			strings.Contains(plain, "tools & integrations") &&
			strings.Contains(plain, "health & sync") &&
			strings.Contains(plain, "usage & cost")
	}) {
		t.Fatalf("aide config did not render SPA dashboard:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte("q"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("aide config quit on 'q' exited %d (err=%v)", code, err)
	}
}

func TestTier1_F33_AideConfigNavigatesAreasWithCCUsageAndQuitsOnCtrlC(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	installCCUsageStub(t, env, ccusageStubSpec{DailyCost: 9.87, InputTokens: 2000, OutputTokens: 500})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 110, "config")
	if !waitForCondition(10*time.Second, func() bool {
		return strings.Contains(strings.ToLower(stripANSI(sess.Snapshot())), "overview")
	}) {
		t.Fatalf("aide config did not render")
	}

	// Esc focuses the sidebar; 'k' wraps directly from Overview to Usage & Cost.
	_ = sess.WriteBytes([]byte{0x1B})
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("k"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := stripANSI(sess.Snapshot())
		return strings.Contains(plain, "9.87") || strings.Contains(plain, "2500") || strings.Contains(plain, "2,500")
	}) {
		t.Errorf("aide config Usage & Cost route did not show ccusage spend:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x03}) // Ctrl+C
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("aide config Ctrl+C exited %d (err=%v)", code, err)
	}
}

func TestTier1_F33_AideInitUIOpensOnboardingWizard(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 110, "init", "--ui")
	if !waitForCondition(10*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "first-run setup") || strings.Contains(plain, "choose your ai agent")
	}) {
		t.Fatalf("aide init --ui did not open First-Run Setup modal:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("q"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("aide init --ui exit = %d (err=%v)", code, err)
	}
}

func TestTier1_F33_AideSetupOpensDashboardOnTTY(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 110, "setup")
	if !waitForCondition(10*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "first-run setup") || strings.Contains(plain, "overview")
	}) {
		t.Fatalf("aide setup did not launch dashboard on TTY:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("q"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("aide setup quit exited %d (err=%v)", code, err)
	}
}

func TestTier1_F33_ExistingNonUIAideInitAndForcePreserved(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	_, stderr, code := env.runAideStdin(t, env.Root, "\nn\n", "init")
	if code != 0 {
		t.Fatalf("non-UI aide init failed (%d): %s", code, stderr)
	}
	cfgPath := filepath.Join(env.configDir(), "config.yaml")
	profPath := filepath.Join(env.configDir(), "profiles", "default.yaml")
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("missing config.yaml after aide init: %v", err)
	}
	if _, err := os.Stat(profPath); err != nil {
		t.Fatalf("missing profiles/default.yaml after aide init: %v", err)
	}

	stdout2, stderr2, code2 := env.runAideStdin(t, env.Root, "\nn\n", "init", "--force")
	if code2 != 0 {
		t.Fatalf("non-UI aide init --force failed (%d): %s", code2, stderr2)
	}
	if _, err := os.Stat(cfgPath + ".bak"); !os.IsNotExist(err) {
		t.Errorf("must not write config.yaml.bak inside configDir")
	}
	backupsDir := filepath.Join(env.stateDir(), "backups")
	entries, err := os.ReadDir(backupsDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 backup directory in %s after aide init --force, got err=%v len=%d\nstdout:\n%s", backupsDir, err, len(entries), stdout2)
	}
	bdir := filepath.Join(backupsDir, entries[0].Name())
	for _, rel := range []string{"config.yaml", filepath.Join("profiles", "default.yaml")} {
		if _, err := os.Stat(filepath.Join(bdir, rel)); err != nil {
			t.Errorf("missing %s in full backup %s: %v", rel, bdir, err)
		}
	}
}

// ============================================================================
// F35: Documentation synchronization
// ============================================================================

func TestTier1_F35_CLIReferenceCoversAllNewCommandsAndFlags(t *testing.T) {
	t.Parallel()
	doc := mustReadFile(t, filepath.Join(repoRoot, "docs", "cli-reference.md"))
	required := []string{
		"--resume",
		"--no-session-host",
		"session-track",
		"aide session",
		"inspect",
		"stage",
		"apply",
		"discard",
		"--open-tui",
		"--ui-bridge-stdin",
		"aide restart",
		"--restart",
		"aide mux",
		"aide config",
		"aide setup",
		"--ui",
	}
	for _, tok := range required {
		if !strings.Contains(doc, tok) {
			t.Errorf("docs/cli-reference.md missing %q", tok)
		}
	}
}

func TestTier1_F35_ConfigurationDocsCoverTUIKeyAndDefaults(t *testing.T) {
	t.Parallel()
	doc := mustReadFile(t, filepath.Join(repoRoot, "docs", "configuration.md"))
	lower := strings.ToLower(doc)
	for _, tok := range []string{"tui_key", "ctrl+]", "preferences"} {
		if !strings.Contains(lower, tok) {
			t.Errorf("docs/configuration.md missing %q", tok)
		}
	}
}

func TestTier1_F35_SandboxDocsCoverAideControlMultiplexerAndRunNarrowing(t *testing.T) {
	t.Parallel()
	doc := mustReadFile(t, filepath.Join(repoRoot, "docs", "sandbox.md"))
	lower := strings.ToLower(doc)
	for _, tok := range []string{
		"aide-control",
		"multiplexer",
		"rex",
		"herdr",
		"tmux",
		"wezterm",
		"zellij",
		"kitty",
		"/run",
	} {
		if !strings.Contains(lower, tok) {
			t.Errorf("docs/sandbox.md missing %q", tok)
		}
	}
	for _, stale := range []string{"13 built-in guards", "11 guards active out of the box", "11 guards active by default"} {
		if strings.Contains(lower, stale) {
			t.Errorf("docs/sandbox.md still contains stale %q", stale)
		}
	}
}

func TestTier1_F35_CapabilitiesDocsCoverSixMuxCapabilitiesAndCurrentCount(t *testing.T) {
	t.Parallel()
	doc := mustReadFile(t, filepath.Join(repoRoot, "docs", "capabilities.md"))
	lower := strings.ToLower(doc)
	for _, muxCap := range []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"} {
		if !strings.Contains(lower, "`"+muxCap+"`") {
			t.Errorf("docs/capabilities.md missing multiplexer capability `%s`", muxCap)
		}
	}
	if strings.Contains(doc, "24 built-in capabilities") {
		t.Errorf("docs/capabilities.md still contains stale '24 built-in capabilities'")
	}
}

func TestTier1_F35_DesignAndReadmeSyncedWithArchitectureAndCurrentCounts(t *testing.T) {
	t.Parallel()
	readme := mustReadFile(t, filepath.Join(repoRoot, "README.md"))
	design := mustReadFile(t, filepath.Join(repoRoot, "DESIGN.md"))

	readmeLower := strings.ToLower(readme)
	for _, tok := range []string{"ctrl+]", "--resume", "aide config", "aide session", "aide mux", "libghostty"} {
		if !strings.Contains(readmeLower, tok) {
			t.Errorf("README.md missing %q", tok)
		}
	}
	for _, stale := range []string{"11 guards active by default", "11 guards active out of the box", "24 built-in capabilities"} {
		if strings.Contains(readmeLower, stale) {
			t.Errorf("README.md still contains stale phrase %q", stale)
		}
	}

	designLower := strings.ToLower(design)
	for _, tok := range []string{
		"sessionhost",
		"sessionctl",
		"libghostty",
		"aide-control",
		"multiplexer",
		"7577",
		"7501",
	} {
		if !strings.Contains(designLower, tok) {
			t.Errorf("DESIGN.md missing %q", tok)
		}
	}
	// Verify Platform Support does not leave Linux Landlock/bwrap marked Planned.
	if slices.ContainsFunc(strings.Split(designLower, "\n"), func(line string) bool {
		return strings.Contains(line, "landlock") && strings.Contains(line, "planned")
	}) {
		t.Errorf("DESIGN.md still marks Linux Landlock as Planned")
	}
}
