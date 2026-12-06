package secrets

import (
	"fmt"
	"strings"

	"filippo.io/age/plugin"
)

// LoadSecretsMap discovers the local age identity and decrypts the
// sops-encrypted file at secretsPath, returning its plaintext
// key/value map. Shared by `aide launch` (env injection at process
// start) and `aide sync` (MCP server env template resolution) —
// previously each independently reimplemented this discover+decrypt
// sequence.
func LoadSecretsMap(secretsPath string) (map[string]string, error) {
	identity, err := DiscoverAgeKey()
	if err != nil {
		return nil, fmt.Errorf("discovering age key: %w", err)
	}
	secretsMap, err := DecryptSecretsFile(secretsPath, identity)
	if err != nil {
		return nil, fmt.Errorf("decrypting secrets: %w", err)
	}
	return secretsMap, nil
}

// LoadSecretsMapWithUI decrypts the sops-encrypted file at storePath using ui
// (defaulting to NonTTYClientUI when nil so hardware prompts never fall back to
// /dev/tty) and returns its plaintext key/value map.
func LoadSecretsMapWithUI(storePath string, ui *plugin.ClientUI) (map[string]string, error) {
	if strings.TrimSpace(storePath) == "" {
		return nil, fmt.Errorf("decrypting secrets: store path cannot be empty")
	}
	raw, err := DecryptSecretsWithUI(resolveSecretsPath(storePath), ui)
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
