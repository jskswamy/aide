package e2e_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
		return strings.Contains(plain, "3 Tools") || strings.Contains(plain, "Active Tools & Integrations")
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
	_ = sess.WriteBytes([]byte("3"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "active tools & integrations") &&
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
	_ = sess.WriteBytes([]byte("3"))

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
	_ = sess.WriteBytes([]byte("3"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "k8s") && strings.Contains(plain, "staged")
	}) {
		t.Fatalf("Tab 1 did not show staged k8s:\n%s", stripANSI(sess.Snapshot()))
	}

	enterOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()[enterOff:]))
		return strings.Contains(plain, "confirm") || strings.Contains(plain, "y/n") || strings.Contains(plain, "--resume")
	}) {
		t.Fatalf("Tab 1 restart confirmation gate did not appear:\n%s", stripANSI(sess.Snapshot()[enterOff:]))
	}
	restartOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))
	if _, ok := sess.WaitForRestartMarker(restartOff, "TAB1_APPLY", 5*time.Second); !ok {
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
    url: http://127.0.0.1:18101
    agents: [claude]
gateway_choice:
  claude: gw-one
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB2_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("4"))

	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return (strings.Contains(plain, "runtime overview") || strings.Contains(plain, "agent & provider")) &&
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
    url: http://127.0.0.1:18111
    agents: [claude]
  gw-beta:
    url: http://127.0.0.1:18112
    agents: [claude]
gateway_choice:
  claude: gw-alpha
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("TAB2_GWS", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}

	_ = sess.WriteBytes([]byte{0x1D})
	_, _ = sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	_ = sess.WriteBytes([]byte("4"))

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
    url: http://127.0.0.1:18121
    agents: [claude]
  gw-beta:
    url: http://127.0.0.1:18122
    agents: [claude]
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
	tab2Off := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("4"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()[tab2Off:]))
		return strings.Contains(plain, "gw-beta") || strings.Contains(plain, "gateway")
	}) {
		t.Fatalf("Tab 2 did not render:\n%s", stripANSI(sess.Snapshot()[tab2Off:]))
	}
	enterOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()[enterOff:]))
		return strings.Contains(plain, "confirm") || strings.Contains(plain, "y/n") || strings.Contains(plain, "--resume")
	}) {
		t.Fatalf("Tab 2 restart confirmation gate did not appear:\n%s", stripANSI(sess.Snapshot()[enterOff:]))
	}
	restartOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))

	if _, ok := sess.WaitForRestartMarker(restartOff, "TAB2_GW_SW", 5*time.Second); !ok {
		t.Fatalf("child did not restart on gateway switch:\n%s", stripANSI(sess.Snapshot()))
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
	_ = sess.WriteBytes([]byte("4"))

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
	_ = sess.WriteBytes([]byte("4"))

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
	_ = sess.WriteBytes([]byte("5"))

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
	_ = sess.WriteBytes([]byte("5"))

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
	_ = sess.WriteBytes([]byte("5"))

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
	_ = sess.WriteBytes([]byte("5"))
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
	_ = sess.WriteBytes([]byte("5"))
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
	_ = sess.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("["))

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
	_ = sess1.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = sess1.WriteBytes([]byte("["))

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
	_ = sess.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("["))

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
	_ = sess.WriteBytes([]byte("2"))
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("["))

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
	_ = sess.WriteBytes([]byte("2"))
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
	enterOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("\r"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()[enterOff:]))
		return strings.Contains(plain, "confirm") || strings.Contains(plain, "y/n") || strings.Contains(plain, "--resume")
	}) {
		t.Fatalf("restart confirmation gate did not appear:\n%s", stripANSI(sess.Snapshot()[enterOff:]))
	}
	restartOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("y\r"))

	if _, ok := sess.WaitForRestartMarker(restartOff, "GATE_EXEC", 5*time.Second); !ok {
		t.Fatalf("child did not restart after confirming restart gate:\n%s", stripANSI(sess.Snapshot()))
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
	trigger1File := filepath.Join(env.Root, "emit-trigger-1")
	trigger2File := filepath.Join(env.Root, "emit-trigger-2")
	b0 := base64.StdEncoding.EncodeToString([]byte("claude"))
	b1 := base64.StdEncoding.EncodeToString([]byte("--session"))
	argv1 := b0 + "," + b1 + "," + base64.StdEncoding.EncodeToString([]byte("vt-barrier-1"))
	argv2 := b0 + "," + b1 + "," + base64.StdEncoding.EncodeToString([]byte("vt-barrier-2"))
	script := fmt.Sprintf(`#!/bin/sh
emit_osc() {
  ts=$(date +%%s)
  body="pid=$$:time=$ts:argv=$1"
  mac=''
  if command -v openssl >/dev/null 2>&1; then
    mac=$(printf '%%s:%%s' "$body" "$OSC7577_TOKEN" | openssl dgst -sha256 -r | awk '{print $1}')
  elif command -v shasum >/dev/null 2>&1; then
    mac=$(printf '%%s:%%s' "$body" "$OSC7577_TOKEN" | shasum -a 256 | awk '{print $1}')
  elif command -v sha256sum >/dev/null 2>&1; then
    mac=$(printf '%%s:%%s' "$body" "$OSC7577_TOKEN" | sha256sum | awk '{print $1}')
  fi
  if [ -n "$mac" ]; then
    printf '\033]7577;%%s:mac=%%s\033\\' "$body" "$mac"
  fi
}
printf 'BEFORE_MODAL\n'
while IFS= read -r line; do
  if [ "$line" = "BG_BURST" ]; then
    while [ ! -f %s ]; do sleep 0.01; done
    printf 'DURING_MODAL_VT_LINE\n'
    emit_osc %s
    while [ ! -f %s ]; do sleep 0.01; done
    emit_osc %s
  fi
  [ "$line" = "QUIT" ] && break
done
`, shellQuote(trigger1File), shellQuote(argv1), shellQuote(trigger2File), shellQuote(argv2))
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write claude script: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("BEFORE_MODAL", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	_, metaPath := waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	hasMetaSessionID := func(want string) bool {
		raw, rerr := os.ReadFile(metaPath)
		if rerr != nil {
			return false
		}
		var m ctlMeta
		return json.Unmarshal(raw, &m) == nil && m.HarnessSessionID == want
	}

	_ = sess.WriteBytes([]byte("BG_BURST\n"))
	_ = sess.WriteBytes([]byte{0x1D}) // Enter ModalOpen before DURING_MODAL_VT_LINE fires
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	// Two-phase OSC 7577 barrier through outputPump: seeing vt-barrier-1 proves
	// outputPump read the chunk containing DURING_MODAL_VT_LINE, and releasing
	// trigger2File -> seeing vt-barrier-2 proves outputPump completed a full
	// forwardChildOutput -> shadowVT.WriteAndShouldEmit cycle before the next Read.
	if err := os.WriteFile(trigger1File, nil, 0o600); err != nil {
		t.Fatalf("write trigger1 file: %v", err)
	}
	if !waitForCondition(5*time.Second, func() bool { return hasMetaSessionID("vt-barrier-1") }) {
		t.Fatalf("sessionhost did not process first OSC 7577 barrier after DURING_MODAL_VT_LINE")
	}
	if err := os.WriteFile(trigger2File, nil, 0o600); err != nil {
		t.Fatalf("write trigger2 file: %v", err)
	}
	if !waitForCondition(5*time.Second, func() bool { return hasMetaSessionID("vt-barrier-2") }) {
		t.Fatalf("sessionhost did not complete shadowVT write before second OSC 7577 barrier")
	}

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

	quitOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte("q"))
	if !waitForCondition(5*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()[quitOff:]))
		return strings.Contains(plain, "permissions") || strings.Contains(plain, "runtime") || strings.Contains(plain, "esc")
	}) {
		t.Fatalf("modal did not resume after quitting embedded dashboard:\n%s", stripANSI(sess.Snapshot()[quitOff:]))
	}
	exitOff := sess.SnapshotLen()
	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutputAfter("\x1b[?1049l", exitOff, 5*time.Second); !ok {
		t.Fatalf("modal did not exit alt-screen after Esc:\n%s", stripANSI(sess.Snapshot()[exitOff:]))
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
}

