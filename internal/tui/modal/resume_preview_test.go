package modal_test

import (
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui/modal"
)

func TestBuildResumePreviewAllLaunchableHarnesses(t *testing.T) {
	t.Parallel()
	var count int
	for _, d := range harness.All() {
		if !d.Launchable() {
			continue
		}
		count++
		st := session.State{
			AideSessionID:    "550e8400-e29b-41d4-a716-446655440000",
			Harness:          d.Name,
			HarnessSessionID: "native-sid-123",
			CWD:              "/tmp/proj",
		}
		// Gateway switch preserves HarnessSessionID.
		prev := modal.BuildResumePreview(st, &session.ChangeSet{Gateway: "gw-beta"})
		if prev.FreshConversation {
			t.Fatalf("harness %s gateway switch unexpectedly marked FreshConversation", d.Name)
		}
		if prev.HarnessSessionID != "native-sid-123" {
			t.Fatalf("harness %s gateway switch cleared HarnessSessionID", d.Name)
		}
		if !strings.Contains(prev.Command, "aide --resume 550e8400-e29b-41d4-a716-446655440000") {
			t.Fatalf("harness %s command missing aide --resume: %q", d.Name, prev.Command)
		}
		if !strings.Contains(prev.HarnessCmd, d.Name) {
			t.Fatalf("harness %s HarnessCmd missing name: %q", d.Name, prev.HarnessCmd)
		}

		// Empty HarnessSessionID falls back to ContinueArgs only when the harness
		// does not use directory discovery (which avoids --last / --resume latest).
		stNoID := st
		stNoID.HarnessSessionID = ""
		prevCont := modal.BuildResumePreview(stNoID, nil)
		if prevCont.FreshConversation || !strings.Contains(prevCont.HarnessCmd, d.Name) {
			t.Fatalf("harness %s continue preview unexpected: %+v", d.Name, prevCont)
		}
		if d.Resume.HasDirDiscovery() {
			if prevCont.HarnessCmd != d.Name {
				t.Fatalf("dir-scanned harness %s with empty ID unexpectedly previewed continue args: %q", d.Name, prevCont.HarnessCmd)
			}
			if prevCont.Warning == "" {
				t.Fatalf("dir-scanned harness %s with empty ID missing warning in preview", d.Name)
			}
		}
	}
	if count != 12 {
		t.Fatalf("expected 12 launchable harnesses, got %d", count)
	}
}

func TestBuildResumePreviewHarnessSwitchModes(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID:    "550e8400-e29b-41d4-a716-446655440000",
		Harness:          "claude",
		HarnessSessionID: "claude-sid-999",
		CWD:              "/tmp/proj",
	}

	// 1. Default transfer into interactive harness (codex).
	prevInteractive := modal.BuildResumePreview(st, &session.ChangeSet{Harness: "codex"})
	if prevInteractive.FreshConversation {
		t.Fatal("expected FreshConversation=false when transferring")
	}
	if !strings.Contains(prevInteractive.Command, "transfers conversation via initial catch-up prompt") {
		t.Fatalf("unexpected interactive preview: %+v", prevInteractive)
	}

	// 2. Transfer into passive harness (pi).
	prevPassive := modal.BuildResumePreview(st, &session.ChangeSet{Harness: "pi"})
	if !strings.Contains(prevPassive.Command, "transfers conversation silently (idle prompt)") {
		t.Fatalf("unexpected passive preview: %+v", prevPassive)
	}

	// 3. Transfer into notice-only harness (goose).
	prevNotice := modal.BuildResumePreview(st, &session.ChangeSet{Harness: "goose"})
	if !strings.Contains(prevNotice.Command, "writes handoff file (prints path on start)") {
		t.Fatalf("unexpected notice-only preview: %+v", prevNotice)
	}

	// 4. Fresh mode (explicit override or config default "fresh").
	for _, tc := range []struct {
		name string
		cs   *session.ChangeSet
		def  string
	}{
		{"explicit fresh", &session.ChangeSet{Harness: "codex", TransferMode: "fresh"}, "transfer"},
		{"default fresh", &session.ChangeSet{Harness: "codex"}, "fresh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev := modal.BuildResumePreviewWithDefault(st, tc.cs, tc.def)
			if !prev.FreshConversation {
				t.Fatal("expected FreshConversation=true")
			}
			if prev.HarnessSessionID != "" {
				t.Fatalf("expected cleared HarnessSessionID, got %q", prev.HarnessSessionID)
			}
			if !strings.Contains(strings.ToLower(prev.Warning), "fresh conversation") {
				t.Fatalf("expected fresh conversation warning, got %q", prev.Warning)
			}
			if !strings.Contains(prev.Command, "codex") || strings.Contains(prev.HarnessCmd, "claude-sid-999") {
				t.Fatalf("unexpected HarnessCmd on switch: %+v", prev)
			}
		})
	}
}

