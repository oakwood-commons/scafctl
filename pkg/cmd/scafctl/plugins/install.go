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
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerdep"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// probeInstalledAuthHandlerInfo probes static handler metadata directly from a
// fetched plugin binary. Package-level variable for deterministic unit testing.
var probeInstalledAuthHandlerInfo = plugin.ProbeAuthHandlerInfo

// probeInstalledProviderDescriptor probes a provider descriptor from a fetched
// plugin binary. Package-level variable for deterministic unit testing.
var probeInstalledProviderDescriptor = plugin.ProbePluginDescriptor

// InstallOptions holds options for the install command.
type InstallOptions struct {
	CliParams  *settings.Run
	IOStreams  *terminal.IOStreams
	File       string
	Platform   string
	CacheDir   string
	NoCache    bool
	Kind       string
	Version    string
	PreRelease bool
	DryRun     bool
}

type standaloneMode int

const (
	standaloneSingle standaloneMode = iota
	standaloneDualBoth
	standaloneUnknownFallback
)

type standaloneInstallPlan struct {
	dep                 solution.PluginDependency
	companion           *solution.PluginDependency
	companionDisableErr error
	mode                standaloneMode
	providerName        string
	handlerName         string
}

func (p standaloneInstallPlan) dryRunDeps() []solution.PluginDependency {
	if p.mode == standaloneDualBoth && p.companion != nil {
		return []solution.PluginDependency{p.dep, *p.companion}
	}
	return []solution.PluginDependency{p.dep}
}

// CommandInstall creates the install subcommand.
func CommandInstall(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := resolveBinaryName(cliParams)
	opts := &InstallOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	cmd := &cobra.Command{
		Use:          "install [plugin-name ...]",
		Short:        "Pre-fetch plugin binaries by name or from a solution",
		SilenceUsage: true,
		Long: strings.ReplaceAll(heredoc.Doc(`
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
			  # Install an auth-handler plugin (auto-detected)
			  scafctl plugins install entra

			  # Install both provider and auth-handler for github
			  scafctl plugins install github

			  # Install a specific version of a dual-kind plugin
			  scafctl plugins install github@0.5.0 --kind provider

			  # Install multiple plugins
			  scafctl plugins install entra exec env

			  # Install a pre-release version matching a constraint
			  scafctl plugins install exec --version ">=0.3.0" --pre-release

			  # Bypass the local cache and re-fetch from the catalog
			  scafctl plugins install entra --no-cache

			  # Install plugins from a solution file
			  scafctl plugins install -f solution.yaml

			  # Install for a different platform (e.g., for CI)
			  scafctl plugins install -f solution.yaml --platform linux/amd64
		`), settings.CliBinaryName, binName),
		Args: cobra.ArbitraryArgs,
		ValidArgsFunction: func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			return completeInstallPluginNames(cmd.Context(), opts.Kind, args), cobra.ShellCompDirectiveNoFileComp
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

			return runInstall(ctx, opts, args)
		},
	}

	cmd.Flags().StringVarP(&opts.File, "file", "f", "", "Path to solution file (auto-discovered if not provided)")
	cmd.Flags().StringVar(&opts.Platform, "platform", "", "Target platform (default: current, e.g., linux/amd64)")
	cmd.Flags().StringVar(&opts.CacheDir, "cache-dir", "", fmt.Sprintf("Plugin cache directory (default: $XDG_CACHE_HOME/%s/plugins/)", path))
	cmd.Flags().BoolVar(&opts.NoCache, "no-cache", false, "Bypass the plugin cache and fetch directly from the catalog")
	cmd.Flags().StringVar(&opts.Kind, "kind", "", "Plugin kind: provider or auth-handler (auto-detected when omitted)")
	cmd.Flags().StringVar(&opts.Version, "version", "", "Version constraint for standalone plugins (e.g., \">=0.3.0\", \"latest\")")
	cmd.Flags().BoolVar(&opts.PreRelease, "pre-release", false, "Include pre-release versions when resolving unpinned or range constraints")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Show what would be installed without fetching")

	return cmd
}

