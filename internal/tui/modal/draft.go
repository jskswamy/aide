package modal

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// NewInspectFromSessionState constructs a best-effort secret-free InspectResponse
// from a session.State when live control-plane inspection is unavailable.
func NewInspectFromSessionState(st session.State) sessionctl.InspectResponse {
	resp := sessionctl.BuildFallbackInspect(st, nil, "", 0, 0, "", sessionctl.Meta{}, false)

	registry := capability.Builtins()
	activeCaps := make([]sessionctl.CapabilitySummary, 0, len(st.WithCaps))
	for _, name := range st.WithCaps {
		def := registry[name]
		activeCaps = append(activeCaps, sessionctl.CapabilitySummary{
			Name:          name,
			Description:   def.Description,
			Source:        "--with",
			Variants:      slices.Clone(st.Variants[name]),
			ReadablePaths: slices.Clone(def.Readable),
			WritablePaths: slices.Clone(def.Writable),
		})
	}

	availCaps := make([]sessionctl.CapabilitySummary, 0, len(registry))
	for _, name := range slices.Sorted(maps.Keys(registry)) {
		def := registry[name]
		var varNames []string
		for _, v := range def.Variants {
			varNames = append(varNames, v.Name)
		}
		availCaps = append(availCaps, sessionctl.CapabilitySummary{
			Name:            name,
			Description:     def.Description,
			Variants:        varNames,
			DefaultVariants: slices.Clone(def.DefaultVariants),
			ReadablePaths:   slices.Clone(def.Readable),
			WritablePaths:   slices.Clone(def.Writable),
		})
	}

	unguardedSet := make(map[string]bool, len(st.Unguard))
	for _, raw := range st.Unguard {
		for _, exp := range guards.ExpandGuardName(raw) {
			unguardedSet[exp] = true
		}
	}

	allGuards := guards.AllGuards()
	availGuards := make([]sessionctl.GuardSummary, 0, len(allGuards))
	var activeGuards, availGuardNames []string
	for _, g := range allGuards {
		active := (g.Type() == "always" || g.Type() == "default") && !unguardedSet[g.Name()]
		availGuards = append(availGuards, sessionctl.GuardSummary{
			Name:   g.Name(),
			Type:   g.Type(),
			Active: active,
		})
		if active {
			activeGuards = append(activeGuards, g.Name())
		} else if g.Type() != "always" {
			availGuardNames = append(availGuardNames, g.Name())
		}
	}

	var availHarnesses []string
	for _, d := range harness.All() {
		if d.Launchable() {
			availHarnesses = append(availHarnesses, d.Name)
		}
	}
	slices.Sort(availHarnesses)

	resp.Effective.ActiveCaps = activeCaps
	resp.Effective.ActiveGuards = activeGuards
	resp.Effective.AvailableGuards = availGuardNames
	resp.Available = sessionctl.InspectAvailable{
		Capabilities: availCaps,
		Harnesses:    availHarnesses,
		Guards:       availGuards,
		NetworkModes: slices.Clone(config.ValidNetworkModes),
	}
	return resp
}

// NewDraftState constructs a DraftState initialized from baseline, optional
// inspect response, and any externally pre-staged ChangeSet.
func NewDraftState(baseline session.State, inspect *sessionctl.InspectResponse, preStaged *session.ChangeSet, homeDir string) *DraftState {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	baseCopy := baseline.Clone()

	var inspCopy sessionctl.InspectResponse
	if inspect != nil {
		inspCopy = cloneInspectResponse(*inspect)
	} else {
		inspCopy = NewInspectFromSessionState(baseCopy)
	}

	var staged session.ChangeSet
	switch {
	case preStaged != nil:
		staged = cloneChangeSet(*preStaged)
	case inspect != nil && inspect.Staged != nil:
		staged = cloneChangeSet(*inspect.Staged)
	}

	projectRoot := inspCopy.Meta.ProjectRoot
	if projectRoot == "" {
		projectRoot = baseCopy.ProjectRoot
	}

	d := &DraftState{
		Baseline:           baseCopy,
		Inspect:            &inspCopy,
		ChangeSet:          staged,
		StagedCapabilities: make(map[string]session.NewCapabilitySpec),
		TrustApprovals:     make(map[string]TrustApproval),
		NeverAllow:         slices.Clone(inspCopy.Effective.NeverAllow),
		HomeDir:            homeDir,
		ProjectRoot:        projectRoot,
	}
	d.syncDirectoryGrants()
	return d
}

// EffectiveScope returns the target persistence scope for staged changes,
// defaulting to session scope.
func (d *DraftState) EffectiveScope() session.Scope {
	if d == nil || d.ChangeSet.Scope == "" {
		return session.ScopeSession
	}
	return d.ChangeSet.Scope
}

func confirmScopeLabel(scope session.Scope) string {
	switch scope {
	case session.ScopeProject:
		return ".aide.yaml"
	case session.ScopeProfile:
		return "profile"
	case session.ScopeSession, "":
		return "this session only"
	default:
		return string(scope)
	}
}

func grantScopeLabel(scope session.Scope, field string) string {
	switch field {
	case "trust":
		return ".aide.yaml"
	case "secret":
		return "this session only"
	case "gateway":
		if scope == session.ScopeProfile {
			return "profile"
		}
		return "this session only"
	default:
		return confirmScopeLabel(scope)
	}
}

