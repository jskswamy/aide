// Package dashboard implements aide's configuration and onboarding TUI.
// stage.go provides the pure, TUI-free configuration staging, diffing,
// validation, and disk-fingerprinting layer.
package dashboard

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/pkg/seatbelt"
)

// SecretKey identifies a single secret entry within a SOPS-encrypted store.
type SecretKey struct {
	Store string
	Key   string
}

// DiffSeverity classifies a staged change for Review & Save rendering.
type DiffSeverity int

const (
	// SeverityNormal marks routine configuration edits.
	SeverityNormal DiffSeverity = iota
	// SeverityWarning marks privilege-widening or destructive edits pinned to
	// the top of Review & Save.
	SeverityWarning
)

// DiffEntry describes one entity-grouped staged change.
type DiffEntry struct {
	Severity DiffSeverity
	Entity   string
	Summary  string
	Files    []string
}

// ValidationError describes a blocking pre-commit validation failure
// attributed to a specific configuration entity and field.
type ValidationError struct {
	Entity  string
	Field   string
	Message string
}

// Error formats the validation error for display.
func (e ValidationError) Error() string {
	if e.Entity != "" && e.Field != "" {
		return fmt.Sprintf("%s.%s: %s", e.Entity, e.Field, e.Message)
	}
	if e.Entity != "" {
		return fmt.Sprintf("%s: %s", e.Entity, e.Message)
	}
	return e.Message
}

// StageValidateDeps supplies injectable dependencies for configStage.Validate.
// Nil callbacks fall back to real filesystem / secrets implementations.
type StageValidateDeps struct {
	HomeDir            string
	ConfigDir          string
	ProjectRoot        string
	BuiltinCaps        map[string]capability.Capability
	DiscoverAgeKey     func() (*secrets.AgeIdentity, error)
	DiscoverRecipients func() ([]secrets.AgeRecipient, error)
	StoreExists        func(storePath string) bool
}

// validateSecretStoreName validates that store is a safe, single-segment store
// identifier matching config.IsGatewayName (rejecting empty names, "/", "..", etc.).
func validateSecretStoreName(store string) error {
	if !config.IsGatewayName(store) {
		return fmt.Errorf("invalid secret store name %q: must start with letter/digit and use [a-zA-Z0-9_-]", store)
	}
	return nil
}

// safeSecretStorePath validates store and resolves <configDir>/secrets/<store>.enc.yaml,
// verifying the resulting path stays strictly contained within <configDir>/secrets.
func safeSecretStorePath(configDir, store string) (string, error) {
	if err := validateSecretStoreName(store); err != nil {
		return "", err
	}
	secretsDir := filepath.Clean(filepath.Join(configDir, "secrets"))
	fullPath := filepath.Clean(filepath.Join(secretsDir, store+".enc.yaml"))
	rel, err := filepath.Rel(secretsDir, fullPath)
	if err != nil || rel == "" || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(rel) || strings.ContainsRune(rel, filepath.Separator) {
		return "", fmt.Errorf("secret store path %q escapes secrets directory", store)
	}
	return fullPath, nil
}

// configStage owns the pure in-memory staging state for the dashboard config
// editor: baseline vs. draft Config, canonical dirty tracking, pending secret
// tokens, on-disk fingerprints, and read-only gating.
type configStage struct {
	baselineCfg       *config.Config
	draftCfg          *config.Config
	baselineCanonical map[string][]byte
	cachedDirty       bool
	revision          uint64
	pendingSecrets    map[SecretKey][]byte
	diskFingerprints  map[string][32]byte
	readOnlyReason    string
	configDir         string
}

func newConfigStage(cfg *config.Config, configDir string) *configStage {
	s := &configStage{
		configDir:      configDir,
		pendingSecrets: make(map[SecretKey][]byte),
	}
	s.initFromConfig(cfg)
	return s
}

func (s *configStage) initFromConfig(cfg *config.Config) {
	s.baselineCfg = cfg.Clone()
	s.draftCfg = cfg.Clone()
	s.cachedDirty = false
	s.baselineCanonical = nil
	s.diskFingerprints = nil
	s.readOnlyReason = readOnlyReasonFor(cfg)
	if s.readOnlyReason == "" {
		s.readOnlyReason = detectReadOnlyConfigDir(s.configDir)
	}
	if s.readOnlyReason != "" {
		return
	}
	s.baselineCanonical, _ = config.CanonicalSplit(s.baselineCfg)
	s.diskFingerprints = SnapshotConfigFingerprints(s.configDir)
}

func readOnlyReasonFor(cfg *config.Config) string {
	if cfg == nil {
		return fmt.Sprintf("%v: nil config", config.ErrConfigNotLoaded)
	}
	if err := config.ValidateForWrite(cfg, ""); errors.Is(err, config.ErrConfigNotLoaded) {
		return err.Error()
	}
	return ""
}

func detectReadOnlyConfigDir(configDir string) string {
	if configDir == "" || !config.HasConfigFiles(configDir) {
		return ""
	}
	cfgYAML := filepath.Join(configDir, "config.yaml")
	for _, p := range []string{configDir, cfgYAML} {
		if resolved, err := filepath.EvalSymlinks(p); err == nil && strings.HasPrefix(resolved, "/nix/store/") {
			return "Configuration is read-only (symlinked into /nix/store — manage via Nix / Home Manager)"
		}
	}
	if info, err := os.Stat(configDir); err == nil && info.Mode().Perm()&0o222 == 0 {
		return "Configuration directory is read-only on disk"
	}
	if info, err := os.Stat(cfgYAML); err == nil && info.Mode().Perm()&0o222 == 0 {
		return "Configuration file config.yaml is read-only on disk"
	}
	return ""
}

// SnapshotConfigFingerprints hashes config.yaml and every active modular split
// file under configDir (sandbox.yaml, provisioning.yaml, profiles/*.yaml).
func SnapshotConfigFingerprints(configDir string) map[string][32]byte {
	out := make(map[string][32]byte)
	if configDir == "" {
		return out
	}
	rels := append([]string{"config.yaml"}, config.SplitRelativePaths(configDir)...)
	for _, rel := range rels {
		full := filepath.Join(configDir, filepath.FromSlash(rel))
		data, err := os.ReadFile(full) // #nosec G304 -- configDir is trusted aide config root
		if err != nil {
			continue
		}
		out[rel] = sha256.Sum256(data)
	}
	return out
}

// ReadOnly reports whether staged edits are blocked.
func (s *configStage) ReadOnly() bool { return s.readOnlyReason != "" }

// ReadOnlyReason returns the user-facing banner explaining why editing is blocked.
func (s *configStage) ReadOnlyReason() string { return s.readOnlyReason }

// Dirty reports whether draftCfg or pendingSecrets differ from baseline.
func (s *configStage) Dirty() bool { return s.cachedDirty }

// Revision returns a monotonically increasing mutation counter.
func (s *configStage) Revision() uint64 { return s.revision }

// Baseline returns the baseline (last loaded/saved) Config.
func (s *configStage) Baseline() *config.Config { return s.baselineCfg }

// Draft returns the mutable staged Config.
func (s *configStage) Draft() *config.Config { return s.draftCfg }

// Fingerprints returns a shallow copy of the on-disk file fingerprints captured
// at load or reset time.
func (s *configStage) Fingerprints() map[string][32]byte {
	return maps.Clone(s.diskFingerprints)
}

// PendingSecretKeys returns all staged secret keys in deterministic sorted order.
func (s *configStage) PendingSecretKeys() []SecretKey {
	if len(s.pendingSecrets) == 0 {
		return nil
	}
	keys := make([]SecretKey, 0, len(s.pendingSecrets))
	for k := range s.pendingSecrets {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b SecretKey) int {
		if a.Store != b.Store {
			return strings.Compare(a.Store, b.Store)
		}
		return strings.Compare(a.Key, b.Key)
	})
	return keys
}

