// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/search"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed index_schema.json
var indexSchemaJSON []byte

//go:embed index_diff_schema.json
var indexDiffSchemaJSON []byte

// IndexPushOptions holds options for the index push command.
type IndexPushOptions struct {
	Catalog  string // Target catalog (URL or config name, --catalog)
	Insecure bool   // Allow HTTP (--insecure)
	DryRun   bool   // Print the index without pushing (--dry-run)

	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	flags.KvxOutputFlags
}

// IndexShowOptions holds options for the index show command.
type IndexShowOptions struct {
	Catalog  string // Target catalog (URL or config name, --catalog)
	Insecure bool   // Allow HTTP (--insecure)
	Kind     string // Filter by artifact kind (--kind)
	Search   string // Free-text search filter (--search)

	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	flags.KvxOutputFlags
}

// IndexListItem represents an artifact entry in index table output.
type IndexListItem struct {
	Kind          string `json:"kind"          yaml:"kind"          doc:"Artifact kind (solution, provider, auth-handler)" example:"solution"`
	Name          string `json:"name"          yaml:"name"          doc:"Artifact name" example:"hello-world"`
	LatestVersion string `json:"latestVersion" yaml:"latestVersion" doc:"Latest semver version" example:"1.2.0"`
	DisplayName   string `json:"displayName"   yaml:"displayName"   doc:"Human-friendly display name" example:"Hello World"`
	Category      string `json:"category"      yaml:"category"      doc:"Solution category" example:"deployment"`
}

// indexColumnHints controls table column display for index commands.
var indexColumnHints = map[string]tui.ColumnHint{
	"kind":          {DisplayName: "Kind", MaxWidth: 14, Priority: 16, Required: true},
	"name":          {DisplayName: "Name", MaxWidth: 24, Priority: 20, Required: true, Flex: true},
	"latestVersion": {DisplayName: "Version", MaxWidth: 14, Priority: 14},
	"displayName":   {DisplayName: "Display Name", MaxWidth: 18, Priority: 10, Flex: true},
	"category":      {DisplayName: "Category", MaxWidth: 14, Priority: 8},
	"description":   {Hidden: true},
	"tags":          {Hidden: true},
	"maintainers":   {Hidden: true},
	"links":         {Hidden: true},
	"providers":     {Hidden: true},
	"parameters":    {Hidden: true},
	"source":        {Hidden: true},
	"annotations":   {Hidden: true},
}

// indexDiffColumnHints controls table column display for index diff output.
var indexDiffColumnHints = map[string]tui.ColumnHint{
	"change":        {DisplayName: "Change", MaxWidth: 15, Priority: 18, Required: true},
	"kind":          {DisplayName: "Kind", MaxWidth: 14, Priority: 16, Required: true},
	"name":          {DisplayName: "Name", MaxWidth: 24, Priority: 20, Required: true, Flex: true},
	"latestVersion": {DisplayName: "Version", MaxWidth: 14, Priority: 14},
	"prevVersion":   {DisplayName: "Previous", MaxWidth: 14, Priority: 10},
}

// IndexDiffItem represents an artifact entry in diff output.
type IndexDiffItem struct {
	Change        string `json:"change"        yaml:"change"        doc:"Change type (added, removed, version-changed, unchanged)" example:"added"`
	Kind          string `json:"kind"          yaml:"kind"          doc:"Artifact kind" example:"solution"`
	Name          string `json:"name"          yaml:"name"          doc:"Artifact name" example:"hello-world"`
	LatestVersion string `json:"latestVersion" yaml:"latestVersion" doc:"New latest version" example:"1.2.0"`
	PrevVersion   string `json:"prevVersion"   yaml:"prevVersion"   doc:"Previous version (empty if added)" example:"1.1.0"`
}

