//go:build unix

package harness

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestAgyLogAndHistory_NonBlockingOnFIFO(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
	logDir := filepath.Join(cliDir, "log")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}

	logFIFO := filepath.Join(logDir, "cli-20261202_100000.log")
	if err := syscall.Mkfifo(logFIFO, 0o600); err != nil {
		t.Fatal(err)
	}
	histFIFO := filepath.Join(cliDir, "history.jsonl")
	if err := syscall.Mkfifo(histFIFO, 0o600); err != nil {
		t.Fatal(err)
	}

	agy, ok := Lookup("agy")
	if !ok {
		t.Fatal("agy descriptor missing")
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		env := map[string]string{"HOME": home, "AIDE_SESSION_CWD": home}
		if id := agy.Resume.TrackProcessSessionID(context.Background(), env, 4242, time.Now().Add(-time.Minute)); id != "" {
			t.Errorf("TrackProcessSessionID on FIFO = %q, want empty", id)
		}
		if id, err := agy.Resume.DiscoverSessionID(context.Background(), env, time.Now().Add(-time.Minute)); err != nil || id != "" {
			t.Errorf("DiscoverSessionID on FIFO = (%q, %v), want (\"\", nil)", id, err)
		}
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("agy tracking/discovery blocked on FIFO")
	}
}
