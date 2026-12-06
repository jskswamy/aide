package secrets

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"filippo.io/age/plugin"
	sops "github.com/getsops/sops/v3"
	sopsage "github.com/getsops/sops/v3/age"
	"github.com/getsops/sops/v3/keyservice"
	"github.com/getsops/sops/v3/stores/yaml"

	"github.com/jskswamy/aide/internal/fsutil"
)

// Rotate adds and/or removes age recipients from an existing sops-encrypted
// file without decrypting secret values to disk. Uses a fail-fast non-TTY
// ClientUI so hardware prompts never drop to /dev/tty; interactive callers should
// call RotateKeysWithUI or RotateWithUI.
func Rotate(filePath string, addKeys []string, removeKeys []string) error {
	return RotateKeysWithUI(filePath, addKeys, removeKeys, NonTTYClientUI())
}

// RotateKeysWithUI adds and/or removes age recipients from storePath, routing
// all hardware-key / plugin prompts through ui and writing atomically without
// following symlinks.
func RotateKeysWithUI(storePath string, addKeys, removeKeys []string, ui *plugin.ClientUI) error {
	if strings.TrimSpace(storePath) == "" {
		return errors.New("secrets store path cannot be empty")
	}
	tree, preHash, err := loadEncryptedTreeRegular(storePath)
	if err != nil {
		return err
	}

	for _, k := range addKeys {
		if err := ValidateRecipient(k); err != nil {
			return err
		}
	}
	removeSet := make(map[string]bool, len(removeKeys))
	for _, k := range removeKeys {
		trimmed := strings.TrimSpace(k)
		if err := ValidateRecipient(trimmed); err != nil {
			return err
		}
		removeSet[trimmed] = true
	}

	existing := ageRecipientsFromTree(tree)
	existingSet := make(map[string]bool, len(existing))
	for _, r := range existing {
		existingSet[r] = true
	}

	for k := range removeSet {
		if !existingSet[k] {
			return fmt.Errorf("key %s is not a recipient of this file", k)
		}
	}

	target := make([]string, 0, len(existing)+len(addKeys))
	targetSet := make(map[string]bool, len(existing)+len(addKeys))
	for _, r := range existing {
		if removeSet[r] || targetSet[r] {
			continue
		}
		targetSet[r] = true
		target = append(target, r)
	}
	for _, k := range addKeys {
		trimmed := strings.TrimSpace(k)
		if targetSet[trimmed] {
			continue
		}
		targetSet[trimmed] = true
		target = append(target, trimmed)
	}
	if len(target) == 0 {
		return fmt.Errorf("cannot remove all recipients. At least one age key must remain")
	}

	return rotateTreeWithUI(storePath, preHash, tree, target, ui)
}

// RotateWithUI updates storePath's age recipients to match the given recipients
// list without re-encrypting the secret tree data. Supports both native age1...
// X25519 recipients and plugin recipients (such as age1yubikey1...), suppresses
// SOPS stderr logging, routes plugin prompts through ui (never /dev/tty), and
// writes atomically without following symlinks.
func RotateWithUI(storePath string, recipients []string, ui *plugin.ClientUI) error {
	if strings.TrimSpace(storePath) == "" {
		return errors.New("secrets store path cannot be empty")
	}
	tree, preHash, err := loadEncryptedTreeRegular(storePath)
	if err != nil {
		return err
	}
	normalized, err := normalizeAndValidateRecipients(recipients, ui)
	if err != nil {
		return err
	}
	return rotateTreeWithUI(storePath, preHash, tree, normalized, ui)
}

func loadEncryptedTreeRegular(storePath string) (sops.Tree, [32]byte, error) {
	fileBytes, preHash, existed, err := readRegularStoreFile(storePath)
	if err != nil {
		return sops.Tree{}, [32]byte{}, fmt.Errorf("failed to read file: %w", err)
	}
	if !existed {
		return sops.Tree{}, [32]byte{}, fmt.Errorf("failed to read file: %w", os.ErrNotExist)
	}
	store := &yaml.Store{}
	tree, err := store.LoadEncryptedFile(fileBytes)
	if err != nil {
		return sops.Tree{}, [32]byte{}, fmt.Errorf("failed to load encrypted file: %w", err)
	}
	return tree, preHash, nil
}

func normalizeAndValidateRecipients(recipients []string, ui *plugin.ClientUI) ([]string, error) {
	normalized := make([]string, 0, len(recipients))
	seen := make(map[string]bool, len(recipients))
	for _, r := range recipients {
		trimmed := strings.TrimSpace(r)
		if err := ValidateRecipient(trimmed); err != nil {
			return nil, err
		}
		if _, err := parseRecipientWithUI(trimmed, ui); err != nil {
			return nil, err
		}
		if !seen[trimmed] {
			seen[trimmed] = true
			normalized = append(normalized, trimmed)
		}
	}
	if len(normalized) == 0 {
		return nil, fmt.Errorf("cannot remove all recipients. At least one age key must remain")
	}
	return normalized, nil
}

