package secrets

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"filippo.io/age"
	"filippo.io/age/plugin"
	"github.com/getsops/sops/v3"
	"github.com/getsops/sops/v3/aes"
	"github.com/getsops/sops/v3/keyservice"
	sopslogging "github.com/getsops/sops/v3/logging"
	sopsyaml "github.com/getsops/sops/v3/stores/yaml"
	yamlpkg "gopkg.in/yaml.v3"
)

// TestMockAgePluginHelper is not a real unit test; it acts as a fake
// `age-plugin-<name>` subprocess when MOCK_AGE_PLUGIN_HELPER=1 is set by a
// wrapper script created in tests. It speaks the age plugin-v1 protocol
// (recipient-v1 and identity-v1) so tests exercise filippo.io/age/plugin's
// real ClientUI callbacks end-to-end without touching /dev/tty.
func TestMockAgePluginHelper(_ *testing.T) {
	if os.Getenv("MOCK_AGE_PLUGIN_HELPER") != "1" {
		return
	}

	if sentinel := os.Getenv("MOCK_PLUGIN_SENTINEL"); sentinel != "" {
		_ = os.WriteFile(sentinel, []byte("invoked"), 0o600)
	}

	var protocol string
	for _, arg := range os.Args[1:] {
		if strings.HasPrefix(arg, "--age-plugin=") {
			protocol = strings.TrimPrefix(arg, "--age-plugin=")
		}
	}
	if logPath := os.Getenv("MOCK_PLUGIN_LOG"); logPath != "" {
		f, lerr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if lerr == nil {
			_, _ = fmt.Fprintln(f, protocol)
			_ = f.Close()
		}
	}

	in := bufio.NewReader(os.Stdin)
	out := os.Stdout
	mode := os.Getenv("MOCK_PLUGIN_MODE")

	writeStanza := func(header string, body []byte) {
		_, _ = fmt.Fprintf(out, "-> %s\n", header)
		enc := base64.RawStdEncoding.EncodeToString(body)
		for len(enc) >= 64 {
			_, _ = fmt.Fprintf(out, "%s\n", enc[:64])
			enc = enc[64:]
		}
		_, _ = fmt.Fprintf(out, "%s\n", enc)
	}

	readStanza := func() (typ string, args []string, body []byte, err error) {
		line, err := in.ReadString('\n')
		if err != nil {
			return "", nil, nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if !strings.HasPrefix(line, "-> ") {
			return "", nil, nil, fmt.Errorf("unexpected stanza header: %q", line)
		}
		fields := strings.Fields(strings.TrimPrefix(line, "-> "))
		if len(fields) == 0 {
			return "", nil, nil, errors.New("empty stanza header")
		}
		typ = fields[0]
		args = fields[1:]

		var bodyB64 strings.Builder
		for {
			bl, err := in.ReadString('\n')
			if err != nil {
				return "", nil, nil, err
			}
			bl = strings.TrimRight(bl, "\r\n")
			bodyB64.WriteString(bl)
			if len(bl) < 64 {
				break
			}
		}
		if bodyB64.Len() > 0 {
			body, err = base64.RawStdEncoding.DecodeString(bodyB64.String())
			if err != nil {
				return "", nil, nil, err
			}
		}
		return typ, args, body, nil
	}

	if mode == "fail_if_called" {
		// Drain phase 1 until done.
		for {
			typ, _, _, err := readStanza()
			if err != nil || typ == "done" {
				break
			}
		}
		writeStanza("error internal", []byte("plugin should not have been called"))
		_, _, _, _ = readStanza()
		writeStanza("done", nil)
		os.Exit(0)
	}

	switch protocol {
	case "recipient-v1":
		var fileKey []byte
		for {
			typ, _, body, err := readStanza()
			if err != nil {
				os.Exit(1)
			}
			if typ == "wrap-file-key" {
				fileKey = body
			}
			if typ == "done" {
				break
			}
		}

		// Exercise DisplayMessage.
		writeStanza("msg", []byte("please touch your mock token"))
		if typ, _, _, err := readStanza(); err != nil || typ != "ok" {
			writeStanza("error internal", []byte("display message failed"))
			_, _, _, _ = readStanza()
			writeStanza("done", nil)
			os.Exit(0)
		}

		// Exercise Confirm.
		yesB64 := base64.RawStdEncoding.EncodeToString([]byte("Proceed"))
		noB64 := base64.RawStdEncoding.EncodeToString([]byte("Cancel"))
		writeStanza("confirm "+yesB64+" "+noB64, []byte("allow mock encryption?"))
		ctyp, cargs, _, err := readStanza()
		if err != nil || ctyp != "ok" || len(cargs) == 0 || cargs[0] != "yes" {
			writeStanza("error internal", []byte("user cancelled confirmation"))
			_, _, _, _ = readStanza()
			writeStanza("done", nil)
			os.Exit(0)
		}

		// Return a recipient-stanza containing the raw file key (mock only).
		writeStanza("recipient-stanza 0 testmock", fileKey)
		if _, _, _, err := readStanza(); err != nil {
			os.Exit(1)
		}
		writeStanza("done", nil)
		os.Exit(0)

	case "identity-v1":
		var wrappedKey []byte
		for {
			typ, args, body, err := readStanza()
			if err != nil {
				os.Exit(1)
			}
			if typ == "recipient-stanza" && len(args) >= 2 && args[1] == "testmock" {
				wrappedKey = body
			}
			if typ == "done" {
				break
			}
		}

		// Exercise RequestValue (secret PIN).
		writeStanza("request-secret", []byte("enter mock PIN"))
		rtyp, _, pin, err := readStanza()
		if err != nil || rtyp != "ok" {
			writeStanza("error internal", []byte("PIN entry cancelled"))
			_, _, _, _ = readStanza()
			writeStanza("done", nil)
			os.Exit(0)
		}
		if string(pin) != "123456" {
			writeStanza("error internal", []byte("incorrect mock PIN"))
			_, _, _, _ = readStanza()
			writeStanza("done", nil)
			os.Exit(0)
		}

		if wrappedKey == nil {
			writeStanza("done", nil)
			os.Exit(0)
		}

		writeStanza("file-key 0", wrappedKey)
		if _, _, _, err := readStanza(); err != nil {
			os.Exit(1)
		}
		writeStanza("done", nil)
		os.Exit(0)
	}

	os.Exit(2)
}

// installMockPlugin creates an executable `age-plugin-<pluginName>` wrapper
// script in a temp directory that invokes the current test binary with
// TestMockAgePluginHelper, returning the temp directory (caller prepends to PATH).
func installMockPlugin(t *testing.T, pluginName string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper mock plugin requires POSIX /bin/sh")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable(): %v", err)
	}
	binDir := t.TempDir()
	scriptPath := filepath.Join(binDir, "age-plugin-"+pluginName)
	script := fmt.Sprintf("#!/bin/sh\nMOCK_AGE_PLUGIN_HELPER=1 exec %q -test.run=^TestMockAgePluginHelper$ -- \"$@\"\n", exe)
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil { // #nosec G306 -- test executable script
		t.Fatalf("writing mock plugin script: %v", err)
	}
	return binDir
}

