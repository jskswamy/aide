package conversation

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestOpenStoreRootAndOpenRegularInRoot(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	symDir := filepath.Join(base, "symdir")
	if err := os.Symlink(realDir, symDir); err != nil {
		t.Fatal(err)
	}
	regPath := filepath.Join(realDir, "ok.jsonl")
	if err := os.WriteFile(regPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(regPath, filepath.Join(realDir, "link.jsonl")); err != nil {
		t.Fatal(err)
	}
	fifoPath := filepath.Join(realDir, "pipe.jsonl")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	if _, err := openStoreRoot("relative/path"); err == nil {
		t.Error("expected relative path rejected")
	}
	if _, err := openStoreRoot(realDir + "/"); err == nil {
		t.Error("expected uncleaned path rejected")
	}
	if _, err := openStoreRoot(filepath.Join(base, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected ErrNotExist for missing root, got %v", err)
	}
	if _, err := openStoreRoot(symDir); err == nil {
		t.Error("expected symlinked store root rejected")
	}
	if _, err := openStoreRoot(regPath); err == nil {
		t.Error("expected regular file store root rejected")
	}

	root, err := openStoreRoot(realDir)
	if err != nil {
		t.Fatalf("openStoreRoot(realDir): %v", err)
	}
	defer func() { _ = root.Close() }()

	f, info, err := openRegularInRoot(root, "ok.jsonl")
	if err != nil {
		t.Fatalf("openRegularInRoot(ok.jsonl): %v", err)
	}
	_ = f.Close()
	if !info.Mode().IsRegular() || info.Size() != 3 {
		t.Errorf("unexpected info: mode=%v size=%d", info.Mode(), info.Size())
	}

	for _, bad := range []string{"", "../real/ok.jsonl", "/etc/passwd", "link.jsonl", "pipe.jsonl"} {
		if bf, _, berr := openRegularInRoot(root, bad); berr == nil {
			_ = bf.Close()
			t.Errorf("expected openRegularInRoot(%q) to fail", bad)
		}
	}
}

func TestPeekRecordKind_Depth1AndZeroAlloc(t *testing.T) {
	cases := []struct {
		name   string
		line   string
		want   string
		wantOK bool
	}{
		{"simple", `{"type":"user","message":"hi"}`, "user", true},
		{"nested ignored", `{"payload":{"type":"user"},"meta":[{"type":"assistant"}],"type":"api-request-blob"}`, "api-request-blob", true},
		{"nested only", `{"payload":{"type":"user"},"count":42}`, "", false},
		{"escaped quotes", `{"note":"a \"type\":\"user\" b","type":"custom-title"}`, "custom-title", true},
		{"whitespace", "  {\n  \"id\": true,\n  \"type\" : \"summary\"\n}", "summary", true},
		{"non-string type", `{"type":123}`, "", false},
		{"empty obj", `{}`, "", false},
		{"malformed", `{"type":"unterminated`, "", false},
		{"not obj", `["type","user"]`, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := peekRecordKind([]byte(tc.line))
			if ok != tc.wantOK || string(got) != tc.want {
				t.Errorf("peekRecordKind = (%q, %v), want (%q, %v)", string(got), ok, tc.want, tc.wantOK)
			}
		})
	}

	line := []byte(`{"payload":{"type":"user"},"n":1,"flag":false,"arr":[1,{"type":"x"}],"type":"assistant"}`)
	allocs := testing.AllocsPerRun(100, func() {
		kind, ok := peekRecordKind(line)
		if !ok || len(kind) != 9 {
			t.Fatal("unexpected peek result")
		}
	})
	if allocs != 0 {
		t.Errorf("peekRecordKind allocated %.2f times/run, want 0", allocs)
	}
}

func TestSeekAndScanJSONLForwardAndBackward(t *testing.T) {
	// Multi-line content with CRLF, empty line, and no trailing newline.
	content := "{\"i\":1}\r\n\n{\"i\":2}\n{\"i\":3}"
	r := bytes.NewReader([]byte(content))

	var fwd []string
	endOff, err := scanJSONLForward(r, 0, func(line []byte) bool {
		fwd = append(fwd, string(line))
		return true
	})
	if err != nil {
		t.Fatalf("scanJSONLForward: %v", err)
	}
	if strings.Join(fwd, "|") != `{"i":1}|{"i":2}|{"i":3}` || endOff != int64(len(content)) {
		t.Errorf("fwd=%v endOff=%d", fwd, endOff)
	}

	// Backward scan over full file.
	var bwd []string
	low, err := scanJSONLBackward(r, int64(len(content)), 0, 0, func(line []byte) bool {
		bwd = append(bwd, string(line))
		return true
	})
	if err != nil {
		t.Fatalf("scanJSONLBackward: %v", err)
	}
	if strings.Join(bwd, "|") != `{"i":3}|{"i":2}|{"i":1}` || low != 0 {
		t.Errorf("bwd=%v low=%d", bwd, low)
	}

	// Early stop backward.
	var stopped []string
	lowStop, err := scanJSONLBackward(r, int64(len(content)), 0, 0, func(line []byte) bool {
		stopped = append(stopped, string(line))
		return false
	})
	if err != nil || len(stopped) != 1 || stopped[0] != `{"i":3}` || lowStop <= 0 {
		t.Errorf("early stop backward: stopped=%v low=%d err=%v", stopped, lowStop, err)
	}

	// Tail seek drains leading partial line.
	big := strings.Repeat("a", jsonlChunkBytes+10) + "\n{\"tail\":true}\n"
	br := bytes.NewReader([]byte(big))
	off, err := seekJSONLTail(br, int64(len(big)), 40)
	if err != nil {
		t.Fatalf("seekJSONLTail: %v", err)
	}
	if off != int64(strings.Index(big, "\n")+1) {
		t.Errorf("seekJSONLTail off=%d, want %d", off, strings.Index(big, "\n")+1)
	}
	rest, _ := io.ReadAll(br)
	if string(rest) != "{\"tail\":true}\n" {
		t.Errorf("rest = %q", string(rest))
	}

	// Oversized line (> MaxJSONLLineBytes) drained safely in both directions.
	huge := "{\"ok\":1}\n" + strings.Repeat("x", MaxJSONLLineBytes+1024) + "\n{\"ok\":2}\n"
	hr := bytes.NewReader([]byte(huge))
	var okFwd []string
	if _, err := scanJSONLForward(hr, 0, func(line []byte) bool {
		okFwd = append(okFwd, string(line))
		return true
	}); err != nil {
		t.Fatalf("forward oversized: %v", err)
	}
	if strings.Join(okFwd, "|") != `{"ok":1}|{"ok":2}` {
		t.Errorf("forward oversized lines = %v", okFwd)
	}

	var okBwd []string
	if _, err := scanJSONLBackward(hr, int64(len(huge)), 0, 0, func(line []byte) bool {
		okBwd = append(okBwd, string(line))
		return true
	}); err != nil {
		t.Fatalf("backward oversized: %v", err)
	}
	if strings.Join(okBwd, "|") != `{"ok":2}|{"ok":1}` {
		t.Errorf("backward oversized lines = %v", okBwd)
	}
}
