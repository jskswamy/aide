package guards_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// nixStoreOverride sets TestNixStoreDir to a fake store dir for the duration
// of the test and restores it on cleanup.
func nixStoreOverride(t *testing.T, dir string) {
	t.Helper()
	orig := *guards.TestNixStoreDir
	*guards.TestNixStoreDir = dir
	t.Cleanup(func() { *guards.TestNixStoreDir = orig })
}

// TestGuard_NixToolchain_ReadOnlyProfileAndDaemonDeny verifies the narrowed
// baseline: only ~/.nix-profile is readable (nothing writable), and the
// nix-daemon socket is explicitly denied when AllowNixDaemon is false.
func TestGuard_NixToolchain_ReadOnlyProfileAndDaemonDeny(t *testing.T) {
	nixStoreOverride(t, t.TempDir())

	home := t.TempDir()
	g := guards.NixToolchainGuard()
	result := g.Rules(&seatbelt.Context{HomeDir: home})

	wantReadable := filepath.Join(home, ".nix-profile")
	if !slices.Contains(result.Readable, wantReadable) {
		t.Errorf("expected %q in result.Readable; got %v", wantReadable, result.Readable)
	}
	if len(result.Writable) != 0 {
		t.Errorf("expected empty result.Writable for read-only nix-toolchain, got %v", result.Writable)
	}
	for _, excluded := range []string{
		filepath.Join(home, ".config", "nix"),
		filepath.Join(home, ".nix-defexpr"),
		filepath.Join(home, ".local", "state", "nix"),
		filepath.Join(home, ".cache", "nix"),
	} {
		if slices.Contains(result.Readable, excluded) || slices.Contains(result.Writable, excluded) {
			t.Errorf("path %q must not be granted by always nix-toolchain guard", excluded)
		}
	}

	output := renderTestRules(result.Rules)
	if !strings.Contains(output, "(deny network-outbound") || !strings.Contains(output, "/nix/var/nix/daemon-socket/socket") {
		t.Errorf("expected explicit deny rule for nix-daemon socket when AllowNixDaemon=false; got:\n%s", output)
	}
	if !slices.Contains(result.Protected, "/nix/var/nix/daemon-socket/socket") {
		t.Errorf("expected nix-daemon socket in result.Protected for Linux parity; got %v", result.Protected)
	}
	if strings.Contains(output, "file-write*") {
		t.Errorf("nix-toolchain must not emit file-write* rules; got:\n%s", output)
	}
	if strings.Contains(output, ".config/nix") || strings.Contains(output, ".nix-defexpr") {
		t.Errorf("nix-toolchain must not grant .config/nix or .nix-defexpr; got:\n%s", output)
	}
}

// TestGuard_NixToolchain_AllowsDaemonWhenOptedIn verifies that setting
// AllowNixDaemon omits the daemon-socket deny rule.
func TestGuard_NixToolchain_AllowsDaemonWhenOptedIn(t *testing.T) {
	nixStoreOverride(t, t.TempDir())

	home := t.TempDir()
	g := guards.NixToolchainGuard()
	result := g.Rules(&seatbelt.Context{HomeDir: home, AllowNixDaemon: true})

	output := renderTestRules(result.Rules)
	if strings.Contains(output, "(deny network-outbound") {
		t.Errorf("expected no daemon-socket deny when AllowNixDaemon=true; got:\n%s", output)
	}
	if !strings.Contains(output, ".nix-profile") {
		t.Errorf("expected .nix-profile read rule; got:\n%s", output)
	}
}

// TestGuard_NixToolchain_EmptyHomeDirStillDeniesDaemon ensures that an empty
// HomeDir skips ~/.nix-profile without dropping the nix-daemon deny rule.
func TestGuard_NixToolchain_EmptyHomeDirStillDeniesDaemon(t *testing.T) {
	nixStoreOverride(t, t.TempDir())

	g := guards.NixToolchainGuard()
	result := g.Rules(&seatbelt.Context{HomeDir: ""})

	if len(result.Readable) != 0 {
		t.Errorf("expected no Readable entries when HomeDir is empty, got %v", result.Readable)
	}
	output := renderTestRules(result.Rules)
	if !strings.Contains(output, "(deny network-outbound") || !strings.Contains(output, "/nix/var/nix/daemon-socket/socket") {
		t.Errorf("expected daemon-socket deny even when HomeDir is empty; got:\n%s", output)
	}
}

// TestGuard_NixToolchain_SkippedWhenNixNotInstalled verifies the guard returns
// a Skipped entry and no rules when the nix store is absent.
func TestGuard_NixToolchain_SkippedWhenNixNotInstalled(t *testing.T) {
	nixStoreOverride(t, "/nonexistent/nix/store")

	g := guards.NixToolchainGuard()
	result := g.Rules(&seatbelt.Context{HomeDir: t.TempDir()})

	if len(result.Rules) != 0 {
		t.Error("expected no Rules when nix store absent")
	}
	if len(result.Skipped) == 0 {
		t.Error("expected Skipped entry when nix store absent")
	}
	if len(result.Writable) != 0 || len(result.Readable) != 0 {
		t.Error("expected no Writable/Readable when nix not installed")
	}
}
