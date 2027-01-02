// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// probeInstalledAuthHandlerInfo probes static handler metadata directly from a
// fetched plugin binary. Package-level variable for deterministic unit testing.
var probeInstalledAuthHandlerInfo = plugin.ProbeAuthHandlerInfo

// probeInstalledProviderDescriptor probes a provider descriptor from a fetched
// plugin binary. Package-level variable for deterministic unit testing.
var probeInstalledProviderDescriptor = plugin.ProbePluginDescriptor

// InstalledPluginItem represents a single plugin entry in structured install output.
type InstalledPluginItem struct {
	Name    string `json:"name" yaml:"name" doc:"Plugin name" maxLength:"255" example:"exec"`
	Kind    string `json:"kind" yaml:"kind" doc:"Plugin kind (provider or auth-handler)" maxLength:"32" example:"provider"`
	Version string `json:"version" yaml:"version" doc:"Resolved or planned version" maxLength:"64" example:"0.7.1"`
	Source  string `json:"source" yaml:"source" doc:"Install source (catalog, cache, or planned)" maxLength:"32" example:"catalog"`
	Path    string `json:"path,omitempty" yaml:"path,omitempty" doc:"Cached binary path" maxLength:"4096" example:"/home/user/.cache/scafctl/plugins/exec/0.7.1/linux-amd64/exec"`
}

// InstallResult is the structured result envelope for 'plugins install'.
type InstallResult struct {
	Plugins []InstalledPluginItem `json:"plugins" yaml:"plugins" doc:"Installed or planned plugins" maxItems:"1000"`
	Count   int                   `json:"count" yaml:"count" doc:"Number of plugins" maximum:"1000" example:"1"`
	DryRun  bool                  `json:"dryRun,omitempty" yaml:"dryRun,omitempty" doc:"Whether this was a dry run"`
}

var installColumnHints = map[string]tui.ColumnHint{
	"name":    {DisplayName: "Name", MaxWidth: 48, Priority: 20, Required: true},
	"kind":    {DisplayName: "Kind", MaxWidth: 14, Priority: 16, Required: true},
	"version": {DisplayName: "Version", MaxWidth: 14, Priority: 12},
	"source":  {DisplayName: "Source", MaxWidth: 12, Priority: 10},
	"path":    {DisplayName: "Path", MaxWidth: 28, Priority: 6, Flex: true},
}

// InstallOptions holds options for the install command.
type InstallOptions struct {
	CliParams  *settings.Run
	IOStreams  *terminal.IOStreams
	File       string
	Platform   string
	CacheDir   string
	NoCache    bool
	IfMissing  bool
	Official   bool
	Kind       string
	Version    string
	PreRelease bool
	DryRun     bool
	flags.KvxOutputFlags
}

