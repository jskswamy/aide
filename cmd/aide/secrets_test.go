// Package main tests for aide CLI commands.
package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/spf13/cobra"

	"filippo.io/age"
	"filippo.io/age/plugin"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/secrets"
)

func TestSecretsList_JSONFormat_Empty(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	cmd := secretsCmd()
	output.RegisterFlag(cmd)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"list", "--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, buf.String())
	}

	var got []secretsFileEntry
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, buf.String())
	}
	if got == nil {
		t.Error("expected [], got JSON null")
	}
}

func TestSecretsList_RecipientsError_Surfaced(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	secretsDir := config.SecretsDirFrom(xdg)
	if err := os.MkdirAll(secretsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Not a valid sops-encrypted file, so secrets.ListRecipients fails
	// to parse it — this is the "corrupted/unreadable .enc.yaml"
	// diagnostic case this test exists to cover.
	badPath := filepath.Join(secretsDir, "bad.enc.yaml")
	if err := os.WriteFile(badPath, []byte("not a valid sops file\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := secretsCmd()
	output.RegisterFlag(cmd)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"list", "--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, buf.String())
	}

	var got []secretsFileEntry
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, buf.String())
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 entry, got %+v", got)
	}
	if got[0].Error == "" {
		t.Errorf("expected Error to be set for unparseable file, got %+v", got[0])
	}
	if len(got[0].Recipients) != 0 {
		t.Errorf("expected no Recipients when Error is set, got %+v", got[0])
	}

	// Human mode must show the error line, not render as zero recipients.
	buf.Reset()
	cmd = secretsCmd()
	output.RegisterFlag(cmd)
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"list"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, buf.String())
	}
	if !strings.Contains(buf.String(), "Recipients: (error:") {
		t.Errorf("expected human output to show recipients error, got:\n%s", buf.String())
	}
}

func TestSecretsKeys_JSONFormat_NotFound(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	cmd := secretsCmd()
	output.RegisterFlag(cmd)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"keys", "nope", "--format", "json"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected error for missing secrets file")
	}
}

