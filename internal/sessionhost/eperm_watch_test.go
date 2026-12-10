package sessionhost

import (
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/osc"
	"github.com/jskswamy/aide/internal/sessionctl"
)

func TestEPERMWatcher_FeedSplitChunksANSIAndDedup(t *testing.T) {
	t.Parallel()

	home := filepath.Join("/tmp", "aide-eperm-home")
	w := newEPERMWatcher()

	// Normal output must not trigger.
	if p, wr, ok := w.Feed([]byte("building project...\r\nall tests passed\n"), home); ok {
		t.Fatalf("normal output unexpectedly matched: path=%q write=%v", p, wr)
	}

	// False positives: URLs and bare root "/" must be ignored.
	if p, wr, ok := w.Feed([]byte("GET https://example.com/api: permission denied\nopen /: operation not permitted\n"), home); ok {
		t.Fatalf("false positive matched: path=%q write=%v", p, wr)
	}

	// Split across chunks with ANSI CSI color codes and OSC 8 hyperlink.
	chunk1 := []byte("\x1b[31mEPERM: operation")
	chunk2 := []byte(" not permitted: \x1b]8;;file://" + home + "/.ssh/id_ed25519\x07~/.ssh/id_ed25519\x1b]8;;\x07\x1b[0m\n")

	if p, wr, ok := w.Feed(chunk1, home); ok {
		t.Fatalf("partial chunk unexpectedly matched: path=%q write=%v", p, wr)
	}
	gotPath, gotWrite, ok := w.Feed(chunk2, home)
	wantSSH := filepath.Join(home, ".ssh", "id_ed25519")
	if !ok || gotPath != wantSSH || gotWrite {
		t.Fatalf("Feed(chunk2) = (%q, %v, %v), want (%q, false, true)", gotPath, gotWrite, ok, wantSSH)
	}
	if !w.ClearActive() {
		t.Fatal("expected ClearActive() to return true after match")
	}
	if w.ClearActive() {
		t.Fatal("expected second ClearActive() to return false")
	}

	// Repeat for the same normalized path is deduplicated within generation.
	repeat := []byte("EACCES: open '" + wantSSH + "': permission denied\n")
	if p, wr, ok := w.Feed(repeat, home); ok {
		t.Fatalf("duplicate path should be deduplicated, got (%q, %v)", p, wr)
	}

	// Different path with write denial (EROFS / write) triggers cleanly.
	writeLine := []byte("\x1b[33mwrite " + filepath.Join(home, ".aws", "credentials") + ": Read-only file system\x1b[0m\r\n")
	gotPath, gotWrite, ok = w.Feed(writeLine, home)
	wantAWS := filepath.Join(home, ".aws", "credentials")
	if !ok || gotPath != wantAWS || !gotWrite {
		t.Fatalf("Feed(writeLine) = (%q, %v, %v), want (%q, true, true)", gotPath, gotWrite, ok, wantAWS)
	}

	// Oversized line without newline stays bounded at maxEPERMLineBytes.
	huge := make([]byte, maxEPERMLineBytes+512)
	for i := range huge {
		huge[i] = 'a'
	}
	if _, _, ok := w.Feed(huge, home); ok {
		t.Fatal("oversized non-EPERM line matched unexpectedly")
	}
	if len(w.lineBuf) > maxEPERMLineBytes {
		t.Fatalf("lineBuf exceeded cap: len=%d > %d", len(w.lineBuf), maxEPERMLineBytes)
	}
	if _, _, ok := w.Feed([]byte("\n"), home); ok {
		t.Fatal("flushing oversized non-EPERM line matched unexpectedly")
	}
}

