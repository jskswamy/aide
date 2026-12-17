package config

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

const appName = "aide"

// configHome returns the base config directory: an absolute $XDG_CONFIG_HOME,
// else ~/.config on all platforms (including macOS, where CLI tools
// conventionally use ~/.config), or "" when no absolute root can be resolved.
func configHome() string {
	return configHomeFrom(os.Getenv("XDG_CONFIG_HOME"), os.UserHomeDir, func() (string, error) {
		u, err := user.Current()
		if err != nil {
			return "", err
		}
		return u.HomeDir, nil
	})
}

func configHomeFrom(xdgConfigHome string, homeFn, passwdHomeFn func() (string, error)) string {
	if trimmed := strings.TrimSpace(xdgConfigHome); trimmed != "" && filepath.IsAbs(trimmed) {
		return filepath.Clean(trimmed)
	}
	var homeErr error
	if homeFn != nil {
		home, err := homeFn()
		if err == nil && filepath.IsAbs(home) {
			return filepath.Join(home, ".config")
		}
		homeErr = err
	}
	if homeFn == nil || homeErr != nil {
		if envHome := strings.TrimSpace(os.Getenv("HOME")); envHome != "" && filepath.IsAbs(envHome) {
			return filepath.Join(envHome, ".config")
		}
	}
	if passwdHomeFn != nil {
		if h, err := passwdHomeFn(); err == nil && filepath.IsAbs(h) {
			return filepath.Join(h, ".config")
		}
	}
	return ""
}

// --- Parameterized variants (testable, explicit base dir) ---

// DirFrom returns the aide config directory under the given absolute base,
// or "" if base is not an absolute path.
// Production callers pass configHome(); tests pass a temp dir.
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
	return DirFrom(configHome())
}

// SecretsDir returns the directory for encrypted secrets files.
// $XDG_CONFIG_HOME/aide/secrets/
func SecretsDir() string {
	return SecretsDirFrom(configHome())
}

// FilePath returns the path to the global config file.
// $XDG_CONFIG_HOME/aide/config.yaml
func FilePath() string {
	return FilePathFrom(configHome())
}

// ProjectConfigFileName is the per-project override filename.
const ProjectConfigFileName = ".aide.yaml"

// ResolveSecretPath resolves a secret name to an absolute path.
// If the value is already absolute, return it as-is.
// Otherwise, resolve relative to SecretsDir().
// Bare names (e.g. "work") get ".enc.yaml" appended automatically.
func ResolveSecretPath(secret string) string {
	return ResolveSecretPathFrom(configHome(), secret)
}
