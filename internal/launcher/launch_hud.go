package launcher

import (
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/sliceutil"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"golang.org/x/term"
)

type launchSnapshotInput struct {
	Config              *config.Config
	RC                  *aidectx.ResolvedContext
	AgentName           string
	AgentBinary         string
	CredPlan            CredentialPlan
	Selection           Selection
	ResolvedEnv         map[string]string
	IncludeResolvedEnv  bool
	PathWarnings        []string
	WithheldNotes       []string
	ExtraNotices        []string
	IncludeAllNotices   bool
	SandboxDisabled     bool
	SandboxCfg          *config.SandboxPolicy
	ProjectRoot         string
	RuntimeDirPath      string
	HomeDir             string
	CWD                 string
	Prefs               *config.Preferences
	ResolvedCapSet      *capability.Set
	CapOverrides        capability.SandboxOverrides
	CapProvenance       map[string]capability.Provenance
	ContextCapSet       map[string]bool
	WithoutCaps         []string
	ConfigWritableExtra []string
	ConfigReadableExtra []string
	ConfigDeniedExtra   []string
	Gate                ProjectGate
	EffectiveYolo       bool
}

func (l *Launcher) buildLaunchSnapshot(in launchSnapshotInput) *status.Snapshot {
	var detailedEnv map[string]string
	if in.IncludeResolvedEnv {
		detailedEnv = in.ResolvedEnv
	}
	bannerData := l.buildBannerData(
		in.RC,
		in.AgentName,
		in.AgentBinary,
		detailedEnv,
		in.PathWarnings,
		in.SandboxDisabled,
		in.SandboxCfg,
		in.ProjectRoot,
		in.RuntimeDirPath,
		in.HomeDir,
		in.CWD,
		in.Prefs,
		in.ResolvedCapSet,
		in.CapOverrides,
		in.CapProvenance,
		in.ContextCapSet,
		in.WithoutCaps,
		in.Config,
		in.ConfigWritableExtra,
		in.ConfigReadableExtra,
		in.ConfigDeniedExtra,
		in.Gate,
	)
	bannerData.Yolo = in.EffectiveYolo
	bannerData.AutoApprove = in.EffectiveYolo
	SetBannerCredentials(bannerData, in.CredPlan)
	SetBannerSelection(bannerData, in.Selection)
	EnrichBannerHarnessesAndGateways(bannerData, in.Config, in.RC, in.AgentName, in.HomeDir, l.lookPath(), in.Selection.Choices)
	for i := range bannerData.GatewayChoices {
		if g := &bannerData.GatewayChoices[i]; g.Harness == bannerData.Harness {
			g.Warnings = append(g.Warnings, in.WithheldNotes...)
		}
	}

	neverAllowEnv := slices.Clone(in.Config.NeverAllowEnv)
	var resolvedCaps []capability.ResolvedCapability
	var allEnvAllow []string
	if in.ResolvedCapSet != nil {
		neverAllowEnv = sliceutil.Dedup(append(neverAllowEnv, in.ResolvedCapSet.NeverAllowEnv...))
		resolvedCaps = in.ResolvedCapSet.Capabilities
		for _, c := range resolvedCaps {
			allEnvAllow = append(allEnvAllow, c.EnvAllow...)
		}
	}
	var resolvedValues map[string]string
	if in.IncludeResolvedEnv {
		resolvedValues = in.ResolvedEnv
	}
	envItems := BuildEnvItems(BannerContextEnv(in.RC.Context), resolvedCaps, neverAllowEnv, resolvedValues)

	neverAllowPaths := slices.Clone(in.Config.NeverAllow)
	if in.ResolvedCapSet != nil && len(in.ResolvedCapSet.NeverAllow) > 0 {
		neverAllowPaths = slices.Clone(in.ResolvedCapSet.NeverAllow)
	}

	var secretKeyCount int
	if in.RC.Context.Secret != "" {
		names, _ := secrets.KeyNames(config.ResolveSecretPath(in.RC.Context.Secret))
		secretKeyCount = len(names)
	}

	notices := slices.Clone(in.PathWarnings)
	if in.IncludeAllNotices {
		notices = slices.Concat(in.ExtraNotices, in.WithheldNotes, in.PathWarnings)
	}

	snap := &status.Snapshot{
		CWD:                  in.CWD,
		ProjectRoot:          in.ProjectRoot,
		Profile:              bannerData.ContextName,
		ProfileIcon:          bannerData.ContextIcon,
		MatchReason:          bannerData.MatchReason,
		ProfileSource:        bannerData.ProfileSource,
		Agent:                bannerData.AgentName,
		AgentIcon:            bannerData.AgentIcon,
		AgentBinaryPath:      in.AgentBinary,
		Harness:              bannerData.Harness,
		HarnessSource:        bannerData.HarnessSource,
		HarnessConfigDir:     bannerData.HarnessConfigDir,
		AvailableHarnesses:   bannerData.AvailableHarnesses,
		AuthMode:             bannerData.AuthMode,
		CredentialSource:     bannerData.CredentialSource,
		CredentialSelection:  bannerData.CredentialSelection,
		Credentials:          bannerData.Credentials,
		GatewayChoices:       bannerData.GatewayChoices,
		AvailableGateways:    bannerData.AvailableGateways,
		SecretStore:          bannerData.SecretName,
		SecretKeyCount:       secretKeyCount,
		ProjectLayers:        slices.Clone(in.Gate.Files),
		ProjectLayerStatuses: buildProjectLayerStatuses(in.Config, in.Gate, in.HomeDir),
		InheritedGrants:      slices.Clone(bannerData.InheritedGrants),
		SandboxDisabled:      in.SandboxDisabled,
		IsolationTier:        bannerData.IsolationTier,
		Capabilities:         bannerData.Capabilities,
		DisabledCaps:         bannerData.DisabledCaps,
		SuggestedCaps:        bannerData.SuggestedCaps,
		EnvItems:             envItems,
		CredentialWarnings:   capability.CredentialWarnings(allEnvAllow),
		CompositionWarnings:  bannerData.CompWarnings,
		ExtraWritable:        bannerData.ExtraWritable,
		ExtraReadable:        bannerData.ExtraReadable,
		ExtraDenied:          bannerData.ExtraDenied,
		NeverAllowPaths:      neverAllowPaths,
		AutoApprove:          in.EffectiveYolo,
		PreLaunchNotices:     notices,
	}

	if bannerData.Sandbox != nil && !in.SandboxDisabled {
		if in.SandboxCfg != nil && in.SandboxCfg.Network != nil {
			snap.NetworkMode = in.SandboxCfg.Network.Mode
			snap.AllowPorts = slices.Clone(in.SandboxCfg.Network.AllowPorts)
		}
		if snap.NetworkMode == "" {
			snap.NetworkMode = strings.ToLower(bannerData.Sandbox.Network)
		}
		if len(snap.AllowPorts) == 0 && bannerData.Sandbox.Ports != "" {
			for _, part := range strings.Split(bannerData.Sandbox.Ports, ",") {
				if p, perr := strconv.Atoi(strings.TrimSpace(part)); perr == nil && p > 0 {
					snap.AllowPorts = append(snap.AllowPorts, p)
				}
			}
		}
		snap.ActiveGuards = bannerData.Sandbox.Active
		snap.SkippedGuards = bannerData.Sandbox.Skipped
		snap.OptInGuardsOff = bannerData.Sandbox.Available
		snap.GuardHints = bannerData.Sandbox.Hints
	}

	if in.HomeDir != "" {
		cfgDir := l.configDir()
		cfgPath := filepath.Join(cfgDir, "config.yaml")
		statePath := provision.DefaultStatePath(in.HomeDir)
		if stateDir := sessionctl.DefaultStateDir(in.HomeDir); stateDir != "" {
			statePath = filepath.Join(stateDir, "managed.json")
		}
		driftAgentDir := ""
		if prov, ok := provision.ProvisionerFor(in.RC.Context.Agent); ok {
			pCtx := provision.Context{HomeDir: in.HomeDir, Env: in.RC.Context.Env}
			driftAgentDir = provision.ResolveAgentDir(prov, pCtx)
		}
		if d, derr := provision.DriftStatus(in.Config, cfgPath, statePath, in.RC.Name, driftAgentDir, in.HomeDir); derr == nil {
			snap.ProvisionDrift = d
			snap.ProvisionDriftMsg = provision.DriftMessage(d, in.RC.Name)
		}
	}

	snap.PostureAlerts = buildPostureAlerts(snap)
	return snap
}

