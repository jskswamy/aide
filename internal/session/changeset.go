package session

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// Scope identifies where a staged ChangeSet should take effect.
type Scope string

const (
	// ScopeSession applies changes only to the active session state.
	ScopeSession Scope = "session"
	// ScopeProject persists changes to the project's .aide.yaml.
	ScopeProject Scope = "project"
	// ScopeProfile persists changes to the active profile YAML.
	ScopeProfile Scope = "profile"
)

// ResumeTarget modes (reusing ResumeMode declared in resume.go; scoped to
// ResumeTarget.Mode and distinct from ResumeResolution.Mode values).
const (
	// ResumeModeNative resumes the target harness's native session ID directly.
	ResumeModeNative ResumeMode = 0
	// ResumeModeFresh starts a fresh conversation without continuing or handing off.
	ResumeModeFresh ResumeMode = 1
	// ResumeModeCrossHarnessHandoff builds a handoff from SourceHarness/HarnessSessionID
	// and starts the target harness with a fresh native session ID.
	ResumeModeCrossHarnessHandoff ResumeMode = 2
)

// ResumeTarget identifies a same-directory conversation transition (native
// resume, fresh conversation, or cross-harness handoff).
type ResumeTarget struct {
	Mode             ResumeMode `json:"mode,omitempty"`
	Harness          string     `json:"harness"`
	HarnessSessionID string     `json:"harness_session_id,omitempty"`
	SourceHarness    string     `json:"source_harness,omitempty"`
}

// ChangeSet describes staged permission or runtime changes for a session.
type ChangeSet struct {
	WithCaps            []string             `json:"with_caps,omitempty"`
	WithoutCaps         []string             `json:"without_caps,omitempty"`
	Variants            map[string][]string  `json:"variants,omitempty"`
	ExtraReadable       []string             `json:"extra_readable,omitempty"`
	ExtraWritable       []string             `json:"extra_writable,omitempty"`
	ExtraDenied         []string             `json:"extra_denied,omitempty"`
	EnvAllow            []string             `json:"env_allow,omitempty"`
	UnsetEnvAllow       []string             `json:"unset_env_allow,omitempty"`
	NetworkMode         string               `json:"network_mode,omitempty"`
	UnrestrictedNetwork *bool                `json:"unrestricted_network,omitempty"`
	AllowPorts          []int                `json:"allow_ports,omitempty"`
	Unguard             []string             `json:"unguard,omitempty"`
	Reguard             []string             `json:"reguard,omitempty"`
	AutoApprove         *bool                `json:"auto_approve,omitempty"`
	Gateway             string               `json:"gateway,omitempty"`
	Harness             string               `json:"harness,omitempty"`
	TransferMode        string               `json:"transfer_mode,omitempty"` // "" (inherit config), "transfer", or "fresh"
	ResumeTarget        *ResumeTarget        `json:"resume_target,omitempty"`
	Scope               Scope                `json:"scope,omitempty"`
	SessionEnv          map[string]string    `json:"session_env,omitempty"`
	UnsetSessionEnv     []string             `json:"unset_session_env,omitempty"`
	SessionSecretRefs   map[string]SecretRef `json:"session_secret_refs,omitempty"` // #nosec G117 -- stores SOPS store/key names only, never secret values
	UnsetSecretRefs     []string             `json:"unset_secret_refs,omitempty"`
	Quiet               bool                 `json:"quiet,omitempty"` // Suppress in-pane restart banner; excluded from IsEmpty/Hash.
}

// IsEmpty reports whether cs carries no changes.
func (cs ChangeSet) IsEmpty() bool {
	return len(cs.WithCaps) == 0 &&
		len(cs.WithoutCaps) == 0 &&
		len(cs.Variants) == 0 &&
		len(cs.ExtraReadable) == 0 &&
		len(cs.ExtraWritable) == 0 &&
		len(cs.ExtraDenied) == 0 &&
		len(cs.EnvAllow) == 0 &&
		len(cs.UnsetEnvAllow) == 0 &&
		cs.NetworkMode == "" &&
		cs.UnrestrictedNetwork == nil &&
		len(cs.AllowPorts) == 0 &&
		len(cs.Unguard) == 0 &&
		len(cs.Reguard) == 0 &&
		cs.AutoApprove == nil &&
		cs.Gateway == "" &&
		cs.Harness == "" &&
		cs.TransferMode == "" &&
		cs.ResumeTarget == nil &&
		len(cs.SessionEnv) == 0 &&
		len(cs.UnsetSessionEnv) == 0 &&
		len(cs.SessionSecretRefs) == 0 &&
		len(cs.UnsetSecretRefs) == 0
}