// HasPendingSecret reports whether (store, key) has a staged secret value.
func (s *configStage) HasPendingSecret(store, key string) bool {
	_, ok := s.pendingSecrets[SecretKey{Store: store, Key: key}]
	return ok
}

// ClonePendingSecrets deep-copies all staged secret byte slices so an async
// commit goroutine owns its own buffers independently of the UI stage.
func (s *configStage) ClonePendingSecrets() map[SecretKey][]byte {
	out := make(map[SecretKey][]byte, len(s.pendingSecrets))
	for k, v := range s.pendingSecrets {
		out[k] = slices.Clone(v)
	}
	return out
}

// ZeroPendingSecrets overwrites every staged secret byte slice with zeros and
// clears the map.
func (s *configStage) ZeroPendingSecrets() {
	for _, v := range s.pendingSecrets {
		clear(v)
	}
	clear(s.pendingSecrets)
}

// Mutate applies fn to draftCfg, prunes and zeroes any staged secrets no longer
// referenced by an active authenticated gateway, increments revision, and
// recomputes cachedDirty.
func (s *configStage) Mutate(fn func(draft *config.Config) error) error {
	if s.ReadOnly() {
		return fmt.Errorf("config is read-only: %s", s.readOnlyReason)
	}
	if fn == nil {
		return nil
	}
	if err := fn(s.draftCfg); err != nil {
		return err
	}
	s.pruneUnreferencedSecrets()
	s.revision++
	s.recomputeDirty()
	return nil
}

// StageProposal stages user-confirmed ScopeProfile permission items onto
// profileName in draftCfg. When requiresPresetFork is true and the profile
// references a custom named sandbox preset, the preset is detached into an
// inline sandbox copy before applying sandbox mutations.
func (s *configStage) StageProposal(profileName string, items []session.ValidatedProposalItem, requiresPresetFork bool) error {
	if len(items) == 0 {
		return nil
	}
	return s.Mutate(func(draft *config.Config) error {
		if draft == nil {
			return fmt.Errorf("config not loaded")
		}
		origCtx, ok := draft.Contexts[profileName]
		if !ok {
			return fmt.Errorf("profile %q not found", profileName)
		}
		ctx := origCtx.Clone()

		needsSandbox := false
		for _, it := range items {
			if it.Status == session.Blocked || strings.TrimSpace(it.Value) == "" {
				continue
			}
			switch it.Kind {
			case session.ProposalKindReadable, session.ProposalKindWritable, session.ProposalKindDeny,
				session.ProposalKindNetworkMode, session.ProposalKindAllowPort,
				session.ProposalKindEnvAllow, session.ProposalKindUnguard:
				needsSandbox = true
			case session.ProposalKindCapability, session.ProposalKindNewCapability,
				session.ProposalKindMatchRule, session.ProposalKindDefaultAgent:
			}
			if needsSandbox {
				break
			}
		}

		var pol *config.SandboxPolicy
		if needsSandbox {
			if isSandboxDisabled(ctx.Sandbox) {
				return fmt.Errorf("profile %q isolation is Disabled — switch mode to Standard or Custom first", profileName)
			}
			if ctx.Sandbox == nil {
				ctx.Sandbox = &config.SandboxRef{Inline: &config.SandboxPolicy{}}
			} else if ctx.Sandbox.Inline == nil {
				pname := ctx.Sandbox.ProfileName
				if pname != "" && pname != "default" && pname != "none" {
					if !requiresPresetFork {
						return fmt.Errorf("profile %q uses named sandbox preset %q; preset fork confirmation required", profileName, pname)
					}
					if preset, exists := draft.Sandboxes[pname]; exists {
						cloned := preset.Clone()
						ctx.Sandbox.Inline = &cloned
					} else {
						ctx.Sandbox.Inline = &config.SandboxPolicy{}
					}
					ctx.Sandbox.ProfileName = ""
				} else {
					ctx.Sandbox.Inline = &config.SandboxPolicy{}
					ctx.Sandbox.ProfileName = ""
				}
			}
			pol = ctx.Sandbox.Inline
		}

		appendUnique := func(dst *[]string, v string) {
			if !slices.Contains(*dst, v) {
				*dst = append(*dst, v)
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
				appendUnique(&ctx.Capabilities, val)
			case session.ProposalKindReadable:
				appendUnique(&pol.ReadableExtra, val)
			case session.ProposalKindWritable:
				appendUnique(&pol.WritableExtra, val)
			case session.ProposalKindDeny:
				appendUnique(&pol.DeniedExtra, val)
			case session.ProposalKindNetworkMode:
				if pol.Network == nil {
					pol.Network = &config.NetworkPolicy{}
				}
				pol.Network.Mode = val
			case session.ProposalKindAllowPort:
				port, err := strconv.Atoi(val)
				if err != nil || port <= 0 || port > 65535 {
					return fmt.Errorf("invalid port %q", val)
				}
				if pol.Network == nil {
					pol.Network = &config.NetworkPolicy{}
				}
				if !slices.Contains(pol.Network.AllowPorts, port) {
					pol.Network.AllowPorts = append(pol.Network.AllowPorts, port)
				}
			case session.ProposalKindEnvAllow:
				appendUnique(&pol.EnvAllow, val)
			case session.ProposalKindUnguard:
				appendUnique(&pol.Unguard, val)
			case session.ProposalKindNewCapability:
				if it.NewCapability != nil {
					if draft.Capabilities == nil {
						draft.Capabilities = map[string]config.CapabilityDef{}
					}
					spec := it.NewCapability
					draft.Capabilities[spec.Name] = config.CapabilityDef{
						Description: spec.Description,
						Readable:    slices.Clone(spec.Readable),
						Writable:    slices.Clone(spec.Writable),
						Deny:        slices.Clone(spec.Deny),
						EnvAllow:    slices.Clone(spec.EnvAllow),
					}
					appendUnique(&ctx.Capabilities, spec.Name)
				}
			case session.ProposalKindMatchRule:
				if it.MatchRule != nil {
					mr := config.MatchRule{
						Path:       it.MatchRule.Path,
						Remote:     it.MatchRule.Remote,
						RemoteName: it.MatchRule.RemoteName,
					}
					if it.MatchRule.Remove {
						ctx.Match = aidectx.RemoveMatchRule(ctx.Match, mr)
					} else {
						exists := false
						for _, existing := range ctx.Match {
							if aidectx.RulesCollide(existing, mr) {
								exists = true
								break
							}
						}
						if !exists {
							ctx.Match = append(ctx.Match, mr)
						}
					}
				}
			case session.ProposalKindDefaultAgent:
				ctx.Agent = val
			}
		}

		draft.Contexts[profileName] = ctx
		return nil
	})
}

// StageSecret stages a copy of value for (store, key). An empty value unstages
// and zeroes any existing entry for (store, key).
func (s *configStage) StageSecret(store, key string, value []byte) error {
	if s.ReadOnly() {
		return fmt.Errorf("config is read-only: %s", s.readOnlyReason)
	}
	if err := validateSecretStoreName(store); err != nil {
		return err
	}
	sk := SecretKey{Store: store, Key: key}
	if len(value) == 0 {
		if prev, ok := s.pendingSecrets[sk]; ok {
			clear(prev)
			delete(s.pendingSecrets, sk)
			s.revision++
			s.recomputeDirty()
		}
		return nil
	}
	if prev, ok := s.pendingSecrets[sk]; ok {
		clear(prev)
	}
	cp := make([]byte, len(value))
	copy(cp, value)
	s.pendingSecrets[sk] = cp
	s.revision++
	s.recomputeDirty()
	return nil
}