func ageRecipientsFromTree(tree sops.Tree) []string {
	var out []string
	seen := make(map[string]bool)
	for _, kg := range tree.Metadata.KeyGroups {
		for _, key := range kg {
			if ageKey, ok := key.(*sopsage.MasterKey); ok && !seen[ageKey.Recipient] {
				seen[ageKey.Recipient] = true
				out = append(out, ageKey.Recipient)
			}
		}
	}
	return out
}

func sameRecipientSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	setA := make(map[string]bool, len(a))
	for _, r := range a {
		setA[r] = true
	}
	for _, r := range b {
		if !setA[r] {
			return false
		}
	}
	return true
}

func rotateTreeWithUI(storePath string, preHash [32]byte, tree sops.Tree, recipients []string, ui *plugin.ClientUI) error {
	normalized, err := normalizeAndValidateRecipients(recipients, ui)
	if err != nil {
		return err
	}

	existing := ageRecipientsFromTree(tree)
	if sameRecipientSet(existing, normalized) {
		return nil
	}

	restoreLogs := suppressSopsLogs()
	defer restoreLogs()

	if ui == nil {
		ui = NonTTYClientUI()
	}
	srv := newUIKeyServiceServer(ui)
	svcs := []keyservice.KeyServiceClient{keyservice.NewCustomLocalClient(srv)}

	dataKey, err := tree.Metadata.GetDataKeyWithKeyServices(svcs, nil)
	if err != nil {
		return fmt.Errorf("cannot rotate — unable to decrypt data key: %w", wrapSopsUIErr(srv, err))
	}
	defer clear(dataKey)

	// Build updated key groups, preserving non-age keys in place and placing all
	// target age recipients into the first key group without calling
	// sopsage.MasterKeyFromRecipient (which hardcodes /dev/tty for plugins).
	var updatedKeyGroups []sops.KeyGroup
	ageMasters := make(sops.KeyGroup, 0, len(normalized))
	for _, r := range normalized {
		ageMasters = append(ageMasters, &sopsage.MasterKey{Recipient: r})
	}
	for i, kg := range tree.Metadata.KeyGroups {
		var nonAge sops.KeyGroup
		for _, key := range kg {
			if _, ok := key.(*sopsage.MasterKey); ok {
				continue
			}
			nonAge = append(nonAge, key)
		}
		if i == 0 {
			group0 := make(sops.KeyGroup, 0, len(nonAge)+len(ageMasters))
			group0 = append(group0, nonAge...)
			group0 = append(group0, ageMasters...)
			updatedKeyGroups = append(updatedKeyGroups, group0)
		} else if len(nonAge) > 0 {
			updatedKeyGroups = append(updatedKeyGroups, nonAge)
		}
	}
	if len(updatedKeyGroups) == 0 {
		updatedKeyGroups = []sops.KeyGroup{ageMasters}
	}

	tree.Metadata.KeyGroups = updatedKeyGroups

	errs := tree.Metadata.UpdateMasterKeysWithKeyServices(dataKey, svcs)
	for _, e := range errs {
		if e != nil {
			return fmt.Errorf("failed to update master keys: %w", wrapSopsUIErr(srv, e))
		}
	}

	store := &yaml.Store{}
	output, err := store.EmitEncryptedFile(tree)
	if err != nil {
		return fmt.Errorf("failed to emit encrypted file: %w", err)
	}

	// Optimistic concurrency check: verify store did not change during UI prompts.
	if _, curHash, existed, curErr := readRegularStoreFile(storePath); curErr != nil {
		return curErr
	} else if !existed || curHash != preHash {
		return fmt.Errorf("secret store %q changed on disk during rotation; aborting", storePath)
	}

	if err := fsutil.AtomicWriteNoFollow(storePath, output); err != nil {
		return fmt.Errorf("failed to atomically write rotated file: %w", err)
	}
	return nil
}

// ListRecipients returns the list of age recipient public keys from a
// sops-encrypted file's metadata.
func ListRecipients(filePath string) ([]string, error) {
	fileBytes, _, existed, err := readRegularStoreFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}
	if !existed {
		return nil, fmt.Errorf("failed to read file: %w", os.ErrNotExist)
	}

	store := &yaml.Store{}
	tree, err := store.LoadEncryptedFile(fileBytes)
	if err != nil {
		return nil, fmt.Errorf("failed to load encrypted file: %w", err)
	}

	var recipients []string
	for _, kg := range tree.Metadata.KeyGroups {
		for _, key := range kg {
			if ageKey, ok := key.(*sopsage.MasterKey); ok {
				recipients = append(recipients, ageKey.Recipient)
			}
		}
	}

	return recipients, nil
}
