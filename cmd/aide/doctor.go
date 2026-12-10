package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/statedir"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/doctorview"
)

// doctorFixHooks are what --fix uses to ask and to run a fix; tests
// replace them.
var doctorFixHooks = struct {
	interactive func() bool
	ask         func(doctor.Finding) bool
	run         func(argv []string) (string, int, error)
}{
	interactive: func() bool { return isInteractiveTerminal(os.Stdin) && isInteractiveTerminal(os.Stderr) },
	ask:         askFix,
	run:         runFixCommand,
}

// runDoctorTUI is a test seam for verifying interactive doctor TUI dispatch
// and final exit code propagation without a real PTY.
var runDoctorTUI = defaultRunDoctorTUI

func doctorCmd() *cobra.Command {
	var sf selectionFlags
	var fix bool
	var noUI bool
	var forceUI bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Report what is wrong with aide's setup here, and how to fix it",
		Long: `Report the profile, sandbox and trust state launch would use in this
directory, then every problem found in it and in the rest of the config,
each with a fix command or steps. It changes nothing and never decrypts
secrets. Exits non-zero only when it finds an error.

To explain a run that already failed, use aide --diagnose.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := output.FromCmd(cmd)
			if err != nil {
				return err
			}
			if _, err := sf.inputs(cmd); err != nil {
				return err
			}
			if fix && forceUI {
				return fmt.Errorf("--ui cannot be combined with --fix")
			}
			interactive := false
			if !fix {
				interactive, err = shouldRunInteractiveTUI(cmd, forceUI, noUI, format)
				if err != nil {
					return err
				}
			}

			r := runDoctor(cmd, &sf)
			var refused error
			if fix {
				if refused = fixRefusal(r); refused == nil {
					r.FixResults = doctor.ApplyFixes(r, doctorFixHooks.interactive(), doctorFixHooks.ask, doctorFixHooks.run,
						func() doctor.Report { return runDoctor(cmd, &sf) })
					results := r.FixResults
					r = runDoctor(cmd, &sf)
					r.FixResults = results
				}
			} else if interactive {
				r, err = runDoctorTUI(cmd, &sf, r)
				if err != nil {
					return err
				}
				if r.HasErrors() {
					return fmt.Errorf("doctor found %d error(s)", r.Counts.Errors)
				}
				return nil
			}

			if err := output.Emit(cmd.OutOrStdout(), format, r, func(w io.Writer) error {
				home, _ := os.UserHomeDir()
				recent := launcher.ScanRecentDiagnose(statedir.CacheRoot(home), time.Now())
				return doctorview.RenderStatic(w, r, recent, staticThemeForWriter(w), terminalWidth(w))
			}); err != nil {
				return err
			}
			if refused != nil {
				return refused
			}
			if r.HasErrors() {
				return fmt.Errorf("doctor found %d error(s)", r.Counts.Errors)
			}
			return nil
		},
	}
	sf.register(cmd, agentFlagUsage)
	cmd.Flags().BoolVar(&fix, "fix", false, "run each finding's fix command, asking before each one")
	cmd.Flags().BoolVar(&noUI, "no-ui", false, "Print static diagnostic report without launching interactive TUI")
	cmd.Flags().BoolVarP(&forceUI, "ui", "i", false, "Force interactive doctor TUI (requires TTY)")
	return cmd
}

func defaultRunDoctorTUI(cmd *cobra.Command, sf *selectionFlags, initial doctor.Report) (doctor.Report, error) {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	rep := initial
	home, _ := os.UserHomeDir()
	cacheDir := statedir.CacheRoot(home)
	activeProfile := ""
	if sf != nil {
		activeProfile = sf.profile
	}
	for {
		var (
			hasPendingRoute bool
			pendingRoute    dashboard.Route
			pendingProfile  string
		)
		finalRep, err := doctorview.Run(ctx, doctorview.RunConfig{
			Input:  cmd.InOrStdin(),
			Output: cmd.OutOrStdout(),
			Config: doctorview.Config{
				Mode:           doctorview.ModeStandalone,
				Theme:          tui.DefaultTheme(),
				Report:         rep,
				RecentDiagnose: launcher.ScanRecentDiagnose(cacheDir, time.Now()),
				ActiveProfile:  activeProfile,
				RunFix: func(fixCtx context.Context, f doctor.Finding) (string, int, error) {
					return doctor.RunFixCommand(fixCtx, f.Fix.Argv)
				},
				Reload: func(_ context.Context) (doctor.Report, error) {
					return runDoctor(cmd, sf), nil
				},
				OnOpenRoute: func(f doctor.Finding) tea.Cmd {
					route, ok := dashboard.RouteForDoctorFinding(f.ID)
					if !ok {
						return nil
					}
					hasPendingRoute = true
					pendingRoute = route
					pendingProfile = f.Profile
					return tea.Quit
				},
				OnOpenEditor: tui.OpenEditorCmd,
			},
		})
		if err != nil {
			return finalRep, err
		}
		if !hasPendingRoute {
			return finalRep, nil
		}
		if err := runStandaloneDashboard(cmd, pendingRoute, false, false, pendingProfile); err != nil {
			return finalRep, err
		}
		rep = runDoctor(cmd, sf)
	}
}

// fixRefusal says why --fix must not run at all.
func fixRefusal(r doctor.Report) error {
	return doctor.FixRefusal(r)
}

// formatFixPrompt writes one fix confirmation prompt to w with terminal-safe text.
func formatFixPrompt(w io.Writer, f doctor.Finding) {
	fmt.Fprintf(w, "\n%s\n  run: %s\n", tui.SanitizeText(f.Message), tui.SanitizeText(doctor.ShellJoin(f.Fix.Argv)))
	if f.Source != "" {
		fmt.Fprintf(w, "  changes: %s (%s)\n", tui.SanitizeText(f.Source), tui.SanitizeText(f.Layer))
	}
	for _, s := range f.Fix.SideEffects {
		fmt.Fprintf(w, "  also: %s\n", tui.SanitizeText(s))
	}
	if f.WidensAccess {
		fmt.Fprintln(w, "  this widens what the agent can reach")
	}
	fmt.Fprint(w, "Apply? [y/N] ")
}

// askFix shows one fix and asks for a yes on the terminal.
func askFix(f doctor.Finding) bool {
	formatFixPrompt(os.Stderr, f)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(line), "y")
}

// runFixCommand runs an aide command with this binary, stdin closed and
// output captured.
func runFixCommand(argv []string) (string, int, error) {
	return doctor.RunFixCommand(context.Background(), argv)
}

// runDoctor builds the report via launcher.EvaluateDoctor. It never fails:
// problems, including a config that does not load, become findings.
func runDoctor(cmd *cobra.Command, sf *selectionFlags) doctor.Report {
	home, _ := os.UserHomeDir()
	env, loadErr := cmdEnv(cmd)
	var inputs launcher.SelectionInputs
	if sf != nil && cmd != nil {
		if in, err := sf.inputs(cmd); err == nil {
			inputs = in
		}
	}
	profile := ""
	if sf != nil {
		profile = sf.profile
	}
	opts := launcher.DoctorOptions{
		Version:   version,
		CWD:       env.CWD(),
		HomeDir:   home,
		ConfigDir: config.Dir(),
		StateDir:  statedir.Dir(home),
		Profile:   profile,
		Inputs:    inputs,
		ConfigErr: loadErr,
	}
	if loadErr == nil {
		opts.Config = env.Config()
	}
	return launcher.EvaluateDoctor(opts)
}
