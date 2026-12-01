package main

import (
	"github.com/jskswamy/aide/internal/session"
	"github.com/spf13/cobra"
)

func restartCmd() *cobra.Command {
	var tf sessionTargetFlags
	var withCaps []string
	var uiBridgeStdin bool
	var quiet bool

	cmd := &cobra.Command{
		Use:          "restart",
		Short:        "Confirm and hot-restart an active aide session (reloading config)",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var csPtr *session.ChangeSet
			if len(withCaps) > 0 {
				cs := session.ChangeSet{WithCaps: withCaps, Quiet: quiet}
				if verr := cs.Validate(); verr != nil {
					return verr
				}
				csPtr = &cs
			} else if quiet {
				csPtr = &session.ChangeSet{Quiet: true}
			}
			return runSessionApply(cmd, tf, csPtr, uiBridgeStdin, "Reload configuration from disk")
		},
	}

	tf.register(cmd)
	cmd.Flags().StringSliceVar(&withCaps, "with", nil, "Additional capabilities to activate for this session")
	cmd.Flags().BoolVar(&uiBridgeStdin, "ui-bridge-stdin", false, "Read ui-bridge.key confirmation proof from stdin")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "Suppress the in-pane restarting banner during hot restart")
	return cmd
}
