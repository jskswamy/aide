package main

import (
	"os"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/spf13/cobra"
)

func mcpBridgeCmd() *cobra.Command {
	var socketPath string
	cmd := &cobra.Command{
		Use:          "__mcp-bridge",
		Short:        "Internal stdio-to-socket MCP relay for headless agent queries",
		Hidden:       true,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return agentquery.RunStdioBridge(cmd.Context(), socketPath, os.Stdin, os.Stdout)
		},
	}
	cmd.Flags().StringVar(&socketPath, "socket", "", "Unix socket path for host MCP server")
	return cmd
}
