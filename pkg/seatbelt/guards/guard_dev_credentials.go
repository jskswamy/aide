package guards

import (
	"fmt"
	"path/filepath"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

type devCredentialsGuard struct{}

// DevCredentialsGuard returns a Guard that denies access to development tool credential files.
func DevCredentialsGuard() seatbelt.Guard { return &devCredentialsGuard{} }

func (g *devCredentialsGuard) Name() string { return "dev-credentials" }
func (g *devCredentialsGuard) Type() string { return "default" }
func (g *devCredentialsGuard) Description() string {
	return "Blocks access to development tool credential files within allowed directories"
}

// credentialPaths lists relative paths under $HOME that contain auth tokens.
// These live inside allowed directories (~/.config/, ~/.cargo/, etc.) so they
// need explicit deny rules.
var credentialPaths = []struct {
	rel   string
	isDir bool
}{
	{".config/gh", true},                 // GitHub CLI OAuth tokens
	{".cargo/credentials.toml", false},   // crates.io publish token
	{".gradle/gradle.properties", false}, // Maven/Artifactory tokens
	{".m2/settings.xml", false},          // Maven repository credentials
	{".config/hub", false},               // Hub CLI GitHub token
	{".config/glab-cli", true},           // GitLab CLI token
	{".pypirc", false},                   // PyPI upload credentials
	{".gem/credentials", false},          // RubyGems push token
	{".git-credentials", false},          // Git plaintext credential store
	{".local/state/tangled", true},       // Tangled CLI OAuth/session secrets
}

// DevCredentialRelPaths returns the home-relative, slash-separated paths
// guarded by dev-credentials.
func DevCredentialRelPaths() []string {
	out := make([]string, len(credentialPaths))
	for i, cred := range credentialPaths {
		out[i] = cred.rel
	}
	return out
}

func (g *devCredentialsGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil || ctx.HomeDir == "" {
		return seatbelt.GuardResult{}
	}
	result := seatbelt.GuardResult{}

	optOut := newOptOutMatcher(ctx)

	seenProtected := make(map[string]bool)
	seenWriteProtected := make(map[string]bool)
	for _, cred := range credentialPaths {
		fullPath := filepath.Join(ctx.HomeDir, cred.rel)

		exists := pathExists(fullPath)
		if cred.isDir {
			exists = dirExists(fullPath)
		}
		// Never opt out a leaf symlink (matches custom_guards and project-secrets):
		// keep both the symlink and any resolved target denied, even when dangling.
		if isLeafSymlink(fullPath) {
			addProtected(&result, seenProtected, fullPath, cred.isDir)
			continue
		}

		lvl := optOut.match(fullPath, cred.isDir)
		if lvl == optOutReadWrite {
			result.Allowed = append(result.Allowed, fullPath)
			continue
		}
		if !exists {
			if lvl == optOutReadOnly {
				addWriteProtected(&result, seenWriteProtected, fullPath, cred.isDir)
			}
			result.Skipped = append(result.Skipped, fmt.Sprintf("%s not found", fullPath))
			continue
		}
		if lvl == optOutReadOnly {
			result.Allowed = append(result.Allowed, fullPath)
			addWriteProtected(&result, seenWriteProtected, fullPath, cred.isDir)
			continue
		}
		addProtected(&result, seenProtected, fullPath, cred.isDir)
	}

	return result
}