// CommandIndex creates the catalog index command group.
func CommandIndex(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	cmd := cmdutil.MakeHelpOnlyGroup(&cobra.Command{
		Use:   "index",
		Short: "Manage the catalog discovery index",
		Long: heredoc.Doc(`
			Manage the catalog discovery index artifact.

			The catalog index is an OCI artifact that lists all available
			artifacts in a registry. It enables artifact discovery for users
			who do not have permission to enumerate the registry directly.

			Supported artifact kinds: solution, provider, auth-handler.
		`),
		SilenceUsage: true,
	})

	cmd.AddCommand(commandIndexPush(cliParams, ioStreams))
	cmd.AddCommand(commandIndexShow(cliParams, ioStreams))

	return cmd
}

// commandIndexPush creates the index push subcommand.
func commandIndexPush(cliParams *settings.Run, ioStreams *terminal.IOStreams) *cobra.Command {
	bin := cliBinaryName(cliParams)
	opts := &IndexPushOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	cmd := &cobra.Command{
		Use:   "push",
		Short: "Build and push the catalog index from the registry",
		Long: heredoc.Docf(`
			Discover all artifacts in the target catalog and push a catalog
			index artifact so that users without registry enumeration access
			can discover available packages.

			The command enumerates all solutions, providers, and auth-handlers
			in the registry, builds the index manifest, and pushes it to the
			well-known catalog-index repository.

			Examples:
			  # Push index for the default catalog
			  %[1]s catalog index push

			  # Push index for a named catalog
			  %[1]s catalog index push --catalog myregistry

			  # Preview what would be pushed without pushing
			  %[1]s catalog index push --dry-run

			  # Preview in JSON format
			  %[1]s catalog index push --dry-run -o json
		`, bin),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			noColor := cliParams != nil && cliParams.NoColor
			kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(cmd.Context()),
				kvx.WithOutputNoColor(noColor),
				kvx.WithOutputColumnOrder([]string{"kind", "name", "latestVersion", "displayName", "category"}),
				kvx.WithOutputColumnHints(indexColumnHints),
				kvx.WithOutputDisplaySchemaJSON(indexSchemaJSON),
			)
			return runIndexPush(cmd.Context(), opts, kvxOpts)
		},
	}

	cmd.Flags().StringVarP(&opts.Catalog, "catalog", "c", "", catalogFlagUsage)
	cmd.Flags().BoolVar(&opts.Insecure, "insecure", false, "Allow insecure HTTP connections")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Print the index without pushing")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

// commandIndexShow creates the index show subcommand.
func commandIndexShow(cliParams *settings.Run, ioStreams *terminal.IOStreams) *cobra.Command {
	bin := cliBinaryName(cliParams)
	opts := &IndexShowOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	cmd := &cobra.Command{
		Use:   "show",
		Short: "Display the current catalog index",
		Long: heredoc.Docf(`
			Fetch and display the catalog index artifact from a remote registry.

			Shows the currently published index, which may differ from what
			a fresh 'index push' would generate if new artifacts have been
			added to the registry since the last push.

			Examples:
			  # Show index for the default catalog
			  %[1]s catalog index show

			  # Show only solutions
			  %[1]s catalog index show --kind solution

			  # Search by name or description
			  %[1]s catalog index show --search hello

			  # Show in JSON format
			  %[1]s catalog index show -o json
		`, bin),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			noColor := cliParams != nil && cliParams.NoColor
			kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(cmd.Context()),
				kvx.WithOutputNoColor(noColor),
				kvx.WithOutputColumnOrder([]string{"kind", "name", "latestVersion", "displayName", "category"}),
				kvx.WithOutputColumnHints(indexColumnHints),
				kvx.WithOutputDisplaySchemaJSON(indexSchemaJSON),
			)
			return runIndexShow(cmd.Context(), opts, kvxOpts)
		},
	}

	cmd.Flags().StringVarP(&opts.Catalog, "catalog", "c", "", catalogFlagUsage)
	cmd.Flags().BoolVar(&opts.Insecure, "insecure", false, "Allow insecure HTTP connections")
	cmd.Flags().StringVarP(&opts.Kind, "kind", "k", "", "Filter by artifact kind (solution, provider, auth-handler, or 'plugin')")
	cmd.Flags().StringVarP(&opts.Search, "search", "s", "", "Free-text search filter (matches name, display name, description, category)")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

