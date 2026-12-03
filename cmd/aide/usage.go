// cmd/aide/usage.go
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui/usageview"
	"github.com/jskswamy/aide/internal/usage"
)

// Test seams for verifying interactive TUI dispatch without a real PTY.
var (
	runUsageTUI           = usageview.Run
	usageIsInteractiveTTY = func(in io.Reader, out io.Writer) bool {
		inFile, inOK := in.(*os.File)
		outFile, outOK := out.(*os.File)
		return inOK && outOK && isInteractiveTerminal(inFile) && isInteractiveTerminal(outFile)
	}
)

// usageCmd returns the `aide usage` command: an interactive cached Usage TUI
// on a TTY, or a thin passthrough to ccusage when piped, passed --raw, or given
// explicit ccusage arguments.
func usageCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "usage [aide-flags] [--] [ccusage-args...]",
		Short: "Inspect AI spend & tokens (interactive TUI or ccusage passthrough)",
		Long: "Inspect AI spend and token usage scoped to aide's active profile or across all profiles.\n" +
			"On an interactive terminal, bare `aide usage` opens a cached 4-view TUI.\n" +
			"Use --raw, pipe output, or pass explicit ccusage arguments for direct ccusage passthrough.\n" +
			"Run --setup to label isolated pi stores before using --all for pi reports.\n" +
			"Flags after -- belong to ccusage, including --help and --all.",
		Example: "  aide usage\n" +
			"  aide usage --all\n" +
			"  aide usage --profile work --refresh\n" +
			"  aide usage --raw\n" +
			"  aide usage daily --json\n" +
			"  aide usage --profile work blocks --active\n" +
			"  aide usage --setup --force\n" +
			"  aide usage -- --help",
		DisableFlagParsing: true, // ccusage flags pass through
		SilenceErrors:      true, // RunE owns all error output
		RunE: func(cmd *cobra.Command, args []string) error {
			err := runUsage(cmd, args)
			var nf *usage.NotFoundError
			var ee *usage.ExitError
			switch {
			case err == nil:
			case errors.As(err, &nf):
				// Print the install hint here; SilenceErrors keeps
				// cobra from printing it again, and main.go's
				// ExitCode convention turns the return into exit 1.
				fmt.Fprintln(cmd.ErrOrStderr(), err.Error())
			case errors.As(err, &ee):
				// Print nothing: the child process's own stderr
				// already reached the user; only its exit code
				// passes through.
			default:
				// main.go prints nothing for this silenced leaf, so
				// RunE must report every other failure itself —
				// config-load or profile-resolve errors.
				fmt.Fprintf(cmd.ErrOrStderr(), "aide usage: %v\n", err)
			}
			return err
		},
	}
	cmd.Flags().Bool("all", false, "Report across all existing profile data")
	cmd.Flags().String("profile", "", "Report for a named profile")
	cmd.Flags().Bool("raw", false, "Bypass the interactive TUI and pass through to ccusage")
	cmd.Flags().Bool("refresh", false, "Force-refresh cached usage data for the selected scope")
	cmd.Flags().Bool("setup", false, "Write or refresh ccusage pi stores and exit")
	cmd.Flags().Bool("force", false, "With --setup, write without interactive confirmation")
	cmd.Flags().BoolP("help", "h", false, "Help for usage (use -- --help for ccusage help)")
	// Cobra skips flag-value completion when flag parsing is disabled.
	cmd.ValidArgsFunction = func(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		completingProfile := len(args) > 0 && args[len(args)-1] == "--profile"
		prefix := args
		if completingProfile {
			prefix = args[:len(args)-1]
		}
		_, reportArgs, err := parseUsageArgs(prefix)
		if err != nil || len(reportArgs) != 0 {
			return nil, cobra.ShellCompDirectiveDefault
		}
		if completingProfile {
			return profileNamesForCompletion(), cobra.ShellCompDirectiveNoFileComp
		}
		if strings.HasPrefix(toComplete, "--profile=") {
			names := profileNamesForCompletion()
			for i := range names {
				names[i] = "--profile=" + names[i]
			}
			return names, cobra.ShellCompDirectiveNoFileComp
		}
		return nil, cobra.ShellCompDirectiveDefault
	}
	return cmd
}