// MigrateSecretKey moves (or copies when shared is true) a staged secret when
// a gateway's store:key reference is renamed.
func (s *configStage) MigrateSecretKey(oldStore, oldKey, newStore, newKey string, shared bool) {
	if s.ReadOnly() {
		return
	}
	if validateSecretStoreName(newStore) != nil {
		return
	}
	oldSK := SecretKey{Store: oldStore, Key: oldKey}
	newSK := SecretKey{Store: newStore, Key: newKey}
	if oldSK == newSK {
		return
	}
	val, ok := s.pendingSecrets[oldSK]
	if !ok {
		return
	}
	if prev, exists := s.pendingSecrets[newSK]; exists {
		clear(prev)
	}
	if shared {
		cp := make([]byte, len(val))
		copy(cp, val)
		s.pendingSecrets[newSK] = cp
	} else {
		s.pendingSecrets[newSK] = val
		delete(s.pendingSecrets, oldSK)
	}
	s.revision++
	s.recomputeDirty()
}

// DiscardAll zeroes all pending secrets and resets draftCfg back to baselineCfg.
func (s *configStage) DiscardAll() {
	s.ZeroPendingSecrets()
	s.draftCfg = s.baselineCfg.Clone()
	s.revision++
	s.cachedDirty = false
}

// ResetFromDisk zeroes pending secrets and reloads baseline, draft, canonical
// bytes, fingerprints, and read-only gating from cfg.
func (s *configStage) ResetFromDisk(cfg *config.Config) {
	s.ZeroPendingSecrets()
	s.initFromConfig(cfg)
	s.revision++
}

func (s *configStage) pruneUnreferencedSecrets() {
	if len(s.pendingSecrets) == 0 || s.draftCfg == nil {
		return
	}
	referenced := make(map[SecretKey]bool)
	for _, ctx := range s.draftCfg.Contexts {
		for _, gw := range ctx.Gateways {
			if gw.NoAuth || gw.SwitchSpec() != nil || gw.Store == "" || gw.Key == "" {
				continue
			}
			referenced[SecretKey{Store: gw.Store, Key: gw.Key}] = true
		}
	}
	for sk, val := range s.pendingSecrets {
		if !referenced[sk] {
			clear(val)
			delete(s.pendingSecrets, sk)
		}
	}
}

func (s *configStage) recomputeDirty() {
	if s.ReadOnly() {
		s.cachedDirty = false
		return
	}
	if len(s.pendingSecrets) > 0 {
		s.cachedDirty = true
		return
	}
	draftCanonical, err := config.CanonicalSplit(s.draftCfg)
	if err != nil {
		s.cachedDirty = true
		return
	}
	if len(draftCanonical) != len(s.baselineCanonical) {
		s.cachedDirty = true
		return
	}
	for k, v := range draftCanonical {
		bv, ok := s.baselineCanonical[k]
		if !ok || !bytes.Equal(v, bv) {
			s.cachedDirty = true
			return
		}
	}
	s.cachedDirty = false
}

// Diff produces an entity-grouped summary of all staged changes comparing
// baselineCfg against draftCfg and pendingSecrets. Privilege-widening and
// destructive entries (SeverityWarning) are pinned at the top. Plaintext
// secret values are never included.
func (s *configStage) Diff() []DiffEntry {
	if s.baselineCfg == nil || s.draftCfg == nil {
		return nil
	}
	var entries []DiffEntry

	entries = append(entries, diffCoreConfig(s.baselineCfg, s.draftCfg)...)
	entries = append(entries, diffProfiles(s.baselineCfg, s.draftCfg)...)
	entries = append(entries, diffNamedSandboxes(s.baselineCfg, s.draftCfg)...)
	entries = append(entries, diffCustomCapabilities(s.baselineCfg, s.draftCfg)...)
	entries = append(entries, diffGlobalSecurity(s.baselineCfg, s.draftCfg)...)
	entries = append(entries, diffProvisioning(s.baselineCfg, s.draftCfg)...)
	entries = append(entries, s.diffPendingSecrets()...)

	// Pin SeverityWarning entries at the top while preserving relative order.
	slices.SortStableFunc(entries, func(a, b DiffEntry) int {
		if a.Severity == b.Severity {
			return 0
		}
		if a.Severity == SeverityWarning {
			return -1
		}
		return 1
	})
	return entries
}

func (s *configStage) diffPendingSecrets() []DiffEntry {
	keys := s.PendingSecretKeys()
	if len(keys) == 0 {
		return nil
	}
	out := make([]DiffEntry, 0, len(keys))
	for _, sk := range keys {
		file := fmt.Sprintf("secrets/%s.enc.yaml", sk.Store)
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "secrets/" + sk.Store,
			Summary:  fmt.Sprintf("Update secret: %s [%s] (value hidden)", file, sk.Key),
			Files:    []string{file},
		})
	}
	return out
}

func diffCoreConfig(base, draft *config.Config) []DiffEntry {
	var out []DiffEntry
	if base.DefaultContext != draft.DefaultContext {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "config",
			Summary:  fmt.Sprintf("default_profile: %q -> %q", base.DefaultContext, draft.DefaultContext),
			Files:    []string{"config.yaml"},
		})
	}
	if !reflect.DeepEqual(base.Agents, draft.Agents) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "agents",
			Summary:  "Update agents configuration",
			Files:    []string{"config.yaml"},
		})
	}
	if !reflect.DeepEqual(base.Preferences, draft.Preferences) {
		sev := SeverityNormal
		summary := "Update preferences"
		baseYolo := base.Preferences != nil && base.Preferences.Yolo != nil && *base.Preferences.Yolo
		draftYolo := draft.Preferences != nil && draft.Preferences.Yolo != nil && *draft.Preferences.Yolo
		if !baseYolo && draftYolo {
			sev = SeverityWarning
			summary = "preferences.yolo: true"
		}
		out = append(out, DiffEntry{
			Severity: sev,
			Entity:   "preferences",
			Summary:  summary,
			Files:    []string{"config.yaml"},
		})
	}
	if !reflect.DeepEqual(base.Mux, draft.Mux) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "mux",
			Summary:  "Update multiplexer integration",
			Files:    []string{"config.yaml"},
		})
	}
	if !reflect.DeepEqual(base.Statusline, draft.Statusline) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "statusline",
			Summary:  "Update statusline configuration",
			Files:    []string{"config.yaml"},
		})
	}
	if !reflect.DeepEqual(base.Usage, draft.Usage) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "usage",
			Summary:  "Update usage configuration",
			Files:    []string{"config.yaml"},
		})
	}
	return out
}

func diffProfiles(base, draft *config.Config) []DiffEntry {
	var out []DiffEntry
	mergedCaps := capability.MergedRegistry(capability.FromConfigDefs(draft.Capabilities))
	allNames := unionMapKeys(base.Contexts, draft.Contexts)
	for _, name := range allNames {
		bCtx, inBase := base.Contexts[name]
		dCtx, inDraft := draft.Contexts[name]
		file := fmt.Sprintf("profiles/%s.yaml", name)
		entity := "profiles." + name

		switch {
		case inBase && !inDraft:
			out = append(out, DiffEntry{
				Severity: SeverityWarning,
				Entity:   entity,
				Summary:  fmt.Sprintf("Delete profile %q", name),
				Files:    []string{file},
			})
		case !inBase && inDraft:
			out = append(out, DiffEntry{
				Severity: SeverityNormal,
				Entity:   entity,
				Summary:  fmt.Sprintf("Add profile %q", name),
				Files:    []string{file},
			})
			out = append(out, diffProfileContent(entity, file, config.Context{}, dCtx, mergedCaps, draft.Capabilities, true)...)
		default:
			out = append(out, diffProfileContent(entity, file, bCtx, dCtx, mergedCaps, draft.Capabilities, false)...)
		}
	}
	return out
}

