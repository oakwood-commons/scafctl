// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// UpdateOptions holds options for the update command.
type UpdateOptions struct {
	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	CacheDir  string
	Kind      string
	Target    string
	Platform  string
	NoCache   bool
	DryRun    bool
	All       bool
	flags.KvxOutputFlags
}

// updateResultItem is the display-friendly representation of an update entry.
type updateResultItem struct {
	Name       string `json:"name" yaml:"name"`
	Kind       string `json:"kind" yaml:"kind"`
	OldVersion string `json:"oldVersion" yaml:"oldVersion"`
	NewVersion string `json:"newVersion" yaml:"newVersion"`
	Status     string `json:"status" yaml:"status"`
}

// updateColumnHints controls table column display for update results.
var updateColumnHints = map[string]tui.ColumnHint{
	"name":       {DisplayName: "Name", MaxWidth: 24, Priority: 20, Required: true, Flex: true},
	"kind":       {DisplayName: "Kind", MaxWidth: 14, Priority: 16, Required: true},
	"status":     {DisplayName: "Status", MaxWidth: 12, Priority: 18, Required: true, Format: "status"},
	"newVersion": {DisplayName: "To", MaxWidth: 15, Priority: 14},
	"oldVersion": {DisplayName: "From", MaxWidth: 15, Priority: 10},
}

// CommandUpdate creates the update subcommand.
func CommandUpdate(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binaryName := resolveBinaryName(cliParams)

	opts := &UpdateOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binaryName},
	}

	cmd := &cobra.Command{
		Use:          "update [plugin-name ...]",
		Short:        "Update cached plugins to newer versions",
		SilenceUsage: true,
		Long: strings.ReplaceAll(heredoc.Doc(`
			Check for and install newer versions of cached provider and
			auth-handler plugins.

			Plugin names can include an exact version (name@version) to pin
			to a specific release. Use --kind to scope updates to provider or
			auth-handler plugins, and --target to constrain how far updates
			are allowed to move (latest, minor, patch).

			Examples:
			  # Update all cached plugins to latest
			  scafctl plugins update --all

			  # Preview updates without downloading
			  scafctl plugins update --all --dry-run

			  # Update specific plugins
			  scafctl plugins update github entra exec

			  # Update only auth-handler plugins
			  scafctl plugins update --all --kind auth-handler

			  # Update to exact version
			  scafctl plugins update exec@0.6.0

			  # Constrain to same major version
			  scafctl plugins update --all --target minor

			  # Constrain to same minor version
			  scafctl plugins update github --target patch
		`), settings.CliBinaryName, binaryName),
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			w := writer.FromContext(cmd.Context())
			if w == nil {
				w = writer.New(ioStreams, cliParams)
			}
			ctx := writer.WithWriter(cmd.Context(), w)

			lgr := logger.FromContext(cmd.Context())
			if lgr != nil {
				ctx = logger.WithLogger(ctx, lgr)
			}

			kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(ctx),
				kvx.WithOutputNoColor(cliParams != nil && cliParams.NoColor),
				kvx.WithOutputColumnHints(updateColumnHints),
				kvx.WithOutputColumnOrder([]string{"name", "kind", "oldVersion", "newVersion", "status"}),
			)

			return runUpdate(ctx, opts, args, kvxOpts)
		},
	}

	cmd.Flags().BoolVar(&opts.All, "all", false, "Update all cached plugins (required when no positional args)")
	cmd.Flags().StringVar(&opts.Kind, "kind", "", "Filter by plugin kind: provider or auth-handler")
	cmd.Flags().StringVar(&opts.Target, "target", "latest", "Version boundary: latest, minor (same major/^), patch (same minor/~)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview what would change without downloading")
	cmd.Flags().StringVar(&opts.Platform, "platform", "", "Target platform override")
	cmd.Flags().BoolVar(&opts.NoCache, "no-cache", false, "Force fresh fetch from catalog")
	cmd.Flags().StringVar(&opts.CacheDir, "cache-dir", "", fmt.Sprintf("Plugin cache directory (default: $XDG_CACHE_HOME/%s/plugins/)", path))
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