func isolateAgeEnv(t *testing.T) {
	t.Helper()
	emptyHome := t.TempDir()
	t.Setenv("SOPS_AGE_KEY", "")
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	t.Setenv("XDG_CONFIG_HOME", emptyHome)
	t.Setenv("HOME", emptyHome)
	t.Setenv("PATH", "")
}

func TestPrepareKeysWithUI_NewStoreAndExistingMerge(t *testing.T) {
	isolateAgeEnv(t)

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())

	storePath := filepath.Join(t.TempDir(), "secrets.enc.yaml")

	// 1. Create a new store (existed=false, zero preReadHash).
	initialKV := map[string][]byte{
		"api_key":    []byte("sk-initial"),
		"keep_alone": []byte("untouched-val"),
	}
	prepared, preHash, existed, err := PrepareKeysWithUI(storePath, initialKV, []string{id.Recipient().String()}, &plugin.ClientUI{})
	if err != nil {
		t.Fatalf("PrepareKeysWithUI(new) error = %v", err)
	}
	if existed {
		t.Error("expected existed=false for missing store")
	}
	if preHash != ([32]byte{}) {
		t.Errorf("expected zero preReadHash for missing store, got %x", preHash)
	}
	// PrepareKeysWithUI must not write the file to disk itself.
	if _, statErr := os.Stat(storePath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("PrepareKeysWithUI should not write storePath, stat err = %v", statErr)
	}

	// Write prepared bytes to disk, then update via PrepareKeysWithUI.
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}
	wantHash := sha256.Sum256(prepared)

	// Pass a different recipient slice to verify existing store's recipients are reused.
	otherID, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	updateKV := map[string][]byte{
		"api_key": []byte("sk-updated"),
		"added":   []byte("new-secret"),
	}
	updated, gotHash, existed, err := PrepareKeysWithUI(storePath, updateKV, []string{otherID.Recipient().String()}, &plugin.ClientUI{})
	if err != nil {
		t.Fatalf("PrepareKeysWithUI(existing) error = %v", err)
	}
	if !existed {
		t.Error("expected existed=true for existing store")
	}
	if gotHash != wantHash {
		t.Errorf("preReadHash = %x, want %x", gotHash, wantHash)
	}

	// Write updated bytes and decrypt to verify merge + preserved recipient.
	if err := os.WriteFile(storePath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	recipients, err := ListRecipients(storePath)
	if err != nil {
		t.Fatalf("ListRecipients(): %v", err)
	}
	if len(recipients) != 1 || recipients[0] != id.Recipient().String() {
		t.Errorf("recipients = %v, want [%s] (store's original recipient)", recipients, id.Recipient().String())
	}

	got, err := DecryptSecretsFile(storePath, &AgeIdentity{Source: SourceEnvKey, KeyData: id.String()})
	if err != nil {
		t.Fatalf("DecryptSecretsFile(): %v", err)
	}
	if got["api_key"] != "sk-updated" || got["keep_alone"] != "untouched-val" || got["added"] != "new-secret" {
		t.Errorf("merged secrets = %v, want api_key=sk-updated keep_alone=untouched-val added=new-secret", got)
	}
}

