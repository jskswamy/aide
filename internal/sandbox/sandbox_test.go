package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestDefaultPolicy_GuardNames(t *testing.T) {
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)

	expected := guards.DefaultGuardNames()
	if len(policy.Guards) != len(expected) {
		t.Fatalf("expected %d guards, got %d: %v", len(expected), len(policy.Guards), policy.Guards)
	}
	for i, name := range expected {
		if policy.Guards[i] != name {
			t.Errorf("Guards[%d]: expected %q, got %q", i, name, policy.Guards[i])
		}
	}
}

func TestDefaultPolicy_Paths(t *testing.T) {
	projectRoot := "/tmp/myproject"
	runtimeDir := "/tmp/aide-12345"
	tempDir := "/tmp"

	policy := DefaultPolicy(Paths{ProjectRoot: projectRoot, RuntimeDir: runtimeDir, TempDir: tempDir}, nil)

	if policy.ProjectRoot != projectRoot {
		t.Errorf("expected ProjectRoot=%q, got %q", projectRoot, policy.ProjectRoot)
	}
	if policy.RuntimeDir != runtimeDir {
		t.Errorf("expected RuntimeDir=%q, got %q", runtimeDir, policy.RuntimeDir)
	}
	if policy.TempDir != tempDir {
		t.Errorf("expected TempDir=%q, got %q", tempDir, policy.TempDir)
	}
}

func TestDefaultPolicy_NetworkIsOutbound(t *testing.T) {
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)

	if policy.Network != NetworkOutbound {
		t.Errorf("expected Network=%q, got %q", NetworkOutbound, policy.Network)
	}
}

func TestDefaultPolicy_AllowSubprocess(t *testing.T) {
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)

	if !policy.AllowSubprocess {
		t.Error("expected AllowSubprocess=true, got false")
	}
}

func TestDefaultPolicy_CleanEnv(t *testing.T) {
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)

	if policy.CleanEnv {
		t.Error("expected CleanEnv=false, got true")
	}
}

func TestDefaultPolicy_Env(t *testing.T) {
	env := []string{"PATH=/usr/bin", "HOME=/home/user"}
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, env)

	if len(policy.Env) != 2 {
		t.Fatalf("expected 2 env vars, got %d", len(policy.Env))
	}
	if policy.Env[0] != "PATH=/usr/bin" {
		t.Errorf("expected Env[0]=%q, got %q", "PATH=/usr/bin", policy.Env[0])
	}
}

func TestNoopSandbox_Apply_ReturnsNil(t *testing.T) {
	s := &noopSandbox{}
	cmd := exec.Command("echo", "hello")
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)

	res, err := s.Apply(cmd, policy, "/tmp/rt")
	if err != nil {
		t.Errorf("expected nil error, got %v", err)
	}
	if err := res.Close(); err != nil {
		t.Errorf("expected nil Close() error, got %v", err)
	}
}

func TestNewSandbox_ReturnsNonNil(t *testing.T) {
	s := NewSandbox()
	if s == nil {
		t.Error("expected NewSandbox() to return non-nil Sandbox")
	}
}

func TestNetworkModeConstants(t *testing.T) {
	if NetworkOutbound != "outbound" {
		t.Errorf("expected NetworkOutbound=%q, got %q", "outbound", NetworkOutbound)
	}
	if NetworkNone != "none" {
		t.Errorf("expected NetworkNone=%q, got %q", "none", NetworkNone)
	}
	if NetworkUnrestricted != "unrestricted" {
		t.Errorf("expected NetworkUnrestricted=%q, got %q", "unrestricted", NetworkUnrestricted)
	}
}

func TestDefaultPolicy_NilAgentModule(t *testing.T) {
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)

	if policy.AgentModule != nil {
		t.Error("expected AgentModule=nil for default policy")
	}
}

func TestDefaultPolicy_EmptyExtraDenied(t *testing.T) {
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)

	if len(policy.ExtraDenied) != 0 {
		t.Errorf("expected empty ExtraDenied, got %v", policy.ExtraDenied)
	}
}

