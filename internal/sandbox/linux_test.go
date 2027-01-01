//go:build linux

package sandbox

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/modules"
)

// readPolicyFromExtraFiles reads and returns the policy JSON from
// cmd.ExtraFiles[0], which applyLandlock writes to a memfd instead of disk.
func readPolicyFromExtraFiles(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	if len(cmd.ExtraFiles) == 0 {
		t.Fatal("cmd.ExtraFiles is empty; expected memfd policy file at index 0")
	}
	data, err := io.ReadAll(cmd.ExtraFiles[0])
	if err != nil {
		t.Fatalf("reading policy from memfd ExtraFiles[0]: %v", err)
	}
	return string(data)
}

// TestWritePolicyToMemfd verifies that writePolicyToMemfd stores the payload in
// anonymous memory (not on the filesystem) and that the data round-trips
// correctly through the returned *os.File.
func TestWritePolicyToMemfd(t *testing.T) {
	payload := []byte(`{"ProjectRoot":"/tmp/project","Network":"outbound"}`)

	f, err := writePolicyToMemfd(payload)
	if err != nil {
		t.Fatalf("writePolicyToMemfd: %v", err)
	}
	defer func() { _ = f.Close() }()

	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("ReadAll from memfd: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("memfd round-trip: got %q, want %q", got, payload)
	}
}

func TestLinuxSandbox_NewSandbox_ReturnsLinux(t *testing.T) {
	s := NewSandbox()
	if s == nil {
		t.Fatal("NewSandbox() returned nil")
	}
	if _, ok := s.(*LinuxSandbox); !ok {
		t.Errorf("NewSandbox() returned %T, want *LinuxSandbox", s)
	}
}

func TestLinuxSandbox_LandlockAvailable(t *testing.T) {
	caps := DetectKernelCapabilities()
	t.Logf("Landlock available: %v (ABI %d)", caps.LandlockEnabled, caps.LandlockABI)
}

func TestLinuxSandbox_ApplyBwrap_BasicArgs(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "hello")
	policy := Policy{
		ProjectRoot:     "/tmp/project",
		RuntimeDir:      "/tmp/rt",
		TempDir:         "/tmp",
		Network:         NetworkOutbound,
		AllowSubprocess: true,
		CleanEnv:        false,
	}

	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}

	res, err := s.applyBwrap(cmd, policy, bwrapPath)
	if err != nil {
		t.Fatalf("applyBwrap error: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	if cmd.Path != bwrapPath {
		t.Errorf("cmd.Path = %q, want %q", cmd.Path, bwrapPath)
	}

	args := strings.Join(cmd.Args, " ")

	// Check writable bind (--bind-try to tolerate module-declared paths that may not exist yet)
	if !strings.Contains(args, "--bind-try /tmp/project /tmp/project") {
		t.Errorf("missing --bind-try for writable path in: %s", args)
	}

	// Check original command is after --
	if !strings.Contains(args, "-- /usr/bin/echo hello") {
		t.Errorf("original command not after -- in: %s", args)
	}
}

