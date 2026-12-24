package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// PathTemplateVars returns the template variables available for sandbox path
// templates ({{ .project_root }}, {{ .runtime_dir }}, {{ .home }},
// {{ .config_dir }}). Empty values are omitted so missingkey=error rejects
// templates that reference an unresolved path instead of expanding to "/...".
func PathTemplateVars(homeDir, projectRoot, runtimeDir string) map[string]string {
	vars := make(map[string]string, 4)
	if projectRoot != "" {
		vars["project_root"] = projectRoot
	}
	if runtimeDir != "" {
		vars["runtime_dir"] = runtimeDir
	}
	if homeDir != "" {
		vars["home"] = homeDir
	}
	if cfgBase := fsutil.XDG(os.Getenv("XDG_CONFIG_HOME"), homeDir, ".config"); cfgBase != "" {
		vars["config_dir"] = filepath.Join(cfgBase, "aide")
	}
	return vars
}
// PolicyFromConfig builds a sandbox.Policy from a SandboxPolicy config and
// the default policy. User-specified fields override defaults;
// unspecified fields use defaults.
//
// Guard resolution logic:
//   - No guards/guards_extra -> use default (always + default)
//   - guards: set -> always guards + listed guards (replaces default set)
//   - guards_extra: set -> default + extra
//   - Both set -> warn, ignore guards_extra
//   - Expand meta-guards (cloud -> 5 providers)
//   - Unguard: remove listed guards. Cannot unguard "always" type -> error
//   - Unknown guard name -> error
//
// Callers must resolve SandboxRef to SandboxPolicy before calling this function.
// A disabled sandbox (sandbox: false) should not reach this function -- the
// caller should skip sandbox entirely.
func PolicyFromConfig(
	cfg *config.SandboxPolicy,
	p Paths,
) (*Policy, []string, error) {
	return policyFromConfig(cfg, p, newGuardCatalog(true, nil), nil, true)
}

// PolicyFromConfigWithCustomGuards builds a sandbox.Policy using built-in
// guards plus customDefs without reading from or mutating the process-global
// custom guard registry. customDefs is treated as the complete custom-guard
// set (nil or empty means no custom guards).
func PolicyFromConfigWithCustomGuards(
	cfg *config.SandboxPolicy,
	p Paths,
	customDefs map[string]guards.CustomGuardConfig,
) (*Policy, []string, error) {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(customDefs)) {
		if err := guards.ValidateCustomGuard(name, customDefs[name]).Err(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, nil, fmt.Errorf("custom_guards: %w", err)
	}
	return policyFromConfig(cfg, p, newGuardCatalog(false, customDefs), customDefs, false)
}

