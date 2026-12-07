package guards_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/testutil"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestAideSecrets_Metadata(t *testing.T) {
	g := guards.AideSecretsGuard()
	if g.Name() != "aide-secrets" {
		t.Errorf("expected Name() = %q, got %q", "aide-secrets", g.Name())
	}
	if g.Type() != "default" {
		t.Errorf("expected Type() = %q, got %q", "default", g.Type())
	}
	if g.Description() == "" {
		t.Error("expected non-empty Description()")
	}
}

func TestAideSecrets_NilContext(t *testing.T) {
	g := guards.AideSecretsGuard()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked on nil context: %v", r)
		}
	}()
	result := g.Rules(nil)
	if len(result.Rules) != 0 {
		t.Error("expected no rules for nil context")
	}
}

func TestAideSecrets_EmptyHomeDir(t *testing.T) {
	g := guards.AideSecretsGuard()
	ctx := &seatbelt.Context{HomeDir: ""}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked on empty HomeDir: %v", r)
		}
	}()
	result := g.Rules(ctx)
	if len(result.Rules) != 0 {
		t.Error("expected no rules for empty HomeDir")
	}
}

func TestAideSecrets_SecretsExist(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	secretsDir := filepath.Join(home, ".config", "aide", "secrets")
	if err := os.MkdirAll(secretsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	g := guards.AideSecretsGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	if !strings.Contains(output, "deny") {
		t.Error("expected deny rules when secrets directory exists")
	}
	if len(result.Protected) == 0 {
		t.Error("expected Protected to list secrets directory")
	}
}

func TestAideSecrets_SecretsMissing(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	g := guards.AideSecretsGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)

	if len(result.Rules) != 0 {
		t.Error("expected no rules when secrets directory doesn't exist")
	}
	if len(result.Skipped) == 0 {
		t.Error("expected Skipped message when secrets directory doesn't exist")
	}
}

// TestAideSecrets_SymlinkedSecretsDir_DeniesResolvedTarget pins the
// symmetric-resolution contract for aide-secrets. If the user's secrets
// directory is a symlink (e.g., to an encrypted volume or an external
// store), the deny rule must cover the kernel-resolved target — otherwise
// writes through the symlink go through and the encrypted store is
// silently writable by the agent.
func TestAideSecrets_SymlinkedSecretsDir_DeniesResolvedTarget(t *testing.T) {
	tmp := testutil.CanonicalTempDir(t)
	home := filepath.Join(tmp, "home")
	_, target := testutil.MakeSymlinkedDir(t, tmp, "home/.config/aide/secrets", "real-secrets-store")

	g := guards.AideSecretsGuard()
	output := renderTestRules(g.Rules(&seatbelt.Context{HomeDir: home}).Rules)

	if !strings.Contains(output, target) {
		t.Errorf("expected deny rule covering resolved secrets target %q in output:\n%s", target, output)
	}
}

func TestAideSecrets_XDGConfigHomeParity(t *testing.T) {
	tmp := testutil.CanonicalTempDir(t)
	home := filepath.Join(tmp, "home")
	xdgCfg := filepath.Join(tmp, "xdg-cfg")
	xdgSecrets := filepath.Join(xdgCfg, "aide", "secrets")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(xdgSecrets, 0o700); err != nil {
		t.Fatal(err)
	}

	g := guards.AideSecretsGuard()

	// Only $XDG_CONFIG_HOME/aide/secrets exists; ~/.config/aide/secrets absent.
	res := g.Rules(&seatbelt.Context{
		HomeDir: home,
		Env:     []string{"XDG_CONFIG_HOME=" + xdgCfg},
	})
	out := renderTestRules(res.Rules)
	if !strings.Contains(out, xdgSecrets) {
		t.Errorf("expected deny rule for XDG secrets %q in output:\n%s", xdgSecrets, out)
	}
	if len(res.Skipped) != 0 {
		t.Errorf("expected empty Skipped when XDG secrets exists, got %v", res.Skipped)
	}
	if len(res.Protected) != 1 || res.Protected[0] != xdgSecrets {
		t.Errorf("Protected = %v, want [%s]", res.Protected, xdgSecrets)
	}

	// Both XDG and default ~/.config/aide/secrets (symlinked) exist -> both protected.
	_, target := testutil.MakeSymlinkedDir(t, tmp, "home/.config/aide/secrets", "real-home-secrets")
	resBoth := g.Rules(&seatbelt.Context{
		HomeDir: home,
		Env:     []string{"XDG_CONFIG_HOME=" + xdgCfg},
	})
	outBoth := renderTestRules(resBoth.Rules)
	for _, want := range []string{xdgSecrets, filepath.Join(home, ".config", "aide", "secrets"), target} {
		if !strings.Contains(outBoth, want) {
			t.Errorf("expected deny rule covering %q in output:\n%s", want, outBoth)
		}
	}
}
