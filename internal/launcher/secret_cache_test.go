package launcher

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	"filippo.io/age/plugin"
	"github.com/creack/pty"
	"go.uber.org/mock/gomock"

	"github.com/jskswamy/aide/internal/launcher/mocks"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/trust"
)

func TestMockLauncherAgePluginHelper(_ *testing.T) {
	if os.Getenv("MOCK_LAUNCHER_PLUGIN_HELPER") != "1" {
		return
	}

	var protocol string
	for _, arg := range os.Args[1:] {
		if strings.HasPrefix(arg, "--age-plugin=") {
			protocol = strings.TrimPrefix(arg, "--age-plugin=")
		}
	}
	if logPath := os.Getenv("MOCK_LAUNCHER_PLUGIN_LOG"); logPath != "" {
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_, _ = fmt.Fprintln(f, protocol)
			_ = f.Close()
		}
	}

	in := bufio.NewReader(os.Stdin)
	out := os.Stdout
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
			return "", nil, nil, fmt.Errorf("unexpected stanza: %q", line)
		}
		fields := strings.Fields(strings.TrimPrefix(line, "-> "))
		if len(fields) == 0 {
			return "", nil, nil, errors.New("empty stanza")
		}
		typ = fields[0]
		args = fields[1:]
		var b64 strings.Builder
		for {
			bl, err := in.ReadString('\n')
			if err != nil {
				return "", nil, nil, err
			}
			bl = strings.TrimRight(bl, "\r\n")
			b64.WriteString(bl)
			if len(bl) < 64 {
				break
			}
		}
		if b64.Len() > 0 {
			body, err = base64.RawStdEncoding.DecodeString(b64.String())
			if err != nil {
				return "", nil, nil, err
			}
		}
		return typ, args, body, nil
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
		writeStanza("recipient-stanza 0 testmock", fileKey)
		_, _, _, _ = readStanza()
		writeStanza("done", nil)
		os.Exit(0)

	case "identity-v1":
		var wrapped []byte
		for {
			typ, args, body, err := readStanza()
			if err != nil {
				os.Exit(1)
			}
			if typ == "recipient-stanza" && len(args) >= 2 && args[1] == "testmock" {
				wrapped = body
			}
			if typ == "done" {
				break
			}
		}
		writeStanza("request-secret", []byte("enter launcher PIN"))
		rtyp, _, pin, err := readStanza()
		if err != nil || rtyp != "ok" || string(pin) != "123456" {
			writeStanza("error internal", []byte("bad PIN"))
			_, _, _, _ = readStanza()
			writeStanza("done", nil)
			os.Exit(0)
		}
		writeStanza("file-key 0", wrapped)
		_, _, _, _ = readStanza()
		writeStanza("done", nil)
		os.Exit(0)
	}
	os.Exit(2)
}

func installLauncherMockPlugin(t *testing.T, pluginName string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("mock plugin wrapper requires POSIX shell")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable(): %v", err)
	}
	binDir := t.TempDir()
	scriptPath := filepath.Join(binDir, "age-plugin-"+pluginName)
	script := fmt.Sprintf("#!/bin/sh\nMOCK_LAUNCHER_PLUGIN_HELPER=1 exec %q -test.run=^TestMockLauncherAgePluginHelper$ -- \"$@\"\n", exe)
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write mock plugin: %v", err)
	}
	return binDir
}

