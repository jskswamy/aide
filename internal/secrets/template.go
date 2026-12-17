package secrets

import (
	"fmt"
	"strings"

	"filippo.io/age/plugin"
)

// LoadSecretsMapWithUI decrypts the sops-encrypted file at storePath using ui
// (defaulting to NonTTYClientUI when nil so hardware prompts never fall back to
// /dev/tty) and returns its plaintext key/value map.
func LoadSecretsMapWithUI(storePath string, ui *plugin.ClientUI) (map[string]string, error) {
	if strings.TrimSpace(storePath) == "" {
		return nil, fmt.Errorf("decrypting secrets: store path cannot be empty")
	}
	resolvedPath, err := resolveSecretsPath(storePath)
	if err != nil {
		return nil, fmt.Errorf("decrypting secrets: %w", err)
	}
	raw, err := DecryptSecretsWithUI(resolvedPath, ui)
	if err != nil {
		return nil, fmt.Errorf("decrypting secrets: %w", err)
	}
	defer ClearMapValues(raw)

	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[k] = string(v)
	}
	return out, nil
}
