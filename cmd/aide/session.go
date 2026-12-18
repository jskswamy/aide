package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/consent"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/mux"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/transcript"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/convsearch"
	"github.com/spf13/cobra"
)

func sessionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "Inspect and control running aide PTY session hosts",
	}
	cmd.AddCommand(sessionListCmd())
	cmd.AddCommand(sessionInspectCmd())
	cmd.AddCommand(sessionStageCmd())
	cmd.AddCommand(sessionApplyCmd())
	cmd.AddCommand(sessionDiscardCmd())
	cmd.AddCommand(sessionOpenCmd())
	cmd.AddCommand(sessionHistoryCmd())
	return cmd
}

func sessionListCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "list",
		Short:        "List active aide session hosts",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := output.FromCmd(cmd)
			if err != nil {
				return err
			}
			stateDir := sessionStateDir()
			if stateDir == "" {
				return errors.New("cannot resolve aide state directory (set HOME or XDG_STATE_HOME)")
			}
			metas, err := sessionctl.Discover(stateDir)
			if err != nil {
				return err
			}
			if metas == nil {
				metas = make([]sessionctl.Meta, 0)
			}
			return output.Emit(cmd.OutOrStdout(), format, metas, func(w io.Writer) error {
				if len(metas) == 0 {
					fmt.Fprintln(w, "No active aide sessions.")
					return nil
				}
				tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "PID\tHARNESS\tPROFILE\tPROJECT_ROOT\tTTY\tPANES")
				for _, m := range metas {
					panes := strings.Join(mux.NonEmptyPanes(m.Panes), ",")
					if panes == "" {
						panes = "-"
					}
					prof := m.Profile
					if prof == "" {
						prof = "-"
					}
					tty := m.TTY
					if tty == "" {
						tty = "-"
					}
					root := m.ProjectRoot
					if root == "" {
						root = m.CWD
					}
					fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n",
						m.PID,
						tui.SanitizeText(m.Harness),
						tui.SanitizeText(prof),
						tui.SanitizeText(root),
						tui.SanitizeText(tty),
						tui.SanitizeText(panes),
					)
				}
				return tw.Flush()
			})
		},
	}
}

func sessionInspectCmd() *cobra.Command {
	var tf sessionTargetFlags
	cmd := &cobra.Command{
		Use:          "inspect",
		Short:        "Inspect live policy, capabilities, and staged changes of an active session",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := output.FromCmd(cmd)
			if err != nil {
				return err
			}
			meta, _, err := tf.resolve(cmd)
			if err != nil {
				return err
			}
			client := sessionctl.NewClient(meta.Socket)
			ctx, cancel := context.WithTimeout(cmdContext(cmd), controlInspectTimeout)
			defer cancel()
			resp, err := client.Inspect(ctx)
			if err != nil {
				return err
			}
			return output.Emit(cmd.OutOrStdout(), format, resp, func(w io.Writer) error {
				printInspectHuman(w, resp)
				return nil
			})
		},
	}
	tf.register(cmd)
	return cmd
}

func sessionOpenCmd() *cobra.Command {
	var tf sessionTargetFlags
	var tab string
	var section string
	cmd := &cobra.Command{
		Use:          "open",
		Short:        "Open the in-session interactive modal on a target tab or section",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := output.FromCmd(cmd)
			if err != nil {
				return err
			}
			normTab, normSec, err := sessionctl.NormalizeModalTarget(tab, section)
			if err != nil {
				return err
			}
			meta, _, err := tf.resolve(cmd)
			if err != nil {
				return err
			}
			client := sessionctl.NewClient(meta.Socket)
			ctx, cancel := context.WithTimeout(cmdContext(cmd), controlInspectTimeout)
			defer cancel()
			resp, err := client.OpenModal(ctx, sessionctl.OpenModalRequest{
				Tab:     normTab,
				Section: normSec,
			})
			if err != nil {
				return err
			}
			return output.Emit(cmd.OutOrStdout(), format, resp, func(w io.Writer) error {
				if resp.Opened {
					fmt.Fprintf(w, "Opened in-session modal for PID %d\n", resp.PID)
				} else {
					fmt.Fprintf(w, "In-session modal unavailable for PID %d (state %s)\n", resp.PID, resp.State)
				}
				return nil
			})
		},
	}
	tf.register(cmd)
	cmd.Flags().StringVar(&tab, "tab", "", "Modal tab to open (permissions, runtime, usage, sessions, status, ask)")
	cmd.Flags().StringVar(&section, "section", "", "Modal sub-section to select within the target tab")
	return cmd
}