func TestPrepareKeysWithUI_YAMLScalarNodeStringRoundTrip(t *testing.T) {
	isolateAgeEnv(t)

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())

	kv := map[string][]byte{
		"bool_like":   []byte("true"),
		"number_like": []byte("12345"),
		"api_key":     []byte("sk-test"),
		"multiline":   []byte("line1\nline2"),
	}

	// Verify raw marshaled YAML never produces byte arrays and keeps string types.
	rawYAML, err := marshalSecretsYAML(kv)
	if err != nil {
		t.Fatalf("marshalSecretsYAML(): %v", err)
	}
	if strings.Contains(string(rawYAML), "- 115") {
		t.Fatalf("marshaled YAML encoded []byte as integer sequence:\n%s", rawYAML)
	}
	var parsedRaw map[string]any
	if err := yamlpkg.Unmarshal(rawYAML, &parsedRaw); err != nil {
		t.Fatalf("yaml.Unmarshal(rawYAML): %v", err)
	}
	for k, want := range kv {
		s, ok := parsedRaw[k].(string)
		if !ok {
			t.Errorf("raw YAML key %q decoded as %T (%v), want string", k, parsedRaw[k], parsedRaw[k])
			continue
		}
		if s != string(want) {
			t.Errorf("raw YAML key %q = %q, want %q", k, s, string(want))
		}
	}

	// Full SOPS encrypt + decrypt round-trip via PrepareKeysWithUI.
	storePath := filepath.Join(t.TempDir(), "types.enc.yaml")
	prepared, _, _, err := PrepareKeysWithUI(storePath, kv, []string{id.Recipient().String()}, nil)
	if err != nil {
		t.Fatalf("PrepareKeysWithUI(): %v", err)
	}
	if !strings.Contains(string(prepared), "type:str]") {
		t.Errorf("expected SOPS encrypted values to be typed as str, got:\n%s", prepared)
	}

	// Decrypt via SOPS store and verify every value is still a YAML string.
	store := &sopsyaml.Store{}
	tree, err := store.LoadEncryptedFile(prepared)
	if err != nil {
		t.Fatalf("LoadEncryptedFile(): %v", err)
	}
	client := keyservice.NewCustomLocalClient(newUIKeyServiceServer(nil))
	dk, err := tree.Metadata.GetDataKeyWithKeyServices([]keyservice.KeyServiceClient{client}, sops.DefaultDecryptionOrder)
	if err != nil {
		t.Fatalf("GetDataKeyWithKeyServices(): %v", err)
	}
	if _, err := tree.Decrypt(dk, aes.NewCipher()); err != nil {
		t.Fatalf("tree.Decrypt(): %v", err)
	}
	plain, err := store.EmitPlainFile(tree.Branches)
	if err != nil {
		t.Fatalf("EmitPlainFile(): %v", err)
	}
	var decrypted map[string]any
	if err := yamlpkg.Unmarshal(plain, &decrypted); err != nil {
		t.Fatalf("yaml.Unmarshal(plain): %v", err)
	}
	for k, want := range kv {
		s, ok := decrypted[k].(string)
		if !ok {
			t.Errorf("decrypted key %q decoded as %T (%v), want string", k, decrypted[k], decrypted[k])
			continue
		}
		if s != string(want) {
			t.Errorf("decrypted key %q = %q, want %q", k, s, string(want))
		}
	}
}

