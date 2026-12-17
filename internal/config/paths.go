package config

import (
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/internal/homepath"
)

const appName = "aide"

// --- Parameterized variants (testable, explicit base dir) ---

// DirFrom returns the aide config directory under the given absolute base,
// or "" if base is not an absolute path.
// Production callers pass homepath.ConfigHome(); tests pass a temp dir.
func DirFrom(base string) string {
	if !filepath.IsAbs(base) {
		return ""
	}
	return filepath.Join(base, appName)
}

// SecretsDirFrom returns the secrets directory under the given absolute base,
// or "" if base is not an absolute path.
func SecretsDirFrom(base string) string {
	dir := DirFrom(base)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "secrets")
}

// FilePathFrom returns the global config file path under the given absolute base,
// or "" if base is not an absolute path.
func FilePathFrom(base string) string {
	dir := DirFrom(base)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "config.yaml")
}

// ProfileFilePath returns the path to a specific profile YAML file inside configDir.
func ProfileFilePath(configDir, name string) string {
	return filepath.Join(configDir, "profiles", name+".yaml")
}

// ResolveSecretPathFrom resolves a secret name to an absolute path.
// If the value is already absolute, return it as-is.
// Otherwise, resolve relative to SecretsDirFrom(base), returning "" when base
// is not an absolute path.
// Bare names (e.g. "work") get ".enc.yaml" appended automatically.
func ResolveSecretPathFrom(base, secret string) string {
	if filepath.IsAbs(secret) {
		return secret
	}
	sdir := SecretsDirFrom(base)
	if sdir == "" {
		return ""
	}
	if !strings.HasSuffix(secret, ".enc.yaml") {
		secret += ".enc.yaml"
	}
	return filepath.Join(sdir, secret)
}

// --- Convenience wrappers ---

// Dir returns the aide config directory.
// $XDG_CONFIG_HOME/aide/ (typically ~/.config/aide/)
// Everything lives here: config.yaml and secrets/ (DD-6).
func Dir() string {
	return DirFrom(homepath.ConfigHome())
}

// SecretsDir returns the directory for encrypted secrets files.
// $XDG_CONFIG_HOME/aide/secrets/
func SecretsDir() string {
	return SecretsDirFrom(homepath.ConfigHome())
}

// FilePath returns the path to the global config file.
// $XDG_CONFIG_HOME/aide/config.yaml
func FilePath() string {
	return FilePathFrom(homepath.ConfigHome())
}

// ProjectConfigFileName is the per-project override filename.
const ProjectConfigFileName = ".aide.yaml"

// ResolveSecretPath resolves a secret name to an absolute path.
// If the value is already absolute, return it as-is.
// Otherwise, resolve relative to SecretsDir().
// Bare names (e.g. "work") get ".enc.yaml" appended automatically.
func ResolveSecretPath(secret string) string {
	return ResolveSecretPathFrom(homepath.ConfigHome(), secret)
}