// ============================================================================
// F33: Standalone TUI (aide config, aide config setup, aide init --ui)
// ============================================================================

func TestTier1_F33_AideConfigOpensFiveAreaDashboardAndQuitsOnQ(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 110, "config", "--manual")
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

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 110, "config", "--manual")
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

func TestTier1_F33_AideConfigSetupOpensDashboardOnTTY(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 32, 110, "config", "setup")
	if !waitForCondition(10*time.Second, func() bool {
		plain := strings.ToLower(stripANSI(sess.Snapshot()))
		return strings.Contains(plain, "first-run setup") || strings.Contains(plain, "overview")
	}) {
		t.Fatalf("aide config setup did not launch dashboard on TTY:\n%s", stripANSI(sess.Snapshot()))
	}

	_ = sess.WriteBytes([]byte{0x1B})
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("q"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("aide config setup quit exited %d (err=%v)", code, err)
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
		"aide session open",
		"--tab",
		"--section",
		"--open-tui",
		"--ui-bridge-stdin",
		"aide restart",
		"--restart",
		"aide mux",
		"aide config",
		"aide config setup",
		"--ui",
		"--no-ui",
		"--compact",
		"--verbose",
		"aide statusline",
		"--module",
		"issues",
		"statusline.enabled",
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
	for _, tok := range []string{
		"tui_key",
		"ctrl+]",
		"preferences",
		"show_info",
		"always",
		"warnings",
		"off",
		"bindings.info",
		"statusline.enabled",
	} {
		if !strings.Contains(lower, tok) {
			t.Errorf("docs/configuration.md missing %q", tok)
		}
	}
}