func completeInstallPluginNames(ctx context.Context, kind string, existing []string) []string {
	ctx = ensureDefaultOfficialRegistries(ctx)
	cfg := config.FromContext(ctx)
	taken := make(map[string]bool, len(existing))
	for _, a := range existing {
		n, _ := parseNameVersion(a)
		taken[n] = true
	}

	candidates := make(map[string]bool)
	if kind == "" || kind == string(solution.PluginKindProvider) {
		if provReg := activeOfficialProviderRegistry(ctx); provReg != nil {
			for _, n := range provReg.Names() {
				if !taken[n] {
					candidates[n] = true
				}
			}
		}
	}
	if kind == "" || kind == string(solution.PluginKindAuthHandler) {
		if cfg == nil || !cfg.Settings.DisableOfficialAuthHandlers {
			if authReg := authofficial.RegistryFromContext(ctx); authReg != nil {
				for _, n := range authReg.Names() {
					if !taken[n] {
						candidates[n] = true
					}
				}
			}
		}
		if cfg != nil && !cfg.Settings.DisableThirdPartyAuthHandlers {
			for n, hc := range cfg.Auth.Handlers {
				if hc.Plugin != nil && !taken[n] {
					candidates[n] = true
				}
			}
		}
	}

	out := make([]string, 0, len(candidates))
	for n := range candidates {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func ensureDefaultOfficialRegistries(ctx context.Context) context.Context {
	cfg := config.FromContext(ctx)
	if (cfg == nil || !cfg.Settings.DisableOfficialProviders) && official.RegistryFromContext(ctx) == nil {
		ctx = official.WithRegistry(ctx, official.NewRegistry())
	}
	if (cfg == nil || !cfg.Settings.DisableOfficialAuthHandlers) && authofficial.RegistryFromContext(ctx) == nil {
		ctx = authofficial.WithRegistry(ctx, authofficial.NewRegistry())
	}
	return ctx
}

func activeOfficialProviderRegistry(ctx context.Context) *official.Registry {
	if cfg := config.FromContext(ctx); cfg != nil && cfg.Settings.DisableOfficialProviders {
		return nil
	}
	return official.RegistryFromContext(ctx)
}

func runInstall(ctx context.Context, opts *InstallOptions, args []string) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	if opts.Platform != "" {
		if err := plugin.ValidateTargetPlatform(opts.Platform); err != nil {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	ctx = ensureDefaultOfficialRegistries(ctx)
	if opts.PreRelease {
		ctx = catalog.WithIncludePreRelease(ctx)
	}

	binName := resolveBinaryName(opts.CliParams)
	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = settings.PluginCacheDirFor(binName)
	}

	var standalonePlans []standaloneInstallPlan
	var solutionDeps []solution.PluginDependency
	var lockPlugins []bundler.LockPlugin

	if len(args) > 0 {
		w.Verbosef("Standalone mode: resolving %d plugin name(s)", len(args))
		plans, err := planStandalonePlugins(ctx, args, opts.Kind, opts.Version)
		if err != nil {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, standaloneResolveExitCode(err))
		}
		standalonePlans = plans
	} else {
		w.Verbosef("Solution mode: loading plugins from file")
		var err error
		solutionDeps, lockPlugins, err = loadPluginsFromSolution(ctx, opts)
		if err != nil {
			return reclassifyLoadError(err)
		}
		if len(solutionDeps) > 0 && len(lockPlugins) == 0 {
			if lockErr := checkAdjacentLockError(ctx, opts.File); lockErr != nil {
				w.Errorf("failed to load lock file: %v", lockErr)
				return exitcode.WithCode(lockErr, prepare.ErrorExitCode(lockErr))
			}
		}
	}

	var dryRunList []solution.PluginDependency
	if len(standalonePlans) > 0 {
		for _, plan := range standalonePlans {
			dryRunList = append(dryRunList, plan.dryRunDeps()...)
		}
	} else {
		dryRunList = solutionDeps
	}

	if len(dryRunList) == 0 {
		return nil
	}

	for _, p := range dryRunList {
		w.Verbosef("  Plugin: %s (kind=%s, version=%s)", p.DisplayName(), p.Kind, p.Version)
	}

	if opts.DryRun {
		w.Infof("Dry run: would install %d plugin(s):", len(dryRunList))
		for _, p := range dryRunList {
			ver := p.Version
			if ver == "" {
				ver = "latest"
			}
			w.Infof("  %s (%s) %s", p.DisplayName(), p.Kind, ver)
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

	fetcherForKind := func(kind solution.PluginKind) *plugin.Fetcher {
		if kind == solution.PluginKindProvider {
			return provFetcher
		}
		return defaultFetcher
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

	type fetchedEntry struct {
		result       plugin.FetchResult
		fetcher      *plugin.Fetcher
		providerName string
		handlerName  string
	}
	var fetched []fetchedEntry
	defer func() {
		for i := range fetched {
			if fetched[i].result.Release != nil {
				fetched[i].result.Release()
			}
		}
	}()

	recordFetched := func(r plugin.FetchResult, f *plugin.Fetcher, provName, handlerName string) {
		if !r.FromCache || !canProbeHost {
			invalidateResultMetadata(r.Kind, r.Name, provName, handlerName)
		}
		fetched = append(fetched, fetchedEntry{
			result:       r,
			fetcher:      f,
			providerName: provName,
			handlerName:  handlerName,
		})
	}

	if len(standalonePlans) > 0 {
		w.Infof("Installing %d plugin(s)...", len(dryRunList))
		for _, plan := range standalonePlans {
			switch plan.mode {
			case standaloneSingle:
				f := fetcherForKind(plan.dep.Kind)
				res, fetchErr := f.FetchPlugins(ctx, []solution.PluginDependency{plan.dep}, nil)
				if fetchErr != nil {
					releaseFetchResults(res)
					w.Errorf("failed to install plugins: %v", fetchErr)
					return exitcode.WithCode(fetchErr, installErrorExitCode(fetchErr))
				}
				for _, r := range res {
					recordFetched(r, f, plan.providerName, plan.handlerName)
				}

			case standaloneDualBoth:
				resProv, errProv := provFetcher.FetchPlugins(ctx, []solution.PluginDependency{plan.dep}, nil)
				if errProv != nil {
					releaseFetchResults(resProv)
				} else {
					for _, r := range resProv {
						if !r.FromCache || !canProbeHost {
							invalidateResultMetadata(r.Kind, r.Name, plan.providerName, "")
						}
					}
				}
				var resAuth []plugin.FetchResult
				var errAuth error
				if plan.companion != nil {
					resAuth, errAuth = defaultFetcher.FetchPlugins(ctx, []solution.PluginDependency{*plan.companion}, nil)
					if errAuth != nil {
						releaseFetchResults(resAuth)
					} else {
						for _, r := range resAuth {
							if !r.FromCache || !canProbeHost {
								invalidateResultMetadata(r.Kind, r.Name, "", plan.handlerName)
							}
						}
					}
				}
				appendProv := func() {
					for _, r := range resProv {
						recordFetched(r, provFetcher, plan.providerName, "")
					}
				}
				appendAuth := func() {
					for _, r := range resAuth {
						recordFetched(r, defaultFetcher, "", plan.handlerName)
					}
				}
				switch {
				case errProv == nil && errAuth == nil:
					appendProv()
					appendAuth()
				case errProv == nil && catalog.IsNotFound(errAuth):
					appendProv()
					w.Verbosef("  Skipping %s (auth-handler): not present in configured catalogs", plan.dep.DisplayName())
				case errAuth == nil && catalog.IsNotFound(errProv):
					appendAuth()
					w.Verbosef("  Skipping %s (provider): not present in configured catalogs", plan.dep.DisplayName())
				case errProv != nil && !catalog.IsNotFound(errProv):
					releaseFetchResults(resAuth)
					w.Errorf("failed to install plugins: %v", errProv)
					return exitcode.WithCode(errProv, installErrorExitCode(errProv))
				case errAuth != nil && !catalog.IsNotFound(errAuth):
					releaseFetchResults(resProv)
					w.Errorf("failed to install plugins: %v", errAuth)
					return exitcode.WithCode(errAuth, installErrorExitCode(errAuth))
				default:
					combined := errors.Join(errProv, errAuth)
					w.Errorf("failed to install plugins: %v", combined)
					return exitcode.WithCode(errProv, installErrorExitCode(errProv))
				}

			case standaloneUnknownFallback:
				resProv, errProv := provFetcher.FetchPlugins(ctx, []solution.PluginDependency{plan.dep}, nil)
				if errProv == nil {
					for _, r := range resProv {
						recordFetched(r, provFetcher, plan.providerName, "")
					}
					break
				}
				releaseFetchResults(resProv)
				if !catalog.IsNotFound(errProv) {
					w.Errorf("failed to install plugins: %v", errProv)
					return exitcode.WithCode(errProv, installErrorExitCode(errProv))
				}
				if plan.companionDisableErr != nil {
					combined := fmt.Errorf("plugin %q not found as provider in any catalog, and auth-handler resolution failed: %w", plan.dep.Name, plan.companionDisableErr)
					w.Errorf("failed to install plugins: %v", combined)
					return exitcode.WithCode(combined, standaloneResolveExitCode(plan.companionDisableErr))
				}
				if plan.companion == nil {
					w.Errorf("failed to install plugins: %v", errProv)
					return exitcode.WithCode(errProv, installErrorExitCode(errProv))
				}
				resAuth, errAuth := defaultFetcher.FetchPlugins(ctx, []solution.PluginDependency{*plan.companion}, nil)
				if errAuth == nil {
					for _, r := range resAuth {
						recordFetched(r, defaultFetcher, "", plan.handlerName)
					}
					break
				}
				releaseFetchResults(resAuth)
				if !catalog.IsNotFound(errAuth) {
					w.Errorf("failed to install plugins: %v", errAuth)
					return exitcode.WithCode(errAuth, installErrorExitCode(errAuth))
				}
				w.Errorf("failed to install plugins: %v", errProv)
				return exitcode.WithCode(errProv, installErrorExitCode(errProv))
			}
		}
	} else {
		// When installing from a solution with an adjacent solution.lock, pin
		// matching entries to their exact locked version so lock digest and catalog
		// provenance are enforced and never fall through to another catalog.
		if len(lockPlugins) > 0 {
			lf := &bundler.LockFile{Version: bundler.LockFileVersion, Plugins: lockPlugins}
			for i, dep := range solutionDeps {
				if lp := lf.FindPluginByVersionConstraint(dep); lp != nil && lp.Version != "" {
					solutionDeps[i].Version = lp.Version
				}
			}
		}

		w.Infof("Installing %d plugin(s)...", len(solutionDeps))
		results, fetchErr := defaultFetcher.FetchPlugins(ctx, solutionDeps, lockPlugins)
		if fetchErr != nil {
			// Earlier dependencies in solutionDeps may already have been written to the
			// binary cache before FetchPlugins failed on a later entry; invalidate their
			// warm metadata so stale capabilities/schemas do not survive partial failure.
			for _, dep := range solutionDeps {
				invalidateResultMetadata(dep.PluginKind(), dep.ArtifactName(), dep.LocalName(), dep.LocalName())
			}
			releaseFetchResults(results)
			w.Errorf("failed to install plugins: %v", fetchErr)
			return exitcode.WithCode(fetchErr, installErrorExitCode(fetchErr))
		}
		for i, r := range results {
			var localName string
			if i < len(solutionDeps) {
				localName = solutionDeps[i].LocalName()
			}
			recordFetched(r, defaultFetcher, localName, localName)
		}
	}

	// Verify catalog-backed cache hits before reporting or probing metadata.
	for i := range fetched {
		verified, verifyErr := fetched[i].fetcher.VerifyCachedResult(ctx, fetched[i].result)
		if verifyErr != nil {
			w.Errorf("verifying cached plugin %q (%s): %v", fetched[i].result.Name, fetched[i].result.Kind, verifyErr)
			return exitcode.WithCode(verifyErr, installErrorExitCode(verifyErr))
		}
		fetched[i].result = verified
	}

	for _, fe := range fetched {
		r := fe.result
		src := "catalog"
		if r.FromCache {
			src = "cache (already installed)"
		}
		w.Successf("  %s@%s (%s, %s) → %s", r.Name, r.Version, r.Kind, src, r.Path)

		if !updateMetadataCaches {
			continue
		}

		switch r.Kind {
		case solution.PluginKindAuthHandler:
			targetHandler := fe.handlerName
			if targetHandler == "" {
				targetHandler = r.Name
			}
			if !canProbeHost {
				invalidateAuthHandlerInfoAliases(ctx, authInfoCache, targetHandler, r.Name)
				continue
			}
			fp, hasFP := plugin.StatBinaryFingerprint(r.Path)
			info, probeErr := probeInstalledAuthHandlerInfo(ctx, r.Path, targetHandler, installPluginClientOpts(opts.CliParams)...)
			if probeErr != nil {
				invalidateAuthHandlerInfoAliases(ctx, authInfoCache, targetHandler, r.Name)
				w.Verbosef("  Skipped metadata cache probe for auth-handler %q: %v", targetHandler, probeErr)
			} else if info != nil && hasFP {
				_ = authInfoCache.PutForFingerprint(targetHandler, fp, *info)
				if appCfg != nil {
					for hName, hc := range appCfg.Auth.Handlers {
						if hc.Plugin != nil && hc.Plugin.Ref == r.Name && hName != targetHandler {
							aliasInfo := *info
							aliasInfo.Name = hName
							_ = authInfoCache.PutForFingerprint(hName, fp, aliasInfo)
						}
					}
				}
			}

		case solution.PluginKindProvider:
			targetProvider := fe.providerName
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

	w.Successf("Installed %d plugin(s).", len(fetched))
	return nil
}

func installPluginClientOpts(cliParams *settings.Run) []plugin.ClientOption {
	if cliParams != nil && logger.IsDebugLevel(cliParams.MinLogLevel) {
		return []plugin.ClientOption{plugin.WithDebugLogging()}
	}
	return nil
}

func standaloneResolveExitCode(err error) int {
	if errors.Is(err, handlerdep.ErrOfficialDisabled) || errors.Is(err, handlerdep.ErrThirdPartyDisabled) {
		return exitcode.ConfigError
	}
	return exitcode.InvalidInput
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

func checkAdjacentLockError(ctx context.Context, explicitFile string) error {
	filePath := explicitFile
	if filePath == "" {
		filePath, _ = load.DiscoverPath(ctx, load.DiscoveryRiskLow)
	}
	if filePath == "" {
		return nil
	}
	_, err := bundler.LoadLockFile(filepath.Join(filepath.Dir(filePath), bundler.DefaultLockFileName))
	return err
}

func installErrorExitCode(err error) int {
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

// resolveStandalonePlugins converts positional plugin name arguments into flat
// PluginDependency entries using smart kind detection when kind is empty.
func resolveStandalonePlugins(ctx context.Context, names []string, kind, version string) ([]solution.PluginDependency, error) {
	plans, err := planStandalonePlugins(ensureDefaultOfficialRegistries(ctx), names, kind, version)
	if err != nil {
		return nil, err
	}
	deps := make([]solution.PluginDependency, 0, len(plans))
	for _, p := range plans {
		deps = append(deps, p.dryRunDeps()...)
	}
	return deps, nil
}

func planStandalonePlugins(ctx context.Context, names []string, kind, version string) ([]standaloneInstallPlan, error) {
	if kind != "" && !solution.PluginKind(kind).IsValid() {
		return nil, fmt.Errorf("invalid plugin kind %q (valid: provider, auth-handler)", kind)
	}

	provReg := activeOfficialProviderRegistry(ctx)
	plans := make([]standaloneInstallPlan, 0, len(names))

	for _, rawArg := range names {
		if strings.HasSuffix(rawArg, "@") || strings.HasPrefix(rawArg, "@") {
			return nil, fmt.Errorf("invalid plugin reference %q: expected <name>[@<version>]", rawArg)
		}
		pluginName, pluginVersion := parseNameVersion(rawArg)
		bareName, _ := plugin.PluginKindFromCacheKey(pluginName)
		if !plugin.IsValidPluginSegment(pluginName) || !plugin.IsValidPluginSegment(bareName) {
			return nil, fmt.Errorf("invalid plugin name %q: must be a single path segment", pluginName)
		}
		if version != "" {
			pluginVersion = version
		}
		if pluginVersion != "" && (pluginVersion == "." || pluginVersion == ".." || strings.ContainsAny(pluginVersion, `/\`)) {
			return nil, fmt.Errorf("invalid plugin version %q", pluginVersion)
		}

		// Explicit --kind: resolve directly for the requested kind.
		if kind != "" {
			switch solution.PluginKind(kind) {
			case solution.PluginKindProvider:
				dep := buildProviderDependency(provReg, pluginName, pluginVersion)
				plans = append(plans, standaloneInstallPlan{
					dep:          dep,
					mode:         standaloneSingle,
					providerName: pluginName,
				})
			case solution.PluginKindAuthHandler:
				dep, _, err := handlerdep.Resolve(ctx, pluginName)
				if err != nil {
					return nil, fmt.Errorf("cannot install auth handler %q: %w", pluginName, err)
				}
				if pluginVersion != "" {
					dep.Version = pluginVersion
				}
				plans = append(plans, standaloneInstallPlan{
					dep:         dep,
					mode:        standaloneSingle,
					handlerName: pluginName,
				})
			}
			continue
		}

		// Auto-detect kind when --kind is omitted.
		knownProv := provReg != nil && provReg.Has(pluginName)
		knownAuth := handlerdep.IsKnown(ctx, pluginName)

		switch {
		case knownProv && knownAuth:
			if pluginVersion != "" {
				return nil, fmt.Errorf(
					"plugin %q exists as both a provider and an auth-handler; specify --kind provider or --kind auth-handler when installing a specific version",
					pluginName,
				)
			}
			provDep := buildProviderDependency(provReg, pluginName, "")
			authDep, _, err := handlerdep.Resolve(ctx, pluginName)
			if err != nil {
				return nil, fmt.Errorf("cannot install auth handler %q: %w", pluginName, err)
			}
			plans = append(plans, standaloneInstallPlan{
				dep:          provDep,
				companion:    &authDep,
				mode:         standaloneDualBoth,
				providerName: pluginName,
				handlerName:  pluginName,
			})

		case knownProv:
			plans = append(plans, standaloneInstallPlan{
				dep:          buildProviderDependency(provReg, pluginName, pluginVersion),
				mode:         standaloneSingle,
				providerName: pluginName,
			})

		case knownAuth:
			authDep, _, err := handlerdep.Resolve(ctx, pluginName)
			if err != nil {
				return nil, fmt.Errorf("cannot install auth handler %q: %w", pluginName, err)
			}
			if pluginVersion != "" {
				authDep.Version = pluginVersion
			}
			plans = append(plans, standaloneInstallPlan{
				dep:         authDep,
				mode:        standaloneSingle,
				handlerName: pluginName,
			})

		default:
			provDep := buildProviderDependency(nil, pluginName, pluginVersion)
			authDep, _, authErr := handlerdep.Resolve(ctx, pluginName)
			if authErr == nil && pluginVersion != "" {
				authDep.Version = pluginVersion
			}
			plan := standaloneInstallPlan{
				dep:          provDep,
				mode:         standaloneUnknownFallback,
				providerName: pluginName,
				handlerName:  pluginName,
			}
			if authErr != nil {
				plan.companionDisableErr = authErr
			} else {
				plan.companion = &authDep
			}
			plans = append(plans, plan)
		}
	}

	return plans, nil
}

func buildProviderDependency(provReg *official.Registry, name, version string) solution.PluginDependency {
	if provReg != nil {
		if p, ok := provReg.Get(name); ok {
			dep := p.ToPluginDependency()
			if version != "" {
				dep.Version = version
			}
			return dep
		}
	}
	return solution.PluginDependency{
		Name:    name,
		Kind:    solution.PluginKindProvider,
		Version: version,
	}
}

// parseNameVersion splits "name@version" into (name, version).
// If no "@" is present, returns (input, "").
func parseNameVersion(s string) (string, string) {
	if idx := strings.LastIndex(s, "@"); idx > 0 {
		return s[:idx], s[idx+1:]
	}
	return s, ""
}

// loadPluginsFromSolution loads plugin dependencies from a solution file.
func loadPluginsFromSolution(ctx context.Context, opts *InstallOptions) ([]solution.PluginDependency, []bundler.LockPlugin, error) {
	w := writer.FromContext(ctx)

	filePath := opts.File
	if filePath == "" {
		// Not found leaves filePath empty, which is reported below.
		filePath, _ = load.DiscoverPath(ctx, load.DiscoveryRiskLow)
	}
	if filePath == "" {
		err := fmt.Errorf("no plugin names or solution file provided; use positional args or --file (-f)")
		w.Errorf("%s", err)
		return nil, nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}

	sol, err := loadSolutionWithContext(ctx, filePath)
	if err != nil {
		w.Errorf("failed to load solution: %v", err)
		return nil, nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if len(sol.Bundle.Plugins) == 0 {
		w.Infof("No plugins declared in solution — nothing to install.")
		return nil, nil, nil
	}

	for _, dep := range sol.Bundle.Plugins {
		if !plugin.IsValidPluginSegment(dep.Name) || !plugin.IsValidPluginSegment(dep.ArtifactName()) {
			err := fmt.Errorf("invalid plugin dependency name %q in solution: must be a single path segment", dep.DisplayName())
			w.Errorf("%v", err)
			return nil, nil, exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if dep.Kind != "" && !dep.Kind.IsValid() {
			err := fmt.Errorf("invalid plugin kind %q for %q in solution", dep.Kind, dep.DisplayName())
			w.Errorf("%v", err)
			return nil, nil, exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if dep.Version != "" && (dep.Version == "." || dep.Version == ".." || strings.ContainsAny(dep.Version, `/\`)) {
			err := fmt.Errorf("invalid plugin version %q for %q in solution", dep.Version, dep.DisplayName())
			w.Errorf("%v", err)
			return nil, nil, exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	lockFile, _ := bundler.LoadLockFile(filepath.Join(filepath.Dir(filePath), bundler.DefaultLockFileName))
	var lockPlugins []bundler.LockPlugin
	if lockFile != nil {
		lockPlugins = lockFile.Plugins
	}

	return sol.Bundle.Plugins, lockPlugins, nil
}
