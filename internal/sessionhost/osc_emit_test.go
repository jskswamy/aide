package sessionhost

import (
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/session"
)

func TestBuildKeptAideArgv_SecretExclusionAndCapDedup(t *testing.T) {
	t.Parallel()

	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		WithCaps:      []string{"k8s", "docker"},
	}
	cli := []string{
		"--profile", "work",
		"--with", "k8s",
		"-N",
		"--api-key=super-secret-value",
		"--token", "another-secret",
		"--",
		"positional-secret",
	}

	got := BuildKeptAideArgv(st, cli)
	want := []string{
		"aide", "--resume", "550e8400-e29b-41d4-a716-446655440000",
		"--profile", "work",
		"--with", "k8s",
		"-N",
		"--with", "docker",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
	}
	joined := strings.Join(got, " ")
	for _, forbidden := range []string{"super-secret-value", "another-secret", "positional-secret"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("kept argv leaked %q: %v", forbidden, got)
		}
	}

	if empty := BuildKeptAideArgv(session.State{}, cli); empty != nil {
		t.Errorf("empty AideSessionID should yield nil argv, got %v", empty)
	}
}

func TestBuildKeptAideArgv_OmitsWithoutCapsFromWithFlags(t *testing.T) {
	t.Parallel()

	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		WithCaps:      []string{"docker"},
		WithoutCaps:   []string{"k8s", "browser"},
	}
	cli := []string{
		"--profile", "work",
		"--with", "k8s",
		"--with=browser",
		"--with", "docker",
	}

	got := BuildKeptAideArgv(st, cli)
	want := []string{
		"aide", "--resume", "550e8400-e29b-41d4-a716-446655440000",
		"--profile", "work",
		"--with", "docker",
		"--without", "k8s",
		"--without", "browser",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
	}
}

func TestBuildKeptAideArgv_OmitsWithCapsFromWithoutFlags(t *testing.T) {
	t.Parallel()

	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		WithCaps:      []string{"k8s", "browser"},
		WithoutCaps:   []string{"docker"},
	}
	cli := []string{
		"--profile", "work",
		"--without", "k8s",
		"--without=browser",
		"--without", "docker",
	}

	got := BuildKeptAideArgv(st, cli)
	want := []string{
		"aide", "--resume", "550e8400-e29b-41d4-a716-446655440000",
		"--profile", "work",
		"--without", "docker",
		"--with", "k8s",
		"--with", "browser",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
	}
}

func TestBuildKeptAideArgv_PreservesGatewayAndDropsNonexistentCredential(t *testing.T) {
	t.Parallel()

	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
	}
	cli := []string{
		"--profile", "work",
		"--gateway", "corp",
		"--gateway=none",
		"--credential", "stale-flag",
		"--credential=stale-eq",
		"--",
		"prompt",
	}
	got := BuildKeptAideArgv(st, cli)
	want := []string{
		"aide", "--resume", "550e8400-e29b-41d4-a716-446655440000",
		"--profile", "work",
		"--gateway", "corp",
		"--gateway=none",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
	}
}

func TestBuildKeptAideArgv_ReconcilesGatewayHarnessProfileAutoApproveAndNetwork(t *testing.T) {
	t.Parallel()

	id := "550e8400-e29b-41d4-a716-446655440000"
	tr := true
	fa := false

	t.Run("gateway corp->other and harness claude->codex", func(t *testing.T) {
		t.Parallel()
		st := session.State{
			AideSessionID: id,
			Profile:       "personal",
			Harness:       "codex",
			Gateway:       "other",
		}
		cli := []string{
			"--profile", "work",
			"--agent", "claude",
			"--gateway", "corp",
		}
		got := BuildKeptAideArgv(st, cli)
		want := []string{
			"aide", "--resume", id,
			"--profile", "personal",
			"--agent", "codex",
			"--gateway", "other",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
		}
	})

	t.Run("gateway corp->none and equals form flags", func(t *testing.T) {
		t.Parallel()
		st := session.State{
			AideSessionID: id,
			Harness:       "pi",
			Gateway:       "none",
		}
		cli := []string{
			"--agent=claude",
			"--gateway=corp",
		}
		got := BuildKeptAideArgv(st, cli)
		want := []string{
			"aide", "--resume", id,
			"--agent", "pi",
			"--gateway", "none",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
		}
	})

	t.Run("auto-approve and network mode overrides", func(t *testing.T) {
		t.Parallel()
		stOff := session.State{
			AideSessionID: id,
			AutoApprove:   &fa,
			NetworkMode:   "outbound",
		}
		cli := []string{"--auto-approve", "-N", "--unrestricted-network", "--clean-env"}
		gotOff := BuildKeptAideArgv(stOff, cli)
		wantOff := []string{"aide", "--resume", id, "--no-auto-approve", "--clean-env"}
		if !slices.Equal(gotOff, wantOff) {
			t.Fatalf("BuildKeptAideArgv off = %v, want %v", gotOff, wantOff)
		}

		stOn := session.State{
			AideSessionID:       id,
			AutoApprove:         &tr,
			NetworkMode:         "unrestricted",
			UnrestrictedNetwork: true,
			WithCaps:            []string{"python"},
			Variants:            map[string][]string{"python": {"uv"}},
		}
		cli2 := []string{"--no-auto-approve", "-N", "--with", "python", "--variant", "python=pip"}
		gotOn := BuildKeptAideArgv(stOn, cli2)
		wantOn := []string{"aide", "--resume", id, "--auto-approve", "-N", "--with", "python", "--variant", "python=uv"}
		if !slices.Equal(gotOn, wantOn) {
			t.Fatalf("BuildKeptAideArgv on = %v, want %v", gotOn, wantOn)
		}
	})
}

