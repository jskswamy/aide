package secrets

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"filippo.io/age/plugin"
	"github.com/getsops/sops/v3"
	"github.com/getsops/sops/v3/aes"
	sopsage "github.com/getsops/sops/v3/age"
	"github.com/getsops/sops/v3/keyservice"
	"github.com/getsops/sops/v3/stores/yaml"
	yamlpkg "gopkg.in/yaml.v3"

	"github.com/jskswamy/aide/internal/fsutil"
)

// namePattern matches valid secret names: alphanumeric, hyphens, underscores.
var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

// yamlTemplate is the template written to temp files for the editor.
const yamlTemplate = `# aide secrets file: %s
# Add your secrets as key: value pairs.
# These keys are referenced in config.yaml as {{ .secrets.<key> }}
#
# Example:
#   anthropic_api_key: sk-ant-...
#   openai_api_key: sk-...
`

// Manager handles the full lifecycle of sops-encrypted secrets files.
type Manager struct {
	secretsDir string
	runtimeDir string
	editor     EditorRunner
}

// NewManager creates a new secrets Manager.
func NewManager(secretsDir, runtimeDir string) *Manager {
	return &Manager{
		secretsDir: secretsDir,
		runtimeDir: runtimeDir,
		editor:     &RealEditorRunner{},
	}
}

// Editor returns the Manager's configured EditorRunner (defaulting to RealEditorRunner).
func (m *Manager) Editor() EditorRunner {
	if m != nil && m.editor != nil {
		return m.editor
	}
	return &RealEditorRunner{}
}

// PrepareCreateTemp validates name, checks that secrets/<name>.enc.yaml does
// not already exist, and writes the editor template to a 0o700 temp file,
// returning the temp file path and cleanup function.
func (m *Manager) PrepareCreateTemp(name, secretsDir string) (tmpFile string, cleanup func(), err error) {
	if err := validateName(name); err != nil {
		return "", func() {}, err
	}
	targetPath := filepath.Join(secretsDir, name+".enc.yaml")
	if _, err := os.Stat(targetPath); err == nil {
		return "", func() {}, fmt.Errorf("secrets/%s.enc.yaml already exists, use 'aide secrets edit %s' to modify it", name, name)
	}
	tmpDir, cleanup, err := m.secureTempDir("aide-secrets-")
	if err != nil {
		return "", func() {}, fmt.Errorf("failed to create temp directory: %w", err)
	}
	tmpFile = filepath.Join(tmpDir, name+".yaml")
	template := fmt.Sprintf(yamlTemplate, name)
	if err := os.WriteFile(tmpFile, []byte(template), 0o600); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("failed to write template: %w", err)
	}
	return tmpFile, cleanup, nil
}

// Create creates a new encrypted secrets file by opening $EDITOR.
func (m *Manager) Create(name, secretsDir, agePublicKey string) error {
	return m.CreateWithUI(name, secretsDir, agePublicKey, NonTTYClientUI())
}

// CreateWithUI creates a new encrypted secrets file by opening $EDITOR and
// routing any encryption confirmation/plugin prompts through ui.
func (m *Manager) CreateWithUI(name, secretsDir, agePublicKey string, ui *plugin.ClientUI) error {
	tmpFile, cleanup, err := m.PrepareCreateTemp(name, secretsDir)
	if err != nil {
		return err
	}
	defer cleanup()

	editorBin := resolveEditor()
	if err := m.Editor().Run(editorBin, []string{tmpFile}, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return fmt.Errorf("editor exited with error: %w", err)
	}

	content, err := os.ReadFile(tmpFile) // #nosec G304 -- temp file owned by current user
	if err != nil {
		return fmt.Errorf("failed to read edited file: %w", err)
	}
	defer clear(content)

	return m.CreateFromContentWithUI(name, secretsDir, agePublicKey, content, ui)
}

// CreateFromContent creates an encrypted secrets file from the given plaintext
// content bytes. This is the testable core that skips the editor interaction.
func (m *Manager) CreateFromContent(name, secretsDir, agePublicKey string, content []byte) error {
	return m.CreateFromContentWithUI(name, secretsDir, agePublicKey, content, NonTTYClientUI())
}