func TestTier1_F35_TUIDesignSystemCoversResponsiveAndLaunchHUD(t *testing.T) {
	t.Parallel()
	doc := mustReadFile(t, filepath.Join(repoRoot, "docs", "tui-design-system.md"))
	lower := strings.ToLower(doc)
	for _, tok := range []string{
		"statusview",
		"doctorview",
		"launchhud",
		"1 ask",
		"2 switch",
		"6 health",
		"altscreen",
	} {
		if !strings.Contains(lower, tok) {
			t.Errorf("docs/tui-design-system.md missing %q", tok)
		}
	}
	for _, dims := range [][2]string{{"40×12", "40x12"}, {"80×24", "80x24"}, {"120×34", "120x34"}, {"180×45", "180x45"}} {
		if !strings.Contains(lower, dims[0]) && !strings.Contains(lower, dims[1]) {
			t.Errorf("docs/tui-design-system.md missing responsive breakpoint %s", dims[0])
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
	for _, tok := range []string{
		"ctrl+]",
		"--resume",
		"aide config",
		"aide session",
		"aide mux",
		"libghostty",
		"aide status",
		"aide which",
		"aide doctor",
		"aide statusline",
		"show_info",
		"1 ask",
		"2 switch",
		"6 health",
	} {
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
		"status.snapshot",
		"evaluatedoctor",
		"launchhud",
		"open-modal",
		"initialinput",
		"$tmux",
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

// ============================================================================
// Unified status/which, doctor, Launch HUD, 5:Status, session open, statusline
// ============================================================================

func TestTier1_UnifiedStatus_SandboxOnPTYNonBlockingAndDoctorExitCodes(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.ExtraEnv["AIDE_SANDBOX"] = "on"

	for _, tc := range []struct {
		args  []string
		wants []string
	}{
		{[]string{"status"}, []string{"default", "Routing & Identity", "Isolation & Guards"}},
		{[]string{"which"}, []string{"default", "claude", "Sandbox"}},
		{[]string{"doctor"}, []string{"Doctor", "0 errors", "default"}},
	} {
		sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 90, tc.args...)
		code, err := sess.WaitExit(8 * time.Second)
		plain := stripANSI(sess.Snapshot())
		if err != nil || code != 0 {
			t.Fatalf("aide %v inside AIDE_SANDBOX=on PTY exited %d (err=%v)\nout:\n%s", tc.args, code, err, plain)
		}
		if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
			t.Errorf("aide %v inside AIDE_SANDBOX=on must not enter alt-screen", tc.args)
		}
		for _, want := range tc.wants {
			if !strings.Contains(plain, want) {
				t.Errorf("aide %v inside AIDE_SANDBOX=on missing %q:\n%s", tc.args, want, plain)
			}
		}
	}

	// Clean doctor check passes; introducing an unknown agent returns exit 1 inside PTY too.
	env.writeProfile(t, "default", "agent: unknown-agent-xyz\nsandbox: false\n")
	badSess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 90, "doctor")
	badCode, _ := badSess.WaitExit(8 * time.Second)
	badPlain := stripANSI(badSess.Snapshot())
	if badCode != 1 {
		t.Errorf("aide doctor with unknown agent inside AIDE_SANDBOX=on PTY exited %d, want 1\nout:\n%s", badCode, badPlain)
	}
	if !strings.Contains(badPlain, "unknown-agent-xyz") {
		t.Errorf("aide doctor failure output missing %q:\n%s", "unknown-agent-xyz", badPlain)
	}
	if strings.Contains(badSess.Snapshot(), "\x1b[?1049h") {
		t.Errorf("aide doctor with error inside AIDE_SANDBOX=on must not enter alt-screen")
	}

	// Outside AIDE_SANDBOX=on, --no-ui and --compact on a real PTY also render static output without alt-screen.
	outerEnv := newE2EEnv(t)
	outerEnv.installStub(t, stubSpec{Name: "claude"})
	outerEnv.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	outerEnv.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	for _, tc := range []struct {
		args  []string
		wants []string
	}{
		{[]string{"status", "--no-ui"}, []string{"default", "Routing & Identity", "Isolation & Guards"}},
		{[]string{"status", "--compact"}, []string{"aide · default", "claude", "Sandbox"}},
	} {
		sess := startPTY(t, aideBin, outerEnv.envSlice(), outerEnv.Root, 24, 90, tc.args...)
		code, err := sess.WaitExit(8 * time.Second)
		plain := stripANSI(sess.Snapshot())
		if err != nil || code != 0 {
			t.Fatalf("aide %v in outer PTY exited %d (err=%v)\nout:\n%s", tc.args, code, err, plain)
		}
		if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
			t.Errorf("aide %v must not enter alt-screen", tc.args)
		}
		for _, want := range tc.wants {
			if !strings.Contains(plain, want) {
				t.Errorf("aide %v missing %q:\n%s", tc.args, want, plain)
			}
		}
	}
}