func diffProfileContent(
	entity, file string,
	base, draft config.Context,
	mergedCaps map[string]capability.Capability,
	customCaps map[string]config.CapabilityDef,
	isNew bool,
) []DiffEntry {
	var out []DiffEntry

	// Yolo check
	baseYolo := base.Yolo != nil && *base.Yolo
	draftYolo := draft.Yolo != nil && *draft.Yolo
	if !baseYolo && draftYolo {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  "yolo: true",
			Files:    []string{file},
		})
	} else if !isNew && !boolPtrEqual(base.Yolo, draft.Yolo) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  "Update yolo setting",
			Files:    []string{file},
		})
	}

	// Sandbox ref checks
	out = append(out, diffSandboxRef(entity, file, base.Sandbox, draft.Sandbox, isNew)...)

	// Capabilities checks using canonical capability.IsHighAccess(c, isCustom).
	addedCaps, removedCaps := diffStringSet(base.Capabilities, draft.Capabilities)
	var addedHighPriv, addedNormal []string
	for _, c := range addedCaps {
		capObj, has := mergedCaps[c]
		_, isCustom := customCaps[c]
		if has && capability.IsHighAccess(capObj, isCustom) {
			addedHighPriv = append(addedHighPriv, c)
		} else {
			addedNormal = append(addedNormal, c)
		}
	}
	if len(addedHighPriv) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  fmt.Sprintf("Add high-privilege capabilities: %s", strings.Join(addedHighPriv, ", ")),
			Files:    []string{file},
		})
	}
	if !isNew && len(addedNormal) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  fmt.Sprintf("Add capabilities: %s", strings.Join(addedNormal, ", ")),
			Files:    []string{file},
		})
	}
	if !isNew && len(removedCaps) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  fmt.Sprintf("Remove capabilities: %s", strings.Join(removedCaps, ", ")),
			Files:    []string{file},
		})
	}

	if isNew {
		return out
	}

	// Other non-privilege-widening profile fields
	if base.Agent != draft.Agent {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  fmt.Sprintf("agent: %q -> %q", base.Agent, draft.Agent),
			Files:    []string{file},
		})
	}
	if base.Icon != draft.Icon || base.Secret != draft.Secret || base.Profile != draft.Profile || base.ProfileDir != draft.ProfileDir || !reflect.DeepEqual(base.ConfigDirs, draft.ConfigDirs) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  "Update profile identity/directories",
			Files:    []string{file},
		})
	}
	if !reflect.DeepEqual(base.Match, draft.Match) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  "Update match rules",
			Files:    []string{file},
		})
	}
	if !reflect.DeepEqual(base.Env, draft.Env) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  "Update environment variables",
			Files:    []string{file},
		})
	}
	if !reflect.DeepEqual(base.Gateways, draft.Gateways) || !reflect.DeepEqual(base.GatewayChoice, draft.GatewayChoice) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  "Update gateways",
			Files:    []string{file},
		})
	}
	if !reflect.DeepEqual(base.Credentials, draft.Credentials) || !slices.Equal(base.DefaultCredentials, draft.DefaultCredentials) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  "Update credentials",
			Files:    []string{file},
		})
	}
	if !slices.Equal(base.MCPServers, draft.MCPServers) ||
		!reflect.DeepEqual(base.MCPServersOverride, draft.MCPServersOverride) ||
		!reflect.DeepEqual(base.Plugins, draft.Plugins) ||
		!reflect.DeepEqual(base.Hooks, draft.Hooks) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  "Update provisioning overrides",
			Files:    []string{file},
		})
	}
	return out
}

func isSandboxDisabled(ref *config.SandboxRef) bool {
	if ref == nil {
		return false
	}
	return ref.Disabled || ref.ProfileName == "none"
}

func diffSandboxRef(entity, file string, base, draft *config.SandboxRef, isNew bool) []DiffEntry {
	if reflect.DeepEqual(base, draft) {
		return nil
	}
	var out []DiffEntry

	baseDisabled := isSandboxDisabled(base)
	draftDisabled := isSandboxDisabled(draft)
	if !baseDisabled && draftDisabled {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  "sandbox: disabled",
			Files:    []string{file},
		})
		return out
	}

	var basePol, draftPol *config.SandboxPolicy
	if base != nil {
		basePol = base.Inline
	}
	if draft != nil {
		draftPol = draft.Inline
	}
	if basePol != nil || draftPol != nil {
		out = append(out, diffSandboxPolicy(entity, file, basePol, draftPol, "", isNew)...)
	}

	if !isNew && len(out) == 0 {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  "Update sandbox configuration",
			Files:    []string{file},
		})
	}
	return out
}

func diffSandboxPolicy(entity, file string, base, draft *config.SandboxPolicy, usageSuffix string, isNew bool) []DiffEntry {
	if reflect.DeepEqual(base, draft) {
		return nil
	}
	var b, d config.SandboxPolicy
	if base != nil {
		b = *base
	}
	if draft != nil {
		d = *draft
	}

	annotate := func(msg string) string {
		if usageSuffix != "" {
			return msg + " " + usageSuffix
		}
		return msg
	}

	var out []DiffEntry

	// network: unrestricted
	baseNet := ""
	if b.Network != nil {
		baseNet = b.Network.Mode
	}
	draftNet := ""
	if d.Network != nil {
		draftNet = d.Network.Mode
	}
	if baseNet != "unrestricted" && draftNet == "unrestricted" {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate("network: unrestricted"),
			Files:    []string{file},
		})
	}

	// allow_ports added
	var basePorts, draftPorts []int
	if b.Network != nil {
		basePorts = b.Network.AllowPorts
	}
	if d.Network != nil {
		draftPorts = d.Network.AllowPorts
	}
	if addedPorts := diffIntSetAdded(basePorts, draftPorts); len(addedPorts) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Add allow_ports: %v", addedPorts)),
			Files:    []string{file},
		})
	}

	// allow_subprocess: true (runtime defaults to true when unset)
	baseSub := b.AllowSubprocess == nil || *b.AllowSubprocess
	draftSub := d.AllowSubprocess == nil || *d.AllowSubprocess
	if !baseSub && draftSub {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate("allow_subprocess: true"),
			Files:    []string{file},
		})
	}

	// clean_env weakened from true to false/unset, or tightened to true
	baseClean := b.CleanEnv != nil && *b.CleanEnv
	draftClean := d.CleanEnv != nil && *d.CleanEnv
	if baseClean && !draftClean {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate("clean_env weakened (true -> false/unset)"),
			Files:    []string{file},
		})
	} else if !baseClean && draftClean {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  annotate("clean_env: true (strict)"),
			Files:    []string{file},
		})
	}

	// writable_extra / writable added
	if added, _ := diffStringSet(b.WritableExtra, d.WritableExtra); len(added) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Add writable_extra: %s", strings.Join(added, ", "))),
			Files:    []string{file},
		})
	}
	if added, _ := diffStringSet(b.Writable, d.Writable); len(added) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Add writable: %s", strings.Join(added, ", "))),
			Files:    []string{file},
		})
	}

	// readable_extra / readable added
	if added, _ := diffStringSet(b.ReadableExtra, d.ReadableExtra); len(added) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Add readable_extra: %s", strings.Join(added, ", "))),
			Files:    []string{file},
		})
	}
	if added, _ := diffStringSet(b.Readable, d.Readable); len(added) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Add readable: %s", strings.Join(added, ", "))),
			Files:    []string{file},
		})
	}

	// denied / denied_extra
	for _, spec := range []struct {
		field string
		bList []string
		dList []string
	}{
		{"denied", b.Denied, d.Denied},
		{"denied_extra", b.DeniedExtra, d.DeniedExtra},
	} {
		added, removed := diffStringSet(spec.bList, spec.dList)
		if len(removed) > 0 {
			out = append(out, DiffEntry{
				Severity: SeverityWarning,
				Entity:   entity,
				Summary:  annotate(fmt.Sprintf("Remove %s: %s", spec.field, strings.Join(removed, ", "))),
				Files:    []string{file},
			})
		}
		if len(added) > 0 {
			out = append(out, DiffEntry{
				Severity: SeverityNormal,
				Entity:   entity,
				Summary:  annotate(fmt.Sprintf("Add %s: %s", spec.field, strings.Join(added, ", "))),
				Files:    []string{file},
			})
		}
	}

	// env_allow / env_deny
	addedEnvAllow, removedEnvAllow := diffStringSet(b.EnvAllow, d.EnvAllow)
	var secretEnvAllow, normalEnvAllow []string
	for _, pat := range addedEnvAllow {
		if secretEnvKeyRE.MatchString(pat) {
			secretEnvAllow = append(secretEnvAllow, pat)
		} else {
			normalEnvAllow = append(normalEnvAllow, pat)
		}
	}
	if len(secretEnvAllow) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Allow secret-looking env_allow: %s", strings.Join(secretEnvAllow, ", "))),
			Files:    []string{file},
		})
	}
	if len(normalEnvAllow) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Add env_allow: %s", strings.Join(normalEnvAllow, ", "))),
			Files:    []string{file},
		})
	}
	if len(removedEnvAllow) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Remove env_allow: %s", strings.Join(removedEnvAllow, ", "))),
			Files:    []string{file},
		})
	}

	addedEnvDeny, removedEnvDeny := diffStringSet(b.EnvDeny, d.EnvDeny)
	if len(removedEnvDeny) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Remove env_deny: %s", strings.Join(removedEnvDeny, ", "))),
			Files:    []string{file},
		})
	}
	if len(addedEnvDeny) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Add env_deny: %s", strings.Join(addedEnvDeny, ", "))),
			Files:    []string{file},
		})
	}

	// unguard added
	if added, _ := diffStringSet(b.Unguard, d.Unguard); len(added) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  annotate(fmt.Sprintf("Unguard: %s", strings.Join(added, ", "))),
			Files:    []string{file},
		})
	}

	if !isNew && len(out) == 0 {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  "Update sandbox policy",
			Files:    []string{file},
		})
	}
	return out
}

