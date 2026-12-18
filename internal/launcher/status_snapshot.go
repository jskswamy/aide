package launcher

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/consent"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/display"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/ui"
)

// SnapshotOptions configures BuildStatusSnapshot.
type SnapshotOptions struct {
	Config              *config.Config
	ConfigErr           error
	CWD                 string
	HomeDir             string
	ConfigDir           string
	StateDir            string
	CacheDir            string
	Profile             string
	Inputs              SelectionInputs
	WithCaps            []string
	WithoutCaps         []string
	Yolo                bool
	NoYolo              bool
	UnrestrictedNetwork bool
	ResolvedSecrets     map[string]string
	ExtraNotices        []string
	LiveSession         *session.State
	LookPath            LookPathFunc
	TrustStore          *trust.Store
	ConsentStore        *consent.Store
}

// BuildStatusSnapshot resolves the canonical read-only posture snapshot for
// opts.CWD without prompting or decrypting secrets unless ResolvedSecrets is
// provided. Inside an aide sandbox where reading the global config fails with
// fs.ErrPermission, it degrades gracefully from inherited AIDE_* env vars.
func BuildStatusSnapshot(opts SnapshotOptions) (*status.Snapshot, error) {
	insideSandbox := os.Getenv("AIDE_SANDBOX") == "on"
	cwd := opts.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	homeDir := opts.HomeDir
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	configDir := opts.ConfigDir
	if configDir == "" {
		configDir = config.Dir()
	}
	stateDir := opts.StateDir
	if stateDir == "" && homeDir != "" {
		stateDir = fsutil.StateDir(homeDir)
	}
	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = fsutil.CacheRoot(homeDir)
	}

	cfg := opts.Config
	cfgErr := opts.ConfigErr
	if cfg == nil && cfgErr == nil {
		cfg, cfgErr = config.LoadQuiet(configDir, cwd)
	}
	if cfgErr != nil {
		if insideSandbox && errors.Is(cfgErr, fs.ErrPermission) {
			return buildDegradedSnapshot(cwd, stateDir, cacheDir, opts.LiveSession, cfgErr), nil
		}
		return nil, cfgErr
	}
	if cfg == nil {
		return nil, errors.New("status: nil config")
	}

	cfg = cfg.Clone()
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	profile := opts.Profile
	inputs := opts.Inputs
	withCaps := slices.Clone(opts.WithCaps)
	withoutCaps := slices.Clone(opts.WithoutCaps)
	unrestricted := opts.UnrestrictedNetwork
	var variantsOverride map[string][]string
	var sessionYolo *bool

	if st := opts.LiveSession; st != nil {
		if profile == "" && st.Profile != "" {
			profile = st.Profile
		}
		if inputs.Agent == "" {
			inputs.Agent = cmp.Or(st.Agent, st.Harness)
		}
		if !inputs.GatewaySet && !inputs.CredentialsSet && st.Gateway != "" {
			inputs.GatewayOverride = st.Gateway
			inputs.GatewaySet = true
		}
		withCaps = fsutil.Dedup(append(slices.Clone(st.WithCaps), withCaps...))
		withoutCaps = fsutil.Dedup(append(slices.Clone(st.WithoutCaps), withoutCaps...))
		unrestricted = unrestricted || st.UnrestrictedNetwork || st.NetworkMode == "unrestricted"
		variantsOverride = st.Variants
		sessionYolo = st.AutoApprove
	}

	l := &Launcher{
		Profile:      profile,
		ConfigDir:    configDir,
		LookPath:     lookPath,
		TrustStore:   opts.TrustStore,
		ConsentStore: opts.ConsentStore,
	}
	selRes, err := l.ResolveSelection(cfg, cwd, homeDir, inputs)
	if err != nil {
		return nil, err
	}
	rc := selRes.RC
	notices := append(slices.Clone(selRes.Gate.Warnings), selRes.Notices...)
	if selRes.Refused != nil {
		notices = append(notices, "launch would fail: "+selRes.Refused.Error())
	}
	notices = append(notices, opts.ExtraNotices...)

	credCtx, credPlan, credErr := PlanProfileCredentials(cfg, rc, selRes.Inputs, &selRes.Sel)
	rc.Context = credCtx
	if opts.LiveSession != nil && len(opts.LiveSession.SessionEnv) > 0 {
		envCopy := maps.Clone(rc.Context.Env)
		if envCopy == nil {
			envCopy = make(map[string]string, len(opts.LiveSession.SessionEnv))
		}
		for k, v := range opts.LiveSession.SessionEnv {
			if envscrub.IsProtocolSecretName(k) || envscrub.IsSecretMaterialName(k) ||
				envscrub.IsProviderSecretName(k) || envscrub.IsProviderEndpointName(k) ||
				strings.HasPrefix(k, "AIDE_") {
				continue
			}
			envCopy[k] = fsutil.ExpandHome(v, homeDir)
		}
		rc.Context.Env = envCopy
	}

	var credBanner ui.BannerData
	SetBannerCredentials(&credBanner, credPlan)
	SetBannerSelection(&credBanner, selRes.Sel)
	EnrichBannerHarnessesAndGateways(&credBanner, cfg, rc, rc.Context.Agent, homeDir, lookPath, selRes.Sel.Choices)

	agentName := rc.Context.Agent
	agentBinaryPath, agentFound := resolveSnapshotAgentBinaryPath(cfg, agentName, lookPath)
	agentIcon := ResolveAgentIcon(agentName, nil)
	if agentDef, ok := cfg.Agents[agentName]; ok {
		agentIcon = ResolveAgentIcon(agentName, &agentDef)
	}

	secretStore := rc.Context.Secret
	var secretKeys []string
	var secretKeyCount int
	if len(opts.ResolvedSecrets) > 0 {
		secretKeys = slices.Sorted(maps.Keys(opts.ResolvedSecrets))
		secretKeyCount = len(secretKeys)
	} else if secretStore != "" && !insideSandbox {
		names, _ := secrets.KeyNames(config.ResolveSecretPath(secretStore))
		secretKeyCount = len(names)
	}

	var prefYolo *bool
	if cfg.Preferences != nil {
		prefYolo = cfg.Preferences.Yolo
	}
	var autoApprove bool
	switch {
	case opts.NoYolo:
		autoApprove = false
	case opts.Yolo:
		autoApprove = true
	default:
		autoApprove = config.ResolveYolo(prefYolo, rc.Context.Yolo, sessionYolo)
	}

	projectRoot := aidectx.ProjectRoot(cwd)
	consentStore := opts.ConsentStore
	if consentStore == nil {
		consentStore = consent.DefaultStore()
	}
	sbRes, sbErr := ResolveSandbox(cfg, rc, SandboxInputs{
		ProjectRoot:         projectRoot,
		HomeDir:             homeDir,
		Getenv:              PreviewGetenv(rc.Context.Env, homeDir),
		WithCaps:            withCaps,
		WithoutCaps:         withoutCaps,
		UnrestrictedNetwork: unrestricted,
		Variants: sandbox.VariantSelectionOptions{
			CLIOverrides: variantsOverride,
			Consent:      consentStore,
			EnvLookup:    PreviewGetenv(rc.Context.Env, homeDir),
		},
	})

	snap := &status.Snapshot{
		CWD:                 cwd,
		ProjectRoot:         projectRoot,
		Profile:             rc.Name,
		ProfileIcon:         rc.Context.Icon,
		MatchReason:         rc.MatchReason,
		ProfileSource:       credBanner.ProfileSource,
		Agent:               agentName,
		AgentIcon:           agentIcon,
		AgentBinaryPath:     agentBinaryPath,
		AgentFound:          agentFound,
		Harness:             credBanner.Harness,
		HarnessSource:       credBanner.HarnessSource,
		HarnessConfigDir:    credBanner.HarnessConfigDir,
		AvailableHarnesses:  credBanner.AvailableHarnesses,
		AuthMode:            credBanner.AuthMode,
		CredentialSource:    credBanner.CredentialSource,
		CredentialSelection: credBanner.CredentialSelection,
		Credentials:         credBanner.Credentials,
		GatewayChoices:      credBanner.GatewayChoices,
		AvailableGateways:   credBanner.AvailableGateways,
		SecretStore:         secretStore,
		SecretKeyCount:      secretKeyCount,
		SecretKeys:          secretKeys,
		ProjectLayers:       slices.Clone(selRes.Gate.Files),
		InheritedGrants:     slices.Clone(selRes.Gate.InheritedGrants),
		AutoApprove:         autoApprove,
		PreLaunchNotices:    notices,
		InsideSandbox:       insideSandbox,
	}
	if credErr != nil {
		snap.CredentialError = credErr.Error()
	}

	snap.ProjectLayerStatuses = buildProjectLayerStatuses(cfg, selRes.Gate, homeDir)

	// Populate capabilities, warnings, disabled and suggested caps.
	populateSnapshotCapabilities(snap, sbRes.Caps, sbRes.Provenance, sbRes.ContextCaps, withoutCaps, projectRoot, cfg)

	var resolvedValues map[string]string
	if len(opts.ResolvedSecrets) > 0 && len(rc.Context.Env) > 0 {
		resolvedValues = make(map[string]string, len(rc.Context.Env))
		for k, v := range rc.Context.Env {
			_, secretKey := display.ClassifyEnvSource(v)
			resolvedValues[k] = display.ResolveEnvDisplay(v, "", secretKey, opts.ResolvedSecrets)
		}
	}
	neverAllowEnv := populateSnapshotEnvItems(snap, cfg, rc, sbRes.Caps, resolvedValues)
	if opts.LiveSession != nil && len(opts.LiveSession.SessionSecretRefs) > 0 {
		snap.EnvItems = mergeSessionSecretRefEnvItems(snap.EnvItems, opts.LiveSession.SessionSecretRefs, neverAllowEnv)
	}

	snap.ExtraWritable = stringSetDiff(sbRes.ConfigWritable, sbRes.Overrides.WritableExtra)
	snap.ExtraReadable = stringSetDiff(sbRes.ConfigReadable, sbRes.Overrides.ReadableExtra)
	snap.ExtraDenied = stringSetDiff(sbRes.ConfigDenied, sbRes.Overrides.DeniedExtra)
	if opts.LiveSession != nil {
		vars := session.PathVars{
			Home:        homeDir,
			ConfigDir:   configDir,
			ProjectRoot: projectRoot,
			RuntimeDir:  "/tmp/aide-preview",
		}
		liveReadable := session.FilterNeverAllowPathsWithVars(opts.LiveSession.ExtraReadable, snap.NeverAllowPaths, vars)
		liveWritable := session.FilterNeverAllowPathsWithVars(opts.LiveSession.ExtraWritable, snap.NeverAllowPaths, vars)
		snap.ExtraWritable = mergeNormalizedPaths(snap.ExtraWritable, liveWritable, homeDir)
		snap.ExtraReadable = mergeNormalizedPaths(snap.ExtraReadable, liveReadable, homeDir)
		snap.ExtraDenied = mergeNormalizedPaths(snap.ExtraDenied, opts.LiveSession.ExtraDenied, homeDir)
		if len(snap.ExtraDenied) > 0 {
			snap.ExtraWritable = subtractNormalizedPaths(snap.ExtraWritable, snap.ExtraDenied, homeDir)
			snap.ExtraReadable = subtractNormalizedPaths(snap.ExtraReadable, snap.ExtraDenied, homeDir)
		}
	}

	// Sandbox & guards.
	if sbErr != nil {
		snap.SandboxResolveErr = sbErr.Error()
	} else {
		snap.SandboxDisabled = sbRes.Disabled
		if !sbRes.Disabled {
			resolvedSandbox := sbRes.Config
			if opts.LiveSession != nil {
				resolvedSandbox = applySessionSandboxOverridesWithEnv(resolvedSandbox, opts.LiveSession, opts.UnrestrictedNetwork, cfg.NeverAllow, cfg.NeverAllowEnv, session.PathVars{
					Home:        homeDir,
					ConfigDir:   configDir,
					ProjectRoot: projectRoot,
					RuntimeDir:  "/tmp/aide-preview",
				})
			}
			pol, pathWarnings, polErr := sandbox.PolicyFromConfig(resolvedSandbox, sandbox.Paths{
				ProjectRoot:  projectRoot,
				MainWorktree: aidectx.MainWorktree(cwd),
				RuntimeDir:   "/tmp/aide-preview",
				HomeDir:      homeDir,
				TempDir:      os.TempDir(),
				Env:          previewPolicyEnvSlice(rc.Context.Env, homeDir),
			})
			if polErr != nil {
				snap.PolicyLoadErr = polErr.Error()
				snap.SandboxResolveErr = polErr.Error()
			} else if pol != nil {
				populateSnapshotFromPolicy(snap, pol)
				snap.PreLaunchNotices = append(snap.PreLaunchNotices, pathWarnings...)
			}
			if resolvedSandbox != nil && len(resolvedSandbox.EnvAllow) > 0 {
				snap.CredentialWarnings = fsutil.Dedup(append(snap.CredentialWarnings, capability.CredentialWarnings(resolvedSandbox.EnvAllow)...))
			}
		}
	}

	// Provisioning drift (best-effort).
	if d, dmsg, derr := resolveProvisionDrift(cfg, configDir, stateDir, homeDir, rc.Name, rc.Context.Agent, rc.Context.Env, ""); derr == nil {
		snap.ProvisionDrift = d
		snap.ProvisionDriftMsg = dmsg
	}

	snap.LiveSessions = discoverLiveSessions(stateDir, opts.LiveSession)
	snap.RecentDiagnose = scanRecentDiagnose(cacheDir, time.Now())
	snap.PostureAlerts = buildPostureAlerts(snap)

	return snap, nil
}