// resolveCapForRisk returns the capability definition for name and whether it
// is a custom (non-builtin) capability for capability.IsHighAccess evaluation.
func resolveCapForRisk(name string, registry map[string]capability.Capability, insp *sessionctl.InspectResponse) (capability.Capability, bool) {
	if b, isBuiltin := capability.LookupBuiltin(name); isBuiltin {
		if reg, ok := registry[name]; ok {
			if reg.Name == "" {
				reg.Name = name
			}
			if !capability.IsHighAccess(b, false) {
				overlay := capability.Capability{}
				for _, w := range reg.Writable {
					if !slices.Contains(b.Writable, w) {
						overlay.Writable = append(overlay.Writable, w)
					}
				}
				if reg.Extends != b.Extends {
					overlay.Extends = reg.Extends
				}
				for _, c := range reg.Combines {
					if !slices.Contains(b.Combines, c) {
						overlay.Combines = append(overlay.Combines, c)
					}
				}
				if (len(overlay.Writable) > 0 || overlay.Extends != "" || len(overlay.Combines) > 0) &&
					capability.IsHighAccess(overlay, true) {
					return reg, true
				}
			}
			return reg, false
		}
		return b, false
	}
	if def, ok := registry[name]; ok {
		if def.Name == "" {
			def.Name = name
		}
		return def, true
	}
	if insp != nil {
		for _, cs := range insp.Available.Capabilities {
			if cs.Name == name {
				return capability.Capability{
					Name:        cs.Name,
					Description: cs.Description,
					Readable:    cs.ReadablePaths,
					Writable:    cs.WritablePaths,
				}, true
			}
		}
	}
	return capability.Capability{Name: name}, true
}

// SetScope sets the persistence scope for staged changes, rejecting
// ScopeProfile when capability variants are staged.
func (d *DraftState) SetScope(scope session.Scope) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	switch scope {
	case "", session.ScopeSession:
		d.ChangeSet.Scope = session.ScopeSession
		d.syncDirectoryGrants()
		return nil
	case session.ScopeProject:
		if d.ChangeSet.ResumeTarget != nil {
			return errors.New("conversation resume is always session-scoped")
		}
		d.ChangeSet.Scope = session.ScopeProject
		d.syncDirectoryGrants()
		return nil
	case session.ScopeProfile:
		if d.ChangeSet.ResumeTarget != nil {
			return errors.New("conversation resume is always session-scoped")
		}
		if len(d.ChangeSet.Variants) > 0 {
			return errors.New("profile scope does not support capability variants; use session or project scope")
		}
		d.ChangeSet.Scope = session.ScopeProfile
		d.syncDirectoryGrants()
		return nil
	default:
		return fmt.Errorf("invalid scope %q", scope)
	}
}

// cycleDraftScope advances the persistence scope across Session -> Project -> Profile -> Session.
// When capability variants are staged and Profile would fail, it skips directly to Session
// so scope cycling never stalls, returning skipped=true with an explanatory soft message.
func cycleDraftScope(d *DraftState) (next session.Scope, info string, skipped bool) {
	if d == nil {
		return session.ScopeSession, "", false
	}
	switch d.EffectiveScope() {
	case session.ScopeSession, "":
		next = session.ScopeProject
	case session.ScopeProject:
		next = session.ScopeProfile
	case session.ScopeProfile:
		next = session.ScopeSession
	default:
		next = session.ScopeSession
	}
	if err := d.SetScope(next); err != nil {
		_ = d.SetScope(session.ScopeSession)
		return session.ScopeSession, "Skipped profile scope (capability variants staged); scope set to this session only", true
	}
	return next, "Scope set to " + confirmScopeLabel(next), false
}

// IsCapabilityActiveBaseline reports whether capName is active in the baseline
// policy before staged changes are applied.
func (d *DraftState) IsCapabilityActiveBaseline(capName string) bool {
	if d == nil {
		return false
	}
	if d.Inspect != nil {
		for _, c := range d.Inspect.Effective.ActiveCaps {
			if c.Name == capName {
				return true
			}
		}
	}
	return slices.Contains(d.Baseline.WithCaps, capName)
}

// IsCapabilityEffective reports whether capName is enabled after applying
// staged changes on top of baseline.
func (d *DraftState) IsCapabilityEffective(capName string) bool {
	if d == nil {
		return false
	}
	if slices.Contains(d.ChangeSet.WithCaps, capName) {
		return true
	}
	if slices.Contains(d.ChangeSet.WithoutCaps, capName) {
		return false
	}
	return d.IsCapabilityActiveBaseline(capName)
}

// AddCapability idempotently enables capName in the draft ChangeSet.
func (d *DraftState) AddCapability(capName string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	if capName == "" || strings.ContainsAny(capName, "\x00\r\n") {
		return fmt.Errorf("invalid capability name %q", capName)
	}
	d.ChangeSet.WithoutCaps = removeString(d.ChangeSet.WithoutCaps, capName)
	if !d.IsCapabilityActiveBaseline(capName) && !slices.Contains(d.ChangeSet.WithCaps, capName) {
		d.ChangeSet.WithCaps = append(d.ChangeSet.WithCaps, capName)
	}
	return nil
}

// ToggleCapability toggles capName in WithCaps/WithoutCaps idempotently while
// keeping both slices disjoint.
func (d *DraftState) ToggleCapability(capName string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	if capName == "" || strings.ContainsAny(capName, "\x00\r\n") {
		return fmt.Errorf("invalid capability name %q", capName)
	}
	if slices.Contains(d.ChangeSet.WithCaps, capName) {
		d.ChangeSet.WithCaps = removeString(d.ChangeSet.WithCaps, capName)
		return nil
	}
	if slices.Contains(d.ChangeSet.WithoutCaps, capName) {
		d.ChangeSet.WithoutCaps = removeString(d.ChangeSet.WithoutCaps, capName)
		return nil
	}
	if d.IsCapabilityActiveBaseline(capName) {
		d.ChangeSet.WithoutCaps = append(d.ChangeSet.WithoutCaps, capName)
	} else {
		d.ChangeSet.WithCaps = append(d.ChangeSet.WithCaps, capName)
	}
	return nil
}

