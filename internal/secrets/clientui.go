package secrets

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"filippo.io/age/armor"
	"filippo.io/age/plugin"
	"github.com/getsops/sops/v3"
	"github.com/getsops/sops/v3/aes"
	sopsage "github.com/getsops/sops/v3/age"
	"github.com/getsops/sops/v3/keyservice"
	sopslogging "github.com/getsops/sops/v3/logging"
	sopsyaml "github.com/getsops/sops/v3/stores/yaml"
	yamlpkg "gopkg.in/yaml.v3"

	"github.com/jskswamy/aide/internal/yamlnode"
)

var (
	sopsLogMu       sync.Mutex
	sopsLogSuppress int

	// ErrNoTTYPrompt is returned when an age plugin requires user interaction
	// (PIN, confirmation, or touch) in a non-interactive / headless context.
	ErrNoTTYPrompt = errors.New("hardware key prompt requires an interactive terminal (TTY)")
)

type clientUICtxKey struct{}

// WithClientUI attaches ui to ctx so downstream secret operations can prompt
// via the active TUI instead of falling back to /dev/tty.
func WithClientUI(ctx context.Context, ui *plugin.ClientUI) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, clientUICtxKey{}, ui)
}

// ClientUIFromContext retrieves an attached *plugin.ClientUI from ctx.
func ClientUIFromContext(ctx context.Context) (*plugin.ClientUI, bool) {
	if ctx == nil {
		return nil, false
	}
	ui, ok := ctx.Value(clientUICtxKey{}).(*plugin.ClientUI)
	return ui, ok && ui != nil
}

// NonTTYClientUI returns a *plugin.ClientUI that fails fast without touching
// /dev/tty whenever an age plugin requests user interaction.
func NonTTYClientUI() *plugin.ClientUI {
	return &plugin.ClientUI{
		DisplayMessage: func(name, message string) error {
			return fmt.Errorf("%w (%s: %s)", ErrNoTTYPrompt, name, strings.TrimSpace(message))
		},
		RequestValue: func(name, prompt string, _ bool) (string, error) {
			return "", fmt.Errorf("%w (%s: %s)", ErrNoTTYPrompt, name, strings.TrimSpace(prompt))
		},
		Confirm: func(name, prompt, _, _ string) (bool, error) {
			return false, fmt.Errorf("%w (%s: %s)", ErrNoTTYPrompt, name, strings.TrimSpace(prompt))
		},
	}
}

// suppressSopsLogs silences all SOPS logrus loggers while at least one
// UI-driven SOPS operation is active. Transitions 0 -> 1 redirect output to
// io.Discard and 1 -> 0 restore os.Stderr. Never reads l.Out directly so
// concurrent t.Parallel() -race tests remain race-free.
func suppressSopsLogs() func() {
	sopsLogMu.Lock()
	sopsLogSuppress++
	if sopsLogSuppress == 1 {
		for _, l := range sopslogging.Loggers {
			l.SetOutput(io.Discard)
		}
	}
	sopsLogMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			sopsLogMu.Lock()
			sopsLogSuppress--
			if sopsLogSuppress == 0 {
				for _, l := range sopslogging.Loggers {
					l.SetOutput(os.Stderr)
				}
			}
			sopsLogMu.Unlock()
		})
	}
}

// uiKeyServiceServer is a local keyservice.KeyServiceServer that handles age
// Encrypt and Decrypt requests using a caller-supplied *plugin.ClientUI,
// preventing SOPS from ever falling back to its hardcoded pluginTerminalUI
// (/dev/tty). Non-age keys (KMS, PGP, Vault, etc.) delegate to the embedded
// default keyservice.Server.
type uiKeyServiceServer struct {
	keyservice.Server
	ui        *plugin.ClientUI
	mu        sync.Mutex
	lastUIErr error
}

