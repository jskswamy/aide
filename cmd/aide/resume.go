package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	zone "github.com/lrstanley/bubblezone/v2"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/mux"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/pkg/conversation"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/convsearch"
	"github.com/jskswamy/aide/internal/tui/launchhud"
	"github.com/spf13/cobra"
)

type launchpadOptions struct {
	Config             *config.Config
	ConfigDir          string
	HomeDir            string
	CWD                string
	ProfileName        string
	ProfileCtx         config.Context
	AvailableHarnesses []string
	DefaultHarness     string
	PinTargetHarness   bool
	ShowNewRow         bool
	InitialCursor      int
	InitialQuery       string
	Layout             string
	Launcher           *launcher.Launcher
	SecretCache        *launcher.SecretCache
}

// runLaunchpadPicker is a test seam for verifying bare `aide` and `aide resume`
// Launchpad configuration and LaunchAction handling without starting BubbleTea.
var runLaunchpadPicker = defaultLaunchpadPicker

// runLaunchpadSettings is a test seam for Shift+O from the Launchpad.
var runLaunchpadSettings = func(cmd *cobra.Command, profileName, agentOverride string) error {
	return runStandaloneDashboardWithOptions(cmd, "", false, false, false, profileName, agentOverride)
}

func skipLaunchHUDRunner(_ context.Context, req launchhud.Request) (launchhud.Result, error) {
	return launchhud.Result{
		Outcome:   launchhud.OutcomeLaunch,
		TypeAhead: req.InitialBuffered,
		Mode:      req.Mode,
	}, nil
}