func runUpdate(ctx context.Context, opts *UpdateOptions, args []string, kvxOpts *kvx.OutputOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	if opts.Kind != "" && !solution.PluginKind(opts.Kind).IsValid() {
		err := fmt.Errorf("invalid plugin kind %q (valid: provider, auth-handler)", opts.Kind)
		w.Errorf("%s", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if opts.Platform != "" {
		if err := plugin.ValidateTargetPlatform(opts.Platform); err != nil {
			w.Errorf("%s", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	// Parse and validate name@version from args, preserving argument order.
	var names []string
	var pinned map[string]string // name -> exact version
	var pinnedOrder []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "@") || strings.HasSuffix(arg, "@") {
			err := fmt.Errorf("invalid plugin reference %q: expected <name>[@<version>]", arg)
			w.Errorf("%s", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		name, ver := plugin.ParseNameVersion(arg)
		bareName, _ := plugin.PluginKindFromCacheKey(name)
		if !plugin.IsValidPluginSegment(name) || !plugin.IsValidPluginSegment(bareName) {
			err := fmt.Errorf("invalid plugin name %q: must be a single path segment", name)
			w.Errorf("%s", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if strings.HasPrefix(name, "auth-handler-") && opts.Kind != "" && opts.Kind != string(solution.PluginKindAuthHandler) {
			err := fmt.Errorf("plugin %q conflicts with --kind %s", name, opts.Kind)
			w.Errorf("%s", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if ver != "" && (ver == "." || ver == ".." || strings.ContainsAny(ver, `/\`)) {
			err := fmt.Errorf("invalid plugin version %q", ver)
			w.Errorf("%s", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		names = append(names, name)
		if ver != "" {
			if pinned == nil {
				pinned = make(map[string]string)
			}
			if _, exists := pinned[name]; !exists {
				pinnedOrder = append(pinnedOrder, name)
			}
			pinned[name] = ver
		}
	}

	if len(names) == 0 && !opts.All {
		err := fmt.Errorf("no plugin names specified; use positional args or --all")
		w.Errorf("%s", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Validate target.
	target := plugin.UpdateTarget(opts.Target)
	switch target {
	case plugin.UpdateTargetLatest, plugin.UpdateTargetMinor, plugin.UpdateTargetPatch:
		// valid
	default:
		err := fmt.Errorf("invalid --target %q (valid: latest, minor, patch)", opts.Target)
		w.Errorf("%s", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	binaryName := resolveBinaryName(opts.CliParams)
	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = settings.PluginCacheDirFor(binaryName)
	}

	cache := plugin.NewCache(cacheDir)
	quietOutput := kvxOpts != nil && kvx.IsQuietFormat(kvxOpts.Format)

	// Resolve effective platform for pinned version lookups before building remote catalogs.
	pinnedPlatform := opts.Platform
	if pinnedPlatform == "" {
		pinnedPlatform = plugin.CurrentPlatform()
	}

	// Reject ambiguous version pins when both provider and auth-handler are cached without --kind.
	for _, rawName := range pinnedOrder {
		matchedKeys := plugin.ResolveUpdateCachedKeys(ctx, cache, rawName, opts.Kind, pinnedPlatform)
		if len(matchedKeys) > 1 {
			bareName, _ := plugin.PluginKindFromCacheKey(rawName)
			err := fmt.Errorf("plugin %q has both provider and auth-handler cached; specify --kind provider or --kind auth-handler when pinning a version", bareName)
			w.Errorf("%s", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	// Expand aliased handler/provider names to their cached keys when present on disk.
	var planNames []string
	if !opts.All {
		seenPlanNames := make(map[string]bool, len(names))
		for _, rawName := range names {
			matched := plugin.ResolveUpdateCachedKeys(ctx, cache, rawName, opts.Kind, pinnedPlatform)
			if len(matched) == 0 {
				if !seenPlanNames[rawName] {
					seenPlanNames[rawName] = true
					planNames = append(planNames, rawName)
				}
				continue
			}
			for _, k := range matched {
				if !seenPlanNames[k] {
					seenPlanNames[k] = true
					planNames = append(planNames, k)
				}
			}
		}
	}

	// Build catalog chain(s) honoring provider and auth-handler policy flags.
	appCfg := config.FromContext(ctx)
	excludeOfficialProv := appCfg != nil && appCfg.Settings.DisableOfficialProviders
	lgr := logger.FromContext(ctx)
	var chainLogger logr.Logger
	if lgr != nil {
		chainLogger = *lgr
	} else {
		chainLogger = logr.Discard()
	}

	warnOpt := catalog.WithPluginWarningHandler(func(msg string) {
		if !quietOutput {
			w.WarnStderrf("%s", msg)
		}
	})

	remoteFetcher, err := catalog.BuildRemotePluginFetcher(
		appCfg,
		auth.RegistryFromContext(ctx),
		chainLogger,
		catalog.WithChainContext(ctx),
		warnOpt,
	)
	if err != nil {
		chainLogger.V(1).Info("remote catalogs not available, proceeding without catalog", "error", err)
	}

	var provRemoteFetcher *catalog.PluginFetcher
	if excludeOfficialProv {
		cfgNoOfficial := *appCfg
		cfgNoOfficial.Settings.DisableOfficialCatalog = true
		if pf, pfErr := catalog.BuildRemotePluginFetcher(&cfgNoOfficial, auth.RegistryFromContext(ctx), chainLogger, catalog.WithChainContext(ctx), warnOpt); pfErr == nil && pf != nil {
			provRemoteFetcher = pf
		}
	}

	var catalogFetcher plugin.CatalogFetcher
	if remoteFetcher != nil || provRemoteFetcher != nil || excludeOfficialProv || (appCfg != nil && (appCfg.Settings.DisableOfficialAuthHandlers || appCfg.Settings.DisableThirdPartyAuthHandlers)) {
		catalogFetcher = plugin.NewPolicyCatalogFetcher(ctx, plugin.PolicyCatalogFetcherConfig{
			DefaultFetcher:           remoteFetcher,
			ProviderFetcher:          provRemoteFetcher,
			ExcludeOfficialProviders: excludeOfficialProv,
		})
	}

	// Plan updates.
	plan, err := plugin.PlanUpdates(ctx, cache, catalogFetcher, plugin.UpdateOptions{
		Names:          planNames,
		ExactCacheKeys: true,
		Kind:           opts.Kind,
		All:            opts.All,
		Target:         target,
		Platform:       opts.Platform,
	})
	if err != nil {
		w.Errorf("failed to plan updates: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	// Apply pinned versions in deterministic argument order.
	for _, rawName := range pinnedOrder {
		ver := pinned[rawName]
		matchedKeys := plugin.ResolveUpdateCachedKeys(ctx, cache, rawName, opts.Kind, pinnedPlatform)
		bareRaw, _ := plugin.PluginKindFromCacheKey(rawName)
		if len(matchedKeys) == 0 {
			plan.Failed = removeFailedByNameAndKind(plan.Failed, bareRaw, opts.Kind)
			plan.Failed = append(plan.Failed, plugin.UpdateError{
				Name:  bareRaw,
				Kind:  opts.Kind,
				Error: "not found in cache; use 'plugins install' to add it",
			})
			continue
		}

		cacheKey := matchedKeys[0]
		bareName, inferredKind := plugin.PluginKindFromCacheKey(cacheKey)
		plan.Failed = removeFailedByNameAndKind(plan.Failed, bareName, string(inferredKind))

		if inferredKind == solution.PluginKindAuthHandler {
			if policyErr := plugin.CheckAuthHandlerUpdatePolicy(ctx, bareName); policyErr != nil {
				plan.Updates = removeUpdateByNameAndKind(plan.Updates, bareName, string(inferredKind))
				plan.Failed = append(plan.Failed, plugin.UpdateError{
					Name:  bareName,
					Kind:  string(inferredKind),
					Error: policyErr.Error(),
				})
				continue
			}
		}

		found := false
		for i := range plan.Updates {
			if plan.Updates[i].Name == bareName && plan.Updates[i].Kind == string(inferredKind) {
				plan.Updates[i].NewVersion = ver
				found = true
				break
			}
		}
		if !found {
			_, currentVer, ok := cache.GetLatestCached(cacheKey, pinnedPlatform)
			if !ok {
				plan.Failed = append(plan.Failed, plugin.UpdateError{
					Name:  bareName,
					Kind:  string(inferredKind),
					Error: "not found in cache; use 'plugins install' to add it",
				})
				continue
			}
			if ver != currentVer {
				plan.Updates = append(plan.Updates, plugin.UpdateEntry{
					Name:       bareName,
					Kind:       string(inferredKind),
					OldVersion: currentVer,
					NewVersion: ver,
				})
			}
		}
	}

	// Report failures.
	if !quietOutput {
		for _, f := range plan.Failed {
			w.WarnStderrf("%s: %s", f.Name, f.Error)
		}
	}

	if len(plan.Updates) == 0 {
		if err := writeEmptySliceResults[updateResultItem](kvxOpts); err != nil {
			return err
		}
		if len(plan.Failed) > 0 {
			return failedPlanError(plan.Failed)
		}
		if !quietOutput {
			w.PlainStderrf("All plugins are up to date.")
		}
		return nil
	}

	// Build display items.
	items := make([]updateResultItem, 0, len(plan.Updates))
	for _, u := range plan.Updates {
		items = append(items, updateResultItem{
			Name:       u.Name,
			Kind:       u.Kind,
			OldVersion: u.OldVersion,
			NewVersion: u.NewVersion,
			Status:     "pending",
		})
	}

	if opts.DryRun {
		if !quietOutput {
			w.PlainStderrf("Dry run: %d plugin(s) would be updated:", len(plan.Updates))
		}
		if err := kvxOpts.Write(items); err != nil {
			return err
		}
		return failedPlanError(plan.Failed)
	}

	// Guard: downloading requires an active remote catalog chain.
	if remoteFetcher == nil && provRemoteFetcher == nil {
		err := fmt.Errorf("cannot download updates: no remote catalogs available")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	sigPolicy, sigErr := prepare.ResolveSignaturePolicy(ctx, appCfg, nil, chainLogger)
	if sigErr != nil {
		w.Errorf("%v", sigErr)
		return exitcode.WithCode(sigErr, exitcode.ConfigError)
	}

	// Perform the updates by fetching new versions.
	if !quietOutput {
		w.PlainStderrf("Updating %d plugin(s)...", len(plan.Updates))
	}

	newKindFetcher := func(cf plugin.CatalogFetcher) *plugin.Fetcher {
		return plugin.NewFetcher(plugin.FetcherConfig{
			CatalogFetcher:  cf,
			Cache:           cache,
			Platform:        opts.Platform,
			NoCache:         opts.NoCache,
			BinaryName:      binaryName,
			Logger:          chainLogger,
			SignaturePolicy: sigPolicy,
		})
	}

	authFetcher := newKindFetcher(plugin.NewPolicyCatalogFetcher(ctx, plugin.PolicyCatalogFetcherConfig{
		DefaultFetcher: remoteFetcher,
	}))
	provFetcher := authFetcher
	if excludeOfficialProv {
		provFetcher = newKindFetcher(plugin.NewPolicyCatalogFetcher(ctx, plugin.PolicyCatalogFetcherConfig{
			DefaultFetcher:           provRemoteFetcher,
			ProviderFetcher:          provRemoteFetcher,
			ExcludeOfficialProviders: true,
		}))
	}

	invalidateDefaultCaches := isDefaultPluginCacheDir(cacheDir, binaryName)
	var descCache *plugin.DescriptorCache
	var authInfoCache *plugin.AuthHandlerInfoCache
	if invalidateDefaultCaches {
		descCache = descriptorCacheFor(binaryName)
		authInfoCache = authHandlerInfoCacheFor(binaryName)
	}

	results := make([]plugin.FetchResult, 0, len(plan.Updates))
	defer func() {
		releaseFetchResults(results)
	}()

	for _, u := range plan.Updates {
		dep := solution.PluginDependency{
			Name:    u.Name,
			Kind:    solution.PluginKind(u.Kind),
			Version: u.NewVersion,
		}
		f := authFetcher
		if dep.Kind == solution.PluginKindProvider {
			f = provFetcher
		}
		batch, fetchErr := f.FetchPlugins(ctx, []solution.PluginDependency{dep}, nil)
		if fetchErr != nil {
			releaseFetchResults(batch)
			w.Errorf("failed to fetch updates: %v", fetchErr)
			return exitcode.WithCode(fetchErr, exitcode.CatalogError)
		}
		for i := range batch {
			if invalidateDefaultCaches && batch[i].Path != "" {
				switch batch[i].Kind {
				case solution.PluginKindProvider:
					invalidateProviderDescriptorAliases(ctx, descCache, batch[i].Name)
				case solution.PluginKindAuthHandler:
					invalidateAuthHandlerInfoAliases(ctx, authInfoCache, batch[i].Name)
				}
			}
			verified, verifyErr := f.VerifyCachedResult(ctx, batch[i])
			if verifyErr != nil {
				releaseFetchResults(batch[i:])
				w.Errorf("verifying cached plugin %q (%s): %v", batch[i].Name, batch[i].Kind, verifyErr)
				return exitcode.WithCode(verifyErr, exitcode.CatalogError)
			}
			results = append(results, verified)
		}
	}

	resultItems := make([]updateResultItem, 0, len(results))
	for i, r := range results {
		status := "updated"
		if r.FromCache {
			status = "cached"
		}
		resultItems = append(resultItems, updateResultItem{
			Name:       r.Name,
			Kind:       string(r.Kind),
			OldVersion: plan.Updates[i].OldVersion,
			NewVersion: r.Version,
			Status:     status,
		})
	}

	if err := kvxOpts.Write(resultItems); err != nil {
		return fmt.Errorf("rendering output: %w", err)
	}

	if !quietOutput {
		w.PlainStderrf("Updated %d plugin(s).", len(results))
	}
	return failedPlanError(plan.Failed)
}

func removeUpdateByNameAndKind(updates []plugin.UpdateEntry, name, kind string) []plugin.UpdateEntry {
	if len(updates) == 0 {
		return updates
	}
	out := updates[:0]
	for _, u := range updates {
		if u.Name == name && (kind == "" || u.Kind == "" || u.Kind == kind) {
			continue
		}
		out = append(out, u)
	}
	return out
}

func removeFailedByNameAndKind(failed []plugin.UpdateError, name, kind string) []plugin.UpdateError {
	if len(failed) == 0 {
		return failed
	}
	out := failed[:0]
	for _, f := range failed {
		if f.Name == name && (kind == "" || f.Kind == "" || f.Kind == kind) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func failedPlanError(failed []plugin.UpdateError) error {
	if len(failed) == 0 {
		return nil
	}
	if len(failed) == 1 {
		return exitcode.WithCode(fmt.Errorf("%s: %s", failed[0].Name, failed[0].Error), exitcode.CatalogError)
	}
	return exitcode.WithCode(
		fmt.Errorf("failed to resolve %d plugins (first: %s: %s)", len(failed), failed[0].Name, failed[0].Error),
		exitcode.CatalogError,
	)
}