func TestEPERM_EmitBlockedAndClear(t *testing.T) {
	t.Parallel()

	home := filepath.Join("/tmp", "aide-emit-home")
	sshKey := filepath.Join(home, ".ssh", "id_ed25519")

	t.Run("multiplexer_emits_7501_and_777_with_prefix_hint_and_clears", func(t *testing.T) {
		t.Parallel()

		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		defer func() { _ = r.Close() }()

		h, err := NewHost(Config{
			OuterStdout: w,
			Stderr:      io.Discard,
			HomeDir:     home,
			Panes:       sessionctl.Panes{RexBlock: "block:rex-1"},
			Initial: &GenerationSpec{
				Binary: "/bin/true",
				Prefix: PrefixConfig{
					Enabled:   true,
					PrefixKey: 0x02, // Ctrl+B
					Bindings: []ActionBindingSpec{
						{Action: HotkeyModal, Key: 'm'},
					},
				},
			},
		})
		if err != nil {
			_ = w.Close()
			t.Fatalf("NewHost: %v", err)
		}

		// Calling EmitEPERMClear before any EPERM must emit nothing.
		h.EmitEPERMClear()

		h.EmitEPERMBlocked(sshKey, false)
		h.EmitEPERMClear()
		// Second clear must be a no-op.
		h.EmitEPERMClear()
		// Stage blocked uses the same dynamic hotkey hint.
		h.EmitStageBlocked("")

		_ = w.Close()
		outBytes, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		out := string(outBytes)

		wantMsg := "Permission denied (read): ~/.ssh/id_ed25519 — press Ctrl+B m to allow"
		want7501 := osc.Format7501Blocked("aide-eperm", "aide", wantMsg)
		want777 := "\x1b]777;notify;aide: Permission denied (read);~/.ssh/id_ed25519 — press Ctrl+B m to allow" + osc.ST
		wantClear := osc.Format7501Clear("aide-eperm")
		wantStageMsg := base64.StdEncoding.EncodeToString([]byte("Permission change staged — press Ctrl+B m to review"))
		wantStage := "\x1b]7501;state=blocked:kind=permission:id=aide-stage:app=aide:msg=" + wantStageMsg + osc.ST

		if !strings.Contains(out, want7501) {
			t.Errorf("missing OSC 7501 blocked:\ngot:  %q\nwant: %q", out, want7501)
		}
		if !strings.Contains(out, want777) {
			t.Errorf("missing OSC 777 notify:\ngot:  %q\nwant: %q", out, want777)
		}
		if count := strings.Count(out, wantClear); count != 1 {
			t.Errorf("OSC 7501 clear count = %d, want 1 in %q", count, out)
		}
		if !strings.Contains(out, wantStage) {
			t.Errorf("missing dynamic stage blocked:\ngot:  %q\nwant: %q", out, wantStage)
		}
	})

	t.Run("standalone_omits_777_and_uses_default_tui_key", func(t *testing.T) {
		t.Parallel()

		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		defer func() { _ = r.Close() }()

		h, err := NewHost(Config{
			OuterStdout: w,
			Stderr:      io.Discard,
			HomeDir:     home,
			Initial: &GenerationSpec{
				Binary: "/bin/true",
			},
		})
		if err != nil {
			_ = w.Close()
			t.Fatalf("NewHost: %v", err)
		}

		h.EmitEPERMBlocked(sshKey, true)
		_ = w.Close()
		outBytes, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("ReadAll: %v", err)
		}
		out := string(outBytes)

		wantMsg := "Permission denied (write): ~/.ssh/id_ed25519 — press Ctrl+] to allow"
		want7501 := osc.Format7501Blocked("aide-eperm", "aide", wantMsg)
		if out != want7501 {
			t.Errorf("standalone output = %q, want %q", out, want7501)
		}
		if strings.Contains(out, "\x1b]777;") {
			t.Errorf("standalone output should not include OSC 777, got %q", out)
		}
	})
}

func TestEPERMWatcher_FullGenerationHistoryAndModalSuppression(t *testing.T) {
	t.Parallel()
	home := filepath.Join("/tmp", "aide-hist-home")
	w := newEPERMWatcher()

	// Feed > 64 lines of noise plus multiple EPERM denials (even in a single chunk).
	var chunk strings.Builder
	chunk.WriteString("EPERM: open '" + filepath.Join(home, ".ssh", "id_ed25519") + "': operation not permitted\n")
	chunk.WriteString("write " + filepath.Join(home, ".aws", "credentials") + ": Read-only file system\n")
	for i := 0; i < 80; i++ {
		chunk.WriteString("normal build output line\n")
	}
	_, _, ok := w.Feed([]byte(chunk.String()), home)
	if !ok {
		t.Fatal("expected Feed to match EPERM")
	}

	recs := w.Records()
	if len(recs) != 2 {
		t.Fatalf("Records() len = %d, want 2: %+v", len(recs), recs)
	}
	if recs[0].Path != filepath.Join(home, ".ssh", "id_ed25519") || recs[0].Write {
		t.Fatalf("recs[0] = %+v", recs[0])
	}
	if recs[1].Path != filepath.Join(home, ".aws", "credentials") || !recs[1].Write {
		t.Fatalf("recs[1] = %+v", recs[1])
	}
}