func TestTier1_UnifiedStatus_ModalTab5StatusAndSessionOpen(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "STATUS_TAB_READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\npreferences:\n  show_info: off\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 30, 100, "--agent", "claude")
	if _, ok := sess.WaitForOutput("STATUS_TAB_READY", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

	// Ctrl+] opens modal; keys 2, 3, 4, 1 switch between Tabs 1..4 body content, and key 5 opens Tab 5:Status.
	if err := sess.WriteBytes([]byte{0x1D}); err != nil {
		t.Fatalf("write Ctrl+]: %v", err)
	}
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open on Ctrl+]")
	}

	for _, tc := range []struct {
		key   string
		wants []string
	}{
		{"4", []string{"overview", "gateways"}},
		{"5", []string{"all profiles", "breakdown", "diagnostics"}},
		{"2", []string{"new conversation", "current", "session"}},
		{"3", []string{"caps", "network", "tools & integrations"}},
		{"6", []string{"posture & live", "health & doctor", "diagnostics", "default", "disabled"}},
	} {
		offset := len(sess.Snapshot())
		if err := sess.WriteBytes([]byte(tc.key)); err != nil {
			t.Fatalf("write key %q: %v", tc.key, err)
		}
		if !waitForCondition(5*time.Second, func() bool {
			snap := sess.Snapshot()
			if len(snap) <= offset {
				return false
			}
			delta := strings.ToLower(stripANSI(snap[offset:]))
			for _, w := range tc.wants {
				if !strings.Contains(delta, w) {
					return false
				}
			}
			return true
		}) {
			t.Fatalf("key %q did not render %v in tab delta:\n%s", tc.key, tc.wants, stripANSI(sess.Snapshot()[offset:]))
		}
	}

	prevLeaveCount := strings.Count(sess.Snapshot(), "\x1b[?1049l")
	if err := sess.WriteBytes([]byte{0x1B}); err != nil {
		t.Fatalf("write Esc: %v", err)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "\x1b[?1049l") > prevLeaveCount
	}) {
		t.Fatalf("Esc did not close modal")
	}

	// Ctrl+B i outside $TMUX opens Tab 5:Status directly.
	prevAltCount := strings.Count(sess.Snapshot(), "\x1b[?1049h")
	prevLeaveCount = strings.Count(sess.Snapshot(), "\x1b[?1049l")
	if err := sess.WriteBytes([]byte{0x02, 'i'}); err != nil {
		t.Fatalf("write Ctrl+B i: %v", err)
	}
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if strings.Count(snap, "\x1b[?1049h") <= prevAltCount {
			return false
		}
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "posture & live") && strings.Contains(plain, "default")
	}) {
		t.Fatalf("Ctrl+B i outside $TMUX did not open Tab 5 Posture & Live:\n%s", stripANSI(sess.Snapshot()))
	}
	if err := sess.WriteBytes([]byte{0x1B}); err != nil {
		t.Fatalf("write Esc after Ctrl+B i: %v", err)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "\x1b[?1049l") > prevLeaveCount
	}) {
		t.Fatalf("Esc did not close Ctrl+B i modal")
	}

	// Poll aide session open --pid <pid> --tab status --section health until sessionhost exits StateModalOpen.
	prevAltCount = strings.Count(sess.Snapshot(), "\x1b[?1049h")
	var openOut, serr string
	var scode int
	if !waitForCondition(5*time.Second, func() bool {
		openOut, serr, scode = env.runAide(t, env.Root,
			"session", "open", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--tab", "status", "--section", "health")
		return scode == 0 && strings.Contains(openOut, "Opened in-session modal")
	}) {
		t.Fatalf("aide session open failed (%d): stdout=%q stderr=%q", scode, openOut, serr)
	}
	if !waitForCondition(5*time.Second, func() bool {
		snap := sess.Snapshot()
		if strings.Count(snap, "\x1b[?1049h") <= prevAltCount {
			return false
		}
		idxAlt := strings.LastIndex(snap, "\x1b[?1049h")
		plain := strings.ToLower(stripANSI(snap[idxAlt:]))
		return strings.Contains(plain, "health & doctor") &&
			(strings.Contains(plain, "this directory") || strings.Contains(plain, "no findings") || strings.Contains(plain, "doctor"))
	}) {
		t.Fatalf("aide session open --tab status --section health did not render Health & Doctor:\n%s", stripANSI(sess.Snapshot()))
	}

	prevLeaveCount = strings.Count(sess.Snapshot(), "\x1b[?1049l")
	if err := sess.WriteBytes([]byte{0x1B}); err != nil {
		t.Fatalf("write Esc after session open: %v", err)
	}
	if !waitForCondition(5*time.Second, func() bool {
		return strings.Count(sess.Snapshot(), "\x1b[?1049l") > prevLeaveCount
	}) {
		t.Fatalf("Esc did not close session-open modal")
	}
	if err := sess.WriteBytes([]byte("QUIT\n")); err != nil {
		t.Fatalf("write QUIT: %v", err)
	}
	if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
		t.Fatalf("session exit = (%d, %v), want (0, nil)", code, err)
	}
}

