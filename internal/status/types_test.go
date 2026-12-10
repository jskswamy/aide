package status

import (
	"testing"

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