// TestResolveSymlink_NonexistentPath confirms that paths which do not exist
// are still surfaced as their cleaned form — Landlock applies rules at boot,
// so a runtime dir that gets created later must still receive a rule.
func TestResolveSymlink_NonexistentPath(t *testing.T) {
	got := resolveSymlink("/definitely/does/not/exist")
	if got != "/definitely/does/not/exist" {
		t.Errorf("resolveSymlink(missing) = %q, want cleaned input (must never drop guard-vouched paths)", got)
	}
}

// TestResolveSymlink_PreservesPathOnEACCES pins the Greptile P2 fix: when
// EvalSymlinks fails for a non-ENOENT reason (here, EACCES on a parent dir
// component the test user cannot traverse), the helper must fall back to
// filepath.Clean rather than returning "". Returning "" silently dropped
// guard-vouched grants from the Landlock allow-list and surfaced later as a
// bare EACCES inside the agent with no diagnostic.
func TestResolveSymlink_PreservesPathOnEACCES(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory traversal permissions; this test depends on EACCES")
	}
	parent := filepath.Join(t.TempDir(), "no-traverse")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatalf("setup parent: %v", err)
	}
	target := filepath.Join(parent, "child")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatalf("setup target: %v", err)
	}
	// Strip search permission on parent so EvalSymlinks fails with EACCES
	// when traversing into it from the test process.
	if err := os.Chmod(parent, 0o000); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })

	got := resolveSymlink(target)
	if got == "" {
		t.Fatalf("resolveSymlink(%q) returned empty; must fall back to cleaned input on EACCES (else guard-vouched grants are silently dropped)", target)
	}
	if got != filepath.Clean(target) {
		t.Errorf("resolveSymlink(%q) = %q, want %q (cleaned input)", target, got, filepath.Clean(target))
	}
}

// TestResolveSymlinkForDeny_StillFallsBack pins the equivalence with
// resolveSymlink — the deny-side helper has always had this behaviour; the
// fix made the allow-side match. If they diverge again, deny entries could
// silently drop and a later allow rule could pierce a protected location.
func TestResolveSymlinkForDeny_StillFallsBack(t *testing.T) {
	got := resolveSymlinkForDeny("/no/such/path")
	if got != "/no/such/path" {
		t.Errorf("resolveSymlinkForDeny(missing) = %q, want cleaned input", got)
	}
}

