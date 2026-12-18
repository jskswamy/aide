package session

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// ProposalItemStatus classifies a single proposed sandbox grant after Go-side
// ceiling and scope validation.
type ProposalItemStatus string

const (
	// SelectableChecked items are low-risk grants pre-checked [x] in the TUI.
	SelectableChecked ProposalItemStatus = "selectable_checked"
	// SelectableUnchecked items are high-risk grants unchecked [ ] by default.
	SelectableUnchecked ProposalItemStatus = "selectable_unchecked"
	// Blocked items violate a hard ceiling (DD-30/DD-37/DD-43/aide-control) and
	// cannot be toggled or staged.
	Blocked ProposalItemStatus = "blocked"
)

// ProposalItemKind identifies the target ChangeSet field for a proposal item.
type ProposalItemKind string

// Proposal item kinds mapped to ChangeSet or profile-config fields.
const (
	ProposalKindCapability    ProposalItemKind = "capability"
	ProposalKindNewCapability ProposalItemKind = "new_capability"
	ProposalKindReadable      ProposalItemKind = "readable"
	ProposalKindWritable      ProposalItemKind = "writable"
	ProposalKindDeny          ProposalItemKind = "deny"
	ProposalKindNetworkMode   ProposalItemKind = "network_mode"
	ProposalKindAllowPort     ProposalItemKind = "allow_port"
	ProposalKindEnvAllow      ProposalItemKind = "env_allow"
	ProposalKindUnguard       ProposalItemKind = "unguard"
	ProposalKindMatchRule     ProposalItemKind = "match_rule"
	ProposalKindDefaultAgent  ProposalItemKind = "default_agent"
)

const (
	maxCustomCapNameLen = 64
	maxCustomCapDescLen = 240
)

// NewCapabilitySpec describes an additive-only custom capability proposed by chat.
// Raw macOS Seatbelt `allow` expressions and ssh-only `ports` are intentionally omitted.
type NewCapabilitySpec struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Readable    []string `json:"readable,omitempty"`
	Writable    []string `json:"writable,omitempty"`
	Deny        []string `json:"deny,omitempty"`
	EnvAllow    []string `json:"env_allow,omitempty"`
}

// MatchRuleProposal describes adding or removing one auto-switch rule on the active profile.
type MatchRuleProposal struct {
	Path       string `json:"path,omitempty"`
	Remote     string `json:"remote,omitempty"`
	RemoteName string `json:"remote_name,omitempty"`
	Remove     bool   `json:"remove,omitempty"`
}

// SandboxProposal is the structured payload emitted by Role A (PermissionAdvisor)
// via the propose_sandbox_permissions MCP tool.
type SandboxProposal struct {
	Summary         string              `json:"summary,omitempty"`
	NewCapabilities []NewCapabilitySpec `json:"new_capabilities,omitempty"`
	Capabilities    []string            `json:"capabilities,omitempty"`
	Readable        []string            `json:"readable,omitempty"`
	Writable        []string            `json:"writable,omitempty"`
	Deny            []string            `json:"deny,omitempty"`
	NetworkMode     string              `json:"network_mode,omitempty"`
	AllowPorts      []int               `json:"allow_ports,omitempty"`
	EnvAllow        []string            `json:"env_allow,omitempty"`
	Unguard         []string            `json:"unguard,omitempty"`
	MatchRules      []MatchRuleProposal `json:"match_rules,omitempty"`
	DefaultAgent    string              `json:"default_agent,omitempty"`
}

// ValidateOptions controls scope-dependent proposal validation behavior.
type ValidateOptions struct {
	// AllowPresetFork permits sandbox.* mutations against a profile referencing
	// a custom named sandbox preset by marking RequiresPresetFork instead of blocking.
	AllowPresetFork bool
	// AllowProfileSettings permits active-profile MatchRules and DefaultAgent
	// proposals (enabled in standalone `aide config`; false in `Ctrl+]`).
	AllowProfileSettings bool
	// ActiveGuards lists currently active guard names for CheckGuardPathWarning.
	ActiveGuards []string
}

// ValidatedProposalItem is one validated, display-ready permission proposal row.
type ValidatedProposalItem struct {
	Kind               ProposalItemKind   `json:"kind"`
	Value              string             `json:"value"`
	Status             ProposalItemStatus `json:"status"`
	BlockReason        string             `json:"block_reason,omitempty"`
	Warning            string             `json:"warning,omitempty"`
	HighAccess         bool               `json:"high_access,omitempty"`
	RequiresPresetFork bool               `json:"requires_preset_fork,omitempty"`
	NewCapability      *NewCapabilitySpec `json:"new_capability,omitempty"`
	MatchRule          *MatchRuleProposal `json:"match_rule,omitempty"`
}