func writePluginStore(t *testing.T, storePath string, kv map[string][]byte) (recipient, identity string) {
	t.Helper()
	rec := plugin.EncodeRecipient("testmock", []byte("r1"))
	id := plugin.EncodeIdentity("testmock", []byte("id1"))
	if err := os.MkdirAll(filepath.Dir(storePath), 0o700); err != nil {
		t.Fatal(err)
	}
	prepared, _, _, err := secrets.PrepareKeysWithUI(storePath, kv, []string{rec}, &plugin.ClientUI{})
	if err != nil {
		t.Fatalf("PrepareKeysWithUI(%s): %v", storePath, err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}
	return rec, id
}

func TestSessionSecretCache_HitInvalidationAndClose(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "work.enc.yaml")

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	enc1, _, _, err := secrets.PrepareKeysWithUI(storePath, map[string][]byte{"tok": []byte("v1")}, []string{id.Recipient().String()}, secrets.NonTTYClientUI())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, enc1, 0o600); err != nil {
		t.Fatal(err)
	}

	var decryptCalls atomic.Int32
	cache := NewSecretCache("")
	cache.decrypt = func(_ context.Context, path string) (map[string]string, error) {
		decryptCalls.Add(1)
		return secrets.LoadSecretsMapWithUI(path, secrets.NonTTYClientUI())
	}

	load := cache.Loader(context.Background(), false, nil, nil)
	got1, err := load(storePath)
	if err != nil || got1["tok"] != "v1" {
		t.Fatalf("first load = (%v, %v), want tok=v1", got1, err)
	}
	got2, err := load(storePath)
	if err != nil || got2["tok"] != "v1" {
		t.Fatalf("second load = (%v, %v), want tok=v1", got2, err)
	}
	if decryptCalls.Load() != 1 {
		t.Fatalf("decryptCalls = %d, want 1 after cache hit", decryptCalls.Load())
	}

	// Changing store bytes must invalidate by sha256 even if mtime/size were similar.
	enc2, _, _, err := secrets.PrepareKeysWithUI(storePath, map[string][]byte{"tok": []byte("v2")}, []string{id.Recipient().String()}, secrets.NonTTYClientUI())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, enc2, 0o600); err != nil {
		t.Fatal(err)
	}
	got3, err := load(storePath)
	if err != nil || got3["tok"] != "v2" {
		t.Fatalf("post-rotate load = (%v, %v), want tok=v2", got3, err)
	}
	if decryptCalls.Load() != 2 {
		t.Fatalf("decryptCalls = %d, want 2 after store update", decryptCalls.Load())
	}

	// Capture slice backing cached bytes to assert Close() zeroes them.
	cachedBuf := cache.entries[filepath.Clean(storePath)].values["tok"]
	cache.Close()
	for i, b := range cachedBuf {
		if b != 0 {
			t.Fatalf("cached byte %d not zeroed on Close(): %d", i, b)
		}
	}

	// After Close(), Loader bypasses cache and runs decrypt again cleanly.
	got4, err := load(storePath)
	if err != nil || got4["tok"] != "v2" {
		t.Fatalf("post-close load = (%v, %v), want tok=v2", got4, err)
	}
	if decryptCalls.Load() != 3 {
		t.Fatalf("decryptCalls = %d, want 3 after Close()", decryptCalls.Load())
	}

	if runtime.GOOS != "windows" {
		sym := filepath.Join(dir, "link.enc.yaml")
		if err := os.Symlink(storePath, sym); err != nil {
			t.Fatal(err)
		}
		if _, err := load(sym); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlink load = %v, want symlink rejection", err)
		}
	}
}

