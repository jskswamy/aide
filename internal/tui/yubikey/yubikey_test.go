package yubikey

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"filippo.io/age"
	"filippo.io/age/plugin"
	"github.com/creack/pty"

	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui"
)

// TestMockYubiKeyPluginHelper acts as `age-plugin-testmock` when
// MOCK_YK_PLUGIN_HELPER=1 is set so PTY tests exercise real age-plugin-v1 I/O.
func TestMockYubiKeyPluginHelper(_ *testing.T) {
	if os.Getenv("MOCK_YK_PLUGIN_HELPER") != "1" {
		return
	}

	var protocol string
	for _, arg := range os.Args[1:] {
		if strings.HasPrefix(arg, "--age-plugin=") {
			protocol = strings.TrimPrefix(arg, "--age-plugin=")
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

func installMockPlugin(t *testing.T, pluginName string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper requires /bin/sh")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\nMOCK_YK_PLUGIN_HELPER=1 exec %q -test.run=^TestMockYubiKeyPluginHelper$ -- \"$@\"\n", exe)
	if err := os.WriteFile(filepath.Join(dir, "age-plugin-"+pluginName), []byte(script), 0o700); err != nil { // #nosec G306 -- test executable
		t.Fatal(err)
	}
	return dir
}

func TestModal_EscDuringPromptNoneBlocksRetryUntilDoneCloses(t *testing.T) {
	t.Parallel()

	touchStarted := make(chan struct{})
	releaseTouch := make(chan struct{})
	errTouchTimeout := errors.New("touch timed out")

	sess := Start(context.Background(), func(_ context.Context, ui *plugin.ClientUI) error {
		if err := ui.DisplayMessage("yubikey", "Touch your YubiKey"); err != nil {
			return err
		}
		ui.WaitTimer("yubikey")
		close(touchStarted)
		<-releaseTouch
		return errTouchTimeout
	})

	modal := NewModal(tui.DefaultTheme(), "Unlocking Secrets", "Starting...")
	modal.SetSize(80, 24)

	<-touchStarted
	// Drain queued DisplayMessage/WaitTimer events via WaitCmd until settled.
	for range 2 {
		msg := sess.WaitCmd()()
		if em, ok := msg.(EventMsg); ok {
			modal.HandleEvent(em.Event)
		}
	}
	if !strings.Contains(modal.View(80, 24), "Touch your YubiKey") {
		t.Fatalf("expected touch wait message in View:\n%s", modal.View(80, 24))
	}

	// Press Esc during PromptNone (hardware touch wait).
	var cmd tea.Cmd
	modal, cmd = modal.Update(tea.KeyPressMsg{Code: tea.KeyEscape}, sess)
	if cmd != nil {
		t.Fatalf("Esc during PromptNone must not trigger quit cmd immediately, got %v", cmd)
	}
	if !modal.Cancelling() {
		t.Fatal("expected modal.Cancelling() == true after Esc in PromptNone")
	}
	if modal.StatusMsg() != CancellingTouchWaitMsg {
		t.Fatalf("StatusMsg = %q, want %q", modal.StatusMsg(), CancellingTouchWaitMsg)
	}
	if !sess.IsCancelled() {
		t.Fatal("expected sess.IsCancelled() == true after Esc")
	}
	// Session must NOT be done yet while hardware plugin hasn't exited.
	select {
	case <-sess.Done():
		t.Fatal("Done() closed prematurely before plugin released smartcard lock")
	default:
	}

	// Subsequent WaitTimer events and retry/Esc keys must NOT overwrite status or reset cancelling.
	modal.HandleEvent(Event{PluginName: "yubikey", IsWaitTimer: true})
	if modal.StatusMsg() != CancellingTouchWaitMsg {
		t.Fatalf("WaitTimer overwrote cancelling status: %q", modal.StatusMsg())
	}
	modal, _ = modal.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, sess)
	modal, _ = modal.Update(tea.KeyPressMsg{Code: tea.KeyEscape}, sess)
	if !modal.Cancelling() || !strings.Contains(modal.View(80, 24), "Cancelling") {
		t.Fatalf("expected cancelling guard to remain active until doneCh closes:\n%s", modal.View(80, 24))
	}

	// Release plugin touch -> DoneMsg arrives with Done() already closed.
	close(releaseTouch)
	doneMsg := sess.WaitCmd()()
	dm, ok := doneMsg.(DoneMsg)
	if !ok {
		t.Fatalf("expected DoneMsg, got %T", doneMsg)
	}
	if !errors.Is(dm.Err, ErrCancelled) {
		t.Fatalf("expected DoneMsg.Err to wrap ErrCancelled, got %v", dm.Err)
	}
	if !errors.Is(dm.Err, errTouchTimeout) {
		t.Fatalf("expected DoneMsg.Err to preserve underlying error chain, got %v", dm.Err)
	}
	select {
	case <-sess.Done():
	default:
		t.Fatal("expected Done() closed strictly before DoneMsg")
	}
}

func TestModal_RequestValueConfirmAndSanitize(t *testing.T) {
	t.Parallel()

	var gotSecret string
	var gotConfirmed atomic.Bool
	sess := Start(context.Background(), func(_ context.Context, ui *plugin.ClientUI) error {
		pin, err := ui.RequestValue("yubikey\x1b[31m", "Enter \x1b[2JPIN", true)
		if err != nil {
			return err
		}
		gotSecret = pin
		ok, err := ui.Confirm("yubikey", "Proceed?", "Allow", "Deny")
		if err != nil {
			return err
		}
		gotConfirmed.Store(ok)
		return nil
	})

	modal := NewModal(tui.DefaultTheme(), "", "")
	modal.SetSize(80, 24)

	// Receive RequestValue prompt.
	msg := sess.WaitCmd()()
	pm, ok := msg.(PromptMsg)
	if !ok || pm.Prompt.Kind != PromptRequestValue {
		t.Fatalf("expected PromptRequestValue, got %#v", msg)
	}
	modal.HandlePrompt(pm.Prompt)
	if modal.KVInput().EchoMode() != textinput.EchoPassword {
		t.Fatalf("expected EchoPassword for secret prompt")
	}
	view := modal.View(80, 24)
	if strings.Contains(view, "\x1b[31m") || strings.Contains(view, "\x1b[2J") {
		t.Fatalf("ANSI escape leaked into modal View: %q", view)
	}

	for _, r := range "9876" {
		modal, _ = modal.Update(tea.KeyPressMsg{Code: r, Text: string(r)}, sess)
	}
	modal, _ = modal.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, sess)

	// Receive Confirm prompt.
	msg2 := sess.WaitCmd()()
	pm2, ok := msg2.(PromptMsg)
	if !ok || pm2.Prompt.Kind != PromptConfirm {
		t.Fatalf("expected PromptConfirm, got %#v", msg2)
	}
	modal.HandlePrompt(pm2.Prompt)
	confirmView := modal.View(80, 24)
	if !strings.Contains(confirmView, "Allow") || !strings.Contains(confirmView, "Deny") {
		t.Fatalf("expected Confirm labels in view:\n%s", confirmView)
	}
	modal, _ = modal.Update(tea.KeyPressMsg{Code: 'y', Text: "y"}, sess)

	dm, ok := sess.WaitCmd()().(DoneMsg)
	if !ok || dm.Err != nil {
		t.Fatalf("expected nil DoneMsg, got %#v", dm)
	}
	if gotSecret != "9876" || !gotConfirmed.Load() {
		t.Fatalf("gotSecret=%q gotConfirmed=%v", gotSecret, gotConfirmed.Load())
	}
}

