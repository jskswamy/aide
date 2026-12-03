// Package usage_test exercises the usage backend seam: the ccusage
// env-var mapping derived from harness and config data, env
// scrubbing that stops an outer session leaking across profiles,
// CWD profile resolution, and the backend exec path.
package usage_test

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/usage"
)

// assignments splits "VAR=value" strings on the first "=" into a map
// for order-independent comparison.
func assignments(t *testing.T, env []string) map[string]string {
	t.Helper()
	out := make(map[string]string, len(env))
	for _, e := range env {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			t.Fatalf("assignment %q has no '='", e)
		}
		out[k] = v
	}
	return out
}

func TestProfileEnv_IsolatedProfile(t *testing.T) {
	ctx := config.Context{Profile: "forge"}
	got := usage.ProfileEnv(usage.DefaultBackend(), ctx, "/h")
	// Every value is ctx.NativeConfigDir(h, "/h") plus the mapping's
	// suffix, so the profile's paths agree with aide launches:
	// pi sessions live under <PI_CODING_AGENT_DIR>/sessions, and the
	// isolated opencode DB is <OPENCODE_CONFIG_DIR>/opencode.db.
	want := map[string]string{
		"CLAUDE_CONFIG_DIR": "/h/.claude-forge",
		"CODEX_HOME":        "/h/.codex-forge",
		"COPILOT_HOME":      "/h/.copilot-forge",
		"PI_AGENT_DIR":      "/h/.pi-forge/sessions",
		"OPENCODE_DATA_DIR": "/h/.opencode-forge",
		"GEMINI_DATA_DIR":   "/h/.gemini-forge/tmp",
	}
	// Agents aide cannot scope get a path that cannot exist, so a named
	// profile never reports their global (shared) data.
	for _, v := range usage.DefaultBackend().UnscopedVars {
		want[v] = "/dev/null/aide-unscoped"
	}
	if _, ok := want["ANTIGRAVITY_DATA_DIR"]; !ok {
		t.Error("UnscopedVars lacks ANTIGRAVITY_DATA_DIR (agy)")
	}
	if m := assignments(t, got); !maps.Equal(m, want) {
		t.Errorf("ProfileEnv = %v, want %v", m, want)
	}
	// Output is deterministic: assignments sorted by var name.
	if !slices.IsSorted(got) {
		t.Errorf("ProfileEnv output not sorted by var name: %v", got)
	}
}

func TestProfileEnv_DefaultProfileUsesHarnessDefaults(t *testing.T) {
	ctx := config.Context{} // no config dir selected
	m := assignments(t, usage.ProfileEnv(usage.DefaultBackend(), ctx, "/h"))
	want := map[string]string{
		"CLAUDE_CONFIG_DIR": "/h/.claude",
		"PI_AGENT_DIR":      "/h/.pi/agent/sessions",
		"OPENCODE_DATA_DIR": "/h/.local/share/opencode", // NOT .config/opencode
		"COPILOT_HOME":      "/h/.copilot",
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %q, want %q", k, m[k], v)
		}
	}
	// The global dirs are the default profile's own data.
	for _, v := range usage.DefaultBackend().UnscopedVars {
		if _, ok := m[v]; ok {
			t.Errorf("default profile sets %s; want it unset", v)
		}
	}
}

func TestProfileEnv_SetsMissingPaths(t *testing.T) {
	home := t.TempDir() // nothing inside
	ctx := config.Context{Profile: "forge"}
	m := assignments(t, usage.ProfileEnv(usage.DefaultBackend(), ctx, home))
	// No existence check filters the dir out: setting a missing path is
	// the no-wrong-data guarantee.
	if want := filepath.Join(home, ".claude-forge"); m["CLAUDE_CONFIG_DIR"] != want {
		t.Errorf("CLAUDE_CONFIG_DIR = %q, want %q", m["CLAUDE_CONFIG_DIR"], want)
	}
}

func TestProfileEnv_SkipsHarnessesWithoutProfileSupport(t *testing.T) {
	ctx := config.Context{Profile: "forge"}
	got := usage.ProfileEnv(usage.DefaultBackend(), ctx, "/h")
	// Harnesses where Descriptor.ProfileEnvKey == "" (aider, amp, ...)
	// must contribute nothing — no assignment whose Var is "" — and
	// must not panic.
	b := usage.DefaultBackend()
	if want := len(b.HarnessEnv) + len(b.UnscopedVars); len(got) != want {
		t.Errorf("ProfileEnv emitted %d assignments, want one per mapped harness and unscoped var (%d)",
			len(got), want)
	}
	for _, e := range got {
		k, v, _ := strings.Cut(e, "=")
		if k == "" || v == "" {
			t.Errorf("assignment %q has an empty var or value", e)
		}
	}
}

