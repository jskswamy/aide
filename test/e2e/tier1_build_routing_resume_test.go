package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// ============================================================================
// F1: build-libghostty-vt.sh & make libghostty-vt
// ============================================================================

func TestTier1_F1_HelpFlagPrintsUsageAndTargets(t *testing.T) {
	t.Parallel()
	cmd := exec.Command(filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"), "--help")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build-libghostty-vt.sh --help failed: %v\n%s", err, string(out))
	}
	s := string(out)
	for _, want := range []string{"--target", "--all", "FORCE=1", "ALLOW_ZIG_VERSION_MISMATCH=1"} {
		if !strings.Contains(s, want) {
			t.Errorf("--help output missing %q:\n%s", want, s)
		}
	}
}

func TestTier1_F1_PinnedCommitAndTargetsInScript(t *testing.T) {
	t.Parallel()
	raw := mustReadFile(t, filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"))
	for _, want := range []string{
		`GHOSTTY_COMMIT="74d1983f27eb004ef442c8353bd703eba19c93b6"`,
		`REQUIRED_ZIG_VERSION="0.17.1"`,
		"darwin/arm64) echo \"aarch64-macos\"",
		"darwin/amd64) echo \"x86_64-macos\"",
		"linux/amd64)  echo \"x86_64-linux-musl\"",
		"linux/arm64)  echo \"aarch64-linux-musl\"",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("build-libghostty-vt.sh missing %q", want)
		}
	}
}

func TestTier1_F1_CachedFastPathWithMatchingZig(t *testing.T) {
	t.Parallel()
	prefix := filepath.Join(repoRoot, ".cache", "libghostty-vt", runtime.GOOS+"-"+runtime.GOARCH)
	if _, err := os.Stat(filepath.Join(prefix, "lib", "libghostty-vt.a")); err != nil {
		t.Skipf("cached libghostty-vt prefix %q missing; run make libghostty-vt first", prefix)
	}
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "zig",
		EmitStdout: "0.17.1",
	})
	cmd := exec.Command(filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"))
	cmd.Dir = repoRoot
	cmd.Env = env.envSlice()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cached build-libghostty-vt.sh failed: %v\n%s", err, string(out))
	}
	wantPrefix := fmt.Sprintf("libghostty-vt (%s/%s) cached at", runtime.GOOS, runtime.GOARCH)
	if !strings.Contains(string(out), wantPrefix) {
		t.Errorf("expected cached message %q, got:\n%s", wantPrefix, string(out))
	}
}

func TestTier1_F1_CachedArtifactsComplete(t *testing.T) {
	t.Parallel()
	prefix := filepath.Join(repoRoot, ".cache", "libghostty-vt", runtime.GOOS+"-"+runtime.GOARCH)
	if _, err := os.Stat(prefix); err != nil {
		t.Skipf("cached libghostty-vt prefix %q missing; run make libghostty-vt first", prefix)
	}
	for _, rel := range []string{
		filepath.Join("lib", "libghostty-vt.a"),
		filepath.Join("include", "ghostty", "vt.h"),
		filepath.Join("lib", "pkgconfig", "libghostty-vt-static.pc"),
	} {
		p := filepath.Join(prefix, rel)
		info, err := os.Stat(p)
		if err != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty cached artifact %q (err=%v)", p, err)
		}
	}
	pc := mustReadFile(t, filepath.Join(prefix, "lib", "pkgconfig", "libghostty-vt-static.pc"))
	if !strings.Contains(pc, "ghostty-vt") {
		t.Errorf("pkg-config file missing ghostty-vt:\n%s", pc)
	}
}

func TestTier1_F1_MakefileTargetsWireCGoAndLibghostty(t *testing.T) {
	t.Parallel()
	mk := mustReadFile(t, filepath.Join(repoRoot, "Makefile"))
	for _, want := range []string{
		"libghostty-vt:",
		"./scripts/build-libghostty-vt.sh",
		"CGO_ENABLED=1",
		"PKG_CONFIG_PATH=",
		"PKG_CONFIG_PATH_FOR_TARGET=",
		"scripts/pkg-config-libghostty.sh",
	} {
		if !strings.Contains(mk, want) {
			t.Errorf("Makefile missing %q", want)
		}
	}
	pcWrapper := mustReadFile(t, filepath.Join(repoRoot, "scripts", "pkg-config-libghostty.sh"))
	for _, want := range []string{"-DGHOSTTY_STATIC", "libghostty-vt.a"} {
		if !strings.Contains(pcWrapper, want) {
			t.Errorf("scripts/pkg-config-libghostty.sh missing %q", want)
		}
	}
	cmd := exec.Command("make", "-n", "build")
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make -n build failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "CGO_ENABLED=1") {
		t.Errorf("make -n build missing CGO_ENABLED=1:\n%s", string(out))
	}
}

// ============================================================================
// F2: Go CGo & TUI dependencies
// ============================================================================

func TestTier1_F2_GoModDeclaresRequiredCGoAndTUIDeps(t *testing.T) {
	t.Parallel()
	gm := mustReadFile(t, filepath.Join(repoRoot, "go.mod"))
	for _, dep := range []string{
		"go.mitchellh.com/libghostty",
		"github.com/creack/pty",
		"charm.land/bubbletea/v2",
		"charm.land/bubbles/v2",
		"charm.land/lipgloss/v2",
		"github.com/charmbracelet/colorprofile",
		"github.com/lrstanley/bubblezone/v2",
	} {
		if !strings.Contains(gm, dep) {
			t.Errorf("go.mod missing required dependency %q", dep)
		}
	}
}

func TestTier1_F2_BuiltBinaryRunsVersionAndHelp(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)

	stdout, stderr, code := env.runAide(t, env.Root, "--version")
	if code != 0 {
		t.Fatalf("aide --version exited %d: stderr=%q", code, stderr)
	}
	if !strings.HasPrefix(stdout, "aide ") {
		t.Errorf("aide --version = %q, want prefix 'aide '", stdout)
	}

	helpOut, helpErr, helpCode := env.runAide(t, env.Root, "--help")
	if helpCode != 0 {
		t.Fatalf("aide --help exited %d: stderr=%q", helpCode, helpErr)
	}
	if !strings.Contains(helpOut, "Usage:") {
		t.Errorf("aide --help missing Usage:\n%s", helpOut)
	}
}

func TestTier1_F2_BinaryLinksLibghosttyStatically(t *testing.T) {
	t.Parallel()
	verCmd := exec.Command("go", "version", "-m", aideBin)
	verOut, err := verCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go version -m %q failed: %v\n%s", aideBin, err, string(verOut))
	}
	if !strings.Contains(string(verOut), "CGO_ENABLED=1") {
		t.Errorf("binary build info missing CGO_ENABLED=1:\n%s", string(verOut))
	}

	switch runtime.GOOS {
	case "darwin":
		out, oerr := exec.Command("otool", "-L", aideBin).CombinedOutput()
		if oerr != nil {
			t.Fatalf("otool -L failed: %v\n%s", oerr, string(out))
		}
		if strings.Contains(string(out), "libghostty") {
			t.Errorf("darwin binary should statically link libghostty-vt, found dylib:\n%s", string(out))
		}
	case "linux":
		out, lerr := exec.Command("ldd", aideBin).CombinedOutput()
		if lerr == nil && strings.Contains(string(out), "libghostty") {
			t.Errorf("linux binary should statically link libghostty-vt, found shared lib:\n%s", string(out))
		}
	default:
	}
}

func TestTier1_F2_SessionHostSmokeTestsPass(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("go", "test", "./internal/sessionhost", "-run", "TestLibGhosttyVTSmoke|TestPTYOpenSmoke")
	cmd.Dir = repoRoot
	cmd.Env = cgoBuildEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sessionhost smoke tests failed: %v\n%s", err, string(out))
	}
}

func TestTier1_F2_TUISmokeTestsPass(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("go", "test", "./internal/tui", "-run", "TestCharmTUISmoke")
	cmd.Dir = repoRoot
	cmd.Env = cgoBuildEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("tui smoke tests failed: %v\n%s", err, string(out))
	}
}

// ============================================================================
// F3: GoReleaser & release workflow
// ============================================================================

type goreleaserConfigDoc struct {
	Version int `yaml:"version"`
	Builds  []struct {
		ID      string   `yaml:"id"`
		Binary  string   `yaml:"binary"`
		Main    string   `yaml:"main"`
		GOOS    []string `yaml:"goos"`
		GOARCH  []string `yaml:"goarch"`
		Env     []string `yaml:"env"`
		Flags   []string `yaml:"flags"`
		LDFlags []string `yaml:"ldflags"`
	} `yaml:"builds"`
	Archives []struct {
		NameTemplate string   `yaml:"name_template"`
		Files        []string `yaml:"files"`
	} `yaml:"archives"`
	Checksum struct {
		NameTemplate string `yaml:"name_template"`
	} `yaml:"checksum"`
	Snapshot struct {
		VersionTemplate string `yaml:"version_template"`
	} `yaml:"snapshot"`
	Release struct {
		ExtraFiles []struct {
			Glob string `yaml:"glob"`
		} `yaml:"extra_files"`
	} `yaml:"release"`
}

func parseGoReleaserConfig(t *testing.T) goreleaserConfigDoc {
	t.Helper()
	raw := mustReadFile(t, filepath.Join(repoRoot, ".goreleaser.yml"))
	var doc goreleaserConfigDoc
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("unmarshal .goreleaser.yml: %v", err)
	}
	return doc
}

