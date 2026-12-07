//go:build linux && integration

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/pkg/seatbelt/modules"
)

// These tests require bwrap to be available (e.g. in the devcontainer).
// Run with: go test -tags integration ./internal/sandbox/ -v

func skipIfNoBwrap(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not on PATH -- skipping integration test")
	}
	// Check if bwrap can actually create namespaces (fails in unprivileged containers)
	cmd := exec.Command("bwrap", "--unshare-user", "--uid", "0", "--gid", "0",
		"--ro-bind", "/usr", "/usr", "--ro-bind", "/bin", "/bin",
		"--proc", "/proc", "--dev", "/dev", "--symlink", "usr/lib", "/lib",
		"--", "/bin/true")
	if err := cmd.Run(); err != nil {
		t.Skip("bwrap cannot create namespaces (unprivileged container?) -- skipping integration test")
	}
}

// skipIfNoBwrapMount probes only mount-namespace + tmpfs/bind support, so tests
// run on hosts where unprivileged user-namespace creation is blocked.
func skipIfNoBwrapMount(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not on PATH -- skipping integration test")
	}
	cmd := exec.Command("bwrap",
		"--bind", "/", "/", "--proc", "/proc", "--dev", "/dev",
		"--", "/bin/true")
	if err := cmd.Run(); err != nil {
		t.Skipf("bwrap cannot create a mount namespace on this host: %v -- skipping integration test", err)
	}
}

func TestLinuxIntegration_BwrapDeniedPathBlocked(t *testing.T) {
	skipIfNoBwrap(t)

	deniedDir := t.TempDir()
	secretFile := filepath.Join(deniedDir, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP SECRET"), 0600); err != nil {
		t.Fatalf("failed to create secret: %v", err)
	}

	writableDir := t.TempDir()

	policy := Policy{
		ProjectRoot:     writableDir,
		ExtraDenied:     []string{deniedDir},
		Network:         NetworkNone,
		AllowSubprocess: true,
	}

	cmd := exec.Command("/bin/cat", secretFile)
	cmd.Env = os.Environ()

	s := &LinuxSandbox{}
	bwrapPath, _ := exec.LookPath("bwrap")
	if res, err := s.applyBwrap(cmd, policy, bwrapPath); err != nil {
		t.Fatalf("applyBwrap failed: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected cat to fail on denied path, but succeeded with: %s", output)
	}
	t.Logf("bwrap correctly blocked read of denied path; error: %v, output: %s", err, output)
}

