package launcher

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/gateway"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/modal"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func (r *launcherModalRunner) runDefaultDashboard(ctx context.Context, req sessionhost.ModalRequest) error {
	home := req.HomeDir
	if home == "" {
		home = r.homeDir
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	initialRoute := dashboard.RouteProfileOverview
	if target := modal.DashboardRouteFromContext(ctx); target != "" {
		if route := dashboard.Route(target); route.IsValid() {
			initialRoute = route
		}
	}

	agentQueryFn, postureFn := r.dashboardQueryDepsWithLiveSession(home, req.SessionState.Profile, req.SessionState.Harness, req.SessionState.Gateway)

	return dashboard.Run(ctx, dashboard.Config{
		ConfigDir:      r.launcher.configDir(),
		StateDir:       req.StateDir,
		CWD:            r.cwd,
		ProjectRoot:    r.projectRoot,
		HomeDir:        home,
		Version:        r.launcher.Version,
		Cols:           req.Cols,
		Rows:           req.Rows,
		InitialRoute:   initialRoute,
		OpenSetupModal: false,
		Embedded:       true,
		UseAltScreen:   false,
		Input:          req.Input,
		Output:         req.Output,
		ResizeCh:       req.ResizeCh,
		ProfileHint:    req.SessionState.Profile,
		AgentOverride: req.SessionState.Harness,
		Deps: dashboard.Deps{
			TrustStore:   r.launcher.trustStore(),
			LoadDoctor:   r.loadDoctorForDashboard,
			RunDoctorFix: doctor.RunFixCommand,
			LoadRecentDiagnose: func(_, _ string) *status.DiagnoseSummary {
				return ScanRecentDiagnose(fsutil.CacheRoot(home), time.Now())
			},
			AgentQuery:     agentQueryFn,
			PostureBuilder: postureFn,
		},
	})
}

// LoadDoctorReport evaluates config-wide and directory-scoped doctor checks
// for cwd, configDir, and homeDir without prompting or decrypting secrets.
func (l *Launcher) LoadDoctorReport(cwd, configDir, homeDir string) (doctor.Report, error) {
	return EvaluateDoctor(DoctorOptions{
		Version:   l.Version,
		CWD:       cwd,
		HomeDir:   homeDir,
		ConfigDir: configDir,
		Profile:   l.Profile,
		Inputs: SelectionInputs{
			Credentials:    l.Credentials,
			CredentialsSet: l.CredentialsSet,
		},
		LookPath:   l.LookPath,
		TrustStore: l.TrustStore,
	}), nil
}

func (r *launcherModalRunner) loadDoctorForDashboard(_ context.Context, cwd, configDir, homeDir string) (doctor.Report, error) {
	return r.launcher.LoadDoctorReport(cwd, configDir, homeDir)
}

// DashboardQueryDeps returns AgentQuery and PostureBuilder callbacks for
// dashboard.Deps backed by ReadOnlySpawner. When an optional *SecretCache is
// supplied, ReadOnlySpawner.Prepare reuses it across queries while callers
// retain ownership of ResetForProfile and Close.
func DashboardQueryDeps(
	configDir, defaultHome string,
	lookPath func(string) (string, error),
	exactSecrets []string,
	secretCache ...*SecretCache,
) (
	agentQuery func(cfg *config.Config, profileName, projectRoot, homeDir string, posture agentquery.PostureSnapshot) (*agentquery.Session, error),
	postureBuilder func(cfg *config.Config, profileName, projectRoot, homeDir string) agentquery.PostureSnapshot,
) {
	var cache *SecretCache
	if len(secretCache) > 0 {
		cache = secretCache[0]
	}
	return dashboardQueryDepsWithResolver(configDir, defaultHome, lookPath, func() []string { return exactSecrets }, nil, nil, cache)
}

func (r *launcherModalRunner) dashboardQueryDeps(defaultHome string) (
	agentQuery func(cfg *config.Config, profileName, projectRoot, homeDir string, posture agentquery.PostureSnapshot) (*agentquery.Session, error),
	postureBuilder func(cfg *config.Config, profileName, projectRoot, homeDir string) agentquery.PostureSnapshot,
) {
	return dashboardQueryDepsWithResolver(r.launcher.configDir(), defaultHome, r.launcher.LookPath, r.snapshotSecretValues, r.resolvedEnvFor, nil, nil)
}

func (r *launcherModalRunner) dashboardQueryDepsWithLiveSession(defaultHome, liveProfile, liveHarness, liveGateway string) (
	agentQuery func(cfg *config.Config, profileName, projectRoot, homeDir string, posture agentquery.PostureSnapshot) (*agentquery.Session, error),
	postureBuilder func(cfg *config.Config, profileName, projectRoot, homeDir string) agentquery.PostureSnapshot,
) {
	var baselineChoice string
	if liveGateway != "" && liveProfile != "" {
		if diskCfg, err := config.LoadQuiet(r.launcher.configDir(), ""); err == nil && diskCfg != nil {
			h := ResolveProfileHarness(diskCfg, liveProfile, liveHarness)
			if diskCtx, ok := diskCfg.Contexts[liveProfile]; ok && h != "" {
				baselineChoice = diskCtx.GatewayChoice[h]
			}
		}
	}
	prepareCfg := func(cfg *config.Config, profileName, harnessName string) *config.Config {
		if cfg == nil || liveGateway == "" || profileName != liveProfile {
			return cfg
		}
		if liveHarness != "" && cfg.HarnessOf(liveHarness) != harnessName {
			return cfg
		}
		ctx, ok := cfg.Contexts[profileName]
		if !ok {
			return cfg
		}
		curChoice := ctx.GatewayChoice[harnessName]
		if curChoice != baselineChoice {
			// User modified or cleared gateway_choice in the dashboard away from disk baseline.
			return cfg
		}
		return overlayConfigGateway(cfg, profileName, harnessName, liveGateway)
	}
	return dashboardQueryDepsWithResolver(r.launcher.configDir(), defaultHome, r.launcher.LookPath, r.snapshotSecretValues, r.resolvedEnvFor, prepareCfg, nil)
}

func dashboardQueryDepsWithResolver(
	configDir, defaultHome string,
	lookPath func(string) (string, error),
	getExactSecrets func() []string,
	resolveEnv func(cfg *config.Config, profileName, harnessName string) map[string]string,
	prepareCfg func(cfg *config.Config, profileName, harnessName string) *config.Config,
	secretCache *SecretCache,
) (
	agentQuery func(cfg *config.Config, profileName, projectRoot, homeDir string, posture agentquery.PostureSnapshot) (*agentquery.Session, error),
	postureBuilder func(cfg *config.Config, profileName, projectRoot, homeDir string) agentquery.PostureSnapshot,
) {
	postureBuilder = func(cfg *config.Config, profileName, projectRoot, _ string) agentquery.PostureSnapshot {
		snap := agentquery.PostureSnapshot{
			Profile:     profileName,
			ProjectRoot: projectRoot,
		}
		if cfg != nil {
			snap.Harness = ResolveProfileHarness(cfg, profileName, "")
			if ctx, ok := cfg.Contexts[profileName]; ok {
				snap.EffectiveCaps = slices.Clone(ctx.Capabilities)
				snap.DefaultAgent = ctx.Agent
				if ctx.Sandbox != nil && ctx.Sandbox.ProfileName != "" && ctx.Sandbox.ProfileName != "default" && ctx.Sandbox.ProfileName != "none" {
					snap.SandboxPreset = ctx.Sandbox.ProfileName
				}
				for _, mr := range ctx.Match {
					if mr.Path != "" {
						snap.MatchRules = append(snap.MatchRules, "path:"+mr.Path)
					} else if mr.Remote != "" {
						snap.MatchRules = append(snap.MatchRules, "remote:"+mr.Remote)
					}
				}
			}
			reg := capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
			snap.AvailableCaps = slices.Sorted(maps.Keys(reg))
			if len(cfg.Agents) > 0 {
				snap.AvailableAgents = slices.Sorted(maps.Keys(cfg.Agents))
			}
		}
		active := guards.DefaultGuardNames()
		snap.ActiveGuards = active
		for _, n := range active {
			if g, ok := guards.GuardByName(n); ok && g.Type() == "default" {
				snap.UnguardableGuards = append(snap.UnguardableGuards, n)
			}
		}
		if sbCfg := resolveProfileSandboxPolicy(cfg, profileName); sbCfg != nil {
			snap.Readable = append(slices.Clone(sbCfg.Readable), sbCfg.ReadableExtra...)
			snap.Writable = append(slices.Clone(sbCfg.Writable), sbCfg.WritableExtra...)
			snap.Deny = append(slices.Clone(sbCfg.Denied), sbCfg.DeniedExtra...)
			snap.EnvAllow = slices.Clone(sbCfg.EnvAllow)
			if sbCfg.Network != nil {
				snap.NetworkMode = sbCfg.Network.Mode
				snap.AllowPorts = slices.Clone(sbCfg.Network.AllowPorts)
			}
		}
		if projectRoot != "" {
			snap.DetectedMarkers = capability.DetectProject(os.DirFS(projectRoot))
		}
		return snap
	}

	agentQuery = func(cfg *config.Config, profileName, projectRoot, homeDir string, posture agentquery.PostureSnapshot) (*agentquery.Session, error) {
		if cfg == nil {
			return nil, fmt.Errorf("config not loaded")
		}
		ctx, ok := cfg.Contexts[profileName]
		if !ok {
			return nil, fmt.Errorf("profile %q not found", profileName)
		}
		home := homeDir
		if home == "" {
			home = defaultHome
		}
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		harnessName := ResolveProfileHarness(cfg, profileName, posture.Harness)
		if prepareCfg != nil {
			cfg = prepareCfg(cfg, profileName, harnessName)
			ctx = cfg.Contexts[profileName]
		}
		sbCfg := resolveProfileSandboxPolicy(cfg, profileName)
		gwHost, gwPort := resolveGatewayEndpoint(ctx, harnessName)
		var preResolved map[string]string
		if resolveEnv != nil {
			preResolved = resolveEnv(cfg, profileName, harnessName)
		}
		var exactSecrets []string
		if getExactSecrets != nil {
			exactSecrets = getExactSecrets()
		}
		spawner := NewReadOnlySpawner(ReadOnlySpawnerOptions{
			Config:             cfg,
			ConfigDir:          configDir,
			ProfileName:        profileName,
			Context:            ctx,
			HomeDir:            home,
			ProjectRoot:        projectRoot,
			SandboxConfig:      sbCfg,
			Sandbox:            sandbox.NewSandbox(),
			LookPath:           lookPath,
			GatewayHost:        gwHost,
			GatewayPort:        gwPort,
			ResolvedProfileEnv: preResolved,
			ExactSecrets:       exactSecrets,
			SecretCache:        secretCache,
		})
		return agentquery.NewSession(agentquery.SessionConfig{
			Role:           agentquery.RolePermissionAdvisor,
			Harness:        harnessName,
			ProfileName:    profileName,
			ProjectRoot:    projectRoot,
			Scope:          session.ScopeProfile,
			Config:         cfg,
			PathVars:       session.PathVars{Home: home, ProjectRoot: projectRoot, ConfigDir: configDir},
			ValidateOpts:   session.ValidateOptions{AllowPresetFork: true, AllowProfileSettings: true, ActiveGuards: posture.ActiveGuards},
			Posture:        posture,
			ExactSecrets:   exactSecrets,
			ScratchBaseDir: HeadlessQueryBaseDir(home),
			Spawner:        spawner,
		}), nil
	}
	return agentQuery, postureBuilder
}

// NewConversationRankerSessionWithEnv constructs a Role B (conversation_ranker)
// session with optional live-session resolved environment (unlocked gateway
// credentials) forwarded into ReadOnlySpawner.
func NewConversationRankerSessionWithEnv(
	cfg *config.Config,
	configDir, profileName, homeDir, cwd string,
	lookPath func(string) (string, error),
	exactSecrets []string,
	resolvedEnv map[string]string,
	harnessOverride ...string,
) *agentquery.Session {
	if cfg == nil {
		return nil
	}
	profileCtx, ok := cfg.Contexts[profileName]
	if !ok {
		return nil
	}
	override := ""
	if len(harnessOverride) > 0 {
		override = strings.TrimSpace(harnessOverride[0])
	}
	harnessName := ResolveProfileHarness(cfg, profileName, override)
	d, ok := harness.Lookup(harnessName)
	if !ok || !d.EligibleForProfile(profileName) {
		return nil
	}
	sbCfg := resolveProfileSandboxPolicy(cfg, profileName)
	gwHost, gwPort := resolveGatewayEndpoint(profileCtx, harnessName)
	spawner := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config:             cfg,
		ConfigDir:          configDir,
		ProfileName:        profileName,
		Context:            profileCtx,
		HomeDir:            homeDir,
		ProjectRoot:        cwd,
		SandboxConfig:      sbCfg,
		Sandbox:            sandbox.NewSandbox(),
		LookPath:           lookPath,
		GatewayHost:        gwHost,
		GatewayPort:        gwPort,
		ResolvedProfileEnv: scopedPreResolvedEnv(profileName, resolvedEnv),
		ExactSecrets:       exactSecrets,
	})
	stores, _ := ProfileConversationStores(cfg, profileName, profileCtx, homeDir)
	return agentquery.NewSession(agentquery.SessionConfig{
		Role:           agentquery.RoleConversationRanker,
		Harness:        harnessName,
		ProfileName:    profileName,
		Config:         cfg,
		Stores:         stores,
		ExactSecrets:   exactSecrets,
		ScratchBaseDir: HeadlessQueryBaseDir(homeDir),
		Spawner:        spawner,
	})
}

