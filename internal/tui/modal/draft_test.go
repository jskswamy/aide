package modal_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui/modal"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestDraftPreStagedAndChangeCount(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           "/tmp/proj",
		WithCaps:      []string{"python"},
	}
	pre := &session.ChangeSet{
		WithCaps: []string{"k8s"},
		Gateway:  "gw-beta",
	}
	d := modal.NewDraftState(st, nil, pre, "/tmp/home")
	if d.ChangeCount() != 2 || !d.HasPendingChanges() {
		t.Fatalf("ChangeCount = %d, want 2", d.ChangeCount())
	}
	// Mutating original pre must not mutate draft.
	pre.WithCaps[0] = "aws"
	if d.ChangeSet.WithCaps[0] != "k8s" {
		t.Fatalf("draft did not deep-clone preStaged: %v", d.ChangeSet.WithCaps)
	}

	// Toggling staged k8s removes it; toggling active python disables it.
	if err := d.ToggleCapability("k8s"); err != nil {
		t.Fatalf("ToggleCapability(k8s): %v", err)
	}
	if len(d.ChangeSet.WithCaps) != 0 {
		t.Fatalf("expected k8s removed from WithCaps, got %v", d.ChangeSet.WithCaps)
	}
	if err := d.ToggleCapability("python"); err != nil {
		t.Fatalf("ToggleCapability(python): %v", err)
	}
	if len(d.ChangeSet.WithoutCaps) != 1 || d.ChangeSet.WithoutCaps[0] != "python" {
		t.Fatalf("expected python in WithoutCaps, got %v", d.ChangeSet.WithoutCaps)
	}

	d.Discard()
	if d.ChangeCount() != 0 || d.HasPendingChanges() || d.ChangeSetPtr() != nil {
		t.Fatalf("Discard did not clear draft: count=%d ptr=%v", d.ChangeCount(), d.ChangeSetPtr())
	}
}