func populateSnapshotCapabilities(
	snap *status.Snapshot,
	resolvedCapSet *capability.Set,
	provenance map[string]capability.Provenance,
	contextCapSet map[string]bool,
	withoutCaps []string,
	projectRoot string,
	cfg *config.Config,
) {
	if resolvedCapSet != nil && len(resolvedCapSet.Capabilities) > 0 {
		var allEnvAllow []string
		for _, capItem := range resolvedCapSet.Capabilities {
			source := "--with"
			if contextCapSet[capItem.Name] {
				source = "context config"
			}
			prov := provenance[capItem.Name]
			var extends []string
			if len(capItem.Sources) > 1 {
				extends = slices.Clone(capItem.Sources[1:])
			}
			snap.Capabilities = append(snap.Capabilities, ui.CapabilityDisplay{
				Name:            capItem.Name,
				ReadablePaths:   capItem.Readable,
				WritablePaths:   capItem.Writable,
				DeniedPaths:     capItem.Deny,
				Extends:         extends,
				EnvVars:         capItem.EnvAllow,
				Source:          source,
				Variants:        prov.Variants,
				ProvenanceTag:   ui.ProvenanceTag(prov.Reason),
				FreshGrant:      prov.Reason == "consent:granted",
				EvidenceSummary: prov.EvidenceSummary,
			})
			allEnvAllow = append(allEnvAllow, capItem.EnvAllow...)
		}
		snap.CredentialWarnings = capability.CredentialWarnings(allEnvAllow)
		snap.CompositionWarnings = capability.CompositionWarnings(resolvedCapSet.Capabilities)
	}
	for _, name := range withoutCaps {
		snap.DisabledCaps = append(snap.DisabledCaps, ui.CapabilityDisplay{
			Name:     name,
			Source:   "--without",
			Disabled: true,
		})
	}
	disabledCaps := slices.Clone(withoutCaps)
	var customCaps map[string]config.CapabilityDef
	if cfg != nil {
		customCaps = cfg.Capabilities
		if cfg.ProjectOverride != nil {
			disabledCaps = append(disabledCaps, cfg.ProjectOverride.DisabledCapabilities...)
		}
	}
	populateSuggestedCaps(snap, projectRoot, customCaps, disabledCaps)
}