func diffNamedSandboxes(base, draft *config.Config) []DiffEntry {
	var out []DiffEntry
	names := unionMapKeys(base.Sandboxes, draft.Sandboxes)
	for _, name := range names {
		bPol, inBase := base.Sandboxes[name]
		dPol, inDraft := draft.Sandboxes[name]
		entity := "sandboxes." + name
		file := "sandbox.yaml"
		users := len(sandboxPresetUsers(draft, name))
		usageSuffix := fmt.Sprintf("(used by %d profiles)", users)

		switch {
		case inBase && !inDraft:
			out = append(out, DiffEntry{
				Severity: SeverityNormal,
				Entity:   entity,
				Summary:  fmt.Sprintf("Delete sandbox preset %q", name),
				Files:    []string{file},
			})
		case !inBase && inDraft:
			out = append(out, DiffEntry{
				Severity: SeverityNormal,
				Entity:   entity,
				Summary:  fmt.Sprintf("Add sandbox preset %q", name),
				Files:    []string{file},
			})
			out = append(out, diffSandboxPolicy(entity, file, nil, &dPol, usageSuffix, true)...)
		default:
			out = append(out, diffSandboxPolicy(entity, file, &bPol, &dPol, usageSuffix, false)...)
		}
	}
	return out
}

func diffCustomCapabilities(base, draft *config.Config) []DiffEntry {
	var out []DiffEntry
	names := unionMapKeys(base.Capabilities, draft.Capabilities)
	for _, name := range names {
		bCap, inBase := base.Capabilities[name]
		dCap, inDraft := draft.Capabilities[name]
		entity := "capabilities." + name
		file := "sandbox.yaml"
		users := len(capabilityUsers(draft, name))
		usageSuffix := fmt.Sprintf("(used by %d profiles)", users)

		switch {
		case inBase && !inDraft:
			out = append(out, DiffEntry{
				Severity: SeverityNormal,
				Entity:   entity,
				Summary:  fmt.Sprintf("Delete custom capability %q", name),
				Files:    []string{file},
			})
		case !inBase && inDraft:
			out = append(out, DiffEntry{
				Severity: SeverityNormal,
				Entity:   entity,
				Summary:  fmt.Sprintf("Add custom capability %q", name),
				Files:    []string{file},
			})
			out = append(out, diffCapabilityGrants(entity, file, config.CapabilityDef{}, dCap, usageSuffix, true)...)
		default:
			out = append(out, diffCapabilityGrants(entity, file, bCap, dCap, usageSuffix, false)...)
		}
	}
	return out
}

func diffCapabilityGrants(entity, file string, base, draft config.CapabilityDef, usageSuffix string, isNew bool) []DiffEntry {
	if reflect.DeepEqual(base, draft) {
		return nil
	}
	var out []DiffEntry
	addWarn := func(msg string) {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   entity,
			Summary:  msg + " " + usageSuffix,
			Files:    []string{file},
		})
	}

	if added, _ := diffStringSet(base.Writable, draft.Writable); len(added) > 0 {
		addWarn(fmt.Sprintf("Add writable: %s", strings.Join(added, ", ")))
	}
	if added, _ := diffStringSet(base.Readable, draft.Readable); len(added) > 0 {
		addWarn(fmt.Sprintf("Add readable: %s", strings.Join(added, ", ")))
	}
	if added, _ := diffStringSet(base.EnvAllow, draft.EnvAllow); len(added) > 0 {
		addWarn(fmt.Sprintf("Add env_allow: %s", strings.Join(added, ", ")))
	}
	if added, _ := diffStringSet(base.Allow, draft.Allow); len(added) > 0 {
		addWarn(fmt.Sprintf("Add allow: %s", strings.Join(added, ", ")))
	}
	if added := diffIntSetAdded(base.Ports, draft.Ports); len(added) > 0 {
		addWarn(fmt.Sprintf("Add ports: %v", added))
	}
	if added, _ := diffStringSet(base.Combines, draft.Combines); len(added) > 0 {
		addWarn(fmt.Sprintf("Add combines: %s", strings.Join(added, ", ")))
	}
	if draft.Extends != "" && draft.Extends != base.Extends {
		addWarn(fmt.Sprintf("Set extends: %s", draft.Extends))
	}

	if !isNew && len(out) == 0 {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   entity,
			Summary:  "Update custom capability",
			Files:    []string{file},
		})
	}
	return out
}

func diffGlobalSecurity(base, draft *config.Config) []DiffEntry {
	var out []DiffEntry
	file := "sandbox.yaml"

	addedNA, removedNA := diffStringSet(base.NeverAllow, draft.NeverAllow)
	if len(removedNA) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   "never_allow",
			Summary:  fmt.Sprintf("Remove never_allow: %s", strings.Join(removedNA, ", ")),
			Files:    []string{file},
		})
	}
	if len(addedNA) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "never_allow",
			Summary:  fmt.Sprintf("Add never_allow: %s", strings.Join(addedNA, ", ")),
			Files:    []string{file},
		})
	}

	addedNAE, removedNAE := diffStringSet(base.NeverAllowEnv, draft.NeverAllowEnv)
	if len(removedNAE) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityWarning,
			Entity:   "never_allow_env",
			Summary:  fmt.Sprintf("Remove never_allow_env: %s", strings.Join(removedNAE, ", ")),
			Files:    []string{file},
		})
	}
	if len(addedNAE) > 0 {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "never_allow_env",
			Summary:  fmt.Sprintf("Add never_allow_env: %s", strings.Join(addedNAE, ", ")),
			Files:    []string{file},
		})
	}

	if !slices.Equal(base.ScrubEnv, draft.ScrubEnv) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "scrub_env",
			Summary:  "Update scrub_env",
			Files:    []string{file},
		})
	}
	if !reflect.DeepEqual(base.CustomGuards, draft.CustomGuards) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "custom_guards",
			Summary:  "Update custom guards",
			Files:    []string{file},
		})
	}
	if !reflect.DeepEqual(base.GuardTypes, draft.GuardTypes) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "guard_types",
			Summary:  "Update guard types",
			Files:    []string{file},
		})
	}
	return out
}