func TestResolveProfile(t *testing.T) {
	cfg := &config.Config{Contexts: map[string]config.Context{
		"default": {},
		"work":    {Profile: "work"},
	}}
	for _, tc := range []struct {
		name string
		want config.Context
	}{
		{"default", config.Context{}},
		{"work", config.Context{Profile: "work"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := usage.ResolveProfile(cfg, tc.name)
			if err != nil || got.Profile != tc.want.Profile {
				t.Fatalf("ResolveProfile(%q) = %+v, %v; want %+v", tc.name, got, err, tc.want)
			}
		})
	}
	if _, err := usage.ResolveProfile(cfg, "unknown"); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Errorf("ResolveProfile(unknown) error = %v; want named unknown-profile error", err)
	}

	// Built-in "default" resolves when no agents or profiles are configured,
	// but NOT when explicit profiles exist without "default".
	emptyCfg := &config.Config{}
	if got, err := usage.ResolveProfile(emptyCfg, "default"); err != nil || got.SelectsConfigDir() {
		t.Fatalf("ResolveProfile(empty, default) = %+v, %v; want zero Context", got, err)
	}
	if _, err := usage.ResolveProfile(emptyCfg, "work"); err == nil {
		t.Fatal("expected error for unknown profile on empty config")
	}
	explicitOnly := &config.Config{Contexts: map[string]config.Context{"work": {Profile: "work"}}}
	if _, err := usage.ResolveProfile(explicitOnly, "default"); err == nil {
		t.Fatal("expected error for missing 'default' when explicit non-default profiles exist")
	}
}

func TestAllEnv_MergesExistingDirsInProfileNameOrder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	cfg := &config.Config{Contexts: map[string]config.Context{
		"zeta":    {Profile: "zeta"},
		"default": {},
		"alpha":   {Profile: "alpha"},
	}}
	for _, dir := range []string{".claude", ".claude-alpha", ".claude-zeta", ".codex-zeta", ".pi-alpha", ".copilot-alpha", ".copilot-zeta", ".local/share/opencode", ".opencode-alpha"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var warn bytes.Buffer
	got := usage.AllEnv(usage.DefaultBackend(), cfg, home, &warn)
	want := []string{
		"CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude-alpha") + "," + filepath.Join(home, ".claude") + "," + filepath.Join(home, ".claude-zeta"),
		"CODEX_HOME=" + filepath.Join(home, ".codex-zeta"),
		"COPILOT_HOME=" + filepath.Join(home, ".copilot-alpha"),
		"OPENCODE_DATA_DIR=" + filepath.Join(home, ".opencode-alpha") + "," + filepath.Join(home, ".local/share/opencode"),
	}
	if !slices.Equal(got, want) {
		t.Errorf("AllEnv = %q, want %q", got, want)
	}
	if !strings.Contains(warn.String(), "zeta") || strings.Contains(warn.String(), "alpha") {
		t.Errorf("single-root warning = %q; want skipped profile zeta only", warn.String())
	}
}

func TestAllEnv_DedupesAndOmitsUnavailableDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	shared := filepath.Join(home, "shared")
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	// A regular file is not an existing directory.
	if err := os.WriteFile(filepath.Join(home, ".codex-work"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Contexts: map[string]config.Context{
		"alpha": {Profile: "alpha", ConfigDirs: map[string]string{"claude": shared}},
		"work":  {Profile: "work", ConfigDirs: map[string]string{"claude": shared}},
	}}
	var warn bytes.Buffer
	got := usage.AllEnv(usage.DefaultBackend(), cfg, home, &warn)
	want := []string{"CLAUDE_CONFIG_DIR=" + shared}
	if !slices.Equal(got, want) || warn.Len() != 0 {
		t.Errorf("AllEnv = %q, warning %q; want %q and no warning", got, warn.String(), want)
	}
	// Profile scope must still set paths that do not exist.
	profile, err := usage.ResolveProfile(cfg, "work")
	if err != nil {
		t.Fatal(err)
	}
	profileEnv := assignments(t, usage.ProfileEnv(usage.DefaultBackend(), profile, home))
	if profileEnv["CODEX_HOME"] != filepath.Join(home, ".codex-work") {
		t.Errorf("profile CODEX_HOME = %q; want missing profile path", profileEnv["CODEX_HOME"])
	}
}