func TestTier1_UnifiedStatus_ResponsiveModalWidths(t *testing.T) {
	t.Parallel()
	for _, sz := range []struct {
		name string
		rows uint16
		cols uint16
	}{
		{"40x12", 12, 40},
		{"80x24", 24, 80},
		{"120x34", 34, 120},
		{"180x45", 45, 180},
	} {
		t.Run(sz.name, func(t *testing.T) {
			t.Parallel()
			env := newE2EEnv(t)
			env.installStub(t, stubSpec{Name: "claude", EmitStdout: "RESP_READY", KeepAlive: true, EchoStdin: true})
			env.writeGlobalConfig(t, "default_profile: default\npreferences:\n  show_info: off\nagents:\n  claude:\n    binary: claude\n")
			env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

			sess := startPTY(t, aideBin, env.envSlice(), env.Root, sz.rows, sz.cols, "--agent", "claude")
			if _, ok := sess.WaitForOutput("RESP_READY", 10*time.Second); !ok {
				t.Fatalf("claude did not start at %s", sz.name)
			}
			waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

			if err := sess.WriteBytes([]byte{0x1D}); err != nil {
				t.Fatalf("write Ctrl+]: %v", err)
			}
			if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
				t.Fatalf("modal did not open at %s", sz.name)
			}

			offset := len(sess.Snapshot())
			if err := sess.WriteBytes([]byte("6")); err != nil {
				t.Fatalf("write key '5' at %s: %v", sz.name, err)
			}
			if !waitForCondition(5*time.Second, func() bool {
				snap := sess.Snapshot()
				if len(snap) <= offset {
					return false
				}
				plain := strings.ToLower(stripANSI(snap[offset:]))
				if sz.cols == 80 {
					for _, tab := range []string{"1 ask", "2 switch", "3 tools", "4 provider", "5 usage", "6 health"} {
						if !strings.Contains(plain, tab) {
							return false
						}
					}
					for _, line := range strings.Split(plain, "\n") {
						if strings.Contains(line, "1 ask") && strings.Contains(line, "6 health") && strings.Contains(line, "...") {
							return false
						}
					}
					return strings.Contains(plain, "posture & live")
				}
				return (strings.Contains(plain, "health") || strings.Contains(plain, "hlth") || strings.Contains(plain, "status")) && (strings.Contains(plain, "posture") || strings.Contains(plain, "post"))
			}) {
				t.Fatalf("Tab 5 did not render cleanly at %s:\n%s", sz.name, stripANSI(sess.Snapshot()[offset:]))
			}

			prevLeaveCount := strings.Count(sess.Snapshot(), "\x1b[?1049l")
			if err := sess.WriteBytes([]byte{0x1B}); err != nil {
				t.Fatalf("write Esc at %s: %v", sz.name, err)
			}
			if !waitForCondition(5*time.Second, func() bool {
				return strings.Count(sess.Snapshot(), "\x1b[?1049l") > prevLeaveCount
			}) {
				t.Fatalf("Esc did not close modal at %s", sz.name)
			}
			if err := sess.WriteBytes([]byte("QUIT\n")); err != nil {
				t.Fatalf("write QUIT at %s: %v", sz.name, err)
			}
			if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
				t.Fatalf("exit at %s = (%d, %v), want (0, nil)", sz.name, code, err)
			}
		})
	}
}