// runIndexPush discovers all artifacts via registry enumeration and pushes
// the catalog index. With --dry-run it prints the index without pushing.
func runIndexPush(ctx context.Context, opts *IndexPushOptions, outputOpts *kvx.OutputOptions) error {
	w := writer.FromContext(ctx)
	lgr := logger.FromContext(ctx)

	if err := flags.ValidateMutatingOutputOptions(outputOpts); err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	remoteCatalog, err := createIndexRemoteCatalog(ctx, opts.Catalog, opts.Insecure)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	// Use catalog name as table header instead of binary name.
	outputOpts.AppName = remoteCatalog.Name()

	artifacts, err := remoteCatalog.ListRepositories(ctx)
	if err != nil {
		w.Errorf("failed to discover artifacts: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	if len(artifacts) == 0 {
		w.WarnStderrf("No artifacts found in catalog -- nothing to push.")
		return writeIndexList(nil, outputOpts)
	}

	// Enrich artifacts with their latest semver version.
	w.Verbosef("Resolving latest versions for %d artifact(s)...", len(artifacts))
	remoteCatalog.ResolveLatestVersions(ctx, artifacts)

	// Fetch the current published index (if any) so we can skip enrichment
	// for unchanged artifacts and use it for dry-run diffing.
	existingIndex, fetchErr := remoteCatalog.FetchIndex(ctx)
	if fetchErr != nil {
		w.Verbosef("No existing index found, will enrich all artifacts: %v", fetchErr)
	}

	// Enrich solution artifacts with metadata from their YAML.
	// Unchanged artifacts (same name+version in existing index) reuse cached metadata.
	w.Verbosef("Enriching solution metadata...")
	search.EnrichArtifacts(ctx, *lgr, remoteCatalog, artifacts, existingIndex)

	if opts.DryRun {
		if fetchErr != nil {
			w.Verbosef("Dry run: %d artifact(s) would be indexed to catalog %q (%s)",
				len(artifacts), remoteCatalog.Name(), remoteCatalog.Registry())
			return writeIndexList(artifacts, outputOpts)
		}

		diff := catalog.DiffIndex(existingIndex, artifacts)
		w.Verbosef("Dry run: %d artifact(s) would be indexed to catalog %q (%s)",
			diff.Total, remoteCatalog.Name(), remoteCatalog.Registry())
		w.Verbosef("Changes: %d added, %d removed, %d version-changed, %d unchanged",
			diff.Added, diff.Removed, diff.Changed,
			diff.Total-diff.Added-diff.Changed)
		return writeIndexDiff(diff, outputOpts)
	}

	w.Verbosef("Pushing catalog index with %d artifact(s)...", len(artifacts))

	if err := remoteCatalog.PushIndex(ctx, artifacts); err != nil {
		err = fmt.Errorf("failed to push catalog index: %w", err)
		w.Errorf("%v", err)
		hintOnCatalogAuthError(ctx, w, remoteCatalog.Registry(), opts.Catalog, remoteCatalog.AuthHandlerName(), err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	w.Verbosef("Pushed catalog index with %d artifact(s)", len(artifacts))
	return writeIndexList(artifacts, outputOpts)
}

// runIndexShow fetches and displays the currently published catalog index.
func runIndexShow(ctx context.Context, opts *IndexShowOptions, outputOpts *kvx.OutputOptions) error {
	w := writer.FromContext(ctx)

	if _, err := parseKindSelectorFlag(ctx, opts.Kind); err != nil {
		return err
	}

	remoteCatalog, err := createIndexRemoteCatalog(ctx, opts.Catalog, opts.Insecure)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	// Use catalog name as table header instead of binary name.
	outputOpts.AppName = remoteCatalog.Name()

	fetchCtx := catalog.WithCredentialRejections(ctx)
	artifacts, err := remoteCatalog.FetchIndex(fetchCtx)
	if err != nil {
		err = fmt.Errorf("failed to fetch catalog index: %w", err)
		w.Errorf("%v", err)
		hintOnCatalogAuthError(ctx, w, remoteCatalog.Registry(), opts.Catalog, remoteCatalog.AuthHandlerName(), err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	// Warn if stale credentials were detected during fetch.
	warnStaleCredentials(fetchCtx, w)
	verboseCredentialSource(w, remoteCatalog)

	if len(artifacts) == 0 {
		w.Verbosef("Catalog index is empty.")
		return writeIndexList(nil, outputOpts)
	}

	artifacts = filterIndexArtifacts(artifacts, opts.Kind, opts.Search)

	w.Verbosef("Catalog index contains %d artifact(s)", len(artifacts))
	return writeIndexList(artifacts, outputOpts)
}

// createIndexRemoteCatalog creates a RemoteCatalog for index operations.
// It does not set a discovery strategy — index push uses ListRepositories
// (which enumerates via the registry API) and index show uses FetchIndex
// directly.
func createIndexRemoteCatalog(ctx context.Context, catalogFlag string, insecure bool) (*catalog.RemoteCatalog, error) {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	catalogURL, err := catalog.ResolveCatalogURL(ctx, catalogFlag)
	if err != nil {
		return nil, err
	}

	// Resolve a human-readable catalog name for display purposes.
	catalogName := catalog.ResolveCatalogDisplayName(ctx, catalogFlag)

	registry, repository := catalog.ParseCatalogURL(catalogURL)

	credStore, err := catalog.NewCredentialStoreFromContext(ctx, *lgr)
	if err != nil {
		lgr.V(1).Info("failed to create credential store, using anonymous auth", "error", err.Error())
	}

	authHandler := resolveAuthHandler(ctx, registry, catalogFlag)
	authScope := resolveAuthScope(ctx, registry, catalogFlag)

	verboseRemoteInfo(ctx, w, registry, repository, authHandlerName(authHandler), authScope)

	return catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Name:            catalogName,
		Registry:        registry,
		Repository:      repository,
		CredentialStore: credStore,
		AuthHandler:     authHandler,
		AuthScope:       authScope,
		Insecure:        insecure,
		Logger:          *lgr,
	})
}

// filterIndexArtifacts filters artifacts by kind selector (including "plugin") and free-text search.
func filterIndexArtifacts(artifacts []catalog.DiscoveredArtifact, kind, search string) []catalog.DiscoveredArtifact {
	if kind == "" && search == "" {
		return artifacts
	}

	kinds, ok := catalog.ExpandKindSelector(strings.ToLower(strings.TrimSpace(kind)))
	if !ok {
		return nil
	}
	var allowedKinds map[catalog.ArtifactKind]bool
	if len(kinds) > 0 {
		allowedKinds = make(map[catalog.ArtifactKind]bool, len(kinds))
		for _, k := range kinds {
			allowedKinds[k] = true
		}
	}
	searchLower := strings.ToLower(search)

	filtered := make([]catalog.DiscoveredArtifact, 0, len(artifacts))
	for _, a := range artifacts {
		if allowedKinds != nil && !allowedKinds[a.Kind] {
			continue
		}
		if searchLower != "" && !matchesSearch(a, searchLower) {
			continue
		}
		filtered = append(filtered, a)
	}
	return filtered
}

// matchesSearch returns true if any of the artifact's text fields contain the query.
func matchesSearch(a catalog.DiscoveredArtifact, query string) bool {
	return strings.Contains(strings.ToLower(a.Name), query) ||
		strings.Contains(strings.ToLower(a.DisplayName), query) ||
		strings.Contains(strings.ToLower(a.Description), query) ||
		strings.Contains(strings.ToLower(a.Category), query) ||
		strings.Contains(strings.ToLower(a.Source), query)
}

// discoveredArtifactFilterMap builds a homogeneous map for CEL -w/-e evaluation
// so optional fields omitted by json omitempty never fail with "no such key".
func discoveredArtifactFilterMap(a catalog.DiscoveredArtifact) map[string]any {
	tags := a.Tags
	if tags == nil {
		tags = []string{}
	}
	maintainers := a.Maintainers
	if maintainers == nil {
		maintainers = []string{}
	}
	links := a.Links
	if links == nil {
		links = []catalog.DiscoveredLink{}
	}
	providers := a.Providers
	if providers == nil {
		providers = []string{}
	}
	parameters := a.Parameters
	if parameters == nil {
		parameters = []string{}
	}
	annotations := a.Annotations
	if annotations == nil {
		annotations = map[string]string{}
	}
	return map[string]any{
		"kind":          string(a.Kind),
		"name":          a.Name,
		"latestVersion": a.LatestVersion,
		"description":   a.Description,
		"displayName":   a.DisplayName,
		"category":      a.Category,
		"tags":          tags,
		"maintainers":   maintainers,
		"links":         links,
		"providers":     providers,
		"parameters":    parameters,
		"source":        a.Source,
		"annotations":   annotations,
	}
}

// writeIndexList writes the index artifact list using kvx output options.
// Structured, tree, interactive, and expression modes get the full DiscoveredArtifact
// metadata; table/list/text output gets a flat IndexListItem without array fields
// after evaluating any -w filter against the full artifact fields.
func writeIndexList(artifacts []catalog.DiscoveredArtifact, outputOpts *kvx.OutputOptions) error {
	if artifacts == nil {
		artifacts = []catalog.DiscoveredArtifact{}
	}
	renderOpts := *outputOpts
	if renderOpts.Where != "" {
		filtered, err := kvx.FilterSliceWhere(renderOpts.Where, artifacts, func(a catalog.DiscoveredArtifact) any {
			return discoveredArtifactFilterMap(a)
		})
		if err != nil {
			return err
		}
		artifacts = filtered
		renderOpts.Where = ""
	}
	if renderOpts.Expression != "" && !kvx.IsStructuredFormat(renderOpts.Format) {
		maps := make([]map[string]any, len(artifacts))
		for i, a := range artifacts {
			maps[i] = discoveredArtifactFilterMap(a)
		}
		return renderOpts.Write(maps)
	}
	if kvx.IsStructuredFormat(renderOpts.Format) || kvx.IsDiagramFormat(renderOpts.Format) || renderOpts.Interactive || renderOpts.Expression != "" {
		return renderOpts.Write(artifacts)
	}

	items := make([]IndexListItem, len(artifacts))
	for i, a := range artifacts {
		items[i] = IndexListItem{
			Kind:          string(a.Kind),
			Name:          a.Name,
			LatestVersion: a.LatestVersion,
			DisplayName:   a.DisplayName,
			Category:      a.Category,
		}
	}
	return renderOpts.Write(items)
}

// writeIndexDiff writes the index diff entries using kvx output options.
func writeIndexDiff(diff catalog.IndexDiffSummary, outputOpts *kvx.OutputOptions) error {
	items := make([]IndexDiffItem, len(diff.Entries))
	for i, e := range diff.Entries {
		items[i] = IndexDiffItem{
			Change:        string(e.Change),
			Kind:          string(e.Kind),
			Name:          e.Name,
			LatestVersion: e.LatestVersion,
			PrevVersion:   e.PrevVersion,
		}
	}

	diffOpts := *outputOpts
	diffOpts.DisplaySchemaJSON = indexDiffSchemaJSON
	diffOpts.ColumnOrder = []string{"change", "kind", "name", "latestVersion", "prevVersion"}
	diffOpts.ColumnHints = indexDiffColumnHints
	return diffOpts.Write(items)
}