// ValidatedProposal is the complete output of ValidateProposal for one target Scope.
type ValidatedProposal struct {
	Summary            string                  `json:"summary,omitempty"`
	Scope              Scope                   `json:"scope"`
	Items              []ValidatedProposalItem `json:"items"`
	RequiresPresetFork bool                    `json:"requires_preset_fork,omitempty"`
	OutOfScopeNotes    []string                `json:"out_of_scope_notes,omitempty"`
}

// ValidateProposal evaluates every item in proposal against hard ceilings
// (DD-30 never_allow / never_allow_env, aide-control, always guards, $HOME
// write, DD-43 env_allow) and target scope rules (ScopeSession, ScopeProject,
// ScopeProfile including custom named sandbox presets).
func ValidateProposal(
	proposal SandboxProposal,
	scope Scope,
	cfg *config.Config,
	profileName string,
	vars PathVars,
	opts ValidateOptions,
) ValidatedProposal {
	if scope == "" {
		scope = ScopeSession
	}
	out := ValidatedProposal{
		Summary: strings.TrimSpace(proposal.Summary),
		Scope:   scope,
	}

	var customCaps map[string]config.CapabilityDef
	var neverAllow, neverAllowEnv []string
	var profileCtx config.Context
	var hasProfile bool
	if cfg != nil {
		customCaps = cfg.Capabilities
		neverAllow = cfg.NeverAllow
		neverAllowEnv = cfg.NeverAllowEnv
		if profileName != "" {
			profileCtx, hasProfile = cfg.Contexts[profileName]
		}
	}
	registry := capability.MergedRegistry(capability.FromConfigDefs(customCaps))
	checker := NewControlPlaneChecker(vars)
	activeGuards := opts.ActiveGuards
	if len(activeGuards) == 0 {
		activeGuards = guards.DefaultGuardNames()
	}

	// Custom named sandbox preset check (only applies to ScopeProfile sandbox.* mutations).
	var hasNamedPreset bool
	var envDeny []string
	var cleanEnv bool
	if hasProfile && profileCtx.Sandbox != nil {
		pname := profileCtx.Sandbox.ProfileName
		if pname != "" && pname != "default" && pname != "none" {
			hasNamedPreset = scope == ScopeProfile
			if cfg != nil {
				if preset, ok := cfg.Sandboxes[pname]; ok {
					envDeny = preset.EnvDeny
					cleanEnv = preset.CleanEnv != nil && *preset.CleanEnv
				}
			}
		} else if profileCtx.Sandbox.Inline != nil {
			envDeny = profileCtx.Sandbox.Inline.EnvDeny
			cleanEnv = profileCtx.Sandbox.Inline.CleanEnv != nil && *profileCtx.Sandbox.Inline.CleanEnv
		}
	}

	applyPresetRule := func(item *ValidatedProposalItem) {
		if !hasNamedPreset || item.Status == Blocked {
			return
		}
		if !opts.AllowPresetFork {
			item.Status = Blocked
			item.BlockReason = "preset_fork_required"
			return
		}
		item.RequiresPresetFork = true
		out.RequiresPresetFork = true
	}

	projectScoped := scope == ScopeProject
	addOutOfScope := func(note string) {
		if note != "" && !slices.Contains(out.OutOfScopeNotes, note) {
			out.OutOfScopeNotes = append(out.OutOfScopeNotes, note)
		}
	}

	// 0. New custom capabilities FIRST (additive-only; register valid pending names
	//    so step 1 can attach them in the same turn without "unknown capability").
	pendingNewCaps := map[string]bool{}
	for _, rawSpec := range proposal.NewCapabilities {
		spec, item, oos := validateNewCapabilitySpec(
			rawSpec,
			registry,
			pendingNewCaps,
			checker,
			neverAllow,
			neverAllowEnv,
			envDeny,
			projectScoped,
			vars,
		)
		if oos != "" {
			addOutOfScope(oos)
		}
		if item.Status != Blocked {
			pendingNewCaps[spec.Name] = true
			registry[spec.Name] = capability.Capability{
				Name:        spec.Name,
				Description: spec.Description,
				Readable:    spec.Readable,
				Writable:    spec.Writable,
				Deny:        spec.Deny,
				EnvAllow:    spec.EnvAllow,
			}
		}
		out.Items = append(out.Items, item)
	}

	// 1. Capabilities (never require sandbox preset fork).
	for _, raw := range proposal.Capabilities {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		item := ValidatedProposalItem{Kind: ProposalKindCapability, Value: name}
		capDef, ok := registry[name]
		if !ok {
			item.Status = Blocked
			item.BlockReason = fmt.Sprintf("unknown capability %q", name)
		} else {
			_, isCustom := customCaps[name]
			if pendingNewCaps[name] || capability.IsHighAccess(capDef, isCustom) {
				item.HighAccess = true
				item.Status = SelectableUnchecked
			} else {
				item.Status = SelectableChecked
			}
		}
		out.Items = append(out.Items, item)
	}

	// 2. Readable paths.
	for _, raw := range proposal.Readable {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		item := ValidatedProposalItem{Kind: ProposalKindReadable, Value: p, Status: SelectableChecked}
		if hasControlOrNUL(p) {
			item.Status = Blocked
			item.BlockReason = "invalid control character in path"
		} else if err := checker.Check(p, false); err != nil {
			item.Status = Blocked
			item.BlockReason = err.Error()
		} else if len(neverAllow) > 0 && MatchesNeverAllowWithVars(p, neverAllow, vars) {
			item.Status = Blocked
			item.BlockReason = "blocked by never_allow"
		} else {
			item.Warning = CheckGuardPathWarning(p, false, activeGuards, vars)
		}
		applyPresetRule(&item)
		out.Items = append(out.Items, item)
	}

	// 3. Writable paths (always HighAccess -> SelectableUnchecked).
	for _, raw := range proposal.Writable {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		item := ValidatedProposalItem{Kind: ProposalKindWritable, Value: p, HighAccess: true, Status: SelectableUnchecked}
		if hasControlOrNUL(p) {
			item.Status = Blocked
			item.BlockReason = "invalid control character in path"
		} else if isHomeRootPath(p, vars.Home) {
			item.Status = Blocked
			item.BlockReason = "writable $HOME root is forbidden"
		} else if err := checker.Check(p, true); err != nil {
			item.Status = Blocked
			item.BlockReason = err.Error()
		} else if len(neverAllow) > 0 && MatchesNeverAllowWithVars(p, neverAllow, vars) {
			item.Status = Blocked
			item.BlockReason = "blocked by never_allow"
		} else {
			item.Warning = CheckGuardPathWarning(p, true, activeGuards, vars)
		}
		applyPresetRule(&item)
		out.Items = append(out.Items, item)
	}

	// 4. Deny paths.
	for _, raw := range proposal.Deny {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		item := ValidatedProposalItem{Kind: ProposalKindDeny, Value: p, Status: SelectableChecked}
		if hasControlOrNUL(p) {
			item.Status = Blocked
			item.BlockReason = "invalid control character in path"
		}
		applyPresetRule(&item)
		out.Items = append(out.Items, item)
	}

	// 5. Network mode.
	if mode := strings.TrimSpace(proposal.NetworkMode); mode != "" {
		item := ValidatedProposalItem{Kind: ProposalKindNetworkMode, Value: mode}
		if err := config.ValidateNetworkMode(mode); err != nil {
			item.Status = Blocked
			item.BlockReason = err.Error()
		} else if mode == "unrestricted" {
			item.HighAccess = true
			item.Status = SelectableUnchecked
		} else {
			item.Status = SelectableChecked
		}
		applyPresetRule(&item)
		out.Items = append(out.Items, item)
	}

	// 6. Allow ports.
	for _, port := range proposal.AllowPorts {
		item := ValidatedProposalItem{Kind: ProposalKindAllowPort, Value: strconv.Itoa(port), Status: SelectableChecked}
		if port < 1 || port > 65535 {
			item.Status = Blocked
			item.BlockReason = fmt.Sprintf("port %d out of range [1, 65535]", port)
		}
		applyPresetRule(&item)
		out.Items = append(out.Items, item)
	}

	// 7. EnvAllow (DD-43 dynamic scope-aware validation).
	for _, raw := range proposal.EnvAllow {
		pat := strings.TrimSpace(raw)
		if pat == "" {
			continue
		}
		item := ValidatedProposalItem{Kind: ProposalKindEnvAllow, Value: pat, Status: SelectableChecked}
		switch {
		case envscrub.MatchesPinnedPattern(pat):
			item.Status = Blocked
			item.BlockReason = "pinned internal or provider-selector env key"
		case envscrub.ValidateEnvAllowPattern(pat, projectScoped) != nil:
			item.Status = Blocked
			item.BlockReason = envscrub.ValidateEnvAllowPattern(pat, projectScoped).Error()
		case matchesAnyEnvPattern(pat, neverAllowEnv):
			item.Status = Blocked
			item.BlockReason = "blocked by never_allow_env"
		case matchesAnyEnvPattern(pat, envDeny):
			item.Status = Blocked
			item.BlockReason = "blocked by sandbox.env_deny"
		default:
			if strings.HasSuffix(pat, "*") || envscrub.MatchesPermittablePattern(pat) {
				item.HighAccess = true
				item.Status = SelectableUnchecked
				if cleanEnv && strings.HasSuffix(pat, "*") {
					item.Warning = "wildcard env_allow under clean_env: true passes all matching ambient variables"
				}
			}
		}
		applyPresetRule(&item)
		out.Items = append(out.Items, item)
	}

	// 8. Unguard (always HighAccess -> SelectableUnchecked; always/retired/unknown -> Blocked).
	for _, raw := range proposal.Unguard {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		item := ValidatedProposalItem{Kind: ProposalKindUnguard, Value: name, HighAccess: true, Status: SelectableUnchecked}
		if name == guards.RetiredGuardGitRemote {
			item.Status = Blocked
			item.BlockReason = "guard git-remote is retired"
		} else {
			expanded := guards.ExpandGuardName(name)
			if len(expanded) == 0 {
				item.Status = Blocked
				item.BlockReason = fmt.Sprintf("unknown guard %q", name)
			} else {
				for _, gname := range expanded {
					g, ok := guards.GuardByName(gname)
					if !ok {
						item.Status = Blocked
						item.BlockReason = fmt.Sprintf("unknown guard %q", gname)
						break
					}
					if g.Type() == "always" {
						item.Status = Blocked
						item.BlockReason = fmt.Sprintf("guard %q is immutable (always)", gname)
						break
					}
				}
			}
		}
		applyPresetRule(&item)
		out.Items = append(out.Items, item)
	}

	// 9. Active-profile MatchRules (aide config only; never require sandbox preset fork).
	for _, rawRule := range proposal.MatchRules {
		item, oos := validateMatchRuleProposal(rawRule, scope, opts.AllowProfileSettings, cfg, profileName, profileCtx)
		if oos != "" {
			addOutOfScope(oos)
		}
		out.Items = append(out.Items, item)
	}

	// 10. Active-profile DefaultAgent (aide config only; never require sandbox preset fork).
	if agent := strings.TrimSpace(proposal.DefaultAgent); agent != "" {
		item, oos := validateDefaultAgentProposal(agent, scope, opts.AllowProfileSettings, cfg, profileName)
		if oos != "" {
			addOutOfScope(oos)
		}
		out.Items = append(out.Items, item)
	}

	return out
}