func newUIKeyServiceServer(ui *plugin.ClientUI) *uiKeyServiceServer {
	if ui == nil {
		ui = NonTTYClientUI()
	}
	srv := &uiKeyServiceServer{}
	wrapped := *ui
	if ui.DisplayMessage != nil {
		orig := ui.DisplayMessage
		wrapped.DisplayMessage = func(name, message string) error {
			err := orig(name, message)
			srv.recordUIErr(err)
			return err
		}
	}
	if ui.RequestValue != nil {
		orig := ui.RequestValue
		wrapped.RequestValue = func(name, prompt string, secret bool) (string, error) {
			val, err := orig(name, prompt, secret)
			srv.recordUIErr(err)
			return val, err
		}
	}
	if ui.Confirm != nil {
		orig := ui.Confirm
		wrapped.Confirm = func(name, prompt, yes, no string) (bool, error) {
			ok, err := orig(name, prompt, yes, no)
			srv.recordUIErr(err)
			return ok, err
		}
	}
	srv.ui = &wrapped
	return srv
}

func (s *uiKeyServiceServer) recordUIErr(err error) {
	if err == nil || s == nil {
		return
	}
	s.mu.Lock()
	if s.lastUIErr == nil {
		s.lastUIErr = err
	}
	s.mu.Unlock()
}

func (s *uiKeyServiceServer) uiErr() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastUIErr
}

func wrapSopsUIErr(srv *uiKeyServiceServer, err error) error {
	if err == nil || srv == nil {
		return err
	}
	if uerr := srv.uiErr(); uerr != nil && !errors.Is(err, uerr) {
		return fmt.Errorf("%w: %w", uerr, err)
	}
	return err
}

// sopsErrorDetail extracts the detailed error message from a sops decryption
// error. If the error implements sops.UserError, the detailed per-key failure
// information is returned instead of the terse summary.
func sopsErrorDetail(err error) string {
	var ue sops.UserError
	if errors.As(err, &ue) {
		return ue.UserError()
	}
	return err.Error()
}

// Encrypt overrides age key encryption to route plugin recipients through s.ui.
func (s *uiKeyServiceServer) Encrypt(ctx context.Context, req *keyservice.EncryptRequest) (*keyservice.EncryptResponse, error) {
	if req.GetKey() != nil {
		if ak, ok := req.Key.KeyType.(*keyservice.Key_AgeKey); ok {
			ct, err := s.encryptAge(ak.AgeKey.GetRecipient(), req.Plaintext)
			if err != nil {
				return nil, err
			}
			return &keyservice.EncryptResponse{Ciphertext: ct}, nil
		}
	}
	return s.Server.Encrypt(ctx, req)
}

// Decrypt overrides age key decryption to load identities directly and route
// plugin identities through s.ui.
func (s *uiKeyServiceServer) Decrypt(ctx context.Context, req *keyservice.DecryptRequest) (*keyservice.DecryptResponse, error) {
	if req.GetKey() != nil {
		if ak, ok := req.Key.KeyType.(*keyservice.Key_AgeKey); ok {
			pt, err := s.decryptAge(ak.AgeKey.GetRecipient(), req.Ciphertext)
			if err != nil {
				return nil, err
			}
			return &keyservice.DecryptResponse{Plaintext: pt}, nil
		}
	}
	return s.Server.Decrypt(ctx, req)
}

// parseRecipientWithUI parses a native or plugin age recipient string, binding
// plugin recipients to ui rather than SOPS's hardcoded pluginTerminalUI.
func parseRecipientWithUI(recipient string, ui *plugin.ClientUI) (age.Recipient, error) {
	recipient = strings.TrimSpace(recipient)
	if ui == nil {
		ui = NonTTYClientUI()
	}
	switch {
	case strings.HasPrefix(recipient, "age1pq1"):
		r, err := age.ParseHybridRecipient(recipient)
		if err != nil {
			return nil, fmt.Errorf("failed to parse age PQ recipient: %w", err)
		}
		return r, nil
	case strings.HasPrefix(recipient, "age1") && strings.Count(recipient, "1") > 1:
		r, err := plugin.NewRecipient(recipient, ui)
		if err != nil {
			return nil, fmt.Errorf("failed to parse age plugin recipient: %w", err)
		}
		return r, nil
	case strings.HasPrefix(recipient, "age1"):
		r, err := age.ParseX25519Recipient(recipient)
		if err != nil {
			return nil, fmt.Errorf("failed to parse age X25519 recipient: %w", err)
		}
		return r, nil
	case strings.HasPrefix(recipient, "ssh-"):
		r, err := agessh.ParseRecipient(recipient)
		if err != nil {
			return nil, fmt.Errorf("failed to parse age-ssh recipient: %w", err)
		}
		return r, nil
	default:
		return nil, fmt.Errorf("unknown age recipient type: %q", recipient)
	}
}