// TestLinuxSandbox_ApplyBwrap_MirrorsLinuxSystemReadable pins the fix for the
// fallback divergence: the Landlock backend grants every path in
// linuxSystemReadable, and the bwrap fallback must mirror them, otherwise
// TLS/NSS/passwd lookups would fail under bwrap with no equivalent failure
// under Landlock. /proc is excluded because bwrap mounts a fresh procfs via
// --proc, not --ro-bind.
func TestLinuxSandbox_ApplyBwrap_MirrorsLinuxSystemReadable(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo")
	policy := Policy{
		Network:         NetworkOutbound,
		AllowSubprocess: true,
	}

	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}
	if res, err := s.applyBwrap(cmd, policy, bwrapPath); err != nil {
		t.Fatalf("applyBwrap error: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	args := strings.Join(cmd.Args, " ")
	for _, p := range linuxSystemReadable {
		if p == "/proc" {
			continue
		}
		want := "--ro-bind-try " + p + " " + p
		if !strings.Contains(args, want) {
			t.Errorf("bwrap fallback omits %q from system readables; missing %q in: %s", p, want, args)
		}
	}
	for _, want := range []string{"--proc /proc", "--dev /dev", "--tmpfs /tmp", "--ro-bind-try /run/systemd/resolve /run/systemd/resolve"} {
		if !strings.Contains(args, want) {
			t.Errorf("bwrap mount-point flag %q missing in: %s", want, args)
		}
	}
	if strings.Contains(args, "--bind-try /run /run") {
		t.Errorf("bwrap fallback must NOT bind-mount blanket /run: %s", args)
	}
	if !strings.Contains(args, "--tmpfs /dev/shm") {
		t.Errorf("bwrap fallback omits writable system mount --tmpfs /dev/shm; args: %s", args)
	}
}

// TestLinuxSandbox_ApplyBwrap_MasksDeniedFileWithDevNull pins the Greptile
// P2 fix: a denied file (not directory) must be shadowed with /dev/null so
// the parent directory's --ro-bind-try mount cannot expose the file. The
// previous code only emitted --tmpfs for denied directories and the misleading
// comment claimed "for files, the parent dir restriction handles it" — which
// is only true when the parent is also denied, which extra_denied entries
// pointing at single files typically are not.
func TestLinuxSandbox_ApplyBwrap_MasksDeniedFileWithDevNull(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo")

	tmp := t.TempDir()
	secretFile := filepath.Join(tmp, "secret")
	if err := os.WriteFile(secretFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("setup secret file: %v", err)
	}
	secretDir := filepath.Join(tmp, "secret-dir")
	if err := os.Mkdir(secretDir, 0o700); err != nil {
		t.Fatalf("setup secret dir: %v", err)
	}

	policy := Policy{
		Network:         NetworkOutbound,
		AllowSubprocess: true,
		ExtraDenied:     []string{secretFile, secretDir},
	}

	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}
	if res, err := s.applyBwrap(cmd, policy, bwrapPath); err != nil {
		t.Fatalf("applyBwrap error: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	args := strings.Join(cmd.Args, " ")
	wantFile := "--ro-bind /dev/null " + secretFile
	if !strings.Contains(args, wantFile) {
		t.Errorf("denied file must be masked with /dev/null overlay; missing %q in: %s", wantFile, args)
	}
	wantDir := "--tmpfs " + secretDir
	if !strings.Contains(args, wantDir) {
		t.Errorf("denied directory must be masked with --tmpfs; missing %q in: %s", wantDir, args)
	}
}

// TestLinuxSandbox_ApplyBwrap_RootReadOnlyAndDeniedDirsNotWritable pins the
// isolation fix for bwrap-created parent directories: bwrap auto-creates
// missing destination parents as owner-writable dirs in the tmpfs root, so a
// sandboxed process could CREATE private files beside a granted bind (e.g.
// ~/.pi/agent/auth.json beside the launcher's ro-bind). The root must be
// remounted read-only after every mount op, and denied-dir overlays must be
// non-writable too — submounts keep their own permissions.
func TestLinuxSandbox_ApplyBwrap_RootReadOnlyAndDeniedDirsNotWritable(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo")

	tmp := t.TempDir()
	secretDir := filepath.Join(tmp, "secret-dir")
	if err := os.Mkdir(secretDir, 0o700); err != nil {
		t.Fatalf("setup secret dir: %v", err)
	}

	policy := Policy{
		ProjectRoot:     "/tmp/project",
		Network:         NetworkOutbound,
		AllowSubprocess: true,
		ExtraDenied:     []string{secretDir},
	}

	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}
	if res, err := s.applyBwrap(cmd, policy, bwrapPath); err != nil {
		t.Fatalf("applyBwrap error: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	args := strings.Join(cmd.Args, " ")

	// Denied dirs must be read-only (0555) tmpfs overlays, not just empty ones.
	wantDeny := "--perms 0555 --tmpfs " + secretDir
	if !strings.Contains(args, wantDeny) {
		t.Errorf("denied dir overlay must be non-writable; missing %q in: %s", wantDeny, args)
	}

	// The sandbox root must be remounted read-only after all mount ops.
	wantRoot := "--remount-ro /"
	if !strings.Contains(args, wantRoot) {
		t.Fatalf("missing %q in: %s", wantRoot, args)
	}
	if strings.Index(args, "--remount-ro /") < strings.LastIndex(args, "--tmpfs") {
		t.Errorf("--remount-ro must come after every --tmpfs op: %s", args)
	}
	if strings.Index(args, "--remount-ro /") < strings.LastIndex(args, "--bind-try") {
		t.Errorf("--remount-ro must come after every --bind-try op: %s", args)
	}

	// Writable binds are submounts and must keep their own permissions.
	if !strings.Contains(args, "--bind-try /tmp/project /tmp/project") {
		t.Errorf("missing writable bind in: %s", args)
	}
}

func TestLinuxSandbox_ApplyBwrap_NetworkNone(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo")
	policy := Policy{
		Network:         NetworkNone,
		AllowSubprocess: true,
	}

	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}

	res, err := s.applyBwrap(cmd, policy, bwrapPath)
	if err != nil {
		t.Fatalf("applyBwrap error: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	args := strings.Join(cmd.Args, " ")
	if !strings.Contains(args, "--unshare-net") {
		t.Errorf("expected --unshare-net for NetworkNone, got: %s", args)
	}
}

func TestLinuxSandbox_ApplyBwrap_NoSubprocess(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo")
	policy := Policy{
		AllowSubprocess: false,
		Network:         NetworkOutbound,
	}

	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}

	res, err := s.applyBwrap(cmd, policy, bwrapPath)
	if err != nil {
		t.Fatalf("applyBwrap error: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	args := strings.Join(cmd.Args, " ")
	// Subprocess enforcement is via seccomp (--seccomp <fd>), not --unshare-pid.
	if strings.Contains(args, "--unshare-pid") {
		t.Errorf("--unshare-pid should not be present (seccomp is the enforcement mechanism), got: %s", args)
	}
	if !strings.Contains(args, "--seccomp") {
		t.Errorf("expected --seccomp when AllowSubprocess=false, got: %s", args)
	}
}

func TestLinuxSandbox_ApplyBwrap_CleanEnv(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo")
	cmd.Env = []string{
		"PATH=/usr/bin",
		"HOME=/root",
		"SECRET_KEY=leaked",
		"TERM=xterm",
	}
	policy := Policy{
		CleanEnv:        true,
		Network:         NetworkOutbound,
		AllowSubprocess: true,
	}

	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}

	res, err := s.applyBwrap(cmd, policy, bwrapPath)
	if err != nil {
		t.Fatalf("applyBwrap error: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	for _, e := range cmd.Env {
		if strings.HasPrefix(e, "SECRET_KEY=") {
			t.Errorf("SECRET_KEY should have been filtered out, got: %s", e)
		}
	}

	found := false
	for _, e := range cmd.Env {
		if strings.HasPrefix(e, "PATH=") {
			found = true
		}
	}
	if !found {
		t.Error("PATH should be kept in clean env")
	}
}

func TestLinuxSandbox_Apply_FallsBackGracefully(t *testing.T) {
	// When neither Landlock nor bwrap is available, Apply should not error
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "test")
	runtimeDir := t.TempDir()
	policy := DefaultPolicy(Paths{ProjectRoot: "/tmp/proj", RuntimeDir: runtimeDir, TempDir: "/tmp"}, nil)

	// This test exercises the full Apply path.
	// On systems with bwrap (our devcontainer), it will use bwrap.
	// On systems with Landlock, it will use Landlock.
	// Either way, it should not error.
	res, err := s.Apply(cmd, policy, runtimeDir)
	if err != nil {
		t.Fatalf("Apply should not error: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })
}

// TestApplyLandlock_NoSubprocess_NoCLONE_NEWPID pins that applyLandlock no
// longer sets SysProcAttr.Cloneflags to CLONE_NEWPID. The flag was dead code
// (syscall.Exec ignores SysProcAttr); real PID namespace isolation is now done
// inside RunSandboxApply via forkExecInPIDNamespace, which calls ForkExec with
// CLONE_NEWPID after Landlock is applied in the child.
func TestApplyLandlock_NoSubprocess_NoCLONE_NEWPID(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "hi")
	runtimeDir := t.TempDir()
	policy := Policy{
		ProjectRoot:     runtimeDir,
		RuntimeDir:      runtimeDir,
		Network:         NetworkOutbound,
		AllowSubprocess: false,
	}

	if res, err := s.applyLandlock(cmd, policy, runtimeDir); err != nil {
		t.Fatalf("applyLandlock: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	if cmd.SysProcAttr != nil && (cmd.SysProcAttr.Cloneflags&syscall.CLONE_NEWPID) != 0 {
		t.Errorf("applyLandlock must not set CLONE_NEWPID on SysProcAttr (syscall.Exec ignores it; PID namespace is created by forkExecInPIDNamespace inside RunSandboxApply)")
	}
}

// TestRunSandboxExec_MissingAgent_ReturnsError confirms RunSandboxExec fails
// cleanly when given a non-existent agent binary rather than panicking or
// silently succeeding.
func TestRunSandboxExec_MissingAgent_ReturnsError(t *testing.T) {
	err := RunSandboxExec("/nonexistent/agent-binary", []string{"agent-binary"})
	if err == nil {
		t.Fatal("RunSandboxExec with nonexistent binary should return error")
	}
}

func TestRunSandboxExec_EmptyArgs_ReturnsError(t *testing.T) {
	err := RunSandboxExec("/some/path", nil)
	if err == nil {
		t.Fatal("RunSandboxExec with empty argv should return error")
	}
}

func TestRunSandboxExec_EmptyPath_ReturnsError(t *testing.T) {
	err := RunSandboxExec("", []string{"agent"})
	if err == nil {
		t.Fatal("RunSandboxExec with empty agentPath should return error")
	}
}

// TestAppendMissingPaths_DoesNotAliasReadable pins the defensive-copy
// contract: callers must be able to keep using the slice they passed as
// `readable` without worrying that appendMissingPaths might extend or
// mutate it through a shared backing array. Today every caller passes a
// cap==len slice (from sortedKeys), so the bug would never trigger; the
// regression target is a caller that grows their slice past current len.
func TestAppendMissingPaths_DoesNotAliasReadable(t *testing.T) {
	// Build a readable slice with spare capacity so any aliasing would be
	// observable: appending into result would silently overwrite slot 1.
	readable := make([]string, 1, 4)
	readable[0] = "/usr"
	beforeCap := cap(readable)

	got := appendMissingPaths(readable, nil, []string{"/etc", "/var"})

	if got[0] != "/usr" || len(got) != 3 || got[1] != "/etc" || got[2] != "/var" {
		t.Fatalf("appendMissingPaths returned unexpected slice: %v", got)
	}
	if len(readable) != 1 || readable[0] != "/usr" || cap(readable) != beforeCap {
		t.Errorf("appendMissingPaths mutated the original readable slice: %v (cap=%d, want cap=%d)",
			readable, cap(readable), beforeCap)
	}
	// Mutating got must not leak into readable.
	got[0] = "/mutated"
	if readable[0] != "/usr" {
		t.Errorf("got and readable share backing array: readable[0] = %q after got[0] mutation", readable[0])
	}
}

// TestBuildPhase2ExecArgs_PreservesOriginalArgv0 pins the Greptile P2 fix:
// the resolved absolute agentPath must occupy slot 3 (so syscall.Exec inside
// RunSandboxExec loads the right binary), but the agent's original argv[0]
// (the name as the user invoked it) must be preserved at slot 4 so the
// exec'd agent sees the same argv[0] under AllowSubprocess=false as it
// does under AllowSubprocess=true. Previously the slice was
// ["aide", "__sandbox-apply", "--", agentPath, agentCmd[1:]...] — the
// original argv[0] was dropped and the resolved path leaked into argv[0].
func TestBuildPhase2ExecArgs_PreservesOriginalArgv0(t *testing.T) {
	agentPath := "/usr/local/bin/claude"
	agentCmd := []string{"claude", "--print", "hello"}

	got := buildPhase2ExecArgs(agentPath, agentCmd)

	want := []string{"aide", "__sandbox-apply", "--", "/usr/local/bin/claude", "claude", "--print", "hello"}
	if len(got) != len(want) {
		t.Fatalf("buildPhase2ExecArgs len = %d, want %d; got %v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("buildPhase2ExecArgs[%d] = %q, want %q (full: %v)", i, got[i], w, got)
		}
	}
	if got[3] == got[4] && agentPath != agentCmd[0] {
		t.Errorf("resolved path leaked into argv[0]: slot 3 = slot 4 = %q (must differ when name != path)", got[3])
	}
}

func TestLandlock_PortFiltering_RewritesCmd(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "hello")
	policy := Policy{
		ProjectRoot:     "/tmp/project",
		RuntimeDir:      "/tmp/rt",
		TempDir:         "/tmp",
		Network:         NetworkOutbound,
		AllowPorts:      []int{443},
		AllowSubprocess: true,
	}

	runtimeDir := t.TempDir()
	res, err := s.applyLandlock(cmd, policy, runtimeDir)
	if err != nil {
		t.Fatalf("applyLandlock error: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	policyJSON := readPolicyFromExtraFiles(t, cmd)

	if !strings.Contains(policyJSON, `"AllowPorts":[443]`) {
		t.Errorf("policy JSON should contain AllowPorts=[443], got: %s", policyJSON)
	}

	args := strings.Join(cmd.Args, " ")
	if !strings.Contains(args, "__sandbox-apply") {
		t.Errorf("expected __sandbox-apply in args, got: %s", args)
	}
	if !strings.Contains(args, "--policy-fd=") {
		t.Errorf("expected --policy-fd= in args, got: %s", args)
	}
}

func TestLandlock_PortFiltering_DenyPorts(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "hello")
	policy := Policy{
		ProjectRoot:     "/tmp/project",
		RuntimeDir:      "/tmp/rt",
		TempDir:         "/tmp",
		Network:         NetworkOutbound,
		DenyPorts:       []int{22, 25},
		AllowSubprocess: true,
	}

	runtimeDir := t.TempDir()
	res, err := s.applyLandlock(cmd, policy, runtimeDir)
	if err != nil {
		t.Fatalf("applyLandlock error: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	policyJSON := readPolicyFromExtraFiles(t, cmd)
	if !strings.Contains(policyJSON, `"DenyPorts":[22,25]`) {
		t.Errorf("policy JSON should contain DenyPorts=[22,25], got: %s", policyJSON)
	}
}

func TestBwrap_PortFiltering_Warning(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "hello")
	policy := Policy{
		ProjectRoot:     "/tmp/project",
		RuntimeDir:      "/tmp/rt",
		TempDir:         "/tmp",
		Network:         NetworkOutbound,
		AllowPorts:      []int{443},
		AllowSubprocess: true,
	}

	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}

	// Redirect os.Stderr to capture the always-on warning.
	r, w, _ := os.Pipe()
	origStderr := os.Stderr
	os.Stderr = w

	var res ApplyResult
	res, err = s.applyBwrap(cmd, policy, bwrapPath)

	_ = w.Close()
	os.Stderr = origStderr

	var stderrBuf bytes.Buffer
	_, _ = stderrBuf.ReadFrom(r)

	if err != nil {
		t.Fatalf("applyBwrap error: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	stderrOutput := stderrBuf.String()
	if !strings.Contains(stderrOutput, "Port-level filtering not supported by bwrap") {
		t.Errorf("expected warning about port filtering on stderr, got: %q", stderrOutput)
	}

	// Verify execution still proceeds (cmd.Path should be bwrap)
	if cmd.Path != bwrapPath {
		t.Errorf("cmd.Path = %q, want %q (execution should proceed despite warning)", cmd.Path, bwrapPath)
	}
}

// TestGenerateProfile_ContainsHeaderLines verifies the isolation tier/backend header is present in the generated profile.
func TestGenerateProfile_ContainsHeaderLines(t *testing.T) {
	s := &LinuxSandbox{}
	runtimeDir := t.TempDir()
	policy := Policy{
		ProjectRoot:     runtimeDir,
		RuntimeDir:      runtimeDir,
		TempDir:         "/tmp",
		Network:         NetworkOutbound,
		AllowPorts:      []int{443, 80},
		AllowSubprocess: true,
		Guards:          []string{},
	}

	profile, err := s.GenerateProfile(policy)
	if err != nil {
		t.Fatalf("GenerateProfile error: %v", err)
	}

	requiredLines := []string{
		"# Tier:", "# Backend:", "# Port filtering:",
		"## Writable paths", "## Network:",
	}
	for _, line := range requiredLines {
		if !strings.Contains(profile, line) {
			t.Errorf("GenerateProfile missing %q in:\n%s", line, profile)
		}
	}
}

// TestGenerateProfile_IncludesSystemPaths verifies that GenerateProfile uses
// linuxLandlockGrantedPaths rather than linuxGrantedPaths, so the profile
// includes the system-path bootstrap entries that Landlock actually enforces
// (/usr, /proc, /dev, etc.). Previously it used linuxGrantedPaths which
// returned only guard-derived paths, making "aide sandbox show" omit the
// majority of the allow-list.
func TestGenerateProfile_IncludesSystemPaths(t *testing.T) {
	s := &LinuxSandbox{}
	runtimeDir := t.TempDir()
	policy := Policy{
		ProjectRoot:     runtimeDir,
		RuntimeDir:      runtimeDir,
		TempDir:         "/tmp",
		Network:         NetworkOutbound,
		AllowSubprocess: true,
		Guards:          []string{},
	}

	profile, err := s.GenerateProfile(policy)
	if err != nil {
		t.Fatalf("GenerateProfile error: %v", err)
	}

	// /usr is always present in linuxSystemReadable and exists on every Linux
	// host; if it's missing from the profile, GenerateProfile is using the
	// incomplete linuxGrantedPaths instead of linuxLandlockGrantedPaths.
	if !strings.Contains(profile, "/usr") {
		t.Errorf("GenerateProfile omits /usr — profile is incomplete; system paths are missing:\n%s", profile)
	}
}

// TestApply_Unavailable_DoesNotMutateCmd verifies that when no sandbox is available,
// Apply returns nil, does not mutate cmd, and LastTier().Tier == "unavailable".
func TestApply_Unavailable_DoesNotMutateCmd(t *testing.T) {
	caps := DetectKernelCapabilities()
	if caps.LandlockEnabled || caps.BwrapAvailable {
		t.Skip("skipping: sandbox backends available on this host; cannot reach unavailable path")
	}

	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "hi")
	originalPath := cmd.Path
	originalArgs := strings.Join(cmd.Args, " ")
	runtimeDir := t.TempDir()

	policy := Policy{
		ProjectRoot: runtimeDir,
		RuntimeDir:  runtimeDir,
		Network:     NetworkOutbound,
	}

	res, err := s.Apply(cmd, policy, runtimeDir)

	// Assert
	if err != nil {
		t.Errorf("Apply returned unexpected error: %v", err)
	}
	_ = res.Close()
	if cmd.Path != originalPath {
		t.Errorf("cmd.Path mutated: got %q, want %q", cmd.Path, originalPath)
	}
	if strings.Join(cmd.Args, " ") != originalArgs {
		t.Errorf("cmd.Args mutated: got %q, want %q", strings.Join(cmd.Args, " "), originalArgs)
	}
	if s.lastTier == nil || s.lastTier.Tier != TierUnavailable {
		t.Errorf("lastTier = %v, want unavailable", s.lastTier)
	}
}

// TestApply_LandlockDegradedNetworkNone_PrefersBwrap is an integration regression
// guard for the P1 reported on PR #2 (Greptile): on hosts with Landlock present
// but ABI < 4 AND bubblewrap installed, a policy of `network: none` must NOT
// hard-error out of Apply. The tier resolver picks bwrap (which can enforce
// network=none via --unshare-net) and Apply must honour that selection.
//
// Skips unless the host shape actually matches (Landlock ABI < 4 + bwrap on
// PATH). Real exercise happens on CI's ubuntu-22.04 matrix entry.
func TestApply_LandlockDegradedNetworkNone_PrefersBwrap(t *testing.T) {
	caps := DetectKernelCapabilities()
	if !caps.LandlockEnabled || caps.LandlockABI >= 4 || !caps.BwrapAvailable {
		t.Skipf("skipping: requires Landlock ABI < 4 + bwrap on PATH; got landlock=%v abi=%d bwrap=%v",
			caps.LandlockEnabled, caps.LandlockABI, caps.BwrapAvailable)
	}
	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skipf("skipping: bwrap not on PATH: %v", err)
	}

	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "hi")
	runtimeDir := t.TempDir()
	policy := Policy{
		ProjectRoot: runtimeDir,
		RuntimeDir:  runtimeDir,
		Network:     NetworkNone,
	}

	if res, applyErr := s.Apply(cmd, policy, runtimeDir); applyErr != nil {
		t.Fatalf("Apply returned error: %v (regression: degraded Landlock + bwrap-supported policy must fall back, not error)", applyErr)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}
	tier := s.lastTier
	if tier == nil || tier.Backend != BackendBwrap {
		t.Fatalf("lastTier = %+v, want Backend=%q", tier, BackendBwrap)
	}
	if cmd.Path != bwrapPath {
		t.Errorf("cmd.Path = %q, want %q (Apply did not dispatch to bwrap)", cmd.Path, bwrapPath)
	}
}

// TestApply_BwrapWithPortRules_DegradedTier verifies that when bwrap is the fallback
// and port rules are configured, the tier is degraded with PortFiltering=degraded.
func TestApply_BwrapWithPortRules_DegradedTier(t *testing.T) {
	caps := KernelCapabilities{LandlockEnabled: false, BwrapAvailable: true}
	policy := Policy{AllowPorts: []int{443}}
	tier := ComputeIsolationTier(caps, policy)

	if tier.Tier != TierDegraded {
		t.Errorf("Tier = %q, want degraded", tier.Tier)
	}
	if tier.PortFiltering != PortFilteringDegraded {
		t.Errorf("PortFiltering = %q, want degraded", tier.PortFiltering)
	}
	if !strings.Contains(tier.Reason, "bwrap fallback") {
		t.Errorf("Reason %q should mention bwrap fallback", tier.Reason)
	}
}

// TestApply_PolicyJSON_UsesGrantedPathSet verifies Apply writes a policy JSON whose
// path fields are driven by DeriveGrantedPathSet (no coarse $HOME).
func TestApply_PolicyJSON_UsesGrantedPathSet(t *testing.T) {
	runtimeDir := t.TempDir()
	projectRoot := t.TempDir()

	policy := Policy{
		ProjectRoot:     projectRoot,
		RuntimeDir:      runtimeDir,
		TempDir:         "/tmp",
		Network:         NetworkOutbound,
		AllowSubprocess: true,
		Guards:          []string{}, // empty — no guard paths
	}

	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "hi")

	if res, err := s.applyLandlock(cmd, policy, runtimeDir); err != nil {
		t.Fatalf("applyLandlock error: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	content := readPolicyFromExtraFiles(t, cmd)

	if !strings.Contains(content, projectRoot) {
		t.Errorf("policy JSON should contain ProjectRoot %q, got: %s", projectRoot, content)
	}

	// Home directory should NOT be present as a plain writable path
	// (it was only added before as a coarse allow; GrantedPathSet replaces this).
	home, _ := os.UserHomeDir()
	if strings.Contains(content, `"`+home+`"`) {
		t.Errorf("policy JSON must not contain plain $HOME %q as writable; use guard-derived paths instead", home)
	}
}

// TestRunSandboxApply_InvalidPort_ReturnsError verifies port validation rejects out-of-range values.
func TestRunSandboxApply_InvalidPort_ReturnsError(t *testing.T) {
	if err := ValidatePortRange([]int{99999}); err == nil {
		t.Error("expected error for port 99999")
	}
}

func TestShouldGateNetwork(t *testing.T) {
	tests := []struct {
		name       string
		mode       NetworkMode
		portPolicy PortPolicyEffective
		want       bool
	}{
		{
			name:       "none mode always gates (deny all TCP)",
			mode:       NetworkNone,
			portPolicy: PortPolicyEffective{Mode: "unrestricted"},
			want:       true,
		},
		{
			name:       "unrestricted mode never gates",
			mode:       NetworkUnrestricted,
			portPolicy: PortPolicyEffective{Mode: "unrestricted"},
			want:       false,
		},
		{
			name:       "unrestricted mode never gates even with stale port rules",
			mode:       NetworkUnrestricted,
			portPolicy: PortPolicyEffective{Mode: "allow_only", AllowSet: []uint16{443}},
			want:       false,
		},
		{
			name:       "outbound with no port rules does not gate (regression: fixes silent TCP block)",
			mode:       NetworkOutbound,
			portPolicy: PortPolicyEffective{Mode: "unrestricted"},
			want:       false,
		},
		{
			name:       "outbound with allow ports gates and applies allow-set",
			mode:       NetworkOutbound,
			portPolicy: PortPolicyEffective{Mode: "allow_only", AllowSet: []uint16{443, 53}},
			want:       true,
		},
		{
			name:       "outbound with deny-derived allow set still gates",
			mode:       NetworkOutbound,
			portPolicy: PortPolicyEffective{Mode: "deny_complement", AllowSet: []uint16{80, 443}},
			want:       true,
		},
		{
			name:       "outbound with allow_intersect_deny empty set gates (no ports allowed)",
			mode:       NetworkOutbound,
			portPolicy: PortPolicyEffective{Mode: "allow_intersect_deny"},
			want:       true,
		},
		{
			// Regression: DenyPorts covering 1-65535 → Mode=deny_complement,
			// AllowSet empty. Previous len(AllowSet) gate let everything
			// through; the user-expressed "block all ports" intent must
			// produce "no outbound TCP" instead.
			name:       "outbound with deny-all-ports gates (deny_complement, empty AllowSet)",
			mode:       NetworkOutbound,
			portPolicy: PortPolicyEffective{Mode: "deny_complement"},
			want:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := shouldGateNetwork(tt.mode, tt.portPolicy)
			if got != tt.want {
				t.Errorf("shouldGateNetwork(%q, %+v) = %v, want %v", tt.mode, tt.portPolicy, got, tt.want)
			}
		})
	}
}

func TestFilterEnv(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		"HOME=/home/user",
		"SECRET_API_KEY=sk-123",
		"TERM=xterm-256color",
		"ANTHROPIC_API_KEY=sk-ant-123",
		"XDG_CONFIG_HOME=/home/user/.config",
	}

	filtered := filterEnv(env, Policy{})

	kept := make(map[string]bool)
	for _, e := range filtered {
		key := strings.SplitN(e, "=", 2)[0]
		kept[key] = true
	}

	if !kept["PATH"] {
		t.Error("PATH should be kept")
	}
	if !kept["HOME"] {
		t.Error("HOME should be kept")
	}
	if !kept["TERM"] {
		t.Error("TERM should be kept")
	}
	if !kept["XDG_CONFIG_HOME"] {
		t.Error("XDG_CONFIG_HOME should be kept")
	}
	if kept["SECRET_API_KEY"] {
		t.Error("SECRET_API_KEY should be filtered out")
	}
	if kept["ANTHROPIC_API_KEY"] {
		t.Error("ANTHROPIC_API_KEY should be filtered out")
	}
}

// fakeEnvProviderModule lets the test assert filterEnv preserves the keys an
// AgentModule declares via the seatbelt.EnvProvider interface, without
// depending on a specific real module's key surface.
type fakeEnvProviderModule struct {
	name string
	keys []string
}

func (f *fakeEnvProviderModule) Name() string { return f.name }

func (f *fakeEnvProviderModule) Rules(_ *seatbelt.Context) seatbelt.GuardResult {
	return seatbelt.GuardResult{}
}

func (f *fakeEnvProviderModule) AgentEnv(_ *seatbelt.Context) map[string]string {
	out := make(map[string]string, len(f.keys))
	for _, k := range f.keys {
		out[k] = "value-set-by-module"
	}
	return out
}

func TestFilterEnv_PreservesAgentModuleEnvKeys(t *testing.T) {
	policy := Policy{
		AgentModule: &fakeEnvProviderModule{
			name: "fake-agent",
			keys: []string{"CLAUDE_CONFIG_DIR", "FAKE_AGENT_STATE"},
		},
	}
	env := []string{
		"PATH=/usr/bin",
		"CLAUDE_CONFIG_DIR=/run/aide-1234/claude",
		"FAKE_AGENT_STATE=/run/aide-1234/fake",
		"SECRET_API_KEY=sk-123",
	}

	filtered := filterEnv(env, policy)

	got := make(map[string]string)
	for _, e := range filtered {
		k, v, _ := strings.Cut(e, "=")
		got[k] = v
	}

	if got["CLAUDE_CONFIG_DIR"] != "/run/aide-1234/claude" {
		t.Errorf("CLAUDE_CONFIG_DIR should survive CleanEnv strip when AgentModule injects it; got %q", got["CLAUDE_CONFIG_DIR"])
	}
	if got["FAKE_AGENT_STATE"] != "/run/aide-1234/fake" {
		t.Errorf("FAKE_AGENT_STATE should survive CleanEnv strip when AgentModule injects it; got %q", got["FAKE_AGENT_STATE"])
	}
	if _, present := got["SECRET_API_KEY"]; present {
		t.Errorf("SECRET_API_KEY should still be stripped; got %q", got["SECRET_API_KEY"])
	}
}

// nonEnvProviderModule covers the path where the AgentModule does not
// implement seatbelt.EnvProvider — filterEnv must fall back to the bare
// essentials list and not panic on the type assertion.
type nonEnvProviderModule struct{}

func (n *nonEnvProviderModule) Name() string { return "non-env" }
func (n *nonEnvProviderModule) Rules(_ *seatbelt.Context) seatbelt.GuardResult {
	return seatbelt.GuardResult{}
}

// recordingAgentModule captures the seatbelt.Context handed to Rules so
// tests can assert that policyToJSON threads homeDir correctly to the
// AgentModule (rather than silently passing "").
type recordingAgentModule struct {
	gotContext *seatbelt.Context
	writable   []string
}

func (r *recordingAgentModule) Name() string { return "recording-agent" }
func (r *recordingAgentModule) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	r.gotContext = ctx
	return seatbelt.GuardResult{Writable: r.writable}
}

// TestPolicyToJSON_AgentModule_ThreadsHomeDir pins the contract that policyToJSON
// resolves $HOME and passes it through to AgentModule.Rules. Previously the
// os.UserHomeDir() error was silently discarded; the recording module now
// asserts the context it actually received.
func TestPolicyToJSON_AgentModule_ThreadsHomeDir(t *testing.T) {
	wantHome, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("os.UserHomeDir not available: %v", err)
	}
	mod := &recordingAgentModule{writable: []string{"/agent/state"}}
	policy := Policy{AgentModule: mod, HomeDir: wantHome}

	got, err := policyToJSON(policy)
	if err != nil {
		t.Fatalf("policyToJSON returned error: %v", err)
	}

	if mod.gotContext == nil {
		t.Fatal("AgentModule.Rules was not called")
	}
	if mod.gotContext.HomeDir != wantHome {
		t.Errorf("AgentModule received HomeDir=%q, want %q", mod.gotContext.HomeDir, wantHome)
	}
	if len(got.AgentWritable) != 1 || got.AgentWritable[0] != "/agent/state" {
		t.Errorf("AgentWritable = %v, want [/agent/state]", got.AgentWritable)
	}
}

// TestPolicyToJSON_NoAgentModule_NoError verifies the AgentModule==nil
// short-circuit returns cleanly without touching os.UserHomeDir.
func TestPolicyToJSON_NoAgentModule_NoError(t *testing.T) {
	policy := Policy{
		ProjectRoot: "/tmp/proj",
		RuntimeDir:  "/tmp/rt",
		Network:     NetworkOutbound,
	}
	got, err := policyToJSON(policy)
	if err != nil {
		t.Fatalf("policyToJSON returned error: %v", err)
	}
	if got.AgentWritable != nil {
		t.Errorf("AgentWritable = %v, want nil", got.AgentWritable)
	}
	if got.ProjectRoot != "/tmp/proj" {
		t.Errorf("ProjectRoot = %q, want /tmp/proj", got.ProjectRoot)
	}
}

// TestPolicyToJSON_EnvRoundtrip verifies that policy.Env is preserved through
// policyToJSON → policyFromJSON so guard env-var lookups (KUBECONFIG,
// AWS_CONFIG_FILE, etc.) in the re-exec child match the parent evaluation.
func TestPolicyToJSON_EnvRoundtrip(t *testing.T) {
	env := []string{
		"KUBECONFIG=/opt/kube/config",
		"AWS_CONFIG_FILE=/opt/aws/config",
		"PATH=/usr/bin",
	}
	policy := Policy{
		ProjectRoot: "/tmp/proj",
		Env:         env,
	}

	j, err := policyToJSON(policy)
	if err != nil {
		t.Fatalf("policyToJSON: %v", err)
	}
	if len(j.Env) != len(env) {
		t.Fatalf("Env length after policyToJSON: got %d, want %d", len(j.Env), len(env))
	}

	restored := policyFromJSON(j)
	if len(restored.Env) != len(env) {
		t.Fatalf("Env length after policyFromJSON: got %d, want %d", len(restored.Env), len(env))
	}
	for i, e := range env {
		if restored.Env[i] != e {
			t.Errorf("Env[%d]: got %q, want %q", i, restored.Env[i], e)
		}
	}
}

func TestFilterEnv_AgentModuleWithoutEnvProvider(t *testing.T) {
	policy := Policy{AgentModule: &nonEnvProviderModule{}}
	env := []string{
		"PATH=/usr/bin",
		"CLAUDE_CONFIG_DIR=/should/be/stripped",
	}

	filtered := filterEnv(env, policy)

	for _, e := range filtered {
		if strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
			t.Errorf("CLAUDE_CONFIG_DIR must not be preserved when no EnvProvider is in play: %s", e)
		}
	}
}

// TestLinuxLandlockGrantedPaths_DenyWinsForSymlinkedSystemPath verifies that
// linuxLandlockGrantedPaths uses symlink-resolved paths for system entries so
// that deny-wins works correctly on merged-usr Linux (where /bin → /usr/bin).
// If a symlink target is denied, the unresolved name must also be excluded.
func TestLinuxLandlockGrantedPaths_DenyWinsForSymlinkedSystemPath(t *testing.T) {
	// Arrange: create a directory that will act as the "real" system path, and
	// a symlink pointing to it (simulating the merged-usr /bin → /usr/bin pattern).
	realDir := t.TempDir()
	symlinkDir := t.TempDir() + "/symlink-bin"
	if err := os.Symlink(realDir, symlinkDir); err != nil {
		t.Skip("cannot create symlink:", err)
	}
	// Deny the real (resolved) target. linuxLandlockGrantedPaths should resolve
	// the symlink before checking deny-wins, so the symlink itself is also excluded.
	policy := Policy{
		ExtraDenied: []string{realDir},
		Guards:      []string{},
	}
	gps := linuxLandlockGrantedPaths(policy)

	// The symlink itself must not appear in Readable (it resolves to a denied dir).
	for _, p := range gps.Readable {
		if p == symlinkDir {
			t.Errorf("symlink %q pointing to denied %q must not appear in Readable", symlinkDir, realDir)
		}
		if p == realDir {
			t.Errorf("denied dir %q must not appear in Readable", realDir)
		}
	}
}

// TestFilterEnv_RealClaudeModule_PreservesClaudeConfigDir is the end-to-end
// regression guard for the Linux Claude agent: launcher injects
// CLAUDE_CONFIG_DIR via applyAgentEnv, then sandbox.Apply calls filterEnv,
// which must keep the key alive. If this test fails, Claude's state writes
// land in $HOME/.claude* and get denied by Landlock at runtime.
func TestFilterEnv_RealClaudeModule_PreservesClaudeConfigDir(t *testing.T) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("os.UserHomeDir not available: %v", err)
	}
	policy := Policy{
		AgentModule: modules.ClaudeAgent(),
		ProjectRoot: "/proj",
		TempDir:     "/tmp",
		HomeDir:     homeDir,
	}
	env := []string{
		"PATH=/usr/bin",
		"CLAUDE_CONFIG_DIR=/run/aide-9/claude",
		"ANTHROPIC_API_KEY=sk-leak",
	}

	filtered := filterEnv(env, policy)

	var sawClaude, sawSecret bool
	for _, e := range filtered {
		switch strings.SplitN(e, "=", 2)[0] {
		case "CLAUDE_CONFIG_DIR":
			sawClaude = true
		case "ANTHROPIC_API_KEY":
			sawSecret = true
		}
	}
	if !sawClaude {
		t.Errorf("CLAUDE_CONFIG_DIR was stripped by CleanEnv; filtered=%v", filtered)
	}
	if sawSecret {
		t.Errorf("ANTHROPIC_API_KEY should still be stripped; filtered=%v", filtered)
	}
}