func TestPrepareKeysWithUI_PluginClientUICallbacksAndCancel(t *testing.T) {
	isolateAgeEnv(t)

	binDir := installMockPlugin(t, "testmock")
	t.Setenv("PATH", binDir)
	t.Setenv("MOCK_PLUGIN_MODE", "ok")

	pluginRecipient := plugin.EncodeRecipient("testmock", []byte("mock-recipient-data"))
	pluginIdentity := plugin.EncodeIdentity("testmock", []byte("mock-identity-data"))
	t.Setenv("SOPS_AGE_KEY", pluginIdentity)

	var (
		mu             sync.Mutex
		displayedMsgs  []string
		confirmPrompts []string
		requestPrompts []string
		requestSecret  []bool
		waitTimerCalls atomic.Int32
	)

	ui := &plugin.ClientUI{
		DisplayMessage: func(name, message string) error {
			mu.Lock()
			displayedMsgs = append(displayedMsgs, name+":"+message)
			mu.Unlock()
			return nil
		},
		Confirm: func(name, prompt, yes, no string) (bool, error) {
			mu.Lock()
			confirmPrompts = append(confirmPrompts, fmt.Sprintf("%s:%s[%s/%s]", name, prompt, yes, no))
			mu.Unlock()
			return true, nil
		},
		RequestValue: func(name, prompt string, secret bool) (string, error) {
			mu.Lock()
			requestPrompts = append(requestPrompts, name+":"+prompt)
			requestSecret = append(requestSecret, secret)
			mu.Unlock()
			return "123456", nil
		},
		WaitTimer: func(_ string) {
			waitTimerCalls.Add(1)
		},
	}

	// Verify WaitTimer is non-blocking when invoked.
	done := make(chan struct{})
	go func() {
		ui.WaitTimer("testmock")
		close(done)
	}()
	<-done
	if waitTimerCalls.Load() != 1 {
		t.Fatalf("WaitTimer calls = %d, want 1", waitTimerCalls.Load())
	}

	// 1. Encrypt (new store) exercises DisplayMessage + Confirm on Encrypt.
	storePath := filepath.Join(t.TempDir(), "plugin.enc.yaml")
	prepared, _, existed, err := PrepareKeysWithUI(
		storePath,
		map[string][]byte{"token": []byte("secret-val")},
		[]string{pluginRecipient},
		ui,
	)
	if err != nil {
		t.Fatalf("PrepareKeysWithUI(plugin encrypt) error = %v", err)
	}
	if existed {
		t.Error("expected existed=false")
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Update existing store exercises RequestValue (Decrypt) + DisplayMessage + Confirm (Encrypt).
	updated, _, existed, err := PrepareKeysWithUI(
		storePath,
		map[string][]byte{"token2": []byte("secret-val-2")},
		nil,
		ui,
	)
	if err != nil {
		t.Fatalf("PrepareKeysWithUI(plugin decrypt+reencrypt) error = %v", err)
	}
	if !existed {
		t.Error("expected existed=true")
	}
	if len(updated) == 0 {
		t.Fatal("expected non-empty re-encrypted payload")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(displayedMsgs) != 2 {
		t.Errorf("DisplayMessage calls = %v, want 2 (initial encrypt + re-encrypt)", displayedMsgs)
	}
	if len(confirmPrompts) != 2 {
		t.Errorf("Confirm calls = %v, want 2", confirmPrompts)
	}
	if len(requestPrompts) != 1 || requestPrompts[0] != "testmock:enter mock PIN" {
		t.Errorf("RequestValue prompts = %v, want [testmock:enter mock PIN]", requestPrompts)
	}
	if len(requestSecret) != 1 || !requestSecret[0] {
		t.Errorf("RequestValue secret flags = %v, want [true]", requestSecret)
	}
}

func TestPrepareKeysWithUI_CancelErrorPropagation(t *testing.T) {
	isolateAgeEnv(t)

	binDir := installMockPlugin(t, "testmock")
	t.Setenv("PATH", binDir)
	t.Setenv("MOCK_PLUGIN_MODE", "ok")

	pluginRecipient := plugin.EncodeRecipient("testmock", []byte("mock-recipient-data"))
	pluginIdentity := plugin.EncodeIdentity("testmock", []byte("mock-identity-data"))
	t.Setenv("SOPS_AGE_KEY", pluginIdentity)

	errUserEsc := errors.New("user pressed Esc")

	// Cancel during Confirm on Encrypt.
	cancelEncryptUI := &plugin.ClientUI{
		DisplayMessage: func(_, _ string) error { return nil },
		Confirm: func(_, _, _, _ string) (bool, error) {
			return false, errUserEsc
		},
	}
	storePath := filepath.Join(t.TempDir(), "cancel.enc.yaml")
	if _, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k": []byte("v")}, []string{pluginRecipient}, cancelEncryptUI); err == nil {
		t.Fatal("expected error when user cancels Confirm during encrypt, got nil")
	}

	// First create a valid store, then cancel during RequestValue on Decrypt.
	okUI := &plugin.ClientUI{
		DisplayMessage: func(_, _ string) error { return nil },
		Confirm:        func(_, _, _, _ string) (bool, error) { return true, nil },
		RequestValue:   func(_, _ string, _ bool) (string, error) { return "123456", nil },
	}
	prepared, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k": []byte("v")}, []string{pluginRecipient}, okUI)
	if err != nil {
		t.Fatalf("setup PrepareKeysWithUI() error = %v", err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}

	cancelDecryptUI := &plugin.ClientUI{
		DisplayMessage: func(_, _ string) error { return nil },
		Confirm:        func(_, _, _, _ string) (bool, error) { return true, nil },
		RequestValue: func(_, _ string, _ bool) (string, error) {
			return "", errUserEsc
		},
	}
	if _, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k2": []byte("v2")}, nil, cancelDecryptUI); err == nil {
		t.Fatal("expected error when user cancels RequestValue during decrypt, got nil")
	}
}

func TestUIKeyServiceServer_SoftwareBeforePluginOrdering(t *testing.T) {
	isolateAgeEnv(t)

	binDir := installMockPlugin(t, "testmock")
	t.Setenv("PATH", binDir)
	t.Setenv("MOCK_PLUGIN_MODE", "fail_if_called")
	sentinel := filepath.Join(t.TempDir(), "plugin-invoked")
	t.Setenv("MOCK_PLUGIN_SENTINEL", sentinel)

	softID, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	pluginIdentity := plugin.EncodeIdentity("testmock", []byte("mock-identity-data"))

	// Deliberately place the plugin identity BEFORE the software identity in keys.txt.
	keyFile := filepath.Join(t.TempDir(), "keys.txt")
	keyContent := pluginIdentity + "\n" + softID.String() + "\n"
	if err := os.WriteFile(keyFile, []byte(keyContent), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)

	storePath := filepath.Join(t.TempDir(), "soft.enc.yaml")
	prepared, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k": []byte("v1")}, []string{softID.Recipient().String()}, &plugin.ClientUI{})
	if err != nil {
		t.Fatalf("PrepareKeysWithUI(new): %v", err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}

	// Updating the store must decrypt with software X25519 first without ever spawning the plugin.
	if _, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k": []byte("v2")}, nil, &plugin.ClientUI{}); err != nil {
		t.Fatalf("PrepareKeysWithUI(update) failed: %v", err)
	}
	if _, statErr := os.Stat(sentinel); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("plugin binary was invoked even though software X25519 identity could decrypt")
	}
}

