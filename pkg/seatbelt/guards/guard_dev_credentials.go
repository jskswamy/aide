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
}

func (g *devCredentialsGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil || ctx.HomeDir == "" {
		return seatbelt.GuardResult{}
	}
	result := seatbelt.GuardResult{}

	// Build opt-out set from ExtraReadable and ExtraWritable
	optOut := make(map[string]bool)
	for _, p := range ctx.ExtraReadable {
		optOut[p] = true
	}
	for _, p := range ctx.ExtraWritable {
		optOut[p] = true
	}

	seenProtected := make(map[string]bool)
	for _, cred := range credentialPaths {
		fullPath := filepath.Join(ctx.HomeDir, cred.rel)

		// Never opt out a leaf symlink; keep both the symlink and any
		// resolved target denied, even when dangling.
		if isLeafSymlink(fullPath) {
			addProtected(&result, seenProtected, fullPath, cred.isDir)
			continue
		}

		if optOut[fullPath] {
			result.Allowed = append(result.Allowed, fullPath)
			continue
		}

		exists := pathExists(fullPath)
		if cred.isDir {
			exists = dirExists(fullPath)
		}
		if !exists {
			result.Skipped = append(result.Skipped,
				fmt.Sprintf("%s not found", fullPath))
			continue
		}
		addProtected(&result, seenProtected, fullPath, cred.isDir)
	}

	return result
}