// Validate verifies structural invariants, guard constraints, and
// zero-plaintext-secret rules on cs.
func (cs ChangeSet) Validate() error {
	switch cs.Scope {
	case "", ScopeSession, ScopeProject, ScopeProfile:
	default:
		return fmt.Errorf("session: invalid scope %q", cs.Scope)
	}
	if cs.NetworkMode != "" {
		if err := config.ValidateNetworkMode(cs.NetworkMode); err != nil {
			return err
		}
	}
	if cs.UnrestrictedNetwork != nil && *cs.UnrestrictedNetwork && cs.NetworkMode != "" && cs.NetworkMode != "unrestricted" {
		return fmt.Errorf("session: unrestricted_network=true conflicts with network_mode=%q", cs.NetworkMode)
	}
	for _, p := range cs.AllowPorts {
		if p < 1 || p > 65535 {
			return fmt.Errorf("session: port %d out of range [1, 65535]", p)
		}
	}

	withSet := make(map[string]bool, len(cs.WithCaps))
	for _, c := range cs.WithCaps {
		if c == "" || hasControlOrNUL(c) {
			return fmt.Errorf("session: invalid capability name %q", c)
		}
		withSet[c] = true
	}
	for _, c := range cs.WithoutCaps {
		if c == "" || hasControlOrNUL(c) {
			return fmt.Errorf("session: invalid capability name %q", c)
		}
		if withSet[c] {
			return fmt.Errorf("session: capability %q cannot appear in both with_caps and without_caps", c)
		}
	}
	for capName, vars := range cs.Variants {
		if capName == "" || hasControlOrNUL(capName) {
			return fmt.Errorf("session: invalid variant capability name %q", capName)
		}
		for _, v := range vars {
			if v == "" || hasControlOrNUL(v) {
				return fmt.Errorf("session: invalid variant %q for capability %q", v, capName)
			}
		}
	}
	for _, p := range cs.ExtraReadable {
		if p == "" || hasControlOrNUL(p) {
			return fmt.Errorf("session: invalid extra_readable path %q", p)
		}
	}
	for _, p := range cs.ExtraWritable {
		if p == "" || hasControlOrNUL(p) {
			return fmt.Errorf("session: invalid extra_writable path %q", p)
		}
	}
	for _, p := range cs.ExtraDenied {
		if p == "" || hasControlOrNUL(p) {
			return fmt.Errorf("session: invalid extra_denied path %q", p)
		}
	}
	projectScoped := cs.Scope == ScopeProject
	envAllowSet := make(map[string]bool, len(cs.EnvAllow))
	for _, pat := range cs.EnvAllow {
		if err := envscrub.ValidateEnvAllowPattern(pat, projectScoped); err != nil {
			return fmt.Errorf("session: invalid env_allow pattern %q: %w", pat, err)
		}
		envAllowSet[pat] = true
	}
	for _, pat := range cs.UnsetEnvAllow {
		if !envscrub.IsValidEnvPattern(pat) {
			return fmt.Errorf("session: invalid unset_env_allow pattern %q", pat)
		}
		if envAllowSet[pat] {
			return fmt.Errorf("session: env_allow pattern %q cannot appear in both env_allow and unset_env_allow", pat)
		}
	}

	if cs.ResumeTarget != nil {
		if cs.Scope != "" && cs.Scope != ScopeSession {
			return fmt.Errorf("session: resume_target requires session scope, got %q", cs.Scope)
		}
		if cs.ResumeTarget.Harness == "" || hasControlOrNUL(cs.ResumeTarget.Harness) {
			return errors.New("session: resume_target requires a valid harness")
		}
		if hasControlOrNUL(cs.ResumeTarget.SourceHarness) {
			return errors.New("session: resume_target contains invalid source_harness")
		}
		switch cs.ResumeTarget.Mode {
		case ResumeModeNative:
			if !harness.IsValidSessionToken(cs.ResumeTarget.HarnessSessionID) {
				return fmt.Errorf("session: invalid resume_target session ID %q", cs.ResumeTarget.HarnessSessionID)
			}
		case ResumeModeFresh:
			if cs.ResumeTarget.HarnessSessionID != "" && !harness.IsValidSessionToken(cs.ResumeTarget.HarnessSessionID) {
				return fmt.Errorf("session: invalid resume_target session ID %q", cs.ResumeTarget.HarnessSessionID)
			}
		case ResumeModeCrossHarnessHandoff:
			if cs.ResumeTarget.SourceHarness == "" {
				return errors.New("session: resume_target handoff requires a valid source_harness")
			}
			if !harness.IsValidSessionToken(cs.ResumeTarget.HarnessSessionID) {
				return fmt.Errorf("session: invalid resume_target session ID %q", cs.ResumeTarget.HarnessSessionID)
			}
		default:
			return fmt.Errorf("session: invalid resume_target mode %d", cs.ResumeTarget.Mode)
		}
		withoutRT := cs
		withoutRT.ResumeTarget = nil
		if !withoutRT.IsEmpty() {
			return errors.New("session: resume_target is mutually exclusive with other changeset fields")
		}
	}

	if err := validateUnguardNames(cs.Unguard); err != nil {
		return err
	}
	unguardSet := expandGuardSet(cs.Unguard)
	for _, raw := range cs.Reguard {
		if raw == "" {
			return errors.New("session: empty guard name in reguard")
		}
		expanded := guards.ExpandGuardName(raw)
		if len(expanded) == 0 && raw != guards.RetiredGuardGitRemote {
			return fmt.Errorf("session: unknown guard %q", raw)
		}
		for _, name := range expanded {
			if _, ok := guards.GuardByName(name); !ok {
				return fmt.Errorf("session: unknown guard %q", name)
			}
			if unguardSet[name] {
				return fmt.Errorf("session: guard %q cannot appear in both unguard and reguard", name)
			}
		}
	}

	if hasControlOrNUL(cs.Gateway) || hasControlOrNUL(cs.Harness) {
		return errors.New("session: invalid control character in gateway or harness")
	}
	switch cs.TransferMode {
	case "", config.HarnessSwitchTransfer, config.HarnessSwitchFresh:
	default:
		return fmt.Errorf("session: invalid transfer_mode %q (expected %q or %q)", cs.TransferMode, config.HarnessSwitchTransfer, config.HarnessSwitchFresh)
	}
	if cs.TransferMode != "" && cs.Harness == "" {
		return errors.New("session: transfer_mode requires harness switch")
	}
	if err := validateSessionEnv(cs.SessionEnv); err != nil {
		return err
	}
	for _, k := range cs.UnsetSessionEnv {
		if !envNameRE.MatchString(k) {
			return fmt.Errorf("session: invalid unset_session_env name %q", k)
		}
	}
	if err := validateSessionSecretRefs(cs.SessionSecretRefs); err != nil {
		return err
	}
	for _, k := range cs.UnsetSecretRefs {
		if !envNameRE.MatchString(k) {
			return fmt.Errorf("session: invalid unset_secret_refs name %q", k)
		}
	}
	return nil
}