func TestSessionHostPrepare_ValidateThenRestartSharesCacheNoDoubleDecrypt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	t.Setenv("PATH", installLauncherMockPlugin(t, "testmock")+string(os.PathListSeparator)+os.Getenv("PATH"))

	logPath := filepath.Join(t.TempDir(), "plugin.log")
	t.Setenv("MOCK_LAUNCHER_PLUGIN_LOG", logPath)

	configDir := filepath.Join(home, ".config", "aide")
	secretsDir := filepath.Join(configDir, "secrets")
	_, id := writePluginStore(t, filepath.Join(secretsDir, "hw1.enc.yaml"), map[string][]byte{"tok1": []byte("secret-hw1")})
	writePluginStore(t, filepath.Join(secretsDir, "hw2.enc.yaml"), map[string][]byte{"tok2": []byte("secret-hw2")})
	t.Setenv("SOPS_AGE_KEY", id)

	// Start clean plugin count after fixture creation.
	_ = os.Remove(logPath)

	cwd := t.TempDir()
	binDir := t.TempDir()
	claudeBin := filepath.Join(binDir, "claude")
	if err := os.WriteFile(claudeBin, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Profile has NO secret at initial launch so Launch succeeds non-interactively,
	// then Quick Menu adds SessionSecretRefs pointing at hw1.enc.yaml.
	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	var validateErr, restartErr, headlessUncachedErr error
	var restartSpec *sessionhost.GenerationSpec
	l := &Launcher{
		ConfigDir:   configDir,
		LookPath:    func(name string) (string, error) { return filepath.Join(binDir, name), nil },
		Interactive: true,
		TrustStore:  trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		SessionHostRunner: func(cfg sessionhost.Config) error {
			// 1. ValidateRestart with UI attached (simulating Quick Menu inline YubiKey modal) on hw1.
			ui := &plugin.ClientUI{
				RequestValue: func(_, _ string, _ bool) (string, error) {
					return "123456", nil
				},
			}
			cand1 := cfg.Initial.State.Clone()
			cand1.SessionSecretRefs = map[string]session.SecretRef{
				"HW1_TOK": {Store: "hw1", Key: "tok1"},
			}
			cs1 := &session.ChangeSet{
				SessionSecretRefs: map[string]session.SecretRef{"HW1_TOK": {Store: "hw1", Key: "tok1"}},
			}
			var valSpec *sessionhost.GenerationSpec
			valSpec, validateErr = cfg.PrepareGeneration(secrets.WithClientUI(context.Background(), ui), cand1, cs1, 2)
			if valSpec != nil {
				_ = valSpec.ApplyRes.Close()
			}

			// 2. Subsequent requestRestart WITHOUT UI in ctx must hit secretCache (zero second prompt!).
			restartSpec, restartErr = cfg.PrepareGeneration(context.Background(), cand1, cs1, 2)
			if restartSpec != nil {
				_ = restartSpec.ApplyRes.Close()
			}

			// 3. Headless reload referencing uncached hw2 must fail fast without /dev/tty.
			cand2 := cfg.Initial.State.Clone()
			cand2.SessionSecretRefs = map[string]session.SecretRef{
				"HW2_TOK": {Store: "hw2", Key: "tok2"},
			}
			cs2 := &session.ChangeSet{
				SessionSecretRefs: map[string]session.SecretRef{"HW2_TOK": {Store: "hw2", Key: "tok2"}},
			}
			var uncachedSpec *sessionhost.GenerationSpec
			uncachedSpec, headlessUncachedErr = cfg.PrepareGeneration(context.Background(), cand2, cs2, 3)
			if uncachedSpec != nil {
				_ = uncachedSpec.ApplyRes.Close()
			}
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if validateErr != nil {
		t.Fatalf("ValidateRestart PrepareGeneration error = %v", validateErr)
	}
	if restartErr != nil {
		t.Fatalf("StateRestarting PrepareGeneration error = %v (expected cache hit)", restartErr)
	}
	if val, ok := envValue(restartSpec.Env, "HW1_TOK"); !ok || val != "secret-hw1" {
		t.Fatalf("restartSpec missing cached HW1_TOK: got (%q, %v)", val, ok)
	}
	if !errors.Is(headlessUncachedErr, secrets.ErrNoTTYPrompt) {
		t.Fatalf("headless uncached store error = %v, want ErrNoTTYPrompt", headlessUncachedErr)
	}

	// Verify hw1 identity-v1 ran only ONCE across ValidateRestart + requestRestart.
	// hw2 also triggered identity-v1 (failing in NonTTYClientUI -> ErrNoTTYPrompt).
	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read plugin log: %v", err)
	}
	idCount := 0
	for _, line := range strings.Fields(string(logData)) {
		if line == "identity-v1" {
			idCount++
		}
	}
	if idCount != 2 {
		t.Fatalf("identity-v1 invocations = %d, want 2 (1 for hw1 validate+restart, 1 fail-fast check for hw2); log=%q", idCount, string(logData))
	}
}

func TestLaunch_InitialInteractivePTYDecryptsWithYubiKeyModal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PTY test requires POSIX")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	t.Setenv("PATH", installLauncherMockPlugin(t, "testmock")+string(os.PathListSeparator)+os.Getenv("PATH"))

	configDir := filepath.Join(home, ".config", "aide")
	storePath := filepath.Join(configDir, "secrets", "hw.enc.yaml")
	_, id := writePluginStore(t, storePath, map[string][]byte{"api_tok": []byte("sk-pty-live")})
	t.Setenv("SOPS_AGE_KEY", id)

	cwd := t.TempDir()
	writeMinimalConfig(t, configDir, fmt.Sprintf(`
agents:
  my-agent:
    binary: /usr/local/bin/my-agent
profiles:
  work:
    agent: my-agent
    sandbox: false
    secret: %s
    env:
      MY_TOKEN: "{{ .secrets.api_tok }}"
default_profile: work
`, storePath))

	ptmx, pts, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = pts.Close() }()
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outMu sync.Mutex
	var ptyOut bytes.Buffer
	promptSeen := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		buf := make([]byte, 4096)
		signalled := false
		for {
			n, rerr := ptmx.Read(buf)
			if n > 0 {
				outMu.Lock()
				ptyOut.Write(buf[:n])
				hasPrompt := strings.Contains(ptyOut.String(), "enter launcher PIN")
				outMu.Unlock()
				if !signalled && hasPrompt {
					signalled = true
					close(promptSeen)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	ctrl := gomock.NewController(t)
	var capturedEnv []string
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ string, _ []string, env []string) error {
			capturedEnv = slices.Clone(env)
			return nil
		})

	errCh := make(chan error, 1)
	go func() {
		l := &Launcher{
			Execer:        mockExec,
			ConfigDir:     configDir,
			Interactive:   true,
			NoSessionHost: true,
			Stdin:         pts,
			Stdout:        pts,
			Stderr:        pts,
			LookPath:      func(_ string) (string, error) { return "/usr/local/bin/my-agent", nil },
		}
		errCh <- l.Launch(cwd, "", nil, false, false, nil, nil)
	}()

	select {
	case <-promptSeen:
	case <-time.After(8 * time.Second):
		outMu.Lock()
		snap := ptyOut.String()
		outMu.Unlock()
		t.Fatalf("timed out waiting for PIN prompt over PTY:\n%s", snap)
	}
	if _, werr := ptmx.Write([]byte("123456\r")); werr != nil {
		t.Fatalf("writing PIN to PTY: %v", werr)
	}

	if err := <-errCh; err != nil {
		_ = ptmx.Close()
		<-readerDone
		t.Fatalf("Launch() error = %v", err)
	}
	_ = pts.Close()
	_ = ptmx.Close()
	<-readerDone

	if got, ok := envValue(capturedEnv, "MY_TOKEN"); !ok || got != "sk-pty-live" {
		t.Fatalf("captured MY_TOKEN = (%q, %v), want sk-pty-live", got, ok)
	}

	// ForceNonTTYSecrets (e.g. --format json) must fail fast with zero ANSI even on a TTY.
	var nonTTYErrBuf bytes.Buffer
	ptmx2, pts2, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open #2: %v", err)
	}
	defer func() { _ = ptmx2.Close(); _ = pts2.Close() }()
	lJSON := &Launcher{
		Execer:             mocks.NewMockExecer(gomock.NewController(t)),
		ConfigDir:          configDir,
		Interactive:        true,
		ForceNonTTYSecrets: true,
		NoSessionHost:      true,
		Stdin:              pts2,
		Stdout:             pts2,
		Stderr:             &nonTTYErrBuf,
		LookPath:           func(_ string) (string, error) { return "/usr/local/bin/my-agent", nil },
	}
	jsonErr := lJSON.Launch(cwd, "", nil, false, false, nil, nil)
	if !errors.Is(jsonErr, secrets.ErrNoTTYPrompt) {
		t.Fatalf("ForceNonTTYSecrets Launch error = %v, want ErrNoTTYPrompt", jsonErr)
	}
	if strings.Contains(nonTTYErrBuf.String(), "\x1b[") {
		t.Fatalf("ForceNonTTYSecrets emitted ANSI escapes: %q", nonTTYErrBuf.String())
	}
}