func resolveProfileSandboxPolicy(cfg *config.Config, profileName string) *config.SandboxPolicy {
	if cfg == nil {
		return nil
	}
	ctx, ok := cfg.Contexts[profileName]
	if !ok || ctx.Sandbox == nil {
		return nil
	}
	if ctx.Sandbox.Inline != nil {
		cp := ctx.Sandbox.Inline.Clone()
		return &cp
	}
	if pname := ctx.Sandbox.ProfileName; pname != "" && pname != "default" && pname != "none" {
		if preset, exists := cfg.Sandboxes[pname]; exists {
			cp := preset.Clone()
			return &cp
		}
	}
	return nil
}

// ResolveProfileHarness resolves the canonical harness name for profileName,
// honoring agentOverride when non-empty and otherwise falling back to the
// profile's Agent, DefaultContext's Agent (if eligible), or SynthesizedDefaultAgent.
func ResolveProfileHarness(cfg *config.Config, profileName, agentOverride string) string {
	if trimmed := strings.TrimSpace(agentOverride); trimmed != "" {
		if cfg != nil {
			return cfg.HarnessOf(trimmed)
		}
		return trimmed
	}
	if cfg != nil {
		if ctx, ok := cfg.Contexts[profileName]; ok && strings.TrimSpace(ctx.Agent) != "" {
			return cfg.HarnessOf(ctx.Agent)
		}
		if defCtx, ok := cfg.Contexts[cfg.DefaultContext]; ok && strings.TrimSpace(defCtx.Agent) != "" {
			h := cfg.HarnessOf(defCtx.Agent)
			if d, ok := harness.Lookup(h); ok && d.EligibleForProfile(profileName) {
				return h
			}
		}
		if strings.TrimSpace(cfg.SynthesizedDefaultAgent) != "" {
			return cfg.HarnessOf(cfg.SynthesizedDefaultAgent)
		}
	}
	return ""
}

