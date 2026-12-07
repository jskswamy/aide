// Aide secrets guard for macOS Seatbelt profiles.
//
// Protects aide's own secrets store from being read or written.

package guards

import (
	"fmt"
	"path/filepath"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

type aideSecretsGuard struct{}

// AideSecretsGuard returns a Guard that denies access to aide's own secrets store.
func AideSecretsGuard() seatbelt.Guard { return &aideSecretsGuard{} }

func (g *aideSecretsGuard) Name() string        { return "aide-secrets" }
func (g *aideSecretsGuard) Type() string        { return "default" }
func (g *aideSecretsGuard) Description() string { return "Blocks access to aide's encrypted secrets" }

func (g *aideSecretsGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil || ctx.HomeDir == "" {
		return seatbelt.GuardResult{}
	}
	result := seatbelt.GuardResult{}
	candidates := []string{filepath.Join(xdgBase(ctx, "XDG_CONFIG_HOME", ".config"), "aide", "secrets")}
	defaultSecretsDir := ctx.HomePath(".config/aide/secrets")
	if candidates[0] != defaultSecretsDir {
		candidates = append(candidates, defaultSecretsDir)
	}

	seen := make(map[string]bool)
	headerAdded := false
	for _, secretsDir := range candidates {
		if !dirExists(secretsDir) {
			continue
		}
		if !headerAdded {
			result.Rules = append(result.Rules, seatbelt.SectionDeny("aide secrets"))
			headerAdded = true
		}
		if !seen[secretsDir] {
			seen[secretsDir] = true
			result.Rules = append(result.Rules, DenyDir(secretsDir)...)
			result.Protected = append(result.Protected, secretsDir)
		}

		// If the secrets dir is symlinked (e.g., to an encrypted external
		// store), the kernel resolves the path on access and our deny rule
		// for the literal symlink path would not fire. Add a deny for the
		// resolved target too so the store is genuinely unreachable from
		// inside the sandbox.
		if resolved := seatbelt.ResolveOrSelf(secretsDir); resolved != secretsDir && !seen[resolved] {
			seen[resolved] = true
			result.Rules = append(result.Rules, DenyDir(resolved)...)
			result.Protected = append(result.Protected, resolved)
		}
	}

	if len(result.Protected) == 0 {
		result.Skipped = append(result.Skipped, fmt.Sprintf("%s not found", defaultSecretsDir))
	}

	return result
}
