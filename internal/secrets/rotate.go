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

	trimmedAdd := make([]string, 0, len(addKeys))
	for _, k := range addKeys {
		trimmed := strings.TrimSpace(k)
		if err := ValidateRecipient(trimmed); err != nil {
			return err
		}
		trimmedAdd = append(trimmedAdd, trimmed)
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

	target := make([]string, 0, len(existing)+len(trimmedAdd))
	targetSet := make(map[string]bool, len(existing)+len(trimmedAdd))
	for _, r := range existing {
		trimmed := strings.TrimSpace(r)
		if removeSet[trimmed] || targetSet[trimmed] {
			continue
		}
		if err := ValidateRecipient(trimmed); err != nil {
			return err
		}
		targetSet[trimmed] = true
		target = append(target, trimmed)
	}
	for _, k := range trimmedAdd {
		if targetSet[k] {
			continue
		}
		targetSet[k] = true
		target = append(target, k)
	}
	if len(target) == 0 {
		return fmt.Errorf("cannot remove all recipients. At least one age key must remain")
	}
	for _, r := range target {
		if _, err := parseRecipientWithUI(r, ui); err != nil {
			return err
		}
	}
	if sameRecipientSet(existing, target) {
		return nil
	}

	return rotateTreeWithUI(storePath, preHash, tree, target, ui)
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

func rotateTreeWithUI(storePath string, preHash [32]byte, tree sops.Tree, target []string, ui *plugin.ClientUI) error {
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
	ageMasters := make(sops.KeyGroup, 0, len(target))
	for _, r := range target {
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