func resumeCmd() *cobra.Command {
	var sf selectionFlags
	var autoApprove bool
	var noAutoApprove bool
	var withCaps []string
	var withoutCaps []string
	var lastFlag bool

	cmd := &cobra.Command{
		Use:          "resume [id | latest | - | query...] [flags] [-- agent-args...]",
		Short:        "Resume or hand off a previous conversation",
		GroupID:      "start-here",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			var posArgs, agentArgs []string
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				posArgs = args[:dash]
				agentArgs = args[dash:]
			} else {
				posArgs = args
			}

			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("getting working directory: %w", err)
			}
			homeDir := userHomeDir()
			cfgDir := config.Dir()
			if absCfg, aerr := filepath.Abs(cfgDir); aerr == nil {
				cfgDir = absCfg
			}
			cfg, err := config.LoadQuiet(cfgDir, "")
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}
			profileName, profileCtx, err := resolveResumeProfile(cfg, cwd, sf.profile)
			if err != nil {
				return err
			}

			sel := sf.inputs(cmd)
			l := newInteractiveLauncher(false)
			l.ConfigDir = cfgDir
			l.Profile = profileName
			l.Yolo = autoApprove
			l.NoYolo = noAutoApprove
			l.Credentials = sel.Credentials
			l.CredentialsSet = sel.CredentialsSet

			var targetHarness, defaultAgentName string
			if strings.TrimSpace(sf.agent) != "" {
				defaultAgentName = strings.TrimSpace(sf.agent)
				targetHarness = launcher.ResolveProfileHarness(cfg, profileName, defaultAgentName)
			} else {
				targetHarness, defaultAgentName = resolveLaunchpadDefaultAgent(l, cfg, cwd, homeDir, profileName)
			}
			availHarnesses := eligibleLaunchHarnesses(profileName, exec.LookPath)
			agentPinned := cmd.Flags().Changed("agent")
			directTarget := ""
			if agentPinned {
				directTarget = targetHarness
			}

			runLaunch := func(ll *launcher.Launcher, launchCWD, agentOverride string, _ []string, _, _ bool, _, _ []string) error {
				return runSessionHistoryLaunch(ll, launchCWD, agentOverride)
			}
			if len(agentArgs) > 0 || len(withCaps) > 0 || len(withoutCaps) > 0 || autoApprove || noAutoApprove || sel.CredentialsSet {
				runLaunch = func(ll *launcher.Launcher, launchCWD, agentOverride string, extraArgs []string, cleanEnv, resolve bool, wCaps, woCaps []string) error {
					return ll.Launch(launchCWD, agentOverride, extraArgs, cleanEnv, resolve, wCaps, woCaps)
				}
			}

			queryText := strings.TrimSpace(strings.Join(posArgs, " "))
			if lastFlag || len(posArgs) == 1 {
				token := strings.TrimSpace(queryText)
				if lastFlag {
					token = "latest"
				}
				if action, matched, derr := resolveDirectResumeAction(cmdContext(cmd), cfg, cfgDir, homeDir, cwd, profileName, profileCtx, token, directTarget); derr != nil {
					return derr
				} else if matched {
					action = restoreConfiguredAgentName(action, targetHarness, defaultAgentName)
					return executeLaunchAction(cmd, l, cfg, cfgDir, homeDir, cwd, profileName, action, agentArgs, false, false, withCaps, withoutCaps, runLaunch)
				}
			}

			secretCache := launcher.NewSecretCache(profileName)
			defer secretCache.Close()
			l.SecretCache = secretCache

			resolvedPrefs := resolveLaunchpadPreferences(cfg)
			layout := resolvedPrefs.EffectiveLaunchpadLayout()
			for {
				action, picked, perr := runLaunchpadPicker(cmd, launchpadOptions{
					Config:             cfg,
					ConfigDir:          cfgDir,
					HomeDir:            homeDir,
					CWD:                cwd,
					ProfileName:        profileName,
					ProfileCtx:         profileCtx,
					AvailableHarnesses: availHarnesses,
					DefaultHarness:     targetHarness,
					PinTargetHarness:   agentPinned,
					ShowNewRow:         false,
					InitialCursor:      0,
					InitialQuery:       queryText,
					Layout:             layout,
					Launcher:           l,
					SecretCache:        secretCache,
				})
				if perr != nil {
					return perr
				}
				if !picked {
					return nil
				}
				if action.Kind == convsearch.LaunchSettings {
					if serr := runLaunchpadSettings(cmd, profileName, sf.agent); serr != nil {
						return serr
					}
					if reloaded, rerr := config.LoadQuiet(cfgDir, ""); rerr == nil && reloaded != nil {
						cfg = reloaded
						if np, nc, nerr := resolveResumeProfile(cfg, cwd, sf.profile); nerr == nil {
							profileName = np
							profileCtx = nc
							l.Profile = profileName
						}
						if strings.TrimSpace(sf.agent) != "" {
							defaultAgentName = strings.TrimSpace(sf.agent)
							targetHarness = launcher.ResolveProfileHarness(cfg, profileName, defaultAgentName)
						} else {
							targetHarness, defaultAgentName = resolveLaunchpadDefaultAgent(l, cfg, cwd, homeDir, profileName)
						}
						availHarnesses = eligibleLaunchHarnesses(profileName, exec.LookPath)
						resolvedPrefs = resolveLaunchpadPreferences(cfg)
						layout = resolvedPrefs.EffectiveLaunchpadLayout()
					}
					// Always zero and rebind the shared SecretCache after Settings returns.
					secretCache.ResetForProfile(profileName)
					l.SecretCache = secretCache
					continue
				}
				action = restoreConfiguredAgentName(action, targetHarness, defaultAgentName)
				l.SecretCache = secretCache
				return executeLaunchAction(cmd, l, cfg, cfgDir, homeDir, cwd, profileName, action, agentArgs, false, false, withCaps, withoutCaps, runLaunch)
			}
		},
	}

	sf.register(cmd, "Target assistant (harness) to open or hand off into")
	cmd.Flags().BoolVarP(&lastFlag, "last", "l", false, "Directly resume the most recent conversation in this folder")
	cmd.Flags().BoolVar(&autoApprove, "auto-approve", false, "Run agent without permission checks (sandbox still applies)")
	cmd.Flags().BoolVar(&noAutoApprove, "no-auto-approve", false, "Override config: require permission checks")
	cmd.Flags().StringSliceVar(&withCaps, "with", nil, "Activate capabilities for this session (e.g., --with k8s,docker)")
	cmd.Flags().StringSliceVar(&withoutCaps, "without", nil, "Disable context capabilities for this session")
	return cmd
}

func resolveResumeProfile(cfg *config.Config, cwd, profileFlag string) (string, config.Context, error) {
	profileName := strings.TrimSpace(profileFlag)
	if profileName == "" {
		if rc, rerr := aidectx.Resolve(cfg, cwd, aidectx.GitRemotes(cwd)); rerr == nil && rc != nil {
			profileName = rc.Name
		}
	}
	if profileName == "" {
		profileName = cfg.DefaultContext
	}
	if profileName == "" {
		profileName = config.DefaultProfileName
	}
	profileCtx, ok := cfg.Contexts[profileName]
	if !ok {
		return "", config.Context{}, fmt.Errorf("unknown profile %q", profileName)
	}
	return profileName, profileCtx, nil
}