// SetVariants updates the selected variants for capName, rejecting ScopeProfile.
func (d *DraftState) SetVariants(capName string, variants []string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	if d.EffectiveScope() == session.ScopeProfile {
		return errors.New("profile scope does not support capability variants; use session or project scope")
	}
	if capName == "" || strings.ContainsAny(capName, "\x00\r\n") {
		return fmt.Errorf("invalid capability name %q", capName)
	}
	var cleaned []string
	for _, v := range variants {
		v = strings.TrimSpace(v)
		if v == "" || strings.ContainsAny(v, "\x00\r\n") {
			return fmt.Errorf("invalid variant %q", v)
		}
		cleaned = append(cleaned, v)
	}
	cleaned = fsutil.Dedup(cleaned)
	if len(cleaned) == 0 {
		delete(d.ChangeSet.Variants, capName)
		if len(d.ChangeSet.Variants) == 0 {
			d.ChangeSet.Variants = nil
		}
		return nil
	}
	if d.ChangeSet.Variants == nil {
		d.ChangeSet.Variants = make(map[string][]string)
	}
	d.ChangeSet.Variants[capName] = cleaned
	return nil
}

// PathVars returns the path template variables for this DraftState.
func (d *DraftState) PathVars() session.PathVars {
	if d == nil {
		return session.PathVars{}
	}
	return session.PathVars{
		Home:        d.HomeDir,
		ProjectRoot: d.ProjectRoot,
		RuntimeDir:  d.RuntimeDir,
	}
}

// EffectiveActiveGuards returns the names of all guards active after staged changes.
func (d *DraftState) EffectiveActiveGuards() []string {
	var out []string
	for _, g := range guards.AllGuards() {
		if d.IsGuardEffective(g.Name()) {
			out = append(out, g.Name())
		}
	}
	return out
}

// AddPath stages a readable, writable, or denied path after checking NeverAllow
// and the immutable aide-control guard.
func (d *DraftState) AddPath(kind PathKind, rawPath string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	p := strings.TrimSpace(rawPath)
	if p == "" || strings.ContainsAny(p, "\x00\r\n") {
		return fmt.Errorf("invalid path %q", rawPath)
	}
	if kind != PathKindDeny {
		vars := d.PathVars()
		if session.MatchesNeverAllowWithVars(p, d.NeverAllow, vars) {
			return fmt.Errorf("path %q is blocked by never_allow", rawPath)
		}
		if err := session.CheckControlPlanePath(p, kind == PathKindWrite, vars); err != nil {
			return err
		}
	}
	switch kind {
	case PathKindRead:
		if !slices.Contains(d.ChangeSet.ExtraReadable, p) {
			d.ChangeSet.ExtraReadable = append(d.ChangeSet.ExtraReadable, p)
		}
	case PathKindWrite:
		if !slices.Contains(d.ChangeSet.ExtraWritable, p) {
			d.ChangeSet.ExtraWritable = append(d.ChangeSet.ExtraWritable, p)
		}
	case PathKindDeny:
		if !slices.Contains(d.ChangeSet.ExtraDenied, p) {
			d.ChangeSet.ExtraDenied = append(d.ChangeSet.ExtraDenied, p)
		}
	default:
		return fmt.Errorf("unknown path kind %q", kind)
	}
	d.syncDirectoryGrants()
	return nil
}

// RemoveStagedPath removes a path staged in the current ChangeSet.
func (d *DraftState) RemoveStagedPath(kind PathKind, path string) bool {
	if d == nil {
		return false
	}
	var removed bool
	switch kind {
	case PathKindRead:
		removed = slices.Contains(d.ChangeSet.ExtraReadable, path)
		d.ChangeSet.ExtraReadable = removeString(d.ChangeSet.ExtraReadable, path)
	case PathKindWrite:
		removed = slices.Contains(d.ChangeSet.ExtraWritable, path)
		d.ChangeSet.ExtraWritable = removeString(d.ChangeSet.ExtraWritable, path)
	case PathKindDeny:
		removed = slices.Contains(d.ChangeSet.ExtraDenied, path)
		d.ChangeSet.ExtraDenied = removeString(d.ChangeSet.ExtraDenied, path)
	default:
		return false
	}
	if removed {
		d.syncDirectoryGrants()
	}
	return removed
}

// DemoteActivePathToDenied removes path if staged, or stages it into ExtraDenied
// when it comes from baseline policy.
func (d *DraftState) DemoteActivePathToDenied(kind PathKind, path string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	if d.RemoveStagedPath(kind, path) {
		return nil
	}
	if kind == PathKindDeny {
		return errors.New("inherited denied path cannot be removed in session scope; edit profile or project config")
	}
	return d.AddPath(PathKindDeny, path)
}

func (d *DraftState) syncDirectoryGrants() {
	if d == nil {
		return
	}
	if d.EffectiveScope() == session.ScopeSession {
		d.DirectoryGrants = nil
		return
	}
	var grants []DirectoryGrantIntent
	for _, p := range d.ChangeSet.ExtraReadable {
		grants = append(grants, DirectoryGrantIntent{Path: expandPathForGrant(p, d.HomeDir), Write: false})
	}
	for _, p := range d.ChangeSet.ExtraWritable {
		grants = append(grants, DirectoryGrantIntent{Path: expandPathForGrant(p, d.HomeDir), Write: true})
	}
	for _, p := range d.ChangeSet.ExtraDenied {
		grants = append(grants, DirectoryGrantIntent{Path: expandPathForGrant(p, d.HomeDir), Revoke: true})
	}
	d.DirectoryGrants = grants
}

func expandPathForGrant(p, home string) string {
	if home == "" {
		return p
	}
	return fsutil.ExpandHome(p, home)
}

// IsGuardAlways reports whether name (or any guard expanded from name) is an
// always-on guard that cannot be disabled.
func (d *DraftState) IsGuardAlways(name string) bool {
	expanded := guards.ExpandGuardName(name)
	for _, gName := range expanded {
		if g, ok := guards.GuardByName(gName); ok && g.Type() == "always" {
			return true
		}
		if d != nil && d.Inspect != nil {
			for _, gs := range d.Inspect.Available.Guards {
				if gs.Name == gName && gs.Type == "always" {
					return true
				}
			}
		}
	}
	return false
}