// ValidateWithConfig checks cs against loaded configuration (capability registry,
// variants, never_allow paths, and profile gateways).
func (cs ChangeSet) ValidateWithConfig(cfg *config.Config, profileName string) error {
	return cs.ValidateWithConfigVars(cfg, profileName, PathVars{})
}

// ValidateWithConfigVars checks cs against loaded configuration while expanding
// template variables (home, config_dir, project_root, runtime_dir) in never_allow.
func (cs ChangeSet) ValidateWithConfigVars(cfg *config.Config, profileName string, vars PathVars) error {
	if err := cs.Validate(); err != nil {
		return err
	}
	if len(cs.ExtraReadable) > 0 || len(cs.ExtraWritable) > 0 {
		checker := NewControlPlaneChecker(vars)
		for _, p := range cs.ExtraReadable {
			if err := checker.Check(p, false); err != nil {
				return fmt.Errorf("session: %w", err)
			}
		}
		for _, p := range cs.ExtraWritable {
			if err := checker.Check(p, true); err != nil {
				return fmt.Errorf("session: %w", err)
			}
		}
	}
	if cfg == nil {
		return nil
	}

	registry := capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
	for _, c := range cs.WithCaps {
		if _, ok := registry[c]; !ok {
			return fmt.Errorf("session: unknown capability %q", c)
		}
	}
	for _, c := range cs.WithoutCaps {
		if _, ok := registry[c]; !ok {
			return fmt.Errorf("session: unknown capability %q", c)
		}
	}
	for capName, vars := range cs.Variants {
		capDef, ok := registry[capName]
		if !ok {
			return fmt.Errorf("session: unknown capability %q in variants", capName)
		}
		for _, v := range vars {
			found := false
			for _, defined := range capDef.Variants {
				if defined.Name == v {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("session: capability %q has no variant %q", capName, v)
			}
		}
	}

	if len(cfg.NeverAllow) > 0 {
		for _, p := range cs.ExtraReadable {
			if MatchesNeverAllowWithVars(p, cfg.NeverAllow, vars) {
				return fmt.Errorf("session: extra_readable path %q is blocked by never_allow", p)
			}
		}
		for _, p := range cs.ExtraWritable {
			if MatchesNeverAllowWithVars(p, cfg.NeverAllow, vars) {
				return fmt.Errorf("session: extra_writable path %q is blocked by never_allow", p)
			}
		}
	}

	if len(cfg.NeverAllowEnv) > 0 {
		for _, pat := range cs.EnvAllow {
			for _, blocked := range cfg.NeverAllowEnv {
				if envscrub.PatternsOverlap(pat, blocked) {
					return fmt.Errorf("session: env_allow pattern %q is blocked by never_allow_env %q", pat, blocked)
				}
			}
		}
	}

	if cs.ResumeTarget != nil {
		d, ok := harness.Lookup(cfg.HarnessOf(cs.ResumeTarget.Harness))
		if !ok || !d.Launchable() || !d.EligibleForProfile(profileName) {
			return fmt.Errorf("session: resume_target harness %q is not eligible for profile %q", cs.ResumeTarget.Harness, profileName)
		}
		if cs.ResumeTarget.Mode == ResumeModeCrossHarnessHandoff {
			sd, sok := harness.Lookup(cfg.HarnessOf(cs.ResumeTarget.SourceHarness))
			if !sok || !sd.EligibleForProfile(profileName) {
				return fmt.Errorf("session: resume_target source_harness %q is not eligible for profile %q", cs.ResumeTarget.SourceHarness, profileName)
			}
		}
	}

	if cs.Harness != "" {
		if _, configured := cfg.Agents[cs.Harness]; !configured {
			hName := cfg.HarnessOf(cs.Harness)
			if d, ok := harness.Lookup(hName); !ok || !d.Launchable() {
				return fmt.Errorf("session: unknown harness %q", cs.Harness)
			}
		}
	}

	if cs.Gateway != "" && cs.Gateway != "none" && profileName != "" {
		if ctx, ok := cfg.Contexts[profileName]; ok {
			if _, inRaw := ctx.Gateways[cs.Gateway]; !inRaw {
				return fmt.Errorf("session: profile %q has no gateway %q", profileName, cs.Gateway)
			}
		}
	}
	return nil
}

// Apply merges cs onto a clone of st and validates the resulting State.
// On error, st is untouched.
func (cs ChangeSet) Apply(st State) (State, error) {
	if err := cs.Validate(); err != nil {
		return State{}, err
	}
	next := st.Clone()

	// Capabilities: WithCaps adds and removes from WithoutCaps; WithoutCaps adds and removes from WithCaps.
	if len(cs.WithCaps) > 0 {
		next.WithCaps = fsutil.Dedup(append(next.WithCaps, cs.WithCaps...))
		next.WithoutCaps = removeFromSlice(next.WithoutCaps, cs.WithCaps)
	}
	if len(cs.WithoutCaps) > 0 {
		next.WithoutCaps = fsutil.Dedup(append(next.WithoutCaps, cs.WithoutCaps...))
		next.WithCaps = removeFromSlice(next.WithCaps, cs.WithoutCaps)
		for _, c := range cs.WithoutCaps {
			delete(next.Variants, c)
		}
	}

	// Variants: replace per-capability slice, delete if empty.
	if len(cs.Variants) > 0 {
		if next.Variants == nil {
			next.Variants = make(map[string][]string, len(cs.Variants))
		}
		for k, v := range cs.Variants {
			if len(v) == 0 {
				delete(next.Variants, k)
			} else {
				next.Variants[k] = fsutil.Dedup(v)
			}
		}
	}
	for _, c := range cs.WithoutCaps {
		delete(next.Variants, c)
	}
	if len(next.Variants) == 0 {
		next.Variants = nil
	}

	// Paths.
	if len(cs.ExtraReadable) > 0 {
		next.ExtraReadable = fsutil.Dedup(append(next.ExtraReadable, cs.ExtraReadable...))
	}
	if len(cs.ExtraWritable) > 0 {
		next.ExtraWritable = fsutil.Dedup(append(next.ExtraWritable, cs.ExtraWritable...))
	}
	if len(cs.ExtraDenied) > 0 {
		next.ExtraDenied = fsutil.Dedup(append(next.ExtraDenied, cs.ExtraDenied...))
	}
	if len(cs.UnsetEnvAllow) > 0 {
		next.ExtraEnvAllow = removeFromSlice(next.ExtraEnvAllow, cs.UnsetEnvAllow)
	}
	if len(cs.EnvAllow) > 0 {
		next.ExtraEnvAllow = fsutil.Dedup(append(next.ExtraEnvAllow, cs.EnvAllow...))
	}

	// Guards.
	if len(cs.Unguard) > 0 {
		next.Unguard = fsutil.Dedup(append(next.Unguard, cs.Unguard...))
	}
	if len(cs.Reguard) > 0 {
		reguardSet := expandGuardSet(cs.Reguard)
		var kept []string
		for _, g := range next.Unguard {
			if !reguardSet[g] {
				kept = append(kept, g)
			}
		}
		next.Unguard = kept
	}

	// Network & ports.
	if cs.NetworkMode != "" {
		next.NetworkMode = cs.NetworkMode
		next.UnrestrictedNetwork = cs.NetworkMode == "unrestricted"
	}
	if cs.UnrestrictedNetwork != nil {
		next.UnrestrictedNetwork = *cs.UnrestrictedNetwork
		if *cs.UnrestrictedNetwork {
			next.NetworkMode = "unrestricted"
		} else if cs.NetworkMode == "" && next.NetworkMode == "unrestricted" {
			next.NetworkMode = "outbound"
		}
	}
	if len(cs.AllowPorts) > 0 {
		next.AllowPorts = dedupSortedInts(append(next.AllowPorts, cs.AllowPorts...))
	}

	if cs.AutoApprove != nil {
		v := *cs.AutoApprove
		next.AutoApprove = &v
	}
	if cs.Gateway != "" {
		next.Gateway = cs.Gateway
	}
	if cs.Harness != "" && cs.Harness != next.Harness && cs.Harness != next.Agent {
		next.Agent = cs.Harness
		next.Harness = cs.Harness
		next.HarnessSessionID = ""
		if cs.Gateway == "" {
			next.Gateway = ""
		}
		next.UserArgs = nil
	}
	if cs.ResumeTarget != nil {
		sameHarness := next.Harness == cs.ResumeTarget.Harness || next.Agent == cs.ResumeTarget.Harness
		next.Agent = cs.ResumeTarget.Harness
		next.Harness = cs.ResumeTarget.Harness
		if cs.ResumeTarget.Mode == ResumeModeFresh || cs.ResumeTarget.Mode == ResumeModeCrossHarnessHandoff {
			next.HarnessSessionID = ""
		} else {
			next.HarnessSessionID = cs.ResumeTarget.HarnessSessionID
		}
		next.UserArgs = nil
		if !sameHarness {
			next.Gateway = ""
		}
	}

	// Session env: unset first, then merge.
	for _, k := range cs.UnsetSessionEnv {
		delete(next.SessionEnv, k)
	}
	if len(cs.SessionEnv) > 0 {
		if next.SessionEnv == nil {
			next.SessionEnv = make(map[string]string, len(cs.SessionEnv))
		}
		maps.Copy(next.SessionEnv, cs.SessionEnv)
	}

	// Secret refs: unset first, then merge.
	for _, k := range cs.UnsetSecretRefs {
		delete(next.SessionSecretRefs, k)
	}
	if len(cs.SessionSecretRefs) > 0 {
		if next.SessionSecretRefs == nil {
			next.SessionSecretRefs = make(map[string]SecretRef, len(cs.SessionSecretRefs))
		}
		maps.Copy(next.SessionSecretRefs, cs.SessionSecretRefs)
	}

	if err := next.Validate(); err != nil {
		return State{}, err
	}
	return next, nil
}

// Hash computes a deterministic, canonical 64-char hex SHA-256 digest of cs
// suitable for HMAC confirmation proofs across JSON round-trips.
func (cs ChangeSet) Hash() string {
	b := trust.NewHashBuilder("changeset-v1")
	writeSortedStrings(b, cs.WithCaps)
	writeSortedStrings(b, cs.WithoutCaps)

	// Canonicalize Variants map (ignore keys whose deduped value list is empty).
	var varKeys []string
	for k, vals := range cs.Variants {
		if len(vals) > 0 {
			varKeys = append(varKeys, k)
		}
	}
	slices.Sort(varKeys)
	b.Field(strconv.Itoa(len(varKeys)))
	for _, k := range varKeys {
		b.Field(k)
		writeSortedStrings(b, cs.Variants[k])
	}

	writeSortedStrings(b, cs.ExtraReadable)
	writeSortedStrings(b, cs.ExtraWritable)
	writeSortedStrings(b, cs.ExtraDenied)
	writeSortedStrings(b, cs.EnvAllow)
	writeSortedStrings(b, cs.UnsetEnvAllow)
	b.Field(cs.NetworkMode)
	b.Field(optBoolStr(cs.UnrestrictedNetwork))
	writeSortedInts(b, cs.AllowPorts)
	writeSortedStrings(b, cs.Unguard)
	writeSortedStrings(b, cs.Reguard)
	b.Field(optBoolStr(cs.AutoApprove))
	b.Field(cs.Gateway)
	b.Field(cs.Harness)
	b.Field(cs.TransferMode)
	if cs.ResumeTarget != nil {
		b.Field(strconv.Itoa(int(cs.ResumeTarget.Mode)))
		b.Field(cs.ResumeTarget.Harness)
		b.Field(cs.ResumeTarget.HarnessSessionID)
		b.Field(cs.ResumeTarget.SourceHarness)
	} else {
		b.Field("")
		b.Field("")
		b.Field("")
		b.Field("")
	}
	b.Field(string(cs.Scope))

	envKeys := slices.Sorted(maps.Keys(cs.SessionEnv))
	b.Field(strconv.Itoa(len(envKeys)))
	for _, k := range envKeys {
		b.Field(k)
		b.Field(cs.SessionEnv[k])
	}
	writeSortedStrings(b, cs.UnsetSessionEnv)

	refKeys := slices.Sorted(maps.Keys(cs.SessionSecretRefs))
	b.Field(strconv.Itoa(len(refKeys)))
	for _, k := range refKeys {
		ref := cs.SessionSecretRefs[k]
		b.Field(k)
		b.Field(ref.Store)
		b.Field(ref.Key)
	}
	writeSortedStrings(b, cs.UnsetSecretRefs)

	return b.HexSum()
}

func optBoolStr(v *bool) string {
	if v == nil {
		return "unset"
	}
	if *v {
		return "true"
	}
	return "false"
}

func writeSortedStrings(b *trust.HashBuilder, items []string) {
	norm := dedupSortedStrings(items)
	b.Field(strconv.Itoa(len(norm)))
	for _, s := range norm {
		b.Field(s)
	}
}

func writeSortedInts(b *trust.HashBuilder, nums []int) {
	norm := dedupSortedInts(nums)
	b.Field(strconv.Itoa(len(norm)))
	for _, n := range norm {
		b.Field(strconv.Itoa(n))
	}
}

func dedupSortedStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	cp := slices.Clone(items)
	slices.Sort(cp)
	return slices.Compact(cp)
}