// CreateFromContentWithUI creates an encrypted secrets file from plaintext
// YAML content using uiKeyServiceServer bound to ui (never /dev/tty) and writes
// atomically without following symlinks.
func (m *Manager) CreateFromContentWithUI(name, secretsDir, agePublicKey string, content []byte, ui *plugin.ClientUI) error {
	if err := validateName(name); err != nil {
		return err
	}

	targetPath := filepath.Join(secretsDir, name+".enc.yaml")
	if _, _, existed, err := readRegularStoreFile(targetPath); err != nil {
		return err
	} else if existed {
		return fmt.Errorf("secrets/%s.enc.yaml already exists, use 'aide secrets edit %s' to modify it", name, name)
	}

	if err := ValidateCreateContent(content); err != nil {
		return err
	}

	encrypted, err := encryptWithAgeUI(content, agePublicKey, ui)
	if err != nil {
		return fmt.Errorf("sops encryption failed: %w", err)
	}

	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return fmt.Errorf("failed to create secrets directory: %w", err)
	}

	if err := fsutil.AtomicWriteNoFollow(targetPath, encrypted); err != nil {
		return fmt.Errorf("failed to write encrypted file: %w", err)
	}

	return nil
}

// ValidateCreateContent validates plaintext YAML before encryption so syntax or
// empty-file errors fail immediately prior to triggering hardware key prompts.
func ValidateCreateContent(content []byte) error {
	if err := validateContent(content); err != nil {
		return err
	}
	return validateFlatYAML(content)
}

// validateName checks that a secrets name is safe for use as a filename.
func validateName(name string) error {
	if name == "" {
		return fmt.Errorf("invalid secrets name: name cannot be empty")
	}
	if !namePattern.MatchString(name) {
		return fmt.Errorf("invalid secrets name %q, use alphanumeric, hyphens, underscores only", name)
	}
	return nil
}

// validateContent checks that content is not empty or comment-only.
func validateContent(content []byte) error {
	trimmed := strings.TrimSpace(string(content))
	if trimmed == "" {
		return fmt.Errorf("no secrets entered, aborting")
	}

	// Check if all non-empty lines are comments.
	hasNonComment := false
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			hasNonComment = true
			break
		}
	}
	if !hasNonComment {
		return fmt.Errorf("no secrets entered, aborting")
	}

	return nil
}

// validateFlatYAML validates that content is a flat key-value YAML map.
func validateFlatYAML(content []byte) error {
	var raw interface{}
	if err := yamlpkg.Unmarshal(content, &raw); err != nil {
		return fmt.Errorf("invalid YAML: %w", err)
	}

	m, ok := raw.(map[string]interface{})
	if !ok {
		return fmt.Errorf("secrets file must be a flat key-value YAML map")
	}

	for k, v := range m {
		switch v.(type) {
		case string, int, int64, float64, bool, nil:
			// OK: scalar types.
		default:
			return fmt.Errorf("secrets file must be a flat key-value YAML map (key %q has non-scalar value)", k)
		}
	}

	return nil
}

// encryptWithAge encrypts plaintext YAML content using sops with the given
// age public key as the recipient via NonTTYClientUI (never /dev/tty).
func encryptWithAge(plaintext []byte, agePublicKey string) ([]byte, error) {
	return encryptWithAgeUI(plaintext, agePublicKey, NonTTYClientUI())
}

// encryptWithAgeUI encrypts plaintext YAML content using sops with the given
// age public key as the recipient via uiKeyServiceServer bound to ui.
func encryptWithAgeUI(plaintext []byte, agePublicKey string, ui *plugin.ClientUI) ([]byte, error) {
	trimmed := strings.TrimSpace(agePublicKey)
	if ui == nil {
		ui = NonTTYClientUI()
	}
	if _, err := parseRecipientWithUI(trimmed, ui); err != nil {
		return nil, fmt.Errorf("invalid age public key: %w", err)
	}
	restoreLogs := suppressSopsLogs()
	defer restoreLogs()

	srv := newUIKeyServiceServer(ui)
	client := keyservice.NewCustomLocalClient(srv)
	encrypted, err := encryptWithKeyGroupsWithServices(
		plaintext,
		[]sops.KeyGroup{{&sopsage.MasterKey{Recipient: trimmed}}},
		[]keyservice.KeyServiceClient{client},
	)
	return encrypted, wrapSopsUIErr(srv, err)
}

