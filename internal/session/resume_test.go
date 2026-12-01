package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestResolveResume(t *testing.T) {
	store := NewStore(t.TempDir())
	repoDir := filepath.Join(t.TempDir(), "repo")
	otherDir := filepath.Join(t.TempDir(), "other")
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkRepo := filepath.Join(t.TempDir(), "repo-link")
	if err := os.Symlink(repoDir, symlinkRepo); err != nil {
		t.Fatal(err)
	}

	t1 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	stOld := State{
		Version:       CurrentVersion,
		AideSessionID: "00000000-0000-4000-8000-000000000001",
		CreatedAt:     t1,
		UpdatedAt:     t1,
		CWD:           repoDir,
		ProjectRoot:   repoDir,
		Harness:       "claude",
	}
	stNewestRepo := State{
		Version:       CurrentVersion,
		AideSessionID: "00000000-0000-4000-8000-000000000002",
		CreatedAt:     t2,
		UpdatedAt:     t2,
		CWD:           repoDir,
		ProjectRoot:   repoDir,
		Harness:       "pi",
	}
	stOther := State{
		Version:       CurrentVersion,
		AideSessionID: "00000000-0000-4000-8000-000000000003",
		CreatedAt:     t3,
		UpdatedAt:     t3,
		CWD:           otherDir,
		ProjectRoot:   otherDir,
		Harness:       "codex",
	}
	for _, st := range []State{stOld, stNewestRepo, stOther} {
		if err := store.Save(st); err != nil {
			t.Fatal(err)
		}
	}

	// Exact UUID match.
	rr, err := ResolveResume(store, stOld.AideSessionID, otherDir)
	if err != nil || rr.Mode != ResumeModeSession || rr.State == nil || rr.State.AideSessionID != stOld.AideSessionID {
		t.Fatalf("exact UUID ResolveResume = (%+v, %v)", rr, err)
	}

	// "latest" and "" match newest for CWD (even via symlink).
	for _, arg := range []string{"latest", ""} {
		rr, err := ResolveResume(store, arg, symlinkRepo)
		if err != nil || rr.Mode != ResumeModeSession || rr.State == nil || rr.State.AideSessionID != stNewestRepo.AideSessionID {
			t.Fatalf("ResolveResume(%q, symlink) = (%+v, %v)", arg, rr, err)
		}
	}

	// "latest" with no matching CWD falls back to ResumeModeContinue.
	rrNone, err := ResolveResume(store, "latest", t.TempDir())
	if err != nil || rrNone.Mode != ResumeModeContinue {
		t.Fatalf("no-match latest = (%+v, %v), want ResumeModeContinue", rrNone, err)
	}

	// Unknown UUID falls back to ResumeModeHarnessID.
	missingUUID := "99999999-9999-4999-8999-999999999999"
	rrHarnessUUID, err := ResolveResume(store, missingUUID, repoDir)
	if err != nil || rrHarnessUUID.Mode != ResumeModeHarnessID || rrHarnessUUID.HarnessSessionID != missingUUID {
		t.Fatalf("missing UUID = (%+v, %v)", rrHarnessUUID, err)
	}

	// Non-UUID (including traversal-looking string) returns ResumeModeHarnessID without hitting disk.
	rrRaw, err := ResolveResume(store, "../etc/passwd", repoDir)
	if err != nil || rrRaw.Mode != ResumeModeHarnessID || rrRaw.HarnessSessionID != "../etc/passwd" {
		t.Fatalf("non-UUID = (%+v, %v)", rrRaw, err)
	}

	// Corrupt UUID session file fails closed.
	corruptID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	p, err := store.Path(corruptID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveResume(store, corruptID, repoDir); err == nil {
		t.Error("expected fail-closed error on corrupt UUID session file")
	}
}