const (
	directResumeMaxSessions      = 100_000
	directResumeMaxRawCandidates = 100_000
)

func resolveDirectResumeAction(
	ctx context.Context,
	cfg *config.Config,
	cfgDir, homeDir, cwd, profileName string,
	profileCtx config.Context,
	token, targetHarness string,
) (convsearch.LaunchAction, bool, error) {
	if token == "" {
		return convsearch.LaunchAction{}, false, nil
	}

	if token == "latest" || token == "-" {
		idx := 0
		if token == "-" {
			idx = 1
		}
		stores, skipped := launcher.ProfileConversationStores(cfg, profileName, profileCtx, homeDir)
		profileFilter := launcher.NewProfileWorkspaceFilter(cfg, cfgDir, profileName, homeDir)
		curDir := canonicalCleanDir(cwd)
		localRes := conversation.DefaultCatalog().List(ctx, conversation.ListRequest{
			Stores:           stores,
			Skipped:          skipped,
			MaxSessions:      idx + 1,
			MaxRawCandidates: directResumeMaxRawCandidates,
			WorkspaceFilter: func(ws string) bool {
				return strings.TrimSpace(ws) != "" && canonicalCleanDir(ws) == curDir && profileFilter(ws)
			},
		})
		local := localRes.Sessions
		if len(local) == 0 {
			fallbackRes := conversation.DefaultCatalog().List(ctx, conversation.ListRequest{
				Stores:           stores,
				Skipped:          skipped,
				MaxSessions:      idx + 1,
				MaxRawCandidates: directResumeMaxRawCandidates,
				WorkspaceFilter:  profileFilter,
			})
			local = fallbackRes.Sessions
		}
		if idx >= len(local) {
			if token == "-" {
				return convsearch.LaunchAction{}, false, errors.New("no previous conversation found to resume with '-'")
			}
			return convsearch.LaunchAction{}, false, errors.New("no conversation found to resume")
		}
		return buildLaunchActionForEntry(local[idx], targetHarness, cwd), true, nil
	}

	listRes := launcher.ListProfileConversations(ctx, launcher.ProfileConversationsOptions{
		Config:           cfg,
		ConfigDir:        cfgDir,
		ProfileName:      profileName,
		Context:          profileCtx,
		HomeDir:          homeDir,
		MaxSessions:      directResumeMaxSessions,
		MaxRawCandidates: directResumeMaxRawCandidates,
	})
	// Exact match against a local transcript session ID.
	for _, e := range listRes.Sessions {
		if e.SessionID == token {
			return buildLaunchActionForEntry(e, targetHarness, cwd), true, nil
		}
	}
	// Exact match against an aide session.Store ID.
	if stateDir := sessionStateDir(); stateDir != "" {
		store := session.NewStore(filepath.Join(stateDir, "sessions"))
		if st, err := store.Load(token); err == nil {
			if st.Profile == "" || st.Profile == profileName {
				entry := conversation.Session{
					Harness:   st.Harness,
					SessionID: st.HarnessSessionID,
					Workspace: st.CWD,
				}
				if entry.SessionID == "" {
					entry.SessionID = st.AideSessionID
				}
				if entry.Workspace == "" {
					entry.Workspace = st.ProjectRoot
				}
				return buildLaunchActionForEntry(entry, targetHarness, cwd), true, nil
			}
		}
	}
	return convsearch.LaunchAction{}, false, nil
}

func canonicalCleanDir(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return clean
}

func buildLaunchActionForEntry(e conversation.Session, targetHarness, cwd string) convsearch.LaunchAction {
	target := strings.TrimSpace(targetHarness)
	if target == "" {
		target = e.Harness
	}
	kind := convsearch.LaunchResume
	if target != e.Harness && e.Harness != "" {
		kind = convsearch.LaunchHandoff
	}
	sameDir := true
	if strings.TrimSpace(e.Workspace) != "" {
		sameDir = canonicalCleanDir(e.Workspace) == canonicalCleanDir(cwd)
	}
	return convsearch.LaunchAction{
		Kind:          kind,
		TargetHarness: target,
		SourceHarness: e.Harness,
		SessionID:     e.SessionID,
		Workspace:     e.Workspace,
		SameDir:       sameDir,
	}
}

