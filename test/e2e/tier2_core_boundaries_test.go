package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/creack/pty"
)

// ============================================================================
// F1 Tier 2: build-libghostty-vt.sh boundaries
// ============================================================================

func TestTier2_F1_UnsupportedTargetExitsNonZero(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "zig", EmitStdout: "0.17.1"})
	cmd := exec.Command(filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"), "--target", "freebsd/amd64")
	cmd.Dir = repoRoot
	cmd.Env = env.envSlice()
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected unsupported target error, got exit 0:\n%s", string(out))
	}
	if !strings.Contains(string(out), "unsupported target") {
		t.Errorf("unexpected error output:\n%s", string(out))
	}
}

func TestTier2_F1_MalformedTargetFlagExitsNonZero(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--target="},
		{"--target"},
		{"invalidtarget"},
		{"darwin", "arm64", "extra"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			t.Parallel()
			env := newE2EEnv(t)
			env.installStub(t, stubSpec{Name: "zig", EmitStdout: "0.17.1"})
			cmd := exec.Command(filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"), args...)
			cmd.Dir = repoRoot
			cmd.Env = env.envSlice()
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("expected non-zero exit for args %v, got 0:\n%s", args, string(out))
			}
		})
	}
}

func TestTier2_F1_ZigVersionMismatchRejectedWhenNoNix(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.PrependBin = false
	env.installStub(t, stubSpec{Name: "zig", EmitStdout: "0.16.0"})
	env.ExtraEnv["PATH"] = env.BinDir + string(os.PathListSeparator) + "/bin" + string(os.PathListSeparator) + "/usr/bin"
	cmd := exec.Command(filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"))
	cmd.Dir = repoRoot
	cmd.Env = env.envSlice()
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected version mismatch error, got 0:\n%s", string(out))
	}
	if !strings.Contains(string(out), "zig 0.17.1 required") {
		t.Errorf("expected version mismatch message, got:\n%s", string(out))
	}
}

func TestTier2_F1_MissingZigAndNixExitsWithClearError(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.PrependBin = false
	// Empty BinDir, only /bin:/usr/bin so neither zig nor nix exists on PATH.
	env.ExtraEnv["PATH"] = env.BinDir + string(os.PathListSeparator) + "/bin" + string(os.PathListSeparator) + "/usr/bin"
	cmd := exec.Command(filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"))
	cmd.Dir = repoRoot
	cmd.Env = env.envSlice()
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected missing zig/nix error, got 0:\n%s", string(out))
	}
	if !strings.Contains(string(out), "zig 0.17.1 not found") {
		t.Errorf("unexpected error message:\n%s", string(out))
	}
}

func TestTier2_F1_TargetFlagFormsEquivalent(t *testing.T) {
	t.Parallel()
	prefix := filepath.Join(repoRoot, ".cache", "libghostty-vt", runtime.GOOS+"-"+runtime.GOARCH)
	if _, err := os.Stat(filepath.Join(prefix, "lib", "libghostty-vt.a")); err != nil {
		t.Skipf("cached libghostty-vt prefix %q missing; run make libghostty-vt first", prefix)
	}
	host := runtime.GOOS + "/" + runtime.GOARCH
	for _, args := range [][]string{
		{"--target=" + host},
		{"--target", host},
		{runtime.GOOS, runtime.GOARCH},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			t.Parallel()
			env := newE2EEnv(t)
			env.installStub(t, stubSpec{Name: "zig", EmitStdout: "0.17.1"})
			cmd := exec.Command(filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"), args...)
			cmd.Dir = repoRoot
			cmd.Env = env.envSlice()
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("args %v failed: %v\n%s", args, err, string(out))
			}
		})
	}
}

// ============================================================================
// F2 Tier 2: CLI & build error boundaries
// ============================================================================

func TestTier2_F2_UnknownFlagExitsOneWithFormattedError(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, stderrHuman, codeHuman := env.runAide(t, env.Root, "--no-such-flag-e2e")
	if codeHuman != 1 || !strings.HasPrefix(stderrHuman, "Error: ") {
		t.Errorf("human unknown flag: code=%d stderr=%q", codeHuman, stderrHuman)
	}

	_, stderrJSON, codeJSON := env.runAide(t, env.Root, "--format", "json", "--no-such-flag-e2e")
	if codeJSON != 1 {
		t.Errorf("json unknown flag code = %d, want 1", codeJSON)
	}
	var errObj map[string]string
	if err := json.Unmarshal([]byte(stderrJSON), &errObj); err != nil || errObj["error"] == "" {
		t.Errorf("expected JSON error object on stderr, got %q (err=%v)", stderrJSON, err)
	}
}

func TestTier2_F2_InvalidFormatFlagRejected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, stderr, code := env.runAide(t, env.Root, "--format", "xml", "status")
	if code != 1 || !strings.Contains(stderr, `unknown --format`) {
		t.Errorf("invalid format: code=%d stderr=%q", code, stderr)
	}
}

func TestTier2_F2_MalformedVariantFlagsRejected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	for _, args := range [][]string{
		{"--variant", "python"},
		{"--variant", "=uv"},
		{"--variant", "python=uv"},
	} {
		_, stderr, code := env.runAide(t, env.Root, args...)
		if code != 1 || !strings.Contains(stderr, "--variant") {
			t.Errorf("args %v: code=%d stderr=%q", args, code, stderr)
		}
	}
}

func TestTier2_F2_UnknownAgentRejected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, stderr, code := env.runAide(t, env.Root, "--agent", "nonexistent-agent-xyz")
	if code != 1 || !strings.Contains(stderr, "unknown agent") {
		t.Errorf("unknown agent: code=%d stderr=%q", code, stderr)
	}
}

func TestTier2_F2_NonTTYUnsetSlotGatewayExits78(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", `agent: claude
gateways:
  gw1:
    api: anthropic-messages
    url: https://gw1.example.com
    no_auth: true
    agents: [claude]
`)
	_, stderr, code := env.runAide(t, env.Root, "--agent", "claude")
	if code != 78 {
		t.Errorf("non-TTY unset slot gateway exit = %d, want 78 (stderr=%q)", code, stderr)
	}
}

// ============================================================================
// F3 Tier 2: GoReleaser & release workflow boundaries
// ============================================================================

func TestTier2_F3_GoReleaserAllFourTargetsSetTrimpathAndVersionLdflags(t *testing.T) {
	t.Parallel()
	doc := parseGoReleaserConfig(t)
	if len(doc.Builds) != 4 {
		t.Fatalf("len(builds) = %d, want 4", len(doc.Builds))
	}
	for _, b := range doc.Builds {
		if !slices.Contains(b.Flags, "-trimpath") {
			t.Errorf("build %q missing -trimpath", b.ID)
		}
		ld := strings.Join(b.LDFlags, " ")
		for _, want := range []string{"-s -w", "main.version=", "main.commit=", "main.date="} {
			if !strings.Contains(ld, want) {
				t.Errorf("build %q ldflags missing %q (%s)", b.ID, want, ld)
			}
		}
	}
}

func TestTier2_F3_GoReleaserChecksumAndSnapshotConfigured(t *testing.T) {
	t.Parallel()
	doc := parseGoReleaserConfig(t)
	if doc.Checksum.NameTemplate != "sha256sums.txt" {
		t.Errorf("checksum.name_template = %q, want sha256sums.txt", doc.Checksum.NameTemplate)
	}
	if !strings.Contains(doc.Snapshot.VersionTemplate, ".Version") {
		t.Errorf("snapshot.version_template = %q", doc.Snapshot.VersionTemplate)
	}
	if len(doc.Archives) == 0 || !strings.Contains(doc.Archives[0].NameTemplate, "aide_") {
		t.Errorf("archive name_template unexpected: %+v", doc.Archives)
	}
}

func TestTier2_F3_ReleaseWorkflowPinsActionAndZigVersions(t *testing.T) {
	t.Parallel()
	raw := mustReadFile(t, filepath.Join(repoRoot, ".github", "workflows", "release.yml"))
	for _, want := range []string{
		"go-version-file: go.mod",
		"mlugg/setup-zig@",
		"version: 0.17.1",
		"goreleaser/goreleaser-action@",
		"version: v2.20.5",
		"needs: [test, test-macos, gosec, govulncheck]",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("release.yml missing %q", want)
		}
	}
	// The goreleaser job holds the tap token: every action must be pinned to a commit SHA.
	_, job, found := strings.Cut(raw, "  goreleaser:")
	if !found {
		t.Fatal("release.yml has no goreleaser job")
	}
	pinned := regexp.MustCompile(`@[0-9a-f]{40}\b`)
	for line := range strings.SplitSeq(job, "\n") {
		if strings.Contains(line, "uses:") && !pinned.MatchString(line) {
			t.Errorf("goreleaser job action not pinned to a commit SHA: %s", strings.TrimSpace(line))
		}
	}
}

func TestTier2_F3_SecurityWorkflowsCoverGosecAndGovulncheck(t *testing.T) {
	t.Parallel()
	checks := mustReadFile(t, filepath.Join(repoRoot, ".github", "workflows", "checks.yml"))
	sec := mustReadFile(t, filepath.Join(repoRoot, ".github", "workflows", "security.yml"))
	if !strings.Contains(checks, "./.github/workflows/_gosec.yml") {
		t.Errorf("checks.yml missing _gosec.yml")
	}
	if !strings.Contains(sec, "./.github/workflows/_gosec.yml") || !strings.Contains(sec, "./.github/workflows/_govulncheck.yml") {
		t.Errorf("security.yml missing _gosec.yml or _govulncheck.yml")
	}
}

func TestTier2_F3_NoDeprecatedUbuntuOrMacOS13RunnersInRelease(t *testing.T) {
	t.Parallel()
	raw := mustReadFile(t, filepath.Join(repoRoot, ".github", "workflows", "release.yml"))
	for _, bad := range []string{"macos-13", "macos-12", "ubuntu-20.04"} {
		if strings.Contains(raw, bad) {
			t.Errorf("release.yml contains deprecated runner %q", bad)
		}
	}
}

// ============================================================================
// F4 Tier 2: Nix flake & devcontainer boundaries
// ============================================================================

func TestTier2_F4_FlakeLockPinsAllInputs(t *testing.T) {
	t.Parallel()
	raw := mustReadFile(t, filepath.Join(repoRoot, "flake.lock"))
	var lock struct {
		Nodes map[string]struct {
			Locked struct {
				NarHash string `json:"narHash"`
				Rev     string `json:"rev"`
			} `json:"locked"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(raw), &lock); err != nil {
		t.Fatalf("unmarshal flake.lock: %v", err)
	}
	for _, input := range []string{"nixpkgs", "nixpkgs-stable", "flake-utils", "zig-overlay"} {
		n, ok := lock.Nodes[input]
		if !ok || n.Locked.NarHash == "" || n.Locked.Rev == "" {
			t.Errorf("flake.lock node %q missing locked rev/narHash: %+v", input, n)
		}
	}
}

func TestTier2_F4_FlakeDisablesCheckAndSetsDoCheckFalse(t *testing.T) {
	t.Parallel()
	flake := mustReadFile(t, filepath.Join(repoRoot, "flake.nix"))
	if !strings.Contains(flake, "doCheck = false;") {
		t.Errorf("flake.nix missing doCheck = false")
	}
	if !strings.Contains(flake, `vendorHash = "sha256-`) {
		t.Errorf("flake.nix missing pinned vendorHash")
	}
}

func TestTier2_F4_FlakeDarwinUnsetsSDKROOTAndDeveloperDir(t *testing.T) {
	t.Parallel()
	flake := mustReadFile(t, filepath.Join(repoRoot, "flake.nix"))
	if !strings.Contains(flake, "unset SDKROOT DEVELOPER_DIR") {
		t.Errorf("flake.nix missing darwin unset SDKROOT DEVELOPER_DIR")
	}
	if !strings.Contains(flake, `export PATH="/usr/bin:$PATH"`) {
		t.Errorf("flake.nix missing /usr/bin PATH prepend on darwin")
	}
}