// TestLinuxSystemReadable_SysfsScope verifies that the sysfs grant is narrowed
// to /sys/fs/cgroup rather than the full /sys tree. Granting the whole tree
// exposes /sys/class/net, /sys/bus/usb, /sys/kernel/security, and debugfs to
// the sandboxed agent. Bun/Node only need cgroup membership information, so
// the allow-list is scoped to /sys/fs/cgroup.
func TestLinuxSystemReadable_SysfsScope(t *testing.T) {
	broadSysfs := "/sys"
	narrowCgroup := "/sys/fs/cgroup"

	var hasBroad, hasNarrow bool
	for _, p := range linuxSystemReadable {
		if p == broadSysfs {
			hasBroad = true
		}
		if p == narrowCgroup {
			hasNarrow = true
		}
	}

	if hasBroad {
		t.Errorf("linuxSystemReadable must not contain %q: exposes /sys/class/net, /sys/bus/usb, /sys/kernel/security, and debugfs", broadSysfs)
	}
	if !hasNarrow {
		t.Errorf("linuxSystemReadable must contain %q for Bun/Node cgroup queries", narrowCgroup)
	}
}

func TestLandlockUnenforcedDenies(t *testing.T) {
	gps := GrantedPathSet{
		Writable:    []string{"/proj", "/home/u/.config"},
		Denied:      []string{"/proj/.git/hooks", "/home/u/.ssh/prod_db", "/home/u/.config/aide/secrets"},
		WriteDenied: []string{"/home/u/.config/aide", "/proj/.aide.yaml", "/other/.aide.yaml"},
	}
	got := landlockUnenforcedDenies(gps)
	if len(got) != 4 {
		t.Fatalf("landlockUnenforcedDenies() = %v, want 4 entries", got)
	}
	if got["/proj/.git/hooks"] != "/proj" {
		t.Errorf("got[/proj/.git/hooks] = %q, want /proj", got["/proj/.git/hooks"])
	}
	if got["/home/u/.config/aide/secrets"] != "/home/u/.config" {
		t.Errorf("got[/home/u/.config/aide/secrets] = %q, want /home/u/.config", got["/home/u/.config/aide/secrets"])
	}
	if got["/home/u/.config/aide"] != "/home/u/.config" {
		t.Errorf("got[/home/u/.config/aide] = %q, want /home/u/.config", got["/home/u/.config/aide"])
	}
	if got["/proj/.aide.yaml"] != "/proj" {
		t.Errorf("got[/proj/.aide.yaml] = %q, want /proj", got["/proj/.aide.yaml"])
	}
}

