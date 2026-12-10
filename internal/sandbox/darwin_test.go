//go:build darwin

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	"github.com/jskswamy/aide/pkg/seatbelt/modules"
)

func TestGenerateSeatbeltProfile_DenyDefault(t *testing.T) {
	policy := Policy{
		Guards:  guards.DefaultGuardNames(),
		Network: NetworkNone,
	}
	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(profile, "(deny default)") {
		t.Error("profile should contain (deny default)")
	}
	if strings.Contains(profile, "(allow default)") {
		t.Error("profile should NOT contain (allow default)")
	}
}

func TestGenerateSeatbeltProfile_WritablePaths(t *testing.T) {
	dir := t.TempDir()
	policy := Policy{
		Guards:      guards.DefaultGuardNames(),
		ProjectRoot: dir,
		Network:     NetworkNone,
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// With deny-default, writable paths appear in (allow file-read* file-write* ...) blocks
	if !strings.Contains(profile, "(allow file-read* file-write*") {
		t.Error("profile should contain (allow file-read* file-write* for writable paths")
	}
	if !strings.Contains(profile, dir) {
		t.Errorf("profile should contain writable path %q", dir)
	}
}

func TestGenerateSeatbeltProfile_DeniedPaths(t *testing.T) {
	dir := t.TempDir()
	denied := filepath.Join(dir, "denied")
	if err := os.MkdirAll(denied, 0755); err != nil {
		t.Fatalf("failed to create denied dir: %v", err)
	}
	policy := Policy{
		Guards:      guards.DefaultGuardNames(),
		ExtraDenied: []string{denied},
		Network:     NetworkNone,
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Denied paths still use (deny file-read-data ...) and (deny file-write* ...)
	if !strings.Contains(profile, "(deny file-read-data") {
		t.Error("denied paths should use (deny file-read-data")
	}
	if !strings.Contains(profile, "(deny file-write*") {
		t.Error("denied paths should include (deny file-write* for defense-in-depth")
	}
}

func TestGenerateSeatbeltProfile_NetworkOutbound(t *testing.T) {
	policy := Policy{
		Guards:  guards.DefaultGuardNames(),
		Network: NetworkOutbound,
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// With deny-default, outbound mode should emit (allow network-outbound)
	if !strings.Contains(profile, "(allow network-outbound)") {
		t.Error("profile should contain (allow network-outbound) for outbound mode")
	}
}

func TestGenerateSeatbeltProfile_NetworkNone(t *testing.T) {
	policy := Policy{
		Guards:  guards.DefaultGuardNames(),
		Network: NetworkNone,
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// With deny-default, NetworkNone needs no rules (deny default covers it)
	if strings.Contains(profile, "(deny network*)") {
		t.Error("profile should NOT contain (deny network*) with deny-default (already denied)")
	}
}

func TestGenerateSeatbeltProfile_NetworkUnrestricted(t *testing.T) {
	policy := Policy{
		Guards:  guards.DefaultGuardNames(),
		Network: NetworkUnrestricted,
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// With deny-default, unrestricted should emit (allow network*)
	if !strings.Contains(profile, "(allow network*)") {
		t.Error("profile should contain (allow network*) for unrestricted mode")
	}
}

func TestGenerateSeatbeltProfile_SystemEssentials(t *testing.T) {
	policy := Policy{
		Guards:          guards.DefaultGuardNames(),
		Network:         NetworkNone,
		AllowSubprocess: true,
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// With deny-default, system essentials are individually listed by SystemRuntime
	essentials := []string{
		"(allow sysctl-read)",
		"(allow mach-lookup",
		"(allow pseudo-tty)",
		"(allow process-exec)",
		"(allow process-fork)",
	}
	for _, e := range essentials {
		if !strings.Contains(profile, e) {
			t.Errorf("profile should contain %q from SystemRuntime module", e)
		}
	}
}

func TestGenerateSeatbeltProfile_GlobExpansion(t *testing.T) {
	dir := t.TempDir()
	// Create test files matching a glob
	for _, name := range []string{"id_rsa", "id_ed25519"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	policy := Policy{
		Guards:      guards.DefaultGuardNames(),
		ExtraDenied: []string{filepath.Join(dir, "id_*")},
		Network:     NetworkNone,
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(profile, filepath.Join(dir, "id_rsa")) {
		t.Error("profile should contain expanded glob match id_rsa")
	}
	if !strings.Contains(profile, filepath.Join(dir, "id_ed25519")) {
		t.Error("profile should contain expanded glob match id_ed25519")
	}
}

func TestDarwinSandbox_Apply_RewritesCmd(t *testing.T) {
	runtimeDir := t.TempDir()
	cmd := exec.Command("/usr/bin/echo", "hello", "world")
	policy := Policy{
		Guards:          guards.DefaultGuardNames(),
		Network:         NetworkNone,
		AllowSubprocess: true,
	}

	s := &darwinSandbox{}
	res, err := s.Apply(cmd, policy, runtimeDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = res.Close() }()

	if cmd.Path != "/usr/bin/sandbox-exec" {
		t.Errorf("expected cmd.Path=/usr/bin/sandbox-exec, got %q", cmd.Path)
	}

	if len(cmd.Args) < 4 {
		t.Fatalf("expected at least 4 args, got %v", cmd.Args)
	}
	if cmd.Args[0] != "sandbox-exec" {
		t.Errorf("expected Args[0]=sandbox-exec, got %q", cmd.Args[0])
	}
	if cmd.Args[1] != "-f" {
		t.Errorf("expected Args[1]=-f, got %q", cmd.Args[1])
	}

	profilePath := cmd.Args[2]
	if !strings.HasPrefix(profilePath, runtimeDir) {
		t.Errorf("profile path should be in runtimeDir, got %q", profilePath)
	}

	// Verify original command is preserved
	if cmd.Args[3] != "/usr/bin/echo" {
		t.Errorf("expected original command as Args[3], got %q", cmd.Args[3])
	}
	if cmd.Args[4] != "hello" {
		t.Errorf("expected 'hello' as Args[4], got %q", cmd.Args[4])
	}

	// Verify profile file exists
	if _, err := os.Stat(profilePath); os.IsNotExist(err) {
		t.Error("profile file should exist in runtimeDir")
	}

	// Verify profile content uses deny-default
	content, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("failed to read profile: %v", err)
	}
	if !strings.Contains(string(content), "(deny default)") {
		t.Error("profile file should contain (deny default)")
	}
}

func TestDarwinSandbox_Apply_RecreatesMissingDirAndRefusesSymlink(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "aide-deleted")
	cmd := exec.Command("/usr/bin/echo", "hi")
	policy := Policy{
		Guards:          guards.DefaultGuardNames(),
		Network:         NetworkNone,
		AllowSubprocess: true,
	}

	s := &darwinSandbox{}
	res, err := s.Apply(cmd, policy, missingDir)
	if err != nil {
		t.Fatalf("Apply() on missing runtimeDir failed: %v", err)
	}
	defer func() { _ = res.Close() }()

	if len(cmd.Args) < 3 || cmd.Args[0] != "sandbox-exec" || cmd.Args[1] != "-f" {
		t.Fatalf("unexpected sandbox-exec args: %v", cmd.Args)
	}
	profilePath := cmd.Args[2]
	if filepath.Dir(profilePath) != missingDir || !strings.HasPrefix(filepath.Base(profilePath), "sandbox-") || !strings.HasSuffix(profilePath, ".sb") {
		t.Fatalf("unexpected profilePath = %q (want %s/sandbox-*.sb)", profilePath, missingDir)
	}
	info, err := os.Stat(profilePath)
	if err != nil {
		t.Fatalf("expected seatbelt profile to be written in recreated dir: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("seatbelt profile perm = %04o, want 0600", info.Mode().Perm())
	}
	entries, err := os.ReadDir(missingDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(profilePath) {
		t.Fatalf("unexpected entries in %s: %v (err=%v)", missingDir, entries, err)
	}

	// Second Apply in the same runtimeDir must produce a distinct profile file
	// without overwriting the first launch's policy (prevents concurrent restart/modal race).
	cmdOther := exec.Command("/usr/bin/echo", "hi2")
	policyOther := policy
	policyOther.Network = NetworkUnrestricted
	resOther, err := s.Apply(cmdOther, policyOther, missingDir)
	if err != nil {
		t.Fatalf("second Apply() failed: %v", err)
	}
	defer func() { _ = resOther.Close() }()
	if cmdOther.Args[2] == profilePath {
		t.Fatalf("second Apply() reused first profilePath %q", profilePath)
	}
	p1Bytes, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("reading first profile: %v", err)
	}
	p2Bytes, err := os.ReadFile(cmdOther.Args[2])
	if err != nil {
		t.Fatalf("reading second profile: %v", err)
	}
	if string(p1Bytes) == string(p2Bytes) {
		t.Fatal("expected distinct policies for first (NetworkNone) and second (NetworkFull) profiles")
	}

	// Verify symlink dir is rejected.
	realDir := t.TempDir()
	symlinkDir := filepath.Join(t.TempDir(), "aide-symlink")
	if err := os.Symlink(realDir, symlinkDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	cmd2 := exec.Command("/usr/bin/echo", "hi")
	if _, err := s.Apply(cmd2, policy, symlinkDir); err == nil {
		t.Fatal("expected Apply() to reject symlink runtimeDir")
	}
}

func TestSeatbeltProfile_PortFiltering(t *testing.T) {
	policy := Policy{
		Guards:     guards.DefaultGuardNames(),
		Network:    NetworkOutbound,
		AllowPorts: []int{443, 53},
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// With AllowPorts, should deny all outbound then allow specific ports
	if !strings.Contains(profile, "(deny network-outbound)") {
		t.Error("profile should contain (deny network-outbound) when AllowPorts is set")
	}
	if !strings.Contains(profile, `(allow network-outbound (remote tcp "*:443"))`) {
		t.Error("profile should contain per-port TCP rule for 443")
	}
	if !strings.Contains(profile, `(allow network-outbound (remote tcp "*:53"))`) {
		t.Error("profile should contain per-port TCP rule for 53")
	}
}

func TestSeatbeltProfile_DenyPorts(t *testing.T) {
	policy := Policy{
		Guards:    guards.DefaultGuardNames(),
		Network:   NetworkOutbound,
		DenyPorts: []int{8080},
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(profile, `(deny network-outbound (remote tcp "*:8080"))`) {
		t.Error("profile should contain deny rule for port 8080")
	}
}

func TestSeatbeltProfile_NoPortFiltering(t *testing.T) {
	policy := Policy{
		Guards:  guards.DefaultGuardNames(),
		Network: NetworkOutbound,
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// With deny-default and no port restrictions, outbound mode should just
	// allow network-outbound (no deny needed)
	if !strings.Contains(profile, "(allow network-outbound)") {
		t.Error("profile should contain (allow network-outbound) for outbound mode without port restrictions")
	}
}

func TestSeatbeltProfile_PortFiltering_DNS(t *testing.T) {
	policy := Policy{
		Guards:     guards.DefaultGuardNames(),
		Network:    NetworkOutbound,
		AllowPorts: []int{53},
	}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(profile, `(allow network-outbound (remote tcp "*:53"))`) {
		t.Error("profile should contain TCP rule for DNS port 53")
	}
	if !strings.Contains(profile, `(allow network-outbound (remote udp "*:53"))`) {
		t.Error("profile should contain UDP rule for DNS port 53")
	}
}

func TestProfile_NoKeychainConflict(t *testing.T) {
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)
	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// No deny rules should target Library/Keychains
	lines := strings.Split(profile, "\n")
	for _, line := range lines {
		if strings.Contains(line, "deny") && strings.Contains(line, "Library/Keychains") {
			t.Errorf("profile should not deny Library/Keychains (managed by keychain guard): %s", line)
		}
	}
}

func TestGenerateSeatbeltProfile_EmptyGuards_Error(t *testing.T) {
	policy := Policy{Guards: []string{}, Network: "none"}
	_, err := generateSeatbeltProfile(policy)
	if err == nil {
		t.Error("expected error for empty Guards list (no base guard)")
	}
}

func TestGenerateSeatbeltProfile_AlwaysGuardsOnly(t *testing.T) {
	// Only always-type guards, no default/opt-in
	var names []string
	for _, g := range guards.ByType("always") {
		names = append(names, g.Name())
	}
	policy := Policy{Guards: names, Network: "none"}
	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(profile, "(version 1)") {
		t.Error("always-guards-only should contain (version 1)")
	}
	if !strings.Contains(profile, "(deny default)") {
		t.Error("always-guards-only should contain (deny default)")
	}
}

// ruleBlockType returns "allow" or "deny" for a top-level seatbelt rule line,
// or "" if the line is not a top-level rule opener. Top-level rules start at
// column 0 with "(allow" or "(deny".
func ruleBlockType(line string) string {
	if strings.HasPrefix(line, "(allow") {
		return "allow"
	}
	if strings.HasPrefix(line, "(deny") {
		return "deny"
	}
	return ""
}

// scanBlockContext walks profile lines and tracks block type (allow/deny).
// It calls fn(lineIndex, line, blockType, blockStartLine) for every line.
// blockType is the current top-level block type ("allow", "deny", or "").
// blockStartLine is the line index where the current block opened.
func scanBlockContext(lines []string, fn func(i int, line, blockType string, blockStart int)) {
	blockType := ""
	blockStart := 0
	for i, line := range lines {
		bt := ruleBlockType(line)
		if bt != "" {
			blockType = bt
			blockStart = i
			// Single-line top-level rule: "(deny ..." ending with ")" on same line
			if strings.HasSuffix(strings.TrimRight(line, " \t"), ")") {
				fn(i, line, blockType, blockStart)
				blockType = ""
				continue
			}
		} else if line == ")" {
			blockType = ""
		}
		fn(i, line, blockType, blockStart)
	}
}

func TestProfile_IntentOrdering(t *testing.T) {
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)
	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Two-tier ordering: Allow(100) rules appear before Deny(200) rules.
	denyDefaultPos := strings.Index(profile, "(deny default)")
	if denyDefaultPos == -1 {
		t.Fatal("expected (deny default) in profile")
	}

	// Find last Allow-intent rule (allow file-read* blocks)
	lastAllow := strings.LastIndex(profile, `(allow file-read*`)
	if lastAllow == -1 {
		t.Fatal("expected at least one (allow file-read*) rule in profile")
	}

	// Find first Deny-intent rule (deny file-read-data from credential guards)
	denyFileRead := strings.Index(profile, `(deny file-read-data`)
	if denyFileRead != -1 {
		// If credential deny rules exist, they should appear after allow rules
		if denyFileRead < lastAllow {
			t.Error("Deny-intent rules (deny file-read-data) should appear after Allow-intent rules")
		}
	}

	// (deny default) should appear before allow rules (it's in the Allow section)
	if denyDefaultPos > lastAllow {
		t.Error("(deny default) should appear before allow file-read rules")
	}
}

func TestGenerateSeatbeltProfile_ScopedHomeReads(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: home, TempDir: "/tmp"}, nil)
	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Narrow baseline: filesystem guard provides only minimal scoped reads
	scopedDirs := []string{".config/aide", ".cache", ".gitconfig"}
	for _, d := range scopedDirs {
		if !strings.Contains(profile, d) {
			t.Errorf("profile should contain scoped home path %q", d)
		}
	}

	// Should NOT contain a bare (subpath "$HOME") in file-read* or file-read-data
	// rules. file-read-metadata on $HOME subpath is intentional (POSIX tools need
	// lstat on parent directories).
	bareHomeSubpath := `(subpath "` + home + `")`
	lines := strings.Split(profile, "\n")
	scanBlockContext(lines, func(_ int, line, blockType string, blockStart int) {
		if strings.Contains(line, bareHomeSubpath) && blockType == "allow" {
			opener := lines[blockStart]
			// file-write and file-read-metadata on $HOME subpath are intentional
			if strings.Contains(opener, "file-write") || strings.Contains(opener, "file-read-metadata") {
				return
			}
			t.Errorf("profile should NOT contain bare home subpath allow %s in content-read rules (block: %s)", bareHomeSubpath, strings.TrimSpace(opener))
		}
	})
}

func TestProfile_KeychainNotDenied(t *testing.T) {
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)
	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	lines := strings.Split(profile, "\n")
	for _, line := range lines {
		if strings.Contains(line, "deny") && strings.Contains(line, "Library/Keychains") {
			t.Errorf("no guard should deny Library/Keychains, found: %s", strings.TrimSpace(line))
		}
	}
}

func TestProfile_ClaudeAgentAllowsSurvive(t *testing.T) {
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, nil)
	// Set agent module to ClaudeAgent
	policy.AgentModule = modules.ClaudeAgent()
	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	claudeAllowBlock := -1

	lines := strings.Split(profile, "\n")
	scanBlockContext(lines, func(_ int, line, blockType string, blockStart int) {
		if strings.Contains(line, ".claude") && blockType == "allow" {
			claudeAllowBlock = blockStart
		}
	})

	if claudeAllowBlock == -1 {
		t.Fatal("expected Claude allow rule in profile")
	}

	// Verify Claude-specific paths are present
	if !strings.Contains(profile, ".claude") {
		t.Error("profile should contain .claude config path")
	}
	if !strings.Contains(profile, ".cache/claude") {
		t.Error("profile should contain .cache/claude runtime path")
	}
}

func TestSeatbeltProfile_CustomClaudeConfigDir(t *testing.T) {
	env := []string{"CLAUDE_CONFIG_DIR=/Users/testuser/.claude-work"}
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp"}, env)
	policy.AgentModule = modules.ClaudeAgent()

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The custom config dir should appear as a subpath rule
	if !strings.Contains(profile, `(subpath "/Users/testuser/.claude-work")`) {
		t.Error("profile should contain custom CLAUDE_CONFIG_DIR as subpath rule")
	}

	// Runtime paths should still be present regardless of CLAUDE_CONFIG_DIR
	if !strings.Contains(profile, ".cache/claude") {
		t.Error("profile should still contain .cache/claude runtime path")
	}

	// The profile's own refresh lock replaces the global account state.
	if !strings.Contains(profile, `(literal "/Users/testuser/.claude-work.lock")`) {
		t.Error("profile should grant the config dir's own lock")
	}
	globalState := `(prefix "` + filepath.Join(policy.HomeDir, ".claude.json") + `")`
	if strings.Contains(profile, globalState) {
		t.Errorf("profile should not grant the global ~/.claude.json with CLAUDE_CONFIG_DIR set")
	}
}

func TestDarwinSandbox_Apply_CleanEnv(t *testing.T) {
	runtimeDir := t.TempDir()
	cmd := exec.Command("/usr/bin/echo", "hello")
	cmd.Env = []string{
		"PATH=/usr/bin",
		"HOME=/home/user",
		"SECRET_KEY=abc123",
		"AWS_SECRET=xyz",
		"TERM=xterm",
	}
	policy := Policy{
		Guards:   guards.DefaultGuardNames(),
		Network:  NetworkNone,
		CleanEnv: true,
	}

	s := &darwinSandbox{}
	res, err := s.Apply(cmd, policy, runtimeDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = res.Close() }()

	// Should keep essential vars but not secrets
	envMap := make(map[string]string)
	for _, e := range cmd.Env {
		parts := strings.SplitN(e, "=", 2)
		if len(parts) == 2 {
			envMap[parts[0]] = parts[1]
		}
	}

	if _, ok := envMap["PATH"]; !ok {
		t.Error("PATH should be preserved")
	}
	if _, ok := envMap["HOME"]; !ok {
		t.Error("HOME should be preserved")
	}
	if _, ok := envMap["TERM"]; !ok {
		t.Error("TERM should be preserved")
	}
	if _, ok := envMap["SECRET_KEY"]; ok {
		t.Error("SECRET_KEY should be filtered out")
	}
	if _, ok := envMap["AWS_SECRET"]; ok {
		t.Error("AWS_SECRET should be filtered out")
	}
}

func TestGenerateSeatbeltProfile_BroadSystemReads(t *testing.T) {
	policy := Policy{
		Guards:          guards.DefaultGuardNames(),
		Network:         NetworkNone,
		AllowSubprocess: true,
	}
	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The system-runtime guard now uses broad top-level subpaths.
	broadPaths := []string{
		`(subpath "/System")`,
		`(subpath "/Library")`,
		`(subpath "/nix")`,
		`(subpath "/Applications")`,
		`(subpath "/usr")`,
		`(subpath "/bin")`,
		`(subpath "/private")`,
		`(subpath "/dev")`,
		`(subpath "/tmp")`,
		`(subpath "/var")`,
	}
	for _, p := range broadPaths {
		if !strings.Contains(profile, p) {
			t.Errorf("profile should contain broad system read %s", p)
		}
	}

	// Old granular paths should NOT appear (they were replaced by broad reads).
	oldGranular := []string{
		`(subpath "/System/Library")`,
		`(subpath "/Library/Apple")`,
		`(subpath "/Library/Frameworks")`,
	}
	for _, p := range oldGranular {
		if strings.Contains(profile, p) {
			t.Errorf("profile should NOT contain old granular path %s (replaced by broad reads)", p)
		}
	}
}

// A Pi or Codex profile launch's Seatbelt profile grants the selected
// profile dir and not the default dir, Pi's ~/.pi parent or another
// profile's dir.
func TestSeatbeltProfile_PiAndCodexProfileDirsOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		module func() seatbelt.Module
		env    string
		work   string
		others []string
	}{
		"pi":    {modules.PiAgent, "PI_CODING_AGENT_DIR", "/Users/testuser/.pi-work", []string{"/Users/testuser/.pi", "/Users/testuser/.pi-personal"}},
		"codex": {modules.CodexAgent, "CODEX_HOME", "/Users/testuser/.codex-work", []string{"/Users/testuser/.codex", "/Users/testuser/.codex-personal"}},
	} {
		t.Run(name, func(t *testing.T) {
			policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", TempDir: "/tmp", HomeDir: "/Users/testuser"},
				[]string{tc.env + "=" + tc.work})
			policy.AgentModule = tc.module()

			profile, err := generateSeatbeltProfile(policy)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.Contains(profile, `(subpath "`+tc.work+`")`) {
				t.Errorf("profile should grant %s", tc.work)
			}
			for _, other := range tc.others {
				if strings.Contains(profile, `"`+other+`"`) {
					t.Errorf("profile grants %s", other)
				}
			}
		})
	}
}

func TestPlatformIsolationTier_ReturnsValidTier(t *testing.T) {
	info := PlatformIsolationTier(Policy{})
	if info.Tier != TierPrimary {
		t.Errorf("Tier = %v, want %v", info.Tier, TierPrimary)
	}
	if info.Backend != BackendSeatbelt {
		t.Errorf("Backend = %q, want %q", info.Backend, BackendSeatbelt)
	}
}

func TestSeatbeltProfile_AideControlAndMultiplexerCompilesSBPL(t *testing.T) {
	home := t.TempDir()
	clientDir := filepath.Join(home, ".local", "state", "herdr", "client")
	if err := os.MkdirAll(clientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy(Paths{
		ProjectRoot:  t.TempDir(),
		MainWorktree: t.TempDir(),
		RuntimeDir:   t.TempDir(),
		TempDir:      "/tmp",
		HomeDir:      home,
	}, nil)
	policy.ExtraWritable = []string{clientDir}
	policy.AllowedMultiplexers = []string{"tmux"}
	policy.MuxDenied = []string{"/var/run/custom-rex.sock"}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("generateSeatbeltProfile: %v", err)
	}
	if !strings.Contains(profile, "aide-control") || !strings.Contains(profile, "multiplexer") {
		t.Errorf("profile missing aide-control or multiplexer section")
	}
	if !strings.Contains(profile, "require-not") || !strings.Contains(profile, `(subpath "`+clientDir+`")`) {
		t.Errorf("profile missing bivouac herdr/client exemption:\n%s", profile)
	}
	if strings.Contains(profile, "/.local/share/aide") && strings.Contains(profile, `(allow file-read* file-write*`+"\n    "+`(subpath "`+filepath.Join(home, ".local/share/aide")) {
		t.Errorf("profile must not grant write to .local/share/aide")
	}

	assertSBPLCompiles(t, profile)
}

func assertSBPLCompiles(t *testing.T, profile string) {
	t.Helper()
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/usr/bin/true")
	if out, runErr := cmd.CombinedOutput(); runErr != nil {
		if strings.Contains(string(out), "unbound variable") || strings.Contains(string(out), "Backtrace") || (cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 65) {
			t.Fatalf("SBPL compile error: %v\n%s", runErr, out)
		}
	}
}

func TestSeatbeltProfile_LocalServicesAllowsBeforeMultiplexerAndAideControlDenies(t *testing.T) {
	set, err := capability.ResolveAll([]string{"local-services"}, capability.Builtins(), nil, nil)
	if err != nil {
		t.Fatalf("ResolveAll(local-services): %v", err)
	}
	sbCfg := &config.SandboxPolicy{}
	ApplyOverrides(&sbCfg, set.ToSandboxOverrides())
	if res := ValidateSandboxConfigDetailed(sbCfg); len(res.Errors) > 0 {
		t.Fatalf("ValidateSandboxConfigDetailed errors: %v", res.Errors)
	}
	home := t.TempDir()
	policy, _, err := PolicyFromConfig(sbCfg, Paths{
		ProjectRoot:  t.TempDir(),
		MainWorktree: t.TempDir(),
		RuntimeDir:   t.TempDir(),
		TempDir:      "/tmp",
		HomeDir:      home,
	})
	if err != nil {
		t.Fatalf("PolicyFromConfig: %v", err)
	}
	profile, err := generateSeatbeltProfile(*policy)
	if err != nil {
		t.Fatalf("generateSeatbeltProfile: %v", err)
	}

	wantAllows := []string{
		"(allow ipc-sysv-shm)",
		"(allow ipc-sysv-sem)",
		"(allow ipc-posix-shm*)",
		"(allow ipc-posix-sem*)",
		`(allow network-bind (local unix-socket (subpath "/private/tmp")))`,
		`(allow network-bind (local unix-socket (subpath "/private/var/folders")))`,
	}
	maxAllowIdx := -1
	for _, rule := range wantAllows {
		idx := strings.Index(profile, rule)
		if idx < 0 {
			t.Fatalf("profile missing %s:\n%s", rule, profile)
		}
		if idx > maxAllowIdx {
			maxAllowIdx = idx
		}
	}

	wantDeniesAfter := []string{
		`(deny network-bind (local unix-socket (subpath "` + filepath.Join(home, ".local/state/aide") + `")))`,
		`(deny network-bind (local unix-socket (prefix "/private/tmp/kitty")))`,
	}
	for _, rule := range wantDeniesAfter {
		idx := strings.Index(profile, rule)
		if idx < 0 {
			t.Fatalf("profile missing deny rule %s:\n%s", rule, profile)
		}
		if idx <= maxAllowIdx {
			t.Errorf("deny rule %s (idx=%d) must appear after local-services allow rules (maxAllowIdx=%d)", rule, idx, maxAllowIdx)
		}
	}

	assertSBPLCompiles(t, profile)
}

func TestDarwinSandbox_Apply_EnvDenyWithoutCleanEnv(t *testing.T) {
	runtimeDir := t.TempDir()
	cmd := exec.Command("/usr/bin/echo", "hello")
	cmd.Env = []string{
		"PATH=/usr/bin",
		"KEEP_VAR=yes",
		"DROP_PREFIX_ONE=secret",
		"EXPLICIT_VAR=from-profile",
	}
	policy := Policy{
		Guards:      guards.DefaultGuardNames(),
		Network:     NetworkNone,
		CleanEnv:    false,
		EnvDeny:     []string{"DROP_PREFIX_*", "EXPLICIT_*"},
		ExplicitEnv: []string{"EXPLICIT_VAR"},
	}

	s := &darwinSandbox{}
	res, err := s.Apply(cmd, policy, runtimeDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = res.Close() }()

	envMap := make(map[string]string)
	for _, e := range cmd.Env {
		k, v, _ := strings.Cut(e, "=")
		envMap[k] = v
	}
	if envMap["KEEP_VAR"] != "yes" {
		t.Errorf("KEEP_VAR missing: %v", cmd.Env)
	}
	if envMap["EXPLICIT_VAR"] != "from-profile" {
		t.Errorf("EXPLICIT_VAR missing: %v", cmd.Env)
	}
	if _, ok := envMap["DROP_PREFIX_ONE"]; ok {
		t.Errorf("DROP_PREFIX_ONE should have been stripped by EnvDeny: %v", cmd.Env)
	}
}

func TestSeatbeltProfile_SubtreeGlobMissingTargetCompiles(t *testing.T) {
	home := t.TempDir()
	policy := DefaultPolicy(Paths{
		ProjectRoot: t.TempDir(),
		RuntimeDir:  t.TempDir(),
		TempDir:     "/tmp",
		HomeDir:     home,
	}, nil)
	missingOut := filepath.Join(home, "uncreated", "out")
	missingRo := filepath.Join(home, "uncreated", "ro")
	policy.ExtraWritable = []string{missingOut + "/"}
	policy.ExtraReadable = []string{missingRo + "/**"}

	profile, err := generateSeatbeltProfile(policy)
	if err != nil {
		t.Fatalf("generateSeatbeltProfile: %v", err)
	}
	resolvedOut := filepath.Join(resolveSymlink(home), "uncreated", "out")
	resolvedRo := filepath.Join(resolveSymlink(home), "uncreated", "ro")
	if !strings.Contains(profile, `(subpath "`+resolvedOut+`")`) {
		t.Errorf("missing ResolveNearest subpath for %s:\n%s", resolvedOut, profile)
	}
	if !strings.Contains(profile, `(subpath "`+resolvedRo+`")`) {
		t.Errorf("missing ResolveNearest subpath for %s:\n%s", resolvedRo, profile)
	}

	assertSBPLCompiles(t, profile)
}

func TestGenerateSeatbeltProfile_FailsClosedOnUnquotableDenyTargets(t *testing.T) {
	t.Run("project-secrets newline .env fails closed", func(t *testing.T) {
		proj := t.TempDir()
		if err := os.WriteFile(filepath.Join(proj, ".env.\nevil"), []byte("SECRET=1"), 0o600); err != nil {
			t.Fatal(err)
		}
		pol := DefaultPolicy(Paths{
			ProjectRoot: proj,
			RuntimeDir:  t.TempDir(),
			TempDir:     "/tmp",
			HomeDir:     t.TempDir(),
		}, nil)
		if _, err := generateSeatbeltProfile(pol); err == nil {
			t.Fatal("generateSeatbeltProfile should fail closed when .env path contains newline")
		}
	})

	t.Run("project-secrets carriage return .envrc fails closed", func(t *testing.T) {
		proj := t.TempDir()
		badDir := filepath.Join(proj, "sub\rdir")
		if err := os.MkdirAll(badDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(badDir, ".envrc"), []byte("SECRET=1"), 0o600); err != nil {
			t.Fatal(err)
		}
		pol := DefaultPolicy(Paths{
			ProjectRoot: proj,
			RuntimeDir:  t.TempDir(),
			TempDir:     "/tmp",
			HomeDir:     t.TempDir(),
		}, nil)
		if _, err := generateSeatbeltProfile(pol); err == nil {
			t.Fatal("generateSeatbeltProfile should fail closed when .envrc path contains carriage return")
		}
	})

	t.Run("extra_denied with control chars fails closed", func(t *testing.T) {
		pol := DefaultPolicy(Paths{
			ProjectRoot: t.TempDir(),
			RuntimeDir:  t.TempDir(),
			TempDir:     "/tmp",
			HomeDir:     t.TempDir(),
		}, nil)
		pol.ExtraDenied = []string{"/tmp/bad\nsecret"}
		if _, err := generateSeatbeltProfile(pol); err == nil {
			t.Fatal("generateSeatbeltProfile should fail closed on extra_denied with newline")
		}
	})

	t.Run("never_allow with control chars via glob or literal fails closed", func(t *testing.T) {
		base := t.TempDir()
		if err := os.WriteFile(filepath.Join(base, "key\rfile"), []byte("SECRET"), 0o600); err != nil {
			t.Fatal(err)
		}
		pol := DefaultPolicy(Paths{
			ProjectRoot: t.TempDir(),
			RuntimeDir:  t.TempDir(),
			TempDir:     "/tmp",
			HomeDir:     t.TempDir(),
		}, nil)
		pol.NeverAllow = []string{filepath.Join(base, "key*")}
		if _, err := generateSeatbeltProfile(pol); err == nil {
			t.Fatal("generateSeatbeltProfile should fail closed when never_allow glob matches control-char path")
		}
	})

	t.Run("aide-control and aide-secrets with control chars in home fail closed", func(t *testing.T) {
		pol := DefaultPolicy(Paths{
			ProjectRoot: t.TempDir(),
			RuntimeDir:  t.TempDir(),
			TempDir:     "/tmp",
			HomeDir:     "/tmp/bad\nhome",
		}, nil)
		if _, err := generateSeatbeltProfile(pol); err == nil {
			t.Fatal("generateSeatbeltProfile should fail closed when aide-control path contains newline")
		}
	})
}