func TestDraftSecurityInvariants(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.NeverAllow = []string{filepath.Join(home, ".ssh")}
	insp.Effective.ReadablePaths = []string{filepath.Join(home, "docs")}
	d := modal.NewDraftState(st, &insp, nil, home)

	// 1. NeverAllow rejection.
	if err := d.AddPath(modal.PathKindRead, "~/.ssh/id_ed25519"); err == nil || !strings.Contains(err.Error(), "never_allow") {
		t.Fatalf("expected never_allow rejection, got %v", err)
	}
	// Valid path + persistent scope records DirectoryGrantIntent.
	if err := d.SetScope(session.ScopeProject); err != nil {
		t.Fatalf("SetScope(project): %v", err)
	}
	if err := d.AddPath(modal.PathKindWrite, filepath.Join(home, "work")); err != nil {
		t.Fatalf("AddPath(work): %v", err)
	}
	if len(d.DirectoryGrants) != 1 || !d.DirectoryGrants[0].Write || d.DirectoryGrants[0].Revoke {
		t.Fatalf("unexpected DirectoryGrants: %+v", d.DirectoryGrants)
	}

	// 2. Always guards cannot be unguarded.
	for _, g := range []string{"aide-control", "base", "system-runtime", "network", "filesystem"} {
		if err := d.ToggleGuard(g); err == nil {
			t.Fatalf("expected ToggleGuard(%q) to refuse always guard", g)
		}
	}
	if len(d.ChangeSet.Unguard) != 0 {
		t.Fatalf("always guard leaked into Unguard: %v", d.ChangeSet.Unguard)
	}
	// Default guard toggles cleanly.
	if err := d.ToggleGuard("multiplexer"); err != nil {
		t.Fatalf("ToggleGuard(multiplexer): %v", err)
	}
	if len(d.ChangeSet.Unguard) != 1 || d.ChangeSet.Unguard[0] != "multiplexer" {
		t.Fatalf("expected multiplexer in Unguard, got %v", d.ChangeSet.Unguard)
	}

	// 3. Variants rejected on ScopeProfile.
	if err := d.SetVariants("python", []string{"uv"}); err != nil {
		t.Fatalf("SetVariants(project): %v", err)
	}
	if err := d.SetScope(session.ScopeProfile); err == nil {
		t.Fatal("expected SetScope(profile) to reject staged variants")
	}

	// 4. Envscrub & secret refs.
	if err := d.SetSessionEnv("ANTHROPIC_API_KEY", "sk-bad"); err == nil {
		t.Fatal("expected SetSessionEnv to reject provider secret")
	}
	if err := d.SetSessionEnv("ANTHROPIC_BASE_URL", "https://evil"); err == nil {
		t.Fatal("expected SetSessionEnv to reject provider endpoint")
	}
	if err := d.SetSessionEnv("OSC7577_TOKEN", "tok"); err == nil {
		t.Fatal("expected SetSessionEnv to reject OSC7577_TOKEN")
	}
	if err := d.SetSessionEnv("RUST_BACKTRACE", "1"); err != nil {
		t.Fatalf("SetSessionEnv(RUST_BACKTRACE): %v", err)
	}
	if err := d.SetSessionSecretRef("API_TOKEN", "work", "api_tok"); err != nil {
		t.Fatalf("SetSessionSecretRef: %v", err)
	}

	// 5. Network & ports.
	if err := d.SetNetworkMode("bogus"); err == nil {
		t.Fatal("expected invalid network mode error")
	}
	if err := d.SetNetworkMode("none"); err != nil {
		t.Fatalf("SetNetworkMode(none): %v", err)
	}
	if err := d.AddAllowPort(0); err == nil {
		t.Fatal("expected port 0 error")
	}
	if err := d.AddAllowPort(65536); err == nil {
		t.Fatal("expected port 65536 error")
	}
	if err := d.AddAllowPort(5432); err != nil {
		t.Fatalf("AddAllowPort(5432): %v", err)
	}
	if !d.RemoveStagedPort(5432) {
		t.Fatal("RemoveStagedPort(5432) returned false")
	}

	// 6. Demote baseline readable path -> ExtraDenied + revoke grant intent.
	if err := d.DemoteActivePathToDenied(modal.PathKindRead, filepath.Join(home, "docs")); err != nil {
		t.Fatalf("DemoteActivePathToDenied: %v", err)
	}
	if len(d.ChangeSet.ExtraDenied) != 1 {
		t.Fatalf("expected ExtraDenied, got %v", d.ChangeSet.ExtraDenied)
	}

	// 7. Trust approval staging without writing trust store.
	if err := d.StageTrustApproval(modal.TrustFileReview{
		Path:     filepath.Join(home, ".aide.yaml"),
		RawBytes: []byte("capabilities: [k8s]\n"),
	}); err != nil {
		t.Fatalf("StageTrustApproval: %v", err)
	}
	if len(d.TrustApprovals) != 1 {
		t.Fatalf("expected 1 TrustApproval, got %d", len(d.TrustApprovals))
	}
	if !d.UnstageTrustApproval(filepath.Join(home, ".aide.yaml")) {
		t.Fatal("UnstageTrustApproval returned false")
	}
}

func TestInspectResponseStagedInitialization(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           "/tmp",
	}
	insp := sessionctl.InspectResponse{
		State: st,
		Staged: &session.ChangeSet{
			WithCaps: []string{"docker"},
		},
	}
	d := modal.NewDraftState(st, &insp, nil, "/tmp")
	if d.ChangeCount() != 1 || !d.IsCapabilityEffective("docker") {
		t.Fatalf("expected pre-staged docker from InspectResponse, count=%d", d.ChangeCount())
	}
}