func TestTier1_UnifiedStatus_PreSpawnLaunchHUDAndTypeAhead(t *testing.T) {
	t.Parallel()

	// 1. show_info: off skips HUD immediately with zero alt-screen sequences.
	t.Run("show_info_off_skips_hud", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		delete(env.ExtraEnv, "AIDE_LAUNCH_HUD_TIMEOUT")
		env.installStub(t, stubSpec{Name: "claude", EmitStdout: "OFF_READY", KeepAlive: true, EchoStdin: true})
		env.writeGlobalConfig(t, "default_profile: default\npreferences:\n  show_info: off\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

		sess := startPTY(t, aideBin, env.envSlice(), env.Root, 28, 100, "--agent", "claude")
		if _, ok := sess.WaitForOutput("OFF_READY", 5*time.Second); !ok {
			t.Fatalf("claude did not start quickly with show_info: off")
		}
		snap := sess.Snapshot()
		if strings.Contains(snap, "Startup HUD:") || strings.Contains(snap, "Launching in") {
			t.Errorf("show_info: off unexpectedly rendered Launch HUD:\n%s", stripANSI(snap))
		}
		if strings.Contains(snap, "\x1b[?1049h") {
			t.Errorf("show_info: off emitted alt-screen enter sequence")
		}
		if err := sess.WriteBytes([]byte("QUIT\n")); err != nil {
			t.Fatalf("write QUIT: %v", err)
		}
		if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
			t.Fatalf("show_info_off exit = (%d, %v), want (0, nil)", code, err)
		}
	})

	// 2. show_info: warnings displays HUD when a posture alert (such as SandboxDisabled) is active.
	t.Run("show_info_warnings_shows_on_alert", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		delete(env.ExtraEnv, "AIDE_LAUNCH_HUD_TIMEOUT")
		env.installStub(t, stubSpec{Name: "claude", EmitStdout: "WARN_ALERT_READY", KeepAlive: true, EchoStdin: true})
		env.writeGlobalConfig(t, "default_profile: default\npreferences:\n  show_info: warnings\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

		sess := startPTY(t, aideBin, env.envSlice(), env.Root, 28, 100, "--agent", "claude")
		if _, ok := sess.WaitForOutput("Startup HUD:", 5*time.Second); !ok {
			t.Fatalf("show_info: warnings did not show HUD when SandboxDisabled alert was active:\n%s", stripANSI(sess.Snapshot()))
		}
		if _, ok := sess.WaitForOutput("WARN_ALERT_READY", 8*time.Second); !ok {
			t.Fatalf("claude did not launch after HUD countdown")
		}
		if err := sess.WriteBytes([]byte("QUIT\n")); err != nil {
			t.Fatalf("write QUIT: %v", err)
		}
		if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
			t.Fatalf("show_info_warnings_shows_on_alert exit = (%d, %v), want (0, nil)", code, err)
		}
	})

	// 3. show_info: warnings skips HUD when the sandboxed profile has zero alerts/warnings/fresh grants.
	t.Run("show_info_warnings_skips_clean", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		delete(env.ExtraEnv, "AIDE_LAUNCH_HUD_TIMEOUT")
		env.installStub(t, stubSpec{Name: "claude", EmitStdout: "WARN_CLEAN_READY", KeepAlive: true, EchoStdin: true})
		env.writeGlobalConfig(t, "default_profile: default\npreferences:\n  show_info: warnings\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\n")

		// Use a dedicated project directory outside env.ConfigHome so Linux Landlock
		// does not see denied aide/secrets nested inside the writable ProjectRoot.
		projectDir := filepath.Join(env.Root, "proj")
		if err := os.MkdirAll(projectDir, 0o700); err != nil {
			t.Fatalf("mkdir project dir: %v", err)
		}

		sess := startPTY(t, aideBin, env.envSlice(), projectDir, 28, 100, "--agent", "claude")
		if canRunLiveSandbox() {
			if _, ok := sess.WaitForOutput("WARN_CLEAN_READY", 8*time.Second); !ok {
				t.Fatalf("claude did not launch cleanly with show_info: warnings:\n%s", stripANSI(sess.Snapshot()))
			}
			snap := sess.Snapshot()
			if strings.Contains(snap, "Startup HUD:") || strings.Contains(snap, "Launching in") || strings.Contains(snap, "\x1b[?1049h") {
				t.Fatalf("show_info: warnings rendered HUD or alt-screen on clean sandboxed profile:\n%s", stripANSI(snap))
			}
			if err := sess.WriteBytes([]byte("QUIT\n")); err != nil {
				t.Fatalf("write QUIT: %v", err)
			}
			if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
				t.Fatalf("show_info_warnings_skips_clean exit = (%d, %v), want (0, nil)", code, err)
			}
			return
		}

		// Nested macOS Seatbelt test runner blocks sandbox-exec child spawn, but launchhud
		// decides pre-spawn before sandbox-exec runs; verify HUD was skipped and Gen 1 reached sandbox-exec.
		if code, err := sess.WaitExit(8 * time.Second); code == -1 {
			t.Fatalf("show_info_warnings_skips_clean WaitExit timed out: %v", err)
		} else if err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("show_info_warnings_skips_clean WaitExit error = %v", err)
			}
		}
		snap := sess.Snapshot()
		if strings.Contains(snap, "Startup HUD:") || strings.Contains(snap, "Launching in") || strings.Contains(snap, "\x1b[?1049h") {
			t.Fatalf("show_info: warnings rendered HUD or alt-screen on clean sandboxed profile:\n%s", stripANSI(snap))
		}
		if !strings.Contains(strings.ToLower(stripANSI(snap)), "sandbox-exec") {
			t.Fatalf("expected direct spawn into sandbox-exec after skipping clean HUD:\n%s", stripANSI(snap))
		}
	})

	// 4. show_info: always (default) renders inline HUD without alt-screen and forwards printable type-ahead intact.
	t.Run("show_info_always_forwards_typeahead", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		delete(env.ExtraEnv, "AIDE_LAUNCH_HUD_TIMEOUT")
		logFile := filepath.Join(env.Root, "claude.log")
		env.installStub(t, stubSpec{
			Name:       "claude",
			LogFile:    logFile,
			EmitStdout: "HUD_TYPEAHEAD_READY",
			KeepAlive:  true,
			EchoStdin:  true,
		})
		env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

		sess := startPTY(t, aideBin, env.envSlice(), env.Root, 28, 100, "--agent", "claude")
		if _, ok := sess.WaitForOutput("Startup HUD:", 5*time.Second); !ok {
			t.Fatalf("inline Launch HUD did not render:\n%s", stripANSI(sess.Snapshot()))
		}
		if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
			t.Fatalf("Launch HUD must stay inline (AltScreen=false), saw alt-screen sequence")
		}

		// Send early printable type-ahead while HUD is visible -> dismisses HUD & reaches child stdin intact.
		if err := sess.WriteBytes([]byte("EARLY_PROMPT_LINE\n")); err != nil {
			t.Fatalf("write type-ahead: %v", err)
		}
		if _, ok := sess.WaitForOutput("ECHO:EARLY_PROMPT_LINE", 8*time.Second); !ok {
			t.Fatalf("type-ahead line was not delivered intact to spawned agent:\n%s", stripANSI(sess.Snapshot()))
		}
		if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
			t.Errorf("startup + Launch HUD dismissal unexpectedly emitted alt-screen enter")
		}

		if err := sess.WriteBytes([]byte("QUIT\n")); err != nil {
			t.Fatalf("write QUIT: %v", err)
		}
		if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
			t.Fatalf("show_info_always exit = (%d, %v), want (0, nil)", code, err)
		}

		logBytes, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatalf("read stub log: %v", err)
		}
		if !strings.Contains(string(logBytes), "STDIN:EARLY_PROMPT_LINE") {
			t.Errorf("stub log missing STDIN:EARLY_PROMPT_LINE:\n%s", string(logBytes))
		}
	})
}

