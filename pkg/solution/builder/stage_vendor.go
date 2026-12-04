// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// readLock reads the solution.lock loaded with the source, so pinned
// versions are replayed rather than re-resolved.
func (p *Packager) readLock(_ context.Context, st *pipelineState) (bool, error) {
	lock, err := p.src.LockFile()
	if err != nil {
		return false, err
	}
	st.existingLock = lock
	return false, nil
}

// resolvePlugins pins the plugin dependencies to exact versions and digests.
func (p *Packager) resolvePlugins(ctx context.Context, st *pipelineState) (bool, error) {
	opts, err := p.pluginVendorOptions(ctx)
	if err != nil {
		return false, err
	}
	res, err := bundler.VendorAllPlugins(ctx, st.pluginDeps, st.existingLock, opts)
	if err != nil {
		return false, fmt.Errorf("failed to vendor plugin dependencies: %w", err)
	}
	st.plugins = res.ResolvedPlugins
	if len(st.plugins) > 0 {
		st.addMessagef("Pinned %d plugin(s) in lock file", len(st.plugins))
	}
	return false, nil
}

// pluginVendorOptions builds the catalog chain and signature verifier that
// plugins are pinned with.
func (p *Packager) pluginVendorOptions(ctx context.Context) (bundler.VendorAllPluginsOptions, error) {
	lgr := *logger.FromContext(ctx)
	chainOpts := []catalog.ChainCatalogOption{
		catalog.WithLocalCatalog(p.catalog),
	}
	if p.verify.Strict {
		chainOpts = append(chainOpts, catalog.WithPluginChainMode(catalog.ChainModeStrict))
	}
	if w := writer.FromContext(ctx); w != nil {
		chainOpts = append(chainOpts, catalog.WithPluginWarningHandler(func(msg string) {
			w.WarnStderrf("%s", msg)
		}))
	}
	pluginFetcher, err := catalog.BuildPluginFetcher(
		config.FromContext(ctx),
		auth.RegistryFromContext(ctx),
		lgr,
		chainOpts...,
	)
	if err != nil {
		return bundler.VendorAllPluginsOptions{}, fmt.Errorf("failed to build plugin catalog chain: %w", err)
	}
	verifySig, err := BuildLockSignatureVerifier(ctx, lgr)
	if err != nil {
		return bundler.VendorAllPluginsOptions{}, fmt.Errorf("failed to vendor plugin dependencies: %w", err)
	}
	return bundler.VendorAllPluginsOptions{
		CatalogResolver: catalogindex.FromCatalogs(pluginFetcher.Catalogs()),
		PluginFetcher:   pluginFetcher,
		Platform:        runtime.GOOS + "/" + runtime.GOARCH,
		VerifySignature: verifySig,
	}, nil
}

// vendorSolutions vendors the bundle.solutions entries of the plan: lock
// first, then by origin. Vendored files, held in memory until written, join
// the files to bundle.
func (p *Packager) vendorSolutions(ctx context.Context, st *pipelineState) (bool, error) {
	resolver, err := p.solutionResolver(ctx)
	if err != nil {
		return false, err
	}
	ignoreChecker, err := bundler.LoadScafctlIgnore(p.src.BundleRoot)
	if err != nil {
		return false, fmt.Errorf("failed to load .scafctlignore: %w", err)
	}
	pathPlugins, err := p.pathPluginResolver(ctx, st.solutionDeps)
	if err != nil {
		return false, err
	}
	deps, err := bundler.VendorSolutions(ctx, st.solutionDeps, bundler.SolutionVendorOptions{
		BundleRoot:      p.src.BundleRoot,
		ExistingLock:    st.existingLock,
		Resolver:        resolver,
		DiscoverOptions: []bundler.DiscoverOption{bundler.WithIgnoreChecker(ignoreChecker)},
		PathPlugins:     pathPlugins,
	})
	if err != nil {
		return false, fmt.Errorf("failed to vendor sub-solutions:\n%w", err)
	}
	st.deps = deps
	for _, relPath := range deps.VendoredFiles {
		st.discovery.LocalFiles = append(st.discovery.LocalFiles, bundler.FileEntry{RelPath: relPath, Source: bundler.ExplicitInclude})
	}
	st.result.Build.Vendored = deps.Solutions
	st.solutionDeps.Warnings = append(st.solutionDeps.Warnings, deps.Warnings...)
	st.addMessagef("Vendored %d sub-solution(s)", len(deps.Solutions))
	for _, s := range deps.Solutions {
		st.addMessagef("  %s", describeVendored(s))
	}
	return false, nil
}