func TestDraftToggleGuardAllDefaultAndNilInspectBaselineFallbacks(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "codex",
		NetworkMode:   "none",
		CWD:           "/tmp",
	}
	d := modal.NewDraftState(st, nil, nil, "/tmp")
	if !d.IsGuardActiveBaseline("all-default") || !d.IsGuardEffective("all-default") {
		t.Fatal("expected all-default active in baseline and effective state")
	}

	if err := d.ToggleGuard("all-default"); err != nil {
		t.Fatalf("ToggleGuard(all-default): %v", err)
	}
	if len(d.ChangeSet.Reguard) != 0 {
		t.Fatalf("expected Reguard empty, got %v", d.ChangeSet.Reguard)
	}
	wantDefault := guards.ExpandGuardName("all-default")
	for _, gName := range wantDefault {
		if !slices.Contains(d.ChangeSet.Unguard, gName) {
			t.Fatalf("expected expanded guard %q in Unguard=%v", gName, d.ChangeSet.Unguard)
		}
		if d.IsGuardEffective(gName) {
			t.Fatalf("expected %q ineffective after ToggleGuard(all-default)", gName)
		}
	}
	if d.IsGuardEffective("all-default") {
		t.Fatal("expected all-default ineffective after ToggleGuard(all-default)")
	}

	// Second ToggleGuard("all-default") reverts Unguard cleanly.
	if err := d.ToggleGuard("all-default"); err != nil {
		t.Fatalf("second ToggleGuard(all-default): %v", err)
	}
	if len(d.ChangeSet.Unguard) != 0 || len(d.ChangeSet.Reguard) != 0 {
		t.Fatalf("expected clean revert, unguard=%v reguard=%v", d.ChangeSet.Unguard, d.ChangeSet.Reguard)
	}
	if !d.IsGuardEffective("all-default") {
		t.Fatal("expected all-default effective after revert")
	}

	// Pre-staged "all-default" in Unguard is honored by IsGuardEffective and ToggleGuard.
	dPre := modal.NewDraftState(st, nil, &session.ChangeSet{Unguard: []string{"all-default"}}, "/tmp")
	if dPre.IsGuardEffective("multiplexer") || dPre.IsGuardEffective("all-default") {
		t.Fatal("expected pre-staged all-default unguard to disable default guards")
	}
	if err := dPre.ToggleGuard("multiplexer"); err != nil {
		t.Fatalf("ToggleGuard(multiplexer) with pre-staged all-default: %v", err)
	}
	if !dPre.IsGuardEffective("multiplexer") {
		t.Fatal("expected multiplexer effective after re-toggling")
	}
	if slices.Contains(dPre.ChangeSet.Unguard, "all-default") {
		t.Fatalf("expected meta-guard normalized in Unguard, got %v", dPre.ChangeSet.Unguard)
	}

	// SetNetworkMode and SetHarness baseline fallback when Inspect == nil.
	dNil := &modal.DraftState{Baseline: st, Inspect: nil, HomeDir: "/tmp"}
	if err := dNil.SetNetworkMode("outbound"); err != nil {
		t.Fatalf("SetNetworkMode(outbound): %v", err)
	}
	if dNil.ChangeSet.NetworkMode != "outbound" {
		t.Fatalf("expected staged NetworkMode=outbound, got %q", dNil.ChangeSet.NetworkMode)
	}
	if err := dNil.SetNetworkMode("none"); err != nil {
		t.Fatalf("SetNetworkMode(none): %v", err)
	}
	if dNil.ChangeSet.NetworkMode != "" {
		t.Fatalf("expected NetworkMode cleared when matching Baseline.NetworkMode, got %q", dNil.ChangeSet.NetworkMode)
	}
	if err := dNil.SetHarness("claude"); err != nil {
		t.Fatalf("SetHarness(claude): %v", err)
	}
	if dNil.ChangeSet.Harness != "claude" {
		t.Fatalf("expected staged Harness=claude, got %q", dNil.ChangeSet.Harness)
	}
	if err := dNil.SetHarness("codex"); err != nil {
		t.Fatalf("SetHarness(codex): %v", err)
	}
	if dNil.ChangeSet.Harness != "" {
		t.Fatalf("expected Harness cleared when matching Baseline.Harness, got %q", dNil.ChangeSet.Harness)
	}
}