func TestTier1_UnifiedStatus_StatuslineRenderModuleAndProjectToggle(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	claudeDir := filepath.Join(env.Home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", claudeDir, err)
	}
	settingsPath := filepath.Join(claudeDir, "settings.json")
	sentinel := `{"customKey":"preserve-me"}`
	if err := os.WriteFile(settingsPath, []byte(sentinel), 0o600); err != nil {
		t.Fatalf("write settings.json: %v", err)
	}

	// Default TUI-grammar render across harnesses.
	out, stderr, code := env.runAide(t, env.Root, "statusline", "--agent", "claude")
	if code != 0 {
		t.Fatalf("aide statusline failed (%d): %s", code, stderr)
	}
	if !strings.Contains(out, "aide default") || !strings.Contains(out, "│") {
		t.Errorf("unexpected default statusline render: %q", out)
	}

	// --module issues emits issues count when doctor has findings.
	env.writeProfile(t, "default", "agent: unknown-agent-xyz\nsandbox: false\n")
	outIssues, stderrIssues, codeIssues := env.runAide(t, env.Root, "statusline", "--agent", "claude", "--module", "issues")
	if codeIssues != 0 {
		t.Fatalf("aide statusline --module issues failed (%d): %s", codeIssues, stderrIssues)
	}
	if !strings.Contains(outIssues, "issues") {
		t.Errorf("expected issues segment with unknown agent, got %q", outIssues)
	}

	// Trusted .aide.yaml statusline.enabled: false mutes output without touching ~/.claude/settings.json.
	env.writeProjectConfig(t, env.Root, "statusline:\n  enabled: false\n")
	env.trustProject(t, env.Root)

	mutedOut, mutedErr, mutedCode := env.runAide(t, env.Root, "statusline", "--agent", "claude")
	if mutedCode != 0 {
		t.Fatalf("aide statusline muted failed (%d): %s", mutedCode, mutedErr)
	}
	if strings.TrimSpace(mutedOut) != "" {
		t.Errorf("expected empty output when project statusline.enabled is false, got %q", mutedOut)
	}
	gotSettings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings.json: %v", err)
	}
	if string(gotSettings) != sentinel {
		t.Errorf("project statusline.enabled=false modified %s: got %q, want %q", settingsPath, string(gotSettings), sentinel)
	}
}

