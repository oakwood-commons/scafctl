// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed plugins_search_schema.json
var pluginsSearchSchemaJSON []byte

// SearchDisplaySchemaJSON returns the embedded kvx display schema for plugins search.
func SearchDisplaySchemaJSON() []byte { return pluginsSearchSchemaJSON }

// pluginSearchColumnOrder defines the visible table column order for plugins search.
var pluginSearchColumnOrder = []string{"name", "kind", "version", "installed", "catalog", "description"}

// pluginSearchColumnHints caps every visible column width so responsive tables fit
// standard terminals without collapsing to flat key/value blocks, while Flex on
// description expands to fill wider terminals.
var pluginSearchColumnHints = map[string]tui.ColumnHint{
	"name":             {DisplayName: "Name", MaxWidth: 48, Priority: 20, Required: true},
	"kind":             {DisplayName: "Kind", MaxWidth: 14, Priority: 16, Required: true},
	"version":          {DisplayName: "Version", MaxWidth: 12, Priority: 12},
	"installed":        {DisplayName: "Installed", MaxWidth: 10, Priority: 10},
	"catalog":          {DisplayName: "Catalog", MaxWidth: 16, Priority: 8},
	"description":      {DisplayName: "Description", MaxWidth: 24, Priority: 6, Flex: true},
	"installedVersion": {Hidden: true},
	"displayName":      {Hidden: true},
	"category":         {Hidden: true},
	"origin":           {Hidden: true},
}

// SearchOptions holds CLI options for the plugins search command.
type SearchOptions struct {
	BinaryName  string
	Query       string
	Kind        string
	Catalog     string
	CacheDir    string
	Local       bool
	AllVersions bool
	AllCatalogs bool
	PreRelease  bool
	Insecure    bool
	CliParams   *settings.Run
	IOStreams   *terminal.IOStreams
	flags.KvxOutputFlags
}

// SearchItem aliases plugin.SearchResult for CLI rendering and tests.
type SearchItem = plugin.SearchResult

// CommandSearch creates the 'plugins search' subcommand.
func CommandSearch(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	binName := resolveBinaryName(cliParams)
	opts := &SearchOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binName + " plugins search"},
	}

	cmd := &cobra.Command{
		Use:          "search [query]",
		Aliases:      []string{"find"},
		Short:        "Search catalogs for installable plugins",
		SilenceUsage: true,
		Long: heredoc.Docf(`
			Search for installable provider and auth-handler plugins across the
			local catalog and configured remote catalogs.

			By default, searches both plugin kinds ('provider' and 'auth-handler')
			across the local catalog, the configured default remote catalog, and
			the official catalog fallback, and cross-checks the local plugin cache
			to indicate whether each plugin is already installed for the current
			platform.

			Results are deduplicated by (kind, name) -- or (kind, name, version)
			when --all is set -- so provider and auth-handler plugins sharing a
			name both appear.

			Examples:
			  # List all available plugins across catalogs
			  %[1]s plugins search

			  # Search plugins matching a query
			  %[1]s plugins search github

			  # Narrow to provider or auth-handler plugins
			  %[1]s plugins search --kind provider
			  %[1]s plugins search --kind auth-handler

			  # Search a specific remote catalog
			  %[1]s plugins search github --catalog official

			  # Browse search results interactively in the TUI
			  %[1]s plugins search github -i

			  # Emit structured JSON (always '[]' when nothing matches)
			  %[1]s plugins search github -o json
		`, binName),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Query = ""
			if len(args) == 1 {
				opts.Query = args[0]
			}

			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			w := writer.FromContext(ctx)
			if w == nil {
				w = writer.New(ioStreams, cliParams)
				ctx = writer.WithWriter(ctx, w)
			}
			if cliParams != nil {
				if _, ok := settings.FromContext(ctx); !ok {
					ctx = settings.IntoContext(ctx, cliParams)
				}
			}

			effectiveBin := resolveEffectiveBinaryName(ctx, opts)
			opts.AppName = effectiveBin + " plugins search"

			kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(ctx),
				kvx.WithOutputNoColor(cliParams != nil && cliParams.NoColor),
				kvx.WithOutputAppName(effectiveBin+" plugins search"),
				kvx.WithOutputDisplaySchemaJSON(pluginsSearchSchemaJSON),
				kvx.WithOutputColumnHints(pluginSearchColumnHints),
				kvx.WithOutputColumnOrder(pluginSearchColumnOrder),
			)
			return runSearch(ctx, opts, kvxOpts)
		},
	}

	cmd.Flags().StringVarP(&opts.Kind, "kind", "k", "", "Filter by plugin kind: provider or auth-handler (default: both)")
	cmd.Flags().StringVarP(&opts.Catalog, "catalog", "c", "", "Target catalog (configured catalog name, 'local', 'all', or OCI registry URL)")
	cmd.Flags().StringVar(&opts.CacheDir, "cache-dir", "", fmt.Sprintf("Plugin cache directory (default: $XDG_CACHE_HOME/%s/plugins/)", binName))
	cmd.Flags().BoolVar(&opts.Local, "local", false, "Search only the local catalog")
	cmd.Flags().BoolVar(&opts.AllVersions, "all", false, "Show all matching versions instead of only the latest per plugin")
	cmd.Flags().BoolVar(&opts.AllVersions, "all-versions", false, "Alias for --all")
	_ = cmd.Flags().MarkHidden("all-versions")
	cmd.Flags().BoolVar(&opts.AllCatalogs, "all-catalogs", false, "Search every configured catalog instead of the default chain")
	cmd.Flags().BoolVar(&opts.PreRelease, "pre-release", false, "Include pre-release versions (e.g. 1.0.0-beta.1)")
	cmd.Flags().BoolVar(&opts.Insecure, "insecure", false, "Allow insecure HTTP connections")

	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

