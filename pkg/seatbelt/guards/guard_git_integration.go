package guards

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

type gitIntegrationGuard struct{}

// GitIntegrationGuard returns a guard for read-only access to git configuration files.
func GitIntegrationGuard() seatbelt.Guard { return &gitIntegrationGuard{} }

func (g *gitIntegrationGuard) Name() string { return "git-integration" }
func (g *gitIntegrationGuard) Type() string { return "always" }
func (g *gitIntegrationGuard) Description() string {
	return "Git configuration files (read-only, parsed from gitconfig)"
}

func (g *gitIntegrationGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil {
		return seatbelt.GuardResult{}
	}
	home := ctx.HomeDir
	if home == "" {
		return seatbelt.GuardResult{}
	}

	gcResult := ParseGitConfigWithEnv(home, ctx.ProjectRoot, ctx.EnvLookup)

	var result seatbelt.GuardResult

	if gcResult.GlobalOverride != "" {
		val, _ := ctx.EnvLookup("GIT_CONFIG_GLOBAL")
		result.Overrides = append(result.Overrides, seatbelt.Override{
			EnvVar: "GIT_CONFIG_GLOBAL", Value: strings.TrimSpace(val), DefaultPath: home + "/.gitconfig",
		})
	}
	if gcResult.SystemOverride != "" {
		val, _ := ctx.EnvLookup("GIT_CONFIG_SYSTEM")
		result.Overrides = append(result.Overrides, seatbelt.Override{
			EnvVar: "GIT_CONFIG_SYSTEM", Value: strings.TrimSpace(val), DefaultPath: "/etc/gitconfig",
		})
	}
	for _, w := range gcResult.Warnings {
		if strings.HasPrefix(w, "ignoring invalid ") {
			result.Skipped = append(result.Skipped, "git-integration: "+w)
		}
	}

	// Git Credential Manager's config, read-only, so HTTPS remotes that
	// use it work.
	gcmDir := filepath.Join(home, ".config", "git-credential-manager")
	if dirExists(gcmDir) {
		if sub := seatbelt.HomeSubpath(home, ".config/git-credential-manager"); sub != "" {
			result.Rules = append(result.Rules,
				seatbelt.SectionAllow("Git Credential Manager config (read-only)"),
				seatbelt.AllowRule(fmt.Sprintf("(allow file-read* %s)", sub)),
			)
			result.Readable = append(result.Readable, gcmDir)
		}
	}

	allPaths := gcResult.AllPaths()
	if len(allPaths) == 0 {
		return result
	}

	var pathExprs []string
	var readablePaths []string
	for _, p := range allPaths {
		q, ok := seatbelt.QuoteSBPL(p)
		if !ok {
			result.Skipped = append(result.Skipped,
				fmt.Sprintf("git-integration: skipped path with invalid SBPL characters: %q", p))
			continue
		}
		pathExprs = append(pathExprs, fmt.Sprintf("    (literal %s)", q))
		readablePaths = append(readablePaths, p)
	}

	if len(pathExprs) > 0 {
		result.Rules = append(result.Rules,
			seatbelt.SectionAllow("Git configuration (read-only)"),
			seatbelt.AllowRule(fmt.Sprintf("(allow file-read*\n%s)", strings.Join(pathExprs, "\n"))),
		)
		// Mirror the read-only grant into the structured field so the Linux
		// Landlock backend (which does not parse the Seatbelt s-expression above)
		// grants the same git config files. Without this, git inside the sandbox
		// fails to read ~/.gitconfig and ~/.config/git/* with EACCES.
		result.Readable = append(result.Readable, readablePaths...)
	}

	// GPG signing support: if commit.gpgsign is enabled in any config,
	// allow access to ~/.gnupg (or validated GNUPGHOME under $HOME) for
	// signing commits. Omitted in ReadOnlyWorkspace so headless queries
	// cannot access GPG signing keys or agent sockets.
	if gcResult.GPGSign && !ctx.ReadOnlyWorkspace {
		if gnupgHome := resolveGNUPGHome(home, ctx.EnvLookup, &result.Skipped); gnupgHome != "" {
			if subQ, ok := seatbelt.QuoteSBPL(gnupgHome); ok {
				result.Rules = append(result.Rules,
					seatbelt.SectionAllow("GPG signing for git commits (read-write)"),
					seatbelt.AllowRule(fmt.Sprintf("(allow file-read* file-write*\n    (subpath %s))", subQ)),
				)
				result.Writable = append(result.Writable, gnupgHome)
			}
			// GPG agent unix socket for passphrase caching
			if sockQ, ok := seatbelt.QuoteSBPL(filepath.Join(gnupgHome, "S.gpg-agent")); ok {
				result.Rules = append(result.Rules,
					seatbelt.SectionAllow("GPG agent socket"),
					seatbelt.AllowRule(fmt.Sprintf("(allow network-outbound\n    (remote unix-socket (path-literal %s)))", sockQ)),
				)
			}
		}
	}

	// SSH commit signing: when gpg.format=ssh, git invokes ssh-keygen -Y sign
	// which reads both the private signing key and its .pub sibling. Omitted in
	// ReadOnlyWorkspace so headless queries cannot read private SSH signing keys.
	if strings.EqualFold(gcResult.GPGFormat, "ssh") && !ctx.ReadOnlyWorkspace {
		addSSHSigningRules(&result, home, gcResult.SigningKey)
	}

	return result
}