func setupTestEditorScript(t *testing.T) {
	t.Helper()
	binDir := t.TempDir()
	editorScript := filepath.Join(binDir, "fake-editor.sh")
	script := "#!/bin/sh\nprintf 'api_key: test-secret\\n' > \"$1\"\n"
	if err := os.WriteFile(editorScript, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", editorScript)
}

func TestSecretsCreate_WithoutAgeKeyFlag(t *testing.T) {
	setupTestEditorScript(t)

	id1, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	id2, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("single key auto-selected", func(t *testing.T) {
		home := t.TempDir()
		xdg := filepath.Join(home, ".config")
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", xdg)
		t.Setenv("SOPS_AGE_KEY", id1.String())
		t.Setenv("SOPS_AGE_KEY_FILE", "")

		cmd := secretsCmd()
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs([]string{"create", "single"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute: %v\noutput: %s", err, buf.String())
		}
		if !strings.Contains(buf.String(), "Using age key: "+id1.Recipient().String()) {
			t.Errorf("expected 'Using age key' output, got:\n%s", buf.String())
		}
		encPath := filepath.Join(config.SecretsDirFrom(xdg), "single.enc.yaml")
		recs, err := secrets.ListRecipients(encPath)
		if err != nil || len(recs) != 1 || recs[0] != id1.Recipient().String() {
			t.Errorf("ListRecipients = %v, %v; want [%s]", recs, err, id1.Recipient().String())
		}
	})

	t.Run("multiple keys on TTY prompts and selects choice", func(t *testing.T) {
		home := t.TempDir()
		xdg := filepath.Join(home, ".config")
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", xdg)
		t.Setenv("SOPS_AGE_KEY", id1.String()+"\n"+id2.String()+"\n")
		t.Setenv("SOPS_AGE_KEY_FILE", "")

		origTTY := isInputTTY
		isInputTTY = func(_ *cobra.Command) bool { return true }
		t.Cleanup(func() { isInputTTY = origTTY })

		cmd := secretsCmd()
		var buf bytes.Buffer
		cmd.SetIn(strings.NewReader("2\n"))
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs([]string{"create", "multi"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute: %v\noutput: %s", err, buf.String())
		}
		if !strings.Contains(buf.String(), "Multiple age keys found:") {
			t.Errorf("expected multi-key prompt, got:\n%s", buf.String())
		}
		encPath := filepath.Join(config.SecretsDirFrom(xdg), "multi.enc.yaml")
		recs, err := secrets.ListRecipients(encPath)
		if err != nil || len(recs) != 1 || recs[0] != id2.Recipient().String() {
			t.Errorf("ListRecipients = %v, %v; want [%s]", recs, err, id2.Recipient().String())
		}
	})

	t.Run("zero keys on TTY generates key and encrypts", func(t *testing.T) {
		home := t.TempDir()
		xdg := filepath.Join(home, ".config")
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", xdg)
		t.Setenv("SOPS_AGE_KEY", "")
		t.Setenv("SOPS_AGE_KEY_FILE", "")

		origTTY := isInputTTY
		isInputTTY = func(_ *cobra.Command) bool { return true }
		t.Cleanup(func() { isInputTTY = origTTY })

		cmd := secretsCmd()
		var buf bytes.Buffer
		cmd.SetIn(strings.NewReader("\n"))
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs([]string{"create", "zerokey"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute: %v\noutput: %s", err, buf.String())
		}
		if !strings.Contains(buf.String(), "✓ Generated age key at") {
			t.Errorf("expected generated key message, got:\n%s", buf.String())
		}
		encPath := filepath.Join(config.SecretsDirFrom(xdg), "zerokey.enc.yaml")
		recs, err := secrets.ListRecipients(encPath)
		if err != nil || len(recs) != 1 {
			t.Fatalf("ListRecipients = %v, %v; want 1 recipient", recs, err)
		}
	})
}

func TestMockCLIAgePluginHelper(_ *testing.T) {
	if os.Getenv("MOCK_CLI_PLUGIN_HELPER") != "1" {
		return
	}

	var protocol string
	for _, arg := range os.Args[1:] {
		if strings.HasPrefix(arg, "--age-plugin=") {
			protocol = strings.TrimPrefix(arg, "--age-plugin=")
		}
	}
	if logPath := os.Getenv("MOCK_CLI_PLUGIN_LOG"); logPath != "" {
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
		writeStanza("request-secret", []byte("enter PIN"))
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

func installCLIMockPlugin(t *testing.T, pluginName string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("mock plugin helper script requires POSIX shell")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable(): %v", err)
	}
	binDir := t.TempDir()
	scriptPath := filepath.Join(binDir, "age-plugin-"+pluginName)
	script := fmt.Sprintf("#!/bin/sh\nMOCK_CLI_PLUGIN_HELPER=1 exec %q -test.run=^TestMockCLIAgePluginHelper$ -- \"$@\"\n", exe)
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatalf("write mock plugin: %v", err)
	}
	return binDir
}

func TestSecretsKeys_NonTTYAndJSONFailFastNoANSI(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	t.Setenv("PATH", installCLIMockPlugin(t, "testmock")+":"+os.Getenv("PATH"))

	rec := plugin.EncodeRecipient("testmock", []byte("r1"))
	id := plugin.EncodeIdentity("testmock", []byte("id1"))
	t.Setenv("SOPS_AGE_KEY", id)

	secretsDir := config.SecretsDirFrom(xdg)
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(secretsDir, "hw.enc.yaml")
	prepared, _, _, err := secrets.PrepareKeysWithUI(
		storePath,
		map[string][]byte{"api_key": []byte("sk-hw")},
		[]string{rec},
		&plugin.ClientUI{},
	)
	if err != nil {
		t.Fatalf("PrepareKeysWithUI: %v", err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("non-TTY fails fast without ANSI", func(t *testing.T) {
		cmd := secretsCmd()
		output.RegisterFlag(cmd)
		var outBuf, errBuf bytes.Buffer
		cmd.SetIn(strings.NewReader(""))
		cmd.SetOut(&outBuf)
		cmd.SetErr(&errBuf)
		cmd.SetArgs([]string{"keys", "hw"})
		err := cmd.Execute()
		if !errors.Is(err, secrets.ErrNoTTYPrompt) {
			t.Fatalf("err = %v, want ErrNoTTYPrompt", err)
		}
		if strings.Contains(outBuf.String()+errBuf.String(), "\x1b[") {
			t.Fatalf("non-TTY path emitted ANSI escapes: out=%q err=%q", outBuf.String(), errBuf.String())
		}
	})

	t.Run("JSON format fails fast without ANSI even when isInputTTY=true", func(t *testing.T) {
		origTTY := isInputTTY
		isInputTTY = func(_ *cobra.Command) bool { return true }
		t.Cleanup(func() { isInputTTY = origTTY })

		cmd := secretsCmd()
		output.RegisterFlag(cmd)
		var outBuf, errBuf bytes.Buffer
		cmd.SetIn(strings.NewReader("123456\n"))
		cmd.SetOut(&outBuf)
		cmd.SetErr(&errBuf)
		cmd.SetArgs([]string{"keys", "hw", "--format", "json"})
		err := cmd.Execute()
		if !errors.Is(err, secrets.ErrNoTTYPrompt) {
			t.Fatalf("err = %v, want ErrNoTTYPrompt", err)
		}
		if strings.Contains(outBuf.String()+errBuf.String(), "\x1b[") {
			t.Fatalf("JSON path emitted ANSI escapes: out=%q err=%q", outBuf.String(), errBuf.String())
		}
	})
}

func TestSecretsEdit_SinglePassDecryptWithMockPluginPTY(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PTY test requires POSIX")
	}
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	t.Setenv("PATH", installCLIMockPlugin(t, "testmock")+":"+os.Getenv("PATH"))

	logPath := filepath.Join(t.TempDir(), "plugin.log")
	t.Setenv("MOCK_CLI_PLUGIN_LOG", logPath)

	rec := plugin.EncodeRecipient("testmock", []byte("r1"))
	id := plugin.EncodeIdentity("testmock", []byte("id1"))
	t.Setenv("SOPS_AGE_KEY", id)

	secretsDir := config.SecretsDirFrom(xdg)
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(secretsDir, "hw.enc.yaml")
	prepared, _, _, err := secrets.PrepareKeysWithUI(
		storePath,
		map[string][]byte{"existing": []byte("v1")},
		[]string{rec},
		&plugin.ClientUI{},
	)
	if err != nil {
		t.Fatalf("PrepareKeysWithUI: %v", err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}
	// Reset plugin log so only `secrets edit` invocations are counted.
	_ = os.Remove(logPath)

	editorScript := filepath.Join(t.TempDir(), "edit.sh")
	if err := os.WriteFile(editorScript, []byte("#!/bin/sh\nprintf 'added_key: v2\\n' >> \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", editorScript)

	ptmx, pts, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = pts.Close() }()
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	origTTY := isInputTTY
	isInputTTY = func(_ *cobra.Command) bool { return true }
	t.Cleanup(func() { isInputTTY = origTTY })

	// Wait on PTY output until PIN prompt appears, submit PIN, then drain PTY.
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
				hasPrompt := strings.Contains(ptyOut.String(), "enter PIN")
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

	errCh := make(chan error, 1)
	go func() {
		cmd := secretsCmd()
		output.RegisterFlag(cmd)
		cmd.SetIn(pts)
		cmd.SetOut(pts)
		cmd.SetErr(pts)
		cmd.SetArgs([]string{"edit", "hw"})
		errCh <- cmd.Execute()
	}()

	select {
	case <-promptSeen:
	case <-time.After(8 * time.Second):
		outMu.Lock()
		snap := ptyOut.String()
		outMu.Unlock()
		t.Fatalf("timed out waiting for PIN prompt in PTY output:\n%s", snap)
	}
	if _, werr := ptmx.Write([]byte("123456\r")); werr != nil {
		t.Fatalf("writing PIN to PTY: %v", werr)
	}

	if err := <-errCh; err != nil {
		_ = ptmx.Close()
		<-readerDone
		outMu.Lock()
		snap := ptyOut.String()
		outMu.Unlock()
		t.Fatalf("secrets edit failed: %v\npty out:\n%s", err, snap)
	}
	_ = pts.Close()
	_ = ptmx.Close()
	<-readerDone

	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("reading plugin log: %v", err)
	}
	lines := strings.Fields(string(logData))
	identityCount := 0
	recipientCount := 0
	for _, l := range lines {
		switch l {
		case "identity-v1":
			identityCount++
		case "recipient-v1":
			recipientCount++
		}
	}
	if identityCount != 1 {
		t.Errorf("identity-v1 count = %d, want 1 (single-pass edit); log=%q", identityCount, string(logData))
	}
	if recipientCount != 1 {
		t.Errorf("recipient-v1 count = %d, want 1; log=%q", recipientCount, string(logData))
	}
}

func TestSecretsRotate_WithPluginRecipientAndMockIdentity(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	t.Setenv("PATH", installCLIMockPlugin(t, "testmock")+":"+os.Getenv("PATH"))

	id1, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id1.String())

	secretsDir := config.SecretsDirFrom(xdg)
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(secretsDir, "rot.enc.yaml")
	prepared, _, _, err := secrets.PrepareKeysWithUI(
		storePath,
		map[string][]byte{"k": []byte("v")},
		[]string{id1.Recipient().String()},
		secrets.NonTTYClientUI(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}

	pluginRec := plugin.EncodeRecipient("testmock", []byte("yk-slot"))
	cmd := secretsCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"rotate", "rot", "--add-key", pluginRec})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("rotate failed: %v\n%s", err, buf.String())
	}
	recs, err := secrets.ListRecipients(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[1] != pluginRec {
		t.Fatalf("ListRecipients = %v, want %s included", recs, pluginRec)
	}
}

func TestPrepareSecretsStagingDir_XDGRuntimeAndFallback(t *testing.T) {
	t.Run("uses XDG_RUNTIME_DIR/aide-<pid> with 0700 and cleans up", func(t *testing.T) {
		xdgRuntime, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("XDG_RUNTIME_DIR", xdgRuntime)

		stagingDir, cleanup, err := prepareSecretsStagingDir()
		if err != nil {
			t.Fatalf("prepareSecretsStagingDir: %v", err)
		}
		pidDir := filepath.Join(xdgRuntime, fmt.Sprintf("aide-%d", os.Getpid()))
		if filepath.Dir(stagingDir) != pidDir {
			t.Errorf("stagingDir = %q, want inside %q", stagingDir, pidDir)
		}
		for _, p := range []string{pidDir, stagingDir} {
			info, serr := os.Lstat(p)
			if serr != nil {
				t.Fatalf("Lstat(%s): %v", p, serr)
			}
			if info.Mode().Perm() != 0o700 {
				t.Errorf("%s perm = %04o, want 0700", p, info.Mode().Perm())
			}
		}

		cleanup()
		if _, err := os.Lstat(stagingDir); !os.IsNotExist(err) {
			t.Errorf("stagingDir still exists after cleanup: err=%v", err)
		}
		if _, err := os.Lstat(pidDir); !os.IsNotExist(err) {
			t.Errorf("pidDir still exists after cleanup: err=%v", err)
		}
	})

	t.Run("falls back to os.TempDir when XDG_RUNTIME_DIR unset or relative", func(t *testing.T) {
		customTmp := t.TempDir()
		t.Setenv("TMPDIR", customTmp)
		for _, val := range []string{"", "relative/runtime"} {
			t.Setenv("XDG_RUNTIME_DIR", val)
			stagingDir, cleanup, err := prepareSecretsStagingDir()
			if err != nil {
				t.Fatalf("prepareSecretsStagingDir(%q): %v", val, err)
			}
			wantParent := filepath.Join(os.TempDir(), fmt.Sprintf("aide-%d", os.Getpid()))
			if filepath.Dir(stagingDir) != wantParent {
				cleanup()
				t.Fatalf("stagingDir = %q, want inside %q", stagingDir, wantParent)
			}
			cleanup()
		}
	})

	t.Run("rejects symlinked aide-<pid> directory", func(t *testing.T) {
		xdgRuntime := t.TempDir()
		t.Setenv("XDG_RUNTIME_DIR", xdgRuntime)
		victim := t.TempDir()
		pidLink := filepath.Join(xdgRuntime, fmt.Sprintf("aide-%d", os.Getpid()))
		if err := os.Symlink(victim, pidLink); err != nil {
			t.Skip("cannot create symlink:", err)
		}
		if _, _, err := prepareSecretsStagingDir(); err == nil {
			t.Fatal("expected prepareSecretsStagingDir to reject symlinked pidDir")
		}
	})
}

func TestStartStagingSignalWatcher(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			sigCh := make(chan os.Signal, 1)
			stopped := false
			wiped := false
			exited := make(chan os.Signal, 1)

			cleanup := startStagingSignalWatcher(
				sigCh,
				func() { stopped = true },
				func() { wiped = true },
				func(s os.Signal) { exited <- s },
			)
			sigCh <- sig

			select {
			case got := <-exited:
				if got != sig {
					t.Errorf("exited with signal %v, want %v", got, sig)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for signal watcher exit")
			}
			cleanup()
			if !stopped || !wiped {
				t.Errorf("stopped=%v wiped=%v, want both true", stopped, wiped)
			}
		})
	}

	t.Run("normal cleanup stops watcher without calling exit", func(t *testing.T) {
		sigCh := make(chan os.Signal, 1)
		stopped := false
		wiped := false
		exited := false
		cleanup := startStagingSignalWatcher(
			sigCh,
			func() { stopped = true },
			func() { wiped = true },
			func(os.Signal) { exited = true },
		)
		cleanup()
		if !stopped || wiped || exited {
			t.Errorf("stopped=%v wiped=%v exited=%v, want true/false/false", stopped, wiped, exited)
		}
	})
}

func TestSecretsCreateAndEdit_StageUnderXDGRuntimeDirAndCleanUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock editor requires POSIX shell")
	}
	xdgCfg := t.TempDir()
	xdgRuntime, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", xdgCfg)
	t.Setenv("XDG_RUNTIME_DIR", xdgRuntime)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SOPS_AGE_KEY_FILE", "")

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())

	binDir := t.TempDir()
	stagedLog := filepath.Join(t.TempDir(), "staged.log")
	editorScript := filepath.Join(binDir, "mock-editor.sh")
	script := fmt.Sprintf(`#!/bin/sh
echo "$1" >> %q
printf 'API_KEY: "secret-value"\n' > "$1"
`, stagedLog)
	if err := os.WriteFile(editorScript, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", editorScript)

	// 1. aide secrets create stages inside XDG_RUNTIME_DIR/aide-<pid> and wipes after exit.
	createCmd := secretsCmd()
	var buf bytes.Buffer
	createCmd.SetOut(&buf)
	createCmd.SetErr(&buf)
	createCmd.SetArgs([]string{"create", "app", "--age-key", id.Recipient().String()})
	if err := createCmd.Execute(); err != nil {
		t.Fatalf("secrets create failed: %v\n%s", err, buf.String())
	}

	// 2. aide secrets edit also stages inside XDG_RUNTIME_DIR/aide-<pid> and wipes after exit.
	editCmd := secretsCmd()
	buf.Reset()
	editCmd.SetOut(&buf)
	editCmd.SetErr(&buf)
	editCmd.SetArgs([]string{"edit", "app"})
	if err := editCmd.Execute(); err != nil {
		t.Fatalf("secrets edit failed: %v\n%s", err, buf.String())
	}

	data, err := os.ReadFile(stagedLog)
	if err != nil {
		t.Fatalf("reading stagedLog: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 staged paths recorded, got %d: %q", len(lines), string(data))
	}
	wantPrefix := filepath.Join(xdgRuntime, fmt.Sprintf("aide-%d", os.Getpid())) + string(filepath.Separator)
	for _, p := range lines {
		if !strings.HasPrefix(p, wantPrefix) {
			t.Errorf("staged path %q not under XDG runtime dir prefix %q", p, wantPrefix)
		}
		if _, statErr := os.Lstat(p); !os.IsNotExist(statErr) {
			t.Errorf("staged file %q survived cleanup: err=%v", p, statErr)
		}
	}
	if _, statErr := os.Lstat(strings.TrimSuffix(wantPrefix, string(filepath.Separator))); !os.IsNotExist(statErr) {
		t.Errorf("pid staging dir survived cleanup: err=%v", statErr)
	}
}
