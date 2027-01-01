// Shared capability resolution for sandbox policy building.
//
// Extracts the capability → sandbox merge logic that was previously
// inline in launcher.Launch() so that CLI commands (sandbox test,
// sandbox show, sandbox guards) produce the same effective policy
// as the actual agent launch path.

package sandbox

import (
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"slices"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/consent"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/pathguard"
	"github.com/jskswamy/aide/internal/provision/skillshare"
	"github.com/jskswamy/aide/internal/rtk"
)

// ApplyOverrides merges external overrides (from capabilities or other
// sources) into a SandboxPolicy. A nil *cfg is replaced with an empty
// policy. The policy is mutated in place.
func ApplyOverrides(cfg **config.SandboxPolicy, overrides config.SandboxOverrides) {
	if *cfg == nil {
		*cfg = &config.SandboxPolicy{}
	}
	(*cfg).Unguard = append((*cfg).Unguard, overrides.Unguard...)
	(*cfg).ReadableExtra = append((*cfg).ReadableExtra, overrides.ReadableExtra...)
	(*cfg).WritableExtra = append((*cfg).WritableExtra, overrides.WritableExtra...)
	(*cfg).DeniedExtra = append((*cfg).DeniedExtra, overrides.DeniedExtra...)
	(*cfg).GuardsExtra = append((*cfg).GuardsExtra, overrides.EnableGuard...)
	(*cfg).Allow = append((*cfg).Allow, overrides.Allow...)
	(*cfg).SSHPorts = append((*cfg).SSHPorts, overrides.SSHPorts...)
	(*cfg).AllowedMultiplexers = fsutil.Dedup(append((*cfg).AllowedMultiplexers, overrides.AllowedMultiplexers...))
	if overrides.NetworkMode != "" {
		if (*cfg).Network == nil {
			(*cfg).Network = &config.NetworkPolicy{Mode: overrides.NetworkMode}
		} else if (*cfg).Network.Mode == "" {
			// Explicit profile/preset Network.Mode takes precedence over capability NetworkMode.
			(*cfg).Network.Mode = overrides.NetworkMode
		}
	}
}

// MergeCapNames combines context capabilities with --with flags and
// removes --without flags, returning the final list of capability names.
func MergeCapNames(contextCaps, withCaps, withoutCaps []string) []string {
	capNames := make([]string, len(contextCaps))
	copy(capNames, contextCaps)
	capNames = append(capNames, withCaps...)

	if len(withoutCaps) > 0 {
		blocked := make(map[string]bool, len(withoutCaps))
		for _, c := range withoutCaps {
			blocked[c] = true
		}
		var filtered []string
		for _, c := range capNames {
			if !blocked[c] {
				filtered = append(filtered, c)
			}
		}
		capNames = filtered
	}
	return capNames
}

// VariantSelectionOptions carries everything the variant-aware
// resolver needs beyond the plain (capNames, cfg) pair. Zero value
// is valid — it disables detection and consent, and produces the
// same result as the plain ResolveCapabilities.
type VariantSelectionOptions struct {
	ProjectRoot  string
	FS           fs.FS               // propagates into SelectInput.FS; nil falls back to os.DirFS(ProjectRoot)
	CLIOverrides map[string][]string // from --variant flag
	YAMLPins     map[string][]string // from .aide.yaml capability_variants
	Consent      *consent.Store
	Prompter     capability.Prompter
	Interactive  bool
	AutoYes      bool
	EnvLookup    func(string) string // optional session env lookup (nil falls back to os.Getenv)
}

// ResolveCapabilitiesWithVariants resolves capNames, then for each
// capability that declares Variants runs capability.SelectVariants,
// merges the chosen variants' paths onto the resolved capability, and
// returns the resulting SandboxOverrides.
func ResolveCapabilitiesWithVariants(capNames []string, cfg *config.Config, opts VariantSelectionOptions) (*capability.Set, config.SandboxOverrides, map[string]capability.Provenance, error) {
	if len(capNames) == 0 {
		return nil, config.SandboxOverrides{}, nil, nil
	}
	userDefined := capability.FromConfigDefs(cfg.Capabilities)
	registry := capability.MergedRegistry(userDefined)
	capSet, err := capability.ResolveAll(capNames, registry, cfg.NeverAllow, cfg.NeverAllowEnv)
	if err != nil {
		return nil, config.SandboxOverrides{}, nil, err
	}

	AddDynamicPathsWithEnv(capSet.Capabilities, cfg, opts.EnvLookup)

	provenance := make(map[string]capability.Provenance)
	// For each resolved capability, if its defining built-in (or user
	// def) has Variants, run selection and replace the resolved entry
	// with the variant-merged version.
	for i := range capSet.Capabilities {
		rc := &capSet.Capabilities[i]
		def, ok := registry[rc.Name]
		if !ok || len(def.Variants) == 0 {
			continue
		}
		selected, prov, selErr := capability.SelectVariants(capability.SelectInput{
			Capability:  def,
			ProjectRoot: opts.ProjectRoot,
			FS:          opts.FS,
			Overrides:   opts.CLIOverrides[rc.Name],
			YAMLPins:    opts.YAMLPins[rc.Name],
			Consent:     opts.Consent,
			Prompter:    opts.Prompter,
			Interactive: opts.Interactive,
			AutoYes:     opts.AutoYes,
		})
		if selErr != nil {
			return nil, config.SandboxOverrides{}, nil, fmt.Errorf("selecting variants for %q: %w", rc.Name, selErr)
		}
		provenance[rc.Name] = prov
		merged := capability.MergeSelectedVariants(rc, selected)
		capSet.Capabilities[i] = *merged
	}
	return capSet, capSet.ToSandboxOverrides(), provenance, nil
}