func saveGlobalShowInfo(configDir string, mode config.ShowInfoMode) error {
	globalCfg, err := config.LoadQuiet(configDir, "")
	if err != nil {
		return err
	}
	if globalCfg.Preferences == nil {
		globalCfg.Preferences = &config.Preferences{}
	}
	globalCfg.Preferences.ShowInfo = config.ShowInfoModePtr(mode)
	return config.WriteConfigTo(globalCfg, filepath.Join(configDir, "config.yaml"))
}

var hudValueFlags = map[string]bool{
	"--model": true, "-m": true,
	"--provider": true, "--effort": true,
	"--config": true, "-c": true,
	"--session-id": true, "--resume": true, "--session": true, "-r": true,
	"--name": true, "-n": true,
	"--prompt": true, "-p": true,
	"--output-format": true, "--input-format": true,
	"--permission-mode": true,
	"--max-turns":       true,
	"--allowedTools":    true, "--disallowedTools": true,
	"--append-system-prompt": true, "--system-prompt": true,
	"--add-dir": true,
}

func hasPositionalArgs(desc harness.Descriptor, hasDesc bool, extraArgs []string) bool {
	if len(extraArgs) == 0 {
		return false
	}
	if hasDesc && desc.IsManagementInvocation(extraArgs) {
		return true
	}
	for i := 0; i < len(extraArgs); i++ {
		arg := extraArgs[i]
		if arg == "--" {
			return i+1 < len(extraArgs)
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			return true
		}
		name, _, hasEq := strings.Cut(arg, "=")
		if !hasEq && hudValueFlags[name] && i+1 < len(extraArgs) {
			i++
		}
	}
	return false
}

