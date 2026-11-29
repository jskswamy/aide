package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jskswamy/aide/internal/rtk"
	"github.com/jskswamy/aide/internal/usage"
)

// rtkBackend lives here, not in internal/rtk, so the capability package
// (which imports internal/rtk) does not pull in internal/usage.
var rtkBackend = usage.Backend{
	Name:        "rtk",
	Binary:      "rtk",
	InstallHint: "rtk not found on PATH — install it: https://github.com/rtk-ai/rtk",
}

func rtkCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rtk",
		Short: "Report rtk token savings per aide profile",
	}
	cmd.AddCommand(rtkGainCmd())
	return cmd
}

func rtkGainCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gain [--profile NAME [rtk-gain-args...]]",
		Short: "Show rtk savings per profile, outside aide, and in total",
		Long: "With no arguments, show one row per profile's rtk database, a row for\n" +
			"usage recorded outside aide, and a total. With --profile, run rtk's own\n" +
			"rtk gain on that profile's database and pass every following argument\n" +
			"through. Run it outside an aide session: inside one, other profiles'\n" +
			"databases are not readable.",
		Example: "  aide rtk gain\n" +
			"  aide rtk gain --profile work --graph\n" +
			"  aide rtk gain --profile work --history",
		DisableFlagParsing: true, // rtk gain flags pass through
		SilenceErrors:      true, // RunE owns all error output
		RunE: func(cmd *cobra.Command, args []string) error {
			err := runRtkGain(cmd, args)
			var nf *usage.NotFoundError
			var ee *usage.ExitError
			switch {
			case err == nil:
			case errors.As(err, &nf):
				fmt.Fprintln(cmd.ErrOrStderr(), err.Error())
			case errors.As(err, &ee):
				// rtk's own stderr already reached the user.
			default:
				fmt.Fprintf(cmd.ErrOrStderr(), "aide rtk gain: %v\n", err)
			}
			return err
		},
	}
	cmd.ValidArgsFunction = func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 && args[len(args)-1] == "--profile" {
			return profileNamesForCompletion(), cobra.ShellCompDirectiveNoFileComp
		}
		return nil, cobra.ShellCompDirectiveDefault
	}
	return cmd
}

// parseRtkGainArgs returns the --profile name ("" for the table) and
// the arguments for rtk gain. --profile must come first.
func parseRtkGainArgs(args []string) (profile string, rest []string, help bool, err error) {
	if len(args) == 0 {
		return "", nil, false, nil
	}
	switch a := args[0]; {
	case a == "-h" || a == "--help":
		return "", nil, true, nil
	case a == "--profile":
		if len(args) < 2 || strings.HasPrefix(args[1], "-") {
			return "", nil, false, errors.New("--profile requires a name")
		}
		profile, rest = args[1], args[2:]
	case strings.HasPrefix(a, "--profile="):
		profile, rest = strings.TrimPrefix(a, "--profile="), args[1:]
		if profile == "" {
			return "", nil, false, errors.New("--profile requires a name")
		}
	default:
		return "", nil, false, fmt.Errorf("%s needs --profile", a)
	}
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	return profile, rest, false, nil
}

func runRtkGain(cmd *cobra.Command, args []string) error {
	profile, rest, help, err := parseRtkGainArgs(args)
	if err != nil {
		return err
	}
	if help {
		return cmd.Help()
	}
	if _, err := exec.LookPath(rtkBackend.Binary); err != nil {
		return &usage.NotFoundError{Backend: rtkBackend}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if profile == "" {
		srcs, err := rtk.Sources(home, runtime.GOOS)
		if err != nil {
			return err
		}
		run := func(args, env []string, stdout, stderr io.Writer) error {
			return usage.Run(rtkBackend, args, env, nil, stdout, stderr)
		}
		rows, total := rtk.Collect(srcs, run, os.Environ())
		rtk.WriteTable(cmd.OutOrStdout(), rows, total)
		return nil
	}
	env, err := cmdEnv(cmd)
	if err != nil {
		return err
	}
	if _, err := usage.ResolveProfile(env.Config(), profile); err != nil {
		return err
	}
	if data := rtk.DataDir(home, runtime.GOOS); !exists(data) {
		return fmt.Errorf("no rtk data dir at %s; run rtk gain once outside aide", data)
	}
	dir := rtk.ProfileDir(home, runtime.GOOS, profile)
	if _, err := os.Stat(filepath.Join(dir, "history.db")); dir == "" || err != nil {
		return fmt.Errorf("no rtk history for profile %q yet", profile)
	}
	childEnv := rtk.WithEnv(os.Environ(), rtk.SessionEnv(dir))
	return usage.Run(rtkBackend, append([]string{"gain"}, rest...), childEnv,
		cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}
