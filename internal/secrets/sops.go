package secrets

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// parseFlatSecretsYAML unmarshals a flat YAML mapping into string values,
// coercing scalar types (int, int64, float64, bool, nil) and rejecting
// nested maps or sequences.
func parseFlatSecretsYAML(plaintext []byte) (map[string]string, error) {
	var raw map[string]any
	if err := yaml.Unmarshal(plaintext, &raw); err != nil {
		return nil, fmt.Errorf("failed to parse decrypted YAML: %w", err)
	}

	result := make(map[string]string, len(raw))
	for k, v := range raw {
		switch val := v.(type) {
		case string:
			result[k] = val
		case nil:
			result[k] = ""
		case int, int64, float64, bool:
			result[k] = fmt.Sprintf("%v", val)
		default:
			return nil, fmt.Errorf(
				"contains non-string value for key %q, only flat key-value pairs are supported",
				k,
			)
		}
	}
	return result, nil
}

// resolveSecretsPath resolves the file path. If absolute, returns as-is.
// If relative, joins with <configHome>/aide/secrets/ and fails closed if no
// absolute config root can be determined.
func resolveSecretsPath(filePath string) (string, error) {
	return resolveSecretsPathFrom(filePath, os.Getenv("XDG_CONFIG_HOME"), os.UserHomeDir, func() (string, error) {
		u, err := user.Current()
		if err != nil {
			return "", err
		}
		return u.HomeDir, nil
	})
}

func resolveSecretsPathFrom(filePath, xdgConfigHome string, homeFn, passwdHomeFn func() (string, error)) (string, error) {
	if filepath.IsAbs(filePath) {
		return filePath, nil
	}
	cfgHome := resolveConfigHomeFrom(xdgConfigHome, homeFn, passwdHomeFn)
	if cfgHome == "" {
		return "", fmt.Errorf("resolving secrets path %q: cannot determine config directory (set HOME or XDG_CONFIG_HOME)", filePath)
	}
	return filepath.Join(cfgHome, "aide", "secrets", filePath), nil
}

func resolveConfigHomeFrom(xdgConfigHome string, homeFn, passwdHomeFn func() (string, error)) string {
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