func TestSecretCache_ResetForProfileAndStaleGenerationDiscard(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "work.enc.yaml")

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	enc, _, _, err := secrets.PrepareKeysWithUI(storePath, map[string][]byte{"tok": []byte("v1")}, []string{id.Recipient().String()}, secrets.NonTTYClientUI())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, enc, 0o600); err != nil {
		t.Fatal(err)
	}

	cache := NewSecretCache("work")
	if got := cache.Profile(); got != "work" {
		t.Fatalf("Profile() = %q, want work", got)
	}

	var calls atomic.Int32
	inFlightStarted := make(chan struct{})
	releaseInFlight := make(chan struct{})
	cache.decrypt = func(_ context.Context, _ string) (map[string]string, error) {
		n := calls.Add(1)
		switch n {
		case 1:
			return map[string]string{"tok": "work-val"}, nil
		case 2:
			close(inFlightStarted)
			<-releaseInFlight
			return map[string]string{"tok": "stale-work-val"}, nil
		default:
			return map[string]string{"tok": fmt.Sprintf("fresh-%d", n)}, nil
		}
	}

	load := cache.Loader(context.Background(), false, nil, nil)
	got1, err := load(storePath)
	if err != nil || got1["tok"] != "work-val" {
		t.Fatalf("initial load = (%v, %v), want work-val", got1, err)
	}
	oldBuf := cache.entries[filepath.Clean(storePath)].values["tok"]

	// Rotate ciphertext on disk so the second load misses and blocks inside decryptPath.
	enc2, _, _, err := secrets.PrepareKeysWithUI(storePath, map[string][]byte{"tok": []byte("v2")}, []string{id.Recipient().String()}, secrets.NonTTYClientUI())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, enc2, 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, lerr := load(storePath)
		done <- lerr
	}()

	select {
	case <-inFlightStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight decrypt")
	}

	// Switch profile while the stale decrypt is still in flight.
	cache.ResetForProfile("personal")
	if got := cache.Profile(); got != "personal" {
		t.Fatalf("Profile() after ResetForProfile = %q, want personal", got)
	}
	for i, b := range oldBuf {
		if b != 0 {
			t.Fatalf("oldBuf[%d] not zeroed on ResetForProfile: %d", i, b)
		}
	}

	// Let the stale decrypt complete; it must NOT populate the new generation.
	close(releaseInFlight)
	if lerr := <-done; lerr != nil {
		t.Fatalf("in-flight load error = %v", lerr)
	}
	if len(cache.entries) != 0 {
		t.Fatalf("stale in-flight decrypt populated cache entries: %v", cache.entries)
	}

	// Cache must remain open after ResetForProfile and cache subsequent loads.
	got3, err := load(storePath)
	if err != nil || got3["tok"] != "fresh-3" {
		t.Fatalf("post-reset load = (%v, %v), want fresh-3", got3, err)
	}
	got4, err := load(storePath)
	if err != nil || got4["tok"] != "fresh-3" {
		t.Fatalf("post-reset cache hit = (%v, %v), want fresh-3", got4, err)
	}
	if calls.Load() != 3 {
		t.Fatalf("decrypt calls = %d, want 3 (no extra decrypt on cache hit)", calls.Load())
	}

	// Close is terminal: ResetForProfile after Close is a no-op and stays closed.
	personalBuf := cache.entries[filepath.Clean(storePath)].values["tok"]
	cache.Close()
	for i, b := range personalBuf {
		if b != 0 {
			t.Fatalf("personalBuf[%d] not zeroed on Close: %d", i, b)
		}
	}
	cache.ResetForProfile("other")
	if got := cache.Profile(); got != "personal" {
		t.Fatalf("ResetForProfile after Close mutated profile to %q, want personal", got)
	}
	if _, err := load(storePath); err != nil {
		t.Fatalf("post-close load error = %v", err)
	}
	if len(cache.entries) != 0 {
		t.Fatalf("post-close load populated cache entries: %v", cache.entries)
	}
}