func TestLinuxIntegration_BwrapWritablePath(t *testing.T) {
	skipIfNoBwrap(t)

	writableDir := t.TempDir()

	policy := Policy{
		ProjectRoot:     writableDir,
		Network:         NetworkNone,
		AllowSubprocess: true,
	}

	targetFile := filepath.Join(writableDir, "test.txt")
	cmd := exec.Command("/usr/bin/touch", targetFile)
	cmd.Env = os.Environ()

	s := &LinuxSandbox{}
	bwrapPath, _ := exec.LookPath("bwrap")
	if res, err := s.applyBwrap(cmd, policy, bwrapPath); err != nil {
		t.Fatalf("applyBwrap failed: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("expected touch to succeed on writable path, but failed: %v, output: %s", err, output)
	}

	if _, err := os.Stat(targetFile); os.IsNotExist(err) {
		t.Error("expected file to exist after touch in writable dir")
	}
}

func TestLinuxIntegration_MinimalPolicyExecEcho(t *testing.T) {
	skipIfNoBwrap(t)

	runtimeDir := t.TempDir()
	writableDir := t.TempDir()

	policy := Policy{
		ProjectRoot:     writableDir,
		RuntimeDir:      runtimeDir,
		Network:         NetworkNone,
		AllowSubprocess: true,
	}

	cmd := exec.Command("/bin/echo", "sandbox works!")
	cmd.Env = os.Environ()

	s := &LinuxSandbox{}
	bwrapPath, _ := exec.LookPath("bwrap")
	if res, err := s.applyBwrap(cmd, policy, bwrapPath); err != nil {
		t.Fatalf("applyBwrap failed: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("echo failed under policy: %v, output: %s", err, output)
	}

	if !strings.Contains(string(output), "sandbox works!") {
		t.Errorf("unexpected output: %s", output)
	}
}

// TestLinuxIntegration_DefaultPolicy_SSHNotReadable verifies that with the default policy
// (no extra capabilities), the agent cannot read ~/.ssh.
func TestLinuxIntegration_DefaultPolicy_SSHNotReadable(t *testing.T) {
	skipIfNoBwrap(t)

	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home dir")
	}
	sshDir := filepath.Join(home, ".ssh")
	if _, err := os.Stat(sshDir); os.IsNotExist(err) {
		t.Skip("~/.ssh does not exist on this system")
	}

	writableDir := t.TempDir()
	runtimeDir := t.TempDir()

	policy := Policy{
		ProjectRoot:     writableDir,
		RuntimeDir:      runtimeDir,
		TempDir:         os.TempDir(),
		Network:         NetworkNone,
		AllowSubprocess: true,
		Guards:          []string{},
	}

	// Try to list ~/.ssh through the sandbox
	cmd := exec.Command("/bin/ls", sshDir)
	cmd.Env = os.Environ()

	s := &LinuxSandbox{}
	bwrapPath, _ := exec.LookPath("bwrap")
	if res, err := s.applyBwrap(cmd, policy, bwrapPath); err != nil {
		t.Fatalf("applyBwrap failed: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	_, err = cmd.CombinedOutput()
	if err == nil {
		t.Error("agent should NOT be able to read ~/.ssh with default policy (no coarse $HOME allow)")
	} else {
		t.Logf("correctly blocked ~/.ssh access: %v", err)
	}
}

// TestLinuxIntegration_DefaultPolicy_ProjectRootReadable verifies project root remains readable.
func TestLinuxIntegration_DefaultPolicy_ProjectRootReadable(t *testing.T) {
	skipIfNoBwrap(t)

	writableDir := t.TempDir()
	testFile := filepath.Join(writableDir, "hello.txt")
	if err := os.WriteFile(testFile, []byte("hello"), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	policy := Policy{
		ProjectRoot:     writableDir,
		RuntimeDir:      t.TempDir(),
		TempDir:         os.TempDir(),
		Network:         NetworkNone,
		AllowSubprocess: true,
		Guards:          []string{},
	}

	gps := DeriveGrantedPathSet(policy)

	cmd := exec.Command("/bin/cat", testFile)
	cmd.Env = os.Environ()

	s := &LinuxSandbox{}
	bwrapPath, _ := exec.LookPath("bwrap")
	// Build bwrap args manually using GrantedPathSet
	var bwrapArgs []string
	bwrapArgs = append(bwrapArgs,
		"--ro-bind", "/usr", "/usr",
		"--ro-bind", "/etc/resolv.conf", "/etc/resolv.conf",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
	)
	for _, lib := range []string{"/bin", "/lib", "/lib64"} {
		if _, err := os.Stat(lib); err == nil {
			bwrapArgs = append(bwrapArgs, "--ro-bind", lib, lib)
		}
	}
	for _, p := range gps.Writable {
		bwrapArgs = append(bwrapArgs, "--bind", p, p)
	}
	for _, p := range gps.Readable {
		bwrapArgs = append(bwrapArgs, "--ro-bind-try", p, p)
	}
	bwrapArgs = append(bwrapArgs, "--", "/bin/cat", testFile)

	cmd.Path = bwrapPath
	cmd.Args = append([]string{"bwrap"}, bwrapArgs...)
	_ = s // use s to avoid unused warning

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("project root should be readable: %v, output: %s", err, output)
	}
	if string(output) != "hello" {
		t.Errorf("unexpected output: %q, want %q", string(output), "hello")
	}
}

// TestLinuxIntegration_AllowSubprocessFalse_Bwrap_BlocksFork asserts that the
// bwrap-only fallback honours AllowSubprocess=false by blocking subprocess
// creation outright, not merely isolating it via a PID namespace. The shell
// inside the sandbox attempts to spawn /bin/true; the seccomp filter we install
// must block the underlying clone()-without-CLONE_THREAD so the shell's `&&`
// branch never runs and the `||` branch prints FORK_BLOCKED instead.
func TestLinuxIntegration_AllowSubprocessFalse_Bwrap_BlocksFork(t *testing.T) {
	skipIfNoBwrap(t)

	bwrapPath, _ := exec.LookPath("bwrap")
	s := &LinuxSandbox{}
	policy := Policy{
		ProjectRoot:     t.TempDir(),
		RuntimeDir:      t.TempDir(),
		TempDir:         "/tmp",
		Network:         NetworkOutbound,
		AllowSubprocess: false,
	}

	// Without 2>/dev/null so POSIX shells like dash/ash (which apply parent-side
	// redirections before fork() and abort non-interactive shells on EPERM with
	// "Cannot fork" to fd 2) still emit observable output proving the shell ran
	// and fork() failed.
	cmd := exec.Command("/bin/sh", "-c",
		`echo SHELL_STARTED; /bin/true && echo FORK_WORKED || echo FORK_BLOCKED`)
	if res, err := s.applyBwrap(cmd, policy, bwrapPath); err != nil {
		t.Fatalf("applyBwrap: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}
	// applyBwrap records the parent-side memfd FD for raw syscall.Exec;
	// exec.Cmd.CombinedOutput remaps ExtraFiles[0] to FD 3 in the child.
	for i := 0; i+1 < len(cmd.Args); i++ {
		if cmd.Args[i] == "--seccomp" {
			cmd.Args[i+1] = "3"
		}
	}

	out, _ := cmd.CombinedOutput()
	output := string(out)
	if !strings.Contains(output, "SHELL_STARTED") {
		t.Fatalf("expected sandboxed shell to start; got: %s", output)
	}
	if strings.Contains(output, "FORK_WORKED") {
		t.Errorf("AllowSubprocess=false should block subprocess creation; output: %s", output)
	}
	if !strings.Contains(output, "FORK_BLOCKED") && !strings.Contains(strings.ToLower(output), "cannot fork") && !strings.Contains(strings.ToLower(output), "operation not permitted") {
		t.Errorf("expected FORK_BLOCKED or fork error in output; got: %s", output)
	}
}

// TestLinuxIntegration_AllowSubprocessFalse_BwrapUsesSeccomp asserts the
// bwrap fallback uses --seccomp for subprocess enforcement (not --unshare-pid,
// which was removed because seccomp is the hard blocker).
func TestLinuxIntegration_AllowSubprocessFalse_BwrapUsesSeccomp(t *testing.T) {
	skipIfNoBwrap(t)

	bwrapPath, _ := exec.LookPath("bwrap")
	s := &LinuxSandbox{}
	policy := Policy{
		ProjectRoot:     t.TempDir(),
		RuntimeDir:      t.TempDir(),
		TempDir:         "/tmp",
		Network:         NetworkOutbound,
		AllowSubprocess: false,
	}
	cmd := exec.Command("/bin/echo", "hello")
	if res, err := s.applyBwrap(cmd, policy, bwrapPath); err != nil {
		t.Fatalf("applyBwrap: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}
	args := strings.Join(cmd.Args, " ")
	if strings.Contains(args, "--unshare-pid") {
		t.Errorf("--unshare-pid must not be present (seccomp is the enforcement layer): %s", args)
	}
	if !strings.Contains(args, "--seccomp") {
		t.Errorf("--seccomp must be present for AllowSubprocess=false: %s", args)
	}
}

// Note: the --unshare-pid coverage for the overlay path moved to
// TestBuildOverlayBwrapArgs_UnsharePidAndNetwork in atomic_overlay_test.go,
// which exercises the new buildOverlayBwrapArgs directly (no bwrap launch
// needed, so runs on any Linux).

func TestLinuxIntegration_SandboxRefResolution(t *testing.T) {
	skipIfNoBwrap(t)

	// Test 1: nil ref -> default policy (non-nil)
	cfg, disabled, err := ResolveSandboxRef(nil, nil)
	if err != nil {
		t.Fatalf("ResolveSandboxRef(nil): %v", err)
	}
	if disabled {
		t.Fatal("nil ref should not be disabled")
	}
	if cfg != nil {
		t.Fatal("expected nil config for nil ref (use defaults)")
	}

	// Test 2: inline ref
	inlineRef := &config.SandboxRef{
		Inline: &config.SandboxPolicy{
			Writable: []string{"/custom"},
		},
	}
	cfg2, disabled2, err2 := ResolveSandboxRef(inlineRef, nil)
	if err2 != nil {
		t.Fatalf("ResolveSandboxRef(inline): %v", err2)
	}
	if disabled2 {
		t.Fatal("inline ref should not be disabled")
	}
	if cfg2 == nil || len(cfg2.Writable) != 1 {
		t.Fatalf("expected inline policy with 1 writable, got %v", cfg2)
	}

	// Test 3: execute echo through bwrap with a minimal policy
	runtimeDir := t.TempDir()
	policy := Policy{
		RuntimeDir:      runtimeDir,
		Network:         NetworkNone,
		AllowSubprocess: true,
	}

	cmd := exec.Command("/bin/echo", "ref resolution works")
	cmd.Env = os.Environ()

	s := &LinuxSandbox{}
	bwrapPath, _ := exec.LookPath("bwrap")
	if res, err := s.applyBwrap(cmd, policy, bwrapPath); err != nil {
		t.Fatalf("applyBwrap failed: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("echo failed: %v, output: %s", err, output)
	}
	if !strings.Contains(string(output), "ref resolution works") {
		t.Errorf("unexpected output: %s", output)
	}
}

func TestLinuxIntegration_Bwrap_ExtraWritableConfigAncestorProtectsAideControl(t *testing.T) {
	skipIfNoBwrap(t)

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
	otherData := filepath.Join(localShare, "other")
	for _, d := range []string{proj, claudeDir, secretsDir, aideData, otherData} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	trustFile := filepath.Join(aideData, "trust.json")
	if err := os.WriteFile(trustFile, []byte(`{"trusted":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(secretsDir, "prod.enc.yaml")
	if err := os.WriteFile(secretFile, []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &LinuxSandbox{}
	bwrapPath, _ := exec.LookPath("bwrap")

	// ExtraWritable on ~/.config encloses aide-control's secretsDir and must fail closed.
	rejectCmd := exec.Command("/bin/sh", "-c", "true")
	resReject, err := s.applyBwrap(rejectCmd, Policy{
		Guards:          []string{"aide-control"},
		HomeDir:         home,
		ProjectRoot:     proj,
		TempDir:         os.TempDir(),
		ExtraWritable:   []string{dotConfig},
		AgentModule:     modules.ClaudeAgent(),
		Network:         NetworkNone,
		AllowSubprocess: true,
	}, bwrapPath)
	_ = resReject.Close()
	if err == nil {
		t.Fatal("applyBwrap should reject ExtraWritable enclosing aide-control secrets")
	}

	// ExtraWritable on ~/.local/share encloses WriteDenied ~/.local/share/aide and
	// must protect trust.json RO while leaving sibling dirs writable and secrets denied.
	policy := Policy{
		Guards:          []string{"aide-control"},
		HomeDir:         home,
		ProjectRoot:     proj,
		TempDir:         os.TempDir(),
		ExtraWritable:   []string{localShare},
		AgentModule:     modules.ClaudeAgent(),
		Network:         NetworkNone,
		AllowSubprocess: true,
	}

	script := `set -e
echo ok > ` + filepath.Join(otherData, "ok.txt") + `
if (echo PWN > ` + trustFile + `) 2>/dev/null; then echo TRUST_WRITABLE; exit 1; fi
if cat ` + secretFile + ` 2>/dev/null; then echo SECRET_READABLE; exit 1; fi
echo PROTECTED_OK`
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = os.Environ()

	res, err := s.applyBwrap(cmd, policy, bwrapPath)
	if err != nil {
		t.Fatalf("applyBwrap: %v", err)
	}
	t.Cleanup(func() { _ = res.Close() })

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bwrap probe failed: %v\noutput: %s", err, out)
	}
	if !strings.Contains(string(out), "PROTECTED_OK") {
		t.Errorf("expected PROTECTED_OK in output, got:\n%s", out)
	}
	if data, rerr := os.ReadFile(trustFile); rerr != nil || string(data) != `{"trusted":true}` {
		t.Errorf("trust.json was modified or unreadable: err=%v data=%q", rerr, data)
	}
}