// IsGuardActiveBaseline reports whether name (or all guards expanded from name)
// is active before staged changes.
func (d *DraftState) IsGuardActiveBaseline(name string) bool {
	expanded := guards.ExpandGuardName(name)
	if len(expanded) == 0 {
		return false
	}
	for _, gName := range expanded {
		if !d.isSingleGuardActiveBaseline(gName) {
			return false
		}
	}
	return true
}

func (d *DraftState) isSingleGuardActiveBaseline(name string) bool {
	if d == nil {
		g, ok := guards.GuardByName(name)
		return ok && (g.Type() == "always" || g.Type() == "default")
	}
	if d.Inspect != nil {
		if slices.Contains(d.Inspect.Effective.ActiveGuards, name) {
			return true
		}
		for _, gs := range d.Inspect.Available.Guards {
			if gs.Name == name {
				return gs.Active
			}
		}
		return false
	}
	for _, raw := range d.Baseline.Unguard {
		if slices.Contains(guards.ExpandGuardName(raw), name) {
			return false
		}
	}
	g, ok := guards.GuardByName(name)
	return ok && (g.Type() == "always" || g.Type() == "default")
}

// IsGuardEffective reports whether name (or all guards expanded from name) is
// active after applying staged changes.
func (d *DraftState) IsGuardEffective(name string) bool {
	expanded := guards.ExpandGuardName(name)
	if len(expanded) == 0 {
		return false
	}
	if d == nil {
		for _, gName := range expanded {
			if !d.isSingleGuardActiveBaseline(gName) {
				return false
			}
		}
		return true
	}
	reguardSet := expandGuardMap(d.ChangeSet.Reguard)
	unguardSet := expandGuardMap(d.ChangeSet.Unguard)
	for _, gName := range expanded {
		if d.IsGuardAlways(gName) {
			continue
		}
		if reguardSet[gName] {
			continue
		}
		if unguardSet[gName] {
			return false
		}
		if !d.isSingleGuardActiveBaseline(gName) {
			return false
		}
	}
	return true
}

// ToggleGuard toggles a default, opt-in, or meta-guard (expanding meta-guards
// such as "all-default"), strictly refusing always guards.
func (d *DraftState) ToggleGuard(name string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	if name == "" {
		return errors.New("guard name cannot be empty")
	}
	if d.IsGuardAlways(name) {
		return fmt.Errorf("guard %q is always-on and cannot be disabled", name)
	}
	expanded := guards.ExpandGuardName(name)
	if len(expanded) == 0 {
		return fmt.Errorf("guard %q is retired and cannot be toggled", name)
	}
	for _, gName := range expanded {
		if _, ok := guards.GuardByName(gName); !ok && !d.hasAvailableGuard(gName) {
			return fmt.Errorf("unknown guard %q", gName)
		}
	}

	d.ChangeSet.Unguard = expandGuardList(d.ChangeSet.Unguard)
	d.ChangeSet.Reguard = expandGuardList(d.ChangeSet.Reguard)

	currentlyEffective := d.IsGuardEffective(name)
	for _, gName := range expanded {
		if currentlyEffective {
			if slices.Contains(d.ChangeSet.Reguard, gName) {
				d.ChangeSet.Reguard = removeString(d.ChangeSet.Reguard, gName)
			}
			if d.isSingleGuardActiveBaseline(gName) && !slices.Contains(d.ChangeSet.Unguard, gName) {
				d.ChangeSet.Unguard = append(d.ChangeSet.Unguard, gName)
			}
		} else {
			if slices.Contains(d.ChangeSet.Unguard, gName) {
				d.ChangeSet.Unguard = removeString(d.ChangeSet.Unguard, gName)
			}
			if !d.isSingleGuardActiveBaseline(gName) && !slices.Contains(d.ChangeSet.Reguard, gName) {
				d.ChangeSet.Reguard = append(d.ChangeSet.Reguard, gName)
			}
		}
	}
	return nil
}

func expandGuardMap(names []string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, raw := range names {
		for _, gName := range guards.ExpandGuardName(raw) {
			out[gName] = true
		}
	}
	return out
}

func expandGuardList(names []string) []string {
	if len(names) == 0 {
		return names
	}
	var out []string
	for _, raw := range names {
		for _, gName := range guards.ExpandGuardName(raw) {
			if !slices.Contains(out, gName) {
				out = append(out, gName)
			}
		}
	}
	return out
}

func (d *DraftState) hasAvailableGuard(name string) bool {
	if d == nil || d.Inspect == nil {
		return false
	}
	for _, gs := range d.Inspect.Available.Guards {
		if gs.Name == name {
			return true
		}
	}
	return false
}

// EffectiveNetworkMode returns the effective network mode after staged changes.
func (d *DraftState) EffectiveNetworkMode() string {
	if d == nil {
		return "outbound"
	}
	if d.ChangeSet.NetworkMode != "" {
		return d.ChangeSet.NetworkMode
	}
	if d.ChangeSet.UnrestrictedNetwork != nil {
		if *d.ChangeSet.UnrestrictedNetwork {
			return "unrestricted"
		}
		return "outbound"
	}
	return d.baselineNetworkMode()
}

func (d *DraftState) baselineNetworkMode() string {
	if d.Inspect != nil && d.Inspect.Effective.NetworkMode != "" {
		return d.Inspect.Effective.NetworkMode
	}
	if d.Baseline.NetworkMode != "" {
		return d.Baseline.NetworkMode
	}
	if d.Baseline.UnrestrictedNetwork {
		return "unrestricted"
	}
	return "outbound"
}

// SetNetworkMode validates and stages mode.
func (d *DraftState) SetNetworkMode(mode string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	if err := config.ValidateNetworkMode(mode); err != nil {
		return err
	}
	baseMode := d.baselineNetworkMode()
	d.ChangeSet.UnrestrictedNetwork = nil
	if mode == baseMode {
		d.ChangeSet.NetworkMode = ""
		return nil
	}
	d.ChangeSet.NetworkMode = mode
	return nil
}