func populateSnapshotEnvItems(
	snap *status.Snapshot,
	cfg *config.Config,
	rc *aidectx.ResolvedContext,
	resolvedCapSet *capability.Set,
	resolvedValues map[string]string,
) []string {
	var neverAllowEnv []string
	if cfg != nil {
		neverAllowEnv = slices.Clone(cfg.NeverAllowEnv)
		snap.NeverAllowPaths = slices.Clone(cfg.NeverAllow)
	}
	var resolvedCaps []capability.ResolvedCapability
	if resolvedCapSet != nil {
		neverAllowEnv = fsutil.Dedup(append(neverAllowEnv, resolvedCapSet.NeverAllowEnv...))
		resolvedCaps = resolvedCapSet.Capabilities
		snap.NeverAllowPaths = slices.Clone(resolvedCapSet.NeverAllow)
	}
	var ctxEnv map[string]string
	if rc != nil {
		ctxEnv = rc.Context.Env
	}
	snap.EnvItems = BuildEnvItems(ctxEnv, resolvedCaps, neverAllowEnv, resolvedValues)
	return neverAllowEnv
}

func populateSnapshotFromPolicy(snap *status.Snapshot, pol *sandbox.Policy) {
	if pol == nil {
		return
	}
	tier := sandbox.PlatformIsolationTier(*pol)
	snap.IsolationTier = &tier
	snap.NetworkMode = string(pol.Network)
	snap.AllowPorts = slices.Clone(pol.AllowPorts)
	guardResults := sandbox.EvaluateGuards(pol)
	snap.OptInGuardsOff = sandbox.AvailableGuardNames(pol.Guards)
	for _, g := range guardResults {
		snap.GuardHints = append(snap.GuardHints, g.Hints...)
		if len(g.Rules) > 0 {
			gd := ui.GuardDisplay{
				Name:      g.Name,
				Protected: g.Protected,
				Allowed:   g.Allowed,
				Readable:  g.Readable,
			}
			for _, o := range g.Overrides {
				gd.Overrides = append(gd.Overrides, ui.GuardOverride{
					EnvVar:      o.EnvVar,
					Value:       o.Value,
					DefaultPath: o.DefaultPath,
				})
			}
			snap.ActiveGuards = append(snap.ActiveGuards, gd)
		} else if len(g.Skipped) > 0 {
			snap.SkippedGuards = append(snap.SkippedGuards, ui.GuardDisplay{
				Name:   g.Name,
				Reason: strings.Join(g.Skipped, "; "),
			})
		}
	}
}