func TestLauncher_SecretCacheAdoptionAndMismatch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("SOPS_AGE_KEY_FILE", "")

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())

	configDir := filepath.Join(home, ".config", "aide")
	storePath := filepath.Join(configDir, "secrets", "work.enc.yaml")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o700); err != nil {
		t.Fatal(err)
	}
	enc, _, _, err := secrets.PrepareKeysWithUI(storePath, map[string][]byte{"api_tok": []byte("sk-shared-123")}, []string{id.Recipient().String()}, secrets.NonTTYClientUI())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, enc, 0o600); err != nil {
		t.Fatal(err)
	}

	cwd := t.TempDir()
	writeMinimalConfig(t, configDir, fmt.Sprintf(`
agents:
  my-agent:
    binary: /usr/local/bin/my-agent
profiles:
  work:
    agent: my-agent
    sandbox: false
    secret: %s
    env:
      MY_TOKEN: "{{ .secrets.api_tok }}"
  personal:
    agent: my-agent
    sandbox: false
default_profile: work
`, storePath))

	runLaunch := func(cache *SecretCache) []string {
		t.Helper()
		ctrl := gomock.NewController(t)
		var capturedEnv []string
		mockExec := mocks.NewMockExecer(ctrl)
		mockExec.EXPECT().
			Exec(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ string, _ []string, env []string) error {
				capturedEnv = slices.Clone(env)
				return nil
			})
		l := &Launcher{
			Execer:        mockExec,
			ConfigDir:     configDir,
			NoSessionHost: true,
			SecretCache:   cache,
			LookPath:      func(_ string) (string, error) { return "/usr/local/bin/my-agent", nil },
		}
		if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
			t.Fatalf("Launch() error = %v", err)
		}
		return capturedEnv
	}

	// 1. Matching profile: Launcher adopts cache without re-decrypting, then closes it on exit.
	var matchDecrypts atomic.Int32
	matchCache := NewSecretCache("work")
	matchCache.decrypt = func(_ context.Context, path string) (map[string]string, error) {
		matchDecrypts.Add(1)
		return secrets.LoadSecretsMapWithUI(path, secrets.NonTTYClientUI())
	}
	if _, err := matchCache.Loader(context.Background(), false, nil, nil)(storePath); err != nil {
		t.Fatalf("seed matchCache: %v", err)
	}
	matchBuf := matchCache.entries[filepath.Clean(storePath)].values["api_tok"]
	env := runLaunch(matchCache)
	if got, ok := envValue(env, "MY_TOKEN"); !ok || got != "sk-shared-123" {
		t.Fatalf("match Launch MY_TOKEN = (%q, %v), want sk-shared-123", got, ok)
	}
	if matchDecrypts.Load() != 1 {
		t.Fatalf("match Launch decrypt count = %d, want 1 (cache should be adopted)", matchDecrypts.Load())
	}
	for i, b := range matchBuf {
		if b != 0 {
			t.Fatalf("matchBuf[%d] not zeroed after Launch exit: %d", i, b)
		}
	}

	// 2. Mismatched profile: Launcher closes mismatched cache (zeroing entries) and allocates fresh cache.
	mismatchCache := NewSecretCache("personal")
	if _, err := mismatchCache.Loader(context.Background(), false, nil, nil)(storePath); err != nil {
		t.Fatalf("seed mismatchCache: %v", err)
	}
	mismatchBuf := mismatchCache.entries[filepath.Clean(storePath)].values["api_tok"]
	env2 := runLaunch(mismatchCache)
	if got, ok := envValue(env2, "MY_TOKEN"); !ok || got != "sk-shared-123" {
		t.Fatalf("mismatch Launch MY_TOKEN = (%q, %v), want sk-shared-123", got, ok)
	}
	for i, b := range mismatchBuf {
		if b != 0 {
			t.Fatalf("mismatchBuf[%d] not zeroed on profile mismatch: %d", i, b)
		}
	}
	mismatchCache.mu.Lock()
	closed := mismatchCache.closed
	mismatchCache.mu.Unlock()
	if !closed {
		t.Fatal("expected mismatched SecretCache to be terminally closed")
	}
}