// CommandInstall creates the install subcommand.
func CommandInstall(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := resolveBinaryName(cliParams)
	opts := &InstallOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binName + " plugins install"},
	}

	cmd := &cobra.Command{
		Use:          "install [plugin-name ...]",
		Short:        "Pre-fetch plugin binaries by name or from a solution",
		SilenceUsage: true,
		Long: cmdutil.ReplaceBinaryName(heredoc.Doc(`
			Pre-fetch and cache provider and auth-handler plugin binaries.
			Plugins can be specified by name (standalone mode) or loaded from
			a solution's bundle.plugins section (solution mode).

			In standalone mode, when --kind is omitted, scafctl automatically
			detects whether each name refers to a provider, an auth-handler
			(official allowlist or auth.handlers.<name>.plugin config pin), or
			both. Unversioned dual-kind plugins (such as github) install both
			the provider and auth-handler binaries; versioned dual-kind plugins
			require an explicit --kind provider or --kind auth-handler flag.

			Examples:
			  # Install all official external providers and auth handlers
			  scafctl plugins install --official

			  # Pre-fetch missing official plugins for offline use
			  scafctl plugins install --official --if-missing

			  # Install an auth-handler plugin (auto-detected)
			  scafctl plugins install entra

			  # Install both provider and auth-handler for github
			  scafctl plugins install github

			  # Install a specific version of a dual-kind plugin
			  scafctl plugins install github@0.5.0 --kind provider

			  # Install multiple plugins
			  scafctl plugins install entra exec hcl

			  # Install a pre-release version matching a constraint
			  scafctl plugins install exec --version ">=0.3.0" --pre-release

			  # Install multiple plugins only if missing from local cache (no network when warm)
			  scafctl plugins install --if-missing entra exec hcl

			  # Bypass the local cache and re-fetch from the catalog
			  scafctl plugins install entra --no-cache

			  # Install plugins from a solution file
			  scafctl plugins install -f solution.yaml

			  # Install for a different platform (e.g., for CI)
			  scafctl plugins install -f solution.yaml --platform linux/amd64
		`), binName),
		Args: cobra.ArbitraryArgs,
		ValidArgsFunction: func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			return plugin.CompleteInstallPluginNames(cmd.Context(), opts.Kind, args), cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			w := writer.FromContext(cmd.Context())
			if w == nil {
				w = writer.New(ioStreams, cliParams)
			}
			ctx := writer.WithWriter(cmd.Context(), w)
			if cliParams != nil {
				ctx = settings.IntoContext(ctx, cliParams)
			}

			lgr := logger.FromContext(cmd.Context())
			if lgr != nil {
				ctx = logger.WithLogger(ctx, lgr)
			}

			opts.FormatExplicit = cmd.Flags().Changed("output")
			opts.AppName = cmd.CommandPath()

			return runInstall(ctx, opts, args)
		},
	}

	cmd.Flags().StringVarP(&opts.File, "file", "f", "", "Path to solution file (auto-discovered if not provided)")
	cmd.Flags().StringVar(&opts.Platform, "platform", "", "Target platform (default: current, e.g., linux/amd64)")
	cmd.Flags().StringVar(&opts.CacheDir, "cache-dir", "", fmt.Sprintf("Plugin cache directory (default: $XDG_CACHE_HOME/%s/plugins/)", path))
	cmd.Flags().BoolVar(&opts.NoCache, "no-cache", false, "Bypass the plugin cache and fetch directly from the catalog")
	cmd.Flags().BoolVar(&opts.IfMissing, "if-missing", false, "Skip catalog lookups and metadata probing for plugins already satisfied by the local cache")
	cmd.Flags().BoolVar(&opts.Official, "official", false, "Pre-fetch all official external providers and auth handlers")
	cmd.Flags().StringVar(&opts.Kind, "kind", "", "Plugin kind: provider or auth-handler (auto-detected when omitted)")
	cmd.Flags().StringVar(&opts.Version, "version", "", "Version constraint for standalone plugins (e.g., \">=0.3.0\", \"latest\")")
	cmd.Flags().BoolVar(&opts.PreRelease, "pre-release", false, "Include pre-release versions when resolving unpinned or range constraints")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Show what would be installed without fetching")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