func TestUIKeyServiceServer_EmptyIdentityFailFast(t *testing.T) {
	isolateAgeEnv(t)

	// Encrypt a store to a fresh key, then remove all keys from the environment.
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(t.TempDir(), "no-id.enc.yaml")
	prepared, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k": []byte("v")}, []string{id.Recipient().String()}, &plugin.ClientUI{})
	if err != nil {
		t.Fatalf("setup PrepareKeysWithUI(): %v", err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}

	// With zero identities configured, Decrypt must fail fast without touching /dev/tty.
	_, _, _, err = PrepareKeysWithUI(storePath, map[string][]byte{"k": []byte("v2")}, nil, &plugin.ClientUI{})
	if err == nil {
		t.Fatal("expected fail-fast error when no age identities are available, got nil")
	}
	if !strings.Contains(err.Error(), "no age identities available") {
		t.Errorf("error = %q, want mention of 'no age identities available'", err.Error())
	}
}

func TestLoadAgeIdentitiesWithUI_ImplicitYubiKeyConditions(t *testing.T) {
	isolateAgeEnv(t)

	ykDir := installMockPlugin(t, "yubikey")
	t.Setenv("PATH", ykDir)
	t.Setenv("MOCK_PLUGIN_MODE", "fail_if_called")

	ykRecipient := plugin.EncodeRecipient("yubikey", []byte("yk-slot-1"))

	// 1. Non-yubikey recipient: implicit yubikey identity must NOT be appended.
	softID, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	ids, _ := loadAgeIdentitiesWithUI(softID.Recipient().String(), &plugin.ClientUI{})
	if len(ids) != 0 {
		t.Errorf("expected 0 identities for non-yubikey recipient, got %d", len(ids))
	}

	// 2. YubiKey recipient + age-plugin-yubikey on PATH + no explicit entry -> 1 implicit identity.
	ids, _ = loadAgeIdentitiesWithUI(ykRecipient, &plugin.ClientUI{})
	if len(ids) != 1 {
		t.Fatalf("expected 1 implicit yubikey identity, got %d", len(ids))
	}

	// 3. Explicit AGE-PLUGIN-YUBIKEY-... present -> do NOT append a second implicit identity.
	explicitYK := plugin.EncodeIdentity("yubikey", []byte("yk-explicit"))
	t.Setenv("SOPS_AGE_KEY", explicitYK)
	ids, _ = loadAgeIdentitiesWithUI(ykRecipient, &plugin.ClientUI{})
	if len(ids) != 1 {
		t.Fatalf("expected 1 explicit yubikey identity (no duplicate implicit), got %d", len(ids))
	}
}

func TestPrepareKeysWithUI_ZeroStderrOutput(t *testing.T) {
	isolateAgeEnv(t)

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())

	// Capture any output written to SOPS loggers during PrepareKeysWithUI.
	var logBuf bytes.Buffer
	for _, l := range sopslogging.Loggers {
		l.SetOutput(&logBuf)
	}
	defer func() {
		for _, l := range sopslogging.Loggers {
			l.SetOutput(os.Stderr)
		}
	}()

	storePath := filepath.Join(t.TempDir(), "silent.enc.yaml")
	prepared, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k": []byte("v")}, []string{id.Recipient().String()}, nil)
	if err != nil {
		t.Fatalf("PrepareKeysWithUI(new): %v", err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k2": []byte("v2")}, nil, nil); err != nil {
		t.Fatalf("PrepareKeysWithUI(update): %v", err)
	}

	if logBuf.Len() != 0 {
		t.Errorf("expected zero SOPS log output during PrepareKeysWithUI, got: %q", logBuf.String())
	}
}

func TestPrepareKeysWithUI_ParallelRaceFree(t *testing.T) {
	// Multiple parallel goroutines creating stores concurrently under -race
	// verify that suppressSopsLogs mutex+refcount and uiKeyServiceServer are
	// completely race-free.
	for i := range 6 {
		t.Run(fmt.Sprintf("worker-%d", i), func(t *testing.T) {
			t.Parallel()
			id, err := age.GenerateX25519Identity()
			if err != nil {
				t.Fatal(err)
			}
			storePath := filepath.Join(t.TempDir(), "parallel.enc.yaml")
			prepared, _, existed, err := PrepareKeysWithUI(
				storePath,
				map[string][]byte{"secret": []byte(fmt.Sprintf("val-%d", i))},
				[]string{id.Recipient().String()},
				&plugin.ClientUI{},
			)
			if err != nil {
				t.Fatalf("PrepareKeysWithUI() error = %v", err)
			}
			if existed || len(prepared) == 0 {
				t.Fatalf("unexpected result: existed=%v len=%d", existed, len(prepared))
			}
		})
	}
}

func TestPrepareKeysWithUI_ValidationAndErrors(t *testing.T) {
	isolateAgeEnv(t)

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())

	storePath := filepath.Join(t.TempDir(), "val.enc.yaml")

	if _, _, _, err := PrepareKeysWithUI("", map[string][]byte{"k": []byte("v")}, []string{id.Recipient().String()}, nil); err == nil {
		t.Error("expected error for empty storePath")
	}
	if _, _, _, err := PrepareKeysWithUI(storePath, nil, []string{id.Recipient().String()}, nil); err == nil {
		t.Error("expected error for empty kv")
	}
	if _, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"": []byte("v")}, []string{id.Recipient().String()}, nil); err == nil {
		t.Error("expected error for empty key name")
	}
	if _, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k": []byte("v")}, nil, nil); err == nil {
		t.Error("expected error for new store without recipients")
	}
	if _, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k": []byte("v")}, []string{"not-a-valid-key"}, nil); err == nil {
		t.Error("expected error for invalid recipient")
	}

	// Tampered MAC on existing store must fail integrity verification.
	prepared, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k": []byte("v")}, []string{id.Recipient().String()}, nil)
	if err != nil {
		t.Fatalf("setup PrepareKeysWithUI(): %v", err)
	}
	tampered := strings.Replace(string(prepared), "mac: ENC[", "mac: TAMPERED_ENC[", 1)
	if err := os.WriteFile(storePath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := PrepareKeysWithUI(storePath, map[string][]byte{"k2": []byte("v2")}, nil, nil); err == nil {
		t.Error("expected error for tampered MAC")
	}
}