func TestTier1_UnifiedStatus_LivePTYWindowResizeReflow(t *testing.T) {
	t.Parallel()

	t.Run("LaunchHUD_LiveResize", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		delete(env.ExtraEnv, "AIDE_LAUNCH_HUD_TIMEOUT")
		env.installStub(t, stubSpec{Name: "claude", EmitStdout: "RESIZE_HUD_READY", KeepAlive: true, EchoStdin: true})
		env.writeGlobalConfig(t, "default_profile: default\npreferences:\n  show_info: always\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

		sess := startPTY(t, aideBin, env.envSlice(), env.Root, 20, 68, "--agent", "claude")
		if _, ok := sess.WaitForOutput("Startup HUD:", 5*time.Second); !ok {
			t.Fatalf("Launch HUD did not render at 68x20:\n%s", stripANSI(sess.Snapshot()))
		}
		if strings.Contains(stripANSI(sess.Snapshot()), "Alerts & Notices") {
			t.Fatalf("68x20 Launch HUD (< 96) should not render split-pane 'Alerts & Notices':\n%s", stripANSI(sess.Snapshot()))
		}

		offset := sess.SnapshotLen()
		if err := sess.Resize(30, 120); err != nil {
			t.Fatalf("pty.Setsize(30, 120): %v", err)
		}
		if !waitForCondition(5*time.Second, func() bool {
			snap := sess.Snapshot()
			if len(snap) <= offset {
				return false
			}
			delta := stripANSI(snap[offset:])
			return strings.Contains(delta, "Alerts & Notices") && strings.Contains(delta, "│")
		}) {
			t.Fatalf("Launch HUD did not redraw split-pane layout on live PTY SIGWINCH to 120x30:\n%s", stripANSI(sess.Snapshot()[offset:]))
		}

		if err := sess.WriteBytes([]byte{'\r'}); err != nil {
			t.Fatalf("write Enter: %v", err)
		}
		if _, ok := sess.WaitForOutput("RESIZE_HUD_READY", 8*time.Second); !ok {
			t.Fatalf("claude did not launch after Enter:\n%s", stripANSI(sess.Snapshot()))
		}
		if err := sess.WriteBytes([]byte("QUIT\n")); err != nil {
			t.Fatalf("write QUIT: %v", err)
		}
		if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
			t.Fatalf("LaunchHUD_LiveResize exit = (%d, %v), want (0, nil)", code, err)
		}
	})

	t.Run("Modal_LiveResize", func(t *testing.T) {
		t.Parallel()
		env := newE2EEnv(t)
		env.installStub(t, stubSpec{Name: "claude", EmitStdout: "RESIZE_MODAL_READY", KeepAlive: true, EchoStdin: true})
		env.writeGlobalConfig(t, "default_profile: default\npreferences:\n  show_info: off\nagents:\n  claude:\n    binary: claude\n")
		env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

		sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 68, "--agent", "claude")
		if _, ok := sess.WaitForOutput("RESIZE_MODAL_READY", 10*time.Second); !ok {
			t.Fatalf("claude did not start")
		}
		waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)

		if err := sess.WriteBytes([]byte{0x1D}); err != nil {
			t.Fatalf("write Ctrl+]: %v", err)
		}
		if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
			t.Fatalf("modal did not open on Ctrl+]")
		}

		tab5Off := sess.SnapshotLen()
		if err := sess.WriteBytes([]byte("6")); err != nil {
			t.Fatalf("write '5': %v", err)
		}
		if !waitForCondition(5*time.Second, func() bool {
			snap := sess.Snapshot()
			if len(snap) <= tab5Off {
				return false
			}
			plain := strings.ToLower(stripANSI(snap[tab5Off:]))
			return strings.Contains(plain, "posture") || strings.Contains(plain, "status")
		}) {
			t.Fatalf("Tab 5 did not render at 68x24:\n%s", stripANSI(sess.Snapshot()[tab5Off:]))
		}

		leaveBeforeResize := strings.Count(sess.Snapshot(), "\x1b[?1049l")
		resizeOff := sess.SnapshotLen()
		if err := sess.Resize(34, 130); err != nil {
			t.Fatalf("pty.Setsize(34, 130): %v", err)
		}
		if !waitForCondition(5*time.Second, func() bool {
			snap := sess.Snapshot()
			if len(snap) <= resizeOff {
				return false
			}
			delta := stripANSI(snap[resizeOff:])
			return strings.Contains(delta, "│") && (strings.Contains(delta, "6 Health") || strings.Contains(delta, "Posture & Live"))
		}) {
			t.Fatalf("modal Tab 5 did not redraw split-pane layout on live PTY SIGWINCH to 130x34:\n%s", stripANSI(sess.Snapshot()[resizeOff:]))
		}
		if gotLeaves := strings.Count(sess.Snapshot(), "\x1b[?1049l"); gotLeaves != leaveBeforeResize {
			t.Fatalf("modal exited alt-screen during live resize (leave count %d -> %d)", leaveBeforeResize, gotLeaves)
		}

		if err := sess.WriteBytes([]byte{0x1B}); err != nil {
			t.Fatalf("write Esc: %v", err)
		}
		if !waitForCondition(5*time.Second, func() bool {
			return strings.Count(sess.Snapshot(), "\x1b[?1049l") > leaveBeforeResize
		}) {
			t.Fatalf("Esc did not close modal")
		}
		if err := sess.WriteBytes([]byte("QUIT\n")); err != nil {
			t.Fatalf("write QUIT: %v", err)
		}
		if code, err := sess.WaitExit(10 * time.Second); err != nil || code != 0 {
			t.Fatalf("Modal_LiveResize exit = (%d, %v), want (0, nil)", code, err)
		}
	})
}
