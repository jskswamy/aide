package launcher

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/consent"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/ui"
)

// BuildLaunchPreview resolves the read-only launch preview snapshot for cwd and
// an optional targetHarness with zero SOPS decryption and zero credential-store
// file reads. It populates profile resolution, capabilities, sandbox posture,
// alerts/notices, and lightweight per-harness provider/gateway metadata via
// PlanProfileCredentials.
func (l *Launcher) BuildLaunchPreview(cwd string, targetHarness string) (*status.Snapshot, error) {
	insideSandbox := os.Getenv("AIDE_SANDBOX") == "on"
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	homeDir, _ := os.UserHomeDir()
	configDir := l.configDir()
	stateDir := ""
	cacheDir := ""
	if homeDir != "" {
		stateDir = fsutil.StateDir(homeDir)
		cacheDir = fsutil.CacheRoot(homeDir)
	}

	cfg, cfgErr := config.LoadQuiet(configDir, cwd)
	if cfgErr != nil {
		if insideSandbox && errors.Is(cfgErr, fs.ErrPermission) {
			return buildDegradedSnapshot(cwd, stateDir, cacheDir, nil, cfgErr), nil
		}
		return nil, cfgErr
	}
	if cfg == nil {
		return nil, errors.New("launch preview: nil config")
	}
	cfg = cfg.Clone()

	lookPath := l.lookPath()
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	previewL := *l
	previewL.Interactive = false
	previewL.promptProjectTrust = false
	previewL.Prompter = nil
	previewL.LookPath = lookPath

	inputs := SelectionInputs{
		Agent:          strings.TrimSpace(targetHarness),
		Credentials:    slices.Clone(previewL.Credentials),
		CredentialsSet: previewL.CredentialsSet,
	}
	selRes, err := previewL.ResolveSelection(cfg, cwd, homeDir, inputs)
	if err != nil {
		return nil, err
	}
	rc := selRes.RC
	notices := append(slices.Clone(selRes.Gate.Warnings), selRes.Notices...)
	if selRes.Refused != nil {
		notices = append(notices, "launch would fail: "+selRes.Refused.Error())
	}

	// Passive planning: selRes.Sel.prompt is nil, so PlanProfileCredentials
	// never prompts, never decrypts SOPS, and never reads secret store files.
	credCtx, credPlan, credErr := PlanProfileCredentials(cfg, rc, selRes.Inputs, &selRes.Sel)
	rc.Context = credCtx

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

	var prefYolo *bool
	if cfg.Preferences != nil {
		prefYolo = cfg.Preferences.Yolo
	}
	autoApprove := previewL.resolveEffectiveYolo(prefYolo, rc.Context.Yolo, nil)

	projectRoot := aidectx.ProjectRoot(cwd)
	consentStore := previewL.ConsentStore
	if consentStore == nil {
		consentStore = consent.DefaultStore()
	}
	envLookup := PreviewGetenv(rc.Context.Env, homeDir)
	sbRes, sbErr := ResolveSandbox(cfg, rc, SandboxInputs{
		ProjectRoot:         projectRoot,
		HomeDir:             homeDir,
		Getenv:              envLookup,
		UnrestrictedNetwork: previewL.UnrestrictedNetwork,
		Variants: sandbox.VariantSelectionOptions{
			CLIOverrides: previewL.VariantOverrides,
			Consent:      consentStore,
			EnvLookup:    envLookup,
		},
	})

	snap := &status.Snapshot{
		CWD:                  cwd,
		ProjectRoot:          projectRoot,
		Profile:              rc.Name,
		ProfileIcon:          rc.Context.Icon,
		MatchReason:          rc.MatchReason,
		ProfileSource:        credBanner.ProfileSource,
		Agent:                agentName,
		AgentIcon:            agentIcon,
		AgentBinaryPath:      agentBinaryPath,
		AgentFound:           agentFound,
		Harness:              credBanner.Harness,
		HarnessSource:        credBanner.HarnessSource,
		HarnessConfigDir:     credBanner.HarnessConfigDir,
		AvailableHarnesses:   credBanner.AvailableHarnesses,
		AuthMode:             credBanner.AuthMode,
		CredentialSource:     credBanner.CredentialSource,
		CredentialSelection:  credBanner.CredentialSelection,
		Credentials:          credBanner.Credentials,
		GatewayChoices:       credBanner.GatewayChoices,
		AvailableGateways:    credBanner.AvailableGateways,
		SecretStore:          rc.Context.Secret,
		ProjectLayers:        slices.Clone(selRes.Gate.Files),
		ProjectLayerStatuses: buildProjectLayerStatuses(cfg, selRes.Gate, homeDir),
		InheritedGrants:      slices.Clone(selRes.Gate.InheritedGrants),
		AutoApprove:          autoApprove,
		PreLaunchNotices:     notices,
		InsideSandbox:        insideSandbox,
	}
	if credErr != nil {
		snap.CredentialError = credErr.Error()
	}

	populateSnapshotCapabilities(snap, sbRes.Caps, sbRes.Provenance, sbRes.ContextCaps, nil, projectRoot, cfg)
	populateSnapshotEnvItems(snap, cfg, rc, sbRes.Caps, nil)

	snap.ExtraWritable = stringSetDiff(sbRes.ConfigWritable, sbRes.Overrides.WritableExtra)
	snap.ExtraReadable = stringSetDiff(sbRes.ConfigReadable, sbRes.Overrides.ReadableExtra)
	snap.ExtraDenied = stringSetDiff(sbRes.ConfigDenied, sbRes.Overrides.DeniedExtra)

	if sbErr != nil {
		snap.SandboxResolveErr = sbErr.Error()
	} else {
		snap.SandboxDisabled = sbRes.Disabled
		if !sbRes.Disabled {
			customDefs, cgErr := config.CustomGuardDefs(cfg)
			if cgErr != nil {
				snap.PolicyLoadErr = cgErr.Error()
				snap.SandboxResolveErr = cgErr.Error()
			} else {
				pol, pathWarnings, polErr := sandbox.PolicyFromConfigWithCustomGuards(sbRes.Config, sandbox.Paths{
					ProjectRoot:  projectRoot,
					MainWorktree: aidectx.MainWorktree(cwd),
					RuntimeDir:   "/tmp/aide-preview",
					HomeDir:      homeDir,
					TempDir:      os.TempDir(),
					Env:          previewPolicyEnvSlice(rc.Context.Env, homeDir),
				}, customDefs)
				if polErr != nil {
					snap.PolicyLoadErr = polErr.Error()
					snap.SandboxResolveErr = polErr.Error()
				} else if pol != nil {
					populatePreviewSnapshotFromPolicy(snap, pol, customDefs)
					snap.PreLaunchNotices = append(snap.PreLaunchNotices, pathWarnings...)
				}
			}
			if sbRes.Config != nil && len(sbRes.Config.EnvAllow) > 0 {
				snap.CredentialWarnings = fsutil.Dedup(append(snap.CredentialWarnings, capability.CredentialWarnings(sbRes.Config.EnvAllow)...))
			}
		}
	}

	if d, dmsg, derr := resolveProvisionDrift(cfg, configDir, stateDir, homeDir, rc.Name, rc.Context.Agent, rc.Context.Env, ""); derr == nil {
		snap.ProvisionDrift = d
		snap.ProvisionDriftMsg = dmsg
	}

	snap.LiveSessions = discoverLiveSessions(stateDir, nil)
	snap.RecentDiagnose = scanRecentDiagnose(cacheDir, time.Now())
	snap.PostureAlerts = buildPostureAlerts(snap)

	return snap, nil
}

func populatePreviewSnapshotFromPolicy(snap *status.Snapshot, pol *sandbox.Policy, customDefs map[string]guards.CustomGuardConfig) {
	if pol == nil {
		return
	}
	tier := sandbox.PlatformIsolationTier(*pol)
	snap.IsolationTier = &tier
	snap.NetworkMode = string(pol.Network)
	snap.AllowPorts = slices.Clone(pol.AllowPorts)
	guardResults := sandbox.EvaluateGuardsWithCustomGuards(pol, customDefs)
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