func TestPrepareKeysWithUI_RejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	isolateAgeEnv(t)

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())

	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.enc.yaml")
	if err := os.WriteFile(realPath, []byte("placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "link.enc.yaml")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}

	_, _, _, err = PrepareKeysWithUI(linkPath, map[string][]byte{"k": []byte("v")}, []string{id.Recipient().String()}, nil)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("PrepareKeysWithUI(symlink) error = %v, want symlink rejection", err)
	}
}

func TestUIKeyServiceServer_NonAgeDelegatesToEmbeddedServer(t *testing.T) {
	srv := newUIKeyServiceServer(nil)
	if _, err := srv.Encrypt(context.Background(), &keyservice.EncryptRequest{Key: &keyservice.Key{}}); err == nil {
		t.Error("expected error from embedded server for nil KeyType on Encrypt")
	}
	if _, err := srv.Decrypt(context.Background(), &keyservice.DecryptRequest{Key: &keyservice.Key{}}); err == nil {
		t.Error("expected error from embedded server for nil KeyType on Decrypt")
	}
}

func TestSuppressSopsLogs_RestoresStderrOnZero(t *testing.T) {
	r1 := suppressSopsLogs()
	r2 := suppressSopsLogs()

	sopsLogMu.Lock()
	count := sopsLogSuppress
	sopsLogMu.Unlock()
	if count != 2 {
		t.Fatalf("sopsLogSuppress = %d, want 2", count)
	}

	// Double-calling r1 must be idempotent (sync.Once).
	r1()
	r1()
	sopsLogMu.Lock()
	count = sopsLogSuppress
	sopsLogMu.Unlock()
	if count != 1 {
		t.Fatalf("sopsLogSuppress = %d, want 1", count)
	}

	r2()
	sopsLogMu.Lock()
	count = sopsLogSuppress
	sopsLogMu.Unlock()
	if count != 0 {
		t.Fatalf("sopsLogSuppress = %d, want 0", count)
	}
}