func executeLaunchAction(
	cmd *cobra.Command,
	l *launcher.Launcher,
	cfg *config.Config,
	cfgDir, homeDir, origCWD, profileName string,
	action convsearch.LaunchAction,
	args []string,
	cleanEnv, resolve bool,
	withCaps, withoutCaps []string,
	runLaunch launchRunner,
) error {
	if action.Kind == convsearch.LaunchNew {
		l.Resume = ""
		l.ResumeSet = false
		l.HandoffSource = nil
		l.LaunchHUDRunner = skipLaunchHUDRunner
		return runLaunch(l, origCWD, action.TargetHarness, args, cleanEnv, resolve, withCaps, withoutCaps)
	}

	targetAgent := strings.TrimSpace(action.TargetHarness)
	if targetAgent == "" {
		targetAgent = action.SourceHarness
	}
	targetHarness := targetAgent
	if cfg != nil {
		if h := strings.TrimSpace(cfg.HarnessOf(targetAgent)); h != "" {
			targetHarness = h
		}
	}
	if !harness.IsValidSessionToken(action.SessionID) {
		return fmt.Errorf("invalid session ID %q", action.SessionID)
	}
	if d, ok := harness.Lookup(targetHarness); !ok || !d.EligibleForProfile(profileName) {
		return fmt.Errorf("harness %q is not eligible for profile %q", targetHarness, profileName)
	}
	if action.Kind == convsearch.LaunchHandoff {
		if d, ok := harness.Lookup(action.SourceHarness); !ok || !d.EligibleForProfile(profileName) {
			return fmt.Errorf("source harness %q is not eligible for profile %q", action.SourceHarness, profileName)
		}
	}

	targetCWD := origCWD
	changedDir := false
	if strings.TrimSpace(action.Workspace) != "" {
		resolvedWS, verr := launcher.ValidateContinuationWorkspace(cfg, cfgDir, profileName, action.Workspace, homeDir)
		if verr != nil {
			return verr
		}
		targetCWD = resolvedWS
		if canonicalCleanDir(origCWD) != targetCWD {
			if err := os.Chdir(targetCWD); err != nil {
				return fmt.Errorf("changing directory to %s: %w", targetCWD, err)
			}
			changedDir = true
		}
	}

	l.ConfigDir = cfgDir
	l.Profile = profileName
	l.LaunchHUDRunner = skipLaunchHUDRunner
	if action.Kind == convsearch.LaunchHandoff {
		l.Resume = ""
		l.ResumeSet = false
		l.HandoffSource = &launcher.HandoffSource{
			Harness:   action.SourceHarness,
			SessionID: action.SessionID,
			Workspace: targetCWD,
		}
	} else {
		l.HandoffSource = nil
		l.Resume = action.SessionID
		l.ResumeSet = true
	}

	err := runLaunch(l, targetCWD, targetAgent, args, cleanEnv, resolve, withCaps, withoutCaps)
	if changedDir {
		fmt.Fprintf(cmd.ErrOrStderr(), "aide: session in %s ended; your shell is still in %s.\n", targetCWD, origCWD)
	}
	return err
}

func eligibleLaunchHarnesses(profileName string, lookPath func(string) (string, error)) []string {
	var out []string
	for _, d := range harness.All() {
		if !d.Launchable() || !d.EligibleForProfile(profileName) {
			continue
		}
		if lookPath != nil {
			bin := d.Binary
			if bin == "" {
				bin = d.Name
			}
			if _, err := lookPath(bin); err != nil {
				continue
			}
		}
		if !slices.Contains(out, d.Name) {
			out = append(out, d.Name)
		}
	}
	return out
}

func restoreConfiguredAgentName(action convsearch.LaunchAction, defaultHarness, defaultAgentName string) convsearch.LaunchAction {
	if action.Kind == convsearch.LaunchSettings || defaultAgentName == "" {
		return action
	}
	target := strings.TrimSpace(action.TargetHarness)
	if target == "" || target == defaultHarness {
		action.TargetHarness = defaultAgentName
	}
	return action
}