func resolveEffectiveBinaryName(ctx context.Context, opts *SearchOptions) string {
	if opts != nil && opts.BinaryName != "" {
		return opts.BinaryName
	}
	if opts != nil && opts.CliParams != nil && opts.CliParams.BinaryName != "" {
		return opts.CliParams.BinaryName
	}
	return settings.BinaryNameFromContext(ctx)
}

func runSearch(ctx context.Context, opts *SearchOptions, kvxOpts *kvx.OutputOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	var log logr.Logger
	if lgr := logger.FromContext(ctx); lgr != nil {
		log = *lgr
	}

	binName := resolveEffectiveBinaryName(ctx, opts)

	kinds := catalog.PluginKinds()
	if opts.Kind != "" {
		if !solution.PluginKind(opts.Kind).IsValid() {
			err := fmt.Errorf("invalid plugin kind %q (valid: provider, auth-handler)", opts.Kind)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		kinds = []catalog.ArtifactKind{catalog.ArtifactKind(opts.Kind)}
	}

	if opts.Local && (opts.Catalog != "" || opts.AllCatalogs) {
		conflictErr := fmt.Errorf("cannot use --local with --catalog or --all-catalogs")
		w.Errorf("%v", conflictErr)
		return exitcode.WithCode(conflictErr, exitcode.InvalidInput)
	}
	if opts.AllCatalogs && opts.Catalog != "" && !strings.EqualFold(strings.TrimSpace(opts.Catalog), "all") {
		conflictErr := fmt.Errorf("cannot use --catalog with --all-catalogs")
		w.Errorf("%v", conflictErr)
		return exitcode.WithCode(conflictErr, exitcode.InvalidInput)
	}

	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = settings.PluginCacheDirFor(binName)
	}

	targetCatalog := strings.TrimSpace(opts.Catalog)
	if opts.Local {
		targetCatalog = catalog.LocalCatalogName
	}
	isAllCatalogs := opts.AllCatalogs || strings.EqualFold(targetCatalog, "all")

	items, err := plugin.SearchCatalog(ctx, log, plugin.SearchCatalogOptions{
		Query:             opts.Query,
		Kinds:             kinds,
		Catalog:           targetCatalog,
		IncludeLocal:      targetCatalog == "" || isAllCatalogs,
		AllCatalogs:       isAllCatalogs,
		AllVersions:       opts.AllVersions,
		IncludePreRelease: opts.PreRelease,
		Insecure:          opts.Insecure,
		Cache:             plugin.NewCache(cacheDir),
		StrictCache:       opts.CacheDir != "",
	})
	if err != nil {
		w.Errorf("%v", err)
		if errors.Is(err, plugin.ErrCacheRead) {
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	if len(items) == 0 {
		if writeErr := writeEmptySliceResults[SearchItem](kvxOpts); writeErr != nil {
			return writeErr
		}
		skipStderrNotice := kvxOpts != nil && (kvx.IsQuietFormat(kvxOpts.Format) ||
			kvx.IsStructuredFormat(kvxOpts.Format) ||
			kvxOpts.Format == kvx.OutputFormatTest ||
			kvxOpts.Interactive ||
			kvxOpts.Expression != "" ||
			kvxOpts.Where != "")
		if !skipStderrNotice {
			if opts.Query != "" {
				w.EmptyState(
					fmt.Sprintf("No plugins matching %q found in catalog.", opts.Query),
					fmt.Sprintf("Run '%s plugins search' to list all available plugins.", binName),
				)
			} else {
				w.EmptyState(
					"No plugins found in catalog.",
					fmt.Sprintf("Run '%s catalog list' to inspect configured catalogs.", binName),
				)
			}
		}
		return nil
	}

	return kvxOpts.Write(items)
}