func diffProvisioning(base, draft *config.Config) []DiffEntry {
	var out []DiffEntry
	file := "provisioning.yaml"
	if !reflect.DeepEqual(base.Plugins, draft.Plugins) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "plugins",
			Summary:  "Update plugins",
			Files:    []string{file},
		})
	}
	if !reflect.DeepEqual(base.MCPServers, draft.MCPServers) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "mcp_servers",
			Summary:  "Update MCP servers",
			Files:    []string{file},
		})
	}
	if !reflect.DeepEqual(base.Hooks, draft.Hooks) {
		out = append(out, DiffEntry{
			Severity: SeverityNormal,
			Entity:   "hooks",
			Summary:  "Update hooks",
			Files:    []string{file},
		})
	}
	return out
}

// Validate runs all non-mutating pre-commit validation checks against draftCfg
// and pendingSecrets, returning all discovered ValidationErrors attributed to
// their entity and field.
func (s *configStage) Validate(deps StageValidateDeps) []ValidationError {
	if s.ReadOnly() {
		return []ValidationError{{Entity: "config", Message: s.readOnlyReason}}
	}
	if s.draftCfg == nil {
		return []ValidationError{{Entity: "config", Message: "configuration is not loaded"}}
	}

	var errs []ValidationError

	// 1. Structural write validation (never mutates draftCfg).
	if err := config.ValidateForWrite(s.draftCfg, deps.HomeDir); err != nil {
		errs = append(errs, ValidationError{
			Entity:  "config",
			Message: err.Error(),
		})
	}

	// 2. Non-empty default_profile pointing at an existing profile.
	defProf := strings.TrimSpace(s.draftCfg.DefaultContext)
	if defProf == "" {
		errs = append(errs, ValidationError{
			Entity:  "config",
			Field:   "default_profile",
			Message: "default_profile must not be empty",
		})
	} else if len(s.draftCfg.Contexts) > 0 {
		if _, ok := s.draftCfg.Contexts[defProf]; !ok {
			errs = append(errs, ValidationError{
				Entity:  "config",
				Field:   "default_profile",
				Message: fmt.Sprintf("default_profile %q does not match any defined profile", defProf),
			})
		}
	}

	// 3. Control-plane path checks on all custom capabilities and sandbox paths.
	cfgDir := deps.ConfigDir
	if cfgDir == "" {
		cfgDir = s.configDir
	}
	pathVars := session.PathVars{
		Home:        deps.HomeDir,
		ConfigDir:   cfgDir,
		ProjectRoot: deps.ProjectRoot,
	}
	errs = append(errs, validateControlPlanePaths(s.draftCfg, pathVars)...)
	errs = append(errs, validateFolderDollarHomePaths(s.draftCfg)...)

	// 4. Merged non-retired capability registry, custom cap refs & cycle detection.
	errs = append(errs, validateCapabilities(s.draftCfg, deps.BuiltinCaps, pathVars)...)

	// 5. Named sandbox presets & per-profile sandbox refs.
	errs = append(errs, validateSandboxes(s.draftCfg)...)

	// 6. Gateway URLs, gateway_choice, and non-loopback no_auth checks.
	errs = append(errs, validateProfileGateways(s.draftCfg)...)

	// 7. Secret pre-flight for all staged secrets.
	errs = append(errs, s.validatePendingSecrets(deps, cfgDir)...)

	return errs
}

func validateControlPlanePaths(cfg *config.Config, vars session.PathVars) []ValidationError {
	var errs []ValidationError
	checker := session.NewControlPlaneChecker(vars)

	checkList := func(entity, field string, paths []string, write bool) {
		for _, p := range paths {
			if err := checker.Check(p, write); err != nil {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   field,
					Message: err.Error(),
				})
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(cfg.Capabilities)) {
		def := cfg.Capabilities[name]
		entity := "capabilities." + name
		checkList(entity, "readable", def.Readable, false)
		checkList(entity, "writable", def.Writable, true)
	}

	for _, name := range slices.Sorted(maps.Keys(cfg.Sandboxes)) {
		sp := cfg.Sandboxes[name]
		entity := "sandboxes." + name
		checkList(entity, "readable", sp.Readable, false)
		checkList(entity, "readable_extra", sp.ReadableExtra, false)
		checkList(entity, "writable", sp.Writable, true)
		checkList(entity, "writable_extra", sp.WritableExtra, true)
	}

	for _, name := range slices.Sorted(maps.Keys(cfg.Contexts)) {
		ctx := cfg.Contexts[name]
		if ctx.Sandbox == nil || ctx.Sandbox.Inline == nil {
			continue
		}
		sp := ctx.Sandbox.Inline
		entity := "profiles." + name
		checkList(entity, "sandbox.readable", sp.Readable, false)
		checkList(entity, "sandbox.readable_extra", sp.ReadableExtra, false)
		checkList(entity, "sandbox.writable", sp.Writable, true)
		checkList(entity, "sandbox.writable_extra", sp.WritableExtra, true)
	}

	return errs
}

func hasUnexpandedDollarHome(p string) bool {
	return normalizeDollarHomePrefix(p) != strings.TrimSpace(p)
}

func validateFolderDollarHomePaths(cfg *config.Config) []ValidationError {
	var errs []ValidationError
	checkList := func(entity, field string, paths []string) {
		for _, p := range paths {
			if hasUnexpandedDollarHome(p) {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   field,
					Message: fmt.Sprintf("path %q uses unexpanded $HOME — use ~/... instead", p),
				})
			}
		}
	}
	checkSandbox := func(entity, prefix string, sp *config.SandboxPolicy) {
		if sp == nil {
			return
		}
		checkList(entity, prefix+"readable", sp.Readable)
		checkList(entity, prefix+"readable_extra", sp.ReadableExtra)
		checkList(entity, prefix+"writable", sp.Writable)
		checkList(entity, prefix+"writable_extra", sp.WritableExtra)
		checkList(entity, prefix+"denied", sp.Denied)
		checkList(entity, prefix+"denied_extra", sp.DeniedExtra)
	}

	checkList("never_allow", "never_allow", cfg.NeverAllow)
	for _, name := range slices.Sorted(maps.Keys(cfg.Sandboxes)) {
		sp := cfg.Sandboxes[name]
		checkSandbox("sandboxes."+name, "", &sp)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Contexts)) {
		ctx := cfg.Contexts[name]
		if ctx.Sandbox != nil && ctx.Sandbox.Inline != nil {
			checkSandbox("profiles."+name, "sandbox.", ctx.Sandbox.Inline)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Capabilities)) {
		def := cfg.Capabilities[name]
		entity := "capabilities." + name
		checkList(entity, "readable", def.Readable)
		checkList(entity, "writable", def.Writable)
		checkList(entity, "deny", def.Deny)
	}
	return errs
}

func hasMidPathDoubleStar(p string) bool {
	return sandbox.HasMidPathDoubleStar(p)
}

