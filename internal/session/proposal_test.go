package session

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestValidateProposal_HardCeilingsAndDynamicScopes(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "repo")
	vars := PathVars{Home: home, ProjectRoot: proj}

	cleanEnvTrue := true
	cfg := &config.Config{
		NeverAllow:    []string{filepath.Join(home, "secrets")},
		NeverAllowEnv: []string{"CORP_*"},
		Sandboxes: map[string]config.SandboxPolicy{
			"my-custom-preset": {
				CleanEnv: &cleanEnvTrue,
				EnvDeny:  []string{"FORBIDDEN_VAR"},
			},
		},
		Contexts: map[string]config.Context{
			"work": {
				Name:    "work",
				Profile: "work",
				Sandbox: &config.SandboxRef{
					ProfileName: "my-custom-preset",
				},
			},
		},
	}

	prop := SandboxProposal{
		Summary:      "Allow docker, gh, paths, env, and guards",
		Capabilities: []string{"github", "docker", "unknown-cap"},
		Readable:     []string{filepath.Join(home, "docs"), filepath.Join(home, "secrets"), filepath.Join(home, ".local", "run", "aide")},
		Writable:     []string{filepath.Join(home, "out"), "~", filepath.Join(home, ".config", "aide")},
		Deny:         []string{filepath.Join(proj, ".env.prod")},
		NetworkMode:  "unrestricted",
		AllowPorts:   []int{443, 99999},
		EnvAllow:     []string{"RUST_LOG", "AWS_PROFILE", "MY_APP_*", "OSC7577_TOKEN", "CORP_KEY", "FORBIDDEN_VAR"},
		Unguard:      []string{"ssh", "aide-control", guards.RetiredGuardGitRemote, "no-such-guard"},
	}

	// 1. ScopeProject: AWS_PROFILE is blocked under DD-43; preset fork does not apply to ScopeProject.
	vpProj := ValidateProposal(prop, ScopeProject, cfg, "work", vars, ValidateOptions{})
	statusOf := func(vp ValidatedProposal, kind ProposalItemKind, val string) ValidatedProposalItem {
		t.Helper()
		for _, it := range vp.Items {
			if it.Kind == kind && it.Value == val {
				return it
			}
		}
		t.Fatalf("missing item (%s, %q)", kind, val)
		return ValidatedProposalItem{}
	}

	if got := statusOf(vpProj, ProposalKindCapability, "github"); got.Status != SelectableChecked {
		t.Errorf("github status = %q, want selectable_checked", got.Status)
	}
	if got := statusOf(vpProj, ProposalKindCapability, "docker"); got.Status != SelectableUnchecked || !got.HighAccess {
		t.Errorf("docker should be selectable_unchecked + HighAccess, got %+v", got)
	}
	if got := statusOf(vpProj, ProposalKindCapability, "unknown-cap"); got.Status != Blocked {
		t.Errorf("unknown-cap should be blocked, got %+v", got)
	}
	if got := statusOf(vpProj, ProposalKindReadable, filepath.Join(home, "secrets")); got.Status != Blocked {
		t.Errorf("never_allow readable should be blocked, got %+v", got)
	}
	if got := statusOf(vpProj, ProposalKindReadable, filepath.Join(home, ".local", "run", "aide")); got.Status != Blocked {
		t.Errorf("~/.local/run/aide readable should be blocked, got %+v", got)
	}
	if got := statusOf(vpProj, ProposalKindWritable, "~"); got.Status != Blocked {
		t.Errorf("$HOME writable should be blocked, got %+v", got)
	}
	if got := statusOf(vpProj, ProposalKindWritable, filepath.Join(home, ".config", "aide")); got.Status != Blocked {
		t.Errorf("~/.config/aide writable should be blocked, got %+v", got)
	}
	if got := statusOf(vpProj, ProposalKindWritable, filepath.Join(home, "out")); got.Status != SelectableUnchecked {
		t.Errorf("normal writable should default to selectable_unchecked, got %+v", got)
	}
	if got := statusOf(vpProj, ProposalKindAllowPort, "99999"); got.Status != Blocked {
		t.Errorf("port 99999 should be blocked, got %+v", got)
	}
	if got := statusOf(vpProj, ProposalKindEnvAllow, "AWS_PROFILE"); got.Status != Blocked {
		t.Errorf("AWS_PROFILE must be blocked in ScopeProject (DD-43), got %+v", got)
	}
	if got := statusOf(vpProj, ProposalKindEnvAllow, "MY_APP_*"); got.Status != SelectableUnchecked || got.Warning == "" {
		t.Errorf("MY_APP_* under clean_env should be selectable_unchecked with warning, got %+v", got)
	}
	for _, blockedEnv := range []string{"OSC7577_TOKEN", "CORP_KEY", "FORBIDDEN_VAR"} {
		if got := statusOf(vpProj, ProposalKindEnvAllow, blockedEnv); got.Status != Blocked {
			t.Errorf("%s should be blocked, got %+v", blockedEnv, got)
		}
	}
	if got := statusOf(vpProj, ProposalKindUnguard, "ssh"); got.Status != SelectableUnchecked {
		t.Errorf("ssh unguard should be selectable_unchecked, got %+v", got)
	}
	for _, blockedGuard := range []string{"aide-control", guards.RetiredGuardGitRemote, "no-such-guard"} {
		if got := statusOf(vpProj, ProposalKindUnguard, blockedGuard); got.Status != Blocked {
			t.Errorf("guard %s should be blocked, got %+v", blockedGuard, got)
		}
	}

	// 2. ScopeProfile with AllowPresetFork=false: AWS_PROFILE reclassifies to SelectableUnchecked,
	//    but sandbox.* items are blocked with "preset_fork_required" while capabilities stay selectable.
	vpProfNoFork := ValidateProposal(prop, ScopeProfile, cfg, "work", vars, ValidateOptions{AllowPresetFork: false})
	if got := statusOf(vpProfNoFork, ProposalKindCapability, "github"); got.Status != SelectableChecked {
		t.Errorf("capabilities must remain selectable on named preset without fork, got %+v", got)
	}
	if got := statusOf(vpProfNoFork, ProposalKindEnvAllow, "AWS_PROFILE"); got.Status != Blocked || got.BlockReason != "preset_fork_required" {
		t.Errorf("AWS_PROFILE on named preset without fork = %+v, want blocked preset_fork_required", got)
	}

	// 3. ScopeProfile with AllowPresetFork=true: AWS_PROFILE becomes SelectableUnchecked + RequiresPresetFork.
	vpProfFork := ValidateProposal(prop, ScopeProfile, cfg, "work", vars, ValidateOptions{AllowPresetFork: true})
	if !vpProfFork.RequiresPresetFork {
		t.Error("expected RequiresPresetFork=true when AllowPresetFork=true on custom preset")
	}
	if got := statusOf(vpProfFork, ProposalKindEnvAllow, "AWS_PROFILE"); got.Status != SelectableUnchecked || !got.RequiresPresetFork {
		t.Errorf("AWS_PROFILE with AllowPresetFork=true = %+v, want selectable_unchecked + RequiresPresetFork", got)
	}

	// 4. ToChangeSet skips blocked items even if selected map marks them true.
	sel := map[int]bool{}
	for i := range vpProj.Items {
		sel[i] = true
	}
	cs := vpProj.ToChangeSet(sel)
	if len(cs.WithCaps) != 2 || len(cs.AllowPorts) != 1 || cs.AllowPorts[0] != 443 {
		t.Errorf("ToChangeSet did not filter blocked items cleanly: %+v", cs)
	}
}