func TestTier2_F4_DevcontainerSupportsBothAmd64AndArm64Zig(t *testing.T) {
	t.Parallel()
	df := mustReadFile(t, filepath.Join(repoRoot, ".devcontainer", "Dockerfile"))
	for _, want := range []string{
		`amd64) zig_arch="x86_64"`,
		`arm64) zig_arch="aarch64"`,
		`SOPS_VERSION=`,
		`GOLANGCI_LINT_VERSION=`,
	} {
		if !strings.Contains(df, want) {
			t.Errorf(".devcontainer/Dockerfile missing %q", want)
		}
	}
}

func TestTier2_F4_NixFlakeMetadataOfflineOrValidateSyntax(t *testing.T) {
	t.Parallel()
	flake := mustReadFile(t, filepath.Join(repoRoot, "flake.nix"))
	if strings.Count(flake, "{") != strings.Count(flake, "}") {
		t.Fatalf("flake.nix has unbalanced braces")
	}
	if _, err := exec.LookPath("nix"); err == nil {
		cmd := exec.Command("nix", "--extra-experimental-features", "nix-command flakes",
			"flake", "metadata", "--no-write-lock-file", "--json")
		cmd.Dir = repoRoot
		out, nerr := cmd.Output()
		if nerr != nil {
			t.Fatalf("nix flake metadata failed: %v", nerr)
		}
		var meta map[string]any
		if uerr := json.Unmarshal(out, &meta); uerr != nil {
			t.Fatalf("invalid nix flake metadata JSON: %v", uerr)
		}
	}
}

// ============================================================================
// F34 Tier 2: preferences.tui_key boundary & schema-parity cases
// ============================================================================

