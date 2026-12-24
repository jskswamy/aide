// Project secrets guard for macOS Seatbelt profiles.
//
// Blocks access to .env files within the project tree and denies writes to
// .git/hooks to prevent hook injection attacks.

package guards

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

// Exact lowercase placeholder template filenames exempt from project-secrets
// denies when they are regular single-link files.
var envTemplateNames = map[string]bool{
	".env.example":  true,
	".env.sample":   true,
	".env.template": true,
	".env.dist":     true,
}

// Directories to always skip during project scanning.
var skipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true,
	"__pycache__": true, ".venv": true, "venv": true,
	".tox": true, ".eggs": true, "dist": true, "build": true,
}

type projectSecretsGuard struct{}

// ProjectSecretsGuard returns a Guard that denies access to .env files and
// denies writes to .git/hooks within the project root.
func ProjectSecretsGuard() seatbelt.Guard { return &projectSecretsGuard{} }

func (g *projectSecretsGuard) Name() string { return "project-secrets" }
func (g *projectSecretsGuard) Type() string { return "default" }
func (g *projectSecretsGuard) Description() string {
	return "Blocks access to .env files and denies writes to .git/hooks"
}

func (g *projectSecretsGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil {
		return seatbelt.GuardResult{}
	}
	result := seatbelt.GuardResult{}
	if ctx.ProjectRoot == "" {
		return result
	}

	optOut := newOptOutMatcher(ctx)

	// Scan for .env* and .envrc files
	seenProtected := make(map[string]bool)
	seenWriteProtected := make(map[string]bool)
	denyWriteOnly := func(p string) {
		result.Allowed = append(result.Allowed, p)
		for _, v := range pathVariants(p) {
			if seenWriteProtected[v] {
				continue
			}
			seenWriteProtected[v] = true
			result.WriteProtected = append(result.WriteProtected, v)
			if rule := writeOnlyDenyRule(v, false); rule.String() != "" {
				result.Rules = append(result.Rules, rule)
			}
		}
	}
	envFiles := scanEnvFiles(ctx.ProjectRoot)
	for _, f := range envFiles {
		lvl := optOut.match(f, false)
		if isEnvTemplateFile(filepath.Base(f)) && isRegularSingleLink(f) {
			if lvl == optOutReadOnly {
				denyWriteOnly(f)
				continue
			}
			result.Skipped = append(result.Skipped, fmt.Sprintf("%s (env template)", f))
			continue
		}
		switch lvl {
		case optOutNone:
		case optOutReadWrite:
			result.Allowed = append(result.Allowed, f)
			continue
		case optOutReadOnly:
			denyWriteOnly(f)
			continue
		}
		for _, v := range pathVariants(f) {
			if seenProtected[v] {
				continue
			}
			seenProtected[v] = true
			result.Protected = append(result.Protected, v)
			rules := DenyFile(v)
			if len(rules) == 0 {
				continue
			}
			result.Rules = append(result.Rules, rules...)
		}
	}

	// Deny writes to .git/hooks/
	hooksDir := filepath.Join(ctx.ProjectRoot, ".git", "hooks")
	if dirExists(hooksDir) {
		result.Protected = append(result.Protected, hooksDir)
		if rule := seatbelt.DenySubpath(hooksDir, "file-write*"); rule.String() != "" {
			result.Rules = append(result.Rules, rule)
		}
	}

	return result
}

// scanEnvFiles walks the project root for .env* and .envrc files,
// skipping known non-project directories.
func scanEnvFiles(root string) []string {
	var found []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // skip unreadable
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if isEnvFile(d.Name()) {
			found = append(found, path)
		}
		return nil
	})
	return found
}

func isEnvTemplateFile(name string) bool {
	return envTemplateNames[name]
}

func isEnvFile(name string) bool {
	lower := strings.ToLower(name)
	if lower == ".envrc" {
		return true
	}
	if lower == ".env" || strings.HasPrefix(lower, ".env.") {
		return true
	}
	return false
}