func (s *uiKeyServiceServer) encryptAge(recipient string, dataKey []byte) ([]byte, error) {
	r, err := parseRecipientWithUI(recipient, s.ui)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	aw := armor.NewWriter(&buf)
	w, err := age.Encrypt(aw, r)
	if err != nil {
		return nil, fmt.Errorf("failed to create age encryption writer: %w", err)
	}
	if _, err := w.Write(dataKey); err != nil {
		return nil, fmt.Errorf("failed to encrypt sops data key with age: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("failed to finalize age encryption: %w", err)
	}
	if err := aw.Close(); err != nil {
		return nil, fmt.Errorf("failed to finalize armored age output: %w", err)
	}
	return buf.Bytes(), nil
}

func (s *uiKeyServiceServer) decryptAge(recipient string, ciphertext []byte) ([]byte, error) {
	identities, loadErrs := loadAgeIdentitiesWithUI(recipient, s.ui)
	if len(identities) == 0 {
		if len(loadErrs) > 0 {
			return nil, fmt.Errorf("no age identities available for decryption (%s)", strings.Join(loadErrs, "; "))
		}
		return nil, errors.New("no age identities available for decryption (check SOPS_AGE_KEY, SOPS_AGE_KEY_FILE, or keys.txt)")
	}

	ar := armor.NewReader(bytes.NewReader(ciphertext))
	r, err := age.Decrypt(ar, identities...)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt sops data key with age: %w", err)
	}
	pt, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("failed to read age-decrypted data key: %w", err)
	}
	return pt, nil
}

// loadAgeIdentitiesWithUI loads age identities from SOPS_AGE_KEY,
// SOPS_AGE_KEY_FILE, and default keys.txt paths without ever invoking SOPS's
// ParsedIdentities.Import (which hardcodes pluginTerminalUI).
//
// Returned identities are ordered deterministically:
//  1. Software X25519 (AGE-SECRET-KEY-1) and PQ hybrid (AGE-SECRET-KEY-PQ-1)
//  2. Explicit AGE-PLUGIN-... identities bound to ui
//  3. Implicit plugin.NewIdentityWithoutData("yubikey", ui) last, ONLY when
//     age-plugin-yubikey is on PATH, recipient starts with "age1yubikey1",
//     and no explicit AGE-PLUGIN-YUBIKEY-... entry was parsed.
func loadAgeIdentitiesWithUI(recipient string, ui *plugin.ClientUI) ([]age.Identity, []string) {
	if ui == nil {
		ui = NonTTYClientUI()
	}

	var softwareIDs []age.Identity
	var pluginIDs []age.Identity
	var loadErrs []string
	var hasExplicitYubiKey bool
	seenLines := make(map[string]bool)
	seenPaths := make(map[string]bool)

	parseReader := func(r io.Reader, source string) {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if seenLines[line] {
				continue
			}
			seenLines[line] = true

			switch {
			case strings.HasPrefix(line, "AGE-SECRET-KEY-PQ-1"):
				id, err := age.ParseHybridIdentity(line)
				if err != nil {
					loadErrs = append(loadErrs, fmt.Sprintf("%s: %v", source, err))
					continue
				}
				softwareIDs = append(softwareIDs, id)
			case strings.HasPrefix(line, "AGE-SECRET-KEY-1"):
				id, err := age.ParseX25519Identity(line)
				if err != nil {
					loadErrs = append(loadErrs, fmt.Sprintf("%s: %v", source, err))
					continue
				}
				softwareIDs = append(softwareIDs, id)
			case strings.HasPrefix(line, "AGE-PLUGIN-"):
				id, err := plugin.NewIdentity(line, ui)
				if err != nil {
					loadErrs = append(loadErrs, fmt.Sprintf("%s: %v", source, err))
					continue
				}
				if id.Name() == "yubikey" {
					hasExplicitYubiKey = true
				}
				pluginIDs = append(pluginIDs, id)
			}
		}
		if err := sc.Err(); err != nil {
			loadErrs = append(loadErrs, fmt.Sprintf("%s: %v", source, err))
		}
	}

	if val := os.Getenv(sopsage.SopsAgeKeyEnv); strings.TrimSpace(val) != "" {
		parseReader(strings.NewReader(val), sopsage.SopsAgeKeyEnv)
	}

	if path := strings.TrimSpace(os.Getenv(sopsage.SopsAgeKeyFileEnv)); path != "" {
		seenPaths[path] = true
		f, err := os.Open(path) // #nosec G304 -- user-configured SOPS_AGE_KEY_FILE
		if err != nil {
			loadErrs = append(loadErrs, fmt.Sprintf("%s (%s): %v", sopsage.SopsAgeKeyFileEnv, path, err))
		} else {
			parseReader(f, path)
			_ = f.Close()
		}
	}

	for _, path := range defaultKeyPaths() {
		if seenPaths[path] || !fileReadable(path) {
			continue
		}
		seenPaths[path] = true
		f, err := os.Open(path) // #nosec G304 -- OS-canonical or XDG default age key file
		if err != nil {
			loadErrs = append(loadErrs, fmt.Sprintf("%s: %v", path, err))
			continue
		}
		parseReader(f, path)
		_ = f.Close()
	}

	parsedIDs := make([]age.Identity, 0, len(softwareIDs)+len(pluginIDs)+1)
	parsedIDs = append(parsedIDs, softwareIDs...)
	parsedIDs = append(parsedIDs, pluginIDs...)

	if !hasExplicitYubiKey && strings.HasPrefix(strings.TrimSpace(recipient), "age1yubikey1") {
		if _, err := exec.LookPath("age-plugin-yubikey"); err == nil {
			if ykID, err := plugin.NewIdentityWithoutData("yubikey", ui); err == nil {
				parsedIDs = append(parsedIDs, ykID)
			}
		}
	}

	return parsedIDs, loadErrs
}