func TestTier2_F34_AllControlPunctuationAndCasePermutationsAccepted(t *testing.T) {
	t.Parallel()
	valid := []string{
		"ctrl+[",
		`ctrl+\`,
		"ctrl+]",
		"ctrl+^",
		"ctrl+_",
		"CTRL+A",
		"Ctrl+z",
		"cTrL+K",
	}
	for _, val := range valid {
		t.Run(val, func(t *testing.T) {
			t.Parallel()
			env := newE2EEnv(t)
			env.installStub(t, stubSpec{Name: "claude"})
			cfg := fmt.Sprintf("default_profile: default\nagents:\n  claude:\n    binary: claude\npreferences:\n  tui_key: %q\n", val)
			env.writeGlobalConfig(t, cfg)
			env.writeProfile(t, "default", "agent: claude\n")
			stdout, stderr, code := env.runAide(t, env.Root, "validate")
			if code != 0 {
				t.Fatalf("valid tui_key %q rejected (%d): stdout=%q stderr=%q", val, code, stdout, stderr)
			}
		})
	}
}

func TestTier2_F34_SurroundingWhitespaceRejected(t *testing.T) {
	t.Parallel()
	invalid := []string{
		" ctrl+]",
		"ctrl+] ",
		"  Ctrl+]  ",
		"\tctrl+]\n",
		"   ",
	}
	for i, val := range invalid {
		t.Run(fmt.Sprintf("ws_%d", i), func(t *testing.T) {
			t.Parallel()
			env := newE2EEnv(t)
			cfg := fmt.Sprintf("preferences:\n  tui_key: %q\n", val)
			env.writeGlobalConfig(t, cfg)
			_, stderr, code := env.runAide(t, env.Root, "validate")
			if code == 0 || !strings.Contains(stderr, "invalid preferences.tui_key") {
				t.Errorf("expected rejection for %q, got code=%d stderr=%q", val, code, stderr)
			}
		})
	}
}

func TestTier2_F34_NonASCIIKelvinAndUnicodeRejected(t *testing.T) {
	t.Parallel()
	invalid := []string{
		"ctrl+\u212A", // Kelvin sign U+212A must NOT fold to 'k'
		"ctrl+\u017f", // Latin small letter long s
		"ctrl+\u00e9",
		"ctrl+\u0080",
	}
	for i, val := range invalid {
		t.Run(fmt.Sprintf("unicode_%d", i), func(t *testing.T) {
			t.Parallel()
			env := newE2EEnv(t)
			cfg := fmt.Sprintf("preferences:\n  tui_key: %q\n", val)
			env.writeGlobalConfig(t, cfg)
			_, stderr, code := env.runAide(t, env.Root, "validate")
			if code == 0 || !strings.Contains(stderr, "invalid preferences.tui_key") {
				t.Errorf("expected rejection for %q, got code=%d stderr=%q", val, code, stderr)
			}
		})
	}
}

func TestTier2_F34_UnsupportedControlCharsAndMalformedRejected(t *testing.T) {
	t.Parallel()
	invalid := []string{
		"ctrl+1",
		"ctrl+@",
		"ctrl+",
		"ctrl+ab",
		"ctrl+space",
		"^]",
		"ctrl-a",
		"shift+a",
		"ctrl+shift+a",
	}
	for _, val := range invalid {
		t.Run(val, func(t *testing.T) {
			t.Parallel()
			env := newE2EEnv(t)
			cfg := fmt.Sprintf("preferences:\n  tui_key: %q\n", val)
			env.writeGlobalConfig(t, cfg)
			_, stderr, code := env.runAide(t, env.Root, "validate")
			if code == 0 || !strings.Contains(stderr, "invalid preferences.tui_key") {
				t.Errorf("expected rejection for %q, got code=%d stderr=%q", val, code, stderr)
			}
		})
	}
}

func TestTier2_F34_ProjectOverrideInvalidTUIKeyRejectedEvenWhenGlobalValid(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\npreferences:\n  tui_key: \"ctrl+k\"\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	repo := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.writeProjectConfig(t, repo, "preferences:\n  tui_key: \" ctrl+] \"\n")
	env.trustProject(t, repo)

	_, stderr, code := env.runAide(t, repo, "--agent", "claude")
	if code == 0 || !strings.Contains(stderr, "invalid preferences.tui_key") {
		t.Errorf("expected project override invalid tui_key rejection, got code=%d stderr=%q", code, stderr)
	}
}

func TestTier2_F34_SchemaRegexAndCLIValidationParity(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	stdout, stderr, code := env.runAide(t, env.Root, "config", "schema", "show", "config")
	if code != 0 {
		t.Fatalf("schema show failed (%d): %s", code, stderr)
	}
	var doc struct {
		Defs struct {
			Preferences struct {
				Properties struct {
					TUIKey struct {
						Pattern string `json:"pattern"`
					} `json:"tui_key"`
				} `json:"properties"`
			} `json:"Preferences"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("unmarshal schema: %v", err)
	}
	re := regexp.MustCompile(doc.Defs.Preferences.Properties.TUIKey.Pattern)

	cases := []string{
		"ctrl+]", "CTRL+K", `ctrl+\`, " ctrl+]", "ctrl+] ", "ctrl+\u212A", "alt+k", "ctrl+1",
	}
	for _, c := range cases {
		subEnv := newE2EEnv(t)
		subEnv.installStub(t, stubSpec{Name: "claude"})
		subEnv.writeGlobalConfig(t, fmt.Sprintf("default_profile: default\nagents:\n  claude:\n    binary: claude\npreferences:\n  tui_key: %q\n", c))
		subEnv.writeProfile(t, "default", "agent: claude\n")
		_, _, vcode := subEnv.runAide(t, subEnv.Root, "validate")
		cliOK := vcode == 0
		schemaOK := re.MatchString(c)
		if cliOK != schemaOK {
			t.Errorf("parity mismatch for %q: CLI=%v (code=%d), schema=%v", c, cliOK, vcode, schemaOK)
		}
	}
}

// ============================================================================
// F5 Tier 2: Routing boundaries
// ============================================================================

func TestTier2_F5_StdinTTYStdoutPipeBypassesSessionHost(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "PIPE_OUT"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close() }()
	defer func() { _ = tty.Close() }()

	c := env.cmd(t, env.Root, "--agent", "claude")
	c.Stdin = tty
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	if err := c.Start(); err != nil {
		t.Fatalf("start aide: %v", err)
	}
	_ = tty.Close()
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		_, _ = io.Copy(io.Discard, ptmx)
	}()
	waitErr := c.Wait()
	_ = ptmx.Close()
	<-drainDone
	if waitErr != nil {
		t.Fatalf("aide failed: %v (stderr=%q)", waitErr, stderr.String())
	}
	if !strings.Contains(stdout.String(), "PIPE_OUT") {
		t.Errorf("missing PIPE_OUT: %q", stdout.String())
	}
	if files := listSessionFiles(t, env); len(files) != 0 {
		t.Errorf("piped stdout should bypass sessionhost, got %v", files)
	}
	if frames := parseOSCFrames(stdout.Bytes()); len(frames) != 0 {
		t.Errorf("piped stdout should not emit OSC 7577 frames, got %+v", frames)
	}
	if ctlEntries, rerr := os.ReadDir(filepath.Join(env.stateDir(), "ctl")); rerr == nil && len(ctlEntries) != 0 {
		t.Errorf("direct exec should not create ctl/<pid> entries, got %v", ctlEntries)
	}
	log := parseStubLog(t, logFile)
	if log.PID == 0 {
		t.Errorf("expected stub invocation log")
	}
}

func TestTier2_F5_StdinPipeStdoutTTYBypassesSessionHost(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "STDIN_PIPE"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close() }()
	defer func() { _ = tty.Close() }()

	c := env.cmd(t, env.Root, "--agent", "claude")
	c.Stdin = strings.NewReader("input\n")
	c.Stdout = tty
	var stderr bytes.Buffer
	c.Stderr = &stderr
	if err := c.Start(); err != nil {
		t.Fatalf("start aide: %v", err)
	}
	_ = tty.Close()
	var ptyBuf bytes.Buffer
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		_, _ = io.Copy(&ptyBuf, ptmx)
	}()
	waitErr := c.Wait()
	_ = ptmx.Close()
	<-drainDone
	if waitErr != nil {
		t.Fatalf("aide failed: %v (stderr=%q)", waitErr, stderr.String())
	}
	if !strings.Contains(ptyBuf.String(), "STDIN_PIPE") {
		t.Errorf("missing STDIN_PIPE on PTY stdout: %q", ptyBuf.String())
	}
	if files := listSessionFiles(t, env); len(files) != 0 {
		t.Errorf("piped stdin should bypass sessionhost, got %v", files)
	}
	if frames := parseOSCFrames(ptyBuf.Bytes()); len(frames) != 0 {
		t.Errorf("piped stdin should not emit OSC 7577 frames, got %+v", frames)
	}
	if ctlEntries, rerr := os.ReadDir(filepath.Join(env.stateDir(), "ctl")); rerr == nil && len(ctlEntries) != 0 {
		t.Errorf("direct exec should not create ctl/<pid> entries, got %v", ctlEntries)
	}
	log := parseStubLog(t, logFile)
	if log.PID == 0 {
		t.Errorf("expected stub invocation log")
	}
}

func TestTier2_F5_DoubleDashPrintFlagBypassesSessionHost(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "DOUBLE_PRINT"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude", "--", "--print", "hi")
	if _, ok := sess.WaitForOutput("DOUBLE_PRINT", 10*time.Second); !ok {
		t.Fatalf("missing DOUBLE_PRINT")
	}
	_, _ = sess.WaitExit(5 * time.Second)
	if files := listSessionFiles(t, env); len(files) != 0 {
		t.Errorf("--print should bypass sessionhost, got %v", files)
	}
}

func TestTier2_F5_ClaudeSpecificManagementSubcommandsBypassSessionHost(t *testing.T) {
	t.Parallel()
	for _, sub := range []string{"doctor", "plugin"} {
		t.Run(sub, func(t *testing.T) {
			t.Parallel()
			env := newE2EEnv(t)
			env.installStub(t, stubSpec{Name: "claude", EmitStdout: "MGMT_" + sub})
			env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
			env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

			sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude", "--", sub)
			if _, ok := sess.WaitForOutput("MGMT_"+sub, 10*time.Second); !ok {
				t.Fatalf("missing MGMT_%s", sub)
			}
			_, _ = sess.WaitExit(5 * time.Second)
			if files := listSessionFiles(t, env); len(files) != 0 {
				t.Errorf("%s should bypass sessionhost, got %v", sub, files)
			}
		})
	}
}

func TestTier2_F5_NonManagementFirstArgStaysInSessionHost(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "MODEL_RUN"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude", "--", "--model", "opus")
	_, _ = sess.WaitExit(10 * time.Second)
	if files := listSessionFiles(t, env); len(files) != 1 {
		t.Errorf("non-management arg should enter sessionhost and create session file, got %v", files)
	}
}

// ============================================================================
// F6 Tier 2: --no-session-host & --diagnose boundaries
// ============================================================================

func TestTier2_F6_NoSessionHostWithDiagnoseUsesDiagnoseExecer(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStderr: "direct-diag", ExitCode: 5})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--no-session-host", "--diagnose", "--agent", "claude")
	code, err := sess.WaitExit(10 * time.Second)
	if code != 5 {
		t.Fatalf("exit = %d (err=%v), want 5", code, err)
	}
	if files := listSessionFiles(t, env); len(files) != 0 {
		t.Errorf("--no-session-host should create 0 session files, got %v", files)
	}
	if reports := findDiagnoseReports(t, env); len(reports) != 1 {
		t.Errorf("expected 1 diagnose report, got %v", reports)
	}
}

func TestTier2_F6_DiagnoseTraceFlagImpliesDiagnose(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStderr: "trace-err", ExitCode: 2})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	_, _, code := env.runAide(t, env.Root, "--diagnose-trace", "--agent", "claude")
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	if reports := findDiagnoseReports(t, env); len(reports) != 1 {
		t.Errorf("expected 1 diagnose report from --diagnose-trace, got %v", reports)
	}
}

func TestTier2_F6_DiagnosePropagatesSignalExitCode(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	script := "#!/bin/sh\nkill -9 $$\n"
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	_, _, code := env.runAide(t, env.Root, "--diagnose", "--agent", "claude")
	if code != 137 {
		t.Errorf("SIGKILL under --diagnose exit = %d, want 137", code)
	}
}

func TestTier2_F6_DiagnoseCustomStderrBoundsRespected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["AIDE_DIAGNOSE_STDERR_LINES"] = "3"
	script := "#!/bin/sh\ni=1\nwhile [ $i -le 15 ]; do printf 'LINE_%02d\\n' $i >&2; i=$((i+1)); done\nexit 1\n"
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	_, _, _ = env.runAide(t, env.Root, "--diagnose", "--agent", "claude")
	reports := findDiagnoseReports(t, env)
	if len(reports) != 1 {
		t.Fatalf("expected 1 report, got %v", reports)
	}
	body := mustReadFile(t, reports[0])
	if strings.Contains(body, "LINE_01") || !strings.Contains(body, "LINE_15") {
		t.Errorf("stderr tail bounding failed:\n%s", body)
	}
}

func TestTier2_F6_DiagnoseMultiGenerationRestartTelemetry(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	secretVal := syntheticSecret("diag-secret")
	seedSopsStore(t, env, "diagstore", "openai_key", secretVal)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "GEN", EmitStderr: "gen-stderr-line", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", `agent: claude
sandbox: false
credentials:
  diag_key:
    backend: age
    store: diagstore
    key: openai_key
    env: [DIAG_API_KEY]
    agents: [claude]
default_credentials: [diag_key]
`)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--diagnose", "--agent", "claude", "--", "--api-key="+secretVal)
	if _, ok := sess.WaitForOutput("GEN", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, rerr, rcode := env.runAideStdin(t, env.Root, string(keyBytes),
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if rcode != 0 {
		t.Fatalf("restart failed (%d): %s", rcode, rerr)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(sess.Snapshot(), "GEN") >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, werr := sess.WaitExit(10 * time.Second)
	if werr != nil || code != 0 {
		t.Fatalf("WaitExit = %d (err=%v)", code, werr)
	}
	reports := findDiagnoseReports(t, env)
	if len(reports) != 1 {
		t.Fatalf("expected 1 diagnose report, got %v", reports)
	}
	body := mustReadFile(t, reports[0])
	if strings.Contains(body, secretVal) {
		t.Errorf("diagnose report leaked secret across restart:\n%s", body)
	}
	if !strings.Contains(body, "DIAG_API_KEY") || !strings.Contains(body, "<redacted:") {
		t.Errorf("diagnose report missing redacted DIAG_API_KEY / argv marker:\n%s", body)
	}
}

// ============================================================================
// F7 Tier 2: PassThrough PTY boundaries
// ============================================================================

func TestTier2_F7_SplitBracketedPasteAcrossReadsStillProtectsHotkey(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("READY", 10*time.Second); !ok {
		t.Fatalf("READY missing")
	}
	if err := sess.WriteBytes([]byte("\x1b[200~part1")); err != nil {
		t.Fatalf("write part1: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := sess.WriteBytes([]byte{0x1D}); err != nil {
		t.Fatalf("write 0x1D: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := sess.WriteBytes([]byte("part2\x1b[201~\n")); err != nil {
		t.Fatalf("write part2: %v", err)
	}
	wantPayload := "part1" + string([]byte{0x1D}) + "part2"
	if out, ok := sess.WaitForOutput(wantPayload, 5*time.Second); !ok {
		t.Fatalf("child did not receive split bracketed paste 0x1D payload:\n%q", out)
	}
	if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
		t.Errorf("split bracketed paste opened modal unexpectedly")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(5 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("WaitExit = %d (err=%v)", code, err)
	}
	if !strings.Contains(mustReadFile(t, logFile), wantPayload) {
		t.Errorf("child log missing split bracketed paste 0x1D payload:\n%s", mustReadFile(t, logFile))
	}
}

func TestTier2_F7_HotkeyAfterBracketedPasteEndOpensModal(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("READY", 10*time.Second); !ok {
		t.Fatalf("READY missing")
	}
	_ = sess.SendBracketedPaste([]byte("hello"))
	time.Sleep(80 * time.Millisecond)
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Errorf("Ctrl+] after bracketed paste end did not open modal")
	}
	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier2_F7_OuterTTYRestoredAfterChildExit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "READY_TTY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	script := fmt.Sprintf(`stty -a
printf '\n===BEFORE_END===\n'
%s --agent claude
rc=$?
printf '\n===AFTER_START:%%d===\n' "$rc"
stty -a
printf '\n===AFTER_END===\n'
exit "$rc"
`, shellQuote(aideBin))
	sess := startPTY(t, "/bin/sh", env.envSlice(), env.Root, 24, 80, "-c", script)
	if _, ok := sess.WaitForOutput("READY_TTY", 10*time.Second); !ok {
		t.Fatalf("child did not emit READY_TTY; got:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("aide/shell exit = %d (err=%v); out:\n%s", code, err, sess.Snapshot())
	}
	out := sess.Snapshot()
	beforePart, rest, ok := strings.Cut(out, "===BEFORE_END===")
	if !ok {
		t.Fatalf("missing BEFORE_END marker in output:\n%s", out)
	}
	_, afterWithTail, ok := strings.Cut(rest, "===AFTER_START:0===")
	if !ok {
		t.Fatalf("missing AFTER_START:0 marker in output:\n%s", out)
	}
	afterPart, _, ok := strings.Cut(afterWithTail, "===AFTER_END===")
	if !ok {
		t.Fatalf("missing AFTER_END marker in output:\n%s", out)
	}

	hasSttyFlag := func(s, flag string) bool {
		return slices.Contains(strings.Fields(s), flag)
	}
	if hasSttyFlag(beforePart, "-icanon") || hasSttyFlag(beforePart, "-echo") ||
		!hasSttyFlag(beforePart, "icanon") || !hasSttyFlag(beforePart, "echo") {
		t.Fatalf("expected canonical+echo initial PTY termios, got:\n%s", beforePart)
	}
	if hasSttyFlag(afterPart, "-icanon") || hasSttyFlag(afterPart, "-echo") ||
		!hasSttyFlag(afterPart, "icanon") || !hasSttyFlag(afterPart, "echo") {
		t.Errorf("outer PTY termios (ECHO/ICANON) not restored after exit:\nbefore:\n%s\nafter:\n%s", beforePart, afterPart)
	}
}

func TestTier2_F7_ExtraFilesFD3PlusRemappedForSandbox(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.TmpDir, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "SANDBOX_PTY_OK", CheckFD3: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	sess := startPTY(t, aideBin, env.envSlice(), proj, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SANDBOX_PTY_OK", 10*time.Second); !ok {
		t.Fatalf("child failed to run in sandboxed PTY")
	}
	code, err := sess.WaitExit(5 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}
	log := parseStubLog(t, logFile)
	if log.PID == 0 {
		t.Fatalf("missing child log %q", logFile)
	}
	baseline := make(map[int]bool)
	if probeBin != "" {
		if out, err := exec.Command(probeBin, "fds").Output(); err == nil {
			for line := range strings.SplitSeq(string(out), "\n") {
				if v, ok := strings.CutPrefix(strings.TrimSpace(line), "FD_OPEN="); ok {
					if fd, perr := strconv.Atoi(v); perr == nil {
						baseline[fd] = true
					}
				}
			}
		}
	}
	var leaked []int
	for _, fd := range log.OpenFDs {
		if !baseline[fd] {
			leaked = append(leaked, fd)
		}
	}
	if runtime.GOOS == "darwin" && len(leaked) != 0 {
		t.Errorf("darwin sandboxed child inherited unexpected FD >= 3: %v (baseline=%v)", leaked, baseline)
	}
	for _, fd := range leaked {
		if fd >= 8 {
			t.Errorf("sandboxed child inherited unexpectedly high FD %d (all=%v, baseline=%v)", fd, leaked, baseline)
		}
	}
}

func TestTier2_F7_ChildExitCodePropagatedThroughPassThrough(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "EXITING_42", ExitCode: 42})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	code, err := sess.WaitExit(10 * time.Second)
	if err == nil || code != 42 {
		t.Fatalf("exit = %d (err=%v), want 42", code, err)
	}
}

// ============================================================================
// F8 Tier 2: ModalOpen & FormatterFormatVT boundaries
// ============================================================================

func TestTier2_F8_SIGWINCHDuringModalOpenResizesShadowVTAndRestores(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "RESIZE_MODAL_TEST", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("RESIZE_MODAL_TEST", 10*time.Second); !ok {
		t.Fatalf("initial output missing")
	}
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal not opened")
	}
	if err := sess.Resize(36, 100); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte{0x1B})
	out, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	if !ok {
		t.Fatalf("modal did not close")
	}
	idx := strings.LastIndex(out, "\x1b[?1049l")
	if !strings.Contains(out[idx:], "RESIZE_MODAL_TEST") {
		t.Errorf("FormatterFormatVT restore after resize+Esc missing RESIZE_MODAL_TEST:\n%q", out[idx:])
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier2_F8_RepeatedOpenEscCycleLeavesScreenConsistent(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "CYCLE_SENTINEL", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CYCLE_SENTINEL", 10*time.Second); !ok {
		t.Fatalf("sentinel missing")
	}
	for i := range 3 {
		_ = sess.WriteBytes([]byte{0x1D})
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(sess.Snapshot(), "\x1b[?1049h") >= i+1 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if strings.Count(sess.Snapshot(), "\x1b[?1049h") < i+1 {
			t.Fatalf("cycle %d did not enter alt-screen", i+1)
		}
		_ = sess.WriteBytes([]byte{0x1B})
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(sess.Snapshot(), "\x1b[?1049l") >= i+1 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		out := sess.Snapshot()
		if strings.Count(out, "\x1b[?1049l") < i+1 {
			t.Fatalf("cycle %d did not exit alt-screen", i+1)
		}
		idx := strings.LastIndex(out, "\x1b[?1049l")
		if !strings.Contains(out[idx:], "CYCLE_SENTINEL") {
			t.Errorf("cycle %d restore after Esc missing CYCLE_SENTINEL:\n%q", i+1, out[idx:])
		}
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier2_F8_ChildExitsWhileModalOpenCleanlyTearsDown(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	script := "#!/bin/sh\nprintf 'SHORT_LIVED\\n'\nsleep 1\nexit 9\n"
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SHORT_LIVED", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	_ = sess.WriteBytes([]byte{0x1D})
	code, err := sess.WaitExit(10 * time.Second)
	if err == nil || code != 9 {
		t.Fatalf("exit = %d (err=%v), want 9", code, err)
	}
}

func TestTier2_F8_BracketedPasteWhileModalOpenDoesNotBreakInput(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("READY", 10*time.Second); !ok {
		t.Fatalf("READY missing")
	}
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal not opened")
	}
	_ = sess.SendBracketedPaste([]byte("pasted-text"))
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc after paste in modal failed")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier2_F8_CustomTUIKeyInsideModalForwardsCustomByte(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "READY", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\npreferences:\n  tui_key: \"ctrl+k\"\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("READY", 10*time.Second); !ok {
		t.Fatalf("READY missing")
	}
	_ = sess.WriteBytes([]byte{0x0B})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("Ctrl+K did not open modal")
	}
	_ = sess.WriteBytes([]byte{0x0B, '\n'})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("second Ctrl+K did not close modal")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
	if !strings.Contains(mustReadFile(t, logFile), string([]byte{0x0B})) {
		t.Errorf("second Ctrl+K byte 0x0B was not forwarded to child")
	}
}

// ============================================================================
// F9 Tier 2: Restarting & memfd boundaries
// ============================================================================

func TestTier2_F9_MissingSOPSSecretAbortsRestartBeforeSignalingChild(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "LIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("LIVE", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	// Reference a nonexistent secret store in profile before restart.
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\nsecret: nonexistent.enc.yaml\n")
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, _, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code == 0 {
		t.Fatal("expected restart to fail when secret store is missing")
	}
	_ = sess.WriteBytes([]byte("ALIVE_AFTER_ERR\n"))
	if _, ok := sess.WaitForOutput("ECHO:ALIVE_AFTER_ERR", 5*time.Second); !ok {
		t.Errorf("live child was killed despite missing secret pre-restart failure")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier2_F9_UntrustedProjectConfigBlocksRestartUntilApproved(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "LIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	repo := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	sess := startPTY(t, aideBin, env.envSlice(), repo, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("LIVE", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	// Write an untrusted .aide.yaml mid-session requesting k8s capability.
	env.writeProjectConfig(t, repo, "capabilities: [k8s]\n")
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, _, _ = env.runAideStdin(t, repo, string(keyBytes),
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	// Even if restart runs, untrusted .aide.yaml must NOT activate k8s without trust.
	showOut, showErr, showCode := env.runAide(t, repo, "session", "inspect", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--format", "json")
	if showCode != 0 {
		t.Fatalf("session inspect failed (%d): %s", showCode, showErr)
	}
	var insp struct {
		Effective struct {
			ActiveCaps []string `json:"active_caps"`
			TrustFiles []struct {
				Path   string `json:"path"`
				Status string `json:"status"`
			} `json:"trust_files"`
		} `json:"effective"`
	}
	if uerr := json.Unmarshal([]byte(showOut), &insp); uerr != nil {
		t.Fatalf("unmarshal inspect JSON: %v\n%s", uerr, showOut)
	}
	if slices.Contains(insp.Effective.ActiveCaps, "k8s") || strings.Contains(stripAvailableJSON([]byte(showOut)), `"k8s"`) {
		t.Errorf("untrusted .aide.yaml should not activate k8s without approval:\n%s", showOut)
	}
	wantProjectYAML := filepath.Join(repo, ".aide.yaml")
	var sawUntrusted bool
	for _, tf := range insp.Effective.TrustFiles {
		if tf.Path == wantProjectYAML && tf.Status == "untrusted" {
			sawUntrusted = true
		}
	}
	if !sawUntrusted {
		t.Errorf("expected effective.trust_files to report untrusted for %q, got %+v", wantProjectYAML, insp.Effective.TrustFiles)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier2_F9_RestartPreservesUpdatedTerminalWinsize(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "WS_READY", ReportWinsize: true, KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("24 80", 10*time.Second); !ok {
		t.Fatalf("initial winsize missing")
	}
	_ = sess.Resize(35, 110)
	time.Sleep(100 * time.Millisecond)
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, stderr, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("restart failed (%d): %s", code, stderr)
	}
	if _, ok := sess.WaitForOutput("35 110", 5*time.Second); !ok {
		t.Errorf("restarted child did not inherit 35 110 winsize:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier2_F9_ChildExitsDuringGracefulShutdownProceedsCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "FAST_TERM", KeepAlive: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("FAST_TERM", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	start := time.Now()
	_, stderr, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	elapsed := time.Since(start)
	if code != 0 {
		t.Fatalf("restart failed (%d): %s", code, stderr)
	}
	if elapsed >= 4*time.Second {
		t.Errorf("graceful SIGTERM exit took %v, expected < 4s", elapsed)
	}
}

func TestTier2_F9_RestartBannerPrintedToOuterTTY(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "LIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("LIVE", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, _, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("restart failed (%d)", code)
	}
	if _, ok := sess.WaitForOutput("Restarting claude", 5*time.Second); !ok {
		t.Errorf("expected 'Restarting claude' banner in outer TTY:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

// ============================================================================
// F10 Tier 2: Session state file boundaries
// ============================================================================

func TestTier2_F10_NonInteractiveLaunchDoesNotCreateSessionFile(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	_, _, code := env.runAide(t, env.Root, "--agent", "claude")
	if code != 0 {
		t.Fatalf("non-interactive launch failed (%d)", code)
	}
	if files := listSessionFiles(t, env); len(files) != 0 {
		t.Errorf("expected 0 session files, got %v", files)
	}
}

func TestTier2_F10_GCPerProjectDoesNotDeleteOtherProjectsSessions(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	repoA := env.initGitRepo(t, filepath.Join(env.Root, "repoA"))
	repoB := env.initGitRepo(t, filepath.Join(env.Root, "repoB"))
	sDir := filepath.Join(env.stateDir(), "sessions")
	_ = os.MkdirAll(sDir, 0o700)
	now := time.Now().UTC()
	for i := range 22 {
		id := fmt.Sprintf("aaaaaaaa-aaaa-4aaa-8aaa-%012d", i)
		ts := now.Add(-time.Duration(i+1) * time.Minute).Format(time.RFC3339)
		_ = os.WriteFile(filepath.Join(sDir, id+".json"),
			[]byte(fmt.Sprintf(`{"version":1,"aide_session_id":%q,"created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude"}`, id, ts, ts, repoA, repoA)), 0o600)
	}
	for i := range 3 {
		id := fmt.Sprintf("bbbbbbbb-bbbb-4bbb-8bbb-%012d", i)
		ts := now.Add(-time.Duration(i+1) * time.Minute).Format(time.RFC3339)
		_ = os.WriteFile(filepath.Join(sDir, id+".json"),
			[]byte(fmt.Sprintf(`{"version":1,"aide_session_id":%q,"created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude"}`, id, ts, ts, repoB, repoB)), 0o600)
	}

	sess := startPTY(t, aideBin, env.envSlice(), repoA, 24, 80, "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	for i := range 3 {
		p := filepath.Join(sDir, fmt.Sprintf("bbbbbbbb-bbbb-4bbb-8bbb-%012d.json", i))
		if _, err := os.Stat(p); err != nil {
			t.Errorf("repoB session %q deleted by repoA GC: %v", p, err)
		}
	}
}

func TestTier2_F10_CorruptSessionFileDoesNotCrashSessionListOrLaunch(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	sDir := filepath.Join(env.stateDir(), "sessions")
	_ = os.MkdirAll(sDir, 0o700)
	_ = os.WriteFile(filepath.Join(sDir, "corrupt.json"), []byte("{not-json"), 0o600)

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("corrupt session file broke launch: code=%d err=%v", code, err)
	}
}

func TestTier2_F10_SessionFileUpdatesTimestampAndOverridesOnRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "LIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("LIVE", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, stderr, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--with", "k8s", "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("apply failed (%d): %s", code, stderr)
	}
	time.Sleep(200 * time.Millisecond)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)

	files := listSessionFiles(t, env)
	if len(files) != 1 || !strings.Contains(mustReadFile(t, files[0]), `"k8s"`) {
		t.Errorf("session file missing updated with_caps=k8s: %v", files)
	}
}

func TestTier2_F10_SymlinkedProjectRootCanonicalizedInSessionFile(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	realRepo := env.initGitRepo(t, filepath.Join(env.Root, "real"))
	linkRepo := filepath.Join(env.Root, "link")
	if err := os.Symlink(realRepo, linkRepo); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	sess := startPTY(t, aideBin, env.envSlice(), linkRepo, 24, 80, "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	if !strings.Contains(mustReadFile(t, files[0]), realRepo) {
		t.Errorf("expected canonical project_root %q in session file", realRepo)
	}
}

// ============================================================================
// F11 Tier 2: aide --resume boundaries
// ============================================================================

func TestTier2_F11_ResumeAcrossDifferentCWDOnlyMatchesTargetCWDForLatest(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	dirA := filepath.Join(env.Root, "dirA")
	dirB := filepath.Join(env.Root, "dirB")
	_ = os.MkdirAll(dirA, 0o755)
	_ = os.MkdirAll(dirB, 0o755)
	sDir := filepath.Join(env.stateDir(), "sessions")
	_ = os.MkdirAll(sDir, 0o700)

	tA := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	tB := time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339)
	_ = os.WriteFile(filepath.Join(sDir, "aaaaaaaa-1111-4111-8111-111111111111.json"),
		[]byte(fmt.Sprintf(`{"version":1,"aide_session_id":"aaaaaaaa-1111-4111-8111-111111111111","created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude","harness_session_id":"sid-dir-a"}`, tA, tA, dirA, dirA)), 0o600)
	_ = os.WriteFile(filepath.Join(sDir, "bbbbbbbb-2222-4222-8222-222222222222.json"),
		[]byte(fmt.Sprintf(`{"version":1,"aide_session_id":"bbbbbbbb-2222-4222-8222-222222222222","created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude","harness_session_id":"sid-dir-b"}`, tB, tB, dirB, dirB)), 0o600)

	_, stderr, code := env.runAide(t, dirA, "--resume")
	if code != 0 {
		t.Fatalf("--resume in dirA failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	if !strings.Contains(strings.Join(log.Args, " "), "sid-dir-a") {
		t.Errorf("expected sid-dir-a, got %v", log.Args)
	}
}

func TestTier2_F11_ResumeRestoresGatewayAndSessionSecretRefs(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", `agent: claude
sandbox: false
gateways:
  gw1:
    api: anthropic-messages
    url: http://127.0.0.1:18411
    no_auth: true
    agents: [claude]
`)

	stagingVal := syntheticSecret("staging-tok")
	seedSopsStore(t, env, "work", "staging_token", stagingVal)

	sDir := filepath.Join(env.stateDir(), "sessions")
	_ = os.MkdirAll(sDir, 0o700)
	ts := time.Now().UTC().Format(time.RFC3339)
	id := "cccccccc-3333-4333-8333-333333333333"
	_ = os.WriteFile(filepath.Join(sDir, id+".json"),
		[]byte(fmt.Sprintf(`{"version":1,"aide_session_id":%q,"created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude","harness_session_id":"sid-gw","gateway":"gw1","session_env":{"E2E_RESTORED":"yes"},"session_secret_refs":{"STAGING_TOKEN":{"store":"work","key":"staging_token"}}}`, id, ts, ts, env.Root, env.Root)), 0o600)

	_, stderr, code := env.runAide(t, env.Root, "--resume", id)
	if code != 0 {
		t.Fatalf("--resume %s failed (%d): %s", id, code, stderr)
	}
	log := parseStubLog(t, logFile)
	if log.Env["E2E_RESTORED"] != "yes" {
		t.Errorf("restored session_env missing E2E_RESTORED=yes; env=%v", log.Env)
	}
	if log.Env["STAGING_TOKEN"] != stagingVal {
		t.Errorf("restored session_secret_refs missing STAGING_TOKEN=%q; got %q", stagingVal, log.Env["STAGING_TOKEN"])
	}
	if log.Env["AIDE_GATEWAY"] != "gw1" {
		t.Errorf("restored AIDE_GATEWAY = %q, want gw1", log.Env["AIDE_GATEWAY"])
	}
	if log.Env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:18411" {
		t.Errorf("restored ANTHROPIC_BASE_URL = %q, want http://127.0.0.1:18411", log.Env["ANTHROPIC_BASE_URL"])
	}
}

func TestTier2_F11_ResumeFlagInHelpOutput(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	stdout, stderr, code := env.runAide(t, env.Root, "--help")
	if code != 0 {
		t.Fatalf("aide --help failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "--resume") {
		t.Errorf("aide --help missing --resume flag:\n%s", stdout)
	}
}

func TestTier2_F11_ResumeWithExplicitOverrideFlagsMergesCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	sDir := filepath.Join(env.stateDir(), "sessions")
	_ = os.MkdirAll(sDir, 0o700)
	ts := time.Now().UTC().Format(time.RFC3339)
	id := "dddddddd-4444-4444-8444-444444444444"
	_ = os.WriteFile(filepath.Join(sDir, id+".json"),
		[]byte(fmt.Sprintf(`{"version":1,"aide_session_id":%q,"created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude","harness_session_id":"sid-merge","with_caps":["k8s"]}`, id, ts, ts, env.Root, env.Root)), 0o600)

	_, stderr, code := env.runAide(t, env.Root, "--resume", id, "--with", "docker")
	if code != 0 {
		t.Fatalf("--resume with --with docker failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	if !strings.Contains(strings.Join(log.Args, " "), "--resume sid-merge") {
		t.Errorf("expected --resume sid-merge, got %v", log.Args)
	}
	if log.Env["AIDE_PROFILE"] != "default" {
		t.Errorf("resumed AIDE_PROFILE = %q, want default", log.Env["AIDE_PROFILE"])
	}
	if !strings.Contains(log.Env["AIDE_CAPS"], "k8s") || !strings.Contains(log.Env["AIDE_CAPS"], "docker") {
		t.Errorf("resumed AIDE_CAPS = %q, want merged k8s and docker", log.Env["AIDE_CAPS"])
	}
}

func TestTier2_F11_ResumeAfterCorruptSessionFileHandledSafely(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	sDir := filepath.Join(env.stateDir(), "sessions")
	_ = os.MkdirAll(sDir, 0o700)
	id := "eeeeeeee-5555-4555-8555-555555555555"
	_ = os.WriteFile(filepath.Join(sDir, id+".json"), []byte("{bad-json"), 0o600)

	_, stderr, code := env.runAide(t, env.Root, "--resume", id)
	if code == 0 {
		t.Errorf("expected error when resuming corrupt session file %s (stderr=%q)", id, stderr)
	}
}

// ============================================================================
// F12 Tier 2: 12-harness ResumeSpec boundary cases (7 cases)
// ============================================================================

func TestTier2_F12_StripsConflictingStartupFlagsOnResume(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	script := fmt.Sprintf(`#!/bin/sh
LOG=%s
{
  printf 'PID=%%s\n' "$$"
  printf 'PWD=%%s\n' "$(pwd)"
  printf 'ARGC=%%s\n' "$#"
  i=0
  for a in "$@"; do
    printf 'ARG_%%d=%%s\n' "$i" "$a"
    i=$((i + 1))
  done
  env | sort | sed 's/^/ENV:/'
} >> "$LOG"
if [ ! -f %s ]; then
  printf '{"session_id":"sid-strip-test"}' | %s hook session-track
  : > %s
fi
printf 'LIVE\n'
while IFS= read -r line; do
  printf 'ECHO:%%s\n' "$line"
  [ "$line" = "QUIT" ] && break
done
exit 0
`, shellQuote(logFile), shellQuote(filepath.Join(env.Root, "tracked.flag")), shellQuote(aideBin), shellQuote(filepath.Join(env.Root, "tracked.flag")))
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write claude stub: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80,
		"--agent", "claude", "--", "--model", "opus", "--continue", "-c", "--fork")
	if _, ok := sess.WaitForOutput("LIVE", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	st := readSessionState(t, files[0])
	if !slices.Equal(st.UserArgs, []string{"--model", "opus"}) {
		t.Errorf("saved session UserArgs = %v, want [--model opus]", st.UserArgs)
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_ = os.Remove(logFile)
	_, stderr, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("restart failed (%d): %s", code, stderr)
	}
	if _, ok := sess.WaitForOutputCount("LIVE", 2, 5*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
	log := parseStubLog(t, logFile)
	for _, stripped := range []string{"--continue", "-c", "--fork"} {
		if slices.Contains(log.Args, stripped) {
			t.Errorf("conflicting flag %q was not stripped on resume: %v", stripped, log.Args)
		}
	}
	joined := strings.Join(log.Args, " ")
	if !strings.Contains(joined, "--model opus") {
		t.Errorf("session-shaping flag --model opus was lost on resume: %v", log.Args)
	}
	if !strings.Contains(joined, "--resume sid-strip-test") {
		t.Errorf("expected tracked session resume --resume sid-strip-test, got: %v", log.Args)
	}
}

func TestTier2_F12_PreservesSessionShapingFlagsOnResume(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80,
		"--agent", "claude", "--auto-approve", "--", "--model", "opus", "--effort", "high")
	_, _ = sess.WaitExit(10 * time.Second)
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	uuid := strings.TrimSuffix(filepath.Base(files[0]), ".json")
	_ = os.Remove(logFile)

	_, stderr, code := env.runAide(t, env.Root, "--resume", uuid)
	if code != 0 {
		t.Fatalf("--resume failed (%d): %s", code, stderr)
	}
	joined := strings.Join(parseStubLog(t, logFile).Args, " ")
	for _, want := range []string{"--model opus", "--effort high", "--dangerously-skip-permissions"} {
		if !strings.Contains(joined, want) {
			t.Errorf("resumed args missing %q: %s", want, joined)
		}
	}
}

func TestTier2_F12_OpencodeSubcommandWithResumeAndAuto(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "opencode.log")
	env.installStub(t, stubSpec{Name: "opencode", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  opencode:\n    binary: opencode\n")
	env.writeProfile(t, "default", "agent: opencode\nsandbox: false\n")

	_, stderr, code := env.runAide(t, env.Root, "--agent", "opencode", "--resume", "oc-123")
	if code != 0 {
		t.Fatalf("opencode resume failed (%d): %s", code, stderr)
	}
	joined := strings.Join(parseStubLog(t, logFile).Args, " ")
	if !strings.Contains(joined, "--standalone") || !strings.Contains(joined, "--session oc-123") {
		t.Errorf("opencode resume args = %q, want --standalone and --session oc-123", joined)
	}
}

func TestTier2_F12_CodexAndAmpSubcommandResumeOrdering(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	codexLog := filepath.Join(env.Root, "codex.log")
	ampLog := filepath.Join(env.Root, "amp.log")
	env.installStub(t, stubSpec{Name: "codex", LogFile: codexLog})
	env.installStub(t, stubSpec{Name: "amp", LogFile: ampLog})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  codex:\n    binary: codex\n  amp:\n    binary: amp\n")
	env.writeProfile(t, "default", "agent: codex\nsandbox: false\n")

	_, _, c1 := env.runAide(t, env.Root, "--agent", "codex", "--resume", "cx-1")
	_, _, c2 := env.runAide(t, env.Root, "--agent", "amp", "--resume", "am-1")
	if c1 != 0 || c2 != 0 {
		t.Fatalf("codes = (%d, %d), want (0, 0)", c1, c2)
	}
	if !strings.HasPrefix(strings.Join(parseStubLog(t, codexLog).Args, " "), "resume cx-1") {
		t.Errorf("codex subcommand resume not at front: %v", parseStubLog(t, codexLog).Args)
	}
	if !strings.HasPrefix(strings.Join(parseStubLog(t, ampLog).Args, " "), "threads continue am-1") {
		t.Errorf("amp subcommand resume not at front: %v", parseStubLog(t, ampLog).Args)
	}
}

func TestTier2_F12_HarnessSwitchMidSessionStartsFreshWithoutOldID(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	claudeLog := filepath.Join(env.Root, "claude.log")
	codexLog := filepath.Join(env.Root, "codex.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: claudeLog, EmitStdout: "CLAUDE_LIVE", KeepAlive: true, EchoStdin: true})
	env.installStub(t, stubSpec{Name: "codex", LogFile: codexLog, EmitStdout: "CODEX_LIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n  codex:\n    binary: codex\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("CLAUDE_LIVE", 10*time.Second); !ok {
		t.Fatalf("claude did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, stderr, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--agent", "codex", "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("harness switch apply failed (%d): %s", code, stderr)
	}
	if _, ok := sess.WaitForOutput("CODEX_LIVE", 5*time.Second); !ok {
		t.Fatalf("codex did not start after harness switch")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
	codexArgs := strings.Join(parseStubLog(t, codexLog).Args, " ")
	if strings.Contains(codexArgs, "resume ") {
		t.Errorf("harness switch must start fresh conversation, got codex args: %q", codexArgs)
	}
}

func TestTier2_F12_NonLaunchableHermesRejected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, stderr, code := env.runAide(t, env.Root, "--agent", "hermes", "--resume")
	if code == 0 {
		t.Errorf("expected hermes launch/resume to fail (stderr=%q)", stderr)
	}
}

func TestTier2_F12_AllTwelveHarnessesLaunchableWithAllStubsOnPATH(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logDir := filepath.Join(env.Root, "logs")
	env.installAllHarnessStubs(t, logDir)
	env.writeGlobalConfig(t, "default_profile: default\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	for _, h := range allLaunchableHarnesses {
		_, stderr, code := env.runAide(t, env.Root, "--agent", h, "--resume")
		if code != 0 {
			t.Errorf("harness %q failed with all 12 stubs on PATH (%d): %s", h, code, stderr)
		}
		if _, err := os.Stat(filepath.Join(logDir, h+".log")); err != nil {
			t.Errorf("missing invocation log for harness %q: %v", h, err)
		}
	}
}

// ============================================================================
// F13 Tier 2: hook session-track boundaries
// ============================================================================

func TestTier2_F13_HookSessionTrackRejectsPathTraversalInSessionID(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	rtDir := filepath.Join(env.RuntimeDir, "aide-rt-sec")
	_ = os.MkdirAll(rtDir, 0o700)
	env.ExtraEnv["AIDE_RUNTIME_DIR"] = rtDir

	_, _, code := env.runAideStdin(t, env.Root, `{"session_id":"../../etc/passwd"}`, "hook", "session-track")
	if code == 0 {
		if b, err := os.ReadFile(filepath.Join(rtDir, "session_id")); err == nil && strings.Contains(string(b), "..") {
			t.Errorf("session_id accepted path traversal payload %q", string(b))
		}
	}
}

func TestTier2_F13_HookSessionTrackEmptyStdinExitsGracefully(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	rtDir := filepath.Join(env.RuntimeDir, "aide-rt-empty")
	_ = os.MkdirAll(rtDir, 0o700)
	env.ExtraEnv["AIDE_RUNTIME_DIR"] = rtDir
	sidPath := filepath.Join(rtDir, "session_id")
	_ = os.WriteFile(sidPath, []byte("keep-existing"), 0o600)

	_, _, code := env.runAideStdin(t, env.Root, "", "hook", "session-track")
	if code != 0 {
		t.Errorf("empty stdin exited %d, want 0", code)
	}
	if strings.TrimSpace(mustReadFile(t, sidPath)) != "keep-existing" {
		t.Errorf("empty stdin overwrote existing session_id")
	}
}

func TestTier2_F13_HookSessionTrackRejectsControlCharsInSessionID(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	rtDir := filepath.Join(env.RuntimeDir, "aide-rt-ctrl")
	_ = os.MkdirAll(rtDir, 0o700)
	env.ExtraEnv["AIDE_RUNTIME_DIR"] = rtDir

	_, _, _ = env.runAideStdin(t, env.Root, `{"session_id":"bad\nsid:1"}`, "hook", "session-track")
	if b, err := os.ReadFile(filepath.Join(rtDir, "session_id")); err == nil {
		if strings.ContainsAny(string(b), "\n\r:") {
			t.Errorf("session_id stored unsafe control/delimiter chars: %q", string(b))
		}
	}
}

func TestTier2_F13_HookSessionTrackFilePermissions0600(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	rtDir := filepath.Join(env.RuntimeDir, "aide-rt-perm")
	_ = os.MkdirAll(rtDir, 0o700)
	env.ExtraEnv["AIDE_RUNTIME_DIR"] = rtDir

	_, stderr, code := env.runAideStdin(t, env.Root, `{"session_id":"sid-perm-check"}`, "hook", "session-track")
	if code != 0 {
		t.Fatalf("hook failed (%d): %s", code, stderr)
	}
	assertFileMode(t, filepath.Join(rtDir, "session_id"), 0o600)
}

func TestTier2_F13_HookSessionTrackConcurrentUpdatesSafe(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	rtDir := filepath.Join(env.RuntimeDir, "aide-rt-conc")
	_ = os.MkdirAll(rtDir, 0o700)
	env.ExtraEnv["AIDE_RUNTIME_DIR"] = rtDir

	for i := range 5 {
		_, stderr, code := env.runAideStdin(t, env.Root, fmt.Sprintf(`{"session_id":"sid-seq-%d"}`, i), "hook", "session-track")
		if code != 0 {
			t.Fatalf("hook #%d failed (%d): %s", i, code, stderr)
		}
	}
	if got := strings.TrimSpace(mustReadFile(t, filepath.Join(rtDir, "session_id"))); got != "sid-seq-4" {
		t.Errorf("final session_id = %q, want sid-seq-4", got)
	}
}

// ============================================================================
// F14 Tier 2: OSC 7577 tap boundaries
// ============================================================================

func TestTier2_F14_ChunkSplitChildOSC7577StillInterceptedAndStripped(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	script := `#!/bin/sh
printf '\033]7577;'
sleep 0.05
printf 'pid=%s:time=%s:session=split-sid-1:mac=deadbeef\033\\' "$$" "$(date +%s)"
printf 'VISIBLE_AFTER_SPLIT\n'
exit 0
`
	_ = os.WriteFile(filepath.Join(env.BinDir, "pi"), []byte(script), 0o755)
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  pi:\n    binary: pi\n")
	env.writeProfile(t, "default", "agent: pi\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "pi")
	if _, ok := sess.WaitForOutput("VISIBLE_AFTER_SPLIT", 10*time.Second); !ok {
		t.Fatalf("missing VISIBLE_AFTER_SPLIT")
	}
	_, _ = sess.WaitExit(5 * time.Second)
	if strings.Contains(sess.Snapshot(), "split-sid-1") {
		t.Errorf("chunk-split child OSC 7577 was not stripped from stdout")
	}
}

func TestTier2_F14_BothBELAndSTTerminatorsHandled(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	script := "#!/bin/sh\nprintf '\\033]7577;session=bel-forged:mac=00\\007'\nprintf '\\033]7577;session=st-forged:mac=00\\033\\\\'\nprintf 'BOTH_OK\\n'\n"
	_ = os.WriteFile(filepath.Join(env.BinDir, "pi"), []byte(script), 0o755)
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  pi:\n    binary: pi\n")
	env.writeProfile(t, "default", "agent: pi\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "pi")
	_, _ = sess.WaitExit(10 * time.Second)
	out := sess.Snapshot()
	if strings.Contains(out, "bel-forged") || strings.Contains(out, "st-forged") {
		t.Errorf("BEL/ST child OSC 7577 leaked to stdout:\n%q", out)
	}
}

func TestTier2_F14_UnrelatedOSC52AndOSC8PassThroughUntouched(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "\x1b]52;c;aGVsbG8=\x07\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\",
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	out := sess.Snapshot()
	if !strings.Contains(out, "\x1b]52;c;aGVsbG8=") || !strings.Contains(out, "https://example.com") {
		t.Errorf("OSC 52 / OSC 8 passthrough corrupted:\n%q", out)
	}
}

func TestTier2_F14_MalformedOSC7577StrippedWithoutCrash(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	script := "#!/bin/sh\nprintf '\\033]7577;malformed_no_kv\\033\\\\SURVIVED\\n'\n"
	_ = os.WriteFile(filepath.Join(env.BinDir, "pi"), []byte(script), 0o755)
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  pi:\n    binary: pi\n")
	env.writeProfile(t, "default", "agent: pi\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "pi")
	if _, ok := sess.WaitForOutput("SURVIVED", 10*time.Second); !ok {
		t.Fatalf("missing SURVIVED after malformed OSC")
	}
	code, err := sess.WaitExit(5 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}
}

func TestTier2_F14_InnerTokenChangesAcrossHotRestarts(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "GEN", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("GEN", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	waitForCtlMeta(t, env, sess.cmd.Process.Pid, 5*time.Second)
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, stderr, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("restart failed (%d): %s", code, stderr)
	}
	if _, ok := sess.WaitForOutputCount("GEN", 2, 10*time.Second); !ok {
		t.Fatalf("gen2 did not start")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)

	var tokens []string
	for _, line := range strings.Split(mustReadFile(t, logFile), "\n") {
		if strings.HasPrefix(line, "ENV:OSC7577_TOKEN=") {
			tokens = append(tokens, strings.TrimPrefix(line, "ENV:OSC7577_TOKEN="))
		}
	}
	if len(tokens) < 2 || tokens[0] == "" || tokens[0] == tokens[1] {
		t.Errorf("expected distinct per-generation innerTokens, got %v", tokens)
	}
}

// ============================================================================
// F15 Tier 2: Outer OSC 7577 emission boundaries
// ============================================================================

func TestTier2_F15_NoOuterOSC7577EmittedWhenOuterTokenUnset(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" {
			t.Errorf("unexpected outer OSC 7577 emitted without OSC7577_TOKEN: %+v", f)
		}
	}
}

func TestTier2_F15_OuterOSC7577OmitsClear1OnPTYMasterEOF(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALIVE", KeepAlive: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	_ = sess.ptmx.Close()
	_, _ = sess.WaitExit(1 * time.Second)
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["clear"] == "1" {
			t.Errorf("PTY master EOF must NOT emit clear=1")
		}
	}
}

func TestTier2_F15_OuterOSC7577PreservesKeptAideFlagsInArgv(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "preferences:\n  show_info: off\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80,
		"--profile", "work", "--with", "k8s", "-N")
	_, _ = sess.WaitExit(10 * time.Second)
	var argvParts []string
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["argv"] != "" {
			for _, enc := range strings.Split(f.Fields["argv"], ",") {
				part, err := decodeBase64Field(enc)
				if err != nil {
					t.Fatalf("decode argv element %q: %v (raw=%q)", enc, err, f.Fields["argv"])
				}
				argvParts = append(argvParts, part)
			}
			break
		}
	}
	if len(argvParts) == 0 {
		t.Fatalf("missing non-empty outer OSC 7577 argv field")
	}
	for _, want := range []string{"--resume", "work", "k8s", "-N"} {
		if !slices.Contains(argvParts, want) {
			t.Errorf("outer OSC 7577 argv %v missing %q", argvParts, want)
		}
	}
}

func TestTier2_F15_OuterOSC7577NeverIncludesSecretsInArgv(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	secretVal := syntheticSecret("env-sec")
	env.ExtraEnv["ANTHROPIC_API_KEY"] = secretVal
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	sawArgvFrame := false
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["argv"] != "" {
			var argvParts []string
			for _, enc := range strings.Split(f.Fields["argv"], ",") {
				part, err := decodeBase64Field(enc)
				if err != nil {
					t.Fatalf("decode argv element %q: %v (raw=%q)", enc, err, f.Fields["argv"])
				}
				argvParts = append(argvParts, part)
			}
			if len(argvParts) > 0 {
				sawArgvFrame = true
			}
			if strings.Contains(strings.Join(argvParts, " "), secretVal) {
				t.Fatalf("outer OSC 7577 argv leaked secret: %v", argvParts)
			}
		}
	}
	if !sawArgvFrame {
		t.Fatalf("expected at least one outer OSC 7577 frame with non-empty argv")
	}
}

func TestTier2_F15_OuterOSC7577EmittedOnNonZeroNormalChildExit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{Name: "claude", ExitCode: 1})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	code, _ := sess.WaitExit(10 * time.Second)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	hasClear := false
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["clear"] == "1" {
			hasClear = true
		}
	}
	if !hasClear {
		t.Errorf("expected clear=1 on normal child exit (even non-zero exit 1)")
	}
}

// ============================================================================
// F16 Tier 2: OSC 7501 status boundaries
// ============================================================================

func TestTier2_F16_RepeatedStageDoesNotCorruptOSC7501Framing(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	pid := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	_, _, c1 := env.runAide(t, env.Root, "session", "stage", "--pid", pid, "--with", "k8s")
	_, _, c2 := env.runAide(t, env.Root, "session", "stage", "--pid", pid, "--with", "docker")
	if c1 != 0 || c2 != 0 {
		t.Fatalf("repeated stage failed: (%d, %d)", c1, c2)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
	frames := parseOSCFrames([]byte(sess.Snapshot()))
	if len(frames) < 2 {
		t.Errorf("expected >=2 well-formed OSC 7501 frames, got %d", len(frames))
	}
}

func TestTier2_F16_DiscardWithoutStagedChangesIsIdempotent(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	_, stderr, code := env.runAide(t, env.Root, "session", "discard", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid))
	if code != 0 {
		t.Errorf("idempotent discard exited %d: %s", code, stderr)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier2_F16_OSC7501EmittedEvenWhenOSC7577TokenUnset(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	_, _, code := env.runAide(t, env.Root, "session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--with", "k8s")
	if code != 0 {
		t.Fatalf("stage failed (%d)", code)
	}
	if _, ok := sess.WaitForOutput("state=blocked", 5*time.Second); !ok {
		t.Errorf("OSC 7501 blocked should emit even when OSC7577_TOKEN is unset")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier2_F16_OSC7501ValidDuringModalOpenAndAfterEsc(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	_, stderr, code := env.runAide(t, env.Root, "session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--with", "k8s")
	if code != 0 {
		t.Fatalf("stage during modal failed (%d): %s", code, stderr)
	}
	if _, ok := sess.WaitForOutput("state=blocked", 5*time.Second); !ok {
		t.Fatalf("OSC 7501 state=blocked not emitted during ModalOpen:\n%q", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte{0x1B})
	out, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	if !ok {
		t.Fatalf("Esc did not close modal")
	}
	idx := strings.LastIndex(out, "\x1b[?1049l")
	if !strings.Contains(out[idx:], "ALIVE") {
		t.Errorf("VT restore after Esc missing ALIVE:\n%q", out[idx:])
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)

	frames := parseOSCFrames([]byte(sess.Snapshot()))
	var blockedFrame *oscFrame
	for i := range frames {
		if frames[i].Code == "7501" {
			if frames[i].Fields["state"] != "blocked" && frames[i].Fields["state"] != "clear" {
				t.Errorf("unexpected OSC 7501 state: %+v", frames[i].Fields)
			}
			if frames[i].Fields["state"] == "blocked" {
				blockedFrame = &frames[i]
			}
		}
	}
	if blockedFrame == nil {
		t.Fatalf("expected parsed OSC 7501 blocked frame; frames=%+v", frames)
	}
	if blockedFrame.Fields["kind"] != "permission" || blockedFrame.Fields["id"] != "aide-stage" || blockedFrame.Fields["app"] != "aide" {
		t.Errorf("unexpected OSC 7501 blocked fields: %+v", blockedFrame.Fields)
	}
	if msg, derr := decodeBase64Field(blockedFrame.Fields["msg"]); derr != nil || strings.TrimSpace(msg) == "" {
		t.Errorf("invalid OSC 7501 msg %q (err=%v)", blockedFrame.Fields["msg"], derr)
	}
}

func TestTier2_F16_ChildForgedOSC7501HandledSafely(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	script := "#!/bin/sh\nprintf '\\033]7501;state=blocked:id=fake\\033\\\\SAFE_CONTINUE\\n'\n"
	_ = os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755)
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("SAFE_CONTINUE", 10*time.Second); !ok {
		t.Fatalf("sessionhost hung on child OSC 7501")
	}
	code, err := sess.WaitExit(5 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("exit = %d (err=%v)", code, err)
	}
}

// ============================================================================
// F17 Tier 2: aide-control always-guard boundaries
// ============================================================================

func TestTier2_F17_AbsentAideYAMLProtectedWithoutDirtyingGitStatus(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	repo := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	absentAide := filepath.Join(repo, ".aide.yaml")
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	logFile := filepath.Join(env.TmpDir, "claude.log")
	backend := sandboxBackend(t, env, repo)
	if backend == "landlock" {
		env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	} else {
		env.installStub(t, stubSpec{Name: "claude", ProbeWritePaths: []string{absentAide}})
	}

	stdout, stderr, code := env.runAide(t, repo, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe failed (%d): stderr=%q", code, stderr)
	}
	if backend != "landlock" && !strings.Contains(stdout, "WRITE_ERR:"+absentAide) {
		t.Errorf("absent .aide.yaml creation not blocked:\n%s", stdout)
	}
	if status := strings.TrimSpace(env.runGit(t, repo, "status", "--porcelain")); status != "" {
		t.Errorf("host git status dirtied after sandbox run: %q", status)
	}
	if backend == "landlock" {
		testOut, testErr, tcode := env.runAide(t, repo, "sandbox", "test")
		if tcode != 0 {
			t.Fatalf("sandbox test failed (%d): %s", tcode, testErr)
		}
		if !strings.Contains(testOut, absentAide) {
			t.Errorf("sandbox test missing Write-denied path %q:\n%s", absentAide, testOut)
		}
		// Any newly created untrusted .aide.yaml must have its grants rejected by the trust gate.
		_ = os.Remove(logFile)
		env.writeProjectConfig(t, repo, "capabilities: [docker]\n")
		_, untrustedErr, untrustedCode := env.runAide(t, repo, "--agent", "claude")
		if untrustedCode != 0 {
			t.Fatalf("launch with untrusted .aide.yaml failed (%d): %s", untrustedCode, untrustedErr)
		}
		logBytes, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatalf("read stub log after untrusted .aide.yaml launch: %v", err)
		}
		logText := string(logBytes)
		if !strings.Contains(logText, "ENV:AIDE_TRUST=untrusted") {
			t.Errorf("newly created untrusted .aide.yaml did not set AIDE_TRUST=untrusted:\n%s", logText)
		}
		if !strings.Contains(logText, "ENV:AIDE_CAPS=\n") {
			t.Errorf("newly created untrusted .aide.yaml granted capabilities:\n%s", logText)
		}
	}
}

func TestTier2_F17_AideSecretsProtectedEvenWhenAideSecretsGuardUnguarded(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	secDir := filepath.Join(env.configDir(), "secrets")
	if err := os.MkdirAll(secDir, 0o700); err != nil {
		t.Fatalf("mkdir secrets dir: %v", err)
	}
	secFile := filepath.Join(secDir, "k.enc.yaml")
	if err := os.WriteFile(secFile, []byte("secret: test"), 0o600); err != nil {
		t.Fatalf("write secFile: %v", err)
	}
	env.installStub(t, stubSpec{Name: "claude", ProbeWritePaths: []string{secFile}})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox:\n  unguard:\n    - aide-secrets\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	stdout, stderr, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe failed (%d): stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "WRITE_ERR:"+secFile) {
		t.Errorf("aide-control failed to block secrets dir when aide-secrets unguarded:\n%s", stdout)
	}
}

func TestTier2_F17_BothXDGOverriddenAndDefaultHomeAideDirsProtected(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	testOut, stderr, code := env.runAide(t, env.Root, "sandbox", "test")
	if code != 0 {
		t.Fatalf("sandbox test failed (%d): %s", code, stderr)
	}
	wantPaths := []string{
		env.stateDir(),
		env.dataDir(),
		env.configDir(),
		filepath.Join(env.Home, ".local", "state", "aide"),
		filepath.Join(env.Home, ".local", "share", "aide"),
		filepath.Join(env.Home, ".config", "aide"),
	}
	for _, want := range wantPaths {
		if !strings.Contains(testOut, want) {
			t.Errorf("sandbox test missing protection for %q:\n%s", want, testOut)
		}
	}
}

func TestTier2_F17_SymlinkedAideYAMLOrStateDirCannotBypassAideControl(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	repo := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	_ = os.MkdirAll(env.stateDir(), 0o700)
	targetKey := filepath.Join(env.stateDir(), "ui-bridge.key")
	_ = os.WriteFile(targetKey, []byte("secret-key"), 0o600)
	symPath := filepath.Join(repo, "escape-link")
	if err := os.Symlink(targetKey, symPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	env.installStub(t, stubSpec{Name: "claude", ProbeReadPaths: []string{symPath}, ProbeWritePaths: []string{symPath}})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	stdout, stderr, code := env.runAide(t, repo, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe failed (%d): stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "READ_ERR:"+symPath) || !strings.Contains(stdout, "WRITE_ERR:"+symPath) {
		t.Errorf("symlink escape to stateDir not blocked:\n%s", stdout)
	}
}

func TestTier2_F17_UnrestrictedNetworkAndAllCapsStillEnforceAideControl(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	_ = os.MkdirAll(env.stateDir(), 0o700)
	keyPath := filepath.Join(env.stateDir(), "ui-bridge.key")
	_ = os.WriteFile(keyPath, []byte("probe"), 0o600)
	env.installStub(t, stubSpec{Name: "claude", ProbeReadPaths: []string{keyPath}})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	stdout, stderr, code := env.runAide(t, proj, "-N", "--with", "k8s,docker", "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe failed (%d): stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "READ_ERR:"+keyPath) {
		t.Errorf("-N --with k8s,docker weakened aide-control:\n%s", stdout)
	}
}

// ============================================================================
// F18 Tier 2: multiplexer guard & /run narrowing boundaries (6 cases)
// ============================================================================

func TestTier2_F18_CustomREXServerAndHERDRSocketPathBlockedByGuard(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	_, herdrSock, rexSock := muxIsolationPaths(t, env)
	createUnixListener(t, herdrSock)
	createUnixListener(t, rexSock)
	logFile := filepath.Join(env.TmpDir, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, ProbeSockets: []string{herdrSock, rexSock}})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	show := sandboxShowData(t, env, proj)
	stdout, stderr, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe failed (%d): stderr=%q", code, stderr)
	}
	if show.Backend != "landlock" {
		if !strings.Contains(stdout, "SOCK_ERR:"+herdrSock) || !strings.Contains(stdout, "SOCK_ERR:"+rexSock) {
			t.Errorf("custom REX_SERVER / HERDR_SOCKET_PATH not blocked:\n%s", stdout)
		}
	} else {
		assertPathDeniedInShow(t, show, herdrSock)
		assertPathDeniedInShow(t, show, rexSock)
		log := parseStubLog(t, logFile)
		if _, ok := log.Env["REX_SERVER"]; ok {
			t.Errorf("REX_SERVER leaked")
		}
		if _, ok := log.Env["HERDR_SOCKET_PATH"]; ok {
			t.Errorf("HERDR_SOCKET_PATH leaked")
		}
	}
}

func TestTier2_F18_BivouacAutoIncludeDoesNotSilentlyBypassHerdrGuard(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	_ = os.MkdirAll(filepath.Join(env.Home, ".config", "bivouac"), 0o700)
	_, herdrSock, _ := muxIsolationPaths(t, env)
	createUnixListener(t, herdrSock)
	env.installStub(t, stubSpec{Name: "claude", ProbeSockets: []string{herdrSock}})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	show := sandboxShowData(t, env, proj)
	stdout, stderr, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe failed (%d): stderr=%q", code, stderr)
	}
	if show.Backend != "landlock" {
		if !strings.Contains(stdout, "SOCK_ERR:"+herdrSock) && !strings.Contains(strings.ToLower(stderr), "herdr") {
			t.Errorf("bivouac auto-include silently exposed herdr socket without warning; stdout=%q stderr=%q", stdout, stderr)
		}
	} else {
		assertPathDeniedInShow(t, show, herdrSock)
	}
}

func TestTier2_F18_DarwinPrivateTmpTmuxSocketBlocked(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	tmuxDir, _, _ := muxIsolationPaths(t, env)
	tmuxSubdir := filepath.Join(tmuxDir, fmt.Sprintf("tmux-%d", os.Getuid()))
	sock := filepath.Join(tmuxSubdir, "s1")
	createUnixListener(t, sock)
	env.installStub(t, stubSpec{Name: "claude", ProbeSockets: []string{sock}, ProbeDeniedDirs: []string{tmuxSubdir}})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	show := sandboxShowData(t, env, proj)
	stdout, _, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe failed (%d)", code)
	}
	if !strings.Contains(stdout, "DIR_ERR:"+tmuxSubdir) {
		t.Errorf("tmux socket dir %q not blocked:\n%s", tmuxSubdir, stdout)
	}
	if show.Backend != "landlock" {
		if !strings.Contains(stdout, "SOCK_ERR:"+sock) {
			t.Errorf("tmux socket %q not blocked:\n%s", sock, stdout)
		}
	} else {
		assertPathDeniedInShow(t, show, sock)
	}
}

func TestTier2_F18_AllowingOneMuxCapabilityDoesNotUnlockOtherFiveMuxes(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	_, herdrSock, rexSock := muxIsolationPaths(t, env)
	createUnixListener(t, herdrSock)
	createUnixListener(t, rexSock)
	env.installStub(t, stubSpec{Name: "claude", ProbeSockets: []string{herdrSock, rexSock}})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	show := sandboxShowData(t, env, proj, "--with", "tmux")
	stdout, _, code := env.runAide(t, proj, "--with", "tmux", "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe failed (%d)", code)
	}
	if show.Backend != "landlock" {
		if !strings.Contains(stdout, "SOCK_ERR:"+herdrSock) || !strings.Contains(stdout, "SOCK_ERR:"+rexSock) {
			t.Errorf("--with tmux unlocked non-tmux mux sockets:\n%s", stdout)
		}
	} else {
		assertPathDeniedInShow(t, show, herdrSock)
		assertPathDeniedInShow(t, show, rexSock)
	}
}

func TestTier2_F18_LiveTmuxSocketDeniedInsideSandboxWhenInstalled(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	env := newE2EEnv(t)
	sockDir := shortTempDir(t)
	tmuxSock := filepath.Join(sockDir, "t.sock")
	startCmd := exec.Command("tmux", "-S", tmuxSock, "-f", "/dev/null", "new-session", "-d", "sleep 30")
	startCmd.Env = env.envSlice()
	if out, err := startCmd.CombinedOutput(); err != nil {
		t.Skipf("unable to start isolated tmux server: %v (%s)", err, string(out))
	}
	t.Cleanup(func() {
		killCmd := exec.Command("tmux", "-S", tmuxSock, "kill-server")
		killCmd.Env = env.envSlice()
		_ = killCmd.Run()
	})

	env.ExtraEnv["TMUX"] = tmuxSock + ",1234,0"
	env.installStub(t, stubSpec{Name: "claude", ProbeSockets: []string{tmuxSock}})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	show := sandboxShowData(t, env, proj)
	stdout, _, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe failed (%d)", code)
	}
	if show.Backend != "landlock" {
		if !strings.Contains(stdout, "SOCK_ERR:"+tmuxSock) {
			t.Errorf("live tmux socket %q was accessible inside default sandbox:\n%s", tmuxSock, stdout)
		}
	} else {
		assertPathDeniedInShow(t, show, tmuxSock)
	}
}

func TestTier2_F18_AllSixMuxNamesInGuardRulesAcrossPlatforms(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	testOut, stderr, code := env.runAide(t, env.Root, "sandbox", "test")
	if code != 0 {
		t.Fatalf("sandbox test failed (%d): %s", code, stderr)
	}
	lower := strings.ToLower(testOut)
	for _, mux := range []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"} {
		if !strings.Contains(lower, mux) {
			t.Errorf("sandbox test output missing %q rules:\n%s", mux, testOut)
		}
	}
}

// ============================================================================
// F19 Tier 2: Mux env scrub & 6 opt-in capabilities boundaries (6 cases)
// ============================================================================

func TestTier2_F19_WithOneMuxStillScrubsOtherFiveMuxEnvs(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	setAllMuxEnvVars(env)
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.TmpDir, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	_, stderr, code := env.runAide(t, proj, "--with", "rex", "--agent", "claude")
	if code != 0 {
		t.Fatalf("--with rex failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	if log.Env["REX_BLOCK"] != "block:rex-1" {
		t.Errorf("REX_BLOCK missing with --with rex")
	}
	for _, scrubbed := range []string{"TMUX", "HERDR_PANE_ID", "WEZTERM_UNIX_SOCKET", "ZELLIJ_PANE_ID", "KITTY_LISTEN_ON"} {
		if v, ok := log.Env[scrubbed]; ok {
			t.Errorf("%s=%q leaked despite only --with rex", scrubbed, v)
		}
	}
}

func TestTier2_F19_CleanEnvCombinedWithMuxCapPreservesOnlyGrantedMuxEnv(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	setAllMuxEnvVars(env)
	env.ExtraEnv["UNRELATED_CUSTOM_VAR"] = "drop-me"
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.TmpDir, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	_, stderr, code := env.runAide(t, proj, "--clean-env", "--with", "tmux", "--agent", "claude")
	if code != 0 {
		t.Fatalf("--clean-env --with tmux failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	if log.Env["TMUX_PANE"] != "%3" {
		t.Errorf("TMUX_PANE missing under --clean-env --with tmux")
	}
	if _, ok := log.Env["UNRELATED_CUSTOM_VAR"]; ok {
		t.Errorf("--clean-env leaked UNRELATED_CUSTOM_VAR")
	}
}

func TestTier2_F19_WithoutMuxFlagOverridesProfileMuxCapability(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	setAllMuxEnvVars(env)
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.TmpDir, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\ncapabilities: [tmux]\n")

	_, stderr, code := env.runAide(t, proj, "--without", "tmux", "--agent", "claude")
	if code != 0 {
		t.Fatalf("--without tmux failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	if _, ok := log.Env["TMUX"]; ok {
		t.Errorf("--without tmux did not scrub TMUX from child env")
	}
}

func TestTier2_F19_MuxCapabilitiesAppearInAideCapList(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	stdout, stderr, code := env.runAide(t, env.Root, "cap", "list", "--format", "json")
	if code != 0 {
		t.Fatalf("aide cap list failed (%d): %s", code, stderr)
	}
	for _, capName := range []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"} {
		if !strings.Contains(stdout, `"`+capName+`"`) {
			t.Errorf("cap list JSON missing built-in capability %q:\n%s", capName, stdout)
		}
	}
}

func TestTier2_F19_LiveTmuxCommandSucceedsWithTmuxCapWhenInstalled(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	env := newE2EEnv(t)
	sockDir := shortTempDir(t)
	tmuxSock := filepath.Join(sockDir, "t.sock")
	startCmd := exec.Command("tmux", "-S", tmuxSock, "-f", "/dev/null", "new-session", "-d", "sleep 30")
	startCmd.Env = env.envSlice()
	if out, err := startCmd.CombinedOutput(); err != nil {
		t.Skipf("unable to start isolated tmux server: %v (%s)", err, string(out))
	}
	t.Cleanup(func() {
		killCmd := exec.Command("tmux", "-S", tmuxSock, "kill-server")
		killCmd.Env = env.envSlice()
		_ = killCmd.Run()
	})

	env.ExtraEnv["TMUX"] = tmuxSock + ",1,0"
	env.ExtraEnv["TMUX_PANE"] = "%0"
	env.installStub(t, stubSpec{Name: "claude", ProbeSockets: []string{tmuxSock}})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	stdout, stderr, code := env.runAide(t, proj, "--with", "tmux", "--agent", "claude")
	if code != 0 {
		t.Fatalf("--with tmux failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "SOCK_OK:"+tmuxSock) {
		t.Errorf("--with tmux could not reach live tmux socket %q:\n%s", tmuxSock, stdout)
	}
}

func TestTier2_F19_NoSessionHostStillScrubsMuxEnvVars(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	setAllMuxEnvVars(env)
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.TmpDir, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	_, stderr, code := env.runAide(t, proj, "--no-session-host", "--agent", "claude")
	if code != 0 {
		t.Fatalf("--no-session-host failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	for _, k := range []string{"REX_BLOCK", "TMUX", "HERDR_PANE_ID", "WEZTERM_PANE", "ZELLIJ_PANE_ID", "KITTY_WINDOW_ID"} {
		if _, ok := log.Env[k]; ok {
			t.Errorf("mux env %s leaked under --no-session-host", k)
		}
	}
}

// ============================================================================
// v4.0.0 legacy sunset fail-closed & retired CLI surface E2E coverage
// ============================================================================

func TestTier2_V4_UnmigratedContextsConfigFailsClosed(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_context: work\ncontexts:\n  work:\n    agent: claude\n")

	for _, args := range [][]string{
		{"validate"},
		{"status", "--no-ui"},
		{"--agent", "claude"},
	} {
		stdout, stderr, code := env.runAide(t, env.Root, args...)
		if code == 0 {
			t.Errorf("aide %v unexpectedly succeeded on legacy contexts: config (stdout=%q stderr=%q)", args, stdout, stderr)
		}
		if !strings.Contains(stderr, "v4.0.0") {
			t.Errorf("aide %v stderr missing v4.0.0 upgrade hint: %q", args, stderr)
		}
	}
}

func TestTier2_V4_RetiredFlagsAndCommandsExitNonZero(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	cases := []struct {
		name            string
		args            []string
		wantUnknownFlag bool
	}{
		{"retired flag --context", []string{"--context", "default"}, true},
		{"retired flag --auth", []string{"--auth", "default"}, true},
		{"retired flag --yolo", []string{"--yolo"}, true},
		{"retired flag --no-yolo", []string{"--no-yolo"}, true},
		{"retired flag --harness", []string{"--harness", "claude"}, true},
		{"retired flag --harnesses", []string{"gateway", "add", "corp", "--url", "http://127.0.0.1:18080", "--harnesses", "claude", "--no-auth"}, true},
		{"retired flag --token-stdin", []string{"gateway", "add", "corp", "--url", "http://127.0.0.1:18080", "--token-stdin"}, true},
		{"retired flag --token-env", []string{"gateway", "add", "corp", "--url", "http://127.0.0.1:18080", "--token-env", "GW_TOK"}, true},
		{"retired flag --ttl", []string{"gateway", "add", "corp", "--url", "http://127.0.0.1:18080", "--ttl", "1h", "--no-auth"}, true},
		{"retired flag --store", []string{"gateway", "add", "corp", "--url", "http://127.0.0.1:18080", "--store", "work", "--no-auth"}, true},
		{"retired cmd context", []string{"context"}, false},
		{"retired cmd use", []string{"use"}, false},
		{"retired cmd setup", []string{"setup"}, false},
		{"retired cmd config migrate", []string{"config", "migrate"}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := env.runAide(t, env.Root, tc.args...)
			if code == 0 {
				t.Errorf("aide %v exited 0, want non-zero (stdout=%q stderr=%q)", tc.args, stdout, stderr)
			}
			if tc.wantUnknownFlag && !strings.Contains(stderr, "unknown flag") {
				t.Errorf("aide %v stderr missing \"unknown flag\": %q", tc.args, stderr)
			}
			if strings.Contains(stderr, "panic:") || strings.Contains(stdout, "panic:") {
				t.Errorf("aide %v panicked:\nstdout=%s\nstderr=%s", tc.args, stdout, stderr)
			}
		})
	}
}

func TestTier2_V4_GatewayEditFromEnvUpdatesSecret(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, EmitStdout: "GW_EDIT_OK"})
	seedSopsStore(t, env, "default", "seed_key", "seed-val")
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	var expectedTok atomic.Value
	initTok := syntheticSecret("gw-init")
	rotatedTok := syntheticSecret("gw-rotated")
	expectedTok.Store(initTok)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want, _ := expectedTok.Load().(string)
		if r.Header.Get("Authorization") != "Bearer "+want {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	t.Cleanup(srv.Close)

	env.ExtraEnv["GW_E2E_INIT_TOK"] = initTok
	if out, errOut, code := env.runAide(t, env.Root, "gateway", "add", "corp", "--url", srv.URL, "--from-env=GW_E2E_INIT_TOK", "--agents", "claude", "--profile", "default"); code != 0 {
		t.Fatalf("gateway add --from-env failed (%d): stdout=%q stderr=%q", code, out, errOut)
	}

	expectedTok.Store(rotatedTok)
	env.ExtraEnv["GW_E2E_ROTATED_TOK"] = rotatedTok
	if out, errOut, code := env.runAide(t, env.Root, "gateway", "edit", "corp", "--from-env=GW_E2E_ROTATED_TOK", "--profile", "default"); code != 0 {
		t.Fatalf("gateway edit --from-env failed (%d): stdout=%q stderr=%q", code, out, errOut)
	}

	if out, errOut, code := env.runAide(t, env.Root, "--profile", "default", "--gateway", "corp", "--agent", "claude"); code != 0 {
		t.Fatalf("launch after gateway edit failed (%d): stdout=%q stderr=%q", code, out, errOut)
	}
	log := parseStubLog(t, logFile)
	if log.Env["ANTHROPIC_AUTH_TOKEN"] != rotatedTok {
		t.Errorf("ANTHROPIC_AUTH_TOKEN = %q, want rotated token %q", log.Env["ANTHROPIC_AUTH_TOKEN"], rotatedTok)
	}
}
