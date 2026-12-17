package secrets

import (
	"fmt"
	"os"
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
// If relative, joins with $XDG_CONFIG_HOME/aide/secrets/.
func resolveSecretsPath(filePath string) string {
	if filepath.IsAbs(filePath) {
		return filePath
	}

	home, err := os.UserHomeDir()
	if err != nil {
		home = "~"
	}
	return filepath.Join(homepath.XDG(os.Getenv("XDG_CONFIG_HOME"), home, ".config"), "aide", "secrets", filePath)
}