func TestRunActionAndDecrypt_NonTTYFailsFastZeroANSI(t *testing.T) {
	t.Parallel()

	var in, out bytes.Buffer
	err := RunActionWithIO(context.Background(), &in, &out, "Unlock", func(_ *plugin.ClientUI) error {
		t.Fatal("action callback must not execute when stream is not a TTY")
		return nil
	})
	if !errors.Is(err, ErrNotTTY) {
		t.Fatalf("err = %v, want ErrNotTTY", err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected zero output/ANSI on non-TTY fail-fast, got %q", out.String())
	}

	_, err = RunDecryptWithIO(context.Background(), &in, &out, "/nonexistent/store.enc.yaml")
	if !errors.Is(err, ErrNotTTY) {
		t.Fatalf("RunDecryptWithIO err = %v, want ErrNotTTY", err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected zero output/ANSI from RunDecryptWithIO on non-TTY, got %q", out.String())
	}
}

func setFastPathDelayForTest(t *testing.T, d time.Duration) {
	t.Helper()
	prev := fastPathDelay
	fastPathDelay = d
	t.Cleanup(func() { fastPathDelay = prev })
}

func writeSoftwareStoreFixture(t *testing.T, filename, key, value string) string {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	t.Setenv("SOPS_AGE_KEY", id.String())
	t.Setenv("SOPS_AGE_KEY_FILE", "")

	storePath := filepath.Join(t.TempDir(), filename)
	prepared, _, _, err := secrets.PrepareKeysWithUI(
		storePath,
		map[string][]byte{key: []byte(value)},
		[]string{id.Recipient().String()},
		secrets.NonTTYClientUI(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}
	return storePath
}

func TestRunActionWithIO_SoftwareKeyFastPathSkipsAltScreenFlash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creack/pty requires POSIX PTY")
	}
	setFastPathDelayForTest(t, 500*time.Millisecond)

	ptyMaster, ptySlave, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() {
		_ = ptyMaster.Close()
		_ = ptySlave.Close()
	}()
	_ = pty.Setsize(ptyMaster, &pty.Winsize{Cols: 80, Rows: 24})

	storePath := writeSoftwareStoreFixture(t, "soft.enc.yaml", "api_key", "sk-soft-fast")

	var drained bytes.Buffer
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		_, _ = io.Copy(&drained, ptyMaster)
	}()

	got, err := RunDecryptWithIO(context.Background(), ptySlave, ptySlave, storePath)
	if err != nil {
		t.Fatalf("RunDecryptWithIO(software): %v", err)
	}
	if got["api_key"] != "sk-soft-fast" {
		t.Fatalf("got = %v, want api_key=sk-soft-fast", got)
	}

	_ = ptySlave.Close()
	<-drainDone
	if strings.Contains(drained.String(), "\x1b[?1049h") {
		t.Fatalf("software key fast-path flashed AltScreen unexpectedly: %q", drained.String())
	}
}