func resolveLaunchpadDefaultAgent(l *launcher.Launcher, cfg *config.Config, cwd, homeDir, profileName string) (defaultHarness, defaultAgentName string) {
	if l != nil && cfg != nil {
		selL := *l
		selL.Interactive = false
		selL.Prompter = nil
		selL.Profile = profileName
		if selRes, err := selL.ResolveSelection(cfg.Clone(), cwd, homeDir, launcher.SelectionInputs{}); err == nil && selRes.RC != nil {
			agentName := strings.TrimSpace(selRes.RC.Context.Agent)
			if h := strings.TrimSpace(cfg.HarnessOf(agentName)); h != "" {
				return h, agentName
			}
		}
	}
	var agentName string
	if cfg != nil {
		agentName = strings.TrimSpace(cfg.Contexts[profileName].Agent)
	}
	return launcher.ResolveProfileHarness(cfg, profileName, ""), agentName
}

func resolveLaunchpadPreferences(cfg *config.Config) config.Preferences {
	if cfg == nil {
		return config.ResolvePreferences(nil, nil)
	}
	var projPrefs *config.Preferences
	if cfg.ProjectOverride != nil {
		projPrefs = cfg.ProjectOverride.Preferences
	}
	return config.ResolvePreferences(cfg.Preferences, projPrefs)
}

func resolveBareShowInfo(cfg *config.Config) config.ShowInfoMode {
	if cfg == nil {
		return config.ShowInfoAlways
	}
	return resolveLaunchpadPreferences(cfg).ShowInfo.EffectiveMode()
}

func maybeRunBareLaunchpad(
	cmd *cobra.Command,
	l *launcher.Launcher,
	cwd, profileFlag string,
	args []string,
	cleanEnv, resolve bool,
	withCaps, withoutCaps []string,
	runLaunch launchRunner,
) (handled bool, err error) {
	homeDir := userHomeDir()
	cfgDir := config.Dir()
	if absCfg, aerr := filepath.Abs(cfgDir); aerr == nil {
		cfgDir = absCfg
	}
	cfg, cerr := config.LoadQuiet(cfgDir, cwd)
	if cerr != nil || cfg == nil {
		return false, nil
	}
	if l.IgnoreProjectConfig {
		cfg.DropProjectConfig()
	} else if _, gerr := launcher.GateProjectConfig(cfg); gerr != nil {
		return false, nil
	}

	mode := resolveBareShowInfo(cfg)
	switch mode {
	case config.ShowInfoOff:
		l.LaunchHUDRunner = skipLaunchHUDRunner
		return true, runLaunch(l, cwd, "", args, cleanEnv, resolve, withCaps, withoutCaps)
	case config.ShowInfoWarnings:
		snap, perr := l.BuildLaunchPreview(cwd, "")
		if perr == nil && snap != nil && len(snap.PostureAlerts) == 0 && len(snap.PreLaunchNotices) == 0 {
			l.LaunchHUDRunner = skipLaunchHUDRunner
			return true, runLaunch(l, cwd, "", args, cleanEnv, resolve, withCaps, withoutCaps)
		}
	case config.ShowInfoAlways:
	}

	profileName, profileCtx, rerr := resolveResumeProfile(cfg, cwd, profileFlag)
	if rerr != nil {
		return false, nil
	}
	defaultHarness, defaultAgentName := resolveLaunchpadDefaultAgent(l, cfg, cwd, homeDir, profileName)
	availHarnesses := eligibleLaunchHarnesses(profileName, exec.LookPath)

	secretCache := launcher.NewSecretCache(profileName)
	defer secretCache.Close()
	l.SecretCache = secretCache

	resolvedPrefs := resolveLaunchpadPreferences(cfg)
	layout := resolvedPrefs.EffectiveLaunchpadLayout()
	for {
		action, picked, perr := runLaunchpadPicker(cmd, launchpadOptions{
			Config:             cfg,
			ConfigDir:          cfgDir,
			HomeDir:            homeDir,
			CWD:                cwd,
			ProfileName:        profileName,
			ProfileCtx:         profileCtx,
			AvailableHarnesses: availHarnesses,
			DefaultHarness:     defaultHarness,
			ShowNewRow:         true,
			InitialCursor:      0,
			Layout:             layout,
			Launcher:           l,
			SecretCache:        secretCache,
		})
		if perr != nil {
			return true, perr
		}
		if !picked {
			return true, nil
		}
		if action.Kind == convsearch.LaunchSettings {
			if serr := runLaunchpadSettings(cmd, profileName, ""); serr != nil {
				return true, serr
			}
			if reloaded, rerr := config.LoadQuiet(cfgDir, cwd); rerr == nil && reloaded != nil {
				if l.IgnoreProjectConfig {
					reloaded.DropProjectConfig()
				} else if _, gerr := launcher.GateProjectConfig(reloaded); gerr != nil {
					secretCache.ResetForProfile(profileName)
					l.SecretCache = secretCache
					continue
				}
				cfg = reloaded
				if np, nc, nerr := resolveResumeProfile(cfg, cwd, profileFlag); nerr == nil {
					profileName = np
					profileCtx = nc
				}
				defaultHarness, defaultAgentName = resolveLaunchpadDefaultAgent(l, cfg, cwd, homeDir, profileName)
				availHarnesses = eligibleLaunchHarnesses(profileName, exec.LookPath)
				resolvedPrefs = resolveLaunchpadPreferences(cfg)
				layout = resolvedPrefs.EffectiveLaunchpadLayout()
			}
			// Always zero and rebind the shared SecretCache after Settings returns.
			secretCache.ResetForProfile(profileName)
			l.SecretCache = secretCache
			continue
		}
		action = restoreConfiguredAgentName(action, defaultHarness, defaultAgentName)
		l.SecretCache = secretCache
		return true, executeLaunchAction(cmd, l, cfg, cfgDir, homeDir, cwd, profileName, action, args, cleanEnv, resolve, withCaps, withoutCaps, runLaunch)
	}
}