// ValidateContinuationWorkspace canonicalizes targetCWD (resolving symlinks),
// verifies that it is an existing absolute directory outside filesystem root,
// homeDir (unless explicitly matched by profileName), homeDir ancestors,
// aide-control, and never_allow, and confirms it does not match a different
// profile via path or verified git remote rules.
func ValidateContinuationWorkspace(cfg *config.Config, configDir, profileName, targetCWD, homeDir string) (string, error) {
	trimmed := strings.TrimSpace(targetCWD)
	if trimmed == "" {
		return "", fmt.Errorf("empty continuation workspace path")
	}
	clean := filepath.Clean(trimmed)
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("invalid non-absolute workspace path %q", targetCWD)
	}
	info, err := os.Stat(clean)
	if err != nil {
		return "", fmt.Errorf("continuation workspace %q: %w", clean, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("continuation workspace %q is not a directory", clean)
	}
	resolvedCWD, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fmt.Errorf("resolving continuation workspace %q: %w", clean, err)
	}
	resolvedCWD = filepath.Clean(resolvedCWD)
	if filepath.Dir(resolvedCWD) == resolvedCWD {
		return "", fmt.Errorf("refusing to anchor session workspace at filesystem root %q", resolvedCWD)
	}

	resolvedHome := ""
	if strings.TrimSpace(homeDir) != "" {
		resolvedHome = filepath.Clean(homeDir)
		if rh, herr := filepath.EvalSymlinks(resolvedHome); herr == nil && rh != "" {
			resolvedHome = filepath.Clean(rh)
		}
	}
	if resolvedHome != "" && resolvedCWD != resolvedHome && fsutil.IsUnderDir(resolvedHome, resolvedCWD) {
		return "", fmt.Errorf("refusing to anchor session workspace at home ancestor %q", resolvedCWD)
	}

	pathVars := session.PathVars{
		Home:        cmp.Or(resolvedHome, homeDir),
		ConfigDir:   cmp.Or(configDir, xdgConfigDir(cmp.Or(resolvedHome, homeDir))),
		ProjectRoot: resolvedCWD,
	}
	if err := session.NewControlPlaneChecker(pathVars).Check(resolvedCWD, true); err != nil {
		return "", fmt.Errorf("continuation workspace %q blocked: %w", resolvedCWD, err)
	}
	if cfg != nil && len(cfg.NeverAllow) > 0 && session.MatchesNeverAllowWithVars(resolvedCWD, cfg.NeverAllow, pathVars) {
		return "", fmt.Errorf("continuation workspace %q is blocked by never_allow", resolvedCWD)
	}

	var rc *aidectx.ResolvedContext
	var remotes aidectx.RemoteLookup
	var cleanCfg config.Config
	if cfg != nil {
		cleanCfg = *cfg
		cleanCfg.ProjectOverride = nil
		if len(cleanCfg.Contexts) > 0 {
			if _, hasDefault := cleanCfg.Contexts[config.DefaultProfileName]; !hasDefault {
				cloned := maps.Clone(cleanCfg.Contexts)
				cloned[config.DefaultProfileName] = config.Context{Name: config.DefaultProfileName}
				cleanCfg.Contexts = cloned
			}
		}
		hasRemoteRules := false
		for _, c := range cleanCfg.Contexts {
			for _, mr := range c.Match {
				if strings.TrimSpace(mr.Remote) != "" {
					hasRemoteRules = true
					break
				}
			}
			if hasRemoteRules {
				break
			}
		}
		remotes = aidectx.RemoteLookup(func(string) string { return "" })
		if hasRemoteRules {
			effHome := cmp.Or(resolvedHome, homeDir)
			effRemotes, _, gerr := aidectx.EffectiveGitRemotes(resolvedCWD, effHome, aidectx.HasDynamicAmbientGitConfig(effHome))
			if gerr != nil {
				return "", fmt.Errorf("verifying git remotes for continuation workspace %q: %w", resolvedCWD, gerr)
			}
			if effRemotes != nil {
				remotes = effRemotes
			}
		}
		resolved, rerr := aidectx.Resolve(&cleanCfg, resolvedCWD, remotes)
		if rerr == nil {
			rc = resolved
		}
		if (rc == nil || rc.Source != aidectx.SourceMatch) && resolvedHome != "" {
			cleanHome := filepath.Clean(homeDir)
			if cleanHome != resolvedHome && fsutil.IsUnderDir(resolvedCWD, resolvedHome) {
				if rel, relErr := filepath.Rel(resolvedHome, resolvedCWD); relErr == nil {
					aliasedCWD := filepath.Join(cleanHome, rel)
					if alt, aerr := aidectx.Resolve(&cleanCfg, aliasedCWD, remotes); aerr == nil && alt != nil && alt.Source == aidectx.SourceMatch {
						rc = alt
					}
				}
			}
		}
	}

	isHome := resolvedHome != "" && (resolvedCWD == resolvedHome || fsutil.SameDir(resolvedCWD, resolvedHome))
	if isHome && (rc == nil || rc.Source != aidectx.SourceMatch || rc.Name != profileName) {
		return "", fmt.Errorf("refusing to anchor session workspace at home directory %q", resolvedCWD)
	}
	if rc != nil && profileName != "" && rc.Source == aidectx.SourceMatch && rc.Name != profileName {
		return "", fmt.Errorf("workspace %q matches profile %q, refusing continuation under profile %q", resolvedCWD, rc.Name, profileName)
	}
	if cfg != nil && profileName != "" && !config.IsDefaultProfile(profileName) {
		if pctx, ok := cleanCfg.Contexts[profileName]; ok && len(pctx.Match) > 0 {
			if rc == nil || rc.Source != aidectx.SourceMatch || rc.Name != profileName {
				return "", fmt.Errorf("workspace %q does not match profile %q", resolvedCWD, profileName)
			}
		}
	}

	if cfg != nil {
		if err := validateWorkspaceSandbox(&cleanCfg, resolvedCWD, remotes, profileName, pathVars); err != nil {
			return "", err
		}
	}
	return resolvedCWD, nil
}