type usageOptions struct {
	all          bool
	profile      string
	raw          bool
	refresh      bool
	setup        bool
	force        bool
	help         bool
	refreshCache bool
	configDir    string
	stateDir     string
	allProfiles  bool
	forceRefresh bool
}

// parseUsageArgs consumes aide flags only before the first ccusage argument.
// Hidden worker flags (--config-dir, --state-dir, --all-profiles, --force-refresh)
// are recognized only after --refresh-cache has been seen so they never collide
// with ccusage passthrough flags.
func parseUsageArgs(args []string) (usageOptions, []string, error) {
	var opts usageOptions
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--all":
			opts.all = true
		case arg == "--raw":
			opts.raw = true
		case arg == "--refresh":
			opts.refresh = true
		case arg == "--setup":
			opts.setup = true
		case arg == "--force":
			opts.force = true
		case arg == "--refresh-cache":
			opts.refreshCache = true
		case arg == "--help" || arg == "-h":
			opts.help = true
		case arg == "--profile" || strings.HasPrefix(arg, "--profile="):
			val, next, err := parseFlagValue(args, i, "--profile", "a name")
			if err != nil {
				return opts, nil, err
			}
			opts.profile = val
			i = next
		case opts.refreshCache && (arg == "--config-dir" || strings.HasPrefix(arg, "--config-dir=")):
			val, next, err := parseFlagValue(args, i, "--config-dir", "a path")
			if err != nil {
				return opts, nil, err
			}
			opts.configDir = val
			i = next
		case opts.refreshCache && (arg == "--state-dir" || strings.HasPrefix(arg, "--state-dir=")):
			val, next, err := parseFlagValue(args, i, "--state-dir", "a path")
			if err != nil {
				return opts, nil, err
			}
			opts.stateDir = val
			i = next
		case opts.refreshCache && arg == "--all-profiles":
			opts.allProfiles = true
		case opts.refreshCache && arg == "--force-refresh":
			opts.forceRefresh = true
		default:
			return opts, args[i:], nil
		}
		if err := checkMutuallyExclusiveScopes(opts); err != nil {
			return opts, nil, err
		}
	}
	return opts, nil, nil
}

func parseFlagValue(args []string, i int, flagName, want string) (string, int, error) {
	arg := args[i]
	var val string
	if arg == flagName {
		i++
		if i == len(args) || strings.HasPrefix(args[i], "-") {
			return "", i, fmt.Errorf("%s requires %s", flagName, want)
		}
		val = args[i]
	} else {
		val = strings.TrimPrefix(arg, flagName+"=")
	}
	if val == "" {
		return "", i, fmt.Errorf("%s requires %s", flagName, want)
	}
	return val, i, nil
}

func checkMutuallyExclusiveScopes(opts usageOptions) error {
	count := 0
	if opts.all {
		count++
	}
	if opts.profile != "" {
		count++
	}
	if opts.allProfiles {
		count++
	}
	if count > 1 {
		return fmt.Errorf("--all, --profile, and --all-profiles are mutually exclusive")
	}
	return nil
}

func validateUsageOptions(opts usageOptions, reportArgs []string) error {
	if err := checkMutuallyExclusiveScopes(opts); err != nil {
		return err
	}
	if opts.force && !opts.setup {
		return fmt.Errorf("--force requires --setup")
	}
	if opts.setup && (opts.all || opts.profile != "" || opts.allProfiles || opts.raw || opts.refresh || opts.refreshCache || len(reportArgs) != 0) {
		return fmt.Errorf("--setup does not accept scope flags, mode flags, or report arguments")
	}
	if opts.refreshCache && (opts.raw || opts.refresh || len(reportArgs) != 0) {
		return fmt.Errorf("--refresh-cache cannot be combined with --raw, --refresh, or report arguments")
	}
	if opts.raw && opts.refresh {
		return fmt.Errorf("--raw and --refresh are mutually exclusive")
	}
	if opts.raw && len(reportArgs) != 0 {
		return fmt.Errorf("--raw cannot be combined with report arguments")
	}
	if opts.refresh && len(reportArgs) != 0 {
		return fmt.Errorf("--refresh cannot be combined with report arguments")
	}
	return nil
}