func sessionStageCmd() *cobra.Command {
	var tf sessionTargetFlags
	var cf changeSetFlags
	var openTUI bool
	cmd := &cobra.Command{
		Use:          "stage",
		Short:        "Stage permission or runtime changes without restarting the agent",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := output.FromCmd(cmd)
			if err != nil {
				return err
			}
			cs, err := cf.build(cmd)
			if err != nil {
				return err
			}
			meta, _, err := tf.resolve(cmd)
			if err != nil {
				return err
			}
			if err := validateControlPlanePaths(cs, userHomeDir(), meta.ProjectRoot); err != nil {
				return err
			}
			warnGuardPaths(cmd.ErrOrStderr(), cs, nil, userHomeDir(), meta.ProjectRoot)
			client := sessionctl.NewClient(meta.Socket)
			ctx, cancel := context.WithTimeout(cmdContext(cmd), controlInspectTimeout)
			defer cancel()
			resp, err := client.Stage(ctx, sessionctl.StageRequest{
				ChangeSet: cs,
				OpenModal: openTUI,
			})
			if err != nil {
				return err
			}
			return output.Emit(cmd.OutOrStdout(), format, resp, func(w io.Writer) error {
				fmt.Fprintf(w, "Staged changes for PID %d (hash %s)\n", resp.PID, resp.ChangeSetHash)
				if resp.ModalOpened {
					fmt.Fprintln(w, "Opened in-session modal for human review.")
				}
				return nil
			})
		},
	}
	tf.register(cmd)
	cf.register(cmd)
	cmd.Flags().BoolVar(&openTUI, "open-tui", false, "Open the in-session centered modal to review staged changes")
	return cmd
}

func sessionApplyCmd() *cobra.Command {
	var tf sessionTargetFlags
	var cf changeSetFlags
	var uiBridgeStdin bool
	var quiet bool
	cmd := &cobra.Command{
		Use:          "apply",
		Short:        "Confirm and apply changes, hot-restarting the agent in place",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cs, err := cf.build(cmd)
			if err != nil {
				return err
			}
			var csPtr *session.ChangeSet
			if !cs.IsEmpty() {
				if verr := cs.Validate(); verr != nil {
					return verr
				}
				cp := cs
				cp.Quiet = quiet
				csPtr = &cp
			} else if quiet {
				csPtr = &session.ChangeSet{Quiet: true}
			}
			return runSessionApply(cmd, tf, csPtr, uiBridgeStdin, "Apply current/reloaded configuration")
		},
	}
	tf.register(cmd)
	cf.register(cmd)
	cmd.Flags().BoolVar(&uiBridgeStdin, "ui-bridge-stdin", false, "Read ui-bridge.key confirmation proof from stdin")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "Suppress the in-pane restarting banner during hot restart")
	return cmd
}

