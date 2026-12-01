package main

// Pre-initialize Lipgloss dark background polarity before bubbletea's init().
import _ "github.com/jskswamy/aide/internal/tui/darkbg"

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strings"

	"github.com/jskswamy/aide/internal/consent"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/ui"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

type launchRunner func(l *launcher.Launcher, cwd, agentOverride string, args []string, cleanEnv, resolve bool, withCaps, withoutCaps []string) error

func main() {
	os.Exit(runMain(buildRootCmd(nil)))
}

func buildRootCmd(runLaunch launchRunner) *cobra.Command {
	if runLaunch == nil {
		runLaunch = func(l *launcher.Launcher, cwd, agentOverride string, args []string, cleanEnv, resolve bool, withCaps, withoutCaps []string) error {
			return l.Launch(cwd, agentOverride, args, cleanEnv, resolve, withCaps, withoutCaps)
		}
	}

	var sf selectionFlags
	var cleanEnv bool
	var yolo bool
	var noYolo bool
	var autoApprove bool
	var noAutoApprove bool
	var resolve bool
	var withCaps []string
	var withoutCaps []string
	var ignoreProjectConfig bool
	var unrestrictedNetwork bool
	var variantFlag []string
	var autoYes bool
	var diagnose bool
	var diagnoseTrace bool
	var noSessionHost bool
	var resumeID string

	rootCmd := &cobra.Command{
		Use:   "aide [flags] [-- agent-args...]",
		Short: "Universal Coding Agent Context Manager",
		Long: `aide resolves context, decrypts secrets, and launches your coding agent
with the right environment. Without a config file, it auto-detects
agents on your PATH.

If the agent dies with a cryptic message, re-run with --diagnose to
write a redacted, GitHub-pasteable report to
~/.cache/aide/diagnose/. Add --diagnose-trace on macOS to also
capture sandbox-deny events from the failed run.`,
		Version:            version,
		DisableFlagParsing: false,
		SilenceUsage:       true,
		SilenceErrors:      true,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 && !cmd.Flags().Changed("resume") && cmd.ArgsLenAtDash() != 0 {
				return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("getting working directory: %w", err)
			}

			resumeSet := cmd.Flags().Changed("resume")
			if resumeSet {
				resumeID, args = normalizeResumeArgs(cmd, resumeID, args)
			}

			variantOverrides, verr := parseVariantFlag(variantFlag, withCaps)
			if verr != nil {
				return verr
			}
			sel, serr := sf.inputs(cmd)
			if serr != nil {
				return serr
			}

			l := &launcher.Launcher{
				Execer:              &launcher.SyscallExecer{},
				Yolo:                yolo || autoApprove,
				NoYolo:              noYolo || noAutoApprove,
				IgnoreProjectConfig: ignoreProjectConfig,
				UnrestrictedNetwork: unrestrictedNetwork,
				VariantOverrides:    variantOverrides,
				AutoYes:             autoYes,
				Interactive:         isInteractiveTerminal(os.Stdin) && isInteractiveTerminal(os.Stdout),
				ConsentStore:        consent.DefaultStore(),
				Diagnose:            diagnose || diagnoseTrace,
				DiagnoseTrace:       diagnoseTrace,
				NoSessionHost:       noSessionHost,
				Version:             version,
				Commit:              commit,
				BuildDate:           date,
				Profile:             sf.profile,
				Credentials:         sel.Credentials,
				CredentialsSet:      sel.CredentialsSet,
				Auth:                sel.Auth,
				Resume:              resumeID,
				ResumeSet:           resumeSet,
			}

			return runLaunch(l, cwd, sf.agent, args, cleanEnv, resolve, withCaps, withoutCaps)
		},
	}

	rootCmd.SetVersionTemplate("aide " + version + " (commit: " + commit + ", built: " + date + ")\n")

	sf.register(rootCmd, "Override which agent (harness) to launch, for this run only")
	rootCmd.Flags().BoolVar(&cleanEnv, "clean-env", false, "Start agent with only essential environment variables")
	rootCmd.Flags().BoolVar(&yolo, "yolo", false, "Launch agent with skip-permissions (agent-specific, sandbox still applies)")
	rootCmd.Flags().BoolVar(&noYolo, "no-yolo", false, "Disable yolo mode (overrides config and --yolo flag)")
	_ = rootCmd.Flags().MarkHidden("yolo")
	_ = rootCmd.Flags().MarkHidden("no-yolo")
	rootCmd.Flags().BoolVar(&autoApprove, "auto-approve", false, "Run agent without permission checks (sandbox still applies)")
	rootCmd.Flags().BoolVar(&noAutoApprove, "no-auto-approve", false, "Override config: require permission checks")
	rootCmd.Flags().StringSliceVar(&withCaps, "with", nil, "Activate capabilities for this session (e.g., --with k8s,docker)")
	rootCmd.Flags().StringSliceVar(&withoutCaps, "without", nil, "Disable context capabilities for this session")
	rootCmd.Flags().BoolVar(&ignoreProjectConfig, "ignore-project-config", false, "Launch without applying .aide.yaml")
	rootCmd.Flags().BoolVarP(&unrestrictedNetwork, "unrestricted-network", "N", false,
		"Allow unrestricted network access, ignoring config port rules")
	rootCmd.Flags().BoolVar(&diagnose, "diagnose", false, "wrap the run and write a redacted post-mortem on exit (to check setup before a run, use aide doctor)")
	rootCmd.Flags().BoolVar(&diagnoseTrace, "diagnose-trace", false, "implies --diagnose; also capture macOS sandbox denials (Darwin only)")
	rootCmd.Flags().BoolVar(&noSessionHost, "no-session-host", false, "Disable the interactive PTY session host and run the agent directly")
	rootCmd.Flags().StringSliceVar(&variantFlag, "variant", nil,
		"Pin variants for capabilities in --with (format: capability=variant). Repeatable. Must match a --with capability.")
	rootCmd.Flags().BoolVar(&autoYes, "yes", false, "Auto-approve variant consent prompts (non-interactive workflows).")
	rootCmd.Flags().StringVar(&resumeID, "resume", "", "Resume a previous aide or harness session (optionally pass a session ID, or 'latest')")
	rootCmd.Flags().Lookup("resume").NoOptDefVal = "latest"
	rootCmd.PersistentFlags().BoolVar(&resolve, "resolve", false, "Show detailed startup info")

	registerCommands(rootCmd)

	_ = rootCmd.RegisterFlagCompletionFunc("with", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return capabilityNamesForCompletion(), cobra.ShellCompDirectiveNoFileComp
	})
	_ = rootCmd.RegisterFlagCompletionFunc("without", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return capabilityNamesForCompletion(), cobra.ShellCompDirectiveNoFileComp
	})

	output.RegisterFlag(rootCmd)
	return rootCmd
}