func markInteractivePromptedForTest(c *SecretCache) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.interactivePrompted = true
}

func TestSecretCache_InteractivePrompted(t *testing.T) {
	// Nil-safe.
	var nilCache *SecretCache
	if nilCache.InteractivePrompted() {
		t.Fatal("nil SecretCache.InteractivePrompted() = true, want false")
	}
	markInteractivePromptedForTest(nilCache)

	cache := NewSecretCache("work")
	if cache.InteractivePrompted() {
		t.Fatal("new SecretCache.InteractivePrompted() = true, want false")
	}

	markInteractivePromptedForTest(cache)
	if !cache.InteractivePrompted() {
		t.Fatal("expected InteractivePrompted() == true after markInteractivePromptedForTest()")
	}

	cache.ResetForProfile("personal")
	if cache.InteractivePrompted() {
		t.Fatal("expected ResetForProfile to clear InteractivePrompted()")
	}

	markInteractivePromptedForTest(cache)
	if !cache.InteractivePrompted() {
		t.Fatal("expected InteractivePrompted() == true after re-marking post-reset")
	}

	cache.Close()
	if cache.InteractivePrompted() {
		t.Fatal("expected Close to clear InteractivePrompted()")
	}

	markInteractivePromptedForTest(cache)
	if cache.InteractivePrompted() {
		t.Fatal("expected markInteractivePromptedForTest() after Close to be a no-op")
	}
}