func resolveSnapshotAgentBinaryPath(cfg *config.Config, agentName string, lookPath LookPathFunc) (string, bool) {
	if agentName == "" {
		return "", false
	}
	agentBinary := agentName
	if cfg != nil {
		if agentDef, ok := cfg.Agents[agentName]; ok && agentDef.Binary != "" {
			agentBinary = agentDef.Binary
		} else if d, ok := harness.Lookup(agentName); ok && d.Binary != "" {
			agentBinary = d.Binary
		}
	}
	if p, err := lookPath(agentBinary); err == nil {
		return p, true
	}
	return "", false
}

func buildProjectLayerStatuses(cfg *config.Config, gate ProjectGate, homeDir string) []status.ProjectLayerStatus {
	if cfg == nil || len(cfg.ProjectLayers) == 0 {
		return nil
	}
	out := make([]status.ProjectLayerStatus, 0, len(cfg.ProjectLayers))
	for _, l := range cfg.ProjectLayers {
		state := "trusted"
		target := ""
		if l.Rejected {
			state = "untrusted"
			for _, f := range gate.Files {
				if f.Source == l.Source {
					if f.Status != "" {
						state = f.Status
					}
					target = f.Target
				}
			}
		}
		out = append(out, status.ProjectLayerStatus{
			Layer:  l.Source,
			Path:   fsutil.Tilde(l.Path, homeDir),
			State:  state,
			Target: target,
		})
	}
	return out
}