// AddAllowPort validates (1..65535) and adds port to staged AllowPorts.
func (d *DraftState) AddAllowPort(port int) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("port %d out of range [1, 65535]", port)
	}
	if !slices.Contains(d.ChangeSet.AllowPorts, port) {
		d.ChangeSet.AllowPorts = append(d.ChangeSet.AllowPorts, port)
		slices.Sort(d.ChangeSet.AllowPorts)
	}
	return nil
}

// RemoveStagedPort removes a port from staged AllowPorts.
func (d *DraftState) RemoveStagedPort(port int) bool {
	if d == nil {
		return false
	}
	idx := slices.Index(d.ChangeSet.AllowPorts, port)
	if idx < 0 {
		return false
	}
	d.ChangeSet.AllowPorts = slices.Delete(d.ChangeSet.AllowPorts, idx, idx+1)
	return true
}

// SetAutoApprove stages an auto-approve override (nil clears the override).
func (d *DraftState) SetAutoApprove(val *bool) {
	if d == nil {
		return
	}
	if val == nil {
		d.ChangeSet.AutoApprove = nil
		return
	}
	v := *val
	d.ChangeSet.AutoApprove = &v
}

// EffectiveGateway returns the gateway name after staged changes.
func (d *DraftState) EffectiveGateway() string {
	if d == nil {
		return ""
	}
	if d.ChangeSet.Gateway != "" {
		if d.ChangeSet.Gateway == "none" {
			return "none"
		}
		return d.ChangeSet.Gateway
	}
	if d.Inspect != nil && d.Inspect.Effective.Gateway != "" {
		return d.Inspect.Effective.Gateway
	}
	return d.Baseline.Gateway
}

// SetGateway stages a gateway route change ("" clears staged change).
func (d *DraftState) SetGateway(name string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	if strings.ContainsAny(name, "\x00\r\n") {
		return errors.New("invalid control character in gateway name")
	}
	baseGW := d.Baseline.Gateway
	if d.Inspect != nil && d.Inspect.Effective.Gateway != "" {
		baseGW = d.Inspect.Effective.Gateway
	}
	if name == baseGW {
		d.ChangeSet.Gateway = ""
		return nil
	}
	d.ChangeSet.Gateway = name
	return nil
}

// EffectiveHarness returns the target harness after staged changes.
func (d *DraftState) EffectiveHarness() string {
	if d == nil {
		return ""
	}
	if d.ChangeSet.Harness != "" {
		return d.ChangeSet.Harness
	}
	if d.Inspect != nil && d.Inspect.Effective.Harness != "" {
		return d.Inspect.Effective.Harness
	}
	return d.Baseline.Harness
}

// SetHarness stages a harness switch, clearing the override if name matches
// the baseline harness.
func (d *DraftState) SetHarness(name string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	if strings.ContainsAny(name, "\x00\r\n") {
		return errors.New("invalid control character in harness name")
	}
	baseHarness := d.Baseline.Harness
	if d.Inspect != nil && d.Inspect.Effective.Harness != "" {
		baseHarness = d.Inspect.Effective.Harness
	}
	if name == "" || name == baseHarness {
		d.ChangeSet.Harness = ""
		d.ChangeSet.TransferMode = ""
		return nil
	}
	desc, ok := harness.Lookup(name)
	if !ok || !desc.Launchable() {
		return fmt.Errorf("unknown or non-launchable harness %q", name)
	}
	d.ChangeSet.Harness = desc.Name
	return nil
}

// DefaultTransferMode returns the configured default harness switch transfer
// mode ("transfer" or "fresh") from Inspect, defaulting to "transfer".
func (d *DraftState) DefaultTransferMode() string {
	if d != nil && d.Inspect != nil && d.Inspect.Available.DefaultHarnessSwitch != "" {
		return d.Inspect.Available.DefaultHarnessSwitch
	}
	return config.HarnessSwitchTransfer
}

// EffectiveTransferMode returns the effective transfer mode for a staged
// harness switch (explicit ChangeSet override or configured default).
func (d *DraftState) EffectiveTransferMode() string {
	if d != nil && d.ChangeSet.TransferMode != "" {
		return d.ChangeSet.TransferMode
	}
	return d.DefaultTransferMode()
}

// ToggleTransferMode flips TransferMode between "transfer" and "fresh" when a
// harness switch is staged, clearing the override if it matches the default.
func (d *DraftState) ToggleTransferMode() {
	if d == nil || d.ChangeSet.Harness == "" {
		return
	}
	next := config.HarnessSwitchFresh
	if d.EffectiveTransferMode() == config.HarnessSwitchFresh {
		next = config.HarnessSwitchTransfer
	}
	if next == d.DefaultTransferMode() {
		d.ChangeSet.TransferMode = ""
		return
	}
	d.ChangeSet.TransferMode = next
}

// StageTrustApproval records intent to trust a reviewed .aide.yaml on apply
// without touching trust.Store until explicit confirmation.
func (d *DraftState) StageTrustApproval(review TrustFileReview) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	if review.Path == "" {
		return errors.New("trust file path cannot be empty")
	}
	sha := review.SHA256
	if sha == "" && len(review.RawBytes) > 0 {
		sha = trust.FileHash(review.Path, review.RawBytes)
	}
	if sha == "" {
		return fmt.Errorf("missing content hash for %q", review.Path)
	}
	d.UnstageTrustApproval(review.Path)
	if d.TrustApprovals == nil {
		d.TrustApprovals = make(map[string]TrustApproval)
	}
	d.TrustApprovals[review.Path] = TrustApproval{
		Path:     review.Path,
		SHA256:   sha,
		Contents: slices.Clone(review.RawBytes),
	}
	return nil
}