// PrepareKeysWithUI prepares an encrypted SOPS YAML payload for storePath with
// the secret entries in kv merged in, routing all age plugin prompts through ui
// and suppressing SOPS logrus stderr output for the duration of the call.
//
// If storePath exists, PrepareKeysWithUI reads it, records its SHA-256 in
// preReadHash, sets existed=true, decrypts existing keys via a custom local
// key service, merges kv on top, and re-encrypts reusing the store's existing
// SOPS metadata key groups.
//
// If storePath does not exist, existed is false, recipients must be non-empty,
// and kv is encrypted for those recipients.
//
// PrepareKeysWithUI does not write storePath to disk; the caller is responsible
// for atomic persistence and optimistic-concurrency checks against preReadHash.
func PrepareKeysWithUI(
	storePath string,
	kv map[string][]byte,
	recipients []string,
	ui *plugin.ClientUI,
) (prepared []byte, preReadHash [32]byte, existed bool, err error) {
	if strings.TrimSpace(storePath) == "" {
		return nil, [32]byte{}, false, errors.New("secrets store path cannot be empty")
	}
	if len(kv) == 0 {
		return nil, [32]byte{}, false, errors.New("no keys provided")
	}
	for k := range kv {
		if k == "" {
			return nil, [32]byte{}, false, errors.New("secret key name cannot be empty")
		}
	}

	restoreLogs := suppressSopsLogs()
	defer restoreLogs()

	if ui == nil {
		ui = NonTTYClientUI()
	}
	srv := newUIKeyServiceServer(ui)
	client := keyservice.NewCustomLocalClient(srv)
	svcs := []keyservice.KeyServiceClient{client}

	existingBytes, hash, found, err := readRegularStoreFile(storePath)
	if err != nil {
		return nil, [32]byte{}, false, err
	}

	if found {
		existed = true
		preReadHash = hash

		encTree, existingMap, decErr := decryptStoreWithUIServer(existingBytes, client, srv)
		if decErr != nil {
			return nil, [32]byte{}, true, decErr
		}
		defer ClearMapValues(existingMap)

		merged := make(map[string][]byte, len(existingMap)+len(kv))
		for k, v := range existingMap {
			merged[k] = v
		}
		for k, v := range kv {
			merged[k] = v
		}

		plaintext, marshalErr := marshalSecretsYAML(merged)
		if marshalErr != nil {
			return nil, [32]byte{}, true, fmt.Errorf("serializing secrets: %w", marshalErr)
		}
		defer clear(plaintext)

		prepared, err = encryptWithKeyGroupsWithServices(plaintext, encTree.Metadata.KeyGroups, svcs)
		if err != nil {
			return nil, [32]byte{}, true, fmt.Errorf("sops re-encryption failed: %w", wrapSopsUIErr(srv, err))
		}
		return prepared, preReadHash, true, nil
	}

	// New store: require non-empty recipients.
	if len(recipients) == 0 {
		return nil, [32]byte{}, false, errors.New("at least one age recipient is required to create a new secrets store")
	}

	keyGroup := make(sops.KeyGroup, 0, len(recipients))
	for _, r := range recipients {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			return nil, [32]byte{}, false, errors.New("age recipient cannot be empty")
		}
		if _, parseErr := parseRecipientWithUI(trimmed, ui); parseErr != nil {
			return nil, [32]byte{}, false, fmt.Errorf("invalid age recipient %q: %w", trimmed, parseErr)
		}
		keyGroup = append(keyGroup, &sopsage.MasterKey{Recipient: trimmed})
	}

	plaintext, marshalErr := marshalSecretsYAML(kv)
	if marshalErr != nil {
		return nil, [32]byte{}, false, fmt.Errorf("serializing secrets: %w", marshalErr)
	}
	defer clear(plaintext)

	prepared, err = encryptWithKeyGroupsWithServices(plaintext, []sops.KeyGroup{keyGroup}, svcs)
	if err != nil {
		return nil, [32]byte{}, false, fmt.Errorf("sops encryption failed: %w", wrapSopsUIErr(srv, err))
	}
	return prepared, [32]byte{}, false, nil
}