type suggestedCapMatch struct {
	Name string
	Hint string
	Cap  capability.Capability
}

func detectSuggestedCapabilities(
	projectRoot string,
	customCaps map[string]config.CapabilityDef,
	enabledNames, disabledNames []string,
) []suggestedCapMatch {
	if projectRoot == "" {
		return nil
	}
	projectFS := os.DirFS(projectRoot)
	detected := capability.DetectProject(projectFS)
	if !slices.Contains(detected, "gpu") && capability.AnyMarkerMatches(projectFS, doctorGPULibraryMarkers) {
		detected = append(detected, "gpu")
	}
	if len(detected) == 0 {
		return nil
	}
	excluded := make(map[string]bool, len(enabledNames)+len(disabledNames))
	for _, name := range enabledNames {
		excluded[name] = true
	}
	for _, name := range disabledNames {
		excluded[name] = true
	}
	registry := capability.MergedRegistry(capability.FromConfigDefs(customCaps))
	var out []suggestedCapMatch
	for _, name := range detected {
		if excluded[name] {
			continue
		}
		capDef, ok := registry[name]
		if !ok {
			continue
		}
		hint := capability.MatchedReason(projectFS, capDef.Markers)
		if name == "gpu" && hint == "" {
			hint = capability.MatchedReason(projectFS, doctorGPULibraryMarkers)
		}
		out = append(out, suggestedCapMatch{
			Name: name,
			Hint: hint,
			Cap:  capDef,
		})
	}
	return out
}

