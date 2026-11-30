// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/search"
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
	"name":             {MaxWidth: 24, Priority: 10},
	"kind":             {MaxWidth: 14, Priority: 10},
	"version":          {MaxWidth: 12, Priority: 9},
	"installed":        {MaxWidth: 10, Priority: 8},
	"catalog":          {MaxWidth: 16, Priority: 7},
	"description":      {MaxWidth: 24, Priority: 6, Flex: true},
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

// SearchItem is a single row rendered by the plugins search command.
type SearchItem struct {
	Name             string `json:"name"                       yaml:"name"                       doc:"Plugin artifact name" example:"github" maxLength:"255"`
	Kind             string `json:"kind"                       yaml:"kind"                       doc:"Plugin kind (provider or auth-handler)" example:"provider" maxLength:"30"`
	Version          string `json:"version"                    yaml:"version"                    doc:"Available catalog version" example:"1.2.0" maxLength:"64"`
	Installed        bool   `json:"installed"                  yaml:"installed"                  doc:"Whether the plugin is cached locally for the current platform"`
	InstalledVersion string `json:"installedVersion,omitempty" yaml:"installedVersion,omitempty" doc:"Locally cached plugin version for the current platform" example:"1.2.0" maxLength:"64"`
	Catalog          string `json:"catalog"                    yaml:"catalog"                    doc:"Source catalog name(s)" example:"official" maxLength:"255"`
	Description      string `json:"description"                yaml:"description"                doc:"Plugin summary description" example:"Interact with the GitHub API" maxLength:"5000"`
	DisplayName      string `json:"displayName,omitempty"      yaml:"displayName,omitempty"      doc:"Human-friendly plugin name" example:"GitHub" maxLength:"128"`
	Category         string `json:"category,omitempty"         yaml:"category,omitempty"         doc:"Plugin category" example:"scm" maxLength:"64"`
	Origin           string `json:"origin,omitempty"           yaml:"origin,omitempty"           doc:"Local catalog artifact provenance" example:"built" maxLength:"255"`
}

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
				kvx.WithOutputColumnarMode(tui.ColumnarModeAlways),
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
	cache := plugin.NewCache(cacheDir)
	cachedKeys, cacheErr := inspectPluginCacheRoot(cache)
	if cacheErr != nil {
		if opts.CacheDir != "" {
			err := fmt.Errorf("failed to read plugin cache: %w", cacheErr)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		log.V(1).Info("plugin cache unavailable during search, skipping install status enrichment", "error", cacheErr)
	}

	targetCatalog := strings.TrimSpace(opts.Catalog)
	if opts.Local {
		targetCatalog = catalog.LocalCatalogName
	}
	isAllCatalogs := opts.AllCatalogs || strings.EqualFold(targetCatalog, "all")

	results, err := search.Search(ctx, log, search.Options{
		Query:             opts.Query,
		Kinds:             kinds,
		Catalog:           targetCatalog,
		IncludeLocal:      targetCatalog == "" || isAllCatalogs,
		AllCatalogs:       isAllCatalogs,
		AllVersions:       opts.AllVersions,
		IncludePreRelease: opts.PreRelease,
		Insecure:          opts.Insecure,
	})
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	if len(results) == 0 {
		if writeErr := writeEmptySliceResults[SearchItem](kvxOpts); writeErr != nil {
			return writeErr
		}
		skipStderrNotice := kvxOpts != nil && (kvx.IsQuietFormat(kvxOpts.Format) ||
			kvx.IsStructuredFormat(kvxOpts.Format) ||
			kvxOpts.Interactive ||
			kvxOpts.Expression != "")
		if !skipStderrNotice {
			if opts.Query != "" {
				w.WarnStderrf("No plugins matching %q found in catalog.", opts.Query)
			} else {
				w.WarnStderrf("No plugins found in catalog.")
			}
		}
		return nil
	}

	hostPlatform := plugin.CurrentPlatform()
	items := make([]SearchItem, len(results))
	for i, r := range results {
		var installed bool
		var installedVer string
		if len(cachedKeys) > 0 && plugin.IsValidPluginSegment(r.Name) {
			cacheKey := plugin.PluginCacheKey(r.Name, solution.PluginKind(r.Kind))
			if _, present := cachedKeys[cacheKey]; present {
				installed, installedVer = resolveCachedPluginVersion(cache, cacheKey, r.Version, hostPlatform, opts.AllVersions)
			}
		}
		items[i] = SearchItem{
			Name:             r.Name,
			Kind:             r.Kind,
			Version:          r.Version,
			Installed:        installed,
			InstalledVersion: installedVer,
			Catalog:          r.Catalog,
			Description:      r.Description,
			DisplayName:      r.DisplayName,
			Category:         r.Category,
			Origin:           r.Origin,
		}
	}

	return kvxOpts.Write(items)
}

// inspectPluginCacheRoot validates that the root plugin cache directory is
// either absent or a readable directory and returns the set of top-level
// cached plugin keys without descending into version or platform directories.
func inspectPluginCacheRoot(cache *plugin.Cache) (map[string]struct{}, error) {
	if cache == nil {
		return nil, nil
	}
	dir := cache.Dir()
	info, err := os.Stat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading plugin cache: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("reading plugin cache: not a directory: %s", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading plugin cache: %w", err)
	}
	if len(entries) == 0 {
		return nil, nil
	}
	keys := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			keys[entry.Name()] = struct{}{}
		}
	}
	return keys, nil
}

// resolveCachedPluginVersion checks whether cacheKey is cached for hostPlatform,
// validating every untrusted catalog name, version (including the v-trimmed
// fallback), and platform segment before probing on-disk paths.
func resolveCachedPluginVersion(cache *plugin.Cache, cacheKey, resultVersion, hostPlatform string, allVersions bool) (bool, string) {
	baseName, _ := plugin.PluginKindFromCacheKey(cacheKey)
	if cache == nil || !plugin.IsValidPluginSegment(cacheKey) || !plugin.IsValidPluginSegment(baseName) {
		return false, ""
	}
	if plugin.ValidateTargetPlatform(hostPlatform) != nil {
		return false, ""
	}
	if allVersions && resultVersion != "" && resultVersion != "latest" {
		if plugin.IsValidPluginSegment(resultVersion) {
			if _, ok, err := cache.ResolveVersion(cacheKey, resultVersion, hostPlatform); err == nil && ok {
				return true, resultVersion
			}
		}
		if trimmed := strings.TrimPrefix(resultVersion, "v"); trimmed != resultVersion && plugin.IsValidPluginSegment(trimmed) {
			if _, ok, err := cache.ResolveVersion(cacheKey, trimmed, hostPlatform); err == nil && ok {
				return true, trimmed
			}
		}
		return false, ""
	}
	if _, cachedVer, ok := cache.GetLatestCached(cacheKey, hostPlatform); ok {
		return true, cachedVer
	}
	return false, ""
}