func policyFromConfig(
	cfg *config.SandboxPolicy,
	p Paths,
	catalog guardCatalog,
	customDefs map[string]guards.CustomGuardConfig,
	useGlobal bool,
) (*Policy, []string, error) {
	defaults := DefaultPolicy(p, p.Env)
	if !useGlobal {
		defaults.Guards = catalog.defaultNames()
		defaults.CustomGuards = maps.Clone(customDefs)
	}

	if cfg == nil {
		return &defaults, nil, nil
	}

	var warnings []string

	templateVars := PathTemplateVars(p.HomeDir, p.ProjectRoot, p.RuntimeDir)

	policy := defaults // copy

	// --- Guard resolution ---
	resolvedGuards, guardWarnings, err := resolveGuardsWithCatalog(cfg, catalog)
	if err != nil {
		return nil, nil, err
	}
	warnings = append(warnings, guardWarnings...)
	if resolvedGuards != nil {
		policy.Guards = resolvedGuards
	}

	// --- ExtraDenied from denied + denied_extra ---
	if len(cfg.Denied) > 0 {
		d, err := ResolvePaths(cfg.Denied, templateVars)
		if err != nil {
			return nil, nil, err
		}
		policy.ExtraDenied = validateAndFilterPaths(d, &warnings)
	}
	if len(cfg.DeniedExtra) > 0 {
		extra, err := ResolvePaths(cfg.DeniedExtra, templateVars)
		if err != nil {
			return nil, nil, err
		}
		policy.ExtraDenied = fsutil.Dedup(append(policy.ExtraDenied, validateAndFilterPaths(extra, &warnings)...))
	}

	// --- ExtraWritable from writable + writable_extra ---
	if len(cfg.Writable) > 0 {
		w, err := ResolvePaths(cfg.Writable, templateVars)
		if err != nil {
			return nil, nil, err
		}
		policy.ExtraWritable = validateAndFilterPaths(w, &warnings)
		warnOnGuardOptOutGlobs(policy.ExtraWritable, "writable", &warnings)
	}
	if len(cfg.WritableExtra) > 0 {
		extra, err := ResolvePaths(cfg.WritableExtra, templateVars)
		if err != nil {
			return nil, nil, err
		}
		filtered := validateAndFilterPaths(extra, &warnings)
		warnOnGuardOptOutGlobs(filtered, "writable_extra", &warnings)
		policy.ExtraWritable = fsutil.Dedup(append(policy.ExtraWritable, filtered...))
	}

	// --- ExtraReadable from readable + readable_extra ---
	if len(cfg.Readable) > 0 {
		r, err := ResolvePaths(cfg.Readable, templateVars)
		if err != nil {
			return nil, nil, err
		}
		policy.ExtraReadable = validateAndFilterPaths(r, &warnings)
		warnOnGuardOptOutGlobs(policy.ExtraReadable, "readable", &warnings)
	}
	if len(cfg.ReadableExtra) > 0 {
		extra, err := ResolvePaths(cfg.ReadableExtra, templateVars)
		if err != nil {
			return nil, nil, err
		}
		filtered := validateAndFilterPaths(extra, &warnings)
		warnOnGuardOptOutGlobs(filtered, "readable_extra", &warnings)
		policy.ExtraReadable = fsutil.Dedup(append(policy.ExtraReadable, filtered...))
	}

	if cfg.Network != nil && cfg.Network.Mode != "" {
		policy.Network = NetworkMode(cfg.Network.Mode)
	}

	// Extract port filtering from NetworkPolicy
	if cfg.Network != nil {
		policy.AllowPorts = cfg.Network.AllowPorts
		policy.DenyPorts = cfg.Network.DenyPorts
	}

	if cfg.AllowSubprocess != nil {
		policy.AllowSubprocess = *cfg.AllowSubprocess
	}

	if cfg.CleanEnv != nil {
		policy.CleanEnv = *cfg.CleanEnv
	}

	if len(cfg.EnvAllow) > 0 {
		policy.EnvAllow = slices.Clone(cfg.EnvAllow)
	}
	if len(cfg.EnvDeny) > 0 {
		policy.EnvDeny = slices.Clone(cfg.EnvDeny)
	}

	if len(cfg.Allow) > 0 {
		policy.ExtraAllow = cfg.Allow
	}

	if len(cfg.SSHPorts) > 0 {
		policy.SSHPorts = cfg.SSHPorts
	}

	if len(cfg.AllowedMultiplexers) > 0 {
		policy.AllowedMultiplexers = slices.Clone(cfg.AllowedMultiplexers)
	}

	return &policy, warnings, nil
}

// resolveGuards resolves guard names from config fields against the global
// guard registry.
func resolveGuards(cfg *config.SandboxPolicy) ([]string, []string, error) {
	return resolveGuardsWithCatalog(cfg, newGuardCatalog(true, nil))
}

// resolveGuardsWithCatalog resolves guard names from config fields against catalog.
// Returns (nil, warnings, nil) if no guard config is specified (use defaults).
func resolveGuardsWithCatalog(cfg *config.SandboxPolicy, catalog guardCatalog) ([]string, []string, error) {
	hasGuards := len(cfg.Guards) > 0
	hasGuardsExtra := len(cfg.GuardsExtra) > 0
	hasUnguard := len(cfg.Unguard) > 0

	if !hasGuards && !hasGuardsExtra && !hasUnguard {
		return nil, nil, nil // use defaults
	}

	var warnings []string
	var guardNames []string

	if hasGuards && hasGuardsExtra {
		warnings = append(warnings,
			"sandbox: both guards and guards_extra are set; guards_extra is ignored when guards is specified",
		)
	}

	switch {
	case hasGuards:
		// Always guards + listed guards (replaces default set)
		alwaysNames := catalog.alwaysNames()
		guardNames = append(guardNames, alwaysNames...)
		for _, name := range cfg.Guards {
			expanded := catalog.expandName(name)
			for _, n := range expanded {
				if !slices.Contains(alwaysNames, n) {
					guardNames = append(guardNames, n)
				}
			}
		}
	case hasGuardsExtra:
		// Default + extra
		guardNames = append(guardNames, catalog.defaultNames()...)
		for _, name := range cfg.GuardsExtra {
			expanded := catalog.expandName(name)
			guardNames = append(guardNames, expanded...)
		}
	default:
		// Only unguard specified -- start from defaults
		guardNames = append(guardNames, catalog.defaultNames()...)
	}

	// Validate all guard names exist
	for _, name := range guardNames {
		if _, ok := catalog.lookup(name); !ok {
			return nil, nil, fmt.Errorf("sandbox: unknown guard name %q", name)
		}
	}

	// Apply unguard
	if hasUnguard {
		for _, name := range cfg.Unguard {
			expanded := catalog.expandName(name)
			for _, n := range expanded {
				g, ok := catalog.lookup(n)
				if !ok {
					return nil, nil, fmt.Errorf("sandbox: unknown guard name %q in unguard", n)
				}
				if g.Type() == "always" {
					return nil, nil, fmt.Errorf("sandbox: cannot unguard %q (type %q is always-on)", n, g.Type())
				}
				guardNames = slices.DeleteFunc(guardNames, func(s string) bool { return s == n })
			}
		}
	}

	// Deduplicate while preserving order
	guardNames = fsutil.Dedup(guardNames)

	return guardNames, warnings, nil
}

