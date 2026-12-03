package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/mux"
	"github.com/jskswamy/aide/internal/output"
	"github.com/spf13/cobra"
)

func muxCmd() *cobra.Command {
	var wireInit bool
	var force bool
	supported := strings.Join(mux.ValidMuxNames(), ", ")
	cmd := &cobra.Command{
		Use:   "mux <name> <install|remove|status>",
		Short: "Install, remove, or check native terminal multiplexer integrations",
		Long: fmt.Sprintf(`Manage native keybindings and UI bridges for supported terminal multiplexers:
  %s

Examples:
  aide mux rex install
  aide mux herdr install
  aide mux tmux install
  aide mux wezterm install
  aide mux zellij install
  aide mux kitty install
  aide mux tmux remove`, supported),
		Args:         cobra.ExactArgs(2),
		SilenceUsage: true,
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 0 {
				return mux.ValidMuxNames(), cobra.ShellCompDirectiveNoFileComp
			}
			if len(args) == 1 {
				return []string{"install", "remove", "status"}, cobra.ShellCompDirectiveNoFileComp
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			muxName, action := args[0], args[1]
			if !mux.IsValidMux(muxName) {
				return fmt.Errorf("unknown multiplexer %q (supported: %s)", muxName, supported)
			}
			return runMuxAction(cmd, muxName, action, wireInit, force)
		},
	}
	cmd.Flags().BoolVar(&wireInit, "wire", false, "For rex install, wire a guarded loadfile loader for aide.setup() into init.lua (or $REX_CONFIG)")
	cmd.Flags().BoolVar(&force, "force", false, "Install even if disabled in config.yaml or key conflicts exist")
	return cmd
}

func runMuxAction(cmd *cobra.Command, muxName, action string, wireInit, force bool) error {
	format, err := output.FromCmd(cmd)
	if err != nil {
		return err
	}
	opts := mux.Options{
		HomeDir:  userHomeDir(),
		Getenv:   os.Getenv,
		WireInit: wireInit,
		Force:    force,
	}
	if cfg, lerr := config.Load(config.Dir(), ""); lerr == nil && cfg != nil && cfg.Mux != nil {
		if mc, ok := cfg.Mux[muxName]; ok {
			muxCfg := mc
			opts.MuxConfig = &muxCfg
		}
	}

	var res mux.ActionResult
	switch action {
	case "install":
		res, err = mux.Install(muxName, opts)
	case "remove":
		res, err = mux.Remove(muxName, opts)
	case "status":
		res, err = mux.Status(muxName, opts)
	default:
		return fmt.Errorf("unknown mux action %q (want install, remove, or status)", action)
	}
	if err != nil {
		return err
	}

	return output.Emit(cmd.OutOrStdout(), format, res, func(w io.Writer) error {
		printMuxActionHuman(w, res)
		return nil
	})
}

func printMuxActionHuman(w io.Writer, res mux.ActionResult) {
	switch res.Action {
	case "install":
		if !res.Installed {
			if res.Instructions != "" {
				fmt.Fprintln(w, res.Instructions)
			}
			return
		}
		fmt.Fprintf(w, "Installed %s integration\n", res.Mux)
		for _, f := range res.Files {
			fmt.Fprintf(w, "  file: %s\n", f)
		}
		if res.Instructions != "" {
			fmt.Fprintln(w, res.Instructions)
		}
	case "remove":
		if len(res.Files) == 0 {
			fmt.Fprintf(w, "No %s integration files present\n", res.Mux)
			return
		}
		fmt.Fprintf(w, "Removed %s integration\n", res.Mux)
		for _, f := range res.Files {
			fmt.Fprintf(w, "  cleaned: %s\n", f)
		}
	case "status":
		state := "not installed"
		if res.Installed {
			state = "installed"
		}
		fmt.Fprintf(w, "%s: %s\n", res.Mux, state)
		for _, f := range res.Files {
			fmt.Fprintf(w, "  file: %s\n", f)
		}
	}
}
