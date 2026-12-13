//go:build darwin && integration

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func dirExistsInteg(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func TestNixGuard_StatNix(t *testing.T) {
	if !dirExistsInteg("/nix/store") {
		t.Skip("nix not installed")
	}

	runtimeDir := realPath(t, t.TempDir())
	projectDir := realPath(t, t.TempDir())
	homeDir, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy(Paths{ProjectRoot: projectDir, RuntimeDir: runtimeDir, HomeDir: homeDir, TempDir: os.TempDir()}, os.Environ())

	cmd := exec.Command("/usr/bin/stat", "/nix")
	cmd.Env = os.Environ()

	s := NewSandbox()
	if res, err := s.Apply(cmd, policy, runtimeDir); err != nil {
		t.Fatalf("Apply failed: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("stat /nix failed inside sandbox: %v\noutput: %s", err, output)
	}
}

func TestNixGuard_StatRunCurrentSystem(t *testing.T) {
	if !dirExistsInteg("/nix/store") {
		t.Skip("nix not installed")
	}

	runtimeDir := realPath(t, t.TempDir())
	projectDir := realPath(t, t.TempDir())
	homeDir, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy(Paths{ProjectRoot: projectDir, RuntimeDir: runtimeDir, HomeDir: homeDir, TempDir: os.TempDir()}, os.Environ())

	cmd := exec.Command("/usr/bin/stat", "/private/var/run/current-system")
	cmd.Env = os.Environ()

	s := NewSandbox()
	if res, err := s.Apply(cmd, policy, runtimeDir); err != nil {
		t.Fatalf("Apply failed: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("stat /private/var/run/current-system failed inside sandbox: %v\noutput: %s", err, output)
	}
}

func TestNixGuard_GoToolchain(t *testing.T) {
	if !dirExistsInteg("/nix/store") {
		t.Skip("nix not installed")
	}

	goPath := filepath.Join(os.Getenv("HOME"), ".nix-profile", "bin", "go")
	if _, err := os.Stat(goPath); os.IsNotExist(err) {
		t.Skipf("nix go not found at %s", goPath)
	}

	runtimeDir := realPath(t, t.TempDir())
	projectDir := realPath(t, t.TempDir())
	homeDir, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy(Paths{ProjectRoot: projectDir, RuntimeDir: runtimeDir, HomeDir: homeDir, TempDir: os.TempDir()}, os.Environ())

	cmd := exec.Command(goPath, "env", "GOROOT")
	cmd.Dir = projectDir
	cmd.Env = os.Environ()

	s := NewSandbox()
	if res, err := s.Apply(cmd, policy, runtimeDir); err != nil {
		t.Fatalf("Apply failed: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go env GOROOT failed inside sandbox: %v\noutput: %s", err, output)
	}

	if !strings.Contains(string(output), "/nix/store") {
		t.Errorf("expected GOROOT in /nix/store, got: %s", output)
	}
}

func TestNixGuard_DaemonDeniedByDefault(t *testing.T) {
	if _, err := os.Stat("/nix/var/nix/daemon-socket/socket"); err != nil {
		t.Skip("nix-daemon socket not present")
	}
	nixBin, err := exec.LookPath("nix")
	if err != nil {
		t.Skip("nix not in PATH")
	}

	runtimeDir := realPath(t, t.TempDir())
	projectDir := realPath(t, t.TempDir())
	homeDir, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy(Paths{ProjectRoot: projectDir, RuntimeDir: runtimeDir, HomeDir: homeDir, TempDir: os.TempDir()}, os.Environ())

	cmd := exec.Command(nixBin, "store", "ping")
	cmd.Env = os.Environ()

	s := NewSandbox()
	if res, err := s.Apply(cmd, policy, runtimeDir); err != nil {
		t.Fatalf("Apply failed: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected nix store ping to fail when nix capability is disabled; succeeded with:\n%s", output)
	}
}

func TestNixGuard_SiblingAndConfigIsolation(t *testing.T) {
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// Create fixture outside /tmp and /private/var/folders (which system-runtime
	// always grants rw) so Seatbelt's home/sibling isolation is genuinely tested.
	testRoot, err := os.MkdirTemp(realHome, ".aide-nix-integ-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(testRoot) })

	parentDir := filepath.Join(testRoot, "source", "org")
	projectDir := filepath.Join(parentDir, "project")
	siblingDir := filepath.Join(parentDir, "sibling")
	runtimeDir := realPath(t, t.TempDir())

	for _, d := range []string{projectDir, siblingDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	siblingSecret := filepath.Join(siblingDir, "secret.txt")
	if err := os.WriteFile(siblingSecret, []byte("TOP-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}

	policy := DefaultPolicy(Paths{
		ProjectRoot: projectDir,
		RuntimeDir:  runtimeDir,
		HomeDir:     realHome,
		TempDir:     os.TempDir(),
	}, os.Environ())
	policy.Guards = append(policy.Guards, "nix")

	runInSandbox := func(args ...string) (string, error) {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Env = os.Environ()
		s := NewSandbox()
		res, err := s.Apply(cmd, policy, runtimeDir)
		if err != nil {
			t.Fatalf("Apply(%v): %v", args, err)
		}
		defer func() { _ = res.Close() }()
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Ancestor literal allows opendir on parentDir (needed for APFS canonicalization).
	if out, err := runInSandbox("/bin/ls", parentDir); err != nil {
		t.Fatalf("expected ls on ancestor %s to succeed, got %v:\n%s", parentDir, err, out)
	}
	// Sibling directory and file must remain completely unreadable.
	if out, err := runInSandbox("/bin/ls", siblingDir); err == nil {
		t.Fatalf("sibling dir %s must not be listable; got:\n%s", siblingDir, out)
	}
	if out, err := runInSandbox("/bin/cat", siblingSecret); err == nil {
		t.Fatalf("sibling secret %s must not be readable; got:\n%s", siblingSecret, out)
	}
	// Sibling config dir under ~/.config (e.g. ~/.config/gh) must remain unreadable if present.
	ghDir := filepath.Join(realHome, ".config", "gh")
	if info, err := os.Stat(ghDir); err == nil && info.IsDir() {
		if out, err := runInSandbox("/bin/ls", ghDir); err == nil {
			t.Fatalf("~/.config/gh must not be listable; got:\n%s", out)
		}
	}
}

func TestNixGuard_NixEvalAncestorTraversal(t *testing.T) {
	if !dirExistsInteg("/nix/store") {
		t.Skip("nix not installed")
	}
	nixBin, err := exec.LookPath("nix")
	if err != nil {
		t.Skip("nix not in PATH")
	}
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	testRoot, err := os.MkdirTemp(realHome, ".aide-nix-eval-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(testRoot) })

	projectDir := filepath.Join(testRoot, "org", "repo")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "flake.nix"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtimeDir := realPath(t, t.TempDir())
	policy := DefaultPolicy(Paths{
		ProjectRoot: projectDir,
		RuntimeDir:  runtimeDir,
		HomeDir:     realHome,
		TempDir:     os.TempDir(),
	}, os.Environ())
	policy.Guards = append(policy.Guards, "nix")

	cmd := exec.Command(nixBin, "eval", "--impure", "--expr", "builtins.pathExists ./flake.nix")
	cmd.Dir = projectDir
	cmd.Env = os.Environ()

	s := NewSandbox()
	if res, err := s.Apply(cmd, policy, runtimeDir); err != nil {
		t.Fatalf("Apply failed: %v", err)
	} else {
		t.Cleanup(func() { _ = res.Close() })
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("nix eval failed inside sandbox with nix guard: %v\noutput: %s", err, output)
	}
	if !strings.Contains(string(output), "true") {
		t.Errorf("expected 'true' from nix eval, got:\n%s", output)
	}
}