// warnOnGuardOptOutGlobs reports glob patterns (excluding trailing "/" and "/**"
// subtree patterns) that pass path validation without matching secret guard
// exact-path opt-outs.
func warnOnGuardOptOutGlobs(paths []string, field string, warnings *[]string) {
	for _, p := range paths {
		statPath := p
		if base, isSubtree := seatbelt.SplitSubtreePath(p); isSubtree {
			if !isGlobPattern(base) {
				continue
			}
			statPath = base
		} else if !isGlobPattern(p) {
			continue
		}
		// Existing literal paths containing "[" or "{" (for example Next.js
		// routes like /app/[id]/.env or /app/[id]/**) match exact-path
		// optOutMatcher lookups.
		if _, err := os.Lstat(statPath); err == nil {
			continue
		}
		*warnings = append(*warnings, fmt.Sprintf(
			"sandbox: glob pattern %q in %s does not opt out guards (project-secrets, dev-credentials, custom_guards, multiplexer); list explicit paths instead",
			p, field,
		))
	}
}

// isGlobPattern reports whether path contains any glob metacharacters.
func isGlobPattern(path string) bool {
	return strings.ContainsAny(path, "*?[{")
}

// validateAndFilterPaths checks each resolved path. Globs and explicit subtree
// patterns (trailing "/" or "/**") are preserved as-is; plain paths that don't
// exist on disk are skipped with a warning.
func validateAndFilterPaths(paths []string, warnings *[]string) []string {
	var filtered []string
	for _, p := range paths {
		if _, isSubtree := seatbelt.SplitSubtreePath(p); isSubtree || isGlobPattern(p) {
			filtered = append(filtered, p)
			continue
		}
		if _, err := os.Lstat(p); err != nil {
			*warnings = append(*warnings, fmt.Sprintf("skipped: %s (not found)", p))
			continue
		}
		filtered = append(filtered, p)
	}
	return filtered
}

// ResolvePaths resolves template variables and ~ in a list of path strings,
// preserving trailing slashes on subtree patterns.
func ResolvePaths(paths []string, vars map[string]string) ([]string, error) {
	var resolved []string
	for _, p := range paths {
		// 1. Resolve {{ .var }} templates
		r, err := resolvePathTemplate(p, vars)
		if err != nil {
			return nil, fmt.Errorf("resolving path %q: %w", p, err)
		}
		// 2. Expand ~ without stripping trailing slash
		if r == "~" || strings.HasPrefix(r, "~/") {
			r = seatbelt.ExpandHome(r, vars["home"])
		}
		resolved = append(resolved, r)
	}
	return resolved, nil
}

