// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package get

import (
	"fmt"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/authhandler"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/cel"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/celfunction"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/commands"
	getexamples "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/examples"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/gotmplfunction"
	getopenapi "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/openapi"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/provider"
	getschema "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/schema"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/snapshot"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/solution"
	gettemplate "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/template"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
)

func CommandGet(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	cCmd := cmdutil.MakeHelpOnlyGroup(&cobra.Command{
		Use:     "get",
		Aliases: []string{"g"},
		Short:   "List resources, or inspect one in detail",
		Long: heredoc.Doc(`
			List resources of a kind, or inspect a single instance in detail.

			With no target, 'get' lists available items (e.g. 'get solution' lists
			catalog solutions, 'get provider' lists registered providers,
			'get auth-handler' lists authentication handlers). Both singular and
			plural resource names are accepted across subcommands. With a name,
			directory ('.'), or -f/--file, it shows full details for that
			instance (e.g. 'get solution my-app', 'get solution .',
			'get solution --usage', 'get schema -f solution.yaml').

			See also:
			  explain <kind>  Schema of a resource kind (valid fields and types)
		`),
		SilenceUsage: true,
	})
	subPath := fmt.Sprintf("%s/%s", path, cCmd.Use)
	cCmd.AddCommand(authhandler.CommandAuthHandler(cliParams, ioStreams, subPath))
	cCmd.AddCommand(provider.CommandProvider(cliParams, ioStreams, subPath))
	cCmd.AddCommand(solution.CommandSolution(cliParams, ioStreams, subPath))
	cCmd.AddCommand(snapshot.CommandSnapshot(cliParams, ioStreams, subPath))
	cCmd.AddCommand(getexamples.CommandExamples(cliParams, ioStreams, subPath))
	cCmd.AddCommand(getopenapi.CommandOpenAPI(cliParams, ioStreams, subPath))
	cCmd.AddCommand(getschema.CommandSchema(cliParams, ioStreams, subPath))
	cCmd.AddCommand(cel.CommandCel(cliParams, ioStreams, subPath))
	cCmd.AddCommand(gettemplate.CommandTemplate(cliParams, ioStreams, subPath))
	cCmd.AddCommand(celfunction.CommandCelFunctionDeprecated(cliParams, ioStreams, subPath))
	cCmd.AddCommand(gotmplfunction.CommandGotmplFunctionDeprecated(cliParams, ioStreams, subPath))
	cCmd.AddCommand(commands.CommandCommands(cliParams, ioStreams, path))
	return cCmd
}
