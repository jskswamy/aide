//go:build unix

package usage

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestEnrichSessions_RejectsFIFONonBlocking(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	fifoClaude := filepath.Join(tmp, "fifo-claude")
	fifoProj := filepath.Join(fifoClaude, "projects", "-Users-dev")
	if err := os.MkdirAll(fifoProj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(fifoProj, "sessions-index.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(fifoProj, "fifo-1.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}

	sessions := []Session{
		{SessionID: "fifo-1", Agent: "claude"},
	}
	enrichSessions(context.Background(), sessions, sessionMetaDirs{
		claudeDirs: []string{fifoClaude},
	})

	if sessions[0].Project != "" || sessions[0].Title != "" {
		t.Errorf("FIFO entry must not enrich or hang: got (%q, %q)", sessions[0].Project, sessions[0].Title)
	}
}