func validateNewCapabilitySpec(
	raw NewCapabilitySpec,
	registry map[string]capability.Capability,
	pending map[string]bool,
	checker *ControlPlaneChecker,
	neverAllow, neverAllowEnv, envDeny []string,
	projectScoped bool,
	vars PathVars,
) (NewCapabilitySpec, ValidatedProposalItem, string) {
	spec := NewCapabilitySpec{
		Name:        strings.TrimSpace(raw.Name),
		Description: strings.TrimSpace(raw.Description),
		Readable:    trimNonEmptyStrings(raw.Readable),
		Writable:    trimNonEmptyStrings(raw.Writable),
		Deny:        trimNonEmptyStrings(raw.Deny),
		EnvAllow:    trimNonEmptyStrings(raw.EnvAllow),
	}
	item := ValidatedProposalItem{
		Kind:          ProposalKindNewCapability,
		Value:         spec.Name,
		HighAccess:    true,
		Status:        SelectableUnchecked,
		NewCapability: &spec,
	}
	block := func(reason, oos string) (NewCapabilitySpec, ValidatedProposalItem, string) {
		item.Status = Blocked
		item.BlockReason = reason
		return spec, item, oos
	}

	if spec.Name == "" || len(spec.Name) > maxCustomCapNameLen || hasControlOrNUL(spec.Name) || !config.IsGatewayName(spec.Name) {
		return block("invalid capability name (must start with letter/digit and use [a-zA-Z0-9_-])", "")
	}
	if _, exists := registry[spec.Name]; exists || pending[spec.Name] {
		return block("capability_already_exists", fmt.Sprintf("existing capability %q cannot be edited from chat", spec.Name))
	}
	if len(spec.Description) > maxCustomCapDescLen || hasControlOrNUL(spec.Description) {
		return block("invalid capability description", "")
	}
	if len(spec.Readable) == 0 && len(spec.Writable) == 0 && len(spec.Deny) == 0 && len(spec.EnvAllow) == 0 {
		return block("custom capability must specify at least one path or env_allow rule", "")
	}

	for _, p := range spec.Readable {
		if hasControlOrNUL(p) {
			return block("invalid control character in readable path", "")
		}
		if err := checker.Check(p, false); err != nil {
			return block(err.Error(), fmt.Sprintf("capability %q blocked by control-plane ceiling", spec.Name))
		}
		if len(neverAllow) > 0 && MatchesNeverAllowWithVars(p, neverAllow, vars) {
			return block("blocked by never_allow", fmt.Sprintf("capability %q blocked by never_allow (%s)", spec.Name, p))
		}
	}
	for _, p := range spec.Writable {
		if hasControlOrNUL(p) {
			return block("invalid control character in writable path", "")
		}
		if isHomeRootPath(p, vars.Home) {
			return block("writable $HOME root is forbidden", "")
		}
		if err := checker.Check(p, true); err != nil {
			return block(err.Error(), fmt.Sprintf("capability %q blocked by control-plane ceiling", spec.Name))
		}
		if len(neverAllow) > 0 && MatchesNeverAllowWithVars(p, neverAllow, vars) {
			return block("blocked by never_allow", fmt.Sprintf("capability %q blocked by never_allow (%s)", spec.Name, p))
		}
	}
	for _, p := range spec.Deny {
		if hasControlOrNUL(p) {
			return block("invalid control character in deny path", "")
		}
	}
	for _, pat := range spec.EnvAllow {
		switch {
		case envscrub.MatchesPinnedPattern(pat):
			return block("pinned internal or provider-selector env key", "")
		case envscrub.ValidateEnvAllowPattern(pat, projectScoped) != nil:
			return block(envscrub.ValidateEnvAllowPattern(pat, projectScoped).Error(), "")
		case matchesAnyEnvPattern(pat, neverAllowEnv):
			return block("blocked by never_allow_env", fmt.Sprintf("capability %q blocked by never_allow_env (%s)", spec.Name, pat))
		case matchesAnyEnvPattern(pat, envDeny):
			return block("blocked by sandbox.env_deny", "")
		}
	}
	return spec, item, ""
}