// resolvePathTemplate resolves a single path template string using the given variables.
func resolvePathTemplate(tmplStr string, vars map[string]string) (string, error) {
	tmpl, err := template.New("path").Option("missingkey=error").Parse(tmplStr)
	if err != nil {
		return "", fmt.Errorf("template parse error: %w", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, vars); err != nil {
		return "", fmt.Errorf("template execution error: %w", err)
	}

	return buf.String(), nil
}

// ValidateSandboxConfigDetailed validates a SandboxPolicy configuration,
// returning both errors and warnings.
//
// writable, readable, writable_extra, and readable_extra are consumed by the
// filesystem, project-secrets, dev-credentials, custom_guards, and multiplexer
// guards.
func ValidateSandboxConfigDetailed(cfg *config.SandboxPolicy) *seatbelt.ValidationResult {
	result := &seatbelt.ValidationResult{}
	if cfg == nil {
		return result
	}

	// Validate network mode
	if cfg.Network != nil {
		validNetworkModes := map[string]bool{
			"outbound": true, "none": true, "unrestricted": true, "": true,
		}
		if !validNetworkModes[cfg.Network.Mode] {
			result.AddError("sandbox.network: invalid value %q, must be one of: outbound, none, unrestricted",
				cfg.Network.Mode)
		}

		// Validate port numbers in AllowPorts
		for _, port := range cfg.Network.AllowPorts {
			if port < 1 || port > 65535 {
				result.AddError("sandbox.network.allow_ports: invalid port %d, must be 1-65535", port)
			}
		}

		// Validate port numbers in DenyPorts
		for _, port := range cfg.Network.DenyPorts {
			if port < 1 || port > 65535 {
				result.AddError("sandbox.network.deny_ports: invalid port %d, must be 1-65535", port)
			}
		}
	}

	// Warn if both denied and denied_extra are set
	if len(cfg.Denied) > 0 && len(cfg.DeniedExtra) > 0 {
		result.AddWarning("sandbox: both denied and denied_extra are set; denied_extra is appended to denied")
	}

	// Warn if both writable and writable_extra are set
	if len(cfg.Writable) > 0 && len(cfg.WritableExtra) > 0 {
		result.AddWarning("sandbox: both writable and writable_extra are set; writable_extra is appended to writable")
	}

	// Warn if both readable and readable_extra are set
	if len(cfg.Readable) > 0 && len(cfg.ReadableExtra) > 0 {
		result.AddWarning("sandbox: both readable and readable_extra are set; readable_extra is appended to readable")
	}

	// Warn if both guards and guards_extra are set
	if len(cfg.Guards) > 0 && len(cfg.GuardsExtra) > 0 {
		result.AddWarning("sandbox: both guards and guards_extra are set; guards_extra is ignored when guards is specified")
	}

	// Warn if writable contains home dir (too broad)
	for _, w := range cfg.Writable {
		if w == "~" || w == "~/" || isHomeDirPath(w) {
			result.AddWarning("sandbox.writable: %q includes the entire home directory, which is very broad", w)
		}
	}

	// Validate guard names
	for _, name := range cfg.Guards {
		expanded := guards.ExpandGuardName(name)
		for _, n := range expanded {
			if _, ok := guards.GuardByName(n); !ok {
				result.AddError("sandbox.guards: unknown guard name %q", n)
			}
		}
	}

	for _, name := range cfg.GuardsExtra {
		expanded := guards.ExpandGuardName(name)
		for _, n := range expanded {
			if _, ok := guards.GuardByName(n); !ok {
				result.AddError("sandbox.guards_extra: unknown guard name %q", n)
			}
		}
	}

	// Validate unguard names and type restriction
	for _, name := range cfg.Unguard {
		expanded := guards.ExpandGuardName(name)
		for _, n := range expanded {
			g, ok := guards.GuardByName(n)
			if !ok {
				result.AddError("sandbox.unguard: unknown guard name %q", n)
				continue
			}
			if g.Type() == "always" {
				result.AddError("sandbox.unguard: cannot unguard %q (type %q is always-on)", n, g.Type())
			}
		}
	}

	// Validate path slices: reject unsupported mid-path "**" globs.
	pathLists := []struct {
		field string
		paths []string
	}{
		{"writable", cfg.Writable},
		{"readable", cfg.Readable},
		{"denied", cfg.Denied},
		{"writable_extra", cfg.WritableExtra},
		{"readable_extra", cfg.ReadableExtra},
		{"denied_extra", cfg.DeniedExtra},
	}
	for _, pl := range pathLists {
		for _, p := range pl.paths {
			if HasMidPathDoubleStar(p) {
				result.AddError("sandbox.%s: unsupported mid-path ** glob in %q (only trailing /** or single-segment * are supported)", pl.field, p)
			}
		}
	}

	// Validate non-filesystem Seatbelt allow operations.
	for _, op := range cfg.Allow {
		if !guards.IsValidExtraAllowOp(op) {
			result.AddError("sandbox.allow: invalid or disallowed Seatbelt operation %q", op)
		}
	}

	// Validate EnvAllow and EnvDeny patterns.
	for _, pat := range cfg.EnvAllow {
		if !envscrub.IsValidEnvPattern(pat) {
			result.AddError("sandbox.env_allow: invalid pattern %q (expected NAME or PREFIX_*)", pat)
			continue
		}
		if envscrub.MatchesPinnedPattern(pat) {
			result.AddError("sandbox.env_allow: pattern %q cannot override pinned credential, gateway, or config-dir variables", pat)
		}
	}
	for _, pat := range cfg.EnvDeny {
		if !envscrub.IsValidEnvPattern(pat) {
			result.AddError("sandbox.env_deny: invalid pattern %q (expected NAME or PREFIX_*)", pat)
		}
	}

	return result
}

// HasMidPathDoubleStar reports whether p contains an unsupported "**" glob
// (anything other than a non-root trailing "/**" or "/**/" subtree pattern).
func HasMidPathDoubleStar(p string) bool {
	trimmed := strings.TrimSpace(p)
	if base, ok := seatbelt.SplitSubtreePath(trimmed); ok {
		return strings.Contains(base, "**")
	}
	return strings.Contains(trimmed, "**")
}

// isHomeDirPath returns true if the path looks like a user home directory.
func isHomeDirPath(path string) bool {
	// Match common home directory patterns: /home/*, /Users/*
	if strings.HasPrefix(path, "/home/") || strings.HasPrefix(path, "/Users/") {
		// Must be exactly /home/user or /Users/user (no further subdirectory)
		parts := strings.Split(strings.TrimRight(path, "/"), "/")
		return len(parts) == 3
	}
	return false
}

// ValidateSandboxConfig validates a SandboxPolicy configuration.
// Returns the first error found, or nil. For detailed results including
// warnings, use ValidateSandboxConfigDetailed.
func ValidateSandboxConfig(cfg *config.SandboxPolicy) error {
	return ValidateSandboxConfigDetailed(cfg).Err()
}

// ValidateSandboxRef validates a SandboxRef, checking that profile references
// resolve to entries in the sandboxes map.
func ValidateSandboxRef(ref *config.SandboxRef, sandboxes map[string]config.SandboxPolicy) error {
	if ref == nil || ref.Disabled {
		return nil
	}
	if ref.Inline != nil {
		return ValidateSandboxConfig(ref.Inline)
	}
	if ref.ProfileName != "" {
		if ref.ProfileName == "default" || ref.ProfileName == "none" {
			return nil
		}
		if sandboxes == nil {
			return fmt.Errorf("sandbox profile %q not found (no sandboxes defined)", ref.ProfileName)
		}
		if _, ok := sandboxes[ref.ProfileName]; !ok {
			return fmt.Errorf("sandbox profile %q not found in sandboxes map", ref.ProfileName)
		}
		sp := sandboxes[ref.ProfileName]
		return ValidateSandboxConfig(&sp)
	}
	return nil
}

// ResolveSandboxRef resolves a SandboxRef into a *SandboxPolicy suitable for
// passing to PolicyFromConfig. Returns:
//   - (nil, false, nil) when ref is nil -> use default policy
//   - (nil, true, nil) when sandbox is disabled -> skip sandbox entirely
//   - (*SandboxPolicy, false, nil) when resolved to an inline or named profile
//   - (nil, false, err) on error (e.g. unknown profile name)
func ResolveSandboxRef(ref *config.SandboxRef, sandboxes map[string]config.SandboxPolicy) (*config.SandboxPolicy, bool, error) {
	if ref == nil {
		return nil, false, nil
	}
	if ref.Disabled {
		return nil, true, nil
	}
	if ref.Inline != nil {
		return config.CloneSandboxPolicy(ref.Inline), false, nil
	}
	if ref.ProfileName == "" || ref.ProfileName == "default" {
		return nil, false, nil
	}
	if ref.ProfileName == "none" {
		return nil, true, nil
	}
	if sandboxes == nil {
		return nil, false, fmt.Errorf("sandbox profile %q not found (no sandboxes defined)", ref.ProfileName)
	}
	sp, ok := sandboxes[ref.ProfileName]
	if !ok {
		return nil, false, fmt.Errorf("sandbox profile %q not found in sandboxes map", ref.ProfileName)
	}
	return config.CloneSandboxPolicy(&sp), false, nil
}