func dedupSortedInts(nums []int) []int {
	if len(nums) == 0 {
		return nil
	}
	cp := slices.Clone(nums)
	slices.Sort(cp)
	return slices.Compact(cp)
}

func removeFromSlice(base []string, drop []string) []string {
	if len(base) == 0 || len(drop) == 0 {
		return base
	}
	dropSet := make(map[string]bool, len(drop))
	for _, d := range drop {
		dropSet[d] = true
	}
	var out []string
	for _, s := range base {
		if !dropSet[s] {
			out = append(out, s)
		}
	}
	return out
}

func expandGuardSet(names []string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, raw := range names {
		for _, exp := range guards.ExpandGuardName(raw) {
			out[exp] = true
		}
	}
	return out
}

// PathVars holds template variables expanded when matching never_allow paths.
type PathVars struct {
	Home        string
	ConfigDir   string
	ProjectRoot string
	RuntimeDir  string
}

// MatchesNeverAllowWithVars reports whether target matches, is contained within,
// or encloses any entry of neverAllow while expanding template variables in vars
// and resolving ProjectRoot-relative paths.
func MatchesNeverAllowWithVars(target string, neverAllow []string, vars PathVars) bool {
	if strings.TrimSpace(target) == "" || len(neverAllow) == 0 {
		return false
	}
	if vars.Home == "" {
		vars.Home, _ = os.UserHomeDir()
	}
	targetVariants := targetPathVariantsWithVars(target, vars)
	for _, na := range neverAllow {
		if strings.TrimSpace(na) == "" {
			continue
		}
		neverVariants := pathContainmentVariantsWithVars(na, vars)
		for _, tv := range targetVariants {
			for _, nv := range neverVariants {
				if isPathContained(tv, nv) || isPathContained(nv, tv) {
					return true
				}
			}
		}
	}
	return false
}