func TestExpandGlobs_PreservesUnmatchedLiteralWithBrackets(t *testing.T) {
	dir := t.TempDir()
	bracketFile := filepath.Join(dir, "prod_[1]")
	sibling := filepath.Join(dir, "prod_1")
	for _, f := range []string{bracketFile, sibling} {
		if err := os.WriteFile(f, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := expandGlobs([]string{bracketFile})
	assertContains(t, got, bracketFile, "expandGlobs must preserve an existing literal path even when a glob sibling matches")
}

func TestSplitAroundDenied_AncestorSymlinkCycleDoesNotHang(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ssh := filepath.Join(root, ".ssh")
	if err := os.MkdirAll(ssh, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"id_ed25519", "prod_db"} {
		if err := os.WriteFile(filepath.Join(ssh, f), []byte("k"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Create an ancestor symlink loop: ~/.ssh/loop -> ~/.ssh
	if err := os.Symlink(ssh, filepath.Join(ssh, "loop")); err != nil {
		t.Fatal(err)
	}

	got, splitDirs := splitAroundDenied([]string{ssh}, []string{filepath.Join(ssh, "prod_db")}, map[string]string{ssh: "ssh"})
	want := []string{filepath.Join(ssh, "id_ed25519")}
	if !slices.Equal(got, want) {
		t.Errorf("splitAroundDenied() = %v, want %v", got, want)
	}
	if !slices.Equal(splitDirs, []string{ssh}) {
		t.Errorf("splitDirs = %v, want [%s]", splitDirs, ssh)
	}
}

func TestSplitAroundDenied(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ssh := filepath.Join(root, ".ssh")
	for _, f := range []string{"id_ed25519", "config", "prod_db", "prod/deploy", "prod/../team/key", "team/prod_key"} {
		p := filepath.Join(ssh, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("k"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(root, "other")
	denied := []string{filepath.Join(ssh, "prod_db"), filepath.Join(ssh, "prod"), filepath.Join(ssh, "team", "prod_key")}
	origin := map[string]string{ssh: "ssh"}

	got, splitDirs := splitAroundDenied([]string{ssh, other}, denied, origin)

	want := []string{
		filepath.Join(ssh, "config"),
		filepath.Join(ssh, "id_ed25519"),
		filepath.Join(ssh, "team", "key"),
		other,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("splitAroundDenied() = %v, want %v", got, want)
	}
	wantSplitDirs := []string{ssh, filepath.Join(ssh, "team")}
	if !slices.Equal(splitDirs, wantSplitDirs) {
		t.Errorf("splitDirs = %v, want %v", splitDirs, wantSplitDirs)
	}
	if origin[filepath.Join(ssh, "team", "key")] != "ssh" {
		t.Errorf("split entries should inherit the parent grant's origin, got %q", origin[filepath.Join(ssh, "team", "key")])
	}
}

func TestSplitAroundDenied_ExcludesSymlinkEscapingGrantAndResolvesInTreeAlias(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(root, "allowed")
	privateDir := filepath.Join(root, "private")
	for _, f := range []string{
		filepath.Join(allowed, "ok.txt"),
		filepath.Join(allowed, "blocked"),
		filepath.Join(allowed, "sub", "keep.txt"),
		filepath.Join(allowed, "sub", "secret"),
		filepath.Join(privateDir, "outside.txt"),
	} {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Symlink inside allowed pointing outside allowed -> must not be granted.
	escapeLink := filepath.Join(allowed, "escape-link")
	if err := os.Symlink(privateDir, escapeLink); err != nil {
		t.Fatal(err)
	}
	// Symlink inside allowed pointing to in-tree subdir containing a denied descendant ->
	// must not grant the whole subdir and restore the denied descendant.
	aliasLink := filepath.Join(allowed, "alias-sub")
	if err := os.Symlink(filepath.Join(allowed, "sub"), aliasLink); err != nil {
		t.Fatal(err)
	}

	denied := []string{
		filepath.Join(allowed, "blocked"),
		filepath.Join(allowed, "sub", "secret"),
	}
	origin := map[string]string{allowed: "ssh"}

	got, _ := splitAroundDenied([]string{allowed}, denied, origin)

	for _, p := range got {
		if p == escapeLink || p == privateDir || strings.HasPrefix(p, privateDir+"/") {
			t.Errorf("splitAroundDenied granted out-of-tree symlink target %q: %v", p, got)
		}
		if p == aliasLink || p == filepath.Join(allowed, "sub") || p == filepath.Join(allowed, "sub", "secret") {
			t.Errorf("splitAroundDenied restored denied descendant via in-tree symlink %q: %v", p, got)
		}
	}
	assertContains(t, got, filepath.Join(allowed, "ok.txt"), "ok.txt should remain readable")
	assertContains(t, got, filepath.Join(allowed, "sub", "keep.txt"), "sub/keep.txt should remain readable")
}

// helper
func assertContains(t *testing.T, slice []string, item string, msg string) {
	t.Helper()
	for _, s := range slice {
		if s == item {
			return
		}
	}
	t.Errorf("%s: %q not found in %v", msg, item, slice)
}

// Capability read paths may be globs or absent on a given host (e.g. the
// gpu capability's /opt/rocm* and /sys/class/kfd): unmatched globs must
// drop silently, absent plain paths must warn and drop.
func TestReadablePaths_UnmatchedGlobSilentMissingPlainWarns(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "present")
	if err := os.Mkdir(present, 0o755); err != nil {
		t.Fatal(err)
	}
	glob := filepath.Join(dir, "nomatch*")
	missing := filepath.Join(dir, "missing")

	var warnings []string
	kept := validateAndFilterPaths([]string{present, glob, missing}, &warnings)
	if want := []string{present, glob}; !slices.Equal(kept, want) {
		t.Errorf("validateAndFilterPaths = %v, want %v", kept, want)
	}
	if want := []string{"skipped: " + missing + " (not found)"}; !slices.Equal(warnings, want) {
		t.Errorf("warnings = %v, want %v", warnings, want)
	}
	if got := expandGlobs(kept); !slices.Equal(got, []string{present}) {
		t.Errorf("expandGlobs = %v, want [%s]", got, present)
	}
}

func TestRemapArgvFDs_StopsAtDashDashAndHandlesNil(t *testing.T) {
	f0, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f0.Close() }()
	parent0 := int(f0.Fd())
	p0Str := strconv.Itoa(parent0)

	in := []string{
		"aide", "__sandbox-apply",
		"--policy-fd=" + p0Str,
		"--seccomp", p0Str,
		"--",
		"claude", "--policy-fd=" + p0Str, "--seccomp", p0Str,
	}
	got := RemapArgvFDs(in, []*os.File{f0, nil})
	want := []string{
		"aide", "__sandbox-apply",
		"--policy-fd=3",
		"--seccomp", "3",
		"--",
		"claude", "--policy-fd=" + p0Str, "--seccomp", p0Str,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("RemapArgvFDs = %v, want %v", got, want)
	}
	if in[2] != "--policy-fd="+p0Str {
		t.Fatal("RemapArgvFDs mutated input slice")
	}
	if gotNil := RemapArgvFDs(in, nil); !slices.Equal(gotNil, in) {
		t.Errorf("RemapArgvFDs(nil) = %v, want %v", gotNil, in)
	}
}

func TestRemapArgvFDs_NoSequentialCollision(t *testing.T) {
	fLow, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fLow.Close() }()
	fHigh, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fHigh.Close() }()

	lowFD := int(fLow.Fd())
	highFD := int(fHigh.Fd())
	if lowFD < 3 {
		t.Fatalf("unexpected lowFD %d", lowFD)
	}
	// Place fHigh at index (lowFD - 3) so its child FD equals lowFD, and fLow at
	// index (lowFD - 2) so its parent FD equals lowFD -> child (lowFD + 1).
	// A sequential per-file replacement loop would double-remap highFD -> lowFD -> lowFD+1.
	idxA := lowFD - 3
	idxB := idxA + 1
	extraFiles := make([]*os.File, idxB+1)
	extraFiles[idxA] = fHigh
	extraFiles[idxB] = fLow

	lowStr := strconv.Itoa(lowFD)
	highStr := strconv.Itoa(highFD)
	nextStr := strconv.Itoa(lowFD + 1)

	in := []string{
		"aide", "__sandbox-apply",
		"--policy-fd=" + highStr,
		"--seccomp", lowStr,
		"--",
		"claude", "--policy-fd=" + highStr, "--seccomp", lowStr,
	}
	got := RemapArgvFDs(in, extraFiles)
	want := []string{
		"aide", "__sandbox-apply",
		"--policy-fd=" + lowStr,
		"--seccomp", nextStr,
		"--",
		"claude", "--policy-fd=" + highStr, "--seccomp", lowStr,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("RemapArgvFDs swap = %v, want %v", got, want)
	}
}

func TestFilterEnv_PatternsDenyAndExplicitPrecedence(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		"HOME=/home/user",
		"MY_APP_URL=https://app.example",
		"MY_APP_SECRET=drop-me",
		"KEEP_WILDCARD_A=1",
		"KEEP_WILDCARD_DROP=2",
		"EXPLICIT_OVERRIDE=from-context",
		"CRED_API_KEY=sk-binding",
		"AMBIENT_DROP=should-drop",
	}

	t.Run("CleanEnv true with PREFIX_* EnvAllow, EnvDeny beats EnvAllow, ExplicitEnv exempt", func(t *testing.T) {
		got := FilterEnv(env, Policy{
			CleanEnv:    true,
			EnvAllow:    []string{"MY_APP_*", "KEEP_*"},
			EnvDeny:     []string{"MY_APP_SECRET", "KEEP_WILDCARD_DROP", "EXPLICIT_*", "CRED_*"},
			ExplicitEnv: []string{"EXPLICIT_OVERRIDE", "CRED_API_KEY"},
		})
		gotMap := map[string]string{}
		for _, kv := range got {
			k, v, _ := strings.Cut(kv, "=")
			gotMap[k] = v
		}
		for _, keep := range []string{"PATH", "HOME", "MY_APP_URL", "KEEP_WILDCARD_A", "EXPLICIT_OVERRIDE", "CRED_API_KEY"} {
			if gotMap[keep] == "" {
				t.Errorf("expected %s to survive FilterEnv, got %v", keep, got)
			}
		}
		for _, drop := range []string{"MY_APP_SECRET", "KEEP_WILDCARD_DROP", "AMBIENT_DROP"} {
			if _, ok := gotMap[drop]; ok {
				t.Errorf("expected %s to be stripped by FilterEnv, got %v", drop, got)
			}
		}
	})

	t.Run("CleanEnv false still strips EnvDeny from inherited env but spares ExplicitEnv", func(t *testing.T) {
		got := FilterEnv(env, Policy{
			CleanEnv:    false,
			EnvDeny:     []string{"MY_APP_SECRET", "EXPLICIT_*", "CRED_*", "AMBIENT_*"},
			ExplicitEnv: []string{"EXPLICIT_OVERRIDE", "CRED_API_KEY"},
		})
		gotMap := map[string]string{}
		for _, kv := range got {
			k, v, _ := strings.Cut(kv, "=")
			gotMap[k] = v
		}
		for _, keep := range []string{"PATH", "MY_APP_URL", "KEEP_WILDCARD_A", "EXPLICIT_OVERRIDE", "CRED_API_KEY"} {
			if gotMap[keep] == "" {
				t.Errorf("expected %s to survive CleanEnv=false, got %v", keep, got)
			}
		}
		for _, drop := range []string{"MY_APP_SECRET", "AMBIENT_DROP"} {
			if _, ok := gotMap[drop]; ok {
				t.Errorf("expected %s to be stripped by EnvDeny when CleanEnv=false, got %v", drop, got)
			}
		}
	})
}

func TestDeriveGrantedPathSet_NormalizesSubtreePaths(t *testing.T) {
	base := t.TempDir()
	futureW := filepath.Join(base, "future-w")
	futureR := filepath.Join(base, "future-r")
	futureD := filepath.Join(base, "future-d")

	gps := DeriveGrantedPathSet(Policy{
		ProjectRoot:   t.TempDir(),
		HomeDir:       t.TempDir(),
		TempDir:       "/tmp",
		ExtraWritable: []string{futureW + "/"},
		ExtraReadable: []string{futureR + "/**"},
		ExtraDenied:   []string{futureD + "/**"},
	})
	if !slices.Contains(gps.Writable, futureW) {
		t.Errorf("Writable = %v, want %q", gps.Writable, futureW)
	}
	if !slices.Contains(gps.Readable, futureR) {
		t.Errorf("Readable = %v, want %q", gps.Readable, futureR)
	}
	if !slices.Contains(gps.Denied, futureD) {
		t.Errorf("Denied = %v, want %q", gps.Denied, futureD)
	}
}

func TestCheckWritableNeverAllowOverlap(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	proj := filepath.Join(base, "proj")
	tmpDir := filepath.Join(base, "tmp")
	sshDir := filepath.Join(home, ".ssh")
	secretsDir := filepath.Join(home, ".config", "aide", "secrets")
	for _, d := range []string{home, proj, tmpDir, sshDir, secretsDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Create .env and .git/hooks inside legitimate ProjectRoot.
	if err := os.WriteFile(filepath.Join(proj, ".env"), []byte("K=V\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(proj, ".git", "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".aide.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("valid project root with disjoint never_allow passes", func(t *testing.T) {
		pol := DefaultPolicy(Paths{
			HomeDir:     home,
			ProjectRoot: proj,
			RuntimeDir:  filepath.Join(base, "rt"),
			TempDir:     tmpDir,
		}, nil)
		pol.NeverAllow = []string{sshDir}
		pol.ExtraDenied = []string{sshDir}
		gps := DeriveGrantedPathSet(pol)
		if err := checkWritableNeverAllowOverlap(pol, gps); err != nil {
			t.Fatalf("expected valid ProjectRoot to pass, got: %v", err)
		}
	})

	t.Run("ExtraWritable ancestor of never_allow rejected", func(t *testing.T) {
		pol := DefaultPolicy(Paths{
			HomeDir:     home,
			ProjectRoot: proj,
			RuntimeDir:  filepath.Join(base, "rt"),
			TempDir:     tmpDir,
		}, nil)
		pol.ExtraWritable = []string{home}
		pol.NeverAllow = []string{sshDir}
		pol.ExtraDenied = []string{sshDir}
		gps := DeriveGrantedPathSet(pol)
		if err := checkWritableNeverAllowOverlap(pol, gps); err == nil {
			t.Fatal("expected ExtraWritable enclosing never_allow to be rejected")
		}
	})

	t.Run("ExtraWritable .config enclosing config_dir secrets rejected", func(t *testing.T) {
		pol := DefaultPolicy(Paths{
			HomeDir:     home,
			ProjectRoot: proj,
			RuntimeDir:  filepath.Join(base, "rt"),
			TempDir:     tmpDir,
		}, nil)
		pol.ExtraWritable = []string{filepath.Join(home, ".config")}
		pol.NeverAllow = []string{secretsDir}
		gps := DeriveGrantedPathSet(pol)
		if err := checkWritableNeverAllowOverlap(pol, gps); err == nil {
			t.Fatal("expected ExtraWritable ~/.config enclosing never_allow secrets to be rejected")
		}
	})

	t.Run("ProjectRoot equal to home enclosing never_allow rejected", func(t *testing.T) {
		pol := DefaultPolicy(Paths{
			HomeDir:     home,
			ProjectRoot: home,
			RuntimeDir:  filepath.Join(base, "rt"),
			TempDir:     tmpDir,
		}, nil)
		pol.NeverAllow = []string{sshDir}
		gps := DeriveGrantedPathSet(pol)
		if err := checkWritableNeverAllowOverlap(pol, gps); err == nil {
			t.Fatal("expected ProjectRoot==$HOME enclosing never_allow to be rejected")
		}
	})

	t.Run("ExtraDenied without NeverAllow field still rejected when enclosed by ExtraWritable", func(t *testing.T) {
		pol := Policy{
			HomeDir:       home,
			ProjectRoot:   proj,
			TempDir:       tmpDir,
			ExtraWritable: []string{home},
			ExtraDenied:   []string{filepath.Join(sshDir, "*")},
			Guards:        []string{},
		}
		gps := DeriveGrantedPathSet(pol)
		if err := checkWritableNeverAllowOverlap(pol, gps); err == nil {
			t.Fatal("expected ExtraWritable enclosing glob ExtraDenied to be rejected")
		}
	})

	t.Run("TempDir enclosing never_allow rejected", func(t *testing.T) {
		tmpSecret := filepath.Join(tmpDir, "secret")
		if err := os.MkdirAll(tmpSecret, 0o700); err != nil {
			t.Fatal(err)
		}
		pol := DefaultPolicy(Paths{
			HomeDir:     home,
			ProjectRoot: proj,
			RuntimeDir:  filepath.Join(base, "rt"),
			TempDir:     tmpDir,
		}, nil)
		pol.NeverAllow = []string{tmpSecret}
		gps := DeriveGrantedPathSet(pol)
		if err := checkWritableNeverAllowOverlap(pol, gps); err == nil {
			t.Fatal("expected TempDir enclosing never_allow to be rejected")
		}
	})
}

func TestSplitAroundDenied_RootGrantSplitsAroundDenied(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deniedFile := filepath.Join(base, "secret.key")
	allowedFile := filepath.Join(base, "public.txt")
	for _, f := range []string{deniedFile, allowedFile} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if !isSameOrDescendant("/etc/passwd", "/") {
		t.Fatal("isSameOrDescendant(/etc/passwd, /) must be true")
	}
	if !pathCoveredBy("/etc/passwd", nil, []string{"/"}) {
		t.Fatal("pathCoveredBy with readable [/] must return true")
	}
	if !isUnderDeniedTree("/etc/passwd", map[string]bool{"/": true}) {
		t.Fatal("isUnderDeniedTree with denied [/] must return true")
	}

	origin := map[string]string{"/": "config:readable"}
	got, splitDirs := splitAroundDenied([]string{"/"}, []string{deniedFile}, origin)
	if slices.Contains(got, "/") {
		t.Fatalf("grant / must be split when containing a denied path, got %v", got)
	}
	if !slices.Contains(splitDirs, "/") || !slices.Contains(splitDirs, base) {
		t.Errorf("expected splitDirs to contain / and %s, got %v", base, splitDirs)
	}
	if slices.Contains(got, deniedFile) {
		t.Errorf("denied file %q must not be present in grants: %v", deniedFile, got)
	}
	if !slices.Contains(got, allowedFile) {
		t.Errorf("sibling file %q should remain readable in grants: %v", allowedFile, got)
	}
}