func populateSuggestedCaps(snap *status.Snapshot, projectRoot string, customCaps map[string]config.CapabilityDef, disabledCaps []string) {
	enabled := make([]string, 0, len(snap.Capabilities))
	for _, c := range snap.Capabilities {
		enabled = append(enabled, c.Name)
	}
	for _, match := range detectSuggestedCapabilities(projectRoot, customCaps, enabled, disabledCaps) {
		snap.SuggestedCaps = append(snap.SuggestedCaps, ui.CapabilityDisplay{
			Name:          match.Name,
			ReadablePaths: match.Cap.Readable,
			WritablePaths: match.Cap.Writable,
			Suggested:     true,
			Source:        "detected",
			DetectionHint: match.Hint,
		})
	}
}

func buildDegradedSnapshot(cwd, stateDir, cacheDir string, live *session.State, cfgErr error) *status.Snapshot {
	profile := cmp.Or(os.Getenv("AIDE_PROFILE"), os.Getenv("AIDE_CONTEXT"))
	agent := os.Getenv("AIDE_AGENT")
	harnessName := agent
	if d, ok := harness.Lookup(agent); ok {
		harnessName = d.Name
	}
	sbEnv := os.Getenv("AIDE_SANDBOX")
	netMode := os.Getenv("AIDE_NETWORK_MODE")
	autoApprove := os.Getenv("AIDE_AUTO_APPROVE") == "1" || strings.EqualFold(os.Getenv("AIDE_AUTO_APPROVE"), "true")

	var caps []ui.CapabilityDisplay
	if rawCaps := strings.TrimSpace(os.Getenv("AIDE_CAPS")); rawCaps != "" {
		for _, c := range strings.Split(rawCaps, ",") {
			name := strings.TrimSpace(c)
			if name != "" {
				caps = append(caps, ui.CapabilityDisplay{Name: name, Source: "env"})
			}
		}
	}
	var credSel []string
	if gw := strings.TrimSpace(os.Getenv("AIDE_GATEWAY")); gw != "" {
		credSel = []string{gw}
	}
	var trustLayers []ui.TrustInfo
	if os.Getenv("AIDE_TRUST") == "untrusted" {
		trustLayers = []ui.TrustInfo{{Status: "untrusted", Path: ".aide.yaml"}}
	}

	snap := &status.Snapshot{
		CWD:                 cwd,
		ProjectRoot:         aidectx.ProjectRoot(cwd),
		Profile:             profile,
		Agent:               agent,
		Harness:             harnessName,
		CredentialSelection: credSel,
		ProjectLayers:       trustLayers,
		SandboxDisabled:     sbEnv == "off",
		NetworkMode:         netMode,
		Capabilities:        caps,
		AutoApprove:         autoApprove,
		InsideSandbox:       true,
		DegradedFromEnv:     true,
		LiveSessions:        discoverLiveSessions(stateDir, live),
		RecentDiagnose:      scanRecentDiagnose(cacheDir, time.Now()),
		PreLaunchNotices: []string{
			fmt.Sprintf("running inside sandbox; config unreadable (%v) — showing inherited AIDE_* environment", cfgErr),
		},
	}
	snap.PostureAlerts = buildPostureAlerts(snap)
	return snap
}

