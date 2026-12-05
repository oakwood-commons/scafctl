// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package explain

import (
	"fmt"
	"sort"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/schema"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
)

func resolveExplainBinaryName(cliParams *settings.Run) string {
	if cliParams != nil && cliParams.BinaryName != "" {
		return cliParams.BinaryName
	}
	return settings.CliBinaryName
}

// CommandExplain creates the 'explain' command which provides detailed
// schema documentation for resource kinds (from Go struct tags). Instance
// views live under 'get' (e.g. 'get solution').
func CommandExplain(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := resolveExplainBinaryName(cliParams)

	// Get available kinds for documentation
	reg, err := schema.GetGlobalRegistry()
	var kindNames []string
	if err == nil {
		kindNames = reg.Names()
	}
	sort.Strings(kindNames)

	cCmd := &cobra.Command{
		Use:     "explain <kind>[.field.path]",
		Aliases: []string{"exp"},
		Short:   "Show the schema of a resource kind (fields, types, validation)",
		Long: strings.ReplaceAll(fmt.Sprintf(`Show the schema of a resource KIND -- the fields, types, and validation
rules available when writing that kind of YAML. The information is extracted
from Go struct tags.

AVAILABLE KINDS:
  %s

Examples:
  # Show the Provider Descriptor schema
  scafctl explain provider

  # Drill into the schema field
  scafctl explain provider.schema

  # Show all fields in Action schema
  scafctl explain action --recursive

  # Emit structured schema JSON
  scafctl explain solution -o json

  # Filter field names with a CEL expression
  scafctl explain action.retry -e '_.fields.map(f, f.name)'

See also:
  get solution          List catalog solutions or inspect a specific solution
  get solution --usage  Parameters and how to run a solution
  get                   List resources or inspect one in detail`, strings.Join(kindNames, ", ")), settings.CliBinaryName, binName),
		SilenceUsage: true,
	}

	// Add the schema browser as the default command behavior
	schemaCmd := CommandSchema(cliParams, ioStreams, fmt.Sprintf("%s/%s", path, cCmd.Use))

	// Copy the schema command's behavior onto the parent, but show help when
	// invoked with no arguments instead of erroring on the missing kind.
	schemaRunE := schemaCmd.RunE
	cCmd.PreRunE = schemaCmd.PreRunE
	cCmd.RunE = func(c *cobra.Command, args []string) error {
		if len(args) == 0 {
			return c.Help()
		}
		return schemaRunE(c, args)
	}
	cCmd.Args = cobra.ArbitraryArgs
	cCmd.ValidArgsFunction = schemaCmd.ValidArgsFunction

	// Copy flags from schema command
	cCmd.Flags().AddFlagSet(schemaCmd.Flags())

	return cCmd
}