// EditResult describes key additions and removals produced by an interactive
// secrets edit session.
type EditResult struct {
	Added   []string
	Removed []string
	Changed bool
}

// EditSession holds decrypted state and the temporary editor file between
// PrepareEditWithUI and CommitWithUI so a single decryption prompt serves the
// entire edit + diff lifecycle and $EDITOR can run outside any active TUI.
type EditSession struct {
	manager     *Manager
	name        string
	srcPath     string
	tmpFile     string
	cleanup     func()
	preReadHash [32]byte
	keyGroups   []sops.KeyGroup
	origKeys    map[string]bool
	origNormSHA [32]byte
}

// TempFile returns the path of the temporary YAML file prepared for the editor.
func (s *EditSession) TempFile() string {
	if s == nil {
		return ""
	}
	return s.tmpFile
}

// RunEditor launches the configured editor against the prepared temp file.
func (s *EditSession) RunEditor(stdin io.Reader, stdout, stderr io.Writer) error {
	if s == nil {
		return errors.New("nil edit session")
	}
	editorBin := resolveEditor()
	if err := s.manager.Editor().Run(editorBin, []string{s.tmpFile}, stdin, stdout, stderr); err != nil {
		return fmt.Errorf("editor exited with error: %w", err)
	}
	return nil
}

// Close deletes the secure temporary directory containing any edited plaintext.
func (s *EditSession) Close() {
	if s != nil && s.cleanup != nil {
		s.cleanup()
	}
}

// PrepareEditWithUI validates name, decrypts secrets/<name>.enc.yaml once
// using ui, stages the plaintext YAML into a 0o700 temp directory, and
// returns an EditSession for editing and single-pass CommitWithUI.
func (m *Manager) PrepareEditWithUI(name, secretsDir string, ui *plugin.ClientUI) (*EditSession, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}

	srcPath := filepath.Join(secretsDir, name+".enc.yaml")
	existingBytes, preHash, existed, err := readRegularStoreFile(srcPath)
	if err != nil {
		return nil, err
	}
	if !existed {
		return nil, fmt.Errorf("secrets/%s.enc.yaml not found, use 'aide secrets create %s' to create it", name, name)
	}

	restoreLogs := suppressSopsLogs()
	defer restoreLogs()

	if ui == nil {
		ui = NonTTYClientUI()
	}
	srv := newUIKeyServiceServer(ui)
	client := keyservice.NewCustomLocalClient(srv)
	encTree, existingMap, err := decryptStoreWithUIServer(existingBytes, client, srv)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt %s: %w", name, err)
	}
	defer ClearMapValues(existingMap)

	plaintext, err := marshalSecretsYAML(existingMap)
	if err != nil {
		return nil, fmt.Errorf("serializing %s: %w", name, err)
	}
	defer clear(plaintext)

	tmpDir, cleanup, err := m.secureTempDir("aide-secrets-")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp directory: %w", err)
	}

	tmpFile := filepath.Join(tmpDir, name+".yaml")
	if err := os.WriteFile(tmpFile, plaintext, 0o600); err != nil {
		cleanup()
		return nil, fmt.Errorf("failed to write temp file: %w", err)
	}

	origKeys := make(map[string]bool, len(existingMap))
	for k := range existingMap {
		origKeys[k] = true
	}

	return &EditSession{
		manager:     m,
		name:        name,
		srcPath:     srcPath,
		tmpFile:     tmpFile,
		cleanup:     cleanup,
		preReadHash: preHash,
		keyGroups:   encTree.Metadata.KeyGroups,
		origKeys:    origKeys,
		origNormSHA: sha256.Sum256(plaintext),
	}, nil
}

