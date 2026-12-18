package launcher

import (
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/ui"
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
	Policy              *sandbox.Policy
	ProjectRoot         string
	RuntimeDirPath      string
	HomeDir             string
	CWD                 string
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
	var header ui.BannerData
	SetBannerCredentials(&header, in.CredPlan)
	SetBannerSelection(&header, in.Selection)
	EnrichBannerHarnessesAndGateways(&header, in.Config, in.RC, in.AgentName, in.HomeDir, l.lookPath(), in.Selection.Choices)
	for i := range header.GatewayChoices {
		if g := &header.GatewayChoices[i]; g.Harness == header.Harness {
			g.Warnings = append(g.Warnings, in.WithheldNotes...)
		}
	}

	agentIcon := ResolveAgentIcon(in.AgentName, nil)
	if in.Config != nil {
		if agentDef, ok := in.Config.Agents[in.AgentName]; ok {
			agentIcon = ResolveAgentIcon(in.AgentName, &agentDef)
		}
	}

	var resolvedValues map[string]string
	if in.IncludeResolvedEnv {
		resolvedValues = in.ResolvedEnv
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
		Profile:              in.RC.Name,
		ProfileIcon:          in.RC.Context.Icon,
		MatchReason:          in.RC.MatchReason,
		ProfileSource:        header.ProfileSource,
		Agent:                in.AgentName,
		AgentIcon:            agentIcon,
		AgentBinaryPath:      in.AgentBinary,
		AgentFound:           in.AgentBinary != "",
		Harness:              header.Harness,
		HarnessSource:        header.HarnessSource,
		HarnessConfigDir:     header.HarnessConfigDir,
		AvailableHarnesses:   header.AvailableHarnesses,
		AuthMode:             header.AuthMode,
		CredentialSource:     header.CredentialSource,
		CredentialSelection:  header.CredentialSelection,
		Credentials:          header.Credentials,
		GatewayChoices:       header.GatewayChoices,
		AvailableGateways:    header.AvailableGateways,
		SecretStore:          in.RC.Context.Secret,
		SecretKeyCount:       secretKeyCount,
		ProjectLayers:        slices.Clone(in.Gate.Files),
		ProjectLayerStatuses: buildProjectLayerStatuses(in.Config, in.Gate, in.HomeDir),
		InheritedGrants:      slices.Clone(in.Gate.InheritedGrants),
		SandboxDisabled:      in.SandboxDisabled,
		ExtraWritable:        stringSetDiff(in.ConfigWritableExtra, in.CapOverrides.WritableExtra),
		ExtraReadable:        stringSetDiff(in.ConfigReadableExtra, in.CapOverrides.ReadableExtra),
		ExtraDenied:          stringSetDiff(in.ConfigDeniedExtra, in.CapOverrides.DeniedExtra),
		AutoApprove:          in.EffectiveYolo,
		PreLaunchNotices:     notices,
	}

	populateSnapshotCapabilities(snap, in.ResolvedCapSet, in.CapProvenance, in.ContextCapSet, in.WithoutCaps, in.ProjectRoot, in.Config)
	populateSnapshotEnvItems(snap, in.Config, in.RC, in.ResolvedCapSet, resolvedValues)

	if !in.SandboxDisabled {
		pol := in.Policy
		if pol == nil {
			pol, _, _ = sandbox.PolicyFromConfig(in.SandboxCfg, sandbox.Paths{
				ProjectRoot:  in.ProjectRoot,
				MainWorktree: aidectx.MainWorktree(in.CWD),
				RuntimeDir:   in.RuntimeDirPath,
				HomeDir:      in.HomeDir,
				TempDir:      os.TempDir(),
				Env:          mergeEnv(os.Environ(), in.ResolvedEnv),
			})
			if pol != nil && in.Config != nil {
				applyNeverAllowToPolicy(pol, in.Config.NeverAllow, in.HomeDir, in.ProjectRoot, in.RuntimeDirPath)
			}
		}
		populateSnapshotFromPolicy(snap, pol)
	}

	stateDir := sessionctl.DefaultStateDir(in.HomeDir)
	if d, dmsg, derr := resolveProvisionDrift(in.Config, l.configDir(), stateDir, in.HomeDir, in.RC.Name, in.RC.Context.Agent, in.RC.Context.Env, ""); derr == nil {
		snap.ProvisionDrift = d
		snap.ProvisionDriftMsg = dmsg
	}

	snap.LiveSessions = discoverLiveSessions(stateDir, nil)
	snap.RecentDiagnose = scanRecentDiagnose(fsutil.CacheRoot(in.HomeDir), time.Now())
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

func (l *Launcher) buildPreLaunchDashboardConfig(cwd, projectRoot, homeDir, profileHint, agentOverride string, cols, rows int) dashboard.Config {
	agentQueryFn, postureFn := DashboardQueryDeps(l.configDir(), homeDir, l.LookPath, nil)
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
		ProfileHint:   profileHint,
		AgentOverride: agentOverride,
		Deps: dashboard.Deps{
			TrustStore: l.trustStore(),
			LoadDoctor: func(_ context.Context, dcwd, dConfigDir, dHomeDir string) (doctor.Report, error) {
				return l.LoadDoctorReport(dcwd, dConfigDir, dHomeDir)
			},
			RunDoctorFix: doctor.RunFixCommand,
			LoadRecentDiagnose: func(_, _ string) *status.DiagnoseSummary {
				return ScanRecentDiagnose(fsutil.CacheRoot(homeDir), time.Now())
			},
			AgentQuery:     agentQueryFn,
			PostureBuilder: postureFn,
		},
	}
}

func (l *Launcher) runPreLaunchDashboard(ctx context.Context, cfg dashboard.Config) error {
	if l.PreLaunchDashboardRunner != nil {
		return l.PreLaunchDashboardRunner(ctx, cfg)
	}
	return dashboard.Run(ctx, cfg)
}