// addSSHSigningRules appends allow rules for the SSH signing key (and its .pub
// sibling) plus known_hosts. Mitigations baked in:
//
//   - signingKey is read from the parsed global gitconfig (parser does not look
//     at <project>/.git/config), so a malicious repo cannot inject a path.
//   - Symlinks are resolved before emitting the rule.
//   - Paths escaping $HOME are rejected (defense in depth).
//   - Literal "ssh-…" pubkey strings produce no rule (no file to grant).
func addSSHSigningRules(result *seatbelt.GuardResult, home, signingKey string) {
	// known_hosts is needed for ssh host verification on `git push`. Write
	// access supports TOFU: first connect to a new host writes the host key.
	knownHosts := filepath.Join(home, ".ssh", "known_hosts")
	if khQ, ok := seatbelt.QuoteSBPL(knownHosts); ok {
		result.Rules = append(result.Rules,
			seatbelt.SectionAllow("SSH known_hosts for git push (read-write for TOFU)"),
			seatbelt.AllowRule(fmt.Sprintf("(allow file-read* file-write*\n    (literal %s))", khQ)),
		)
		result.Writable = append(result.Writable, knownHosts)
	}

	if strings.ContainsAny(signingKey, "\x00\r\n") {
		result.Skipped = append(result.Skipped, fmt.Sprintf(
			"git-integration: user.signingkey %q contains invalid characters — skipped", signingKey))
		return
	}
	signingKey = strings.TrimSpace(signingKey)
	if signingKey == "" {
		result.Skipped = append(result.Skipped,
			"git-integration: gpg.format=ssh but user.signingkey is empty — no key path to grant")
		return
	}
	// Literal pubkey: nothing to grant; private key lives elsewhere
	// (agent socket, hardware token, etc.) outside this guard's concern.
	if strings.HasPrefix(signingKey, "ssh-") {
		result.Skipped = append(result.Skipped,
			"git-integration: user.signingkey is a literal pubkey string — no file rule emitted")
		return
	}

	// Resolve ~, then symlinks. Strip surrounding quotes if present.
	signingKey = strings.Trim(signingKey, `"`)
	resolved := seatbelt.ExpandHome(signingKey, home)
	if !filepath.IsAbs(resolved) {
		result.Skipped = append(result.Skipped, fmt.Sprintf(
			"git-integration: user.signingkey %q is not an absolute path — skipped", signingKey))
		return
	}
	resolved = filepath.Clean(resolved)
	if isBrokenSymlink(resolved) {
		result.Skipped = append(result.Skipped, fmt.Sprintf(
			"git-integration: user.signingkey %q is a broken symlink — skipped", signingKey))
		return
	}
	resolved = ResolveSymlink(resolved)

	// Defense in depth: refuse to grant on paths outside $HOME. The parser
	// already ignores repo-local .git/config, but if a future change ever
	// allowed it, this stops /etc/shadow-style escapes.
	if !pathUnderHome(resolved, home) {
		result.Skipped = append(result.Skipped, fmt.Sprintf(
			"git-integration: user.signingkey %q resolves outside HOME (%q) — refusing to auto-grant",
			signingKey, resolved))
		return
	}

	priv, pub := splitSigningKeyPaths(resolved)
	for _, p := range []*string{&priv, &pub} {
		if isBrokenSymlink(*p) {
			result.Skipped = append(result.Skipped, fmt.Sprintf(
				"git-integration: user.signingkey %q (derived path %q) is a broken symlink — skipped",
				signingKey, *p))
			return
		}
		r := ResolveSymlink(*p)
		if !pathUnderHome(r, home) {
			result.Skipped = append(result.Skipped, fmt.Sprintf(
				"git-integration: user.signingkey %q (derived path %q) resolves outside HOME (%q) — refusing to auto-grant",
				signingKey, *p, r))
			return
		}
		*p = r
	}
	privQ, privOK := seatbelt.QuoteSBPL(priv)
	pubQ, pubOK := seatbelt.QuoteSBPL(pub)
	if !privOK || !pubOK {
		result.Skipped = append(result.Skipped, fmt.Sprintf(
			"git-integration: user.signingkey %q contains invalid SBPL characters — skipped", signingKey))
		return
	}
	result.Rules = append(result.Rules,
		seatbelt.SectionAllow(fmt.Sprintf("SSH commit signing key (read-only) — auto-granted because gpg.format=ssh, user.signingkey=%q", signingKey)),
		seatbelt.AllowRule(fmt.Sprintf("(allow file-read*\n    (literal %s)\n    (literal %s))", privQ, pubQ)),
	)
	result.Readable = append(result.Readable, priv, pub)
}