func TestTier1_F3_GoReleaserConfigHasAllFourCGOTargets(t *testing.T) {
	t.Parallel()
	doc := parseGoReleaserConfig(t)
	if doc.Version != 2 {
		t.Errorf(".goreleaser.yml version = %d, want 2", doc.Version)
	}
	wantIDs := map[string]bool{
		"darwin-arm64": false,
		"darwin-amd64": false,
		"linux-amd64":  false,
		"linux-arm64":  false,
	}
	for _, b := range doc.Builds {
		if _, ok := wantIDs[b.ID]; !ok {
			continue
		}
		wantIDs[b.ID] = true
		envStr := strings.Join(b.Env, "\n")
		for _, req := range []string{"CGO_ENABLED=1", "PKG_CONFIG=true", "-DGHOSTTY_STATIC", "libghostty-vt.a"} {
			if !strings.Contains(envStr, req) {
				t.Errorf("build %q env missing %q", b.ID, req)
			}
		}
	}
	for id, seen := range wantIDs {
		if !seen {
			t.Errorf(".goreleaser.yml missing build %q", id)
		}
	}
}

func TestTier1_F3_GoReleaserLinuxUsesZigMuslAndDarwinClang(t *testing.T) {
	t.Parallel()
	doc := parseGoReleaserConfig(t)
	for _, b := range doc.Builds {
		envStr := strings.Join(b.Env, "\n")
		ldStr := strings.Join(b.LDFlags, " ")
		switch b.ID {
		case "darwin-arm64":
			if !strings.Contains(envStr, "/usr/bin/clang -arch arm64") {
				t.Errorf("darwin-arm64 missing clang arm64: %s", envStr)
			}
		case "darwin-amd64":
			if !strings.Contains(envStr, "/usr/bin/clang -arch x86_64") {
				t.Errorf("darwin-amd64 missing clang x86_64: %s", envStr)
			}
		case "linux-amd64":
			if !strings.Contains(envStr, "zig cc -target x86_64-linux-musl") || !strings.Contains(ldStr, "-extldflags=-static") {
				t.Errorf("linux-amd64 missing zig musl/static ldflags: env=%s ld=%s", envStr, ldStr)
			}
		case "linux-arm64":
			if !strings.Contains(envStr, "zig cc -target aarch64-linux-musl") || !strings.Contains(ldStr, "-extldflags=-static") {
				t.Errorf("linux-arm64 missing zig musl/static ldflags: env=%s ld=%s", envStr, ldStr)
			}
		default:
		}
	}
}

func TestTier1_F3_GoReleaserArchivesIncludeSchemasAndDocs(t *testing.T) {
	t.Parallel()
	doc := parseGoReleaserConfig(t)
	if len(doc.Archives) == 0 {
		t.Fatal(".goreleaser.yml has no archives")
	}
	files := strings.Join(doc.Archives[0].Files, ",")
	for _, req := range []string{"LICENSE", "README.md", "schemas/*.schema.json"} {
		if !strings.Contains(files, req) {
			t.Errorf("archive files missing %q: %s", req, files)
		}
	}
	if len(doc.Release.ExtraFiles) == 0 || doc.Release.ExtraFiles[0].Glob != "schemas/*.schema.json" {
		t.Errorf("release.extra_files = %+v, want schemas/*.schema.json", doc.Release.ExtraFiles)
	}
}

