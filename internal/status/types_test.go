package status

import (
	"slices"
	"testing"

	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/ui"
)

func TestSnapshot_NilSafe(t *testing.T) {
	var nilSnap *Snapshot
	if nilSnap.HasFreshGrant() {
		t.Fatal("nil Snapshot.HasFreshGrant() = true, want false")
	}
	b := nilSnap.ToBannerData()
	if b == nil {
		t.Fatal("nil Snapshot.ToBannerData() returned nil")
	}
}

func TestSnapshot_HasFreshGrant(t *testing.T) {
	if (&Snapshot{}).HasFreshGrant() {
		t.Fatal("empty Snapshot.HasFreshGrant() = true, want false")
	}
	noFresh := &Snapshot{
		Capabilities: []ui.CapabilityDisplay{{Name: "go", FreshGrant: false}},
	}
	if noFresh.HasFreshGrant() {
		t.Fatal("non-fresh Snapshot.HasFreshGrant() = true, want false")
	}
	withFresh := &Snapshot{
		Capabilities: []ui.CapabilityDisplay{
			{Name: "go", FreshGrant: false},
			{Name: "k8s", FreshGrant: true},
		},
	}
	if !withFresh.HasFreshGrant() {
		t.Fatal("fresh Snapshot.HasFreshGrant() = false, want true")
	}
}

func TestSnapshot_ToBannerDataFiltersTrustedLayers(t *testing.T) {
	s := &Snapshot{
		Profile: "work",
		Agent:   "claude",
		ProjectLayers: []ui.TrustInfo{
			{Status: "trusted", Path: "/a/.aide.yaml"},
			{Status: "untrusted", Path: "/b/.aide.yaml"},
		},
		NeverAllowPaths: []string{"~/.ssh"},
	}
	b := s.ToBannerData()
	if len(b.TrustFiles) != 1 || b.TrustFiles[0].Path != "/b/.aide.yaml" {
		t.Fatalf("TrustFiles = %+v, want only untrusted layer", b.TrustFiles)
	}
	if b.Trust == nil || b.Trust.Path != "/b/.aide.yaml" {
		t.Fatalf("Trust = %+v, want /b/.aide.yaml", b.Trust)
	}
	if len(b.NeverAllow) != 0 {
		t.Fatalf("NeverAllow = %v, want empty when 0 capabilities active", b.NeverAllow)
	}
}

func TestSnapshot_ToBannerDataSandboxAndWarnings(t *testing.T) {
	tier := sandbox.IsolationTier{Tier: "primary", Backend: "landlock"}
	s := &Snapshot{
		Profile:         "work",
		Capabilities:    []ui.CapabilityDisplay{{Name: "k8s", FreshGrant: true}},
		NeverAllowPaths: []string{"~/.ssh"},
		IsolationTier:   &tier,
		NetworkMode:     "allow_ports",
		AllowPorts:      []int{443, 8080},
		ActiveGuards:    []ui.GuardDisplay{{Name: "ssh"}},
		SkippedGuards:   []ui.GuardDisplay{{Name: "docker"}},
		OptInGuardsOff:  []string{"clipboard"},
		GuardHints:      []string{"hint-1"},
		PreLaunchNotices: []string{
			"notice-1",
			"cred-err",
		},
		CredentialError:   "cred-err",
		ProvisionDriftMsg: "drift-msg",
	}

	b := s.ToBannerData()
	if !slices.Equal(b.NeverAllow, []string{"~/.ssh"}) {
		t.Fatalf("NeverAllow = %v, want [~/.ssh]", b.NeverAllow)
	}
	if b.IsolationTier == nil || b.IsolationTier == s.IsolationTier || b.IsolationTier.Backend != "landlock" {
		t.Fatalf("IsolationTier = %+v, want cloned landlock tier", b.IsolationTier)
	}
	if b.Sandbox == nil || b.Sandbox.Disabled {
		t.Fatalf("Sandbox = %+v, want active sandbox info", b.Sandbox)
	}
	if b.Sandbox.Ports != "443, 8080" {
		t.Fatalf("Sandbox.Ports = %q, want %q", b.Sandbox.Ports, "443, 8080")
	}
	if len(b.Sandbox.Active) != 1 || len(b.Sandbox.Skipped) != 1 || len(b.Sandbox.Available) != 1 || len(b.Sandbox.Hints) != 1 {
		t.Fatalf("Sandbox guard fields unexpected: %+v", b.Sandbox)
	}
	wantWarnings := []string{"notice-1", "cred-err", "drift-msg"}
	if !slices.Equal(b.Warnings, wantWarnings) {
		t.Fatalf("Warnings = %v, want %v", b.Warnings, wantWarnings)
	}

	disabled := (&Snapshot{SandboxDisabled: true}).ToBannerData()
	if disabled.Sandbox == nil || !disabled.Sandbox.Disabled {
		t.Fatalf("disabled Sandbox = %+v, want Disabled=true", disabled.Sandbox)
	}
}