func runSessionApply(
	cmd *cobra.Command,
	tf sessionTargetFlags,
	csPtr *session.ChangeSet,
	uiBridgeStdin bool,
	defaultSummary string,
) error {
	format, err := output.FromCmd(cmd)
	if err != nil {
		return err
	}
	meta, stateDir, err := tf.resolve(cmd)
	if err != nil {
		return err
	}
	if csPtr != nil {
		if err := validateControlPlanePaths(*csPtr, userHomeDir(), meta.ProjectRoot); err != nil {
			return err
		}
	}
	client := sessionctl.NewClient(meta.Socket)
	inspectCtx, cancelInspect := context.WithTimeout(cmdContext(cmd), controlInspectTimeout)
	defer cancelInspect()
	resp, err := client.Inspect(inspectCtx)
	if err != nil {
		return err
	}

	effectiveCS := csPtr
	if effectiveCS == nil || effectiveCS.IsEmpty() {
		effectiveCS = resp.Staged
	}
	if effectiveCS != nil {
		projRoot := resp.Meta.ProjectRoot
		if projRoot == "" {
			projRoot = meta.ProjectRoot
		}
		if err := validateControlPlanePaths(*effectiveCS, userHomeDir(), projRoot); err != nil {
			return err
		}
		warnGuardPaths(cmd.ErrOrStderr(), *effectiveCS, resp.Effective.ActiveGuards, userHomeDir(), projRoot)
	}
	summary := formatChangeSetSummary(effectiveCS, resp.Meta.Harness, resp.Available.DefaultHarnessSwitch, defaultSummary)
	key, err := acquireApplyProof(cmd, resp, stateDir, uiBridgeStdin, summary, formatResumeSummary(resp, effectiveCS))
	if err != nil {
		return err
	}

	stagedHash := (session.ChangeSet{}).Hash()
	if resp.Staged != nil {
		stagedHash = resp.Staged.Hash()
	}

	applyCtx, cancelApply := context.WithTimeout(cmdContext(cmd), controlApplyTimeout)
	defer cancelApply()
	var applyResp sessionctl.ApplyResponse
	if csPtr == nil || csPtr.IsEmpty() {
		sendCS := effectiveCS
		if csPtr != nil && csPtr.Quiet {
			var qcs session.ChangeSet
			if sendCS != nil {
				qcs = *sendCS
			}
			qcs.Quiet = true
			sendCS = &qcs
		}
		applyResp, err = client.ApplyReviewed(applyCtx, key, meta.PID, sendCS, stagedHash, stagedHash)
	} else {
		applyResp, err = client.ApplyReviewed(applyCtx, key, meta.PID, csPtr, csPtr.Hash(), "")
	}
	if err != nil {
		return err
	}
	return output.Emit(cmd.OutOrStdout(), format, applyResp, func(w io.Writer) error {
		fmt.Fprintf(w, "Restarted %s (host PID %d, generation %d, child PID %d)\n",
			applyResp.State.Harness, applyResp.PID, applyResp.Generation, applyResp.ChildPID)
		return nil
	})
}

func sessionDiscardCmd() *cobra.Command {
	var tf sessionTargetFlags
	cmd := &cobra.Command{
		Use:          "discard",
		Short:        "Discard any staged changes on an active session",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := output.FromCmd(cmd)
			if err != nil {
				return err
			}
			meta, _, err := tf.resolve(cmd)
			if err != nil {
				return err
			}
			client := sessionctl.NewClient(meta.Socket)
			ctx, cancel := context.WithTimeout(cmdContext(cmd), controlInspectTimeout)
			defer cancel()
			resp, err := client.Discard(ctx)
			if err != nil {
				return err
			}
			return output.Emit(cmd.OutOrStdout(), format, resp, func(w io.Writer) error {
				if resp.Discarded {
					fmt.Fprintf(w, "Discarded staged changes for PID %d\n", resp.PID)
				} else {
					fmt.Fprintf(w, "No staged changes for PID %d\n", resp.PID)
				}
				return nil
			})
		},
	}
	tf.register(cmd)
	return cmd
}

func printInspectHuman(w io.Writer, resp sessionctl.InspectResponse) {
	fmt.Fprintf(w, "PID:           %d (child %d, gen %d, state %s)\n", resp.Meta.PID, resp.ChildPID, resp.Generation, tui.SanitizeText(string(resp.HostState)))
	fmt.Fprintf(w, "Session ID:    %s\n", tui.SanitizeText(resp.Meta.AideSessionID))
	fmt.Fprintf(w, "Harness:       %s", tui.SanitizeText(resp.Effective.Harness))
	if resp.Meta.HarnessSessionID != "" {
		fmt.Fprintf(w, " (%s)", tui.SanitizeText(resp.Meta.HarnessSessionID))
	}
	fmt.Fprintln(w)
	if resp.Effective.Profile != "" {
		fmt.Fprintf(w, "Profile:       %s\n", tui.SanitizeText(resp.Effective.Profile))
	}
	fmt.Fprintf(w, "CWD:           %s\n", tui.SanitizeText(resp.Meta.CWD))
	if resp.Effective.Gateway != "" {
		fmt.Fprintf(w, "Gateway:       %s\n", tui.SanitizeText(resp.Effective.Gateway))
	}
	fmt.Fprintf(w, "Network:       %s\n", tui.SanitizeText(resp.Effective.NetworkMode))
	fmt.Fprintf(w, "Auto-approve:  %t\n", resp.Effective.AutoApprove)
	if len(resp.Effective.ActiveCaps) > 0 {
		names := make([]string, len(resp.Effective.ActiveCaps))
		for i, c := range resp.Effective.ActiveCaps {
			names[i] = tui.SanitizeText(c.Name)
		}
		fmt.Fprintf(w, "Capabilities:  %s\n", strings.Join(names, ", "))
	}
	if len(resp.Effective.ActiveGuards) > 0 {
		guards := make([]string, len(resp.Effective.ActiveGuards))
		for i, g := range resp.Effective.ActiveGuards {
			guards[i] = tui.SanitizeText(g)
		}
		fmt.Fprintf(w, "Guards:        %s\n", strings.Join(guards, ", "))
	}
	if resp.Staged != nil {
		fmt.Fprintf(w, "Staged:        %s (hash %s)\n", tui.SanitizeText(formatChangeSetSummary(resp.Staged, resp.Meta.Harness, resp.Available.DefaultHarnessSwitch, "")), tui.SanitizeText(resp.StagedHash))
	}
}