type sandboxPathCheckOptions struct {
	TargetPath            string
	ResolveDir            string
	ProjectRoot           string
	Remotes               aidectx.RemoteLookup
	ProfileName           string
	PathVars              session.PathVars
	UnguardProjectSecrets bool
	Subject               string
}

func checkPathAgainstProfileSandbox(cleanCfg *config.Config, opts sandboxPathCheckOptions) error {
	if opts.Remotes == nil {
		opts.Remotes = aidectx.RemoteLookup(func(string) string { return "" })
	}
	targetRC, err := aidectx.ResolveSelected(cleanCfg, opts.ResolveDir, opts.Remotes, opts.ProfileName)
	if err != nil {
		return fmt.Errorf("resolving profile %q for %s %q: %w", opts.ProfileName, opts.Subject, opts.TargetPath, err)
	}
	envLookup := PreviewGetenv(targetRC.Context.Env, opts.PathVars.Home)
	sbRes, err := ResolveSandbox(cleanCfg, targetRC, SandboxInputs{
		ProjectRoot: opts.ProjectRoot,
		HomeDir:     opts.PathVars.Home,
		Getenv:      envLookup,
		Variants: sandbox.VariantSelectionOptions{
			EnvLookup: envLookup,
		},
	})
	if err != nil {
		return fmt.Errorf("resolving sandbox for %s %q: %w", opts.Subject, opts.TargetPath, err)
	}
	if sbRes.Disabled {
		return nil
	}

	var sbCfg *config.SandboxPolicy
	if sbRes.Config != nil {
		cloned := sbRes.Config.Clone()
		sbCfg = &cloned
	} else {
		sbCfg = &config.SandboxPolicy{}
	}
	if opts.UnguardProjectSecrets && !slices.Contains(sbCfg.Unguard, "project-secrets") {
		sbCfg.Unguard = append(sbCfg.Unguard, "project-secrets")
	}

	customDefs, err := config.CustomGuardDefs(cleanCfg)
	if err != nil {
		return fmt.Errorf("%s %q custom guards: %w", opts.Subject, opts.TargetPath, err)
	}

	placeholderRuntimeDir := filepath.Join(os.TempDir(), "aide-workspace-check")
	policy, _, err := sandbox.PolicyFromConfigWithCustomGuards(sbCfg, sandbox.Paths{
		ProjectRoot: opts.ProjectRoot,
		RuntimeDir:  placeholderRuntimeDir,
		HomeDir:     opts.PathVars.Home,
		TempDir:     os.TempDir(),
		Env:         previewEnvSlice(targetRC.Context.Env, opts.PathVars.Home),
	}, customDefs)
	if err != nil {
		return fmt.Errorf("%s %q sandbox policy: %w", opts.Subject, opts.TargetPath, err)
	}

	guardPathVars := opts.PathVars
	guardPathVars.ProjectRoot = opts.ProjectRoot
	guardPathVars.RuntimeDir = placeholderRuntimeDir
	if len(policy.ExtraDenied) > 0 && session.MatchesPathContainedWithVars(opts.TargetPath, policy.ExtraDenied, guardPathVars) {
		return fmt.Errorf("%s %q is blocked by sandbox.denied", opts.Subject, opts.TargetPath)
	}

	for _, gr := range sandbox.EvaluateGuardsWithCustomGuards(policy, customDefs) {
		if len(gr.Protected) == 0 {
			continue
		}
		if !session.MatchesPathContainedWithVars(opts.TargetPath, gr.Protected, guardPathVars) {
			continue
		}
		if isAllowedByGuard(opts.TargetPath, gr.Allowed) {
			continue
		}
		return fmt.Errorf("%s %q is blocked by guard %q", opts.Subject, opts.TargetPath, gr.Name)
	}
	return nil
}