func TestRunDecryptWithIO_PTYMockPluginPINEntry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creack/pty requires POSIX PTY")
	}

	ptyMaster, ptySlave, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() {
		_ = ptyMaster.Close()
		_ = ptySlave.Close()
	}()
	_ = pty.Setsize(ptyMaster, &pty.Winsize{Cols: 80, Rows: 24})

	binDir := installMockPlugin(t, "testmock")
	t.Setenv("PATH", binDir)
	pluginRecipient := plugin.EncodeRecipient("testmock", []byte("mock-recipient-data"))
	pluginIdentity := plugin.EncodeIdentity("testmock", []byte("mock-identity-data"))
	t.Setenv("SOPS_AGE_KEY", pluginIdentity)
	t.Setenv("SOPS_AGE_KEY_FILE", "")

	storePath := filepath.Join(t.TempDir(), "plugin.enc.yaml")
	prepared, _, _, err := secrets.PrepareKeysWithUI(
		storePath,
		map[string][]byte{"token": []byte("sk-pty-ok")},
		[]string{pluginRecipient},
		secrets.NonTTYClientUI(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}

	// Watch PTY output until PIN prompt renders, then type "123456\r".
	promptSeen := make(chan struct{})
	var seenOnce atomic.Bool
	go func() {
		buf := make([]byte, 4096)
		var accum string
		for {
			n, rerr := ptyMaster.Read(buf)
			if n > 0 {
				accum += string(buf[:n])
				if !seenOnce.Load() && strings.Contains(accum, "enter PIN") {
					if seenOnce.CompareAndSwap(false, true) {
						close(promptSeen)
					}
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	go func() {
		select {
		case <-promptSeen:
			_, _ = ptyMaster.Write([]byte("123456\r"))
		case <-time.After(4 * time.Second):
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	got, err := RunDecryptWithIO(ctx, ptySlave, ptySlave, storePath)
	if err != nil {
		t.Fatalf("RunDecryptWithIO(PTY): %v", err)
	}
	if got["token"] != "sk-pty-ok" {
		t.Fatalf("decrypted token = %q, want sk-pty-ok", got["token"])
	}
}

func TestRunActionWithIO_PTYEscDuringPromptNoneHonorsDone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creack/pty requires POSIX PTY")
	}

	ptyMaster, ptySlave, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() {
		_ = ptyMaster.Close()
		_ = ptySlave.Close()
	}()
	_ = pty.Setsize(ptyMaster, &pty.Winsize{Cols: 80, Rows: 24})

	releaseHardware := make(chan struct{})
	var exited atomic.Bool

	cancellingRendered := make(chan struct{})
	touchRendered := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		var accum string
		var sawTouch, sawCancel bool
		for {
			n, rerr := ptyMaster.Read(buf)
			if n > 0 {
				accum += string(buf[:n])
				if !sawTouch && strings.Contains(accum, "Touch mock token") {
					sawTouch = true
					close(touchRendered)
				}
				if !sawCancel && strings.Contains(accum, "Cancelling") {
					sawCancel = true
					close(cancellingRendered)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	go func() {
		select {
		case <-touchRendered:
			_, _ = ptyMaster.Write([]byte("\x1b"))
		case <-time.After(3 * time.Second):
			return
		}
		select {
		case <-cancellingRendered:
			// Give UI a moment to prove it stays blocked until releaseHardware closes.
			time.Sleep(50 * time.Millisecond)
			if exited.Load() {
				return
			}
			close(releaseHardware)
		case <-time.After(3 * time.Second):
			close(releaseHardware)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	runErr := RunActionWithIO(ctx, ptySlave, ptySlave, "Unlocking Secrets", func(ui *plugin.ClientUI) error {
		defer exited.Store(true)
		_ = ui.DisplayMessage("yubikey", "Touch mock token")
		<-releaseHardware
		return errors.New("plugin ended after wait")
	})
	if !errors.Is(runErr, ErrCancelled) {
		t.Fatalf("RunActionWithIO err = %v, want ErrCancelled", runErr)
	}
	if !exited.Load() {
		t.Fatal("RunActionWithIO returned before background hardware wait exited")
	}
}

func TestModal_HandlePromptConciseFieldPrompt(t *testing.T) {
	t.Parallel()
	m := NewModal(tui.DefaultTheme(), "", "")
	m.SetSize(80, 24)

	m.HandlePrompt(Prompt{
		Kind:       PromptRequestValue,
		PluginName: "yubikey",
		Prompt:     "Enter your hardware token touch / PIV PIN",
		Secret:     true,
	})
	pinLines := strings.Join(m.ViewLines(70, 12), "\n")
	if !strings.Contains(pinLines, "Enter your hardware token touch / PIV PIN") {
		t.Fatalf("expected full prompt wrapped above input:\n%s", pinLines)
	}
	if got := m.KVInput().View(70); !strings.Contains(got, "PIN: ") || strings.Contains(got, "Enter your hardware token") {
		t.Fatalf("expected concise PIN: field prompt inside KVInput, got %q", got)
	}

	m.HandlePrompt(Prompt{
		Kind:       PromptRequestValue,
		PluginName: "custom",
		Prompt:     "Provide custom hardware response",
		Secret:     false,
	})
	if got := m.KVInput().View(70); !strings.Contains(got, "Value: ") || strings.Contains(got, "Provide custom hardware") {
		t.Fatalf("expected concise Value: field prompt inside KVInput, got %q", got)
	}
}

func TestModal_RetryErrorState(t *testing.T) {
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	m := NewModal(theme, "Unlocking Secrets", DefaultTouchWaitMsg)
	m.SetSize(70, 14)

	m.HandlePrompt(Prompt{Kind: PromptRequestValue, Prompt: "PIN", Secret: true})
	m.cancelling = true
	m.SetRetryError("no YubiKey found \x1b[31m(unplugged)\x1b[0m")

	if !m.HasRetryError() {
		t.Fatal("expected HasRetryError() == true after SetRetryError")
	}
	if m.Cancelling() {
		t.Fatal("expected SetRetryError to clear cancelling state")
	}
	if m.Prompt().Kind != PromptNone {
		t.Fatalf("expected SetRetryError to clear active prompt, got %v", m.Prompt().Kind)
	}
	if strings.Contains(m.RetryError(), "\x1b[") {
		t.Fatalf("expected RetryError to sanitize ANSI escapes, got %q", m.RetryError())
	}

	view := m.View(70, 14)
	if !strings.Contains(view, "no YubiKey found") || !strings.Contains(view, "r:retry  esc:cancel") {
		t.Fatalf("expected View to render retry error and hint, got:\n%s", view)
	}

	// Mouse click swallowed in retry state.
	var retried, dismissed int
	m, cmd := m.UpdateWithRetry(
		tea.MouseClickMsg{X: 1, Y: 1, Button: tea.MouseLeft},
		nil,
		func() tea.Cmd { retried++; return nil },
		func() { dismissed++ },
	)
	if cmd != nil || retried != 0 || dismissed != 0 || !m.HasRetryError() {
		t.Fatalf("mouse event should be swallowed in retry state")
	}

	// 'r' clears retry error and invokes onRetry.
	sentinel := func() tea.Msg { return "retried" }
	m, cmd = m.UpdateWithRetry(
		tea.KeyPressMsg{Code: 'r', Text: "r"},
		nil,
		func() tea.Cmd { retried++; return sentinel },
		func() { dismissed++ },
	)
	if m.HasRetryError() || retried != 1 || cmd == nil || cmd() != "retried" {
		t.Fatalf("expected 'r' to clear retryErr and invoke onRetry; hasRetry=%v retried=%d", m.HasRetryError(), retried)
	}

	// Enter also triggers retry.
	m.SetRetryError("PC/SC reader busy")
	m, cmd = m.UpdateWithRetry(
		tea.KeyPressMsg{Code: tea.KeyEnter},
		nil,
		func() tea.Cmd { retried++; return sentinel },
		func() { dismissed++ },
	)
	if m.HasRetryError() || retried != 2 || cmd == nil {
		t.Fatalf("expected Enter to clear retryErr and invoke onRetry; hasRetry=%v retried=%d", m.HasRetryError(), retried)
	}

	// Esc clears retry error and invokes onDismiss.
	m.SetRetryError("no reader")
	m, _ = m.UpdateWithRetry(
		tea.KeyPressMsg{Code: tea.KeyEsc},
		nil,
		func() tea.Cmd { retried++; return nil },
		func() { dismissed++ },
	)
	if m.HasRetryError() || dismissed != 1 {
		t.Fatalf("expected Esc to clear retryErr and invoke onDismiss; hasRetry=%v dismissed=%d", m.HasRetryError(), dismissed)
	}

	// Reset clears retry error.
	m.SetRetryError("unplugged")
	m.Reset()
	if m.HasRetryError() || m.RetryError() != "" {
		t.Fatalf("expected Reset to clear retryErr, got %q", m.RetryError())
	}
}

func TestRunActionAndDecryptWithIOResult_PromptedFlag(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creack/pty requires POSIX PTY")
	}

	// Non-TTY returns prompted=false, ErrNotTTY.
	var nonTTYIn, nonTTYOut bytes.Buffer
	if prompted, err := RunActionWithIOResult(context.Background(), &nonTTYIn, &nonTTYOut, "Unlock", func(_ *plugin.ClientUI) error {
		t.Fatal("callback must not execute on non-TTY")
		return nil
	}); prompted || !errors.Is(err, ErrNotTTY) {
		t.Fatalf("non-TTY RunActionWithIOResult = (%v, %v), want (false, ErrNotTTY)", prompted, err)
	}
	if _, prompted, err := RunDecryptWithIOResult(context.Background(), &nonTTYIn, &nonTTYOut, "/nonexistent"); prompted || !errors.Is(err, ErrNotTTY) {
		t.Fatalf("non-TTY RunDecryptWithIOResult = (%v, %v), want (false, ErrNotTTY)", prompted, err)
	}

	openPTY := func(t *testing.T) (*os.File, *os.File) {
		t.Helper()
		m, s, err := pty.Open()
		if err != nil {
			t.Fatalf("pty.Open: %v", err)
		}
		_ = pty.Setsize(m, &pty.Winsize{Cols: 80, Rows: 24})
		t.Cleanup(func() {
			_ = m.Close()
			_ = s.Close()
		})
		return m, s
	}

	t.Run("nil fn returns prompted=false", func(t *testing.T) {
		_, slave := openPTY(t)
		prompted, err := RunActionWithIOResult(context.Background(), slave, slave, "Unlock", nil)
		if prompted || err == nil {
			t.Fatalf("nil fn = (%v, %v), want (false, non-nil err)", prompted, err)
		}
	})

	t.Run("fast path action returns prompted=false", func(t *testing.T) {
		setFastPathDelayForTest(t, 500*time.Millisecond)
		master, slave := openPTY(t)
		var drained bytes.Buffer
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = io.Copy(&drained, master)
		}()

		prompted, err := RunActionWithIOResult(context.Background(), slave, slave, "Unlock", func(_ *plugin.ClientUI) error {
			return nil
		})
		_ = slave.Close()
		<-done
		if prompted || err != nil {
			t.Fatalf("fast-path action = (%v, %v), want (false, nil)", prompted, err)
		}
		if strings.Contains(drained.String(), "\x1b[?1049h") {
			t.Fatalf("fast-path action flashed AltScreen: %q", drained.String())
		}
	})

	t.Run("fast path decrypt returns prompted=false", func(t *testing.T) {
		setFastPathDelayForTest(t, 500*time.Millisecond)
		master, slave := openPTY(t)
		storePath := writeSoftwareStoreFixture(t, "soft.enc.yaml", "k", "v-fast")

		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = io.Copy(io.Discard, master)
		}()

		got, prompted, err := RunDecryptWithIOResult(context.Background(), slave, slave, storePath)
		_ = slave.Close()
		<-done
		if prompted || err != nil || got["k"] != "v-fast" {
			t.Fatalf("fast-path decrypt = (%v, %v, %v), want (k=v-fast, false, nil)", got, prompted, err)
		}
	})

	t.Run("DisplayMessage event returns prompted=true", func(t *testing.T) {
		master, slave := openPTY(t)
		rendered := make(chan struct{})
		release := make(chan struct{})
		readerDone := make(chan struct{})
		var once sync.Once
		go func() {
			defer close(readerDone)
			buf := make([]byte, 4096)
			var accum string
			for {
				n, rerr := master.Read(buf)
				if n > 0 {
					accum += string(buf[:n])
					if strings.Contains(accum, "Touch test token") {
						once.Do(func() {
							close(rendered)
							close(release)
						})
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
		defer func() {
			_ = slave.Close()
			_ = master.Close()
			<-readerDone
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		prompted, err := RunActionWithIOResult(ctx, slave, slave, "Unlock", func(ui *plugin.ClientUI) error {
			if derr := ui.DisplayMessage("yubikey", "Touch test token"); derr != nil {
				return derr
			}
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if !prompted || err != nil {
			t.Fatalf("DisplayMessage action = (%v, %v), want (true, nil)", prompted, err)
		}
		select {
		case <-rendered:
		default:
			t.Fatal("expected overlay to render DisplayMessage")
		}
	})

	t.Run("RequestValue prompt returns prompted=true", func(t *testing.T) {
		master, slave := openPTY(t)
		readerDone := make(chan struct{})
		var once atomic.Bool
		go func() {
			defer close(readerDone)
			buf := make([]byte, 4096)
			var accum string
			for {
				n, rerr := master.Read(buf)
				if n > 0 && !once.Load() {
					accum += string(buf[:n])
					if strings.Contains(accum, "enter PIN now") {
						if once.CompareAndSwap(false, true) {
							_, _ = master.Write([]byte("4242\r"))
						}
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
		defer func() {
			_ = slave.Close()
			_ = master.Close()
			<-readerDone
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		var gotPIN string
		prompted, err := RunActionWithIOResult(ctx, slave, slave, "Unlock", func(ui *plugin.ClientUI) error {
			pin, perr := ui.RequestValue("yubikey", "enter PIN now", true)
			gotPIN = pin
			return perr
		})
		if !prompted || err != nil || gotPIN != "4242" {
			t.Fatalf("RequestValue action = (prompted=%v err=%v pin=%q), want (true, nil, 4242)", prompted, err, gotPIN)
		}
	})

	t.Run("wait past fastPathDelay returns prompted=true", func(t *testing.T) {
		master, slave := openPTY(t)
		release := make(chan struct{})
		readerDone := make(chan struct{})
		var once sync.Once
		go func() {
			defer close(readerDone)
			buf := make([]byte, 4096)
			var accum string
			for {
				n, rerr := master.Read(buf)
				if n > 0 {
					accum += string(buf[:n])
					if strings.Contains(accum, "\x1b[?1049h") ||
						strings.Contains(accum, "Unlock") ||
						strings.Contains(accum, "Touch your YubiKey") {
						once.Do(func() {
							close(release)
						})
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
		defer func() {
			_ = slave.Close()
			_ = master.Close()
			<-readerDone
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		prompted, err := RunActionWithIOResult(ctx, slave, slave, "Unlock", func(_ *plugin.ClientUI) error {
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if !prompted || err != nil {
			t.Fatalf("slow action = (%v, %v), want (true, nil)", prompted, err)
		}
	})
}