// splitSigningKeyPaths returns (privateKeyPath, publicKeyPath). git accepts
// either the private or .pub form in user.signingkey; ssh-keygen -Y sign reads
// both. Strip/append .pub as needed so we always grant both.
func splitSigningKeyPaths(path string) (priv, pub string) {
	if priv, ok := strings.CutSuffix(path, ".pub"); ok {
		return priv, path
	}
	return path, path + ".pub"
}

// validateGNUPGDir verifies that raw is an absolute, non-broken path whose
// resolved target is strictly inside home (never home itself) and safe to
// quote in SBPL.
func validateGNUPGDir(raw, home string) (string, bool) {
	if !filepath.IsAbs(raw) || isBrokenSymlink(raw) {
		return "", false
	}
	resolved := ResolveSymlink(raw)
	if !pathUnderHome(resolved, home) || seatbelt.ResolveNearest(resolved) == seatbelt.ResolveNearest(home) {
		return "", false
	}
	if _, ok := seatbelt.QuoteSBPL(resolved); !ok {
		return "", false
	}
	return resolved, true
}

// resolveGNUPGHome returns the validated GNUPGHOME directory strictly inside
// home, or falls back to validated ~/.gnupg when GNUPGHOME is unset or invalid.
// If the fallback ~/.gnupg itself resolves to home, outside home, or is a
// broken symlink, it records a skipped warning and returns "" (fail closed).
func resolveGNUPGHome(home string, envLookup func(string) (string, bool), skipped *[]string) string {
	defaultPath := filepath.Join(home, ".gnupg")
	defaultDir, defaultOK := validateGNUPGDir(defaultPath, home)
	fallback := func() string {
		if !defaultOK {
			if skipped != nil {
				*skipped = append(*skipped, fmt.Sprintf(
					"git-integration: default %q resolves to HOME, outside HOME, or is broken — skipping GPG grant",
					defaultPath))
			}
			return ""
		}
		return defaultDir
	}

	if envLookup == nil {
		return fallback()
	}
	val, ok := envLookup("GNUPGHOME")
	if !ok || val == "" {
		return fallback()
	}
	reject := func() string {
		if skipped != nil {
			*skipped = append(*skipped, fmt.Sprintf(
				"git-integration: GNUPGHOME %q is invalid or resolves outside HOME — falling back to ~/.gnupg",
				val))
		}
		return fallback()
	}
	if strings.ContainsAny(val, "\x00\r\n") {
		return reject()
	}
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return reject()
	}
	expanded := seatbelt.ExpandHome(trimmed, home)
	resolved, ok := validateGNUPGDir(expanded, home)
	if !ok {
		return reject()
	}
	return resolved
}

// pathUnderHome reports whether resolved is the same as home or a descendant.
// Both inputs should be absolute; ResolveNearest normalizes existing symlink
// prefixes (such as /var -> /private/var on macOS) even when the leaf path does
// not yet exist, while also catching symlinked ancestor directories escaping home.
func pathUnderHome(resolved, home string) bool {
	if home == "" {
		return false
	}
	resolvedTarget := seatbelt.ResolveNearest(resolved)
	resolvedHome := seatbelt.ResolveNearest(home)
	return isWithinBase(resolvedHome, resolvedTarget)
}