func TestLinuxSystemWritable_ExcludesBlanketRun(t *testing.T) {
	for _, p := range linuxSystemWritable {
		if p == "/run" {
			t.Fatal("linuxSystemWritable must NOT contain blanket /run")
		}
	}
	foundResolve := false
	for _, p := range linuxSystemReadable {
		if p == "/run/systemd/resolve" {
			foundResolve = true
		}
	}
	if !foundResolve {
		t.Fatal("linuxSystemReadable must contain /run/systemd/resolve")
	}
}

func TestLinuxSandbox_ApplyBwrap_WriteDeniedAideYAML(t *testing.T) {
	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}

	s := &LinuxSandbox{}
	t.Run("existing .aide.yaml gets ro-bind-try", func(t *testing.T) {
		proj := t.TempDir()
		aideYAML := filepath.Join(proj, ".aide.yaml")
		if err := os.WriteFile(aideYAML, []byte("agent: claude\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/usr/bin/echo")
		policy := Policy{
			Guards:          []string{"aide-control"},
			ProjectRoot:     proj,
			HomeDir:         t.TempDir(),
			Network:         NetworkOutbound,
			AllowSubprocess: true,
		}
		res, err := s.applyBwrap(cmd, policy, bwrapPath)
		if err != nil {
			t.Fatalf("applyBwrap: %v", err)
		}
		t.Cleanup(func() { _ = res.Close() })
		args := strings.Join(cmd.Args, " ")
		want := "--ro-bind-try " + aideYAML + " " + aideYAML
		if !strings.Contains(args, want) {
			t.Errorf("expected %q in bwrap args: %s", want, args)
		}
		if strings.Index(args, want) > strings.Index(args, "--remount-ro /") {
			t.Errorf("WriteDenied overlay must precede --remount-ro /: %s", args)
		}
	})

	t.Run("absent .aide.yaml is not created on host", func(t *testing.T) {
		proj := t.TempDir()
		aideYAML := filepath.Join(proj, ".aide.yaml")
		cmd := exec.Command("/usr/bin/echo")
		policy := Policy{
			Guards:          []string{"aide-control"},
			ProjectRoot:     proj,
			HomeDir:         t.TempDir(),
			Network:         NetworkOutbound,
			AllowSubprocess: true,
		}
		res, err := s.applyBwrap(cmd, policy, bwrapPath)
		if err != nil {
			t.Fatalf("applyBwrap: %v", err)
		}
		t.Cleanup(func() { _ = res.Close() })
		if _, err := os.Lstat(aideYAML); !os.IsNotExist(err) {
			t.Fatalf("absent .aide.yaml must not be created on host, stat err = %v", err)
		}
		args := strings.Join(cmd.Args, " ")
		if strings.Contains(args, aideYAML) {
			t.Errorf("absent .aide.yaml should not appear in bwrap args: %s", args)
		}
	})
}