// FilterNeverAllowPaths returns a copy of paths with any entry matching
// neverAllow removed.
func FilterNeverAllowPaths(paths, neverAllow []string, home string) []string {
	return FilterNeverAllowPathsWithVars(paths, neverAllow, PathVars{Home: home})
}

// FilterNeverAllowPathsWithVars returns a copy of paths with any entry matching
// neverAllow (expanded with vars) removed.
func FilterNeverAllowPathsWithVars(paths, neverAllow []string, vars PathVars) []string {
	if len(paths) == 0 || len(neverAllow) == 0 {
		return paths
	}
	if vars.Home == "" {
		vars.Home, _ = os.UserHomeDir()
	}
	neverVariants := allPathVariants(neverAllow, vars)
	if len(neverVariants) == 0 {
		return paths
	}
	var out []string
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			out = append(out, p)
			continue
		}
		targetVariants := targetPathVariantsWithVars(p, vars)
		if !matchesAnyVariant(targetVariants, neverVariants) && !enclosesAnyVariant(targetVariants, neverVariants, nil) {
			out = append(out, p)
		}
	}
	return out
}

func normalizeContainmentPattern(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if base, ok := seatbelt.SplitSubtreePath(trimmed); ok {
		return base
	}
	if filepath.Clean(trimmed) == "/**" {
		return "/"
	}
	return trimmed
}