func TestDecryptSecretsWithUI_PluginCallbacksAndWipe(t *testing.T) {
	isolateAgeEnv(t)

	binDir := installMockPlugin(t, "testmock")
	t.Setenv("PATH", binDir)
	t.Setenv("MOCK_PLUGIN_MODE", "ok")

	pluginRecipient := plugin.EncodeRecipient("testmock", []byte("mock-recipient-data"))
	pluginIdentity := plugin.EncodeIdentity("testmock", []byte("mock-identity-data"))
	t.Setenv("SOPS_AGE_KEY", pluginIdentity)

	var promptCount atomic.Int32
	ui := &plugin.ClientUI{
		DisplayMessage: func(_, _ string) error { return nil },
		Confirm:        func(_, _, _, _ string) (bool, error) { return true, nil },
		RequestValue: func(_, prompt string, secret bool) (string, error) {
			if !secret || !strings.Contains(prompt, "mock PIN") {
				t.Errorf("unexpected RequestValue call: prompt=%q secret=%v", prompt, secret)
			}
			promptCount.Add(1)
			return "123456", nil
		},
	}

	storePath := filepath.Join(t.TempDir(), "decrypt-ui.enc.yaml")
	prepared, _, _, err := PrepareKeysWithUI(
		storePath,
		map[string][]byte{"api_key": []byte("sk-live-999"), "port": []byte("8080")},
		[]string{pluginRecipient},
		ui,
	)
	if err != nil {
		t.Fatalf("PrepareKeysWithUI(): %v", err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := DecryptSecretsWithUI(storePath, ui)
	if err != nil {
		t.Fatalf("DecryptSecretsWithUI(): %v", err)
	}
	if promptCount.Load() != 1 {
		t.Errorf("PIN prompt count = %d, want 1", promptCount.Load())
	}
	if string(got["api_key"]) != "sk-live-999" || string(got["port"]) != "8080" {
		t.Fatalf("decrypted values mismatch: api_key=%q port=%q", got["api_key"], got["port"])
	}

	// Best-effort zeroing must clear all byte slices in place.
	apiSlice := got["api_key"]
	ClearMapValues(got)
	for i, b := range apiSlice {
		if b != 0 {
			t.Fatalf("byte %d not zeroed by ClearMapValues: %d", i, b)
		}
	}

	// Nil UI must default to NonTTYClientUI (ErrNoTTYPrompt) and never touch /dev/tty.
	_, nilErr := DecryptSecretsWithUI(storePath, nil)
	if nilErr == nil {
		t.Fatal("expected error when decrypting plugin store with nil UI")
	}
}

func TestDecryptSecretsWithUI_RejectsSymlinkAndDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	isolateAgeEnv(t)

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())

	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.enc.yaml")
	prepared, _, _, err := PrepareKeysWithUI(realPath, map[string][]byte{"k": []byte("v")}, []string{id.Recipient().String()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realPath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}

	linkPath := filepath.Join(dir, "link.enc.yaml")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptSecretsWithUI(linkPath, nil); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("DecryptSecretsWithUI(symlink) = %v, want symlink error", err)
	}
	if _, err := DecryptSecretsWithUI(dir, nil); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("DecryptSecretsWithUI(dir) = %v, want regular file error", err)
	}
	if _, err := DecryptSecretsWithUI(filepath.Join(dir, "missing.enc.yaml"), nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("DecryptSecretsWithUI(missing) = %v, want os.ErrNotExist", err)
	}
}

