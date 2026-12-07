// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package refactor

import (
	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/refindex"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
)

// CommandRenameFunction creates the `refactor rename function` command.
func CommandRenameFunction(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	return newRenameCommand(cliParams, ioStreams, path, renameCommandConfig{
		use:   "function <old-name> <new-name>",
		short: "Rename an author-defined function and update every invocation",
		long: heredoc.Doc(`
			Rename a spec.functions definition and rewrite every invocation of it
			-- '{{ name ... }}' calls across all templates, including inside other
			function bodies -- plus the definition itself, preserving comments,
			key order, and formatting.

			Only author-defined functions are renamed; built-in and extension
			functions (printf, upper, ...) that share the new name are unaffected.
			The rename refuses to run when any invocation cannot be located
			byte-exact, so it never performs a partial rewrite that would silently
			break the solution.

			By default only the solution YAML file is edited. Pass
			--include-templates to also rewrite byte-exact invocations inside
			discovered in-tree external template files (bundle.include globs and
			directory provider paths); files outside the solution directory are
			reported and never modified.
		`),
		example: heredoc.Doc(`
			# Rename function 'greet' to 'salute' in the discovered solution
			scafctl refactor rename function greet salute

			# Target a specific file and preview the change without writing
			scafctl refactor rename function greet salute -f ./solution.yaml --dry-run

			# Preview renaming across the solution and discovered external template files
			scafctl refactor rename function greet salute -f ./solution.yaml --include-templates --dry-run
		`),
		symbolKind: refindex.SymbolFunction,
	})
}