func buildPostureAlerts(snap *status.Snapshot) []status.PostureAlert {
	var alerts []status.PostureAlert
	if snap.DegradedFromEnv {
		alerts = append(alerts, status.PostureAlert{
			Severity: "warning",
			Code:     "sandbox.degraded",
			Message:  "config is hidden by the sandbox; showing inherited AIDE_* environment",
			NextStep: "Run aide status in a terminal outside the sandbox for full details",
		})
	}
	if snap.CredentialError != "" {
		alerts = append(alerts, status.PostureAlert{
			Severity: "error",
			Code:     "credential.error",
			Message:  snap.CredentialError,
			NextStep: "Run: aide doctor",
		})
	}
	if snap.SandboxResolveErr != "" {
		alerts = append(alerts, status.PostureAlert{
			Severity: "error",
			Code:     "sandbox.resolve-failed",
			Message:  snap.SandboxResolveErr,
			NextStep: "Run: aide doctor",
		})
	}
	if snap.SandboxDisabled {
		alerts = append(alerts, status.PostureAlert{
			Severity: "warning",
			Code:     "sandbox.disabled",
			Message:  "sandbox is disabled — filesystem and network restrictions are off",
			NextStep: "Remove sandbox: false to restore isolation",
		})
	}
	if snap.NetworkMode == "unrestricted" {
		alerts = append(alerts, status.PostureAlert{
			Severity: "warning",
			Code:     "network.unrestricted",
			Message:  "network is unrestricted (inbound and outbound)",
			NextStep: "Run: aide sandbox network outbound",
		})
	}
	if snap.AutoApprove {
		alerts = append(alerts, status.PostureAlert{
			Severity: "warning",
			Code:     "auto_approve",
			Message:  "AUTO-APPROVE (--auto-approve) is enabled — agent executes without confirmation",
			NextStep: "Pass --no-auto-approve or set yolo: false",
		})
	}
	for _, f := range snap.ProjectLayers {
		switch f.Status {
		case "untrusted":
			alerts = append(alerts, status.PostureAlert{
				Severity: "warning",
				Code:     "project.untrusted",
				Message:  fmt.Sprintf("untrusted %s is not applied", f.Path),
				NextStep: fmt.Sprintf("Review and run: aide trust %s", f.Path),
			})
		case "denied":
			alerts = append(alerts, status.PostureAlert{
				Severity: "warning",
				Code:     "project.denied",
				Message:  fmt.Sprintf("denied %s is not applied", f.Path),
				NextStep: fmt.Sprintf("Run: aide untrust %s", f.Path),
			})
		}
	}
	if snap.ProvisionDrift != provision.DriftNone && snap.ProvisionDriftMsg != "" {
		alerts = append(alerts, status.PostureAlert{
			Severity: "warning",
			Code:     "provision.drift",
			Message:  snap.ProvisionDriftMsg,
			NextStep: "Run: aide sync",
		})
	}
	return alerts
}

func discoverLiveSessions(stateDir string, live *session.State) []status.LiveSessionInfo {
	if stateDir == "" {
		return nil
	}
	metas, err := sessionctl.Discover(stateDir)
	if err != nil || len(metas) == 0 {
		return nil
	}
	currentID := os.Getenv("AIDE_SESSION_ID")
	if live != nil && live.AideSessionID != "" {
		currentID = live.AideSessionID
	}
	out := make([]status.LiveSessionInfo, 0, len(metas))
	for _, m := range metas {
		out = append(out, status.LiveSessionInfo{
			PID:           m.PID,
			AideSessionID: m.AideSessionID,
			Profile:       m.Profile,
			Harness:       m.Harness,
			CWD:           m.CWD,
			StartTime:     m.StartTime,
			Current:       currentID != "" && m.AideSessionID == currentID,
		})
	}
	return out
}

// ScanRecentDiagnose returns the most recent post-mortem summary from cacheDir
// within the last 24 hours, or nil if none exists.
func ScanRecentDiagnose(cacheDir string, now time.Time) *status.DiagnoseSummary {
	return scanRecentDiagnose(cacheDir, now)
}

func scanRecentDiagnose(cacheDir string, now time.Time) *status.DiagnoseSummary {
	if cacheDir == "" {
		return nil
	}
	diagDir := filepath.Join(cacheDir, "aide", "diagnose")
	entries, err := os.ReadDir(diagDir)
	if err != nil {
		return nil
	}

	var bestPath string
	var bestTime time.Time
	cutoff := now.Add(-24 * time.Hour)

	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".md" {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		mt := info.ModTime()
		if mt.Before(cutoff) {
			continue
		}
		full := filepath.Join(diagDir, e.Name())
		if bestPath == "" || mt.After(bestTime) || (mt.Equal(bestTime) && e.Name() > filepath.Base(bestPath)) {
			bestPath = full
			bestTime = mt
		}
	}
	if bestPath == "" {
		return nil
	}

	raw, err := os.ReadFile(bestPath) // #nosec G304 -- reading diagnose report from user's cache dir
	if err != nil {
		return &status.DiagnoseSummary{Path: bestPath, Timestamp: bestTime}
	}
	classification, summary, excerpt := parseDiagnoseMarkdown(string(raw))
	return &status.DiagnoseSummary{
		Path:           bestPath,
		Timestamp:      bestTime,
		Classification: classification,
		Summary:        summary,
		Excerpt:        excerpt,
	}
}