func validateWorkspaceSandbox(
	cleanCfg *config.Config,
	resolvedCWD string,
	remotes aidectx.RemoteLookup,
	profileName string,
	pathVars session.PathVars,
) error {
	return checkPathAgainstProfileSandbox(cleanCfg, sandboxPathCheckOptions{
		TargetPath:            resolvedCWD,
		ResolveDir:            resolvedCWD,
		ProjectRoot:           aidectx.ProjectRoot(resolvedCWD),
		Remotes:               remotes,
		ProfileName:           profileName,
		PathVars:              pathVars,
		UnguardProjectSecrets: true,
		Subject:               "continuation workspace",
	})
}

func previewEnvSlice(profileEnv map[string]string, home string) []string {
	var resolved map[string]string
	for k, v := range profileEnv {
		if strings.Contains(v, "{{") {
			continue
		}
		if resolved == nil {
			resolved = make(map[string]string, len(profileEnv))
		}
		resolved[k] = fsutil.ExpandHome(v, home)
	}
	if len(resolved) == 0 {
		return os.Environ()
	}
	return mergeEnv(os.Environ(), resolved)
}

func isAllowedByGuard(resolvedCWD string, allowed []string) bool {
	for _, raw := range allowed {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		clean := filepath.Clean(raw)
		if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
			clean = filepath.Clean(resolved)
		}
		if resolvedCWD == clean {
			return true
		}
	}
	return false
}

func resolveGatewayEndpoint(ctx config.Context, harnessName string) (string, int) {
	_, gw, ok := selectedHelperGateway(ctx, harnessName)
	if !ok {
		return "", 0
	}
	rawURL := gateway.Endpoint(gw).BaseURL
	if rawURL == "" {
		return "", 0
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", 0
	}
	port := 443
	if u.Scheme == "http" {
		port = 80
	}
	if ps := u.Port(); ps != "" {
		if p, err := strconv.Atoi(ps); err == nil && p > 0 {
			port = p
		}
	}
	return u.Hostname(), port
}