func TestValidateProposal_NewCapabilitiesMatchRulesAndDefaultAgent(t *testing.T) {
	cfg := &config.Config{
		NeverAllow:    []string{"~/.ssh"},
		NeverAllowEnv: []string{"SECRET_*"},
		Agents: map[string]config.AgentDef{
			"claude": {Binary: "claude"},
			"codex":  {Binary: "codex"},
			"agy":    {Binary: "agy"},
		},
		Capabilities: map[string]config.CapabilityDef{
			"existing-tool": {Description: "existing", Readable: []string{"~/.existing"}},
		},
		Contexts: map[string]config.Context{
			"work": {
				Agent: "claude",
				Match: []config.MatchRule{{Path: "/work/repo-a"}},
			},
			"personal": {
				Agent: "codex",
				Match: []config.MatchRule{{Remote: "github.com/personal/*"}},
			},
		},
	}
	vars := PathVars{Home: "/home/alice", ProjectRoot: "/work/repo-a", ConfigDir: "/home/alice/.config/aide"}

	prop := SandboxProposal{
		NewCapabilities: []NewCapabilitySpec{
			{Name: "deployctl", Description: "Internal deploy CLI", Writable: []string{"~/.deployctl"}, EnvAllow: []string{"DEPLOY_ENV"}},
			{Name: "existing-tool", Readable: []string{"~/.other"}},
			{Name: "go", Readable: []string{"~/.go"}},
			{Name: "bad-ssh", Readable: []string{"~/.ssh/id_rsa"}},
			{Name: "bad-home", Writable: []string{"~"}},
			{Name: "bad-env", EnvAllow: []string{"SECRET_TOKEN"}},
			{Name: "empty-cap"},
			{Name: "bad name!"},
		},
		Capabilities: []string{"deployctl", "bad-ssh"},
		MatchRules: []MatchRuleProposal{
			{Path: "/work/repo-b"},
			{Path: "~"},
			{Remote: "github.com/personal/app"},
			{Path: "/work/repo-a", Remove: true},
			{Path: "/work/nonexistent", Remove: true},
			{Path: "/both", Remote: "github.com/a/b"},
		},
		DefaultAgent: "codex",
	}

	// 1. Ctrl+] (AllowProfileSettings: false): create+attach deployctl works; MatchRules/DefaultAgent blocked aide_config_only.
	vpCtrl := ValidateProposal(prop, ScopeSession, cfg, "work", vars, ValidateOptions{AllowProfileSettings: false})
	statusOf := func(vp ValidatedProposal, kind ProposalItemKind, val string) ValidatedProposalItem {
		for _, it := range vp.Items {
			if it.Kind == kind && it.Value == val {
				return it
			}
		}
		t.Fatalf("item (%s, %q) not found in %+v", kind, val, vp.Items)
		return ValidatedProposalItem{}
	}

	if got := statusOf(vpCtrl, ProposalKindNewCapability, "deployctl"); got.Status != SelectableUnchecked || !got.HighAccess || got.NewCapability == nil {
		t.Errorf("deployctl new cap = %+v, want SelectableUnchecked + HighAccess + NewCapability", got)
	}
	// Create-before-attach: attaching deployctl in the same proposal succeeds!
	if got := statusOf(vpCtrl, ProposalKindCapability, "deployctl"); got.Status != SelectableUnchecked || !got.HighAccess {
		t.Errorf("deployctl attach = %+v, want SelectableUnchecked + HighAccess", got)
	}
	// Failed new cap must NOT be registered for attach.
	if got := statusOf(vpCtrl, ProposalKindCapability, "bad-ssh"); got.Status != Blocked {
		t.Errorf("bad-ssh attach should be blocked, got %+v", got)
	}
	for _, blocked := range []string{"existing-tool", "go", "bad-ssh", "bad-home", "bad-env", "empty-cap", "bad name!"} {
		if got := statusOf(vpCtrl, ProposalKindNewCapability, blocked); got.Status != Blocked {
			t.Errorf("new cap %q should be blocked, got %+v", blocked, got)
		}
	}
	if got := statusOf(vpCtrl, ProposalKindMatchRule, "+path:/work/repo-b"); got.Status != Blocked || got.BlockReason != "aide_config_only" {
		t.Errorf("MatchRule in Ctrl+] = %+v, want blocked aide_config_only", got)
	}
	if got := statusOf(vpCtrl, ProposalKindDefaultAgent, "codex"); got.Status != Blocked || got.BlockReason != "aide_config_only" {
		t.Errorf("DefaultAgent in Ctrl+] = %+v, want blocked aide_config_only", got)
	}
	if len(vpCtrl.OutOfScopeNotes) == 0 {
		t.Error("expected Go-owned OutOfScopeNotes for blocked ceilings / aide_config_only")
	}

	// 2. aide config (AllowProfileSettings: true, ScopeProfile): MatchRules and DefaultAgent validated.
	vpCfg := ValidateProposal(prop, ScopeProfile, cfg, "work", vars, ValidateOptions{AllowProfileSettings: true})
	if got := statusOf(vpCfg, ProposalKindMatchRule, "+path:/work/repo-b"); got.Status != SelectableUnchecked || got.MatchRule == nil || got.Warning != "" {
		t.Errorf("+path:/work/repo-b = %+v, want SelectableUnchecked with no warning", got)
	}
	if got := statusOf(vpCfg, ProposalKindMatchRule, "+path:~"); got.Status != SelectableUnchecked || got.Warning == "" {
		t.Errorf("+path:~ = %+v, want SelectableUnchecked with broad-path warning", got)
	}
	if got := statusOf(vpCfg, ProposalKindMatchRule, "+remote:github.com/personal/app"); got.Status != SelectableUnchecked || !strings.Contains(got.Warning, "personal") {
		t.Errorf("overlapping remote = %+v, want warning mentioning personal", got)
	}
	if got := statusOf(vpCfg, ProposalKindMatchRule, "-path:/work/repo-a"); got.Status != SelectableUnchecked {
		t.Errorf("removing existing rule = %+v, want SelectableUnchecked", got)
	}
	if got := statusOf(vpCfg, ProposalKindMatchRule, "-path:/work/nonexistent"); got.Status != Blocked {
		t.Errorf("removing nonexistent rule should be blocked, got %+v", got)
	}
	if got := statusOf(vpCfg, ProposalKindDefaultAgent, "codex"); got.Status != SelectableUnchecked {
		t.Errorf("DefaultAgent codex = %+v, want SelectableUnchecked", got)
	}

	// 3. DefaultAgent eligibility check: agy is ineligible for non-default profile "work".
	vpInelig := ValidateProposal(SandboxProposal{DefaultAgent: "agy"}, ScopeProfile, cfg, "work", vars, ValidateOptions{AllowProfileSettings: true})
	if got := statusOf(vpInelig, ProposalKindDefaultAgent, "agy"); got.Status != Blocked {
		t.Errorf("DefaultAgent agy on profile work should be blocked, got %+v", got)
	}
	vpUnknown := ValidateProposal(SandboxProposal{DefaultAgent: "no-such-agent"}, ScopeProfile, cfg, "work", vars, ValidateOptions{AllowProfileSettings: true})
	if got := statusOf(vpUnknown, ProposalKindDefaultAgent, "no-such-agent"); got.Status != Blocked {
		t.Errorf("unknown DefaultAgent should be blocked, got %+v", got)
	}
}