func TestBuildChangeDiffAndFormatText(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           "/tmp/proj",
	}
	d := modal.NewDraftState(st, nil, nil, "/tmp")
	if text := modal.FormatChangeDiffText(d); !strings.Contains(text, "no pending changes") {
		t.Fatalf("empty diff text = %q", text)
	}

	_ = d.SetScope(session.ScopeProject)
	_ = d.AddCapability("k8s")
	_ = d.SetVariants("python", []string{"uv"})
	_ = d.AddPath(modal.PathKindRead, "/tmp/ro")
	_ = d.AddPath(modal.PathKindRead, "/opt/outside")
	_ = d.AddPath(modal.PathKindWrite, "/tmp/rw")
	_ = d.AddPath(modal.PathKindDeny, "/tmp/deny")
	_ = d.ToggleGuard("multiplexer")
	_ = d.SetNetworkMode("none")
	_ = d.AddAllowPort(5432)
	b := true
	d.SetAutoApprove(&b)
	_ = d.SetGateway("gw-beta")
	_ = d.SetHarness("codex")
	_ = d.SetSessionEnv("RUST_BACKTRACE", "1")
	_ = d.SetSessionSecretRef("API_TOKEN", "work", "api_tok")
	_ = d.StageTrustApproval(modal.TrustFileReview{
		Path:     "/tmp/proj/.aide.yaml",
		RawBytes: []byte("capabilities: [k8s]\n"),
	})

	diffText := modal.FormatChangeDiffText(d)
	for _, want := range []string{
		"+ cap: k8s (High Access, .aide.yaml)",
		"~ scope: project (persistent save (.aide.yaml))",
		"~ variants: python=uv (.aide.yaml)",
		"+ read: ~/ro (.aide.yaml)",
		"+ read: /opt/outside (.aide.yaml)",
		"+ write: ~/rw (.aide.yaml)",
		"- deny: ~/deny (.aide.yaml)",
		"- guard: multiplexer (unguard, .aide.yaml)",
		"~ network: none (.aide.yaml)",
		"+ port: 5432 (.aide.yaml)",
		"~ auto-approve: true (.aide.yaml)",
		"~ gateway: gw-beta (resumes conversation, this session only)",
		"~ harness: claude -> codex (transfers conversation via initial catch-up prompt, .aide.yaml)",
		"+ env: RUST_BACKTRACE=1 (.aide.yaml)",
		"+ secret: API_TOKEN -> work:api_tok (SOPS ref, this session only)",
		"! trust: ~/proj/.aide.yaml (approve .aide.yaml on apply)",
		"~ agent-dir: ~/rw (grant RW, .aide.yaml)",
	} {
		if !strings.Contains(diffText, want) {
			t.Errorf("diff text missing %q\nfull diff:\n%s", want, diffText)
		}
	}
}

func TestBuildChangeDiffAndResumePreview_EnvAllowAndResumeTarget(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
	}
	d := modal.NewDraftState(st, nil, nil, "/home/alice")
	d.StageEnvAllow("FOO_*")
	d.StageUnsetEnvAllow("OLD_VAR")
	if !d.HasPendingChanges() || d.ChangeCount() != 2 {
		t.Fatalf("expected 2 pending env-allow changes, got %d", d.ChangeCount())
	}
	diffText := modal.FormatChangeDiffText(d)
	for _, want := range []string{"+ env-allow: FOO_*", "- env-allow: OLD_VAR"} {
		if !strings.Contains(diffText, want) {
			t.Errorf("diff missing %q:\n%s", want, diffText)
		}
	}

	// SetResumeTarget is mutually exclusive with other ChangeSet fields and enforces session scope.
	d.SetResumeTarget(&session.ResumeTarget{
		Harness:          "opencode",
		HarnessSessionID: "ses_abc123",
	})
	if !d.HasPendingChanges() || d.ChangeCount() != 1 {
		t.Fatalf("expected 1 pending ResumeTarget change after mutual-exclusion reset, got %d", d.ChangeCount())
	}
	if err := d.SetScope(session.ScopeProject); err == nil {
		t.Fatal("expected SetScope(ScopeProject) rejected when ResumeTarget is set")
	}
	if diffRT := modal.FormatChangeDiffText(d); !strings.Contains(diffRT, "~ resume: opencode:ses_abc123") {
		t.Errorf("resume diff missing target:\n%s", diffRT)
	}
	prev := modal.BuildResumePreviewWithDefault(st, d.ChangeSetPtr(), "transfer")
	if prev.Harness != "opencode" || prev.HarnessSessionID != "ses_abc123" || !strings.Contains(prev.HarnessCmd, "ses_abc123") {
		t.Fatalf("unexpected ResumePreview: %+v", prev)
	}
}