func openTestPTY(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	ptmx, pts, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})
	return ptmx, pts
}

func runTestPINResponder(ptmx, pts *os.File, onPrompt func()) func() {
	var once atomic.Bool
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		buf := make([]byte, 4096)
		var accum string
		for {
			n, rerr := ptmx.Read(buf)
			if n > 0 && !once.Load() {
				accum += string(buf[:n])
				if strings.Contains(accum, "enter launcher PIN") {
					if once.CompareAndSwap(false, true) {
						if onPrompt != nil {
							onPrompt()
						}
						_, _ = ptmx.Write([]byte("123456\r"))
					}
				}
			}
			if rerr != nil {
				return
			}
		}
	}()
	return func() {
		_ = pts.Close()
		_ = ptmx.Close()
		<-readerDone
	}
}

func TestSecretCache_InteractivePromptedFromPTYDecrypt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PTY test requires POSIX")
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	t.Setenv("PATH", installLauncherMockPlugin(t, "testmock")+string(os.PathListSeparator)+os.Getenv("PATH"))

	storePath := filepath.Join(home, "hw.enc.yaml")
	_, id := writePluginStore(t, storePath, map[string][]byte{"tok": []byte("sk-hw")})
	t.Setenv("SOPS_AGE_KEY", id)

	ptmx, pts := openTestPTY(t)
	defer runTestPINResponder(ptmx, pts, nil)()

	cache := NewSecretCache("work")
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	got, err := cache.Loader(ctx, true, pts, pts)(storePath)
	if err != nil || got["tok"] != "sk-hw" {
		t.Fatalf("PTY Loader = (%v, %v), want tok=sk-hw", got, err)
	}
	if !cache.InteractivePrompted() {
		t.Fatal("expected SecretCache.InteractivePrompted() == true after PTY YubiKey decrypt")
	}
}

