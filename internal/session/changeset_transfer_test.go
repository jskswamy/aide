package session

import (
	"testing"
	"time"
)

func TestChangeSet_TransferModeValidationIsEmptyHashAndApply(t *testing.T) {
	// TransferMode without Harness must be non-empty AND fail Validate.
	orphan := ChangeSet{TransferMode: "fresh"}
	if orphan.IsEmpty() {
		t.Fatal("ChangeSet{TransferMode: fresh} must not report IsEmpty()")
	}
	if err := orphan.Validate(); err == nil {
		t.Fatal("expected Validate() error when transfer_mode is set without harness")
	}

	bad := ChangeSet{Harness: "codex", TransferMode: "bogus"}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected Validate() error for invalid transfer_mode")
	}

	csTransfer := ChangeSet{Harness: "codex", TransferMode: "transfer"}
	csFresh := ChangeSet{Harness: "codex", TransferMode: "fresh"}
	if err := csTransfer.Validate(); err != nil {
		t.Fatalf("valid transfer changeset failed: %v", err)
	}
	if csTransfer.Hash() == csFresh.Hash() {
		t.Fatal("Hash() must distinguish transfer_mode values")
	}

	st, err := NewState(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	st.CWD = "/tmp/repo"
	st.Harness = "claude"
	st.Agent = "claude"
	st.HarnessSessionID = "claude-sid-1"
	st.Gateway = "claude-only-gw"
	st.UserArgs = []string{"--effort", "high", "--allowedTools", "Bash"}

	// Switching harness without explicit --gateway clears Gateway and UserArgs.
	next, err := csTransfer.Apply(st)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if next.Harness != "codex" || next.HarnessSessionID != "" {
		t.Fatalf("unexpected harness/session: %+v", next)
	}
	if next.Gateway != "" {
		t.Errorf("expected Gateway cleared on harness switch, got %q", next.Gateway)
	}
	if len(next.UserArgs) != 0 {
		t.Errorf("expected UserArgs cleared on harness switch, got %v", next.UserArgs)
	}

	// Switching harness WITH explicit --gateway keeps the new gateway.
	csWithGW := ChangeSet{Harness: "codex", Gateway: "openai-gw", TransferMode: "transfer"}
	nextGW, err := csWithGW.Apply(st)
	if err != nil {
		t.Fatalf("Apply with gateway failed: %v", err)
	}
	if nextGW.Gateway != "openai-gw" {
		t.Errorf("expected explicit Gateway preserved, got %q", nextGW.Gateway)
	}
}