func validateMatchRuleProposal(
	raw MatchRuleProposal,
	scope Scope,
	allowProfileSettings bool,
	cfg *config.Config,
	profileName string,
	profileCtx config.Context,
) (ValidatedProposalItem, string) {
	rule := MatchRuleProposal{
		Path:       strings.TrimSpace(raw.Path),
		Remote:     strings.TrimSpace(raw.Remote),
		RemoteName: strings.TrimSpace(raw.RemoteName),
		Remove:     raw.Remove,
	}
	prefix := "+"
	if rule.Remove {
		prefix = "-"
	}
	val := prefix + "path:" + rule.Path
	if rule.Remote != "" {
		val = prefix + "remote:" + rule.Remote
		if rule.RemoteName != "" {
			val += " (" + rule.RemoteName + ")"
		}
	}
	item := ValidatedProposalItem{
		Kind:      ProposalKindMatchRule,
		Value:     val,
		Status:    SelectableUnchecked,
		MatchRule: &rule,
	}
	if !allowProfileSettings || scope != ScopeProfile {
		item.Status = Blocked
		item.BlockReason = "aide_config_only"
		return item, "match rules can only be modified in aide config"
	}
	hasPath := rule.Path != ""
	hasRemote := rule.Remote != ""
	if hasPath == hasRemote {
		item.Status = Blocked
		item.BlockReason = "match rule must specify exactly one of path or remote"
		return item, ""
	}
	if hasControlOrNUL(rule.Path) || hasControlOrNUL(rule.Remote) || hasControlOrNUL(rule.RemoteName) {
		item.Status = Blocked
		item.BlockReason = "invalid control character in match rule"
		return item, ""
	}
	cfgRule := config.MatchRule{Path: rule.Path, Remote: rule.Remote, RemoteName: rule.RemoteName}
	if rule.Remove {
		found := false
		for _, existing := range profileCtx.Match {
			if aidectx.RulesCollide(existing, cfgRule) {
				found = true
				break
			}
		}
		if !found {
			item.Status = Blocked
			item.BlockReason = "matching rule not found on active profile"
			return item, ""
		}
		return item, ""
	}
	if hasPath && isOverlyBroadMatchPath(rule.Path) {
		item.Warning = "broad match path covers many repositories"
	}
	if overlap := aidectx.FindOverlappingProfile(cfg, profileName, cfgRule); overlap != nil {
		warn := fmt.Sprintf("overlaps profile %q", overlap.Profile)
		if item.Warning != "" {
			item.Warning += "; " + warn
		} else {
			item.Warning = warn
		}
	}
	return item, ""
}