func TestSecretCache_InteractivePromptedLoaderStaysFalse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PTY test requires POSIX")
	}

	t.Run("non-prompted decrypt leaves InteractivePrompted false", func(t *testing.T) {
		home := t.TempDir()
		storePath := filepath.Join(home, "soft.enc.yaml")
		if err := os.WriteFile(storePath, []byte("stub: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		cache := NewSecretCache("work")
		cache.decrypt = func(_ context.Context, _ string) (map[string]string, error) {
			return map[string]string{"tok": "sk-soft"}, nil
		}
		got, err := cache.Loader(context.Background(), true, nil, nil)(storePath)
		if err != nil || got["tok"] != "sk-soft" {
			t.Fatalf("Loader = (%v, %v), want tok=sk-soft", got, err)
		}
		if cache.InteractivePrompted() {
			t.Fatal("expected InteractivePrompted() == false after non-prompted decrypt")
		}
	})

	t.Run("closed cache ignores interactive prompt", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		t.Setenv("SOPS_AGE_KEY_FILE", "")
		t.Setenv("PATH", installLauncherMockPlugin(t, "testmock")+string(os.PathListSeparator)+os.Getenv("PATH"))

		storePath := filepath.Join(home, "hw.enc.yaml")
		_, id := writePluginStore(t, storePath, map[string][]byte{"tok": []byte("sk-closed")})
		t.Setenv("SOPS_AGE_KEY", id)

		ptmx, pts := openTestPTY(t)
		defer runTestPINResponder(ptmx, pts, nil)()

		cache := NewSecretCache("work")
		cache.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		got, err := cache.Loader(ctx, true, pts, pts)(storePath)
		if err != nil || got["tok"] != "sk-closed" {
			t.Fatalf("closed PTY Loader = (%v, %v), want tok=sk-closed", got, err)
		}
		if cache.InteractivePrompted() {
			t.Fatal("expected InteractivePrompted() == false when Loader completes on closed cache")
		}
	})

	t.Run("in-flight prompt invalidated by ResetForProfile", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		t.Setenv("SOPS_AGE_KEY_FILE", "")
		t.Setenv("PATH", installLauncherMockPlugin(t, "testmock")+string(os.PathListSeparator)+os.Getenv("PATH"))

		storePath := filepath.Join(home, "hw.enc.yaml")
		_, id := writePluginStore(t, storePath, map[string][]byte{"tok": []byte("sk-stale")})
		t.Setenv("SOPS_AGE_KEY", id)

		cache := NewSecretCache("work")
		ptmx, pts := openTestPTY(t)
		defer runTestPINResponder(ptmx, pts, func() {
			cache.ResetForProfile("personal")
		})()

		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		got, err := cache.Loader(ctx, true, pts, pts)(storePath)
		if err != nil || got["tok"] != "sk-stale" {
			t.Fatalf("stale-gen PTY Loader = (%v, %v), want tok=sk-stale", got, err)
		}
		if cache.Profile() != "personal" {
			t.Fatalf("Profile() = %q, want personal", cache.Profile())
		}
		if cache.InteractivePrompted() {
			t.Fatal("expected InteractivePrompted() == false after ResetForProfile invalidated in-flight decrypt")
		}
		cache.mu.Lock()
		entryCount := len(cache.entries)
		cache.mu.Unlock()
		if entryCount != 0 {
			t.Fatalf("expected stale in-flight decrypt not to populate cache entries, got %d", entryCount)
		}
	})
}
