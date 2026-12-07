// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
)

// preparePooled loads path (a local file, URL, catalog or registry
// reference; empty auto-discovers against ctx's working directory) and
// prepares it for execution against the server's shared composite registry
// and version pool. Stdin is deliberately not enabled: in stdio mode it
// carries the MCP protocol, so a "-" path fails with load.ErrSourceNotEnabled.
//
// Preparation never changes the process working directory. The returned
// context is the resolver execution context: it carries the solution
// directory, the extracted bundle (if any) as the working directory, the
// caller's directory as the invoking directory, and the nested-solution
// wiring. The caller must Release the returned Pooled.
func (s *Server) preparePooled(ctx context.Context, path string) (*prepare.Pooled, context.Context, error) {
	if _, ok := provider.InvokingDirectoryFromContext(ctx); !ok {
		wd, err := provider.GetWorkingDirectory(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("getting working directory: %w", err)
		}
		ctx = provider.WithInvokingDirectory(ctx, wd)
	}

	runtimePolicy, err := s.runtimeProviderPolicy(ctx)
	if err != nil {
		return nil, nil, err
	}
	shared, err := s.sharedRegistry(ctx)
	if err != nil {
		return nil, nil, err
	}

	staged, solutionDir, err := stageSolution(ctx, path, s.entrypoint)
	if err != nil {
		return nil, nil, err
	}

	prepCtx := ctx
	if runtimePolicy.HasRestrictions() {
		prepCtx = s.policyScopedContext(ctx, runtimePolicy)
	}
	officialReg := s.officialProviderRegistry(ctx)
	if officialReg == nil && s.isOfficialProvidersDisabled(ctx) {
		officialReg = official.NewRegistryFrom(nil)
	}
	opts := prepare.PooledOptions{
		Shared:            shared,
		Resolver:          catalogindex.FromContext(prepCtx),
		OfficialProviders: officialReg,
		ResolvePlugins:    s.resolvePlugins,
		Policy:            runtimePolicy,
	}
	pool := s.requestPool(ctx)
	if pool != nil {
		opts.Acquire = pool.EnsureAndAcquire
	}
	pooled, err := prepare.NewPooled(prepCtx, staged, opts)
	if err != nil {
		return nil, nil, err
	}

	authReg := auth.RegistryFromContext(ctx)
	if authReg == nil {
		authReg = s.authReg
	}
	// Auth handlers are fetched with a fetcher built from the request's config,
	// not s.pluginFetcher: that one is built once at startup for providers, so
	// it drops the official catalog when only official providers are disabled
	// and keeps the startup signature policy.
	authFetcher, authFetcherErr := prepare.BuildPluginFetcherWithConfig(ctx, prepare.PluginFetcherOverrides{})
	if err := prepare.EnsureAuthHandlers(ctx, staged.Solution, prepare.AuthHandlerOptions{
		Registry:      authReg,
		Fetcher:       authFetcher,
		FetcherErr:    authFetcherErr,
		ClientOptions: plugin.AuthClientOptsFromContext(ctx),
		Lock:          staged.Lock,
		LockMode:      pooled.LockMode,
	}); err != nil {
		pooled.Release()
		return nil, nil, err
	}

	execCtx := pooled.Context(ctx)
	switch {
	case staged.SolutionDir != "":
		execCtx = provider.WithWorkingDirectory(execCtx, staged.SolutionDir)
	case solutionDir != "":
		execCtx = provider.WithSolutionDirectory(execCtx, solutionDir)
	}
	if shared.Base().Has(solutionprovider.ProviderName) {
		var release func()
		execCtx, release = prepare.AttachSolutionProviderContext(execCtx, prepare.SolutionProviderContextConfig{
			Registry:      pooled.ChildProviderRegistry(shared.Base()),
			RuntimePolicy: runtimePolicy,
			ClientOpts:    plugin.AuthClientOptsFromContext(ctx),
			ServerPool:    pool,
			Composite:     shared,
		})
		pooled.OnRelease(release)
	}
	return pooled, execCtx, nil
}

// sharedRegistry returns the composite registry solutions are prepared
// against: the server's, or -- when the server has no registry -- a fresh one
// over the default built-in providers.
func (s *Server) sharedRegistry(ctx context.Context) (*provider.CompositeRegistry, error) {
	if s.composite != nil {
		return s.composite, nil
	}
	reg, err := builtin.DefaultRegistry(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating provider registry: %w", err)
	}
	return provider.NewCompositeRegistryFromBase(reg), nil
}

// stageSolution loads path through a load.Router and stages it for a
// long-lived host. It also returns the directory of a local solution file,
// which anchors solution-relative paths; it is empty for remote sources, whose
// bundle directory (if any) is Staged.SolutionDir.
func stageSolution(ctx context.Context, path, entrypoint string) (*prepare.Staged, string, error) {
	c, err := source.Classify(path)
	if err != nil {
		return nil, "", err
	}
	router := load.NewRouterFromContext(ctx, *logger.FromContext(ctx))
	ms, err := router.Load(ctx, c)
	if err != nil {
		return nil, "", err
	}
	staged, err := prepare.Stage(ctx, ms, prepare.StageOptions{Entrypoint: entrypoint})
	if err != nil {
		return nil, "", err
	}
	var solutionDir string
	if staged.SolutionDir == "" {
		solutionDir = prepare.LocalSolutionDir(ctx, ms)
	}
	return staged, solutionDir, nil
}

// localSolution returns ref as a solution file or directory on the local
// filesystem for tools that read solution files (see load.Local): a local
// path is resolved against ctx's working directory, and a URL, registry, or
// catalog reference is fetched, with its bundle, to a temporary directory.
// On failure it returns the structured tool error to send instead. The
// caller must Close the result.
func localSolution(ctx context.Context, ref string) (*load.LocalSolution, *mcp.CallToolResult) {
	router := load.NewRouterFromContext(ctx, *logger.FromContext(ctx))
	local, err := load.Local(ctx, router, ref, load.DiscoveryRiskLow)
	switch {
	case errors.Is(err, load.ErrFetch):
		return nil, newStructuredError(ErrCodeLoadFailed, err.Error(),
			WithField("path"),
			WithSuggestion("Check the reference exists and the catalog or registry is reachable"),
			WithRelatedTools("catalog_list"),
		)
	case errors.Is(err, load.ErrNoSolutionFound):
		return nil, newStructuredError(ErrCodeNotFound, err.Error(),
			WithField("path"),
			WithSuggestion("Provide the path to a solution file or directory"),
		)
	case err != nil:
		return nil, newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("path"),
			WithSuggestion("Provide a solution file, directory, URL, or catalog reference"),
		)
	}

	// load.Local returns a local path that does not exist for the caller to
	// report.
	if _, err := os.Stat(local.Path); err != nil {
		_ = local.Close()
		return nil, newStructuredError(ErrCodeNotFound, fmt.Sprintf("path not found: %v", err),
			WithField("path"),
			WithSuggestion("Check the path exists and is accessible"),
		)
	}
	return local, nil
}
