package secrets

import (
	"fmt"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/jskswamy/aide/internal/homepath"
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
	return resolveSecretsPathFrom(filePath, homepath.ConfigHome())
}

func resolveSecretsPathFrom(filePath, cfgHome string) (string, error) {
	if filepath.IsAbs(filePath) {
		return filePath, nil
	}
	if cfgHome == "" || !filepath.IsAbs(cfgHome) {
		return "", fmt.Errorf("resolving secrets path %q: cannot determine config directory (set HOME or XDG_CONFIG_HOME)", filePath)
	}
	return filepath.Join(cfgHome, "aide", "secrets", filePath), nil
}