// decryptStoreWithUIServer decrypts an encrypted SOPS YAML document using
// LoadEncryptedFile + GetDataKeyWithKeyServices + tree.Decrypt + MAC check,
// never calling decrypt.File, and preserves any underlying ClientUI error.
func decryptStoreWithUIServer(encryptedBytes []byte, client keyservice.KeyServiceClient, srv *uiKeyServiceServer) (sops.Tree, map[string][]byte, error) {
	store := &sopsyaml.Store{}
	tree, err := store.LoadEncryptedFile(encryptedBytes)
	if err != nil {
		return sops.Tree{}, nil, fmt.Errorf("failed to load encrypted secrets file: %w", err)
	}

	dataKey, err := tree.Metadata.GetDataKeyWithKeyServices(
		[]keyservice.KeyServiceClient{client},
		sops.DefaultDecryptionOrder,
	)
	if err != nil {
		detail := sopsErrorDetail(err)
		if uerr := srv.uiErr(); uerr != nil {
			return sops.Tree{}, nil, fmt.Errorf("failed to decrypt data key: %w (%s)", uerr, detail)
		}
		return sops.Tree{}, nil, fmt.Errorf("failed to decrypt data key: %s", detail)
	}
	defer clear(dataKey)

	cipher := aes.NewCipher()
	mac, err := tree.Decrypt(dataKey, cipher)
	if err != nil {
		return sops.Tree{}, nil, fmt.Errorf("failed to decrypt secrets tree: %w", err)
	}

	originalMac, err := cipher.Decrypt(
		tree.Metadata.MessageAuthenticationCode,
		dataKey,
		tree.Metadata.LastModified.Format(time.RFC3339),
	)
	if err != nil {
		return sops.Tree{}, nil, fmt.Errorf("failed to decrypt original MAC: %w", err)
	}
	if originalMac != mac {
		return sops.Tree{}, nil, errors.New("failed to verify secrets data integrity: MAC mismatch")
	}

	plainBytes, err := store.EmitPlainFile(tree.Branches)
	if err != nil {
		return sops.Tree{}, nil, fmt.Errorf("failed to emit decrypted secrets YAML: %w", err)
	}
	defer clear(plainBytes)

	flat, err := parseFlatSecretsYAML(plainBytes)
	if err != nil {
		return sops.Tree{}, nil, fmt.Errorf("secrets file: %w", err)
	}

	existing := make(map[string][]byte, len(flat))
	for k, v := range flat {
		existing[k] = []byte(v)
	}

	return tree, existing, nil
}