func TestLinuxSandbox_ApplyResult_CloseClosesMemfd(t *testing.T) {
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "hi")
	policy := Policy{
		ProjectRoot:     t.TempDir(),
		RuntimeDir:      t.TempDir(),
		TempDir:         "/tmp",
		Network:         NetworkOutbound,
		AllowSubprocess: true,
	}
	res, err := s.applyLandlock(cmd, policy, policy.RuntimeDir)
	if err != nil {
		t.Fatalf("applyLandlock: %v", err)
	}
	if len(res.ExtraFiles) != 1 || res.ExtraFiles[0] == nil {
		t.Fatalf("expected 1 ExtraFile in ApplyResult, got %+v", res.ExtraFiles)
	}
	fd := int(res.ExtraFiles[0].Fd())
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil {
		t.Fatalf("expected fd %d open before Close(): %v", fd, err)
	}
	if err := res.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != unix.EBADF {
		t.Errorf("expected EBADF on fd %d after Close(), got %v", fd, err)
	}
	// Idempotent second Close().
	if err := res.Close(); err != nil {
		t.Errorf("second Close() error: %v", err)
	}
}

func TestLinuxSandbox_ApplyBwrap_BivouacDoesNotOvermountHerdrClient(t *testing.T) {
	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	herdrDir := filepath.Join(home, ".local", "state", "herdr")
	clientDir := filepath.Join(herdrDir, "client")
	serverSock := filepath.Join(herdrDir, "server.sock")
	if err := os.MkdirAll(clientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo")
	res, err := s.applyBwrap(cmd, Policy{
		Guards:          []string{"multiplexer"},
		HomeDir:         home,
		ExtraWritable:   []string{clientDir},
		Network:         NetworkOutbound,
		AllowSubprocess: true,
	}, bwrapPath)
	if err != nil {
		t.Fatalf("applyBwrap: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	args := strings.Join(cmd.Args, " ")
	wantBind := "--bind-try " + clientDir + " " + clientDir
	if !strings.Contains(args, wantBind) {
		t.Errorf("expected %q in bwrap args: %s", wantBind, args)
	}
	overmount := "--ro-bind-try " + clientDir + " " + clientDir
	if strings.Contains(args, overmount) {
		t.Errorf("bwrap args must NOT overmount clientDir read-only (%q): %s", overmount, args)
	}
}

func TestLinuxSandbox_ApplyBwrap_ExtraWritableAncestorProtectsAideControlDirs(t *testing.T) {
	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	proj := filepath.Join(base, "proj")
	dotConfig := filepath.Join(home, ".config")
	aideConfig := filepath.Join(dotConfig, "aide")
	claudeDir := filepath.Join(aideConfig, "claude")
	secretsDir := filepath.Join(aideConfig, "secrets")
	localShare := filepath.Join(home, ".local", "share")
	aideData := filepath.Join(localShare, "aide")
	for _, d := range []string{proj, claudeDir, secretsDir, aideData} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	s := &LinuxSandbox{}
	// Enclosing WriteDenied aideData (~/.local/share) succeeds and overlays RO
	// before --remount-ro /, while aide-control secrets remain denied.
	cmd := exec.Command("/usr/bin/echo")
	res, err := s.applyBwrap(cmd, Policy{
		Guards:          []string{"aide-control"},
		HomeDir:         home,
		ProjectRoot:     proj,
		ExtraWritable:   []string{localShare},
		AgentModule:     modules.ClaudeAgent(),
		Network:         NetworkOutbound,
		AllowSubprocess: true,
	}, bwrapPath)
	if err != nil {
		t.Fatalf("applyBwrap: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	args := strings.Join(cmd.Args, " ")
	bindLocalShare := "--bind-try " + localShare + " " + localShare
	roAideData := "--ro-bind-try " + aideData + " " + aideData
	denySecrets := "--perms 0555 --tmpfs " + secretsDir
	remountRoot := "--remount-ro /"

	for _, needle := range []string{bindLocalShare, roAideData, denySecrets, remountRoot} {
		if !strings.Contains(args, needle) {
			t.Fatalf("missing %q in bwrap args:\n%s", needle, args)
		}
	}

	idxShare := strings.Index(args, bindLocalShare)
	idxROData := strings.Index(args, roAideData)
	idxSecrets := strings.Index(args, denySecrets)
	idxRemount := strings.Index(args, remountRoot)

	if idxShare > idxROData {
		t.Errorf("%q must precede %q in: %s", bindLocalShare, roAideData, args)
	}
	if idxROData > idxSecrets {
		t.Errorf("%q must come BEFORE %q in: %s", roAideData, denySecrets, args)
	}
	if idxSecrets > idxRemount {
		t.Errorf("%q must precede %q in: %s", denySecrets, remountRoot, args)
	}
}

func TestLinuxSandbox_ApplyBwrap_SymlinkedAideYAML(t *testing.T) {
	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not on PATH")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(base, "proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside.yaml")
	if err := os.WriteFile(outside, []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	aideYAML := filepath.Join(proj, ".aide.yaml")
	if err := os.Symlink(outside, aideYAML); err != nil {
		t.Skip("cannot create symlink:", err)
	}

	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo")
	res, err := s.applyBwrap(cmd, Policy{
		Guards:          []string{"aide-control"},
		HomeDir:         filepath.Join(base, "home"),
		ProjectRoot:     proj,
		Network:         NetworkOutbound,
		AllowSubprocess: true,
	}, bwrapPath)
	if err != nil {
		t.Fatalf("applyBwrap: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	args := strings.Join(cmd.Args, " ")
	wantTarget := "--ro-bind-try " + outside + " " + outside
	if !strings.Contains(args, wantTarget) {
		t.Errorf("expected %q in bwrap args: %s", wantTarget, args)
	}
	if info, lerr := os.Lstat(aideYAML); lerr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("host symlink %q must remain untouched symlink (err=%v)", aideYAML, lerr)
	}
}

func TestBuildLandlockFSRules_HandlesNonDirWritableSocket(t *testing.T) {
	// Use /tmp directly so the Unix socket path stays below Linux's 108-byte
	// sun_path limit even when TMPDIR is long (e.g. inside nix develop).
	sockDir, err := os.MkdirTemp("/tmp", "aide-sock-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "mux.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen unix: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	writableDir := t.TempDir()
	gps := GrantedPathSet{
		Writable: []string{writableDir, sockPath, filepath.Join(sockDir, "missing.sock")},
	}
	rules := buildLandlockFSRules(gps, nil)
	if len(rules) != 2 {
		t.Fatalf("len(rules) = %d, want 2 (dir + existing socket)", len(rules))
	}
	// Socket rule must use file-level RWFiles (no dir/refer rights that cause EINVAL).
	sockDesc := fmt.Sprint(rules[1])
	if strings.Contains(sockDesc, "read_dir") || strings.Contains(sockDesc, "refer") {
		t.Errorf("socket writable rule unexpectedly contains directory rights: %s", sockDesc)
	}
}

func TestBuildLandlockFSRulesWithWarnings_AndEmitWarnings(t *testing.T) {
	base := t.TempDir()
	existing := t.TempDir()
	missingWritable := filepath.Join(base, "missing-w")
	missingReadable := filepath.Join(base, "missing-r")
	deniedInsideWritable := filepath.Join(existing, ".env")

	gps := GrantedPathSet{
		Writable: []string{existing, missingWritable},
		Readable: []string{missingReadable},
		Denied:   []string{deniedInsideWritable},
		OriginGuard: map[string]string{
			existing:        "policy:runtime",
			missingWritable: "config:extra_writable",
			missingReadable: "config:extra_readable",
		},
	}
	rules, missing := buildLandlockFSRulesWithWarnings(gps, nil)
	if len(rules) != 1 {
		t.Fatalf("len(rules) = %d, want 1", len(rules))
	}
	if !slices.Equal(missing, []string{missingWritable, missingReadable}) {
		t.Errorf("missing = %v, want [%s %s]", missing, missingWritable, missingReadable)
	}

	var buf strings.Builder
	emitLandlockWarnings(&buf, gps, missing)
	out := buf.String()
	if !strings.Contains(out, "sandbox.paths-missing") || !strings.Contains(out, missingWritable) || !strings.Contains(out, missingReadable) {
		t.Errorf("expected sandbox.paths-missing warning, got:\n%s", out)
	}
	if !strings.Contains(out, "Landlock cannot enforce deny") || !strings.Contains(out, deniedInsideWritable) {
		t.Errorf("expected landlockUnenforcedDenies warning, got:\n%s", out)
	}
}

func TestApplyLandlock_RejectsWritableAncestorOfNeverAllow(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	proj := filepath.Join(base, "proj")
	sshDir := filepath.Join(home, ".ssh")
	for _, d := range []string{home, proj, sshDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(proj, ".env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &LinuxSandbox{}

	// Writable grant enclosing never_allow must fail closed.
	cmdReject := exec.Command("/usr/bin/echo", "hi")
	resReject, err := s.applyLandlock(cmdReject, Policy{
		HomeDir:       home,
		ProjectRoot:   proj,
		RuntimeDir:    t.TempDir(),
		TempDir:       os.TempDir(),
		ExtraWritable: []string{home},
		ExtraDenied:   []string{sshDir},
		NeverAllow:    []string{sshDir},
		Network:       NetworkOutbound,
	}, t.TempDir())
	_ = resReject.Close()
	if err == nil {
		t.Fatal("applyLandlock should reject ExtraWritable enclosing never_allow")
	}

	// Legitimate ProjectRoot (containing .env from project-secrets) with disjoint never_allow passes.
	cmdOK := exec.Command("/usr/bin/echo", "hi")
	resOK, err := s.applyLandlock(cmdOK, Policy{
		HomeDir:     home,
		ProjectRoot: proj,
		RuntimeDir:  t.TempDir(),
		TempDir:     os.TempDir(),
		ExtraDenied: []string{sshDir},
		NeverAllow:  []string{sshDir},
		Guards:      []string{"project-secrets"},
		Network:     NetworkOutbound,
	}, t.TempDir())
	if err != nil {
		t.Fatalf("applyLandlock rejected legitimate ProjectRoot: %v", err)
	}
	_ = resOK.Close()
}

func TestApplyBwrap_RejectsWritableAncestorOfNeverAllow(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	proj := filepath.Join(base, "proj")
	sshDir := filepath.Join(home, ".ssh")
	dotConfig := filepath.Join(home, ".config")
	secretsDir := filepath.Join(dotConfig, "aide", "secrets")
	for _, d := range []string{home, proj, sshDir, secretsDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(proj, ".env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &LinuxSandbox{}
	const dummyBwrap = "/usr/bin/bwrap"

	t.Run("rejects ExtraWritable enclosing never_allow", func(t *testing.T) {
		cmd := exec.Command("/usr/bin/echo", "hi")
		res, err := s.applyBwrap(cmd, Policy{
			HomeDir:         home,
			ProjectRoot:     proj,
			RuntimeDir:      t.TempDir(),
			TempDir:         os.TempDir(),
			ExtraWritable:   []string{home},
			ExtraDenied:     []string{sshDir},
			NeverAllow:      []string{sshDir},
			Network:         NetworkOutbound,
			AllowSubprocess: true,
		}, dummyBwrap)
		_ = res.Close()
		if err == nil {
			t.Fatal("applyBwrap should reject ExtraWritable enclosing never_allow")
		}
	})

	t.Run("rejects ExtraWritable enclosing aide-control secrets", func(t *testing.T) {
		cmd := exec.Command("/usr/bin/echo", "hi")
		res, err := s.applyBwrap(cmd, Policy{
			Guards:          []string{"aide-control"},
			HomeDir:         home,
			ProjectRoot:     proj,
			RuntimeDir:      t.TempDir(),
			TempDir:         os.TempDir(),
			ExtraWritable:   []string{dotConfig},
			Network:         NetworkOutbound,
			AllowSubprocess: true,
		}, dummyBwrap)
		_ = res.Close()
		if err == nil {
			t.Fatal("applyBwrap should reject ExtraWritable enclosing aide-control secrets")
		}
	})

	t.Run("allows legitimate ProjectRoot with disjoint never_allow", func(t *testing.T) {
		cmd := exec.Command("/usr/bin/echo", "hi")
		res, err := s.applyBwrap(cmd, Policy{
			HomeDir:         home,
			ProjectRoot:     proj,
			RuntimeDir:      t.TempDir(),
			TempDir:         os.TempDir(),
			ExtraDenied:     []string{sshDir},
			NeverAllow:      []string{sshDir},
			Guards:          []string{"project-secrets"},
			Network:         NetworkOutbound,
			AllowSubprocess: true,
		}, dummyBwrap)
		_ = res.Close()
		if err != nil {
			t.Fatalf("applyBwrap rejected legitimate ProjectRoot: %v", err)
		}
	})
}

func TestLinux_NixGuard_BwrapAndLandlock(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	dummyBwrap := filepath.Join(t.TempDir(), "bwrap")
	if err := os.WriteFile(dummyBwrap, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	_, overrides, _, err := ResolveCapabilitiesWithVariants(
		[]string{"nix"},
		&config.Config{},
		VariantSelectionOptions{
			ProjectRoot:  proj,
			CLIOverrides: map[string][]string{"nix": {"devbox"}},
		},
	)
	if err != nil {
		t.Fatalf("ResolveCapabilitiesWithVariants: %v", err)
	}
	var sbCfg *config.SandboxPolicy
	ApplyOverrides(&sbCfg, overrides)
	policy, _, err := PolicyFromConfig(sbCfg, Paths{
		ProjectRoot: proj,
		RuntimeDir:  t.TempDir(),
		HomeDir:     home,
		TempDir:     os.TempDir(),
	})
	if err != nil {
		t.Fatalf("PolicyFromConfig: %v", err)
	}

	// bwrap must bind daemon socket writable and never overmount /nix/var/nix ro.
	s := &LinuxSandbox{}
	cmd := exec.Command("/usr/bin/echo", "hi")
	res, err := s.applyBwrap(cmd, *policy, dummyBwrap)
	_ = res.Close()
	if err != nil {
		t.Fatalf("applyBwrap: %v", err)
	}
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "--bind-try /nix/var/nix/daemon-socket/socket /nix/var/nix/daemon-socket/socket") {
		t.Errorf("expected writable daemon socket bind in bwrap args: %s", joined)
	}
	if strings.Contains(joined, "--ro-bind-try /nix/var/nix /nix/var/nix") {
		t.Errorf("bwrap must not --ro-bind-try /nix/var/nix over the daemon socket: %s", joined)
	}

	// Landlock missing-path warnings must not mention macOS-only ~/Library/Caches/devbox.
	gps := linuxLandlockGrantedPaths(*policy)
	_, missing := buildLandlockFSRulesWithWarnings(gps, nil)
	for _, m := range missing {
		if strings.Contains(m, "Library/Caches/devbox") {
			t.Errorf("unexpected Linux missing-path warning for macOS-only path: %q", m)
		}
	}
}

func TestLinux_LandlockPolicyJSON_ReadOnlyQueryRoundTrip(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "repo")
	scratch := filepath.Join(home, ".local", "run", "aide", "hq-2")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := Policy{
		Guards:            []string{"aide-control"},
		HomeDir:           home,
		ProjectRoot:       proj,
		ScratchDir:        scratch,
		ExtraWritable:     []string{scratch},
		AllowUnixSockets:  []string{filepath.Join(scratch, "s")},
		ReadOnlyWorkspace: true,
		AllowSubprocess:   true,
	}
	j, err := policyToJSON(orig)
	if err != nil {
		t.Fatalf("policyToJSON error: %v", err)
	}
	rt := policyFromJSON(j)
	if !rt.ReadOnlyWorkspace || rt.ScratchDir != scratch || len(rt.AllowUnixSockets) != 1 {
		t.Fatalf("policyFromJSON lost ReadOnlyQuery fields: %+v", rt)
	}
	// Verify bwrap mounts ProjectRoot via --ro-bind-try and re-binds ScratchDir
	// AFTER --tmpfs ~/.local/run/aide and BEFORE --remount-ro ~/.local/run/aide.
	gps := DeriveGrantedPathSet(rt)
	resolvedProj := resolveSymlink(proj)
	resolvedScratch := resolveSymlink(scratch)
	resolvedRunDir := resolveSymlink(filepath.Join(home, ".local", "run", "aide"))
	if slices.Contains(gps.Writable, resolvedProj) || !slices.Contains(gps.Readable, resolvedProj) {
		t.Errorf("expected ProjectRoot read-only on Linux: writable=%v readable=%v", gps.Writable, gps.Readable)
	}

	bwrapCmd := exec.Command("true")
	ls := &LinuxSandbox{}
	applyRes, err := ls.applyBwrap(bwrapCmd, rt, "/usr/bin/bwrap")
	if err != nil {
		t.Fatalf("applyBwrap error: %v", err)
	}
	t.Cleanup(func() { _ = applyRes.Close() })
	joined := strings.Join(bwrapCmd.Args, " ")
	tmpfsIdx := strings.Index(joined, "--tmpfs "+resolvedRunDir)
	rebindIdx := strings.LastIndex(joined, "--bind-try "+resolvedScratch+" "+resolvedScratch)
	remountIdx := strings.Index(joined, "--remount-ro "+resolvedRunDir)
	if tmpfsIdx < 0 || rebindIdx < tmpfsIdx || remountIdx < rebindIdx {
		t.Errorf("expected --tmpfs <runDir> (%d) < --bind-try <scratch> (%d) < --remount-ro <runDir> (%d) in bwrap args:\n%s",
			tmpfsIdx, rebindIdx, remountIdx, joined)
	}
	if !strings.Contains(joined, "--ro-bind-try "+resolvedProj+" "+resolvedProj) {
		t.Errorf("expected ProjectRoot mounted via --ro-bind-try:\n%s", joined)
	}

	// Verify linuxLandlockGrantedPaths preserves read-only ExtraReadable under ScratchDir.
	roFile := filepath.Join(scratch, "config.json")
	if err := os.WriteFile(roFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	rtRO := rt
	rtRO.ExtraWritable = nil
	rtRO.ExtraReadable = []string{roFile}
	llGPS := linuxLandlockGrantedPaths(rtRO)
	if !slices.Contains(llGPS.Readable, resolveSymlink(roFile)) {
		t.Errorf("expected ScratchDir ExtraReadable %q preserved in linuxLandlockGrantedPaths: %v", roFile, llGPS.Readable)
	}
}