// CommitWithUI validates the edited temp file, computes key additions/removals
// without re-decrypting the store, and if values changed, verifies the store
// has not changed on disk and re-encrypts via ui before atomic write.
func (s *EditSession) CommitWithUI(ui *plugin.ClientUI) (EditResult, error) {
	if s == nil {
		return EditResult{}, errors.New("nil edit session")
	}

	newContent, err := os.ReadFile(s.tmpFile) // #nosec G304 -- temp file owned by current user
	if err != nil {
		return EditResult{}, fmt.Errorf("failed to read edited file: %w", err)
	}
	defer clear(newContent)

	if err := ValidateCreateContent(newContent); err != nil {
		return EditResult{}, err
	}

	newFlat, err := parseFlatSecretsYAML(newContent)
	if err != nil {
		return EditResult{}, err
	}

	newBytes := make(map[string][]byte, len(newFlat))
	for k, v := range newFlat {
		newBytes[k] = []byte(v)
	}
	defer ClearMapValues(newBytes)

	normYAML, err := marshalSecretsYAML(newBytes)
	if err != nil {
		return EditResult{}, fmt.Errorf("serializing edited secrets: %w", err)
	}
	defer clear(normYAML)

	if sha256.Sum256(normYAML) == s.origNormSHA {
		return EditResult{Changed: false}, nil
	}

	res := diffKeySets(s.origKeys, newBytes)
	res.Changed = true

	// Optimistic concurrency check before prompting / re-encrypting.
	if _, curHash, existed, curErr := readRegularStoreFile(s.srcPath); curErr != nil {
		return EditResult{}, curErr
	} else if !existed {
		return EditResult{}, fmt.Errorf("secrets/%s.enc.yaml disappeared during edit", s.name)
	} else if curHash != s.preReadHash {
		return EditResult{}, fmt.Errorf("secrets/%s.enc.yaml changed on disk during edit; aborting to avoid overwriting concurrent changes", s.name)
	}

	restoreLogs := suppressSopsLogs()
	defer restoreLogs()

	if ui == nil {
		ui = NonTTYClientUI()
	}
	srv := newUIKeyServiceServer(ui)
	svcs := []keyservice.KeyServiceClient{keyservice.NewCustomLocalClient(srv)}
	encrypted, err := encryptWithKeyGroupsWithServices(normYAML, s.keyGroups, svcs)
	if err != nil {
		return EditResult{}, fmt.Errorf("sops re-encryption failed: %w", wrapSopsUIErr(srv, err))
	}

	if err := fsutil.AtomicWriteNoFollow(s.srcPath, encrypted); err != nil {
		return EditResult{}, fmt.Errorf("failed to atomically write encrypted file: %w", err)
	}
	return res, nil
}