// UnstageTrustApproval removes a staged trust approval intent, matching both
// the raw path and its canonical target.
func (d *DraftState) UnstageTrustApproval(path string) bool {
	if d == nil || len(d.TrustApprovals) == 0 || path == "" {
		return false
	}
	removed := false
	if _, ok := d.TrustApprovals[path]; ok {
		delete(d.TrustApprovals, path)
		removed = true
	}
	targetCanon := canonicalTrustPath(fsutil.ExpandHome(path, d.HomeDir))
	for k := range d.TrustApprovals {
		if k == path || (targetCanon != "" && canonicalTrustPath(fsutil.ExpandHome(k, d.HomeDir)) == targetCanon) {
			delete(d.TrustApprovals, k)
			removed = true
		}
	}
	return removed
}

// SetSessionEnv validates and stages a non-secret environment variable.
func (d *DraftState) SetSessionEnv(key, val string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	probe := session.ChangeSet{
		SessionEnv: map[string]string{key: val},
	}
	if err := probe.Validate(); err != nil {
		return err
	}
	d.ChangeSet.UnsetSessionEnv = removeString(d.ChangeSet.UnsetSessionEnv, key)
	if d.ChangeSet.SessionEnv == nil {
		d.ChangeSet.SessionEnv = make(map[string]string)
	}
	d.ChangeSet.SessionEnv[key] = val
	return nil
}

// UnsetSessionEnv removes a staged SessionEnv entry or stages it in UnsetSessionEnv
// when defined in the baseline.
func (d *DraftState) UnsetSessionEnv(key string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	probe := session.ChangeSet{UnsetSessionEnv: []string{key}}
	if err := probe.Validate(); err != nil {
		return err
	}
	if _, staged := d.ChangeSet.SessionEnv[key]; staged {
		delete(d.ChangeSet.SessionEnv, key)
		if len(d.ChangeSet.SessionEnv) == 0 {
			d.ChangeSet.SessionEnv = nil
		}
		return nil
	}
	inBase := false
	if _, ok := d.Baseline.SessionEnv[key]; ok {
		inBase = true
	} else if d.Inspect != nil && slices.Contains(d.Inspect.Effective.EnvNames, key) {
		inBase = true
	}
	if inBase && !slices.Contains(d.ChangeSet.UnsetSessionEnv, key) {
		d.ChangeSet.UnsetSessionEnv = append(d.ChangeSet.UnsetSessionEnv, key)
	}
	return nil
}

// SetSessionSecretRef validates and stages an encrypted SOPS store:key reference
// without ever storing plaintext secret values.
func (d *DraftState) SetSessionSecretRef(envName, store, key string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	ref := session.SecretRef{Store: store, Key: key}
	probe := session.ChangeSet{
		SessionSecretRefs: map[string]session.SecretRef{envName: ref},
	}
	if err := probe.Validate(); err != nil {
		return err
	}
	d.ChangeSet.UnsetSecretRefs = removeString(d.ChangeSet.UnsetSecretRefs, envName)
	if d.ChangeSet.SessionSecretRefs == nil {
		d.ChangeSet.SessionSecretRefs = make(map[string]session.SecretRef)
	}
	d.ChangeSet.SessionSecretRefs[envName] = ref
	return nil
}

// UnsetSessionSecretRef removes a staged SOPS secret ref or stages its removal
// in UnsetSecretRefs when present in baseline.
func (d *DraftState) UnsetSessionSecretRef(envName string) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	probe := session.ChangeSet{UnsetSecretRefs: []string{envName}}
	if err := probe.Validate(); err != nil {
		return err
	}
	if _, staged := d.ChangeSet.SessionSecretRefs[envName]; staged {
		delete(d.ChangeSet.SessionSecretRefs, envName)
		if len(d.ChangeSet.SessionSecretRefs) == 0 {
			d.ChangeSet.SessionSecretRefs = nil
		}
		return nil
	}
	inBase := false
	if _, ok := d.Baseline.SessionSecretRefs[envName]; ok {
		inBase = true
	} else if d.Inspect != nil && slices.Contains(d.Inspect.Effective.SecretRefNames, envName) {
		inBase = true
	}
	if inBase && !slices.Contains(d.ChangeSet.UnsetSecretRefs, envName) {
		d.ChangeSet.UnsetSecretRefs = append(d.ChangeSet.UnsetSecretRefs, envName)
	}
	return nil
}

// Discard clears all staged mutations, directory grant intents, and trust approvals.
func (d *DraftState) Discard() {
	if d == nil {
		return
	}
	d.ChangeSet = session.ChangeSet{}
	d.DirectoryGrants = nil
	d.StagedCapabilities = make(map[string]session.NewCapabilitySpec)
	d.TrustApprovals = make(map[string]TrustApproval)
	d.PendingResume = nil
	d.PendingDiscardCount = 0
}

// ChangeCount returns the number of discrete staged mutations and trust approvals.
func (d *DraftState) ChangeCount() int {
	if d == nil {
		return 0
	}
	cs := d.ChangeSet
	count := len(cs.WithCaps) +
		len(cs.WithoutCaps) +
		len(cs.Variants) +
		len(cs.ExtraReadable) +
		len(cs.ExtraWritable) +
		len(cs.ExtraDenied) +
		len(cs.EnvAllow) +
		len(cs.UnsetEnvAllow) +
		len(cs.Unguard) +
		len(cs.Reguard) +
		len(cs.AllowPorts) +
		len(cs.SessionEnv) +
		len(cs.UnsetSessionEnv) +
		len(cs.SessionSecretRefs) +
		len(cs.UnsetSecretRefs) +
		len(d.TrustApprovals)
	if cs.NetworkMode != "" || cs.UnrestrictedNetwork != nil {
		count++
	}
	if cs.AutoApprove != nil {
		count++
	}
	if cs.Gateway != "" {
		count++
	}
	if cs.Harness != "" {
		count++
	}
	if cs.ResumeTarget != nil {
		count++
	}
	return count
}