func parseDiagnoseMarkdown(body string) (classification, summary, excerpt string) {
	lines := strings.Split(body, "\n")
	inTLDR := false
	inOutput := false
	inCode := false
	var excerptLines []string

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "## TL;DR"):
			inTLDR = true
			inOutput = false
			continue
		case strings.HasPrefix(line, "## Child output"):
			inTLDR = false
			inOutput = true
			inCode = false
			continue
		case strings.HasPrefix(line, "## "):
			inTLDR = false
			inOutput = false
			continue
		}

		if inTLDR && line != "" && summary == "" {
			summary = line
			if _, after, ok := strings.Cut(line, " - "); ok {
				classification = strings.TrimSpace(after)
			}
			continue
		}
		if inOutput {
			if strings.HasPrefix(line, "```") {
				inCode = !inCode
				continue
			}
			if inCode && line != "" && len(excerptLines) < 3 {
				excerptLines = append(excerptLines, line)
			}
		}
	}
	excerpt = strings.Join(excerptLines, "\n")
	if len(excerpt) > 240 {
		excerpt = excerpt[:240]
	}
	return classification, summary, excerpt
}

func previewPolicyEnvSlice(ctxEnv map[string]string, homeDir string) []string {
	envMap := make(map[string]string)
	var order []string
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			if _, seen := envMap[k]; !seen {
				order = append(order, k)
			}
			envMap[k] = v
		}
	}
	ctxKeys := make([]string, 0, len(ctxEnv))
	for k := range ctxEnv {
		ctxKeys = append(ctxKeys, k)
	}
	sort.Strings(ctxKeys)
	for _, k := range ctxKeys {
		if _, seen := envMap[k]; !seen {
			order = append(order, k)
		}
		envMap[k] = fsutil.ExpandHome(ctxEnv[k], homeDir)
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+envMap[k])
	}
	return out
}

func mergeSessionSecretRefEnvItems(items []ui.EnvItem, refs map[string]session.SecretRef, neverAllowEnv []string) []ui.EnvItem {
	if len(refs) == 0 {
		return items
	}
	neverSet := make(map[string]bool, len(neverAllowEnv))
	for _, k := range neverAllowEnv {
		neverSet[k] = true
	}
	indexByKey := make(map[string]int, len(items))
	for i, it := range items {
		indexByKey[it.Key] = i
	}
	out := slices.Clone(items)
	for _, k := range slices.Sorted(maps.Keys(refs)) {
		ref := refs[k]
		item := ui.EnvItem{
			Key:        k,
			Badge:      "🔐",
			Annotation: fmt.Sprintf("← sops %s:%s (session)", ref.Store, ref.Key),
		}
		if neverSet[k] {
			item.Blocked = true
			item.Badge = "⊘"
			item.Annotation = "never-allow"
		}
		if idx, exists := indexByKey[k]; exists {
			item.CredWarning = out[idx].CredWarning
			out[idx] = item
		} else {
			indexByKey[k] = len(out)
			out = append(out, item)
		}
	}
	return out
}

func normalizeSnapshotExtraPath(raw, homeDir string) (displayPath, normKey string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	expanded := trimmed
	if homeDir != "" {
		expanded = fsutil.ExpandHome(trimmed, homeDir)
	}
	cleaned := filepath.Clean(expanded)
	displayPath = cleaned
	if homeDir != "" {
		displayPath = fsutil.Tilde(cleaned, homeDir)
	}
	return displayPath, cleaned
}

func mergeNormalizedPaths(base, extra []string, homeDir string) []string {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(base)+len(extra))
	out := make([]string, 0, len(base)+len(extra))
	for _, raw := range append(slices.Clone(base), extra...) {
		disp, key := normalizeSnapshotExtraPath(raw, homeDir)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, disp)
	}
	return out
}

func subtractNormalizedPaths(paths, denied []string, homeDir string) []string {
	if len(paths) == 0 || len(denied) == 0 {
		return paths
	}
	deniedSet := make(map[string]bool, len(denied))
	for _, d := range denied {
		if _, key := normalizeSnapshotExtraPath(d, homeDir); key != "" {
			deniedSet[key] = true
		}
	}
	var out []string
	for _, p := range paths {
		if _, key := normalizeSnapshotExtraPath(p, homeDir); !deniedSet[key] {
			out = append(out, p)
		}
	}
	return out
}
