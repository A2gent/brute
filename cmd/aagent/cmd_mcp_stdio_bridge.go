package main

import (
	"os"

	"github.com/A2gent/brute/internal/llm/antigravitycli"
	"github.com/spf13/cobra"
)

func registerMCPStdioBridgeCmd(root *cobra.Command) {
	root.AddCommand(&cobra.Command{
		Use:    antigravitycli.StdioBridgeSubcommand,
		Short:  "Proxy MCP stdio from Antigravity CLI to the A2gent session bridge",
		Hidden: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return antigravitycli.RunStdioBridge(cmd.Context(), os.Stdin, os.Stdout, os.Getenv(antigravitycli.BridgeURLEnv), os.Getenv(antigravitycli.BridgeTokenEnv))
		},
	})
}