// StageEnvAllow stages an environment variable allow pattern onto ChangeSet.
func (d *DraftState) StageEnvAllow(pattern string) {
	if d == nil {
		return
	}
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		return
	}
	d.ChangeSet.UnsetEnvAllow = removeString(d.ChangeSet.UnsetEnvAllow, pat)
	if !slices.Contains(d.ChangeSet.EnvAllow, pat) {
		d.ChangeSet.EnvAllow = append(d.ChangeSet.EnvAllow, pat)
	}
}

// StageUnsetEnvAllow stages removal of an environment variable allow pattern.
func (d *DraftState) StageUnsetEnvAllow(pattern string) {
	if d == nil {
		return
	}
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		return
	}
	d.ChangeSet.EnvAllow = removeString(d.ChangeSet.EnvAllow, pat)
	if !slices.Contains(d.ChangeSet.UnsetEnvAllow, pat) {
		d.ChangeSet.UnsetEnvAllow = append(d.ChangeSet.UnsetEnvAllow, pat)
	}
}

// SetResumeTarget stages a same-directory conversation continuation target
// (always session-scoped and mutually exclusive with other ChangeSet fields).
// It never silently discards staged permission/runtime edits: if non-resume
// changes are pending, it records target in PendingResume and PendingDiscardCount
// so the modal can ask for explicit confirmation before calling
// ConfirmPendingResume.
func (d *DraftState) SetResumeTarget(target *session.ResumeTarget) {
	if d == nil {
		return
	}
	if target == nil {
		d.ChangeSet.ResumeTarget = nil
		d.PendingResume = nil
		d.PendingDiscardCount = 0
		d.syncDirectoryGrants()
		return
	}
	nonResume := d.ChangeCount()
	if d.ChangeSet.ResumeTarget != nil {
		nonResume--
	}
	cp := *target
	if nonResume > 0 {
		d.PendingResume = &cp
		d.PendingDiscardCount = nonResume
		return
	}
	d.PendingResume = nil
	d.PendingDiscardCount = 0
	d.ChangeSet.ResumeTarget = &cp
	d.ChangeSet.Scope = session.ScopeSession
	d.syncDirectoryGrants()
}

// ConfirmPendingResume explicitly discards any staged permission/runtime edits
// and promotes PendingResume into ChangeSet.ResumeTarget (session-scoped).
func (d *DraftState) ConfirmPendingResume() bool {
	if d == nil || d.PendingResume == nil {
		return false
	}
	cp := *d.PendingResume
	d.Discard()
	d.ChangeSet.ResumeTarget = &cp
	d.ChangeSet.Scope = session.ScopeSession
	d.syncDirectoryGrants()
	return true
}

// CancelPendingResume clears any pending resume request without disturbing
// staged permission/runtime edits.
func (d *DraftState) CancelPendingResume() {
	if d == nil {
		return
	}
	d.PendingResume = nil
	d.PendingDiscardCount = 0
}

// StageProposal atomically stages user-confirmed permchat items into
// DraftState.ChangeSet using validated draft mutators and synchronizes
// DirectoryGrants.
func (d *DraftState) StageProposal(scope session.Scope, items []session.ValidatedProposalItem) error {
	if d == nil {
		return errors.New("draft is nil")
	}
	// Work on a cloned staging copy so any validation error leaves d untouched.
	tmp := *d
	tmp.ChangeSet = cloneChangeSet(d.ChangeSet)
	tmp.ChangeSet.ResumeTarget = nil
	tmp.DirectoryGrants = slices.Clone(d.DirectoryGrants)
	tmp.CapabilityRegistry = maps.Clone(d.CapabilityRegistry)
	if tmp.CapabilityRegistry == nil {
		tmp.CapabilityRegistry = make(map[string]capability.Capability)
	}
	tmp.StagedCapabilities = maps.Clone(d.StagedCapabilities)
	if tmp.StagedCapabilities == nil {
		tmp.StagedCapabilities = make(map[string]session.NewCapabilitySpec)
	}

	if scope != "" {
		if err := tmp.SetScope(scope); err != nil {
			return err
		}
	}
	for _, it := range items {
		if it.Status == session.Blocked {
			continue
		}
		val := strings.TrimSpace(it.Value)
		if val == "" {
			continue
		}
		switch it.Kind {
		case session.ProposalKindCapability:
			if !tmp.IsCapabilityEffective(val) {
				if err := tmp.AddCapability(val); err != nil {
					return err
				}
			}
		case session.ProposalKindReadable:
			if err := tmp.AddPath(PathKindRead, val); err != nil {
				return err
			}
		case session.ProposalKindWritable:
			if err := tmp.AddPath(PathKindWrite, val); err != nil {
				return err
			}
		case session.ProposalKindDeny:
			if err := tmp.AddPath(PathKindDeny, val); err != nil {
				return err
			}
		case session.ProposalKindNetworkMode:
			if err := tmp.SetNetworkMode(val); err != nil {
				return err
			}
		case session.ProposalKindAllowPort:
			port, err := strconv.Atoi(val)
			if err != nil || port <= 0 || port > 65535 {
				return fmt.Errorf("invalid port %q", val)
			}
			if err := tmp.AddAllowPort(port); err != nil {
				return err
			}
		case session.ProposalKindEnvAllow:
			tmp.StageEnvAllow(val)
		case session.ProposalKindUnguard:
			if tmp.IsGuardEffective(val) {
				if err := tmp.ToggleGuard(val); err != nil {
					return err
				}
			}
		case session.ProposalKindNewCapability:
			if it.NewCapability != nil {
				spec := *it.NewCapability
				tmp.StagedCapabilities[spec.Name] = spec
				tmp.CapabilityRegistry[spec.Name] = capability.Capability{
					Name:        spec.Name,
					Description: spec.Description,
					Readable:    slices.Clone(spec.Readable),
					Writable:    slices.Clone(spec.Writable),
					Deny:        slices.Clone(spec.Deny),
					EnvAllow:    slices.Clone(spec.EnvAllow),
				}
				if !tmp.IsCapabilityEffective(spec.Name) {
					if err := tmp.AddCapability(spec.Name); err != nil {
						return err
					}
				}
			}
		case session.ProposalKindMatchRule, session.ProposalKindDefaultAgent:
			// MatchRule/DefaultAgent are aide-config-only.
		}
	}
	tmp.syncDirectoryGrants()
	d.ChangeSet = tmp.ChangeSet
	d.DirectoryGrants = tmp.DirectoryGrants
	d.CapabilityRegistry = tmp.CapabilityRegistry
	d.StagedCapabilities = tmp.StagedCapabilities
	return nil
}