func runInstall(ctx context.Context, opts *InstallOptions, args []string) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	binName := resolveBinaryName(opts.CliParams)
	invPrefix := settings.InvocationPrefixFromContext(ctx)
	if invPrefix == settings.CliBinaryName && binName != "" {
		invPrefix = binName
	}
	appName := opts.AppName
	if appName == "" {
		appName = invPrefix + " plugins install"
	}
	kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
		kvx.WithIOStreams(opts.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(opts.CliParams != nil && opts.CliParams.NoColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputColumnOrder([]string{"name", "kind", "version", "source", "path"}),
		kvx.WithOutputColumnHints(installColumnHints),
	)
	shouldKvx := cmdutil.ShouldUseKvx(kvxOpts)
	quiet := kvx.IsQuietFormat(kvxOpts.Format)

	if opts.IfMissing && opts.NoCache {
		err := errors.New("--if-missing and --no-cache are mutually exclusive")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if opts.Official && len(args) > 0 {
		err := errors.New("--official cannot be combined with positional plugin names")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if opts.Official && opts.File != "" {
		err := errors.New("--official and --file (-f) are mutually exclusive")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if opts.Platform != "" {
		if err := plugin.ValidateTargetPlatform(opts.Platform); err != nil {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	if opts.PreRelease {
		ctx = catalog.WithIncludePreRelease(ctx)
	}

	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = settings.PluginCacheDirFor(binName)
	}

	var standalonePlans []plugin.StandaloneInstallPlan
	var solutionDeps []solution.PluginDependency
	var lockPlugins []bundler.LockPlugin

	switch {
	case opts.Official:
		w.Verbosef("Official mode: planning official plugins")
		plans, err := plugin.PlanOfficialPlugins(ctx, opts.Kind, opts.Version)
		if err != nil {
			w.Errorf("%v", err)
			return err
		}
		standalonePlans = plans
		if len(standalonePlans) == 0 && !shouldKvx && !quiet {
			w.Info("No official external plugins to install.")
		}
	case len(args) > 0:
		w.Verbosef("Standalone mode: resolving %d plugin name(s)", len(args))
		plans, err := plugin.PlanStandalonePlugins(ctx, args, opts.Kind, opts.Version)
		if err != nil {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, plugin.StandaloneResolveExitCode(err))
		}
		standalonePlans = make([]plugin.StandaloneInstallPlan, 0, len(plans))
		for _, p := range plans {
			if (p.Mode == plugin.StandaloneInstallSingle || p.Mode == plugin.StandaloneInstallUnknownFallback) &&
				isBuiltinProviderInstallDep(p.Dependency) {
				w.Verbosef("Skipping built-in provider %q (compiled into %s)", p.Dependency.DisplayName(), binName)
				continue
			}
			standalonePlans = append(standalonePlans, p)
		}
		if len(standalonePlans) == 0 && !shouldKvx && !quiet {
			w.Infof("All requested plugins are built-in to %s -- nothing to install.", binName)
		}
	default:
		w.Verbosef("Solution mode: loading plugins from file")
		var (
			rawDeps          []solution.PluginDependency
			resolvedFilePath string
			err              error
		)
		rawDeps, lockPlugins, resolvedFilePath, err = loadPluginsFromSolutionWithPath(ctx, opts, !shouldKvx && !quiet, !quiet)
		if err != nil {
			return reclassifyLoadError(err)
		}
		if len(rawDeps) > 0 {
			for _, dep := range rawDeps {
				if isBuiltinProviderInstallDep(dep) {
					w.Verbosef("Skipping built-in provider %q declared in bundle.plugins", dep.DisplayName())
					continue
				}
				solutionDeps = append(solutionDeps, dep)
			}
			if len(solutionDeps) == 0 && !shouldKvx && !quiet {
				w.Infof("All declared plugins are built-in to %s -- nothing to install.", binName)
			}
		}
		if len(solutionDeps) > 0 && len(lockPlugins) == 0 {
			if lockErr := checkAdjacentLockError(resolvedFilePath); lockErr != nil {
				w.Errorf("failed to load lock file: %v", lockErr)
				return exitcode.WithCode(lockErr, prepare.ErrorExitCode(lockErr))
			}
		}
	}

	var dryRunList []solution.PluginDependency
	if len(standalonePlans) > 0 {
		for _, plan := range standalonePlans {
			dryRunList = append(dryRunList, plan.DryRunDependencies()...)
		}
	} else {
		dryRunList = solutionDeps
	}

	if len(dryRunList) == 0 {
		if shouldKvx {
			return writeInstallEnvelope(kvxOpts, w, []InstalledPluginItem{}, opts.DryRun)
		}
		return nil
	}

	for _, p := range dryRunList {
		w.Verbosef("  Plugin: %s (kind=%s, version=%s)", p.DisplayName(), p.Kind, p.Version)
	}

	if opts.DryRun {
		if shouldKvx {
			items := make([]InstalledPluginItem, 0, len(dryRunList))
			for _, p := range dryRunList {
				ver := p.Version
				if ver == "" {
					ver = "latest"
				}
				items = append(items, InstalledPluginItem{
					Name:    p.DisplayName(),
					Kind:    string(p.Kind),
					Version: ver,
					Source:  "planned",
				})
			}
			return writeInstallEnvelope(kvxOpts, w, items, true)
		}
		w.Infof("Dry run: would install %d plugin(s):", len(dryRunList))
		for _, p := range dryRunList {
			ver := p.Version
			if ver == "" {
				ver = "latest"
			}
			w.Sublinef("%s (%s) %s", p.DisplayName(), p.Kind, ver)
		}
		return nil
	}

	cache := plugin.NewCache(cacheDir)
	appCfg := config.FromContext(ctx)
	excludeOfficialProv := appCfg != nil && appCfg.Settings.DisableOfficialProviders

	buildFetcher := func(excludeOfficial bool) (*plugin.Fetcher, error) {
		return prepare.BuildPluginFetcherWithConfig(ctx, prepare.PluginFetcherOverrides{
			Cache:                  cache,
			Platform:               opts.Platform,
			NoCache:                opts.NoCache,
			BinaryName:             binName,
			ExcludeOfficialCatalog: excludeOfficial,
		})
	}

	defaultFetcher, err := buildFetcher(false)
	if err != nil {
		w.Errorf("failed to build plugin catalog fetcher: %v", err)
		return exitcode.WithCode(err, installErrorExitCode(err))
	}
	provFetcher := defaultFetcher
	if excludeOfficialProv {
		provFetcher, err = buildFetcher(true)
		if err != nil {
			w.Errorf("failed to build plugin catalog fetcher: %v", err)
			return exitcode.WithCode(err, installErrorExitCode(err))
		}
	}

	effectivePlatform := opts.Platform
	if effectivePlatform == "" {
		effectivePlatform = plugin.CurrentPlatform()
	}
	canProbeHost := effectivePlatform == plugin.CurrentPlatform()
	updateMetadataCaches := isDefaultPluginCacheDir(cacheDir, binName)

	var descCache *plugin.DescriptorCache
	var authInfoCache *plugin.AuthHandlerInfoCache
	if updateMetadataCaches {
		descCache = descriptorCacheFor(binName)
		authInfoCache = authHandlerInfoCacheFor(binName)
	}

	invalidateResultMetadata := func(kind solution.PluginKind, artifactName, provName, handlerName string) {
		if !updateMetadataCaches {
			return
		}
		switch kind {
		case solution.PluginKindAuthHandler:
			targetHandler := handlerName
			if targetHandler == "" {
				targetHandler = artifactName
			}
			invalidateAuthHandlerInfoAliases(ctx, authInfoCache, targetHandler, artifactName)
		case solution.PluginKindProvider:
			targetProvider := provName
			if targetProvider == "" {
				targetProvider = artifactName
			}
			invalidateProviderDescriptorAliases(ctx, descCache, targetProvider, artifactName)
		}
	}

	var fetched []plugin.StandaloneFetchedPlugin
	defer func() {
		plugin.ReleaseStandaloneFetchedPlugins(fetched)
	}()

	if len(standalonePlans) > 0 {
		if !quiet {
			w.Stepf("Installing %d plugin(s)...", len(dryRunList))
		}
		installed, installErr := plugin.InstallStandalonePlans(ctx, standalonePlans, plugin.StandaloneInstallConfig{
			DefaultFetcher:  defaultFetcher,
			ProviderFetcher: provFetcher,
			IfMissing:       opts.IfMissing,
			OnFetched: func(r plugin.FetchResult, provName, handlerName string) {
				if !r.FromCache || !canProbeHost {
					invalidateResultMetadata(r.Kind, r.Name, provName, handlerName)
				}
			},
			OnSkippedCompanion: func(displayName string, skippedKind solution.PluginKind) {
				w.Verbosef("  Skipping %s (%s): not present in configured catalogs", displayName, skippedKind)
			},
		})
		if installErr != nil {
			w.Errorf("failed to install plugins: %v", installErr)
			return exitcode.WithCode(installErr, installErrorExitCode(installErr))
		}
		fetched = installed
	} else {
		if !quiet {
			w.Stepf("Installing %d plugin(s)...", len(solutionDeps))
		}
		installed, installErr := plugin.InstallSolutionPlugins(ctx, plugin.SolutionInstallConfig{
			Fetcher:      defaultFetcher,
			Dependencies: solutionDeps,
			LockPlugins:  lockPlugins,
			IfMissing:    opts.IfMissing,
			OnFetched: func(r plugin.FetchResult, localName string) {
				if !r.FromCache || !canProbeHost {
					invalidateResultMetadata(r.Kind, r.Name, localName, localName)
				}
			},
			OnFetchError: func(dep solution.PluginDependency) {
				invalidateResultMetadata(dep.PluginKind(), dep.ArtifactName(), dep.LocalName(), dep.LocalName())
			},
		})
		if installErr != nil {
			w.Errorf("failed to install plugins: %v", installErr)
			return exitcode.WithCode(installErr, installErrorExitCode(installErr))
		}
		fetched = installed
	}

	// Verify catalog-backed cache hits before reporting or probing metadata.
	// PreCached --if-missing hits intentionally skip remote digest verification
	// so warm caches operate completely offline.
	for i := range fetched {
		if fetched[i].PreCached {
			continue
		}
		verified, verifyErr := fetched[i].Fetcher.VerifyCachedResult(ctx, fetched[i].Result)
		if verifyErr != nil {
			w.Errorf("verifying cached plugin %q (%s): %v", fetched[i].Result.Name, fetched[i].Result.Kind, verifyErr)
			return exitcode.WithCode(verifyErr, installErrorExitCode(verifyErr))
		}
		fetched[i].Result = verified
	}

	clientOpts := installPluginClientOpts(opts.CliParams)
	items := make([]InstalledPluginItem, 0, len(fetched))
	for _, fe := range fetched {
		r := fe.Result
		src := "catalog"
		itemSrc := "catalog"
		if r.FromCache {
			src = "cache (already installed)"
			itemSrc = "cache"
		}
		items = append(items, InstalledPluginItem{
			Name:    r.Name,
			Kind:    string(r.Kind),
			Version: r.Version,
			Source:  itemSrc,
			Path:    r.Path,
		})
		if !shouldKvx && !quiet {
			w.Sublinef("%s@%s (%s, %s) -> %s", r.Name, r.Version, r.Kind, src, r.Path)
		}

		if !updateMetadataCaches || fe.PreCached {
			continue
		}

		switch r.Kind {
		case solution.PluginKindAuthHandler:
			targetHandler := fe.HandlerName
			if targetHandler == "" {
				targetHandler = r.Name
			}
			if !canProbeHost {
				invalidateAuthHandlerInfoAliases(ctx, authInfoCache, targetHandler, r.Name)
				continue
			}
			fp, hasFP := plugin.StatBinaryFingerprint(r.Path)
			info, probeErr := probeInstalledAuthHandlerInfo(ctx, r.Path, targetHandler, clientOpts...)
			if probeErr != nil {
				invalidateAuthHandlerInfoAliases(ctx, authInfoCache, targetHandler, r.Name)
				w.Verbosef("  Skipped metadata cache probe for auth-handler %q: %v", targetHandler, probeErr)
			} else if info != nil && hasFP {
				_ = authInfoCache.PutForFingerprint(targetHandler, fp, *info)
				probeOrInvalidateSiblingAuthHandlers(ctx, authInfoCache, r.Path, r.Name, targetHandler, fp, clientOpts)
			}

		case solution.PluginKindProvider:
			targetProvider := fe.ProviderName
			if targetProvider == "" {
				targetProvider = r.Name
			}
			invalidateProviderDescriptorAliases(ctx, descCache, targetProvider, r.Name)
			if !canProbeHost {
				continue
			}
			fp, hasFP := plugin.StatBinaryFingerprint(r.Path)
			if desc, probeErr := probeInstalledProviderDescriptor(ctx, r.Path, targetProvider); probeErr == nil && desc != nil && hasFP {
				key := desc.Name
				if key == "" {
					key = targetProvider
				}
				_ = descCache.PutForFingerprint(key, fp, *desc)
				if targetProvider != key {
					_ = descCache.PutForFingerprint(targetProvider, fp, *desc)
				}
			}
		}
	}

	if shouldKvx {
		return writeInstallEnvelope(kvxOpts, w, items, false)
	}

	w.Successf("Installed %d plugin(s).", len(fetched))
	return nil
}

func isBuiltinProviderInstallDep(dep solution.PluginDependency) bool {
	return provider.IsBuiltinProviderDependency(
		string(dep.PluginKind()),
		dep.ArtifactName(),
		dep.CatalogName(),
		dep.HasBuilt(),
		dep.HasRegistry(),
	)
}

func writeInstallEnvelope(kvxOpts *kvx.OutputOptions, w *writer.Writer, items []InstalledPluginItem, dryRun bool) error {
	if items == nil {
		items = []InstalledPluginItem{}
	}
	if kvxOpts.Where != "" {
		filtered, err := kvx.FilterSliceWhere(kvxOpts.Where, items, nil)
		if err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		items = filtered
		kvxOpts.Where = ""
	}
	res := InstallResult{
		Plugins: items,
		Count:   len(items),
		DryRun:  dryRun,
	}
	if err := cmdutil.WriteKvxResult(kvxOpts, res); err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	return nil
}

// probeOrInvalidateSiblingAuthHandlers updates sibling configured auth handlers
// referencing artifactName by invalidating any stale cache entry and probing each
// sibling under its own handler name rather than copying targetHandler's metadata.
func probeOrInvalidateSiblingAuthHandlers(
	ctx context.Context,
	authInfoCache *plugin.AuthHandlerInfoCache,
	binaryPath, artifactName, targetHandler string,
	fp plugin.BinaryFingerprint,
	clientOpts []plugin.ClientOption,
) {
	if authInfoCache == nil {
		return
	}
	appCfg := config.FromContext(ctx)
	var siblingHandlers []string
	configuredSet := make(map[string]bool)
	if appCfg != nil {
		for hName, hc := range appCfg.Auth.Handlers {
			if hc.Plugin != nil && hc.Plugin.Ref == artifactName && hName != targetHandler {
				siblingHandlers = append(siblingHandlers, hName)
				configuredSet[hName] = true
			}
		}
	}
	sort.Strings(siblingHandlers)
	for _, hName := range siblingHandlers {
		authInfoCache.Invalidate(hName)
		sibInfo, sibErr := probeInstalledAuthHandlerInfo(ctx, binaryPath, hName, clientOpts...)
		if sibErr == nil && sibInfo != nil {
			_ = authInfoCache.PutForFingerprint(hName, fp, *sibInfo)
		}
	}

	if authReg := authofficial.RegistryFromContext(ctx); authReg != nil {
		if authReg.Has(artifactName) && artifactName != targetHandler && !configuredSet[artifactName] {
			authInfoCache.Invalidate(artifactName)
		}
	}
}

func installPluginClientOpts(cliParams *settings.Run) []plugin.ClientOption {
	if cliParams != nil && logger.IsDebugLevel(cliParams.MinLogLevel) {
		return []plugin.ClientOption{plugin.WithDebugLogging()}
	}
	return nil
}

func reclassifyLoadError(err error) error {
	cause := err
	var exitErr *exitcode.ExitError
	if errors.As(err, &exitErr) && exitErr.Err != nil {
		cause = exitErr.Err
	}
	switch {
	case errors.Is(cause, os.ErrNotExist):
		return exitcode.WithCode(cause, exitcode.FileNotFound)
	case errors.Is(cause, fs.ErrPermission):
		return exitcode.WithCode(cause, exitcode.PermissionDenied)
	default:
		return err
	}
}

func checkAdjacentLockError(filePath string) error {
	if filePath == "" {
		return nil
	}
	_, err := bundler.LoadLockFile(filepath.Join(filepath.Dir(filePath), bundler.DefaultLockFileName))
	return err
}

func installErrorExitCode(err error) int {
	var exitErr *exitcode.ExitError
	if errors.As(err, &exitErr) && exitErr.Code != 0 {
		return exitErr.Code
	}
	code := prepare.ErrorExitCode(err)
	if code == exitcode.FileNotFound {
		return exitcode.CatalogError
	}
	return code
}

func loadSolution(path string) (*solution.Solution, error) {
	return loadSolutionWithContext(context.Background(), path)
}

func loadSolutionWithContext(ctx context.Context, path string) (*solution.Solution, error) {
	mat, err := load.NewFileLoader(load.WithParseOnly()).Load(ctx, source.Classification{
		Kind: source.KindLocalFile,
		Ref:  path,
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			return nil, fmt.Errorf("reading solution from %s: %w", path, err)
		}
		return nil, fmt.Errorf("parsing solution from %s: %w", path, err)
	}
	return mat.Solution, nil
}

// loadPluginsFromSolution loads plugin dependencies from a solution file.
func loadPluginsFromSolution(ctx context.Context, opts *InstallOptions, emitEmptyNotice bool) ([]solution.PluginDependency, []bundler.LockPlugin, error) {
	deps, lockPlugins, _, err := loadPluginsFromSolutionWithPath(ctx, opts, emitEmptyNotice, false)
	return deps, lockPlugins, err
}

func loadPluginsFromSolutionWithPath(ctx context.Context, opts *InstallOptions, emitEmptyNotice, emitDiscoveryNotice bool) ([]solution.PluginDependency, []bundler.LockPlugin, string, error) {
	w := writer.FromContext(ctx)

	filePath := opts.File
	if filePath == "" {
		discOpts := []load.DiscoverOption{load.WithDiscoveryMode(settings.DiscoveryModeResolver)}
		if !load.HasExplicitWorkingDirectory(ctx) {
			discOpts = append(discOpts, load.WithWalkParents(true))
		}
		disc, discErr := load.DiscoverFirst(ctx, load.DiscoveryRiskLow, discOpts...)
		if discErr != nil {
			if load.HasSkippedFiles(discErr) {
				w.Errorf("%v", discErr)
				return nil, nil, "", exitcode.WithCode(discErr, exitcode.FileNotFound)
			}
			err := fmt.Errorf("no plugin names or solution file provided; use positional args or --file (-f)")
			w.Errorf("%s", err)
			return nil, nil, "", exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if emitDiscoveryNotice {
			load.ReportDiscoveryNotice(ctx, &disc)
		}
		filePath = disc.Path
	}

	sol, err := loadSolutionWithContext(ctx, filePath)
	if err != nil {
		w.Errorf("failed to load solution: %v", err)
		return nil, nil, filePath, exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if len(sol.Bundle.Plugins) == 0 {
		if emitEmptyNotice {
			w.Infof("No plugins declared in solution — nothing to install.")
		}
		return nil, nil, filePath, nil
	}

	for _, dep := range sol.Bundle.Plugins {
		if !plugin.IsValidPluginSegment(dep.ArtifactName()) || (dep.IsAliased() && !plugin.IsValidPluginSegment(dep.LocalName())) {
			err := fmt.Errorf("invalid plugin dependency name %q in solution: must be a single path segment", dep.DisplayName())
			w.Errorf("%v", err)
			return nil, nil, filePath, exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if dep.Kind != "" && !dep.Kind.IsValid() {
			err := fmt.Errorf("invalid plugin kind %q for %q in solution", dep.Kind, dep.DisplayName())
			w.Errorf("%v", err)
			return nil, nil, filePath, exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if dep.Version != "" && (dep.Version == "." || dep.Version == ".." || strings.ContainsAny(dep.Version, `/\`)) {
			err := fmt.Errorf("invalid plugin version %q for %q in solution", dep.Version, dep.DisplayName())
			w.Errorf("%v", err)
			return nil, nil, filePath, exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	lockFile, _ := bundler.LoadLockFile(filepath.Join(filepath.Dir(filePath), bundler.DefaultLockFileName))
	var lockPlugins []bundler.LockPlugin
	if lockFile != nil {
		lockPlugins = lockFile.Plugins
	}

	return sol.Bundle.Plugins, lockPlugins, filePath, nil
}