func TestTier1_F3_ReleaseWorkflowRunsOnMacOS15WithZig(t *testing.T) {
	t.Parallel()
	raw := mustReadFile(t, filepath.Join(repoRoot, ".github", "workflows", "release.yml"))
	var wf struct {
		Jobs map[string]struct {
			Needs  []string `yaml:"needs"`
			RunsOn string   `yaml:"runs-on"`
			Steps  []struct {
				Uses string            `yaml:"uses"`
				With map[string]string `yaml:"with"`
				Run  string            `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(raw), &wf); err != nil {
		t.Fatalf("unmarshal release.yml: %v", err)
	}
	job, ok := wf.Jobs["goreleaser"]
	if !ok {
		t.Fatal("release.yml missing goreleaser job")
	}
	if job.RunsOn != "macos-15" {
		t.Errorf("goreleaser runs-on = %q, want macos-15", job.RunsOn)
	}
	if !strings.Contains(raw, "./scripts/build-libghostty-vt.sh --all") {
		t.Errorf("release.yml missing ./scripts/build-libghostty-vt.sh --all")
	}
	if !strings.Contains(raw, "0.17.1") {
		t.Errorf("release.yml missing zig 0.17.1")
	}
}

func TestTier1_F3_ReusableCIWorkflowsEnableZigAndCGo(t *testing.T) {
	t.Parallel()
	action := mustReadFile(t, filepath.Join(repoRoot, ".github", "actions", "setup-libghostty", "action.yml"))
	if !strings.Contains(action, "mlugg/setup-zig") {
		t.Errorf("setup-libghostty/action.yml missing mlugg/setup-zig")
	}
	if !strings.Contains(action, "0.17.1") {
		t.Errorf("setup-libghostty/action.yml missing zig version 0.17.1")
	}

	for _, name := range []string{"_test.yml", "checks.yml", "_gosec.yml", "_govulncheck.yml"} {
		raw := mustReadFile(t, filepath.Join(repoRoot, ".github", "workflows", name))
		if strings.Contains(raw, "./.github/actions/setup-libghostty") {
			continue
		}
		if !strings.Contains(raw, "mlugg/setup-zig") {
			t.Errorf("%s missing mlugg/setup-zig or ./.github/actions/setup-libghostty", name)
		}
		if !strings.Contains(raw, "0.17.1") {
			t.Errorf("%s missing zig version 0.17.1", name)
		}
	}
}

func TestTier1_F3_MacOSCIUsesSingleRunnerJob(t *testing.T) {
	t.Parallel()
	checks := mustReadFile(t, filepath.Join(repoRoot, ".github", "workflows", "checks.yml"))
	for _, banned := range []string{"build-macos:", "test-e2e-macos:", "aide-bin-macos"} {
		if strings.Contains(checks, banned) {
			t.Errorf("checks.yml still fans out macOS runner jobs (%q present)", banned)
		}
	}
	if got := strings.Count(checks, "macos-15"); got != 1 {
		t.Errorf("checks.yml macos-15 count = %d, want 1", got)
	}
	reusable := mustReadFile(t, filepath.Join(repoRoot, ".github", "workflows", "_test.yml"))
	if !strings.Contains(reusable, "run: make all") {
		t.Errorf("_test.yml default full-suite step must run 'make all' so single-job macOS CI builds, vets, and reuses bin/aide")
	}
}

// ============================================================================
// F4: Nix flake & devcontainer
// ============================================================================

func TestTier1_F4_FlakeDefinesOfflineLibghosttyDerivation(t *testing.T) {
	t.Parallel()
	flake := mustReadFile(t, filepath.Join(repoRoot, "flake.nix"))
	for _, want := range []string{
		`zig-overlay`,
		`"0.17.1"`,
		`zigDepPackages`,
		`"aro"`,
		`"highway"`,
		`"translate_c"`,
		`"uucode"`,
		`"wuffs"`,
		`--system ${zigDeps}`,
		`-Demit-lib-vt=true`,
	} {
		if !strings.Contains(flake, want) {
			t.Errorf("flake.nix missing %q", want)
		}
	}
}

func TestTier1_F4_FlakeWiresCGoAndLibghosttyIntoDefaultPackage(t *testing.T) {
	t.Parallel()
	flake := mustReadFile(t, filepath.Join(repoRoot, "flake.nix"))
	for _, want := range []string{
		`inherit libghostty-vt;`,
		`buildInputs = [ libghostty-vt ];`,
		`nativeBuildInputs = [ pkgs.pkg-config ];`,
		`env.CGO_ENABLED = "1";`,
		`devShells.default = pkgs.mkShell`,
		`pkgs.golangci-lint`,
		`pkgs.gosec`,
		`pkgs.govulncheck`,
	} {
		if !strings.Contains(flake, want) {
			t.Errorf("flake.nix missing %q", want)
		}
	}
}

func TestTier1_F4_FlakeCommitAndScriptCommitMatch(t *testing.T) {
	t.Parallel()
	flake := mustReadFile(t, filepath.Join(repoRoot, "flake.nix"))
	script := mustReadFile(t, filepath.Join(repoRoot, "scripts", "build-libghostty-vt.sh"))

	reFlake := regexp.MustCompile(`ghosttyCommit\s*=\s*"([0-9a-f]{40})"`)
	reScript := regexp.MustCompile(`GHOSTTY_COMMIT="([0-9a-f]{40})"`)
	m1 := reFlake.FindStringSubmatch(flake)
	m2 := reScript.FindStringSubmatch(script)
	if len(m1) != 2 || len(m2) != 2 {
		t.Fatalf("failed to extract ghostty commit (flake=%v script=%v)", m1, m2)
	}
	if m1[1] != m2[1] {
		t.Errorf("ghostty commit mismatch: flake.nix=%s build-libghostty-vt.sh=%s", m1[1], m2[1])
	}
}

func TestTier1_F4_DevcontainerInstallsZigAndBuildDeps(t *testing.T) {
	t.Parallel()
	df := mustReadFile(t, filepath.Join(repoRoot, ".devcontainer", "Dockerfile"))
	for _, want := range []string{
		"FROM golang:1.26-bookworm",
		"bubblewrap",
		"pkg-config",
		"ZIG_VERSION=0.17.1",
		"zig version",
		"golangci-lint",
	} {
		if !strings.Contains(df, want) {
			t.Errorf(".devcontainer/Dockerfile missing %q", want)
		}
	}
}

func TestTier1_F4_NixFlakeShowEvaluates(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("nix"); err != nil {
		t.Skip("nix not installed on PATH")
	}
	nixArch := runtime.GOARCH
	switch nixArch {
	case "amd64":
		nixArch = "x86_64"
	case "arm64":
		nixArch = "aarch64"
	default:
	}
	sys := nixArch + "-" + runtime.GOOS
	cmd := exec.Command("nix", "--extra-experimental-features", "nix-command flakes",
		"eval", "--raw", fmt.Sprintf(".#packages.%s.default.pname", sys))
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("nix eval failed: %v", err)
	}
	if strings.TrimSpace(string(out)) != "aide" {
		t.Errorf("nix eval pname = %q, want aide", strings.TrimSpace(string(out)))
	}
}

// ============================================================================
// F34: preferences.tui_key config & JSON schemas
// ============================================================================

func TestTier1_F34_ConfigSchemaIncludesTUIKeyPropertyAndPattern(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	stdout, stderr, code := env.runAide(t, env.Root, "config", "schema", "show", "config")
	if code != 0 {
		t.Fatalf("aide config schema show config failed (%d): %s", code, stderr)
	}
	var doc struct {
		Defs struct {
			Preferences struct {
				Properties struct {
					TUIKey struct {
						Type    string `json:"type"`
						Default string `json:"default"`
						Pattern string `json:"pattern"`
					} `json:"tui_key"`
				} `json:"properties"`
			} `json:"Preferences"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("unmarshal config schema JSON: %v", err)
	}
	tk := doc.Defs.Preferences.Properties.TUIKey
	if tk.Type != "string" || tk.Default != "ctrl+]" {
		t.Errorf("config schema tui_key = %+v, want type=string default=ctrl+]", tk)
	}
	wantPat := `^[Cc][Tt][Rr][Ll]\+([A-Za-z\[\\\]\^_])$`
	if tk.Pattern != wantPat {
		t.Errorf("config schema tui_key pattern = %q, want %q", tk.Pattern, wantPat)
	}
}

func TestTier1_F34_ProjectSchemaIncludesTUIKeyPropertyAndPattern(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	stdout, stderr, code := env.runAide(t, env.Root, "config", "schema", "show", "project")
	if code != 0 {
		t.Fatalf("aide config schema show project failed (%d): %s", code, stderr)
	}
	var doc struct {
		Defs struct {
			Preferences struct {
				Properties struct {
					TUIKey struct {
						Type    string `json:"type"`
						Pattern string `json:"pattern"`
					} `json:"tui_key"`
				} `json:"properties"`
			} `json:"Preferences"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("unmarshal project schema JSON: %v", err)
	}
	tk := doc.Defs.Preferences.Properties.TUIKey
	wantPat := `^[Cc][Tt][Rr][Ll]\+([A-Za-z\[\\\]\^_])$`
	if tk.Type != "string" || tk.Pattern != wantPat {
		t.Errorf("project schema tui_key = %+v, want type=string pattern=%q", tk, wantPat)
	}
}

func TestTier1_F34_ValidTUIKeyInGlobalConfigPassesValidate(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\npreferences:\n  tui_key: \"ctrl+k\"\n")
	env.writeProfile(t, "default", "agent: claude\n")

	stdout, stderr, code := env.runAide(t, env.Root, "validate")
	if code != 0 {
		t.Fatalf("aide validate failed (%d): stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "OK") {
		t.Errorf("aide validate output = %q, want OK", stdout)
	}
}

func TestTier1_F34_ValidTUIKeyInTrustedProjectConfigLaunchesCleanly(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\npreferences:\n  tui_key: \"ctrl+k\"\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	repo := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	env.writeProjectConfig(t, repo, "preferences:\n  tui_key: \"ctrl+\\\\\"\n")
	env.trustProject(t, repo)

	_, stderr, code := env.runAide(t, repo, "--agent", "claude")
	if code != 0 {
		t.Fatalf("aide --agent claude failed (%d): stderr=%q", code, stderr)
	}
	if _, err := os.Stat(logFile); err != nil {
		t.Fatalf("expected stub claude log %q: %v", logFile, err)
	}
}

func TestTier1_F34_InvalidTUIKeyRejectedByValidateAndLaunch(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\npreferences:\n  tui_key: \"alt+k\"\n")
	env.writeProfile(t, "default", "agent: claude\n")

	_, stderr, code := env.runAide(t, env.Root, "validate")
	if code == 0 {
		t.Fatal("expected aide validate to fail for invalid tui_key 'alt+k'")
	}
	if !strings.Contains(stderr, "invalid preferences.tui_key") {
		t.Errorf("stderr = %q, want invalid preferences.tui_key", stderr)
	}

	_, launchErr, launchCode := env.runAide(t, env.Root, "--agent", "claude")
	if launchCode == 0 {
		t.Fatal("expected aide launch to fail for invalid tui_key 'alt+k'")
	}
	if !strings.Contains(launchErr, "invalid preferences.tui_key") {
		t.Errorf("launch stderr = %q, want invalid preferences.tui_key", launchErr)
	}
}

// ============================================================================
// F5: Interactive vs direct-exec routing (M3)
// ============================================================================

func TestTier1_F5_InteractivePTYLaunchEntersSessionHost(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "HELLO_FROM_CLAUDE",
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if out, ok := sess.WaitForOutput("HELLO_FROM_CLAUDE", 10*time.Second); !ok {
		t.Fatalf("did not receive child stdout in PTY; got:\n%s", out)
	}
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("PTY session exit = %d (err=%v), output:\n%s", code, err, sess.Snapshot())
	}

	if files := listSessionFiles(t, env); len(files) != 1 {
		t.Fatalf("expected 1 session file from interactive sessionhost, got %d (%v)", len(files), files)
	}
	frames := parseOSCFrames([]byte(sess.Snapshot()))
	if len(frames) == 0 {
		t.Fatalf("expected outer OSC 7577 frames when OSC7577_TOKEN is set; output:\n%s", sess.Snapshot())
	}
}

func TestTier1_F5_PipedNonTTYUsesDirectExec(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "DIRECT_EXEC_OK",
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	stdout, stderr, code := env.runAide(t, env.Root, "--agent", "claude")
	if code != 0 {
		t.Fatalf("non-TTY aide failed (%d): stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "DIRECT_EXEC_OK") {
		t.Errorf("stdout missing DIRECT_EXEC_OK: %q", stdout)
	}
	if files := listSessionFiles(t, env); len(files) != 0 {
		t.Errorf("non-TTY direct exec should not create session files, got %v", files)
	}
	if frames := parseOSCFrames([]byte(stdout)); len(frames) != 0 {
		t.Errorf("non-TTY direct exec should not emit OSC 7577 frames, got %+v", frames)
	}
}

func TestTier1_F5_ManagementArgsBypassSessionHost(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "MCP_LIST_OK",
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude", "--", "mcp", "list")
	if out, ok := sess.WaitForOutput("MCP_LIST_OK", 10*time.Second); !ok {
		t.Fatalf("did not receive MCP_LIST_OK:\n%s", out)
	}
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("management exit = %d (err=%v)", code, err)
	}
	if files := listSessionFiles(t, env); len(files) != 0 {
		t.Errorf("management command should bypass sessionhost (no session files), got %v", files)
	}
	if frames := parseOSCFrames([]byte(sess.Snapshot())); len(frames) != 0 {
		t.Errorf("management command should not emit outer OSC 7577, got %+v", frames)
	}
}

func TestTier1_F5_PrintFlagBypassesSessionHost(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "PRINT_MODE_OK",
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude", "--", "-p", "hello")
	if out, ok := sess.WaitForOutput("PRINT_MODE_OK", 10*time.Second); !ok {
		t.Fatalf("did not receive PRINT_MODE_OK:\n%s", out)
	}
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("-p exit = %d (err=%v)", code, err)
	}
	if files := listSessionFiles(t, env); len(files) != 0 {
		t.Errorf("-p print run should bypass sessionhost, got session files %v", files)
	}
}

func TestTier1_F5_HelpAndVersionFlagsBypassSessionHost(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"--help", "--version"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()
			env := newE2EEnv(t)
			env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
			env.installStub(t, stubSpec{
				Name:       "claude",
				EmitStdout: "FLAG_OK",
			})
			env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
			env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

			sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude", "--", flag)
			if out, ok := sess.WaitForOutput("FLAG_OK", 10*time.Second); !ok {
				t.Fatalf("did not receive FLAG_OK:\n%s", out)
			}
			code, err := sess.WaitExit(10 * time.Second)
			if err != nil || code != 0 {
				t.Fatalf("%s exit = %d (err=%v)", flag, code, err)
			}
			if files := listSessionFiles(t, env); len(files) != 0 {
				t.Errorf("%s should bypass sessionhost, got %v", flag, files)
			}
		})
	}
}

// ============================================================================
// F6: --no-session-host & --diagnose hook
// ============================================================================

func TestTier1_F6_NoSessionHostFlagBypassesSupervisorInPTY(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "NO_HOST_OK",
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--no-session-host", "--agent", "claude")
	if out, ok := sess.WaitForOutput("NO_HOST_OK", 10*time.Second); !ok {
		t.Fatalf("did not receive NO_HOST_OK:\n%s", out)
	}
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("--no-session-host exit = %d (err=%v)", code, err)
	}
	if files := listSessionFiles(t, env); len(files) != 0 {
		t.Errorf("--no-session-host should not create session files, got %v", files)
	}
	if frames := parseOSCFrames([]byte(sess.Snapshot())); len(frames) != 0 {
		t.Errorf("--no-session-host should not emit OSC 7577 frames, got %+v", frames)
	}
}

func TestTier1_F6_NoSessionHostFlagInHelpOutput(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	stdout, stderr, code := env.runAide(t, env.Root, "--help")
	if code != 0 {
		t.Fatalf("aide --help failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "--no-session-host") {
		t.Errorf("aide --help missing --no-session-host flag:\n%s", stdout)
	}
}

func TestTier1_F6_DiagnoseNonTTYWritesRedactedReport(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStderr: "boom-diag-line",
		ExitCode:   7,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	_, stderr, code := env.runAide(t, env.Root, "--diagnose", "--agent", "claude")
	if code != 7 {
		t.Fatalf("--diagnose exit = %d, want 7 (stderr=%q)", code, stderr)
	}
	reports := findDiagnoseReports(t, env)
	if len(reports) != 1 {
		t.Fatalf("expected 1 diagnose report, got %v", reports)
	}
	assertFileMode(t, reports[0], 0o600)
	body := mustReadFile(t, reports[0])
	for _, sec := range []string{"## Environment", "## Sandbox", "## Child output", "boom-diag-line"} {
		if !strings.Contains(body, sec) {
			t.Errorf("diagnose report missing %q:\n%s", sec, body)
		}
	}
}

func TestTier1_F6_DiagnoseWithPTYRecordsGenerationTelemetry(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStderr: "pty-diag-gen1",
		ExitCode:   3,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--diagnose", "--agent", "claude")
	code, err := sess.WaitExit(10 * time.Second)
	if code != 3 {
		t.Fatalf("PTY --diagnose exit = %d (err=%v), want 3", code, err)
	}
	if files := listSessionFiles(t, env); len(files) != 1 {
		t.Fatalf("expected sessionhost session file for PTY --diagnose, got %v", files)
	}
	reports := findDiagnoseReports(t, env)
	if len(reports) != 1 {
		t.Fatalf("expected 1 diagnose report after PTY exit, got %v", reports)
	}
	body := mustReadFile(t, reports[0])
	if !strings.Contains(body, "pty-diag-gen1") {
		t.Errorf("PTY diagnose report missing child output:\n%s", body)
	}
}

func TestTier1_F6_DiagnoseRedactsSecretsFromReport(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	secretVal := syntheticSecret("api-key")
	seedSopsStore(t, env, "diagstore", "anthropic_key", secretVal)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStderr: "diag-redaction-probe-err",
		ExitCode:   1,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", `agent: claude
sandbox: false
credentials:
  diag_token:
    backend: age
    store: diagstore
    key: anthropic_key
    env: [DIAG_API_TOKEN]
    agents: [claude]
default_credentials: [diag_token]
`)

	_, stderr, code := env.runAide(t, env.Root, "--diagnose", "--agent", "claude",
		"--", "--api-key="+secretVal, "--token", secretVal)
	if code != 1 {
		t.Fatalf("--diagnose exit = %d, want 1 (stderr=%q)", code, stderr)
	}
	reports := findDiagnoseReports(t, env)
	if len(reports) != 1 {
		t.Fatalf("expected 1 diagnose report, got %v", reports)
	}
	body := mustReadFile(t, reports[0])
	if strings.Contains(body, secretVal) {
		t.Errorf("diagnose report leaked secret value %q:\n%s", secretVal, body)
	}
	if !strings.Contains(body, "## Secrets wiring") || !strings.Contains(body, "DIAG_API_TOKEN") {
		t.Errorf("diagnose report missing redacted DIAG_API_TOKEN in Secrets wiring:\n%s", body)
	}
	if !strings.Contains(body, "<redacted:") {
		t.Errorf("diagnose report missing <redacted:N> argv redaction:\n%s", body)
	}
}

// ============================================================================
// F7: PassThrough PTY + shadow VT
// ============================================================================

func TestTier1_F7_PassThroughStreamsChildOutputAndEchoesInput(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "READY_PTY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("READY_PTY", 10*time.Second); !ok {
		t.Fatalf("child did not emit READY_PTY:\n%s", sess.Snapshot())
	}
	if err := sess.WriteBytes([]byte("ping-passthrough\n")); err != nil {
		t.Fatalf("WriteBytes: %v", err)
	}
	if _, ok := sess.WaitForOutput("ECHO:ping-passthrough", 5*time.Second); !ok {
		t.Fatalf("expected ECHO:ping-passthrough in PTY:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(5 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("WaitExit = %d (err=%v)", code, err)
	}
}

func TestTier1_F7_SIGWINCHPropagatesNewWinsizeToChildPTY(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:          "claude",
		LogFile:       logFile,
		EmitStdout:    "WAIT_RESIZE",
		KeepAlive:     true,
		EchoStdin:     true,
		ReportWinsize: true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("24 80", 10*time.Second); !ok {
		t.Fatalf("initial winsize 24 80 not observed:\n%s", sess.Snapshot())
	}
	if err := sess.Resize(40, 120); err != nil {
		t.Fatalf("Resize(40,120): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	gotNewSize := false
	for time.Now().Before(deadline) {
		_ = sess.WriteBytes([]byte("WINSIZE\n"))
		if _, ok := sess.WaitForOutput("WINSIZE:40 120", 150*time.Millisecond); ok {
			gotNewSize = true
			break
		}
	}
	if !gotNewSize {
		t.Fatalf("child PTY did not observe new winsize 40 120 after SIGWINCH:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(5 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("WaitExit = %d (err=%v)", code, err)
	}
	if !strings.Contains(mustReadFile(t, logFile), "WINSIZE:40 120") {
		t.Errorf("child log missing WINSIZE:40 120:\n%s", mustReadFile(t, logFile))
	}
}

func TestTier1_F7_DefaultCtrlRightBracketOpensModalNotForwarded(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("READY", 10*time.Second); !ok {
		t.Fatalf("READY missing:\n%s", sess.Snapshot())
	}
	if err := sess.WriteBytes([]byte{0x1D}); err != nil {
		t.Fatalf("send Ctrl+]: %v", err)
	}
	if out, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("Ctrl+] did not enter modal alt-screen:\n%q", out)
	}
	_ = sess.WriteBytes([]byte{0x1B}) // Esc
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier1_F7_CustomTUIKeyOpensModalWhileDefaultPassesThrough(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\npreferences:\n  tui_key: \"ctrl+g\"\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("READY", 10*time.Second); !ok {
		t.Fatalf("READY missing:\n%s", sess.Snapshot())
	}
	// Send default 0x1D followed by newline: should pass straight to child!
	if err := sess.WriteBytes([]byte{0x1D, '\n'}); err != nil {
		t.Fatalf("write 0x1D: %v", err)
	}
	wantEcho := "ECHO:" + string([]byte{0x1D})
	if out, ok := sess.WaitForOutput(wantEcho, 5*time.Second); !ok {
		t.Fatalf("child did not echo passed-through 0x1D:\n%q", out)
	}
	if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
		t.Fatalf("default 0x1D should not open modal when tui_key=ctrl+g")
	}
	// Send custom 0x07 (Ctrl+G): should open modal!
	if err := sess.WriteBytes([]byte{0x07}); err != nil {
		t.Fatalf("write 0x07: %v", err)
	}
	if out, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("custom Ctrl+G did not open modal alt-screen:\n%q", out)
	}
	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(5 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("WaitExit = %d (err=%v)", code, err)
	}
	rawLog := mustReadFile(t, logFile)
	if !strings.Contains(rawLog, "STDIN:"+string([]byte{0x1D})) {
		t.Errorf("child log missing passed-through 0x1D byte; log=%q", rawLog)
	}
}

func TestTier1_F7_BracketedPastePreservesHotkeyByteForChild(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("READY", 10*time.Second); !ok {
		t.Fatalf("READY missing:\n%s", sess.Snapshot())
	}
	payload := []byte{'a', 0x1D, 'b'}
	if err := sess.SendBracketedPaste(payload); err != nil {
		t.Fatalf("SendBracketedPaste: %v", err)
	}
	if err := sess.WriteBytes([]byte{'\n'}); err != nil {
		t.Fatalf("WriteBytes newline: %v", err)
	}
	wantPayload := "a" + string([]byte{0x1D}) + "b"
	if out, ok := sess.WaitForOutput(wantPayload, 5*time.Second); !ok {
		t.Fatalf("child did not receive/echo bracketed paste payload with 0x1D:\n%q", out)
	}
	if strings.Contains(sess.Snapshot(), "\x1b[?1049h") {
		t.Fatalf("0x1D inside bracketed paste opened modal unexpectedly")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(5 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("WaitExit = %d (err=%v)", code, err)
	}
	rawLog := mustReadFile(t, logFile)
	if !strings.Contains(rawLog, wantPayload) {
		t.Errorf("child log missing pasted 0x1D payload; log=%q", rawLog)
	}
}

// ============================================================================
// F8: ModalOpen + FormatterFormatVT restore
// ============================================================================

func TestTier1_F8_ModalOpenEntersAltScreenAndEscRestoresVT(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "VT_SENTINEL_LINE_123",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("VT_SENTINEL_LINE_123", 10*time.Second); !ok {
		t.Fatalf("sentinel missing:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte{0x1D})
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal alt-screen not entered")
	}
	_ = sess.WriteBytes([]byte{0x1B})
	out, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	if !ok {
		t.Fatalf("Esc did not exit alt-screen:\n%q", out)
	}
	idx := strings.LastIndex(out, "\x1b[?1049l")
	after := out[idx:]
	if !strings.Contains(after, "VT_SENTINEL_LINE_123") {
		t.Errorf("FormatterFormatVT restore after Esc missing VT_SENTINEL_LINE_123:\n%q", after)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier1_F8_ChildOutputDrainedDuringModalOpenWithoutDeadlock(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	triggerFile := filepath.Join(env.Root, "drain.trigger")
	doneFile := filepath.Join(env.Root, "drain.done")
	// Script prints READY_DRAIN, waits for triggerFile (created while ModalOpen is active),
	// blasts >128KB to stdout, then writes doneFile before waiting for stdin exit.
	script := fmt.Sprintf(`#!/bin/sh
TRIGGER=%s
DONE=%s
printf 'READY_DRAIN\n'
while [ ! -f "$TRIGGER" ]; do
  sleep 0.05
done
i=0
while [ "$i" -lt 2000 ]; do
  printf 'DRAIN_CHUNK_%%04d_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ\n' "$i"
  i=$((i + 1))
done
printf 'DRAIN_END_SENTINEL\n'
printf 'DONE\n' > "$DONE.tmp" && mv "$DONE.tmp" "$DONE"
while IFS= read -r line; do
  [ "$line" = "QUIT" ] && break
done
exit 0
`, shellQuote(triggerFile), shellQuote(doneFile))
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("READY_DRAIN", 10*time.Second); !ok {
		t.Fatalf("READY_DRAIN missing:\n%s", sess.Snapshot())
	}
	// Enter ModalOpen first.
	if err := sess.WriteBytes([]byte{0x1D}); err != nil {
		t.Fatalf("write 0x1D: %v", err)
	}
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal alt-screen not entered")
	}
	// Trigger >128KB child write WHILE ModalOpen is active.
	if err := os.WriteFile(triggerFile, []byte("go\n"), 0o600); err != nil {
		t.Fatalf("write triggerFile: %v", err)
	}
	// Confirm child completed the >128KB write without blocking BEFORE sending Esc.
	deadline := time.Now().Add(10 * time.Second)
	drainedDuringModal := false
	for time.Now().Before(deadline) {
		if _, err := os.Stat(doneFile); err == nil {
			drainedDuringModal = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !drainedDuringModal {
		t.Fatalf("child blocked on >128KB PTY write during ModalOpen (doneFile %q not created before Esc)", doneFile)
	}
	// Now close modal with Esc and verify FormatterFormatVT restores DRAIN_END_SENTINEL.
	if err := sess.WriteBytes([]byte{0x1B}); err != nil {
		t.Fatalf("write Esc: %v", err)
	}
	out, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	if !ok {
		t.Fatalf("Esc did not close modal")
	}
	idx := strings.LastIndex(out, "\x1b[?1049l")
	after := out[idx:]
	if !strings.Contains(after, "DRAIN_END_SENTINEL") {
		if _, ok := sess.WaitForOutput("DRAIN_END_SENTINEL", 5*time.Second); !ok {
			t.Fatalf("DRAIN_END_SENTINEL missing after Esc restore:\n%s", sess.Snapshot())
		}
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	code, err := sess.WaitExit(5 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("WaitExit = %d (err=%v)", code, err)
	}
}

func TestTier1_F8_HotkeyPressedInsideModalForwardsLiteralToChildAndCloses(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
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
	// Second Ctrl+] inside modal forwards literal 0x1D and exits modal.
	_ = sess.WriteBytes([]byte{0x1D, '\n'})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("second Ctrl+] did not exit modal")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
	rawLog := mustReadFile(t, logFile)
	if !strings.Contains(rawLog, string([]byte{0x1D})) {
		t.Errorf("child did not receive forwarded 0x1D byte; log=%q", rawLog)
	}
}

func TestTier1_F8_ModalBackdropShowsDimmedVTAndModalTabs(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "BACKDROP_CONTENT_XYZ",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("BACKDROP_CONTENT_XYZ", 10*time.Second); !ok {
		t.Fatalf("backdrop content missing")
	}
	_ = sess.WriteBytes([]byte{0x1D})
	out, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second)
	if !ok {
		t.Fatalf("modal did not open:\n%s", out)
	}
	if _, ok := sess.WaitForOutput("Tools & Folders", 5*time.Second); !ok {
		t.Errorf("modal output missing Tools & Folders tab:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte{0x1B})
	_, _ = sess.WaitForOutput("\x1b[?1049l", 5*time.Second)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier1_F8_EscReturnsToPassThroughAndForwardsSubsequentInput(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{
		Name:       "claude",
		EmitStdout: "READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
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
	_ = sess.WriteBytes([]byte{0x1B})
	if _, ok := sess.WaitForOutput("\x1b[?1049l", 5*time.Second); !ok {
		t.Fatalf("Esc did not close modal")
	}
	_ = sess.WriteBytes([]byte("AFTER_ESC_MSG\n"))
	if _, ok := sess.WaitForOutput("ECHO:AFTER_ESC_MSG", 5*time.Second); !ok {
		t.Fatalf("input after Esc not forwarded to child:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

// ============================================================================
// F9: Restarting + Linux memfd lifecycle
// ============================================================================

func argValueAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
		if val, ok := strings.CutPrefix(a, flag+"="); ok {
			return val
		}
	}
	return ""
}

func maxIntSlice(vals []int) int {
	m := 0
	for _, v := range vals {
		if v > m {
			m = v
		}
	}
	return m
}

func TestTier1_F9_ApplyRestartSpawnsNewChildWithUpdatedCapability(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "GEN_START",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("GEN_START", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	// Stage and apply via ui-bridge-stdin (external unsandboxed caller).
	keyPath := filepath.Join(env.stateDir(), "ui-bridge.key")
	keyBytes, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("expected ui-bridge.key at %q: %v", keyPath, err)
	}
	_, stderr, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--with", "k8s", "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("session apply failed (%d): %s", code, stderr)
	}
	if _, ok := sess.WaitForOutput("Restarting", 5*time.Second); !ok {
		t.Errorf("expected Restarting banner:\n%s", sess.Snapshot())
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(sess.Snapshot(), "GEN_START") >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 {
		t.Fatalf("expected at least 2 child generations in log, got %d:\n%s", len(gens), mustReadFile(t, logFile))
	}
	if strings.Contains(gens[0].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("gen1 AIDE_CAPS unexpectedly contained k8s: %q", gens[0].Env["AIDE_CAPS"])
	}
	if !strings.Contains(gens[1].Env["AIDE_CAPS"], "k8s") {
		t.Errorf("gen2 AIDE_CAPS = %q, want k8s after apply restart", gens[1].Env["AIDE_CAPS"])
	}
}

func TestTier1_F9_RestartResumesSameHarnessConversation(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "GEN_READY",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("GEN_READY", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, stderr, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--with", "k8s", "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("session apply failed (%d): %s", code, stderr)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(sess.Snapshot(), "GEN_READY") >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)

	gens := parseStubLogGenerations(t, logFile)
	if len(gens) < 2 {
		t.Fatalf("expected >= 2 generations in log, got %d:\n%s", len(gens), mustReadFile(t, logFile))
	}
	gen1SID := argValueAfter(gens[0].Args, "--session-id")
	gen2Resume := argValueAfter(gens[1].Args, "--resume")
	if gen1SID == "" {
		t.Fatalf("gen1 args missing --session-id <uuid>: %v", gens[0].Args)
	}
	if gen2Resume == "" || gen2Resume != gen1SID {
		t.Errorf("gen2 --resume = %q, want matching gen1 --session-id %q (gen2 args=%v)", gen2Resume, gen1SID, gens[1].Args)
	}
}

func TestTier1_F9_InvalidConfigAbortsRestartBeforeSignalingChild(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "LIVE_GEN1",
		KeepAlive:  true,
		EchoStdin:  true,
	})
	cfgPath := env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("LIVE_GEN1", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	// Corrupt global config.yaml before restart validation.
	if werr := os.WriteFile(cfgPath, []byte("preferences:\n  tui_key: \"invalid-key\"\n"), 0o600); werr != nil {
		t.Fatalf("corrupt config: %v", werr)
	}
	_, _, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code == 0 {
		t.Fatal("expected restart to fail when config.yaml is invalid")
	}
	// Live child must still be running and respond to stdin!
	_ = sess.WriteBytes([]byte("STILL_ALIVE\n"))
	if _, ok := sess.WaitForOutput("ECHO:STILL_ALIVE", 5*time.Second); !ok {
		t.Fatalf("child was killed despite pre-restart validation failure")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier1_F9_RestartEscalatesSIGTERMToSIGKILLAfter5s(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:          "claude",
		LogFile:       logFile,
		EmitStdout:    "STUBBORN_CHILD",
		IgnoreSIGTERM: true,
		KeepAlive:     true,
		EchoStdin:     true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("STUBBORN_CHILD", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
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
	if elapsed < 4*time.Second {
		t.Errorf("restart completed too fast (%v), expected ~5s SIGTERM grace before SIGKILL", elapsed)
	}
	if _, ok := sess.WaitForOutputCount("STUBBORN_CHILD", 2, 5*time.Second); !ok {
		t.Fatalf("gen2 did not emit STUBBORN_CHILD after SIGKILL escalation:\n%s", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
	rawLog := mustReadFile(t, logFile)
	if strings.Count(rawLog, "PID=") < 2 {
		t.Errorf("expected gen2 spawned after SIGKILL escalation; log:\n%s", rawLog)
	}
}

func TestTier1_F9_RepeatedHotRestartsDoNotLeakFileDescriptors(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{
		Name:       "claude",
		LogFile:    logFile,
		EmitStdout: "FD_CHECK",
		CheckFD3:   true,
		KeepAlive:  true,
		EchoStdin:  true,
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("FD_CHECK", 10*time.Second); !ok {
		t.Fatalf("gen1 did not start")
	}
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	for i := range 3 {
		_, stderr, code := env.runAideStdin(t, env.Root, string(keyBytes),
			"session", "apply", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid),
			"--with", "k8s", "--ui-bridge-stdin")
		if code != 0 {
			t.Fatalf("restart #%d failed (%d): %s", i+1, code, stderr)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(sess.Snapshot(), "FD_CHECK") >= i+2 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
	gens := parseStubLogGenerations(t, logFile)
	if len(gens) != 4 {
		t.Fatalf("expected 4 generations, got %d:\n%s", len(gens), mustReadFile(t, logFile))
	}
	baseCount := len(gens[0].OpenFDs)
	baseMax := maxIntSlice(gens[0].OpenFDs)
	for i := 1; i < len(gens); i++ {
		if len(gens[i].OpenFDs) > baseCount || maxIntSlice(gens[i].OpenFDs) > baseMax {
			t.Errorf("generation %d leaked FDs: open=%v (gen1=%v)", i+1, gens[i].OpenFDs, gens[0].OpenFDs)
		}
	}
}

// ============================================================================
// F10: Session state files (sessions/<uuid>.json)
// ============================================================================

func TestTier1_F10_SessionFileCreatedWith0600PermsIn0700Dir(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("PTY exit = %d (err=%v)", code, err)
	}
	assertFileMode(t, filepath.Join(env.stateDir(), "sessions"), 0o700)
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	assertFileMode(t, files[0], 0o600)
}

func TestTier1_F10_SessionJSONSchemaFieldsPopulated(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", "agent: claude\nsandbox: false\n")
	repo := env.initGitRepo(t, filepath.Join(env.Root, "proj"))

	sess := startPTY(t, aideBin, env.envSlice(), repo, 24, 80,
		"--profile", "work", "--with", "k8s", "--", "--model", "opus")
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("PTY exit = %d (err=%v)", code, err)
	}
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	var st struct {
		Version       int      `json:"version"`
		AideSessionID string   `json:"aide_session_id"`
		CreatedAt     string   `json:"created_at"`
		UpdatedAt     string   `json:"updated_at"`
		CWD           string   `json:"cwd"`
		ProjectRoot   string   `json:"project_root"`
		Profile       string   `json:"profile"`
		Harness       string   `json:"harness"`
		WithCaps      []string `json:"with_caps"`
		UserArgs      []string `json:"user_args"`
	}
	if uerr := json.Unmarshal([]byte(mustReadFile(t, files[0])), &st); uerr != nil {
		t.Fatalf("unmarshal session json: %v", uerr)
	}
	if st.Version != 1 || st.AideSessionID == "" || st.Profile != "work" || st.Harness != "claude" {
		t.Errorf("unexpected session fields: %+v", st)
	}
	if st.ProjectRoot != repo || st.CWD != repo {
		t.Errorf("paths mismatch: cwd=%q root=%q want %q", st.CWD, st.ProjectRoot, repo)
	}
}

func TestTier1_F10_SessionFileContainsZeroPlaintextSecrets(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	secretVal := syntheticSecret("gw-tok")
	env.ExtraEnv["ANTHROPIC_API_KEY"] = secretVal
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	for _, f := range listSessionFiles(t, env) {
		raw := mustReadFile(t, f)
		if strings.Contains(raw, secretVal) {
			t.Fatalf("session file %q leaked plaintext secret", f)
		}
	}
}

func TestTier1_F10_SessionFileRetainedAfterNormalExit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("PTY exit = %d (err=%v)", code, err)
	}
	if files := listSessionFiles(t, env); len(files) != 1 {
		t.Fatalf("session file must remain on disk after normal exit, got %v", files)
	}
}

func TestTier1_F10_SessionGCBounds20PerProjectAnd30DayTTL(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	repo := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	sDir := filepath.Join(env.stateDir(), "sessions")
	if err := os.MkdirAll(sDir, 0o700); err != nil {
		t.Fatalf("mkdir sessions: %v", err)
	}
	// Seed 24 recent sessions + 1 expired 35-day-old session for same project_root.
	now := time.Now().UTC()
	for i := range 25 {
		ts := now.Add(-time.Duration(i+1) * time.Minute)
		if i == 24 {
			ts = now.Add(-35 * 24 * time.Hour)
		}
		id := fmt.Sprintf("550e8400-e29b-41d4-a716-44665544%04d", i)
		payload := fmt.Sprintf(`{"version":1,"aide_session_id":%q,"created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude"}`,
			id, ts.Format(time.RFC3339), ts.Format(time.RFC3339), repo, repo)
		if err := os.WriteFile(filepath.Join(sDir, id+".json"), []byte(payload), 0o600); err != nil {
			t.Fatalf("seed session: %v", err)
		}
	}

	sess := startPTY(t, aideBin, env.envSlice(), repo, 24, 80, "--agent", "claude")
	code, err := sess.WaitExit(10 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("PTY exit = %d (err=%v)", code, err)
	}
	files := listSessionFiles(t, env)
	if len(files) > 20 {
		t.Errorf("expected GC to bound sessions to <=20 per project, got %d", len(files))
	}
	if _, err := os.Stat(filepath.Join(sDir, "550e8400-e29b-41d4-a716-446655440024.json")); !os.IsNotExist(err) {
		t.Errorf("expected 35-day-old session file to be pruned")
	}
}

// ============================================================================
// F11: aide --resume [<id>]
// ============================================================================

func TestTier1_F11_ResumeByAideUUIDRestoresOverridesAndHarness(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	env.writeProfile(t, "work", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80,
		"--profile", "work", "--with", "k8s", "--", "--model", "opus")
	_, _ = sess.WaitExit(10 * time.Second)
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	uuid := strings.TrimSuffix(filepath.Base(files[0]), ".json")
	_ = os.Remove(logFile)

	_, stderr, code := env.runAide(t, env.Root, "--resume", uuid)
	if code != 0 {
		t.Fatalf("aide --resume %s failed (%d): %s", uuid, code, stderr)
	}
	log := parseStubLog(t, logFile)
	joined := strings.Join(log.Args, " ")
	if !strings.Contains(joined, "--resume") || !strings.Contains(joined, "--model opus") {
		t.Errorf("resumed args missing --resume / --model opus: %v", log.Args)
	}
	if log.Env["AIDE_PROFILE"] != "work" {
		t.Errorf("resumed AIDE_PROFILE = %q, want work", log.Env["AIDE_PROFILE"])
	}
	if !strings.Contains(log.Env["AIDE_CAPS"], "k8s") {
		t.Errorf("resumed AIDE_CAPS = %q, want k8s", log.Env["AIDE_CAPS"])
	}
	if log.Env["AIDE_AGENT"] != "claude" {
		t.Errorf("resumed AIDE_AGENT = %q, want claude", log.Env["AIDE_AGENT"])
	}
}

func TestTier1_F11_BareResumePicksLatestMatchingCWDSession(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	sDir := filepath.Join(env.stateDir(), "sessions")
	_ = os.MkdirAll(sDir, 0o700)

	t1 := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	t2 := time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339)
	_ = os.WriteFile(filepath.Join(sDir, "11111111-1111-4111-8111-111111111111.json"),
		[]byte(fmt.Sprintf(`{"version":1,"aide_session_id":"11111111-1111-4111-8111-111111111111","created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude","harness_session_id":"h-old","user_args":["--model","haiku"]}`, t1, t1, env.Root, env.Root)), 0o600)
	_ = os.WriteFile(filepath.Join(sDir, "22222222-2222-4222-8222-222222222222.json"),
		[]byte(fmt.Sprintf(`{"version":1,"aide_session_id":"22222222-2222-4222-8222-222222222222","created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude","harness_session_id":"h-new","user_args":["--model","sonnet"]}`, t2, t2, env.Root, env.Root)), 0o600)

	_, stderr, code := env.runAide(t, env.Root, "--resume")
	if code != 0 {
		t.Fatalf("bare --resume failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	joined := strings.Join(log.Args, " ")
	if !strings.Contains(joined, "h-new") || !strings.Contains(joined, "sonnet") {
		t.Errorf("bare --resume did not pick latest session h-new: %v", log.Args)
	}
}

func TestTier1_F11_ResumeLatestKeywordMatchesLatestCWD(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")
	sDir := filepath.Join(env.stateDir(), "sessions")
	_ = os.MkdirAll(sDir, 0o700)
	ts := time.Now().UTC().Format(time.RFC3339)
	_ = os.WriteFile(filepath.Join(sDir, "33333333-3333-4333-8333-333333333333.json"),
		[]byte(fmt.Sprintf(`{"version":1,"aide_session_id":"33333333-3333-4333-8333-333333333333","created_at":%q,"updated_at":%q,"cwd":%q,"project_root":%q,"profile":"default","harness":"claude","harness_session_id":"h-latest"}`, ts, ts, env.Root, env.Root)), 0o600)

	_, stderr, code := env.runAide(t, env.Root, "--resume=latest")
	if code != 0 {
		t.Fatalf("--resume=latest failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	if !strings.Contains(strings.Join(log.Args, " "), "--resume h-latest") {
		t.Errorf("expected --resume h-latest, got %v", log.Args)
	}
}

func TestTier1_F11_ResumeUnknownIDFallsBackToRawHarnessResumeID(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	_, stderr, code := env.runAide(t, env.Root, "--agent", "claude", "--resume", "raw-harness-id-999")
	if code != 0 {
		t.Fatalf("--resume raw id failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	if !strings.Contains(strings.Join(log.Args, " "), "--resume raw-harness-id-999") {
		t.Errorf("expected --resume raw-harness-id-999, got %v", log.Args)
	}
}

func TestTier1_F11_BareResumeWithNoPriorSessionUsesContinueArgs(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	_, stderr, code := env.runAide(t, env.Root, "--agent", "claude", "--resume")
	if code != 0 {
		t.Fatalf("bare --resume without session failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	if !strings.Contains(strings.Join(log.Args, " "), "--continue") {
		t.Errorf("expected --continue fallback, got %v", log.Args)
	}
}

// ============================================================================
// F12: Universal 12-harness ResumeSpec (12 Tier 1 cases)
// ============================================================================

func assertHarnessResumeArgs(t *testing.T, harnessName, wantExactArgs, wantContinueArgs string) {
	t.Helper()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, harnessName+".log")
	env.installStub(t, stubSpec{Name: harnessName, LogFile: logFile})
	env.writeGlobalConfig(t, fmt.Sprintf("default_profile: default\nagents:\n  %s:\n    binary: %s\n", harnessName, harnessName))
	env.writeProfile(t, "default", fmt.Sprintf("agent: %s\nsandbox: false\n", harnessName))

	// Exact ID resume
	_, stderr, code := env.runAide(t, env.Root, "--agent", harnessName, "--resume", "conv-abc-123")
	if code != 0 {
		t.Fatalf("%s --resume conv-abc-123 failed (%d): %s", harnessName, code, stderr)
	}
	exactLog := parseStubLog(t, logFile)
	exactJoined := strings.Join(exactLog.Args, " ")
	if !strings.Contains(exactJoined, wantExactArgs) {
		t.Errorf("%s exact resume args = %q, want substring %q", harnessName, exactJoined, wantExactArgs)
	}

	// Continue fallback (bare --resume with no prior session in a fresh env)
	env2 := newE2EEnv(t)
	logFile2 := filepath.Join(env2.Root, harnessName+".log")
	env2.installStub(t, stubSpec{Name: harnessName, LogFile: logFile2})
	env2.writeGlobalConfig(t, fmt.Sprintf("default_profile: default\nagents:\n  %s:\n    binary: %s\n", harnessName, harnessName))
	env2.writeProfile(t, "default", fmt.Sprintf("agent: %s\nsandbox: false\n", harnessName))
	_, stderr2, code2 := env2.runAide(t, env2.Root, "--agent", harnessName, "--resume")
	if code2 != 0 {
		t.Fatalf("%s bare --resume failed (%d): %s", harnessName, code2, stderr2)
	}
	contLog := parseStubLog(t, logFile2)
	contJoined := strings.Join(contLog.Args, " ")
	if !strings.Contains(contJoined, wantContinueArgs) {
		t.Errorf("%s continue resume args = %q, want substring %q", harnessName, contJoined, wantContinueArgs)
	}
}

func TestTier1_F12_ClaudeResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "claude", "--resume conv-abc-123", "--continue")
}

func TestTier1_F12_PiResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "pi", "--session conv-abc-123", "--continue")
}

func TestTier1_F12_OmpResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "omp", "--resume=conv-abc-123", "--continue")
}

func TestTier1_F12_OpencodeResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "opencode", "--session conv-abc-123", "--continue")
}

func TestTier1_F12_CodexResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "codex", "resume conv-abc-123", "resume --last")
}

func TestTier1_F12_GeminiResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "gemini", "--resume conv-abc-123", "--resume latest")
}

func TestTier1_F12_CopilotResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "copilot", "--resume conv-abc-123", "--continue")
}

func TestTier1_F12_AgyResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "agy", "--conversation conv-abc-123", "--continue")
}

func TestTier1_F12_CursorAgentResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "cursor-agent", "--resume conv-abc-123", "--continue")
}

func TestTier1_F12_AmpResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "amp", "threads continue conv-abc-123", "threads continue --last")
}

func TestTier1_F12_GooseResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "goose", "session --resume --name conv-abc-123", "session --resume")
}

func TestTier1_F12_AiderResumeSpec(t *testing.T) {
	t.Parallel()
	assertHarnessResumeArgs(t, "aider", "--restore-chat-history", "--restore-chat-history")
}

// ============================================================================
// F13: aide hook session-track
// ============================================================================

func TestTier1_F13_HookSessionTrackWritesRuntimeSessionID(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	rtDir := filepath.Join(env.RuntimeDir, "aide-rt-1")
	if err := os.MkdirAll(rtDir, 0o700); err != nil {
		t.Fatalf("mkdir rtDir: %v", err)
	}
	env.ExtraEnv["AIDE_RUNTIME_DIR"] = rtDir

	_, stderr, code := env.runAideStdin(t, env.Root, `{"session_id":"sid-tracked-001"}`, "hook", "session-track")
	if code != 0 {
		t.Fatalf("hook session-track failed (%d): %s", code, stderr)
	}
	got := strings.TrimSpace(mustReadFile(t, filepath.Join(rtDir, "session_id")))
	if got != "sid-tracked-001" {
		t.Errorf("session_id file = %q, want sid-tracked-001", got)
	}
}

func TestTier1_F13_HookSessionTrackUpdatesActiveSessionOnRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	logFile := filepath.Join(env.Root, "claude.log")
	script := fmt.Sprintf(`#!/bin/sh
echo "PID=$$" >> %s
for a in "$@"; do echo "ARG=$a" >> %s; done
printf 'READY_HOOK\n'
printf '{"session_id":"sid-after-clear"}' | %s hook session-track
while IFS= read -r line; do
  [ "$line" = "QUIT" ] && break
done
exit 0
`, shellQuote(logFile), shellQuote(logFile), shellQuote(aideBin))
	if err := os.WriteFile(filepath.Join(env.BinDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("READY_HOOK", 10*time.Second); !ok {
		t.Fatalf("stub did not start")
	}
	time.Sleep(250 * time.Millisecond)
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, stderr, code := env.runAideStdin(t, env.Root, string(keyBytes),
		"restart", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--ui-bridge-stdin")
	if code != 0 {
		t.Fatalf("restart failed (%d): %s", code, stderr)
	}
	time.Sleep(250 * time.Millisecond)
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(10 * time.Second)
	rawLog := mustReadFile(t, logFile)
	if !strings.Contains(rawLog, "sid-after-clear") {
		t.Errorf("restarted child did not resume sid-after-clear; log:\n%s", rawLog)
	}
}

func TestTier1_F13_HookSessionTrackHandlesForkEvent(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	rtDir := filepath.Join(env.RuntimeDir, "aide-rt-fork")
	_ = os.MkdirAll(rtDir, 0o700)
	env.ExtraEnv["AIDE_RUNTIME_DIR"] = rtDir

	_, _, code1 := env.runAideStdin(t, env.Root, `{"session_id":"sid-initial"}`, "hook", "session-track")
	_, _, code2 := env.runAideStdin(t, env.Root, `{"session_id":"sid-forked-2"}`, "hook", "session-track")
	if code1 != 0 || code2 != 0 {
		t.Fatalf("hook session-track codes = (%d, %d), want (0, 0)", code1, code2)
	}
	got := strings.TrimSpace(mustReadFile(t, filepath.Join(rtDir, "session_id")))
	if got != "sid-forked-2" {
		t.Errorf("session_id after fork = %q, want sid-forked-2", got)
	}
}

func TestTier1_F13_HookSessionTrackNoOpOutsideAideRuntimeDir(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	_, stderr, code := env.runAideStdin(t, env.Root, `{"session_id":"sid-noop"}`, "hook", "session-track")
	if code != 0 {
		t.Fatalf("hook session-track without AIDE_RUNTIME_DIR exited %d: %s", code, stderr)
	}
}

func TestTier1_F13_HookSessionTrackRegisteredInHelp(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	stdout, stderr, code := env.runAide(t, env.Root, "hook", "--help")
	if code != 0 {
		t.Fatalf("aide hook --help failed (%d): %s", code, stderr)
	}
	if !strings.Contains(stdout, "session-track") {
		t.Errorf("aide hook --help missing session-track:\n%s", stdout)
	}
}

// ============================================================================
// F14: OSC 7577 capture, scrub & innerToken tap
// ============================================================================

func TestTier1_F14_OuterOSC7577TokenScrubbedFromChildEnv(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	log := parseStubLog(t, logFile)
	if log.Env["OSC7577_TOKEN"] == outerTok {
		t.Fatalf("outer OSC7577_TOKEN leaked into child environment")
	}
}

func TestTier1_F14_SessionHostInjectsFreshInnerTokenToChild(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	log := parseStubLog(t, logFile)
	inner := log.Env["OSC7577_TOKEN"]
	if inner == "" || inner == outerTok {
		t.Errorf("expected fresh inner OSC7577_TOKEN != outerTok; got %q", inner)
	}
}

func TestTier1_F14_ValidChildOSC7577UpdatesHarnessSessionIDAndIsStripped(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{
		Name:            "pi",
		UseEnvToken7577: "child-sid-valid-42",
		EmitStdout:      "AFTER_OSC",
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  pi:\n    binary: pi\n")
	env.writeProfile(t, "default", "agent: pi\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "pi")
	_, _ = sess.WaitExit(10 * time.Second)
	out := sess.Snapshot()
	if strings.Contains(out, "child-sid-valid-42") {
		t.Errorf("child OSC 7577 frame was not stripped from stdout:\n%q", out)
	}
	files := listSessionFiles(t, env)
	if len(files) != 1 {
		t.Fatalf("expected 1 session file, got %v", files)
	}
	if !strings.Contains(mustReadFile(t, files[0]), "child-sid-valid-42") {
		t.Errorf("session file missing updated harness_session_id from valid child OSC 7577")
	}
}

func TestTier1_F14_ForgedChildOSC7577IsStrippedAndIgnored(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{
		Name:            "pi",
		EmitOSC7577Body: "pid=999:time=1700000000:session=forged-sid-666:mac=deadbeef",
		EmitStdout:      "AFTER_FORGED",
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  pi:\n    binary: pi\n")
	env.writeProfile(t, "default", "agent: pi\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "pi")
	_, _ = sess.WaitExit(10 * time.Second)
	out := sess.Snapshot()
	if strings.Contains(out, "forged-sid-666") {
		t.Errorf("forged child OSC 7577 leaked to outer stdout:\n%q", out)
	}
	for _, f := range listSessionFiles(t, env) {
		if strings.Contains(mustReadFile(t, f), "forged-sid-666") {
			t.Errorf("forged child OSC 7577 updated session file %q", f)
		}
	}
}

func TestTier1_F14_NoSessionHostStillScrubsOSC7577Token(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	outerTok := syntheticToken(32)
	env.ExtraEnv["OSC7577_TOKEN"] = outerTok
	logFile := filepath.Join(env.Root, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	_, stderr, code := env.runAide(t, env.Root, "--no-session-host", "--agent", "claude")
	if code != 0 {
		t.Fatalf("launch failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	if _, exists := log.Env["OSC7577_TOKEN"]; exists {
		t.Errorf("OSC7577_TOKEN must be scrubbed under --no-session-host, got %q", log.Env["OSC7577_TOKEN"])
	}
}

// ============================================================================
// F15: Outer OSC 7577 emission & clear=1 gating
// ============================================================================

func TestTier1_F15_OuterOSC7577EmittedOnStartWithSignedFields(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	frames := parseOSCFrames([]byte(sess.Snapshot()))
	var startFrame *oscFrame
	for i := range frames {
		if frames[i].Code == "7577" && frames[i].Fields["clear"] != "1" {
			startFrame = &frames[i]
			break
		}
	}
	if startFrame == nil {
		t.Fatalf("missing outer OSC 7577 start frame; frames=%+v", frames)
	}
	for _, k := range []string{"pid", "time", "argv", "cwd", "mac"} {
		if startFrame.Fields[k] == "" {
			t.Errorf("outer OSC 7577 frame missing field %q: %+v", k, startFrame.Fields)
		}
	}
	var argvParts []string
	for _, enc := range strings.Split(startFrame.Fields["argv"], ",") {
		part, err := decodeBase64Field(enc)
		if err != nil {
			t.Fatalf("decode argv element %q: %v (raw=%q)", enc, err, startFrame.Fields["argv"])
		}
		argvParts = append(argvParts, part)
	}
	if !slices.Contains(argvParts, "--resume") {
		t.Errorf("decoded argv = %v, want --resume", argvParts)
	}
	cwdDecoded, err := decodeBase64Field(startFrame.Fields["cwd"])
	if err != nil || cwdDecoded != env.Root {
		t.Errorf("decoded cwd = %q (err=%v), want %q", cwdDecoded, err, env.Root)
	}
}

func TestTier1_F15_OuterOSC7577EmittedWithClear1OnNormalExit(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	_, _ = sess.WaitExit(10 * time.Second)
	hasClear := false
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["clear"] == "1" {
			hasClear = true
		}
	}
	if !hasClear {
		t.Errorf("expected clear=1 OSC 7577 on normal exit; output=%q", sess.Snapshot())
	}
}

func TestTier1_F15_OuterOSC7577OmitsClear1OnSIGTERM(t *testing.T) {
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
	_ = sess.cmd.Process.Signal(syscall.SIGTERM)
	_, _ = sess.WaitExit(10 * time.Second)
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["clear"] == "1" {
			t.Fatalf("SIGTERM must NEVER emit clear=1")
		}
	}
}

func TestTier1_F15_OuterOSC7577OmitsClear1OnSIGHUP(t *testing.T) {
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
	_ = sess.cmd.Process.Signal(syscall.SIGHUP)
	_, _ = sess.WaitExit(10 * time.Second)
	for _, f := range parseOSCFrames([]byte(sess.Snapshot())) {
		if f.Code == "7577" && f.Fields["clear"] == "1" {
			t.Fatalf("SIGHUP must NEVER emit clear=1")
		}
	}
}

func TestTier1_F15_OuterOSC7577ReemittedOnSIGCONTAndStateChange(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.ExtraEnv["OSC7577_TOKEN"] = syntheticToken(32)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	initialCount := len(parseOSCFrames([]byte(sess.Snapshot())))
	_ = sess.cmd.Process.Signal(syscall.SIGCONT)
	time.Sleep(200 * time.Millisecond)
	afterCount := len(parseOSCFrames([]byte(sess.Snapshot())))
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
	if afterCount <= initialCount {
		t.Errorf("expected additional OSC 7577 frame on SIGCONT (before=%d after=%d)", initialCount, afterCount)
	}
}

// ============================================================================
// F16: OSC 7501 status emission
// ============================================================================

func TestTier1_F16_EmitsBlockedOnExternalSessionStage(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	_, stderr, code := env.runAide(t, env.Root,
		"session", "stage", "--pid", fmt.Sprintf("%d", sess.cmd.Process.Pid), "--with", "k8s")
	if code != 0 {
		t.Fatalf("session stage failed (%d): %s", code, stderr)
	}
	if _, ok := sess.WaitForOutput("state=blocked", 5*time.Second); !ok {
		t.Fatalf("expected OSC 7501 state=blocked in PTY output:\n%q", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier1_F16_EmitsClearOnSessionApply(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	pidArg := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	_, _, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidArg, "--with", "k8s")
	if code != 0 {
		t.Fatalf("stage failed (%d)", code)
	}
	keyBytes, err := os.ReadFile(filepath.Join(env.stateDir(), "ui-bridge.key"))
	if err != nil {
		t.Fatalf("read ui-bridge.key: %v", err)
	}
	_, stderr, acode := env.runAideStdin(t, env.Root, string(keyBytes),
		"session", "apply", "--pid", pidArg, "--ui-bridge-stdin")
	if acode != 0 {
		t.Fatalf("apply failed (%d): %s", acode, stderr)
	}
	if _, ok := sess.WaitForOutput("state=clear", 5*time.Second); !ok {
		t.Errorf("expected OSC 7501 state=clear after apply:\n%q", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier1_F16_EmitsClearOnSessionDiscard(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	pidArg := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	_, _, _ = env.runAide(t, env.Root, "session", "stage", "--pid", pidArg, "--with", "k8s")
	_, stderr, dcode := env.runAide(t, env.Root, "session", "discard", "--pid", pidArg)
	if dcode != 0 {
		t.Fatalf("discard failed (%d): %s", dcode, stderr)
	}
	if _, ok := sess.WaitForOutput("state=clear", 5*time.Second); !ok {
		t.Errorf("expected OSC 7501 state=clear after discard:\n%q", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier1_F16_EmitsClearOnModalConfirmRestart(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude", EmitStdout: "ALIVE", KeepAlive: true, EchoStdin: true})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox: false\n")

	sess := startPTY(t, aideBin, env.envSlice(), env.Root, 24, 80, "--agent", "claude")
	if _, ok := sess.WaitForOutput("ALIVE", 10*time.Second); !ok {
		t.Fatalf("child did not start")
	}
	pidArg := fmt.Sprintf("%d", sess.cmd.Process.Pid)
	_, _, code := env.runAide(t, env.Root, "session", "stage", "--pid", pidArg, "--with", "k8s", "--open-tui")
	if code != 0 {
		t.Fatalf("stage --open-tui failed (%d)", code)
	}
	if _, ok := sess.WaitForOutput("\x1b[?1049h", 5*time.Second); !ok {
		t.Fatalf("modal did not open")
	}
	// Confirm restart in modal with Enter + y/Enter
	_ = sess.WriteBytes([]byte{'\r'})
	time.Sleep(100 * time.Millisecond)
	_ = sess.WriteBytes([]byte{'y', '\r'})
	if _, ok := sess.WaitForOutput("state=clear", 5*time.Second); !ok {
		t.Errorf("expected OSC 7501 state=clear after modal confirm:\n%q", sess.Snapshot())
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)
}

func TestTier1_F16_OSC7501PayloadMessageIsValidBase64(t *testing.T) {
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
	out, ok := sess.WaitForOutput("state=blocked", 5*time.Second)
	if !ok {
		t.Fatalf("state=blocked not observed")
	}
	_ = sess.WriteBytes([]byte("QUIT\n"))
	_, _ = sess.WaitExit(5 * time.Second)

	for _, f := range parseOSCFrames([]byte(out)) {
		if f.Code == "7501" && f.Fields["state"] == "blocked" {
			if f.Fields["kind"] != "permission" || f.Fields["id"] != "aide-stage" || f.Fields["app"] != "aide" {
				t.Errorf("unexpected OSC 7501 fields: %+v", f.Fields)
			}
			msg, err := decodeBase64Field(f.Fields["msg"])
			if err != nil || strings.TrimSpace(msg) == "" {
				t.Errorf("invalid base64 msg in OSC 7501: %q (err=%v)", f.Fields["msg"], err)
			}
			return
		}
	}
	t.Fatalf("no state=blocked OSC 7501 frame found in %q", out)
}