// MatchesPathContainedWithVars reports whether target matches or is contained
// within any entry of denied (forward containment only), expanding template
// variables in vars, ~, and single-segment globs via seatbelt.ExpandGlobs.
// A denied subpath inside target does not match.
func MatchesPathContainedWithVars(target string, denied []string, vars PathVars) bool {
	if strings.TrimSpace(target) == "" || len(denied) == 0 {
		return false
	}
	if vars.Home == "" {
		vars.Home, _ = os.UserHomeDir()
	}
	targetVariants := targetPathVariantsWithVars(target, vars)
	var expandedDenied []string
	for _, raw := range denied {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		expanded := expandPathTemplateAndHome(raw, vars)
		if expanded == "" {
			continue
		}
		expandedDenied = append(expandedDenied, seatbelt.ExpandGlobs([]string{expanded})...)
	}
	if len(expandedDenied) == 0 {
		return false
	}
	return matchesAnyProtectedPath(targetVariants, expandedDenied, vars)
}

func expandPathTemplateAndHome(raw string, vars PathVars) string {
	trimmed := normalizeContainmentPattern(raw)
	if trimmed == "" {
		return ""
	}
	var pairs []string
	if vars.Home != "" {
		pairs = append(pairs, "{{ .home }}", vars.Home, "{{.home}}", vars.Home)
		cfgDir := vars.ConfigDir
		if cfgDir == "" {
			cfgDir = filepath.Join(vars.Home, ".config", "aide")
		}
		pairs = append(pairs, "{{ .config_dir }}", cfgDir, "{{.config_dir}}", cfgDir)
	} else if vars.ConfigDir != "" {
		pairs = append(pairs, "{{ .config_dir }}", vars.ConfigDir, "{{.config_dir}}", vars.ConfigDir)
	}
	if vars.ProjectRoot != "" {
		pairs = append(pairs, "{{ .project_root }}", vars.ProjectRoot, "{{.project_root}}", vars.ProjectRoot)
	}
	if vars.RuntimeDir != "" {
		pairs = append(pairs, "{{ .runtime_dir }}", vars.RuntimeDir, "{{.runtime_dir}}", vars.RuntimeDir)
	}
	expanded := trimmed
	if len(pairs) > 0 {
		expanded = strings.NewReplacer(pairs...).Replace(expanded)
	}
	expanded = normalizeContainmentPattern(expanded)
	return fsutil.ExpandHome(expanded, vars.Home)
}