func diffKeySets(before map[string]bool, after map[string][]byte) EditResult {
	var added, removed []string
	for k := range after {
		if !before[k] {
			added = append(added, k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			removed = append(removed, k)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return EditResult{Added: added, Removed: removed}
}

// Edit decrypts a secrets file to a secure temp file, opens $EDITOR,
// re-encrypts on save, and removes the temp file on exit.
func (m *Manager) Edit(name, secretsDir string) error {
	_, err := m.EditWithUI(name, secretsDir, NonTTYClientUI())
	return err
}

// EditWithUI runs a single-pass decrypt -> $EDITOR -> re-encrypt cycle
// routing any plugin prompts through ui and returning the added/removed key diff.
func (m *Manager) EditWithUI(name, secretsDir string, ui *plugin.ClientUI) (EditResult, error) {
	sess, err := m.PrepareEditWithUI(name, secretsDir, ui)
	if err != nil {
		return EditResult{}, err
	}
	defer sess.Close()

	if err := sess.RunEditor(os.Stdin, os.Stdout, os.Stderr); err != nil {
		return EditResult{}, err
	}
	return sess.CommitWithUI(ui)
}

// EditFromContent re-encrypts a secrets file with newContent, preserving
// the original recipients. This is the testable core that skips the editor.
func (m *Manager) EditFromContent(name, secretsDir string, newContent []byte) error {
	if err := validateName(name); err != nil {
		return err
	}

	srcPath := filepath.Join(secretsDir, name+".enc.yaml")
	if _, _, existed, err := readRegularStoreFile(srcPath); err != nil {
		return err
	} else if !existed {
		return fmt.Errorf("secrets/%s.enc.yaml not found, use 'aide secrets create %s' to create it", name, name)
	}

	if err := ValidateCreateContent(newContent); err != nil {
		return err
	}

	tmpDir, cleanup, err := m.secureTempDir("aide-secrets-")
	if err != nil {
		return fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer cleanup()

	tmpFile := filepath.Join(tmpDir, name+".yaml")
	if err := os.WriteFile(tmpFile, newContent, 0o600); err != nil {
		return fmt.Errorf("failed to write temp file: %w", err)
	}

	return reencryptInPlaceWithUI(srcPath, newContent, NonTTYClientUI())
}

// encryptWithKeyGroupsWithServices encrypts plaintext YAML content using sops
// with the given key groups and key service clients.
func encryptWithKeyGroupsWithServices(plaintext []byte, keyGroups []sops.KeyGroup, svcs []keyservice.KeyServiceClient) ([]byte, error) {
	store := &yaml.Store{}

	// Parse plaintext into sops branches.
	branches, err := store.LoadPlainFile(plaintext)
	if err != nil {
		return nil, fmt.Errorf("failed to parse YAML for encryption: %w", err)
	}

	// Create sops tree with the existing key groups.
	tree := sops.Tree{
		Branches: branches,
		Metadata: sops.Metadata{
			KeyGroups:         keyGroups,
			UnencryptedSuffix: "_unencrypted",
			Version:           "3.12.2",
		},
	}

	// GenerateDataKeyWithKeyServices generates a random 32-byte data key and
	// encrypts it for all master keys via UpdateMasterKeysWithKeyServices once.
	// Avoiding a second UpdateMasterKeysWithKeyServices call prevents spawning
	// age plugins (e.g. hardware token prompts) twice.
	dataKey, errs := tree.GenerateDataKeyWithKeyServices(svcs)
	if len(errs) > 0 {
		return nil, fmt.Errorf("failed to generate data key: %v", errs)
	}
	defer clear(dataKey)

	cipher := aes.NewCipher()
	unencryptedMac, err := tree.Encrypt(dataKey, cipher)
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt: %w", err)
	}

	encryptedMac, err := cipher.Encrypt(unencryptedMac, dataKey, tree.Metadata.LastModified.Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt MAC: %w", err)
	}
	tree.Metadata.MessageAuthenticationCode = encryptedMac

	encrypted, err := store.EmitEncryptedFile(tree)
	if err != nil {
		return nil, fmt.Errorf("failed to serialize encrypted file: %w", err)
	}

	return encrypted, nil
}

// resolveEditor returns the editor command from $EDITOR, $VISUAL, or "vi".
func resolveEditor() string {
	if editor := os.Getenv("EDITOR"); editor != "" {
		return editor
	}
	if editor := os.Getenv("VISUAL"); editor != "" {
		return editor
	}
	return "vi"
}

// secureTempDir creates a 0700 temp directory inside runtimeDir.
func (m *Manager) secureTempDir(prefix string) (string, func(), error) {
	baseDir := m.runtimeDir
	if baseDir == "" {
		baseDir = os.TempDir()
	}

	tmpDir, err := os.MkdirTemp(baseDir, prefix)
	if err != nil {
		return "", func() {}, err
	}

	// #nosec G302 -- 0700 required for owner to traverse directory
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", func() {}, err
	}

	cleanup := func() {
		_ = os.RemoveAll(tmpDir)
	}

	return tmpDir, cleanup, nil
}

// SetKeys sets all entries in kv in the store storeName under secretsDir
// in a single decrypt/encrypt pass without an editor and without staging
// plaintext on disk. Uses NonTTYClientUI; interactive callers should use SetKeysWithUI.
func (m *Manager) SetKeys(storeName, secretsDir string, kv map[string]string, explicitAgePubKey string) error {
	byteKV := make(map[string][]byte, len(kv))
	for k, v := range kv {
		byteKV[k] = []byte(v)
	}
	defer ClearMapValues(byteKV)
	return m.SetKeysWithUI(storeName, secretsDir, byteKV, explicitAgePubKey, NonTTYClientUI())
}

// SetKeysWithUI sets all entries in kv in storeName under secretsDir in a
// single decrypt/encrypt pass, routing all hardware-key / plugin prompts
// through ui and writing atomically without following symlinks.
func (m *Manager) SetKeysWithUI(storeName, secretsDir string, kv map[string][]byte, explicitAgePubKey string, ui *plugin.ClientUI) error {
	if err := validateName(storeName); err != nil {
		return err
	}
	if len(kv) == 0 {
		return fmt.Errorf("no keys provided")
	}
	for k := range kv {
		if k == "" {
			return errors.New("secret key name cannot be empty")
		}
	}

	path := filepath.Join(secretsDir, storeName+".enc.yaml")
	_, _, existed, err := readRegularStoreFile(path)
	if err != nil {
		return err
	}

	var recipients []string
	if !existed {
		recipient := strings.TrimSpace(explicitAgePubKey)
		if recipient == "" {
			identity, err := DiscoverAgeKey()
			if err != nil {
				return err
			}
			if recipient, err = identity.Recipient(); err != nil {
				return err
			}
		}
		recipients = []string{recipient}
	}

	prepared, preReadHash, _, err := PrepareKeysWithUI(path, kv, recipients, ui)
	if err != nil {
		return err
	}

	_, curHash, curExisted, curErr := readRegularStoreFile(path)
	if curErr != nil {
		return curErr
	}
	if existed {
		if !curExisted || curHash != preReadHash {
			return fmt.Errorf("secret store %q changed on disk during update; aborting", path)
		}
	} else if curExisted {
		return fmt.Errorf("secret store %q was created concurrently during update; aborting", path)
	}

	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return fmt.Errorf("failed to create secrets directory: %w", err)
	}
	if err := fsutil.AtomicWriteNoFollow(path, prepared); err != nil {
		return fmt.Errorf("failed to write encrypted file: %w", err)
	}
	return nil
}

// SetKey sets key to value in the store storeName under secretsDir
// without an editor and without writing plaintext anywhere.
func (m *Manager) SetKey(storeName, secretsDir, key, value, explicitAgePubKey string) error {
	return m.SetKeys(storeName, secretsDir, map[string]string{key: value}, explicitAgePubKey)
}

// SetKeyWithUI sets key to value in storeName under secretsDir via ui without
// staging plaintext on disk.
func (m *Manager) SetKeyWithUI(storeName, secretsDir, key string, value []byte, explicitAgePubKey string, ui *plugin.ClientUI) error {
	return m.SetKeysWithUI(storeName, secretsDir, map[string][]byte{key: value}, explicitAgePubKey, ui)
}

// ReplaceKey is SetKey that can be undone: restore puts the store file
// back exactly as it was (the previous encrypted bytes, so the old value
// returns without decrypting), or removes it when ReplaceKey created it.
func (m *Manager) ReplaceKey(storeName, secretsDir, key, value, explicitAgePubKey string) (restore func() error, err error) {
	return m.ReplaceKeyWithUI(storeName, secretsDir, key, value, explicitAgePubKey, NonTTYClientUI())
}

// ReplaceKeyWithUI is ReplaceKey routed through ui (never /dev/tty) and using
// symlink-safe atomic writes for both update and rollback restore.
func (m *Manager) ReplaceKeyWithUI(storeName, secretsDir, key, value, explicitAgePubKey string, ui *plugin.ClientUI) (restore func() error, err error) {
	if err := validateName(storeName); err != nil {
		return nil, err
	}
	path := filepath.Join(secretsDir, storeName+".enc.yaml")
	prev, _, existed, err := readRegularStoreFile(path)
	if err != nil {
		return nil, err
	}
	valBytes := []byte(value)
	defer clear(valBytes)

	if err := m.SetKeyWithUI(storeName, secretsDir, key, valBytes, explicitAgePubKey, ui); err != nil {
		return nil, err
	}
	return func() error {
		if existed {
			return fsutil.AtomicWriteNoFollow(path, prev)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}, nil
}

// DeleteKey removes key from the store storeName under secretsDir.
func (m *Manager) DeleteKey(storeName, secretsDir, key string) error {
	return m.DeleteKeyWithUI(storeName, secretsDir, key, NonTTYClientUI())
}

// DeleteKeyWithUI removes key from storeName under secretsDir, routing any
// plugin prompts through ui and never staging plaintext on disk.
func (m *Manager) DeleteKeyWithUI(storeName, secretsDir, key string, ui *plugin.ClientUI) error {
	if err := validateName(storeName); err != nil {
		return err
	}
	path := filepath.Join(secretsDir, storeName+".enc.yaml")
	existingBytes, preHash, existed, err := readRegularStoreFile(path)
	if err != nil {
		return err
	}
	if !existed {
		return nil
	}

	restoreLogs := suppressSopsLogs()
	defer restoreLogs()

	if ui == nil {
		ui = NonTTYClientUI()
	}
	srv := newUIKeyServiceServer(ui)
	client := keyservice.NewCustomLocalClient(srv)
	encTree, existingMap, err := decryptStoreWithUIServer(existingBytes, client, srv)
	if err != nil {
		return err
	}
	defer ClearMapValues(existingMap)

	if _, ok := existingMap[key]; !ok {
		return nil
	}
	delete(existingMap, key)

	if len(existingMap) == 0 {
		if _, curHash, curExisted, curErr := readRegularStoreFile(path); curErr != nil {
			return curErr
		} else if curExisted && curHash != preHash {
			return fmt.Errorf("secret store %q changed on disk during delete; aborting", path)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}

	plaintext, err := marshalSecretsYAML(existingMap)
	if err != nil {
		return fmt.Errorf("serializing secrets: %w", err)
	}
	defer clear(plaintext)

	svcs := []keyservice.KeyServiceClient{client}
	encrypted, err := encryptWithKeyGroupsWithServices(plaintext, encTree.Metadata.KeyGroups, svcs)
	if err != nil {
		return fmt.Errorf("sops re-encryption failed: %w", wrapSopsUIErr(srv, err))
	}

	if _, curHash, curExisted, curErr := readRegularStoreFile(path); curErr != nil {
		return curErr
	} else if !curExisted || curHash != preHash {
		return fmt.Errorf("secret store %q changed on disk during delete; aborting", path)
	}

	if err := fsutil.AtomicWriteNoFollow(path, encrypted); err != nil {
		return fmt.Errorf("failed to atomically write encrypted file: %w", err)
	}
	return nil
}

// reencryptInPlaceWithUI encrypts content for the recipients of the store at
// path via ui and atomically replaces it without following symlinks.
func reencryptInPlaceWithUI(path string, content []byte, ui *plugin.ClientUI) error {
	fileBytes, preHash, existed, err := readRegularStoreFile(path)
	if err != nil {
		return fmt.Errorf("failed to read encrypted file: %w", err)
	}
	if !existed {
		return fmt.Errorf("failed to read encrypted file: %w", os.ErrNotExist)
	}
	encTree, err := (&yaml.Store{}).LoadEncryptedFile(fileBytes)
	if err != nil {
		return fmt.Errorf("failed to load encrypted file metadata: %w", err)
	}

	restoreLogs := suppressSopsLogs()
	defer restoreLogs()

	if ui == nil {
		ui = NonTTYClientUI()
	}
	srv := newUIKeyServiceServer(ui)
	svcs := []keyservice.KeyServiceClient{keyservice.NewCustomLocalClient(srv)}
	encrypted, err := encryptWithKeyGroupsWithServices(content, encTree.Metadata.KeyGroups, svcs)
	if err != nil {
		return fmt.Errorf("sops re-encryption failed: %w", wrapSopsUIErr(srv, err))
	}
	if _, curHash, curExisted, curErr := readRegularStoreFile(path); curErr != nil {
		return curErr
	} else if !curExisted || curHash != preHash {
		return fmt.Errorf("secret store %q changed on disk during update; aborting", path)
	}
	if err := fsutil.AtomicWriteNoFollow(path, encrypted); err != nil {
		return fmt.Errorf("failed to atomically write encrypted file: %w", err)
	}
	return nil
}