func TestAllEnv_UsesBackendPolicyRatherThanCcusageNames(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	for _, dir := range []string{".claude-a", ".claude-b", ".codex-a", ".codex-b", ".copilot-a", ".copilot-b"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{Contexts: map[string]config.Context{"b": {Profile: "b"}, "a": {Profile: "a"}}}
	b := usage.Backend{
		Name: "other",
		HarnessEnv: map[string]usage.EnvMapping{
			"claude":  {Var: "OTHER_ONE"},
			"codex":   {Var: "OTHER_SKIP"},
			"copilot": {Var: "OTHER_LIST"},
		},
		SingleRoot: []string{"OTHER_ONE"},
		AllExclude: []string{"OTHER_SKIP"},
	}
	var warn bytes.Buffer
	got := usage.AllEnv(b, cfg, home, &warn)
	want := []string{
		"OTHER_LIST=" + filepath.Join(home, ".copilot-a") + "," + filepath.Join(home, ".copilot-b"),
		"OTHER_ONE=" + filepath.Join(home, ".claude-a"),
	}
	if !slices.Equal(got, want) || !strings.Contains(warn.String(), "b") {
		t.Errorf("AllEnv(other) = %q, warning %q; want %q and skipped b", got, warn.String(), want)
	}
}

func TestScrubEnv(t *testing.T) {
	in := []string{"PATH=/p", "CLAUDE_CONFIG_DIR=/leak", "PI_CODING_AGENT_DIR=/leak",
		"OPENCODE_CONFIG_DIR=/leak", "GEMINI_HOME=/leak", "XDG_DATA_HOME=/leak",
		"CODEX_HOME=/leak", "PI_AGENT_DIR=/leak", "HOME=/h"}
	got := usage.ScrubEnv(in, usage.DefaultBackend())
	want := []string{"PATH=/p", "HOME=/h"} // order preserved
	if !slices.Equal(got, want) {
		t.Errorf("ScrubEnv = %v, want %v", got, want)
	}
}

func TestResolveCWDProfile_MatchesPathRule(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(dir, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	// config.Dir() reads from $XDG_CONFIG_HOME/aide/, so point XDG
	// at a temp dir and write the global config there; HOME is
	// temped too so load-time profile-dir checks stay hermetic.
	xdgHome := filepath.Join(dir, "xdg")
	aideDir := filepath.Join(xdgHome, "aide")
	if err := os.MkdirAll(filepath.Join(aideDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", xdgHome)
	t.Setenv("HOME", filepath.Join(dir, "home"))

	writeFile := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(filepath.Join(aideDir, "config.yaml"), "default_profile: default\n")
	writeFile(filepath.Join(aideDir, "profiles", "default.yaml"), "agent: claude\n")
	writeFile(filepath.Join(aideDir, "profiles", "forge.yaml"),
		"agent: claude\nconfig_dir_name: forge\nmatch:\n  - path: "+repo+"/*\n")

	// A cwd under the repo matches forge's path rule, so the usage
	// run targets the same profile a launch there would.
	cfg, err := config.Load(config.Dir(), sub)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	name, ctx, err := usage.ResolveCWDProfile(cfg, sub)
	if err != nil {
		t.Fatalf("ResolveCWDProfile: %v", err)
	}
	if name != "forge" {
		t.Errorf("name = %q, want %q", name, "forge")
	}
	if ctx.Profile != "forge" {
		t.Errorf("ctx.Profile = %q, want %q", ctx.Profile, "forge")
	}

	// A cwd no rule matches falls back to the default profile.
	cfg, err = config.Load(config.Dir(), elsewhere)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	name, _, err = usage.ResolveCWDProfile(cfg, elsewhere)
	if err != nil {
		t.Fatalf("ResolveCWDProfile: %v", err)
	}
	if name != "default" {
		t.Errorf("name = %q, want %q", name, "default")
	}
}

func TestRun_NotFound(t *testing.T) {
	b := usage.DefaultBackend()
	b.Binary = "ccusage-no-such-binary-xyz"
	err := usage.Run(b, nil, nil, nil, io.Discard, io.Discard)
	var nf *usage.NotFoundError
	if !errors.As(err, &nf) {
		t.Fatalf("Run error = %v (%T), want *usage.NotFoundError", err, err)
	}
	want := "ccusage not found on PATH — install it: brew install ccusage · nixpkgs: pkgs.ccusage"
	if err.Error() != want {
		t.Errorf("err.Error() = %q, want %q", err.Error(), want)
	}
	if nf.ExitCode() != 1 {
		t.Errorf("NotFoundError.ExitCode() = %d, want 1", nf.ExitCode())
	}
}

func TestRun_PassthroughArgsEnvAndExitCode(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "capture")
	fake := filepath.Join(dir, "ccusage-fake")
	// The fake backend records what it received: its argv, the
	// profile's env var, and proves stdio is wired through.
	script := `#!/bin/sh
{
  printf 'argv=%s\n' "$*"
  printf 'CLAUDE_CONFIG_DIR=%s\n' "$CLAUDE_CONFIG_DIR"
} > "$CAPTURE"
printf 'out\n'
printf 'err\n' >&2
exit 3
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	b := usage.DefaultBackend()
	b.Binary = "ccusage-fake"
	// Run treats env as the child's whole environment, so CAPTURE
	// rides along with the profile assignment.
	env := []string{
		"CLAUDE_CONFIG_DIR=/h/.claude-forge",
		"CAPTURE=" + capture,
	}
	var outBuf, errBuf bytes.Buffer
	err := usage.Run(b, []string{"daily", "--json"}, env,
		strings.NewReader(""), &outBuf, &errBuf)
	var ee *usage.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("Run error = %v (%T), want *usage.ExitError", err, err)
	}
	if ee.ExitCode() != 3 {
		t.Errorf("ExitError.ExitCode() = %d, want 3", ee.ExitCode())
	}

	data, readErr := os.ReadFile(capture)
	if readErr != nil {
		t.Fatalf("reading capture: %v", readErr)
	}
	got := assignments(t, strings.Split(strings.TrimRight(string(data), "\n"), "\n"))
	if got["argv"] != "daily --json" {
		t.Errorf("argv = %q, want %q", got["argv"], "daily --json")
	}
	if got["CLAUDE_CONFIG_DIR"] != "/h/.claude-forge" {
		t.Errorf("CLAUDE_CONFIG_DIR = %q, want %q",
			got["CLAUDE_CONFIG_DIR"], "/h/.claude-forge")
	}

	if !strings.Contains(outBuf.String(), "out") {
		t.Errorf("stdout = %q, want the fake's print", outBuf.String())
	}
	if !strings.Contains(errBuf.String(), "err") {
		t.Errorf("stderr = %q, want the fake's print", errBuf.String())
	}
}

func TestRun_SignaledChildMapsTo128PlusN(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "ccusage-fake")
	// SIGPIPE is the signal from the actual finding (aide usage
	// --json | head); on this machine (Go 1.26/darwin) it reliably
	// kills /bin/sh — probed: ExitCode() == -1, WaitStatus signal 13.
	// SIGKILL probed equally reliable (137).
	script := "#!/bin/sh\nkill -PIPE $$\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	b := usage.DefaultBackend()
	b.Binary = "ccusage-fake"
	err := usage.Run(b, nil, nil, nil, io.Discard, io.Discard)
	var ee *usage.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("Run error = %v (%T), want *usage.ExitError", err, err)
	}
	if ee.ExitCode() != 128+13 {
		t.Errorf("ExitError.ExitCode() = %d, want %d (128 + SIGPIPE)",
			ee.ExitCode(), 128+13)
	}
}

func TestRun_LookPathPermissionIsNotNotFound(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "ccusage")
	// ccusage present but without the executable bit. Observed
	// behavior (Go 1.26/darwin, probed): for a BARE name resolved by
	// PATH search, exec.LookPath masks this case as exec.ErrNotFound;
	// the os.ErrPermission refusal surfaces only when the name
	// contains a path separator, so Binary carries the full path.
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	b := usage.DefaultBackend()
	b.Binary = fake
	err := usage.Run(b, nil, nil, nil, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("Run succeeded for a non-executable backend")
	}
	var nf *usage.NotFoundError
	if errors.As(err, &nf) {
		t.Fatalf("Run error = %v (*usage.NotFoundError); a permission refusal must not carry the install hint", err)
	}
	if strings.Contains(err.Error(), b.InstallHint) {
		t.Errorf("error %q contains the install hint", err)
	}
}

func TestRun_LookPathDotInPathIsNotNotFound(t *testing.T) {
	dir := t.TempDir()
	// An executable ccusage reachable only through "." in PATH:
	// exec.LookPath refuses with exec.ErrDot (probed on Go
	// 1.26/darwin), which must not become a NotFoundError either.
	if err := os.WriteFile(filepath.Join(dir, "ccusage"),
		[]byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("PATH", ".")

	b := usage.DefaultBackend()
	err := usage.Run(b, nil, nil, nil, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("Run succeeded for a backend resolved through . in PATH")
	}
	var nf *usage.NotFoundError
	if errors.As(err, &nf) {
		t.Fatalf("Run error = %v (*usage.NotFoundError); an ErrDot refusal must not carry the install hint", err)
	}
	if strings.Contains(err.Error(), b.InstallHint) {
		t.Errorf("error %q contains the install hint", err)
	}
}