func normalizeNeverAllowPaths(neverAllow []string) []string {
	if len(neverAllow) == 0 {
		return nil
	}
	normalized := make([]string, 0, len(neverAllow))
	for _, na := range neverAllow {
		if base, ok := seatbelt.SplitSubtreePath(na); ok {
			normalized = append(normalized, base)
		} else {
			normalized = append(normalized, na)
		}
	}
	return normalized
}

func matchesNeverAllowPath(p string, normalizedNeverAllow []string, vars session.PathVars) bool {
	if len(normalizedNeverAllow) == 0 || strings.TrimSpace(p) == "" {
		return false
	}
	target := strings.TrimSpace(p)
	if base, ok := seatbelt.SplitSubtreePath(target); ok {
		target = base
	}
	return session.MatchesNeverAllowWithVars(target, normalizedNeverAllow, vars)
}

func validateCustomCapabilityPath(p string, write, checkControlPlane bool, normalizedNeverAllow []string, vars session.PathVars) error {
	if hasMidPathDoubleStar(p) {
		return fmt.Errorf("unsupported mid-path ** glob in %q (only trailing /** or single-segment * are supported)", p)
	}
	if matchesNeverAllowPath(p, normalizedNeverAllow, vars) {
		return fmt.Errorf("path %q is blocked by never_allow", p)
	}
	if checkControlPlane {
		if err := session.CheckControlPlanePath(p, write, vars); err != nil {
			return err
		}
	}
	return nil
}

func validateCapabilities(cfg *config.Config, builtinCaps map[string]capability.Capability, vars session.PathVars) []ValidationError {
	if builtinCaps == nil {
		builtinCaps = capability.Builtins()
	}

	retired := make(map[string]bool)
	registry := make(map[string]capability.Capability, len(builtinCaps)+len(cfg.Capabilities))
	for name, c := range builtinCaps {
		if c.IsRetired() {
			retired[name] = true
			continue
		}
		registry[name] = c
	}
	for name, c := range capability.FromConfigDefs(cfg.Capabilities) {
		registry[name] = c
	}

	var errs []ValidationError
	normalizedNeverAllow := normalizeNeverAllowPaths(cfg.NeverAllow)

	for _, name := range slices.Sorted(maps.Keys(cfg.Capabilities)) {
		def := cfg.Capabilities[name]
		entity := "capabilities." + name
		for _, pl := range []struct {
			field           string
			paths           []string
			checkNeverAllow bool
		}{
			{"readable", def.Readable, true},
			{"writable", def.Writable, true},
			{"deny", def.Deny, false},
		} {
			var na []string
			if pl.checkNeverAllow {
				na = normalizedNeverAllow
			}
			for _, p := range pl.paths {
				if err := validateCustomCapabilityPath(p, false, false, na, vars); err != nil {
					errs = append(errs, ValidationError{
						Entity:  entity,
						Field:   pl.field,
						Message: err.Error(),
					})
				}
			}
		}
		errs = append(errs, validateEnvAllowPatterns(entity, "env_allow", def.EnvAllow, cfg.NeverAllowEnv)...)

		if def.Extends != "" && len(def.Combines) > 0 {
			errs = append(errs, ValidationError{
				Entity:  entity,
				Field:   "extends",
				Message: "extends and combines are mutually exclusive",
			})
			continue
		}

		refErr := false
		if def.Extends != "" {
			if retired[def.Extends] {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "extends",
					Message: fmt.Sprintf("capability %q is retired and cannot be extended", def.Extends),
				})
				refErr = true
			} else if _, ok := registry[def.Extends]; !ok {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "extends",
					Message: fmt.Sprintf("unknown capability %q", def.Extends),
				})
				refErr = true
			}
		}
		for _, comb := range def.Combines {
			if retired[comb] {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "combines",
					Message: fmt.Sprintf("capability %q is retired and cannot be combined", comb),
				})
				refErr = true
			} else if _, ok := registry[comb]; !ok {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "combines",
					Message: fmt.Sprintf("unknown capability %q", comb),
				})
				refErr = true
			}
		}

		if !refErr {
			if _, err := capability.ResolveOne(name, registry); err != nil {
				field := "extends"
				if len(def.Combines) > 0 {
					field = "combines"
				}
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   field,
					Message: err.Error(),
				})
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(cfg.Contexts)) {
		ctx := cfg.Contexts[name]
		entity := "profiles." + name
		for _, capName := range ctx.Capabilities {
			if retired[capName] {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "capabilities",
					Message: fmt.Sprintf("capability %q is retired and should be removed", capName),
				})
			} else if _, ok := registry[capName]; !ok {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "capabilities",
					Message: fmt.Sprintf("unknown capability %q", capName),
				})
			}
		}
	}

	return errs
}

func validateSandboxes(cfg *config.Config) []ValidationError {
	var errs []ValidationError

	for _, name := range slices.Sorted(maps.Keys(cfg.Sandboxes)) {
		sp := cfg.Sandboxes[name]
		entity := "sandboxes." + name
		if err := sandbox.ValidateSandboxConfig(&sp); err != nil {
			errs = append(errs, ValidationError{
				Entity:  entity,
				Field:   "sandbox",
				Message: err.Error(),
			})
		}
		errs = append(errs, validateEnvAllowPatterns(entity, "env_allow", sp.EnvAllow, cfg.NeverAllowEnv)...)
	}

	for _, name := range slices.Sorted(maps.Keys(cfg.Contexts)) {
		ctx := cfg.Contexts[name]
		if ctx.Sandbox == nil {
			continue
		}
		entity := "profiles." + name
		if err := sandbox.ValidateSandboxRef(ctx.Sandbox, cfg.Sandboxes); err != nil {
			errs = append(errs, ValidationError{
				Entity:  entity,
				Field:   "sandbox",
				Message: err.Error(),
			})
		}
		if ctx.Sandbox.Inline != nil {
			errs = append(errs, validateEnvAllowPatterns(entity, "sandbox.env_allow", ctx.Sandbox.Inline.EnvAllow, cfg.NeverAllowEnv)...)
		}
	}

	return errs
}

// validateEnvAllowPattern validates a single env_allow pattern against syntax,
// pinned credentials/redirects, never_allow_env, and optional scrub_env.
func validateEnvAllowPattern(pat string, neverAllowEnv, scrubEnv []string) error {
	trimmed := strings.TrimSpace(pat)
	if !envscrub.IsValidEnvPattern(trimmed) {
		return fmt.Errorf("invalid env_allow pattern %q (expected NAME or PREFIX_*)", trimmed)
	}
	if envscrub.MatchesPinnedPattern(trimmed) {
		return fmt.Errorf("%q is a protected aide/provider credential key (configure via AI Providers & Keys)", trimmed)
	}
	for _, neverPat := range neverAllowEnv {
		if envscrub.PatternsOverlap(trimmed, neverPat) {
			return fmt.Errorf("env_allow %q conflicts with Always Blocked variable %q", trimmed, neverPat)
		}
	}
	for _, scrubPat := range scrubEnv {
		if envscrub.PatternsOverlap(trimmed, scrubPat) {
			return fmt.Errorf("env_allow %q conflicts with always-scrubbed variable %q", trimmed, scrubPat)
		}
	}
	return nil
}

func validateEnvAllowPatterns(entity, field string, patterns, neverAllowEnv []string) []ValidationError {
	var errs []ValidationError
	for _, pat := range patterns {
		if err := validateEnvAllowPattern(pat, neverAllowEnv, nil); err != nil {
			errs = append(errs, ValidationError{
				Entity:  entity,
				Field:   field,
				Message: err.Error(),
			})
		}
	}
	return errs
}