func TestClientUIContextHelpers(t *testing.T) {
	if ui, ok := ClientUIFromContext(context.Background()); ok || ui != nil {
		t.Fatalf("expected (nil, false) from empty context, got (%v, %v)", ui, ok)
	}
	want := NonTTYClientUI()
	ctx := WithClientUI(context.Background(), want)
	got, ok := ClientUIFromContext(ctx)
	if !ok || got != want {
		t.Fatalf("ClientUIFromContext() = (%v, %v), want (%v, true)", got, ok, want)
	}
}

func TestWrapSopsUIErr_PreservesBothErrors(t *testing.T) {
	uiSentinel := errors.New("ui cancelled")
	sopsSentinel := errors.New("sops decrypt failed")
	srv := &uiKeyServiceServer{}
	srv.recordUIErr(uiSentinel)

	wrapped := wrapSopsUIErr(srv, sopsSentinel)
	if !errors.Is(wrapped, uiSentinel) {
		t.Errorf("errors.Is(wrapped, uiSentinel) = false; err = %v", wrapped)
	}
	if !errors.Is(wrapped, sopsSentinel) {
		t.Errorf("errors.Is(wrapped, sopsSentinel) = false; err = %v", wrapped)
	}
}

var _ keyservice.KeyServiceServer = (*uiKeyServiceServer)(nil)