func pathContainmentVariantsWithVars(raw string, vars PathVars) []string {
	expanded := expandPathTemplateAndHome(raw, vars)
	if expanded == "" {
		return nil
	}
	cleaned := filepath.Clean(expanded)
	variants := []string{cleaned}
	if nearest := fsutil.ResolveNearest(cleaned); nearest != "" && !slices.Contains(variants, nearest) {
		variants = append(variants, nearest)
	}
	return variants
}

func isPathContained(target, base string) bool {
	if target == "" || base == "" {
		return false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ControlPlaneChecker precomputes the resolved symlink variants of the
// immutable 'aide-control' protected paths for a given PathVars so repeated
// checks (for example across every capability, sandbox, and profile during
// config validation) do not re-run filepath.EvalSymlinks on the same
// protected paths. Not safe for concurrent use without external locking.
type ControlPlaneChecker struct {
	vars                PathVars
	rwProtectedVariants []string
	woDirVariants       []string
	woFileVariants      []string
	aideCfgVariants     []string
	targetCache         map[string][]string
}

// NewControlPlaneChecker builds a ControlPlaneChecker for vars.
func NewControlPlaneChecker(vars PathVars) *ControlPlaneChecker {
	if vars.Home == "" {
		vars.Home, _ = os.UserHomeDir()
	}
	rwProtected, woDirs, woFiles := controlPlaneProtectedPaths(vars)
	return &ControlPlaneChecker{
		vars:                vars,
		rwProtectedVariants: allPathVariants(rwProtected, vars),
		woDirVariants:       allPathVariants(woDirs, vars),
		woFileVariants:      allPathVariants(woFiles, vars),
		aideCfgVariants:     allPathVariants(aideConfigDirs(vars), vars),
		targetCache:         make(map[string][]string),
	}
}

// Check reports an error if rawPath targets, lies inside, or encloses any path
// protected by the immutable 'aide-control' guard.
func (c *ControlPlaneChecker) Check(rawPath string, write bool) error {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return nil
	}
	targetVariants, ok := c.targetCache[trimmed]
	if !ok {
		targetVariants = targetPathVariantsWithVars(trimmed, c.vars)
		c.targetCache[trimmed] = targetVariants
	}
	if matchesAnyVariant(targetVariants, c.rwProtectedVariants) ||
		enclosesAnyVariant(targetVariants, c.rwProtectedVariants, c.aideCfgVariants) {
		return fmt.Errorf("path %q is protected by the immutable 'aide-control' guard (read and write are always blocked inside the sandbox)", rawPath)
	}
	if write && (matchesAnyVariant(targetVariants, c.woDirVariants) ||
		enclosesAnyVariant(targetVariants, c.woDirVariants, nil) ||
		matchesAnyVariant(targetVariants, c.woFileVariants)) {
		return fmt.Errorf("write access to %q is blocked by the immutable 'aide-control' guard (aide config/state cannot be modified from inside the sandbox; edit on the host or via 'aide config')", rawPath)
	}
	return nil
}

// CheckControlPlanePath reports an error if rawPath targets, lies inside, or
// encloses any path protected by the immutable 'aide-control' guard.
// Read+write protected paths (~/.local/state/aide, ~/.config/aide/secrets) are
// always rejected (except reading ~/.config/aide itself, which is read-allowed
// by default while its secrets/ subdirectory remains blocked); write-protected
// paths (~/.config/aide, ~/.local/share/aide, <project>/.aide.yaml) are
// rejected when write is true.
func CheckControlPlanePath(rawPath string, write bool, vars PathVars) error {
	if strings.TrimSpace(rawPath) == "" {
		return nil
	}
	return NewControlPlaneChecker(vars).Check(rawPath, write)
}

// CheckGuardPathWarning returns a non-empty user-facing notice when rawPath
// would still be blocked or overridden by an active guard (such as .git/hooks
// under 'project-secrets', ~/.local/state/herdr under 'multiplexer', or reading
// ~/.config/aide which is already readable while writes stay blocked).
func CheckGuardPathWarning(rawPath string, write bool, activeGuards []string, vars PathVars) string {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return ""
	}
	if vars.Home == "" {
		vars.Home, _ = os.UserHomeDir()
	}
	targetVariants := targetPathVariantsWithVars(trimmed, vars)

	if write && vars.ProjectRoot != "" && slices.Contains(activeGuards, "project-secrets") {
		hooksDir := filepath.Join(vars.ProjectRoot, ".git", "hooks")
		if matchesAnyProtectedPath(targetVariants, []string{hooksDir}, vars) {
			return "Note: writes to .git/hooks are blocked while the 'project-secrets' guard is active (disable 'project-secrets' in Guards or enable 'git-hooks' capability)"
		}
	}

	if !write {
		rwProtected, _, _ := controlPlaneProtectedPaths(vars)
		if !matchesAnyProtectedPath(targetVariants, rwProtected, vars) &&
			matchesAnyProtectedPath(targetVariants, aideConfigDirs(vars), vars) {
			return "Note: ~/.config/aide is already readable by default; writes remain blocked by the immutable 'aide-control' guard"
		}
	}

	if slices.Contains(activeGuards, "multiplexer") {
		var herdrDirs, herdrClientDirs []string
		if vars.Home != "" {
			hd := filepath.Join(vars.Home, ".local", "state", "herdr")
			herdrDirs = append(herdrDirs, hd)
			herdrClientDirs = append(herdrClientDirs, filepath.Join(hd, "client"))
		}
		if v := fsutil.XDG(os.Getenv("XDG_STATE_HOME"), "", ""); v != "" {
			hd := filepath.Join(v, "herdr")
			herdrDirs = append(herdrDirs, hd)
			herdrClientDirs = append(herdrClientDirs, filepath.Join(hd, "client"))
		}
		if matchesAnyProtectedPath(targetVariants, herdrDirs, vars) &&
			!matchesAnyProtectedPath(targetVariants, herdrClientDirs, vars) {
			return "Note: ~/.local/state/herdr is blocked while the 'multiplexer' guard is active (disable 'multiplexer' in Guards or enable 'herdr' capability)"
		}
	}

	return ""
}