type standaloneConvSearchModel struct {
	inner    convsearch.Model
	layout   string
	theme    tui.Theme
	termW    int
	termH    int
	selected *convsearch.LaunchAction
	jumped   bool
}

func (m standaloneConvSearchModel) effectiveLayout() string {
	switch m.layout {
	case config.LaunchpadLayoutInline, config.LaunchpadLayoutFullscreen:
		return m.layout
	default:
		return config.LaunchpadLayoutCentered
	}
}

func launchpadInnerSize(layout string, termW, termH int) (int, int) {
	return tui.CardInnerSize(layout, termW, termH)
}

func (m standaloneConvSearchModel) Init() tea.Cmd {
	return m.inner.Init()
}

func (m standaloneConvSearchModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.termW = msg.Width
		m.termH = msg.Height
		innerW, innerH := launchpadInnerSize(m.effectiveLayout(), msg.Width, msg.Height)
		var cmd tea.Cmd
		m.inner, cmd = m.inner.Update(tea.WindowSizeMsg{Width: innerW, Height: innerH})
		return m, cmd
	case tea.KeyPressMsg:
		if m.inner.HasActiveYubiKeyModal() {
			if msg.String() == "ctrl+c" {
				m.inner.CancelAndDrainYubiKey()
				m.inner.CloseSession()
				return m, tea.Quit
			}
			var cmd tea.Cmd
			m.inner, cmd = m.inner.Update(msg)
			return m, cmd
		}
		if msg.String() == "ctrl+c" {
			m.inner.CloseSession()
			return m, tea.Quit
		}
	case convsearch.JumpDoneMsg:
		m.jumped = true
		m.inner.CloseSession()
		return m, tea.Quit
	case convsearch.SelectMsg:
		a := msg.Action
		e := msg.Entry
		if a.TargetHarness == "" && e.Harness != "" {
			a.Kind = convsearch.LaunchResume
			a.TargetHarness = e.Harness
			a.SourceHarness = e.Harness
			a.SessionID = e.SessionID
			a.Workspace = e.Workspace
			a.SameDir = msg.SameDir
		}
		m.selected = &a
		m.inner.CloseSession()
		return m, tea.Quit
	case convsearch.CloseMsg:
		m.inner.CloseSession()
		return m, tea.Quit
	}
	var cmd tea.Cmd
	m.inner, cmd = m.inner.Update(msg)
	return m, cmd
}