// solutionResolver builds the catalog chain that registry sub-solutions are
// resolved from. A dry run leaves the local catalog cache untouched.
func (p *Packager) solutionResolver(ctx context.Context) (bundler.SolutionResolver, error) {
	chain, err := catalog.BuildCatalogChain(
		config.FromContext(ctx),
		auth.RegistryFromContext(ctx),
		*logger.FromContext(ctx),
		catalog.WithLocalCatalog(p.catalog),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to build solution catalog chain: %w", err)
	}
	var opts []bundler.CatalogChainAdapterOption
	if p.dryRun {
		opts = append(opts, bundler.WithoutSolutionCache())
	}
	resolver, err := bundler.NewCatalogChainAdapter(chain, p.catalog, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to build solution resolver: %w", err)
	}
	return resolver, nil
}

// pathPluginResolver returns the resolver that pins each source.path child's
// plugins into its scoped lock, exactly as the root's are pinned, or nil when
// the plan has no path children.
func (p *Packager) pathPluginResolver(ctx context.Context, plan *bundler.SolutionDepPlan) (bundler.PathPluginResolver, error) {
	if !slices.ContainsFunc(plan.Entries, func(e bundler.PlannedSolutionDep) bool { return e.Origin == bundler.OriginPath }) {
		return nil, nil
	}
	opts, err := p.pluginVendorOptions(ctx)
	if err != nil {
		return nil, err
	}
	deps := func(ctx context.Context, child *solution.Solution) ([]solution.PluginDependency, error) {
		return pluginDependencies(ctx, child, builtin.ProviderNames(), p.verify.Strict)
	}
	return bundler.NewPathPluginResolver(deps, opts), nil
}

// describeVendored is the per-alias build line, e.g.
// "child -> child-art@1.0.0 (test-catalog, 2 files, from lock)".
func describeVendored(s bundler.VendoredSolution) string {
	if s.VendoredAt == "" {
		return fmt.Sprintf("%s -> %s (%d files)", s.Alias, s.Origin, s.Files)
	}
	line := fmt.Sprintf("%s -> %s@%s (%s, %d files", s.Alias, s.Name, s.Version, s.ResolvedFrom, s.Files)
	if s.Replayed {
		line += ", from lock"
	}
	return line + ")"
}

// assembleLock builds the lock to store and write, and encodes it for the
// artifact's lock layer.
func (p *Packager) assembleLock(_ context.Context, st *pipelineState) (bool, error) {
	st.lock = newLock(st.deps, st.plugins)
	if st.lock == nil {
		return false, nil
	}
	data, err := bundler.MarshalLockJSON(st.lock)
	if err != nil {
		return false, fmt.Errorf("encoding lock file: %w", err)
	}
	st.result.Build.LockData = data
	return false, nil
}

// newLock returns the vendored dependencies' lock with the pinned plugins,
// a plugin-only lock, or nil when nothing was pinned or vendored.
func newLock(deps *bundler.VendorResult, plugins []bundler.LockPlugin) *bundler.LockFile {
	switch {
	case deps != nil && deps.Lock != nil:
		deps.Lock.Plugins = append(deps.Lock.Plugins, plugins...)
		return deps.Lock
	case len(plugins) > 0:
		return &bundler.LockFile{Version: bundler.LockFileVersion, Plugins: plugins}
	default:
		return nil
	}
}

// writeVendoredFiles writes the fetched sub-solutions under the bundle root
// and prunes vendored directories the previous lock referenced and the new
// one does not.
func (p *Packager) writeVendoredFiles(_ context.Context, st *pipelineState) (bool, error) {
	if err := st.deps.WriteFiles(p.src.BundleRoot); err != nil {
		return false, err
	}
	if st.existingLock != nil && st.deps.Lock != nil {
		if err := bundler.PruneVendored(p.src.BundleRoot, st.existingLock.Solutions, st.deps.Lock.Solutions); err != nil {
			return false, fmt.Errorf("pruning vendored sub-solutions: %w", err)
		}
	}
	return false, nil
}

// writeLock writes solution.lock next to the solution.
func (p *Packager) writeLock(_ context.Context, st *pipelineState) (bool, error) {
	path := filepath.Join(p.src.BundleRoot, bundler.DefaultLockFileName)
	if err := bundler.WriteLockFile(path, st.lock); err != nil {
		return false, fmt.Errorf("writing lock file: %w", err)
	}
	return false, nil
}