func validateControlPlanePaths(cs session.ChangeSet, home, projectRoot string) error {
	vars := session.PathVars{Home: home, ProjectRoot: projectRoot}
	for _, p := range cs.ExtraReadable {
		if err := session.CheckControlPlanePath(p, false, vars); err != nil {
			return err
		}
	}
	for _, p := range cs.ExtraWritable {
		if err := session.CheckControlPlanePath(p, true, vars); err != nil {
			return err
		}
	}
	return nil
}

func warnGuardPaths(w io.Writer, cs session.ChangeSet, activeGuards []string, home, projectRoot string) {
	if w == nil {
		return
	}
	vars := session.PathVars{Home: home, ProjectRoot: projectRoot}
	for _, p := range cs.ExtraReadable {
		if warn := session.CheckGuardPathWarning(p, false, activeGuards, vars); warn != "" {
			fmt.Fprintln(w, warn)
		}
	}
	for _, p := range cs.ExtraWritable {
		if warn := session.CheckGuardPathWarning(p, true, activeGuards, vars); warn != "" {
			fmt.Fprintln(w, warn)
		}
	}
}

// runSessionHistoryPicker is a test seam for verifying `aide session history`
// profile resolution, directory re-anchoring, and Launcher.Launch wiring.
var runSessionHistoryPicker = defaultSessionHistoryPicker

// runSessionHistoryLaunch is a test seam for verifying Launcher.Launch arguments.
var runSessionHistoryLaunch = func(l *launcher.Launcher, cwd, agentOverride string) error {
	return l.Launch(cwd, agentOverride, nil, false, false, nil, nil)
}

func sessionHistoryCmd() *cobra.Command {
	var profileFlag string
	var agentFlag string
	cmd := &cobra.Command{
		Use:          "history",
		Short:        "Search and continue conversations across harnesses in the active profile",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				cwd = "."
			}
			homeDir := userHomeDir()
			cfgDir := config.Dir()
			if absCfg, err := filepath.Abs(cfgDir); err == nil {
				cfgDir = absCfg
			}
			cfg, err := config.LoadQuiet(cfgDir, "")
			if err != nil {
				return fmt.Errorf("loading config: %w", err)
			}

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
				return fmt.Errorf("unknown profile %q", profileName)
			}

			selected, picked, err := runSessionHistoryPicker(cmd, cfg, cfgDir, homeDir, cwd, profileName, profileCtx)
			if err != nil {
				return err
			}
			if !picked {
				return nil
			}
			if !harness.IsValidSessionToken(selected.SessionID) {
				return fmt.Errorf("invalid session ID %q", selected.SessionID)
			}
			if d, ok := harness.Lookup(selected.Harness); !ok || !d.EligibleForProfile(profileName) {
				return fmt.Errorf("harness %q is not eligible for profile %q", selected.Harness, profileName)
			}

			targetCWD := cwd
			if strings.TrimSpace(selected.Workspace) != "" {
				resolvedWS, verr := launcher.ValidateContinuationWorkspace(cfg, cfgDir, profileName, selected.Workspace, homeDir)
				if verr != nil {
					return verr
				}
				targetCWD = resolvedWS
				curClean := filepath.Clean(cwd)
				if resolvedCur, cerr := filepath.EvalSymlinks(curClean); cerr == nil && resolvedCur != "" {
					curClean = filepath.Clean(resolvedCur)
				}
				if curClean != targetCWD {
					if err := os.Chdir(targetCWD); err != nil {
						return fmt.Errorf("changing directory to %s: %w", targetCWD, err)
					}
					fmt.Fprintf(cmd.ErrOrStderr(), "Re-anchored to %s (note: your parent shell remains in %s after exit).\n", targetCWD, cwd)
				}
			}

			l := &launcher.Launcher{
				Execer:       &launcher.SyscallExecer{},
				Interactive:  isInteractiveTerminal(os.Stdin) && isInteractiveTerminal(os.Stdout),
				ConsentStore: consent.DefaultStore(),
				ConfigDir:    cfgDir,
				Profile:      profileName,
				Resume:       selected.SessionID,
				ResumeSet:    true,
				Version:      version,
			}
			return runSessionHistoryLaunch(l, targetCWD, selected.Harness)
		},
	}
	cmd.Flags().StringVar(&profileFlag, "profile", "", "Profile to search (defaults to resolved profile for current directory)")
	cmd.Flags().StringVar(&agentFlag, "agent", "", "Override agent/harness used for agent-assisted conversation search")
	return cmd
}