// AddDynamicPaths fills in runtime-computed paths and rules for every
// capability in caps that is or extends a dynamic built-in ("skillshare",
// "rtk", "terminal-browser", "tangled", or a known multiplexer), reading
// overrides from os.Getenv.
func AddDynamicPaths(caps []capability.ResolvedCapability, cfg *config.Config) {
	// Inspection commands have no session profile; an AIDE_PROFILE
	// inherited from the aide session running them is not theirs.
	AddDynamicPathsWithEnv(caps, cfg, func(k string) string {
		if k == "AIDE_PROFILE" {
			return ""
		}
		return os.Getenv(k)
	})
}

// AddDynamicPathsWithEnv is like AddDynamicPaths but reads environment
// variables via getenv (falling back to os.Getenv when nil), so callers with
// profile-resolved session env (such as launcher.Launch) grant the exact
// directories the agent process will see.
func AddDynamicPathsWithEnv(caps []capability.ResolvedCapability, cfg *config.Config, getenv func(string) string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	for i := range caps {
		rc := &caps[i]
		if slices.Contains(rc.Sources, "skillshare") {
			rc.Readable = fsutil.Dedup(append(rc.Readable, skillshare.ReadableDirs(cfg, home, getenv)...))
		}
		if slices.Contains(rc.Sources, "rtk") {
			// A dir that fails the check gets no grant (and the launcher
			// sets no rtk env for it), so a link never widens access.
			if dir := rtk.ProfileDir(home, runtime.GOOS, getenv("AIDE_PROFILE")); dir != "" && rtk.CheckProfileDir(home, runtime.GOOS, dir) == nil {
				rc.Writable = fsutil.Dedup(append(rc.Writable, dir))
			}
		}
		if slices.Contains(rc.Sources, "terminal-browser") {
			g := resolveTerminalBrowserGrants(cfg, home, getenv, runtime.GOOS)
			rc.Readable = fsutil.Dedup(append(rc.Readable, g.Readable...))
			rc.Writable = fsutil.Dedup(append(rc.Writable, g.Writable...))
			rc.Allow = fsutil.Dedup(append(rc.Allow, g.Allow...))
		}
		if slices.Contains(rc.Sources, "tangled") {
			g := resolveTangledGrants(cfg, home, getenv, runtime.GOOS)
			rc.Readable = fsutil.Dedup(append(rc.Readable, g.Readable...))
			rc.Writable = fsutil.Dedup(append(rc.Writable, g.Writable...))
		}
		for _, mux := range knownMultiplexers {
			if slices.Contains(rc.Sources, mux) {
				rc.AllowedMultiplexers = fsutil.Dedup(append(rc.AllowedMultiplexers, mux))
				g := resolveMultiplexerGrants(mux, cfg, home, getenv, runtime.GOOS)
				rc.Writable = fsutil.Dedup(append(rc.Writable, g.Writable...))
				rc.Allow = fsutil.Dedup(append(rc.Allow, g.Allow...))
			}
		}
	}
}

// ResolveCapabilities is a backward-compatible wrapper that runs the
// variant-aware resolver with zero options (no detection, no consent).
// Retained so existing callers that do not yet handle variants keep
// working unchanged.
func ResolveCapabilities(capNames []string, cfg *config.Config) (*capability.Set, config.SandboxOverrides, error) {
	set, overrides, _, err := ResolveCapabilitiesWithVariants(capNames, cfg, VariantSelectionOptions{})
	return set, overrides, err
}

// appendUnique appends non-empty items not already present in *dst.
func appendUnique(dst *[]string, items ...string) {
	for _, p := range items {
		if p != "" && !slices.Contains(*dst, p) {
			*dst = append(*dst, p)
		}
	}
}

// allSeatbeltSafe reports whether every path in paths is safe for macOS
// Seatbelt S-expression interpolation (always true on non-darwin OSes).
func allSeatbeltSafe(paths []string, goos string) bool {
	if goos != "darwin" {
		return true
	}
	for _, p := range paths {
		if !pathguard.SafeSeatbeltPath(p) {
			return false
		}
	}
	return true
}
