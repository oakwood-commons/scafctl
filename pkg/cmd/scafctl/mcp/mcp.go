// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
)

// CommandMCP creates the `mcp` parent command.
func CommandMCP(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	}

	cmd := cmdutil.MakeHelpOnlyGroup(&cobra.Command{
		Use:          "mcp",
		Short:        "MCP (Model Context Protocol) server for AI agent integration",
		Long:         fmt.Sprintf("Manage the MCP server that exposes %s capabilities to AI agents like GitHub Copilot, Claude, and Cursor.", binName),
		SilenceUsage: true,
	})
	cmd.AddCommand(CommandInit(cliParams, ioStreams, fmt.Sprintf("%s/%s", path, cmd.Use)))
	cmd.AddCommand(CommandServe(cliParams, ioStreams, fmt.Sprintf("%s/%s", path, cmd.Use)))
	cmd.AddCommand(CommandList(cliParams, ioStreams, fmt.Sprintf("%s/%s", path, cmd.Use)))
	return cmd
}