type standaloneConvSearchModel struct {
	inner    convsearch.Model
	selected *transcript.SessionEntry
}

func (m standaloneConvSearchModel) Init() tea.Cmd { return m.inner.Init() }

func (m standaloneConvSearchModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			m.inner.CloseSession()
			return m, tea.Quit
		}
	case convsearch.SelectMsg:
		e := msg.Entry
		m.selected = &e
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
	v := tea.NewView(m.inner.View())
	v.AltScreen = true
	return v
}

func defaultSessionHistoryPicker(
	cmd *cobra.Command,
	cfg *config.Config,
	cfgDir, homeDir, cwd, profileName string,
	profileCtx config.Context,
) (transcript.SessionEntry, bool, error) {
	inFile, inOK := cmd.InOrStdin().(*os.File)
	outFile, outOK := cmd.OutOrStdout().(*os.File)
	if !inOK || !outOK || !isInteractiveTerminal(inFile) || !isInteractiveTerminal(outFile) {
		return transcript.SessionEntry{}, false, fmt.Errorf("%s requires an interactive terminal (TTY)", cmd.CommandPath())
	}

	agentOverride, _ := cmd.Flags().GetString("agent")
	agentOverride = strings.TrimSpace(agentOverride)
	harnessName := launcher.ResolveProfileHarness(cfg, profileName, agentOverride)
	sess := launcher.NewConversationRankerSession(cfg, cfgDir, profileName, homeDir, cwd, nil, nil, agentOverride)
	if sess != nil {
		defer sess.Close()
	}
	ocOpts := launcher.ProfileOpenCodeListOptions(profileCtx, homeDir, nil)

	csModel := convsearch.New(convsearch.Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: profileName,
		CurrentCWD:  cwd,
		HomeDir:     homeDir,
		StateDir:    sessionStateDir(),
		Harness:     harnessName,
		Standalone:  true,
		Session:     sess,
		LoadLocal: func(ctx context.Context) transcript.ListResult {
			return transcript.ListProfileSessions(ctx, transcript.ListOptions{
				Config:      cfg,
				ProfileName: profileName,
				Context:     profileCtx,
				HomeDir:     homeDir,
			})
		},
		LoadOpenCode: func(ctx context.Context) ([]transcript.SessionEntry, error) {
			entries, lerr := transcript.ListOpenCodeSessions(ctx, ocOpts)
			if lerr != nil {
				return nil, lerr
			}
			return transcript.FilterProfileSessions(cfg, profileName, homeDir, entries), nil
		},
	})

	p := tea.NewProgram(
		standaloneConvSearchModel{inner: csModel},
		tea.WithInput(inFile),
		tea.WithOutput(outFile),
		tea.WithContext(cmdContext(cmd)),
	)
	finalModel, err := p.Run()
	if err != nil {
		return transcript.SessionEntry{}, false, err
	}
	if sm, ok := finalModel.(standaloneConvSearchModel); ok && sm.selected != nil {
		return *sm.selected, true, nil
	}
	return transcript.SessionEntry{}, false, nil
}