func targetPathVariantsWithVars(raw string, vars PathVars) []string {
	variants := pathContainmentVariantsWithVars(raw, vars)
	if vars.ProjectRoot != "" && len(variants) > 0 && !filepath.IsAbs(variants[0]) {
		for _, pv := range pathContainmentVariantsWithVars(filepath.Join(vars.ProjectRoot, variants[0]), vars) {
			if !slices.Contains(variants, pv) {
				variants = append(variants, pv)
			}
		}
	}
	return variants
}

func aideConfigDirs(vars PathVars) []string {
	var dirs []string
	if vars.Home != "" {
		dirs = append(dirs, filepath.Join(vars.Home, ".config", "aide"))
	}
	if vars.ConfigDir != "" {
		dirs = append(dirs, vars.ConfigDir)
	}
	if v := fsutil.XDG(os.Getenv("XDG_CONFIG_HOME"), "", ""); v != "" {
		dirs = append(dirs, filepath.Join(v, "aide"))
	}
	return dirs
}

func controlPlaneProtectedPaths(vars PathVars) (rwProtected, woDirs, woFiles []string) {
	if vars.Home != "" {
		rwProtected = append(rwProtected,
			filepath.Join(vars.Home, ".local", "state", "aide"),
			filepath.Join(vars.Home, ".local", "run", "aide"),
			filepath.Join(vars.Home, ".config", "aide", "secrets"),
		)
		woDirs = append(woDirs,
			filepath.Join(vars.Home, ".config", "aide"),
			filepath.Join(vars.Home, ".local", "share", "aide"),
		)
	}
	if vars.ConfigDir != "" {
		rwProtected = append(rwProtected, filepath.Join(vars.ConfigDir, "secrets"))
		woDirs = append(woDirs, vars.ConfigDir)
	}
	if v := fsutil.XDG(os.Getenv("XDG_STATE_HOME"), "", ""); v != "" {
		rwProtected = append(rwProtected, filepath.Join(v, "aide"))
	}
	if v := fsutil.XDG(os.Getenv("XDG_CONFIG_HOME"), "", ""); v != "" {
		cfg := filepath.Join(v, "aide")
		rwProtected = append(rwProtected, filepath.Join(cfg, "secrets"))
		woDirs = append(woDirs, cfg)
	}
	if v := fsutil.XDG(os.Getenv("XDG_DATA_HOME"), "", ""); v != "" {
		woDirs = append(woDirs, filepath.Join(v, "aide"))
	}
	if vars.ProjectRoot != "" {
		woFiles = append(woFiles, filepath.Join(vars.ProjectRoot, ".aide.yaml"))
	}
	return rwProtected, woDirs, woFiles
}

func allPathVariants(paths []string, vars PathVars) []string {
	var out []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		for _, pv := range pathContainmentVariantsWithVars(p, vars) {
			if !slices.Contains(out, pv) {
				out = append(out, pv)
			}
		}
	}
	return out
}

func enclosesAnyVariant(targetVariants, protectedVariants, exemptTargets []string) bool {
	for _, tv := range targetVariants {
		if slices.Contains(exemptTargets, tv) {
			continue
		}
		for _, pv := range protectedVariants {
			if isPathContained(pv, tv) {
				return true
			}
		}
	}
	return false
}

func matchesAnyVariant(targetVariants, protectedVariants []string) bool {
	for _, pv := range protectedVariants {
		for _, tv := range targetVariants {
			if isPathContained(tv, pv) {
				return true
			}
		}
	}
	return false
}

func matchesAnyProtectedPath(targetVariants, protected []string, vars PathVars) bool {
	return matchesAnyVariant(targetVariants, allPathVariants(protected, vars))
}