func TestBuildKeptAideArgv_VariantReconciliation(t *testing.T) {
	t.Parallel()
	id := "550e8400-e29b-41d4-a716-446655440000"

	t.Run("without_caps drops --variant and --with", func(t *testing.T) {
		t.Parallel()
		st := session.State{
			AideSessionID: id,
			CWD:           "/repo",
			Harness:       "claude",
			WithoutCaps:   []string{"python"},
			Variants:      map[string][]string{"python": {"uv"}}, // even if stale in state
		}
		for _, cli := range [][]string{
			{"--with", "python", "--variant", "python=uv"},
			{"--with=python", "--variant=python=uv"},
		} {
			got := BuildKeptAideArgv(st, cli)
			want := []string{"aide", "--resume", id, "--without", "python"}
			if !slices.Equal(got, want) {
				t.Fatalf("BuildKeptAideArgv(%v) = %v, want %v", cli, got, want)
			}
		}
	})

	t.Run("cleared variants dropped on initialized session", func(t *testing.T) {
		t.Parallel()
		st := session.State{
			AideSessionID: id,
			CWD:           "/repo",
			Harness:       "claude",
			WithCaps:      []string{"python"},
		}
		cli := []string{"--with", "python", "--variant", "python=uv", "--variant=python=pip"}
		got := BuildKeptAideArgv(st, cli)
		want := []string{"aide", "--resume", id, "--with", "python"}
		if !slices.Equal(got, want) {
			t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
		}
	})

	t.Run("zero-value session.State preserves --variant from cli", func(t *testing.T) {
		t.Parallel()
		st := session.State{AideSessionID: id}
		cli := []string{"--with", "python", "--variant", "python=uv", "--variant=python=uv"}
		got := BuildKeptAideArgv(st, cli)
		want := []string{"aide", "--resume", id, "--with", "python", "--variant", "python=uv"}
		if !slices.Equal(got, want) {
			t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
		}
	})

	t.Run("dedups multiple cli variants and appends new mid-session variants", func(t *testing.T) {
		t.Parallel()
		st := session.State{
			AideSessionID: id,
			CWD:           "/repo",
			Harness:       "claude",
			WithCaps:      []string{"python", "node"},
			Variants: map[string][]string{
				"python": {"uv", "uv"},
				"node":   {"pnpm"},
			},
		}
		cli := []string{"--with", "python", "--variant=python=pip", "--variant", "python=conda"}
		got := BuildKeptAideArgv(st, cli)
		want := []string{
			"aide", "--resume", id,
			"--with", "python",
			"--variant", "python=uv",
			"--with", "node",
			"--variant", "node=pnpm",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
		}
	})

	t.Run("omits orphaned variant when capability comes from profile or project config", func(t *testing.T) {
		t.Parallel()
		st := session.State{
			AideSessionID: id,
			CWD:           "/repo",
			Harness:       "claude",
			Variants:      map[string][]string{"python": {"uv"}},
		}
		got := BuildKeptAideArgv(st, nil)
		want := []string{"aide", "--resume", id}
		if !slices.Equal(got, want) {
			t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
		}
	})

	t.Run("emits --with before --variant when added mid-session without cli --with", func(t *testing.T) {
		t.Parallel()
		st := session.State{
			AideSessionID: id,
			CWD:           "/repo",
			Harness:       "claude",
			WithCaps:      []string{"python"},
			Variants:      map[string][]string{"python": {"uv"}},
		}
		got := BuildKeptAideArgv(st, nil)
		want := []string{"aide", "--resume", id, "--with", "python", "--variant", "python=uv"}
		if !slices.Equal(got, want) {
			t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
		}
	})

	t.Run("equals --with form allows mid-session variant and omits orphaned cli variant", func(t *testing.T) {
		t.Parallel()
		stWith := session.State{
			AideSessionID: id,
			CWD:           "/repo",
			Harness:       "claude",
			Variants:      map[string][]string{"python": {"uv"}},
		}
		gotWith := BuildKeptAideArgv(stWith, []string{"--with=python"})
		wantWith := []string{"aide", "--resume", id, "--with=python", "--variant", "python=uv"}
		if !slices.Equal(gotWith, wantWith) {
			t.Fatalf("BuildKeptAideArgv(--with=python) = %v, want %v", gotWith, wantWith)
		}

		stOrphan := session.State{AideSessionID: id}
		gotOrphan := BuildKeptAideArgv(stOrphan, []string{"--variant", "python=uv"})
		wantOrphan := []string{"aide", "--resume", id}
		if !slices.Equal(gotOrphan, wantOrphan) {
			t.Fatalf("BuildKeptAideArgv(orphan --variant) = %v, want %v", gotOrphan, wantOrphan)
		}

		gotReversed := BuildKeptAideArgv(stOrphan, []string{"--variant", "python=uv", "--with", "python"})
		wantReversed := []string{"aide", "--resume", id, "--variant", "python=uv", "--with", "python"}
		if !slices.Equal(gotReversed, wantReversed) {
			t.Fatalf("BuildKeptAideArgv(reversed) = %v, want %v", gotReversed, wantReversed)
		}
	})

	t.Run("omits retired flags from kept argv", func(t *testing.T) {
		t.Parallel()
		st := session.State{AideSessionID: id}
		cli := []string{
			"--context", "work",
			"--auth", "login",
			"--auth=api",
			"--yolo",
			"--no-yolo",
			"--profile", "personal",
			"--auto-approve",
		}
		got := BuildKeptAideArgv(st, cli)
		want := []string{"aide", "--resume", id, "--profile", "personal", "--auto-approve"}
		if !slices.Equal(got, want) {
			t.Fatalf("BuildKeptAideArgv = %v, want %v", got, want)
		}
	})
}