// runUsage resolves the requested mode and scope and dispatches to the cache
// refresher, interactive usageview TUI, or ccusage passthrough.
func runUsage(cmd *cobra.Command, args []string) error {
	opts, reportArgs, err := parseUsageArgs(args)
	if err != nil {
		return err
	}
	if opts.help {
		return cmd.Help()
	}
	if err := validateUsageOptions(opts, reportArgs); err != nil {
		return err
	}
	if opts.refreshCache {
		return runRefreshCache(cmd, opts)
	}

	env, err := cmdEnv(cmd)
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	b := usage.DefaultBackend()
	if opts.setup {
		if b.Setup == nil {
			return fmt.Errorf("backend %s has no setup step", b.Name)
		}
		return b.Setup(env.Config(), home, cmd.InOrStdin(), cmd.OutOrStdout(), opts.force, isStdinTTY())
	}

	// Interactive standalone TUI or non-TTY synchronous --refresh when no
	// passthrough args or --raw flag were provided.
	if !opts.raw && len(reportArgs) == 0 {
		scope, err := resolveUsageScope(env.Config(), env.CWD(), opts)
		if err != nil {
			return err
		}
		stateDir := sessionctl.DefaultStateDir(home)
		if usageIsInteractiveTTY(cmd.InOrStdin(), cmd.OutOrStdout()) {
			return runStandaloneUsageTUI(cmd, env.Config(), b, stateDir, home, scope, opts.refresh)
		}
		if opts.refresh {
			return runSyncRefresh(cmd, env.Config(), b, stateDir, home, scope)
		}
	}

	var scopeEnv []string
	switch {
	case opts.all:
		scopeEnv = usage.AllEnv(b, env.Config(), home, cmd.ErrOrStderr())
	case opts.profile != "":
		ctx, err := usage.ResolveProfile(env.Config(), opts.profile)
		if err != nil {
			return err
		}
		scopeEnv = usage.ProfileEnv(b, ctx, home)
	default:
		_, ctx, err := usage.ResolveCWDProfile(env.Config(), env.CWD())
		if err != nil {
			return err
		}
		scopeEnv = usage.ProfileEnv(b, ctx, home)
	}
	childEnv := append(usage.ScrubEnv(os.Environ(), b), scopeEnv...)
	childArgs := passthroughArgs(reportArgs)
	if !opts.all && b.ProfileConfig != nil {
		var cleanup func()
		childArgs, cleanup, err = b.ProfileConfig(childArgs, scopeEnv)
		if err != nil {
			return err
		}
		if cleanup != nil {
			defer cleanup()
		}
	}
	return usage.Run(b, childArgs, childEnv,
		cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
}

func resolveUsageScope(cfg *config.Config, cwd string, opts usageOptions) (usage.Scope, error) {
	switch {
	case opts.all:
		return usage.Scope{Kind: usage.ScopeAll}, nil
	case opts.profile != "":
		if _, err := usage.ResolveProfile(cfg, opts.profile); err != nil {
			return usage.Scope{}, err
		}
		return usage.Scope{Kind: usage.ScopeProfile, Profile: opts.profile}, nil
	default:
		name, _, err := usage.ResolveCWDProfile(cfg, cwd)
		if err != nil {
			return usage.Scope{}, err
		}
		return usage.Scope{Kind: usage.ScopeProfile, Profile: name}, nil
	}
}

func runStandaloneUsageTUI(cmd *cobra.Command, cfg *config.Config, b usage.Backend, stateDir, home string, scope usage.Scope, forceRefresh bool) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	interval, enabled := cfg.UsageRefreshInterval()
	if !enabled {
		interval = 0
	}
	var onSetupPi func() error
	if b.Setup != nil {
		onSetupPi = func() error {
			var out bytes.Buffer
			return b.Setup(cfg, home, strings.NewReader("y\n"), &out, true, false)
		}
	}
	profileList := slices.Sorted(maps.Keys(cfg.Contexts))
	if scope.Kind == usage.ScopeProfile && scope.Profile != "" && !slices.Contains(profileList, scope.Profile) {
		profileList = append(profileList, scope.Profile)
		slices.Sort(profileList)
	}
	return runUsageTUI(ctx, usageview.RunConfig{
		Config: usageview.Config{
			Mode:                usageview.ModeStandalone,
			StateDir:            stateDir,
			ConfigDir:           config.Dir(),
			HomeDir:             home,
			InitialScope:        scope,
			ProfileList:         profileList,
			RefreshInterval:     interval,
			ForceInitialRefresh: forceRefresh,
			OnSetupPi:           onSetupPi,
		},
		Input:  cmd.InOrStdin(),
		Output: cmd.OutOrStdout(),
	})
}