// normalizeResumeArgs promotes a space-separated session ID argument
// (`aide --resume <id>`) into resumeFlag when pflag's NoOptDefVal defaulted it
// to "latest". Arguments after `--` or multi-word prompts are left in args.
func normalizeResumeArgs(cmd *cobra.Command, resumeFlag string, args []string) (string, []string) {
	if resumeFlag == "latest" && len(args) > 0 {
		dash := cmd.ArgsLenAtDash()
		if (dash == -1 || dash > 0) && !strings.HasPrefix(args[0], "-") && !strings.ContainsAny(args[0], " \t\r\n") {
			return args[0], args[1:]
		}
	}
	return resumeFlag, args
}

// runMain executes cmd and returns the process exit code. Extracted
// from main() so the error-formatting/exit-code logic is unit
// testable without a real os.Exit call.
func runMain(cmd *cobra.Command) int {
	leaf, err := cmd.ExecuteC()
	if err == nil {
		return 0
	}
	if leaf != nil && leaf.SilenceErrors && leaf != cmd {
		// The leaf command (not root) explicitly opted into total
		// silence on error (e.g. promptCmd, for Starship's contract
		// that this command never writes to stderr). Root's own
		// SilenceErrors exists only to suppress cobra's built-in
		// print so PrintError below can run instead — it doesn't
		// mean "no output ever" the way a leaf's own flag does.
		var ee interface{ ExitCode() int }
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 1
	}
	format, ferr := output.FromCmd(cmd)
	if ferr != nil {
		// --format itself held an invalid value; err below already
		// says so. Fall back to human so it's readable at all.
		format = output.Human
	}
	output.PrintError(cmd.ErrOrStderr(), format, err)
	var ee interface{ ExitCode() int }
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 1
}

// parseVariantFlag turns ["python=uv", "node=pnpm"] into a map keyed
// by capability name. Returns an error if a capability is not active
// in activeCaps, or an entry is malformed.
func parseVariantFlag(raw []string, activeCaps []string) (map[string][]string, error) {
	active := make(map[string]bool, len(activeCaps))
	for _, c := range activeCaps {
		active[c] = true
	}
	out := make(map[string][]string)
	for _, entry := range raw {
		parts := strings.SplitN(entry, "=", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return nil, fmt.Errorf("--variant %q: expected capability=variant", entry)
		}
		capName, variant := parts[0], parts[1]
		if !active[capName] {
			return nil, fmt.Errorf("--variant %s=%s requires --with %s", capName, variant, capName)
		}
		out[capName] = append(out[capName], variant)
	}
	return out, nil
}

// effectiveBannerStyle is a thin forwarder to ui.EffectiveBannerStyle,
// kept in package main so CLI-layer callsites and tests can invoke it
// without an extra import. See ui.EffectiveBannerStyle for semantics.
func effectiveBannerStyle(preference string, isTTY bool, explicitOverride string) string {
	return ui.EffectiveBannerStyle(preference, isTTY, explicitOverride)
}

// isInteractiveTerminal reports whether f is connected to a terminal (TTY).
// Returns false for nil, pipes, redirected files, and /dev/null (which has
// os.ModeCharDevice set despite not being a TTY).
func isInteractiveTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	fd := f.Fd()
	if fd > math.MaxInt {
		return false
	}
	return term.IsTerminal(int(fd))
}
