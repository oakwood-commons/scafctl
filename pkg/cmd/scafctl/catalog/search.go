// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/search"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed catalog_search_schema.json
var catalogSearchSchemaJSON []byte

// searchColumnOrder defines the table column order for catalog search.
var searchColumnOrder = []string{"name", "kind", "version", "catalog", "description"}

// searchColumnHints caps every visible column width so responsive tables fit
// standard terminals without collapsing to flat key/value blocks, while Flex on
// description expands to fill wider terminals.
var searchColumnHints = map[string]tui.ColumnHint{
	"name":        {DisplayName: "Name", MaxWidth: 48, Priority: 20, Required: true},
	"kind":        {DisplayName: "Kind", MaxWidth: 14, Priority: 18, Required: true},
	"version":     {DisplayName: "Version", MaxWidth: 14, Priority: 14},
	"catalog":     {DisplayName: "Catalog", MaxWidth: 20, Priority: 10},
	"description": {DisplayName: "Description", MaxWidth: 24, Priority: 6, Flex: true},
	"origin":      {Hidden: true},
}

// SearchOptions holds CLI options for the catalog search command.
type SearchOptions struct {
	Query       string
	Kind        string
	Catalog     string
	Local       bool
	AllVersions bool
	AllCatalogs bool
	PreRelease  bool
	Insecure    bool
	CliParams   *settings.Run
	IOStreams   *terminal.IOStreams
	flags.KvxOutputFlags
}

// SearchItem is a single row rendered by the catalog search command.
type SearchItem struct {
	Name        string `json:"name" yaml:"name"`
	Kind        string `json:"kind" yaml:"kind"`
	Version     string `json:"version" yaml:"version"`
	Catalog     string `json:"catalog" yaml:"catalog"`
	Description string `json:"description" yaml:"description"`
	Origin      string `json:"origin,omitempty" yaml:"origin,omitempty"`
}

// CommandSearch creates the 'catalog search' command.
func CommandSearch(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	bin := cliBinaryName(cliParams)
	options := &SearchOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: bin + " catalog search"},
	}

	cmd := &cobra.Command{
		Use:          "search [query]",
		Aliases:      []string{"find"},
		Short:        "Search for artifacts across catalogs",
		SilenceUsage: true,
		Long: heredoc.Docf(`
			Search for solutions, providers, and auth handlers across the local
			catalog and configured remote catalogs.

			By default, searches the local catalog, the configured default remote
			catalog, and the official catalog fallback across all artifact kinds.
			When a remote catalog publishes a catalog index, rich descriptions,
			tags, and categories are searched without fetching individual artifacts;
			otherwise the command falls back to repository enumeration.

			Results are deduplicated by (kind, name) -- or (kind, name, version)
			when --all is set -- so provider and auth-handler plugins sharing a
			name both appear.

			Examples:
			  # Search across all artifact kinds and default catalogs
			  %[1]s catalog search github

			  # Search only plugins (providers + auth handlers)
			  %[1]s catalog search github --kind plugin

			  # Browse search results interactively in the TUI
			  %[1]s catalog search starter -i

			  # Search a specific remote catalog and emit JSON
			  %[1]s catalog search deploy --catalog official -o json

			  # Show all matching versions including pre-releases
			  %[1]s catalog search exec -k provider --all --pre-release
		`, bin),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				options.Query = args[0]
			}
			options.AppName = bin + " catalog search"
			kvxOpts := flags.ToKvxOutputOptions(&options.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(cmd.Context()),
				kvx.WithOutputNoColor(cliParams != nil && cliParams.NoColor),
				kvx.WithOutputColumnOrder(searchColumnOrder),
				kvx.WithOutputColumnHints(searchColumnHints),
				kvx.WithOutputDisplaySchemaJSON(catalogSearchSchemaJSON),
			)
			return runSearch(cmd.Context(), options, kvxOpts)
		},
	}

	cmd.Flags().StringVarP(&options.Kind, "kind", "k", "", "Filter by artifact kind (solution, provider, auth-handler, or 'plugin' for providers + auth handlers)")
	cmd.Flags().StringVarP(&options.Catalog, "catalog", "c", "", catalogFlagUsage)
	cmd.Flags().BoolVar(&options.Local, "local", false, "Search only the local catalog")
	cmd.Flags().BoolVar(&options.AllVersions, "all", false, "Show all matching versions instead of only the latest per artifact")
	cmd.Flags().BoolVar(&options.AllCatalogs, "all-catalogs", false, "Search every configured catalog instead of the default chain")
	cmd.Flags().BoolVar(&options.PreRelease, "pre-release", false, "Include pre-release versions (e.g. 1.0.0-beta.1)")
	cmd.Flags().BoolVar(&options.Insecure, "insecure", false, "Allow insecure HTTP connections")

	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)

	return cmd
}

func runSearch(ctx context.Context, opts *SearchOptions, outputOpts *kvx.OutputOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	kinds, err := parseKindSelectorFlag(ctx, opts.Kind)
	if err != nil {
		return err
	}

	if opts.Local && (opts.Catalog != "" || opts.AllCatalogs) {
		conflictErr := fmt.Errorf("cannot use --local with --catalog or --all-catalogs")
		if w != nil {
			w.Errorf("%v", conflictErr)
		}
		return exitcode.WithCode(conflictErr, exitcode.InvalidInput)
	}

	targetCatalog := opts.Catalog
	if opts.Local {
		targetCatalog = catalog.LocalCatalogName
	}

	results, err := search.Search(ctx, *lgr, search.Options{
		Query:             opts.Query,
		Kinds:             kinds,
		Catalog:           targetCatalog,
		IncludeLocal:      targetCatalog == "" || opts.AllCatalogs,
		AllCatalogs:       opts.AllCatalogs,
		AllVersions:       opts.AllVersions,
		IncludePreRelease: opts.PreRelease,
		Insecure:          opts.Insecure,
	})
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	if len(results) == 0 {
		if flags.ShouldUseKvx(&opts.KvxOutputFlags) || kvx.IsStructuredFormat(outputOpts.Format) || kvx.IsQuietFormat(outputOpts.Format) {
			return outputOpts.Write([]SearchItem{})
		}
		if w != nil {
			if opts.Query != "" {
				w.WarnStderrf("No artifacts matching %q found in catalog.", opts.Query)
			} else {
				w.WarnStderrf("No artifacts found in catalog.")
			}
		}
		return nil
	}

	items := make([]SearchItem, len(results))
	for i, r := range results {
		items[i] = SearchItem{
			Name:        r.Name,
			Kind:        r.Kind,
			Version:     r.Version,
			Catalog:     r.Catalog,
			Description: r.Description,
			Origin:      r.Origin,
		}
	}

	return outputOpts.Write(items)
}