func validateDefaultAgentProposal(
	agent string,
	scope Scope,
	allowProfileSettings bool,
	cfg *config.Config,
	profileName string,
) (ValidatedProposalItem, string) {
	item := ValidatedProposalItem{
		Kind:   ProposalKindDefaultAgent,
		Value:  agent,
		Status: SelectableUnchecked,
	}
	if !allowProfileSettings || scope != ScopeProfile {
		item.Status = Blocked
		item.BlockReason = "aide_config_only"
		return item, "default agent can only be modified in aide config"
	}
	if hasControlOrNUL(agent) {
		item.Status = Blocked
		item.BlockReason = "invalid control character in agent name"
		return item, ""
	}
	known := false
	if cfg != nil {
		_, known = cfg.Agents[agent]
	}
	if !known {
		_, known = harness.Lookup(agent)
	}
	if !known {
		item.Status = Blocked
		item.BlockReason = fmt.Sprintf("unknown agent %q", agent)
		return item, ""
	}
	harnessName := agent
	if cfg != nil {
		harnessName = cfg.HarnessOf(agent)
	}
	if d, ok := harness.Lookup(harnessName); ok && !d.EligibleForProfile(profileName) {
		item.Status = Blocked
		item.BlockReason = fmt.Sprintf("agent %q (%s) is not eligible for profile %q", agent, d.Name, profileName)
		return item, ""
	}
	return item, ""
}

func trimNonEmptyStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func isOverlyBroadMatchPath(p string) bool {
	cleaned := strings.TrimRight(strings.TrimSpace(p), "/")
	switch cleaned {
	case "", "/", "~", "~/*", "~/**", "$HOME", "$HOME/*", "$HOME/**", "*", "**", "/*":
		return true
	}
	return false
}

// ToChangeSet converts the user-selected non-blocked items of vp into a ChangeSet
// targeting vp.Scope.
func (vp ValidatedProposal) ToChangeSet(selected map[int]bool) ChangeSet {
	cs := ChangeSet{Scope: vp.Scope}
	for i, item := range vp.Items {
		if item.Status == Blocked || !selected[i] {
			continue
		}
		switch item.Kind {
		case ProposalKindCapability:
			cs.WithCaps = append(cs.WithCaps, item.Value)
		case ProposalKindReadable:
			cs.ExtraReadable = append(cs.ExtraReadable, item.Value)
		case ProposalKindWritable:
			cs.ExtraWritable = append(cs.ExtraWritable, item.Value)
		case ProposalKindDeny:
			cs.ExtraDenied = append(cs.ExtraDenied, item.Value)
		case ProposalKindNetworkMode:
			cs.NetworkMode = item.Value
		case ProposalKindAllowPort:
			if p, err := strconv.Atoi(item.Value); err == nil {
				cs.AllowPorts = append(cs.AllowPorts, p)
			}
		case ProposalKindEnvAllow:
			cs.EnvAllow = append(cs.EnvAllow, item.Value)
		case ProposalKindUnguard:
			cs.Unguard = append(cs.Unguard, item.Value)
		case ProposalKindNewCapability, ProposalKindMatchRule, ProposalKindDefaultAgent:
			// Handled outside ChangeSet (staged in configStage or modal.DraftState).
		}
	}
	return cs
}

func matchesAnyEnvPattern(pat string, rules []string) bool {
	return slices.ContainsFunc(rules, func(r string) bool {
		return envscrub.PatternsOverlap(pat, r)
	})
}

func isHomeRootPath(rawPath, home string) bool {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "~" || trimmed == "$HOME" || trimmed == "${HOME}" || trimmed == "{{ .Home }}" {
		return true
	}
	if home == "" {
		return false
	}
	expanded := fsutil.ExpandHome(trimmed, home)
	return filepath.IsAbs(expanded) && fsutil.SameDir(expanded, home)
}