func (m standaloneConvSearchModel) View() tea.View {
	layout := m.effectiveLayout()
	out := tui.RenderCardFrame(m.theme, layout, m.inner.View(), m.termW, m.termH)
	if zone.DefaultManager != nil {
		out = zone.Scan(out)
	}
	v := tea.NewView(out)
	v.AltScreen = layout != tui.CardLayoutInline
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

func defaultLaunchpadPicker(cmd *cobra.Command, opts launchpadOptions) (convsearch.LaunchAction, bool, error) {
	inFile, inOK := cmd.InOrStdin().(*os.File)
	outFile, outOK := cmd.OutOrStdout().(*os.File)
	if !inOK || !outOK || !isInteractiveTerminal(inFile) || !isInteractiveTerminal(outFile) {
		return convsearch.LaunchAction{}, false, fmt.Errorf("%s requires an interactive terminal (TTY)", cmd.CommandPath())
	}

	secretCache := opts.SecretCache
	if secretCache == nil {
		secretCache = launcher.NewSecretCache(opts.ProfileName)
		defer secretCache.Close()
	}
	rankerPool := launcher.NewStandaloneRankerPool(launcher.StandaloneRankerOptions{
		Config:      opts.Config,
		ConfigDir:   opts.ConfigDir,
		ProfileName: opts.ProfileName,
		ProfileCtx:  opts.ProfileCtx,
		HomeDir:     opts.HomeDir,
		CWD:         opts.CWD,
		Launcher:    opts.Launcher,
		SecretCache: secretCache,
	})
	defer rankerPool.Close()

	var previewFn func(string) *status.Snapshot
	if opts.Launcher != nil {
		ll := opts.Launcher
		previewFn = func(targetHarness string) *status.Snapshot {
			snap, err := ll.BuildLaunchPreview(opts.CWD, targetHarness)
			if err != nil {
				return nil
			}
			return snap
		}
	}

	theme := tui.NewTheme(tui.ThemeOptions{})
	csCfg := convsearch.Config{
		Theme:              theme,
		ProfileName:        opts.ProfileName,
		CurrentCWD:         opts.CWD,
		HomeDir:            opts.HomeDir,
		StateDir:           sessionStateDir(),
		SelfPID:            os.Getpid(),
		Harness:            opts.DefaultHarness,
		Standalone:         true,
		ShowNewRow:         opts.ShowNewRow,
		InitialCursor:      opts.InitialCursor,
		AvailableHarnesses: opts.AvailableHarnesses,
		DefaultHarness:     opts.DefaultHarness,
		PinTargetHarness:   opts.PinTargetHarness,
		LaunchPreview:      previewFn,
		ValidateWorkspace: func(targetCWD string) (string, error) {
			return launcher.ValidateContinuationWorkspace(opts.Config, opts.ConfigDir, opts.ProfileName, targetCWD, opts.HomeDir)
		},
		LoadSessions: func(ctx context.Context) conversation.ListResult {
			return launcher.ListProfileConversations(ctx, launcher.ProfileConversationsOptions{
				Config:       opts.Config,
				ConfigDir:    opts.ConfigDir,
				ProfileName:  opts.ProfileName,
				Context:      opts.ProfileCtx,
				HomeDir:      opts.HomeDir,
				ExactSecrets: rankerPool.ExactSecrets(),
			})
		},
		Switcher: mux.DetectSwitcher(nil),
		AskFunc:  rankerPool.Ask,
		WarmFunc: rankerPool.Warm,
		LiveFunc: rankerPool.Live,
	}

	csModel := convsearch.New(csCfg)
	rootModel := standaloneConvSearchModel{
		inner:  csModel,
		layout: opts.Layout,
		theme:  theme,
	}
	if strings.TrimSpace(opts.InitialQuery) != "" {
		rootModel.inner, _ = rootModel.inner.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
		for _, r := range opts.InitialQuery {
			rootModel.inner, _ = rootModel.inner.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		}
	}

	p := tea.NewProgram(
		rootModel,
		tea.WithInput(inFile),
		tea.WithOutput(outFile),
		tea.WithContext(cmdContext(cmd)),
	)
	finalModel, err := p.Run()
	sm, ok := finalModel.(standaloneConvSearchModel)
	if ok {
		sm.inner.CloseSession()
	}
	if err != nil {
		return convsearch.LaunchAction{}, false, err
	}
	if ok {
		if sm.jumped {
			return convsearch.LaunchAction{}, false, nil
		}
		if sm.selected != nil {
			return *sm.selected, true, nil
		}
	}
	return convsearch.LaunchAction{}, false, nil
}