func resolveLaunchHUDTimeout() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("AIDE_LAUNCH_HUD_TIMEOUT")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return 3 * time.Second
}

// StatuslineHotkeyLabel returns the mux-aware hotkey label used by
// statusline issue hints.
func StatuslineHotkeyLabel(cfg *config.Config) string {
	var gp, pp *config.Preferences
	if cfg != nil {
		gp = cfg.Preferences
		if cfg.ProjectOverride != nil {
			pp = cfg.ProjectOverride.Preferences
		}
	}
	prefs := config.ResolvePreferences(gp, pp)
	tuiKey, _ := resolveSessionKeys(prefs)
	pc := resolvePrefixConfig(cfg, prefs)
	if tuiKey != 0 {
		return formatTUIKeyLabel(tuiKey, prefs.TUIKey)
	}
	if pc.Enabled && pc.PrefixKey != 0 {
		return formatTUIKeyLabel(pc.PrefixKey, prefs.Prefix) + " i"
	}
	return "Ctrl+]"
}

func formatTUIKeyLabel(tuiKey byte, rawPref string) string {
	if trimmed := strings.TrimSpace(rawPref); trimmed != "" {
		lower := strings.ToLower(trimmed)
		if rest, ok := strings.CutPrefix(lower, "ctrl+"); ok && rest != "" {
			if len(rest) == 1 && rest[0] >= 'a' && rest[0] <= 'z' {
				return "Ctrl+" + strings.ToUpper(rest)
			}
			return "Ctrl+" + rest
		}
		return trimmed
	}
	if tuiKey >= 0x01 && tuiKey <= 0x1A {
		return "Ctrl+" + string('A'+tuiKey-1)
	}
	switch tuiKey {
	case 0x1C:
		return `Ctrl+\`
	case 0x1D:
		return "Ctrl+]"
	case 0x1E:
		return "Ctrl+^"
	case 0x1F:
		return "Ctrl+_"
	case 0x1B:
		return "Esc"
	default:
		return "Ctrl+]"
	}
}

func (l *Launcher) drainBufferedStdin() []byte {
	if l.inReader == nil || l.inReader.Buffered() <= 0 {
		return nil
	}
	buf := make([]byte, l.inReader.Buffered())
	n, _ := io.ReadFull(l.inReader, buf)
	if n <= 0 {
		return nil
	}
	return buf[:n]
}

func (l *Launcher) hudOutputWriter() io.Writer {
	if l.Stdout != nil {
		return l.Stdout
	}
	if l.Stderr != nil {
		return l.Stderr
	}
	return os.Stdout
}

func terminalDimensions(w io.Writer) (int, int) {
	if f, ok := w.(*os.File); ok {
		fd := f.Fd()
		if fd <= math.MaxInt && term.IsTerminal(int(fd)) {
			if cols, rows, err := term.GetSize(int(fd)); err == nil && cols > 0 && rows > 0 {
				return cols, rows
			}
		}
	}
	if fd := os.Stdout.Fd(); fd <= math.MaxInt && term.IsTerminal(int(fd)) {
		if cols, rows, err := term.GetSize(int(fd)); err == nil && cols > 0 && rows > 0 {
			return cols, rows
		}
	}
	return 80, 24
}

func (l *Launcher) buildPreLaunchDashboardConfig(cwd, projectRoot, homeDir, profileHint string, cols, rows int) dashboard.Config {
	return dashboard.Config{
		ConfigDir:    l.configDir(),
		StateDir:     sessionctl.DefaultStateDir(homeDir),
		CWD:          cwd,
		ProjectRoot:  projectRoot,
		HomeDir:      homeDir,
		Version:      l.Version,
		Cols:         cols,
		Rows:         rows,
		InitialRoute: dashboard.RouteProfileOverview,
		Embedded:     false,
		UseAltScreen: true,
		Input:        l.stdinReaderOrFile(),
		Output:       l.hudOutputWriter(),
		ProfileHint:  profileHint,
		Deps: dashboard.Deps{
			LoadDoctor: func(_ context.Context, dcwd, dConfigDir, dHomeDir string) (doctor.Report, error) {
				return l.LoadDoctorReport(dcwd, dConfigDir, dHomeDir)
			},
			RunDoctorFix: doctor.RunFixCommand,
			LoadRecentDiagnose: func(_, _ string) *status.DiagnoseSummary {
				return ScanRecentDiagnose(defaultCacheRoot(homeDir), time.Now())
			},
		},
	}
}

func (l *Launcher) runPreLaunchDashboard(ctx context.Context, cfg dashboard.Config) error {
	if l.PreLaunchDashboardRunner != nil {
		return l.PreLaunchDashboardRunner(ctx, cfg)
	}
	return dashboard.Run(ctx, cfg)
}