func runSyncRefresh(cmd *cobra.Command, cfg *config.Config, b usage.Backend, stateDir, home string, scope usage.Scope) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	rep, err := usage.RefreshScope(ctx, usage.RefreshScopeOptions{
		StateDir:     stateDir,
		ConfigDir:    config.Dir(),
		HomeDir:      home,
		Config:       cfg,
		Scope:        scope,
		ForceRefresh: true,
		Backend:      &b,
	})
	if rep.Unavailable != "" {
		return &usage.NotFoundError{Backend: b}
	}
	if err != nil {
		return err
	}
	scopeLabel := "all"
	if scope.Kind == usage.ScopeProfile {
		scopeLabel = scope.Profile
	}
	fmt.Fprintf(cmd.OutOrStdout(), "usage: refreshed %s ($%.2f, %s tokens)\n",
		scopeLabel, rep.TotalCostUSD, usage.FormatCount(rep.TotalTokens))
	return nil
}

// runRefreshCache handles the hidden one-shot `aide usage --refresh-cache` worker.
// It bypasses cmdEnv and calls config.LoadQuiet(configDir, "") directly so CWD
// project configs and stderr migration nudges never interfere.
func runRefreshCache(cmd *cobra.Command, opts usageOptions) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cfgDir := opts.configDir
	if cfgDir == "" {
		cfgDir = config.Dir()
	}
	stateDir := opts.stateDir
	if stateDir == "" {
		stateDir = sessionctl.DefaultStateDir(home)
	}
	cfg, err := config.LoadQuiet(cfgDir, "")
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}

	refreshOpts := usage.RefreshScopeOptions{
		StateDir:     stateDir,
		ConfigDir:    cfgDir,
		HomeDir:      home,
		Config:       cfg,
		ForceRefresh: opts.forceRefresh,
	}
	if opts.allProfiles {
		return usage.RefreshAllProfiles(ctx, refreshOpts)
	}
	if opts.profile != "" {
		if _, err := usage.ResolveProfile(cfg, opts.profile); err != nil && opts.profile != config.DefaultProfileName {
			return err
		}
		refreshOpts.Scope = usage.Scope{Kind: usage.ScopeProfile, Profile: opts.profile}
	} else {
		refreshOpts.Scope = usage.Scope{Kind: usage.ScopeAll}
	}
	_, err = usage.RefreshScope(ctx, refreshOpts)
	return err
}

// passthroughArgs normalizes the ccusage arg vector: one leading "--"
// (the conventional end-of-flags separator) is stripped, and an empty
// result becomes ["daily"] so bare `aide usage` runs the daily
// report.
func passthroughArgs(args []string) []string {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return []string{"daily"}
	}
	return args
}