// marshalSecretsYAML serializes a map[string][]byte as a flat YAML mapping
// where every key and value is explicitly tagged as a YAML string (!!str)
// scalar node, preventing gopkg.in/yaml.v3 from encoding []byte values as
// integer sequences or coercing "true"/"12345" into non-string scalars.
func marshalSecretsYAML(kv map[string][]byte) ([]byte, error) {
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	mapping := &yamlpkg.Node{
		Kind: yamlpkg.MappingNode,
		Tag:  "!!map",
	}
	for _, k := range keys {
		mapping.Content = append(mapping.Content,
			yamlnode.Str(k),
			yamlnode.Str(string(kv[k])),
		)
	}
	return yamlpkg.Marshal(mapping)
}

// ReadRegularStoreFile validates that storePath is not a symlink or
// non-regular file and reads its bytes along with its FileInfo and SHA-256 hash.
// Errors from os.Lstat and os.ReadFile are wrapped so callers can check
// errors.Is(err, os.ErrNotExist).
func ReadRegularStoreFile(storePath string) (data []byte, info os.FileInfo, hash [32]byte, err error) {
	info, lerr := os.Lstat(storePath)
	if lerr != nil {
		return nil, nil, [32]byte{}, fmt.Errorf("failed to stat secrets store %s: %w", storePath, lerr)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, nil, [32]byte{}, fmt.Errorf("secret store %q must not be a symlink", storePath)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, [32]byte{}, fmt.Errorf("secret store %q must be a regular file", storePath)
	}
	data, readErr := os.ReadFile(storePath) // #nosec G304 -- caller-specified secrets store path
	if readErr != nil {
		return nil, nil, [32]byte{}, fmt.Errorf("failed to read secrets store %s: %w", storePath, readErr)
	}
	return data, info, sha256.Sum256(data), nil
}

// readRegularStoreFile validates that storePath is not a symlink or
// non-regular file and reads its bytes along with its SHA-256 hash.
// When storePath does not exist, existed is false and err is nil.
func readRegularStoreFile(storePath string) (data []byte, hash [32]byte, existed bool, err error) {
	data, _, hash, err = ReadRegularStoreFile(storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, [32]byte{}, false, nil
		}
		return nil, [32]byte{}, false, err
	}
	return data, hash, true, nil
}

// DecryptSecretsWithUI decrypts a SOPS-encrypted secrets store into a map of
// key -> plaintext bytes using a uiKeyServiceServer bound to ui (defaulting to
// NonTTYClientUI when nil so /dev/tty is never used), rejecting symlinks and
// non-regular files and suppressing SOPS logrus stderr output. Callers should
// call ClearMapValues on the returned map once done.
func DecryptSecretsWithUI(storePath string, ui *plugin.ClientUI) (map[string][]byte, error) {
	if strings.TrimSpace(storePath) == "" {
		return nil, errors.New("secrets store path cannot be empty")
	}
	existingBytes, _, existed, err := readRegularStoreFile(storePath)
	if err != nil {
		return nil, err
	}
	if !existed {
		return nil, fmt.Errorf("failed to stat secrets store %s: %w", storePath, os.ErrNotExist)
	}

	restoreLogs := suppressSopsLogs()
	defer restoreLogs()

	if ui == nil {
		ui = NonTTYClientUI()
	}
	srv := newUIKeyServiceServer(ui)
	client := keyservice.NewCustomLocalClient(srv)
	_, decrypted, decErr := decryptStoreWithUIServer(existingBytes, client, srv)
	if decErr != nil {
		if decrypted != nil {
			ClearMapValues(decrypted)
		}
		return nil, decErr
	}
	return decrypted, nil
}

// ClearMapValues best-effort zeroes every []byte value in m. Note that Go
// string map keys and upstream YAML parsing still allocate immutable strings.
func ClearMapValues(m map[string][]byte) {
	for _, v := range m {
		clear(v)
	}
}