// HasPendingChanges reports whether any ChangeSet mutations or trust approvals are staged.
func (d *DraftState) HasPendingChanges() bool {
	return d.ChangeCount() > 0
}

// ChangeSetPtr returns a deep-cloned pointer to d.ChangeSet, or nil if ChangeSet.IsEmpty().
func (d *DraftState) ChangeSetPtr() *session.ChangeSet {
	if d == nil || d.ChangeSet.IsEmpty() {
		return nil
	}
	cp := cloneChangeSet(d.ChangeSet)
	return &cp
}

func removeString(items []string, target string) []string {
	if len(items) == 0 {
		return items
	}
	var out []string
	for _, it := range items {
		if it != target {
			out = append(out, it)
		}
	}
	return out
}

func cloneChangeSet(cs session.ChangeSet) session.ChangeSet {
	out := cs
	out.WithCaps = slices.Clone(cs.WithCaps)
	out.WithoutCaps = slices.Clone(cs.WithoutCaps)
	out.ExtraReadable = slices.Clone(cs.ExtraReadable)
	out.ExtraWritable = slices.Clone(cs.ExtraWritable)
	out.ExtraDenied = slices.Clone(cs.ExtraDenied)
	out.EnvAllow = slices.Clone(cs.EnvAllow)
	out.UnsetEnvAllow = slices.Clone(cs.UnsetEnvAllow)
	out.AllowPorts = slices.Clone(cs.AllowPorts)
	out.Unguard = slices.Clone(cs.Unguard)
	out.Reguard = slices.Clone(cs.Reguard)
	out.UnsetSessionEnv = slices.Clone(cs.UnsetSessionEnv)
	out.UnsetSecretRefs = slices.Clone(cs.UnsetSecretRefs)
	if cs.Variants != nil {
		out.Variants = make(map[string][]string, len(cs.Variants))
		for k, v := range cs.Variants {
			out.Variants[k] = slices.Clone(v)
		}
	}
	if cs.SessionEnv != nil {
		out.SessionEnv = maps.Clone(cs.SessionEnv)
	}
	if cs.SessionSecretRefs != nil {
		out.SessionSecretRefs = maps.Clone(cs.SessionSecretRefs)
	}
	if cs.UnrestrictedNetwork != nil {
		v := *cs.UnrestrictedNetwork
		out.UnrestrictedNetwork = &v
	}
	if cs.AutoApprove != nil {
		v := *cs.AutoApprove
		out.AutoApprove = &v
	}
	if cs.ResumeTarget != nil {
		rt := *cs.ResumeTarget
		out.ResumeTarget = &rt
	}
	return out
}

func cloneInspectResponse(resp sessionctl.InspectResponse) sessionctl.InspectResponse {
	out := resp
	out.State = resp.State.Clone()
	if resp.Staged != nil {
		cp := cloneChangeSet(*resp.Staged)
		out.Staged = &cp
	}
	if resp.Effective.IsolationTier != nil {
		tier := *resp.Effective.IsolationTier
		out.Effective.IsolationTier = &tier
	}
	out.Effective.AllowPorts = slices.Clone(resp.Effective.AllowPorts)
	out.Effective.ActiveCaps = slices.Clone(resp.Effective.ActiveCaps)
	out.Effective.DisabledCaps = slices.Clone(resp.Effective.DisabledCaps)
	out.Effective.SuggestedCaps = slices.Clone(resp.Effective.SuggestedCaps)
	out.Effective.ActiveGuards = slices.Clone(resp.Effective.ActiveGuards)
	out.Effective.SkippedGuards = slices.Clone(resp.Effective.SkippedGuards)
	out.Effective.GuardOverrides = slices.Clone(resp.Effective.GuardOverrides)
	out.Effective.Unguarded = slices.Clone(resp.Effective.Unguarded)
	out.Effective.AvailableGuards = slices.Clone(resp.Effective.AvailableGuards)
	out.Effective.InheritedGrants = slices.Clone(resp.Effective.InheritedGrants)
	out.Effective.ReadablePaths = slices.Clone(resp.Effective.ReadablePaths)
	out.Effective.WritablePaths = slices.Clone(resp.Effective.WritablePaths)
	out.Effective.DeniedPaths = slices.Clone(resp.Effective.DeniedPaths)
	out.Effective.NeverAllow = slices.Clone(resp.Effective.NeverAllow)
	out.Effective.EnvNames = slices.Clone(resp.Effective.EnvNames)
	out.Effective.BlockedEnvVars = slices.Clone(resp.Effective.BlockedEnvVars)
	out.Effective.CredWarnings = slices.Clone(resp.Effective.CredWarnings)
	out.Effective.SecretRefNames = slices.Clone(resp.Effective.SecretRefNames)
	out.Effective.TrustFiles = slices.Clone(resp.Effective.TrustFiles)
	out.Available.Capabilities = slices.Clone(resp.Available.Capabilities)
	out.Available.Gateways = slices.Clone(resp.Available.Gateways)
	out.Available.Harnesses = slices.Clone(resp.Available.Harnesses)
	out.Available.Guards = slices.Clone(resp.Available.Guards)
	out.Available.NetworkModes = slices.Clone(resp.Available.NetworkModes)
	return out
}