func validateProfileGateways(cfg *config.Config) []ValidationError {
	var errs []ValidationError

	for _, profName := range slices.Sorted(maps.Keys(cfg.Contexts)) {
		ctx := cfg.Contexts[profName]
		entity := "profiles." + profName

		if err := config.ValidateGateways(entity, ctx, cfg.NeverAllowEnv); err != nil {
			errs = append(errs, ValidationError{
				Entity:  entity,
				Field:   "gateways",
				Message: err.Error(),
			})
		}

		for _, gwName := range slices.Sorted(maps.Keys(ctx.Gateways)) {
			gw := ctx.Gateways[gwName]
			if gw.NoAuth && !gw.IsLoopback() && gw.SwitchSpec() == nil {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "gateways." + gwName,
					Message: fmt.Sprintf("gateway %q: no_auth is only allowed for loopback endpoints (localhost, 127.0.0.1, ::1)", gwName),
				})
			} else if err := config.ValidateGatewayTarget(gwName, gw); err != nil {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "gateways." + gwName,
					Message: err.Error(),
				})
			}
		}

		for _, harnessName := range slices.Sorted(maps.Keys(ctx.GatewayChoice)) {
			choice := ctx.GatewayChoice[harnessName]
			if choice == "" || choice == "none" {
				continue
			}
			gw, ok := ctx.Gateways[choice]
			if !ok {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "gateway_choice." + harnessName,
					Message: fmt.Sprintf("gateway_choice references unknown gateway %q", choice),
				})
				continue
			}
			if !slices.Contains(gw.EffectiveHarnesses(), harnessName) {
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "gateway_choice." + harnessName,
					Message: fmt.Sprintf("gateway_choice %q does not support harness %q", choice, harnessName),
				})
			}
		}
	}

	return errs
}

func (s *configStage) validatePendingSecrets(deps StageValidateDeps, cfgDir string) []ValidationError {
	if len(s.pendingSecrets) == 0 {
		return nil
	}

	stores := make(map[string]bool)
	for sk := range s.pendingSecrets {
		stores[sk.Store] = true
	}

	storeExists := deps.StoreExists
	if storeExists == nil {
		storeExists = func(path string) bool {
			_, err := os.Stat(path)
			return err == nil
		}
	}
	discoverAgeKey := deps.DiscoverAgeKey
	if discoverAgeKey == nil {
		discoverAgeKey = secrets.DiscoverAgeKey
	}
	discoverRecipients := deps.DiscoverRecipients
	if discoverRecipients == nil {
		discoverRecipients = discoverAllRecipients
	}

	var (
		checkedAgeKey bool
		ageID         *secrets.AgeIdentity
		ageKeyErr     error

		checkedRecs bool
		recipients  []secrets.AgeRecipient
		recsErr     error
	)

	var errs []ValidationError
	for _, store := range slices.Sorted(maps.Keys(stores)) {
		entity := "secrets." + store
		storePath, err := safeSecretStorePath(cfgDir, store)
		if err != nil {
			errs = append(errs, ValidationError{
				Entity:  entity,
				Field:   "store",
				Message: err.Error(),
			})
			continue
		}
		if storeExists(storePath) {
			if !checkedAgeKey {
				ageID, ageKeyErr = discoverAgeKey()
				checkedAgeKey = true
			}
			if ageKeyErr != nil || ageID == nil {
				detail := "no usable age identity found"
				if ageKeyErr != nil {
					detail = ageKeyErr.Error()
				}
				errs = append(errs, ValidationError{
					Entity:  entity,
					Field:   "age_key",
					Message: fmt.Sprintf("cannot decrypt existing store secrets/%s.enc.yaml (%s); initialize keys via First-Run Setup or run: aide secrets create %s --age-key <age1...>", store, detail, store),
				})
			}
			continue
		}

		// New store requires exactly one unambiguous age1... recipient.
		if !checkedRecs {
			recipients, recsErr = discoverRecipients()
			checkedRecs = true
		}
		if recsErr != nil {
			errs = append(errs, ValidationError{
				Entity:  entity,
				Field:   "recipients",
				Message: fmt.Sprintf("failed to discover age recipients for new store secrets/%s.enc.yaml: %v", store, recsErr),
			})
			continue
		}
		switch len(recipients) {
		case 0:
			errs = append(errs, ValidationError{
				Entity:  entity,
				Field:   "recipients",
				Message: fmt.Sprintf("no age recipients found for new store secrets/%s.enc.yaml; initialize keys via First-Run Setup, add '# public key: age1...' to keys.txt, or run: aide secrets create %s --age-key <age1...>", store, store),
			})
		case 1:
			// Exactly one unambiguous recipient — valid.
		default:
			pubKeys := make([]string, len(recipients))
			for i, r := range recipients {
				pubKeys[i] = r.PublicKey
			}
			errs = append(errs, ValidationError{
				Entity:  entity,
				Field:   "recipients",
				Message: fmt.Sprintf("multiple age recipients found (%s); create secrets/%s.enc.yaml explicitly with: aide secrets create %s --age-key <age1...>", strings.Join(pubKeys, ", "), store, store),
			})
		}
	}

	return errs
}

func combineRecipients(
	discoverRecips func() ([]secrets.AgeRecipient, error),
	discoverYK func() ([]string, error),
) ([]secrets.AgeRecipient, error) {
	if discoverRecips == nil {
		discoverRecips = secrets.DiscoverRecipients
	}
	if discoverYK == nil {
		discoverYK = secrets.DiscoverYubiKeyRecipients
	}
	recips, err := discoverRecips()
	if ykRecs, ykErr := discoverYK(); ykErr == nil && len(ykRecs) > 0 {
		seen := make(map[string]bool, len(recips))
		for _, r := range recips {
			seen[r.PublicKey] = true
		}
		for _, pk := range ykRecs {
			if !seen[pk] {
				seen[pk] = true
				recips = append(recips, secrets.AgeRecipient{
					PublicKey: pk,
					Source:    "yubikey",
					Label:     "YubiKey",
				})
			}
		}
	}
	return recips, err
}

func discoverAllRecipients() ([]secrets.AgeRecipient, error) {
	return combineRecipients(secrets.DiscoverRecipients, secrets.DiscoverYubiKeyRecipients)
}

func effectiveDiscoverRecipients(deps Deps) func() ([]secrets.AgeRecipient, error) {
	if deps.DiscoverRecipients == nil && deps.DiscoverYubiKey == nil {
		return nil
	}
	if deps.DiscoverYubiKey != nil {
		return func() ([]secrets.AgeRecipient, error) {
			return combineRecipients(deps.DiscoverRecipients, deps.DiscoverYubiKey)
		}
	}
	return deps.DiscoverRecipients
}

func unionMapKeys[V any](a, b map[string]V) []string {
	seen := make(map[string]bool, len(a)+len(b))
	for k := range a {
		seen[k] = true
	}
	for k := range b {
		seen[k] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

func diffStringSet(base, draft []string) (added, removed []string) {
	baseSet := make(map[string]bool, len(base))
	for _, s := range base {
		baseSet[s] = true
	}
	draftSet := make(map[string]bool, len(draft))
	for _, s := range draft {
		draftSet[s] = true
	}
	for _, s := range draft {
		if !baseSet[s] {
			added = append(added, s)
			baseSet[s] = true // dedup
		}
	}
	for _, s := range base {
		if !draftSet[s] {
			removed = append(removed, s)
			draftSet[s] = true // dedup
		}
	}
	return added, removed
}

func diffIntSetAdded(base, draft []int) []int {
	baseSet := make(map[int]bool, len(base))
	for _, p := range base {
		baseSet[p] = true
	}
	var added []int
	for _, p := range draft {
		if !baseSet[p] {
			added = append(added, p)
			baseSet[p] = true
		}
	}
	return added
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}
