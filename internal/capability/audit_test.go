package capability

import (
	"strings"
	"testing"
)

func TestCredentialWarnings_DetectsKnownVars(t *testing.T) {
	envAllow := []string{"AWS_PROFILE", "AWS_SECRET_ACCESS_KEY", "VAULT_TOKEN", "KUBECONFIG"}
	warnings := CredentialWarnings(envAllow)

	if len(warnings) != 2 {
		t.Fatalf("len(warnings) = %d, want 2", len(warnings))
	}

	want := map[string]bool{"AWS_SECRET_ACCESS_KEY": true, "VAULT_TOKEN": true}
	for _, w := range warnings {
		if !want[w] {
			t.Errorf("unexpected warning: %q", w)
		}
	}
}

func TestCredentialWarnings_Empty(t *testing.T) {
	warnings := CredentialWarnings([]string{"KUBECONFIG", "AWS_PROFILE"})
	if len(warnings) != 0 {
		t.Errorf("expected no warnings, got %v", warnings)
	}
}

func TestCredentialWarnings_Nil(t *testing.T) {
	warnings := CredentialWarnings(nil)
	if len(warnings) != 0 {
		t.Errorf("expected no warnings, got %v", warnings)
	}
}

func TestCredentialWarnings_TangledPassword(t *testing.T) {
	warnings := CredentialWarnings([]string{"TANGLED_USER", "TANGLED_PASSWORD"})
	if len(warnings) != 1 || warnings[0] != "TANGLED_PASSWORD" {
		t.Errorf("CredentialWarnings = %v, want [TANGLED_PASSWORD]", warnings)
	}
}

func TestCompositionWarnings_NoWarningsWithoutNetworkUnguards(t *testing.T) {
	// With redundant guards removed, networkUnguards is empty.
	// Composition warnings require both credentials and network-capable unguards.
	caps := []ResolvedCapability{
		{
			Name:     "aws",
			EnvAllow: []string{"AWS_SECRET_ACCESS_KEY"},
		},
		{
			Name:     "k8s",
			EnvAllow: []string{"KUBECONFIG"},
		},
	}

	warnings := CompositionWarnings(caps)
	if len(warnings) != 0 {
		t.Errorf("expected no composition warnings (no network unguards), got %v", warnings)
	}
}

func TestCompositionWarnings_NoCredentials(t *testing.T) {
	caps := []ResolvedCapability{
		{
			Name:     "k8s",
			EnvAllow: []string{"KUBECONFIG"},
		},
	}

	warnings := CompositionWarnings(caps)
	if len(warnings) != 0 {
		t.Errorf("expected no warnings, got %v", warnings)
	}
}

func TestCompositionWarnings_CredentialWithoutNetwork(t *testing.T) {
	caps := []ResolvedCapability{
		{
			Name:     "creds-only",
			EnvAllow: []string{"AWS_SECRET_ACCESS_KEY", "VAULT_TOKEN"},
		},
	}

	warnings := CompositionWarnings(caps)
	if len(warnings) != 0 {
		t.Errorf("expected no warnings when no network unguards, got %v", warnings)
	}
}

func TestCompositionWarnings_MultiplexersAndBivouac(t *testing.T) {
	for _, mux := range []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"} {
		warnings := CompositionWarnings([]ResolvedCapability{
			{Name: "custom-" + mux, Sources: []string{"custom-" + mux, mux}},
		})
		if len(warnings) != 1 || !strings.Contains(warnings[0], mux) || !strings.Contains(warnings[0], "outside the sandbox") {
			t.Errorf("CompositionWarnings(%s) = %v, want out-of-sandbox warning", mux, warnings)
		}
	}

	bivOnly := CompositionWarnings([]ResolvedCapability{
		{Name: "bivouac", Sources: []string{"bivouac"}},
	})
	if len(bivOnly) != 1 || !strings.Contains(bivOnly[0], ".local/state/herdr/client") || !strings.Contains(bivOnly[0], "--with herdr") {
		t.Errorf("CompositionWarnings(bivouac only) = %v", bivOnly)
	}

	bivWithHerdr := CompositionWarnings([]ResolvedCapability{
		{Name: "bivouac", Sources: []string{"bivouac"}},
		{Name: "herdr", Sources: []string{"herdr"}},
	})
	if len(bivWithHerdr) != 2 {
		t.Errorf("CompositionWarnings(bivouac+herdr) = %v, want 2 warnings", bivWithHerdr)
	}
}
