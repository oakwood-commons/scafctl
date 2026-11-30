// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package endpoints

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/oakwood-commons/scafctl/pkg/api"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/executionregistry"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// ── Request / Response types ──

// SolutionLintRequest is the request body for linting a solution.
type SolutionLintRequest struct {
	Body struct {
		Path string `json:"path" minLength:"1" maxLength:"4096" doc:"Path or URL to the solution file" example:"./solution.yaml"`
	}
}

// SolutionLintResponse wraps the lint result.
type SolutionLintResponse struct {
	Body *lint.Result
}

// SolutionInspectRequest is the request body for inspecting a solution.
type SolutionInspectRequest struct {
	Body struct {
		Path string `json:"path" minLength:"1" maxLength:"4096" doc:"Path or URL to the solution file" example:"./solution.yaml"`
	}
}

// SolutionInspectResponse wraps the inspection result.
type SolutionInspectResponse struct {
	Body *inspect.SolutionExplanation
}

// SolutionDryRunRequest is the request body for dry-running a solution.
type SolutionDryRunRequest struct {
	Body struct {
		Path     string `json:"path" minLength:"1" maxLength:"4096" doc:"Path or URL to the solution file" example:"./solution.yaml"`
		Verbose  bool   `json:"verbose,omitempty" doc:"Include materialised inputs in the report"`
		LockMode string `json:"lockMode,omitempty" enum:"strict,constrained,bestEffort" doc:"Lock file resolution mode (default: strict)" example:"strict"`
	}
}

// SolutionDryRunResponse wraps the dry-run report.
type SolutionDryRunResponse struct {
	Body *dryrun.Report
}

// SolutionRunRequest is the request body for running a solution.
type SolutionRunRequest struct {
	Body struct {
		Path      string         `json:"path" minLength:"1" maxLength:"4096" doc:"Path or URL to the solution file" example:"./solution.yaml"`
		Params    map[string]any `json:"params,omitempty" doc:"Parameters to pass to the solution"`
		OutputDir string         `json:"outputDir,omitempty" maxLength:"4096" doc:"Target directory for action output"`
		LockMode  string         `json:"lockMode,omitempty" enum:"strict,constrained,bestEffort" doc:"Lock file resolution mode (default: strict)" example:"strict"`
	}
}

// SolutionRunResponse wraps the solution execution result.
type SolutionRunResponse struct {
	Body struct {
		ResolverData map[string]any `json:"resolverData" doc:"Resolved values from resolvers"`
		ActionResult any            `json:"actionResult,omitempty" doc:"Action execution result"`
	}
}

// SolutionRenderRequest is the request body for rendering solution templates.
type SolutionRenderRequest struct {
	Body struct {
		Path     string         `json:"path" minLength:"1" maxLength:"4096" doc:"Path or URL to the solution file" example:"./solution.yaml"`
		Params   map[string]any `json:"params,omitempty" doc:"Parameters to pass to the solution"`
		LockMode string         `json:"lockMode,omitempty" enum:"strict,constrained,bestEffort" doc:"Lock file resolution mode (default: strict)" example:"strict"`
	}
}

// SolutionRenderResponse wraps the render result.
type SolutionRenderResponse struct {
	Body struct {
		ResolverData map[string]any `json:"resolverData" doc:"Resolved values from resolvers"`
		Validation   any            `json:"validation,omitempty" doc:"Solution validation result"`
	}
}

// SolutionTestRequest is the request body for running solution tests.
type SolutionTestRequest struct {
	Body struct {
		Path    string `json:"path" minLength:"1" maxLength:"4096" doc:"Path or URL to the solution file" example:"./solution.yaml"`
		DryRun  bool   `json:"dryRun,omitempty" doc:"Validate tests without executing commands"`
		Verbose bool   `json:"verbose,omitempty" doc:"Include extra output"`
	}
}

// SolutionTestResponse wraps the test execution result.
type SolutionTestResponse struct {
	Body struct {
		Validation *execute.SolutionValidationResult `json:"validation" doc:"Solution validation result"`
	}
}

// loadSolution classifies path and fetches it through the request's solution
// loader (see api.HandlerContext.SolutionLoader), which owns the source
// policy: the default loader reads only URLs and catalog references, never
// the server's filesystem or stdin. Every failure is an already-mapped 400
// Huma error.
func loadSolution(
	ctx context.Context,
	hctx *api.HandlerContext,
	path, operation string,
	opts ...load.RouterOption,
) (*load.MaterializedSolution, error) {
	c, err := source.Classify(path)
	if err != nil {
		// The classification error names only the caller's own input and the
		// syntax problem, so it is safe to return.
		return nil, api.HandleError(ctx, err, operation, http.StatusBadRequest,
			fmt.Sprintf("%s: %v", operation, err))
	}

	ms, err := hctx.SolutionLoader(ctx, opts...).Load(ctx, c)
	if err != nil {
		if errors.Is(err, load.ErrSourceNotEnabled) {
			return nil, api.HandleError(ctx, err, operation, http.StatusBadRequest,
				fmt.Sprintf("%s: %s sources are not enabled on this server; use a URL or catalog reference", operation, c.Kind))
		}
		return nil, api.HandleError(ctx, err, operation, http.StatusBadRequest, "failed to load solution")
	}
	return ms, nil
}

// rejectUnsafePath returns a 400 Huma error if path is unsafe for server-side
// local file access. Used for output directory parameters only.
func rejectUnsafePath(path, opName string) error {
	if strings.Contains(path, "..") || filepath.IsAbs(path) || strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\") || strings.HasPrefix(path, "~") || scafpath.HasWindowsDrivePrefix(path) {
		return huma.NewError(http.StatusBadRequest,
			fmt.Sprintf("%s: must be a relative path that does not contain '..'", opName))
	}
	return nil
}

// ── Registration ──

// RegisterSolutionEndpoints registers solution-related API endpoints.
func RegisterSolutionEndpoints(humaAPI huma.API, hctx *api.HandlerContext, prefix string) {
	// POST /solutions/lint
	huma.Register(humaAPI, withDefaults(huma.Operation{
		OperationID: "solution-lint",
		Method:      http.MethodPost,
		Path:        fmt.Sprintf("%s/solutions/lint", prefix),
		Summary:     "Lint a solution",
		Description: "Validates a solution file and returns findings (errors, warnings, info).",
		Tags:        []string{"Solutions"},
	}, hctx, http.StatusOK), func(ctx context.Context, input *SolutionLintRequest) (*SolutionLintResponse, error) {
		// Lenient: a solution that fails validation still loads, so lint can
		// report the problems as findings instead of failing the request.
		ms, err := loadSolution(ctx, hctx, input.Body.Path, "solution-lint", load.WithLenient())
		if err != nil {
			return nil, err
		}

		result := lint.Solution(ms.Solution, input.Body.Path, hctx.ProviderRegistry)
		return &SolutionLintResponse{Body: result}, nil
	})

	// POST /solutions/inspect
	huma.Register(humaAPI, withDefaults(huma.Operation{
		OperationID: "solution-inspect",
		Method:      http.MethodPost,
		Path:        fmt.Sprintf("%s/solutions/inspect", prefix),
		Summary:     "Inspect a solution",
		Description: "Loads a solution and returns its full structural explanation.",
		Tags:        []string{"Solutions"},
	}, hctx, http.StatusOK), func(ctx context.Context, input *SolutionInspectRequest) (*SolutionInspectResponse, error) {
		ms, err := loadSolution(ctx, hctx, input.Body.Path, "solution-inspect")
		if err != nil {
			return nil, err
		}

		explanation := inspect.BuildSolutionExplanation(ms.Solution)
		return &SolutionInspectResponse{Body: explanation}, nil
	})

	// POST /solutions/dryrun
	huma.Register(humaAPI, withDefaults(huma.Operation{
		OperationID: "solution-dryrun",
		Method:      http.MethodPost,
		Path:        fmt.Sprintf("%s/solutions/dryrun", prefix),
		Summary:     "Dry-run a solution",
		Description: "Performs a dry run of the solution, showing what actions would be taken without executing them.",
		Tags:        []string{"Solutions"},
	}, hctx, http.StatusOK), func(ctx context.Context, input *SolutionDryRunRequest) (*SolutionDryRunResponse, error) {
		ctx, sol, executionRegistry, release, err := loadAndPrepareSolution(ctx, hctx, input.Body.Path, input.Body.LockMode, "solution-dryrun")
		defer releaseFunc(release)
		if err != nil {
			return nil, err
		}

		ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())
		var (
			resolverData    map[string]any
			resolverExecCtx *resolver.Context
		)
		if sol.Spec.HasResolvers() {
			if previewRes, previewErr := execute.ResolversWithContextForPreview(ctx, sol, nil, executionRegistry); previewErr == nil && previewRes != nil {
				resolverData = previewRes.Data
				resolverExecCtx = previewRes.Context
			}
		}
		opts := dryrun.Options{
			Registry:        executionRegistry,
			ResolverData:    resolverData,
			ResolverContext: resolverExecCtx,
			Verbose:         input.Body.Verbose,
		}
		report, err := dryrun.Generate(ctx, sol, opts)
		if err != nil {
			return nil, api.HandleError(ctx, err, "solution-dryrun", http.StatusInternalServerError, "dry run failed")
		}

		return &SolutionDryRunResponse{Body: report}, nil
	})

	// POST /solutions/run
	huma.Register(humaAPI, withDefaults(huma.Operation{
		OperationID: "solution-run",
		Method:      http.MethodPost,
		Path:        fmt.Sprintf("%s/solutions/run", prefix),
		Summary:     "Run a solution",
		Description: "Executes a solution: resolves all inputs and runs the action workflow.",
		Tags:        []string{"Solutions"},
	}, hctx, http.StatusOK), func(ctx context.Context, input *SolutionRunRequest) (*SolutionRunResponse, error) {
		// Validate outputDir before loading so a bad request never fetches.
		if input.Body.OutputDir != "" {
			if err := rejectUnsafePath(input.Body.OutputDir, "solution-run outputDir"); err != nil {
				return nil, err
			}
		}

		isAPI := runmode.FromContext(ctx) == runmode.API

		// Outside runmode.API (e.g. local/CLI humatest callers), preserve working
		// directory resolution prior to staging. In runmode.API, never resolve
		// caller-supplied outputDir against the server host's CWD; confine it
		// strictly inside the operator-configured action.outputDir (when set) or
		// the per-request staged workspace directory allocated below.
		var cwd string
		actionCfg := execute.ActionExecutionConfigFromContext(ctx)
		operatorOutputDir := actionCfg.OutputDir
		if !isAPI {
			var err error
			cwd, err = provider.GetWorkingDirectory(ctx)
			if err != nil {
				return nil, api.HandleError(ctx, err, "solution-run", http.StatusInternalServerError, "failed to determine working directory")
			}
			if input.Body.OutputDir != "" {
				actionCfg.OutputDir = input.Body.OutputDir
			}
			if actionCfg.OutputDir != "" {
				absDir, err := provider.AbsFromContext(ctx, actionCfg.OutputDir)
				if err != nil {
					return nil, api.HandleError(ctx, err, "solution-run", http.StatusInternalServerError, "failed to resolve output directory")
				}
				actionCfg.OutputDir = absDir
			}
		}

		ctx, sol, executionRegistry, release, err := loadAndPrepareSolution(ctx, hctx, input.Body.Path, input.Body.LockMode, "solution-run")
		defer releaseFunc(release)
		if err != nil {
			return nil, err
		}

		if isAPI {
			baseActionRoot := operatorOutputDir
			if baseActionRoot != "" {
				absRoot, absErr := filepath.Abs(filepath.Clean(baseActionRoot))
				if absErr != nil {
					return nil, api.HandleError(ctx, absErr, "solution-run", http.StatusInternalServerError, "failed to resolve configured action output directory")
				}
				baseActionRoot = absRoot
			} else if solDir, ok := provider.SolutionDirectoryFromContext(ctx); ok && solDir != "" {
				baseActionRoot = solDir
			} else {
				return nil, api.HandleError(ctx, errors.New("missing staged workspace directory"), "solution-run", http.StatusInternalServerError, "failed to stage solution workspace")
			}

			targetOutDir := baseActionRoot
			if input.Body.OutputDir != "" {
				relOut := filepath.Clean(input.Body.OutputDir)
				targetOutDir = filepath.Clean(filepath.Join(baseActionRoot, relOut))
				if err := provider.ValidatePathContainment(baseActionRoot, targetOutDir); err != nil {
					return nil, huma.NewError(http.StatusBadRequest, "solution-run outputDir: resolves outside allowed workspace")
				}
				if mkErr := os.MkdirAll(baseActionRoot, 0o700); mkErr != nil {
					return nil, api.HandleError(ctx, mkErr, "solution-run", http.StatusInternalServerError, "failed to initialize action output directory")
				}
				baseRoot, openErr := os.OpenRoot(baseActionRoot)
				if openErr != nil {
					return nil, api.HandleError(ctx, openErr, "solution-run", http.StatusInternalServerError, "failed to open action output directory")
				}
				if mkSubErr := baseRoot.MkdirAll(relOut, 0o700); mkSubErr != nil {
					_ = baseRoot.Close()
					return nil, huma.NewError(http.StatusBadRequest, "solution-run outputDir: resolves outside allowed workspace")
				}
				subRoot, subErr := baseRoot.OpenRoot(relOut)
				_ = baseRoot.Close()
				if subErr != nil {
					return nil, huma.NewError(http.StatusBadRequest, "solution-run outputDir: resolves outside allowed workspace")
				}
				_ = subRoot.Close()
			}
			actionCfg.OutputDir = baseActionRoot
			cwd = targetOutDir
		}

		// Validate solution first
		validation := execute.ValidateSolution(ctx, sol, executionRegistry)
		if !validation.Valid {
			return nil, huma.NewError(http.StatusUnprocessableEntity, fmt.Sprintf("solution validation failed: %v", validation.Errors))
		}

		if redact.FromContext(ctx) == nil {
			ctx = redact.WithTracker(ctx, redact.NewTracker())
		}

		// Execute resolvers
		resolverCfg := execute.ResolverExecutionConfigFromContext(ctx)
		resolverResult, err := execute.Resolvers(ctx, sol, input.Body.Params, executionRegistry, resolverCfg)
		if err != nil {
			return nil, api.HandleError(ctx, err, "solution-run", http.StatusInternalServerError, "resolver execution failed")
		}

		resp := &SolutionRunResponse{}
		resp.Body.ResolverData = execute.SanitizeResolverDataForResponse(sol, resolverResult.Context, resolverResult.Data, redact.FromContext(ctx))

		// Execute actions if workflow exists. In API server mode, action working
		// and output directories are confined to the configured action.outputDir
		// or the per-request staged workspace directory (never the host CWD).
		if sol.Spec.HasWorkflow() {
			actionCfg.ResolverContext = resolverResult.Context
			actionCtx := provider.WithWorkingDirectory(ctx, cwd)
			actionResult, err := execute.Actions(actionCtx, sol, resolverResult.Data, executionRegistry, actionCfg)
			if err != nil {
				return nil, api.HandleError(ctx, err, "solution-run", http.StatusInternalServerError, "action execution failed")
			}
			resp.Body.ActionResult = actionResult.Result
		}

		return resp, nil
	})

	// POST /solutions/render
	huma.Register(humaAPI, withDefaults(huma.Operation{
		OperationID: "solution-render",
		Method:      http.MethodPost,
		Path:        fmt.Sprintf("%s/solutions/render", prefix),
		Summary:     "Render solution templates",
		Description: "Resolves all inputs in a solution without executing actions. Returns the resolved values.",
		Tags:        []string{"Solutions"},
	}, hctx, http.StatusOK), func(ctx context.Context, input *SolutionRenderRequest) (*SolutionRenderResponse, error) {
		ctx, sol, executionRegistry, release, err := loadAndPrepareSolution(ctx, hctx, input.Body.Path, input.Body.LockMode, "solution-render")
		defer releaseFunc(release)
		if err != nil {
			return nil, err
		}

		if redact.FromContext(ctx) == nil {
			ctx = redact.WithTracker(ctx, redact.NewTracker())
		}
		validation := execute.ValidateSolution(ctx, sol, executionRegistry)

		previewResult, err := execute.ResolversWithContextForPreview(ctx, sol, input.Body.Params, executionRegistry)
		if err != nil {
			return nil, api.HandleError(ctx, err, "solution-render", http.StatusInternalServerError, "resolver execution failed")
		}

		resp := &SolutionRenderResponse{}
		resp.Body.ResolverData = execute.SanitizeResolverDataForResponse(sol, previewResult.Context, previewResult.Data, redact.FromContext(ctx))
		resp.Body.Validation = validation
		return resp, nil
	})

	// POST /solutions/test
	huma.Register(humaAPI, withDefaults(huma.Operation{
		OperationID: "solution-test",
		Method:      http.MethodPost,
		Path:        fmt.Sprintf("%s/solutions/test", prefix),
		Summary:     "Validate a solution",
		Description: "Validates a solution's structure and workflow against the provider registry.",
		Tags:        []string{"Solutions"},
	}, hctx, http.StatusOK), func(ctx context.Context, input *SolutionTestRequest) (*SolutionTestResponse, error) {
		ms, err := loadSolution(ctx, hctx, input.Body.Path, "solution-test")
		if err != nil {
			return nil, err
		}

		validation := execute.ValidateSolution(ctx, ms.Solution, hctx.ProviderRegistry)

		resp := &SolutionTestResponse{}
		resp.Body.Validation = validation
		return resp, nil
	})
}

type ensureAndAcquire interface {
	EnsureAndAcquire(ctx context.Context, deps []solution.PluginDependency) (release func(), err error)
}

// Nil-guard errors returned by ensureProviderDependencies. They are sentinels so
// callers (and tests) can match with errors.Is rather than string comparison.
// Only solution and composite registry are validated here; the plugin fetcher,
// acquire function, and lock file are validated lazily downstream by
// BuildExecutionRegistryAPI. The missing-lock case surfaces there as
// prepare.ErrMissingLockFile (mapped to 400 by handleEnsureError) only when a
// referenced external provider actually needs a lock, so builtin-only and
// pure-CEL solutions need none of them.
var (
	errEnsureNilSolution     = errors.New("ensure provider dependencies: solution is nil")
	errEnsureNilCompositeReg = errors.New("ensure provider dependencies: composite registry is nil")
)

func parseLockMode(s string) (prepare.LockMode, error) {
	switch s {
	case "", "strict":
		return prepare.LockModeStrict, nil
	case "constrained":
		return prepare.LockModeConstrained, nil
	case "bestEffort":
		return prepare.LockModeBestEffort, nil
	default:
		return 0, huma.NewError(http.StatusBadRequest,
			fmt.Sprintf("solution-run: invalid lockMode %q; must be one of: strict, constrained, bestEffort", s))
	}
}

// loadAndPrepareSolution runs the shared preparation pipeline for the dryrun,
// run, and render endpoints: it parses the lock mode, loads the solution via
// loadSolution, stages it (parses the lock in memory and extracts its bundle
// to a private per-request directory), and builds the execution registry with
// provider dependencies resolved. On success it returns the execution context
// -- ctx carrying the bundle's solution directory and per-execution provider
// settings, which the caller must use for everything that runs the solution --
// the loaded solution, and its execution registry. On failure it returns an
// already-mapped Huma error (400 for a bad lock mode, a load failure, or a
// malformed lock or bundle, or the classification chosen by handleEnsureError
// for a dependency-resolution failure).
//
// The returned release function is always safe to pass to releaseFunc and MUST
// be deferred by the caller regardless of the returned error: it releases
// provider dependencies that may have been partially acquired and removes the
// extracted bundle.
func loadAndPrepareSolution(
	ctx context.Context,
	hctx *api.HandlerContext,
	path, lockModeStr, operation string,
) (context.Context, *solution.Solution, *apiExecutionRegistry, func(), error) {
	lockMode, err := parseLockMode(lockModeStr)
	if err != nil {
		return ctx, nil, nil, nil, err
	}

	ms, err := loadSolution(ctx, hctx, path, operation)
	if err != nil {
		return ctx, nil, nil, nil, err
	}

	staged, err := prepare.Stage(ctx, ms, prepare.StageOptions{Entrypoint: prepare.EntrypointAPI})
	if err != nil {
		return ctx, nil, nil, nil, handleStageError(ctx, err, operation)
	}
	if runmode.FromContext(ctx) == runmode.API {
		if _, wsErr := staged.EnsureWorkspace(); wsErr != nil {
			staged.Cleanup()
			return ctx, nil, nil, nil, handleStageError(ctx, wsErr, operation)
		}
	}

	denyPolicy := hctx.EffectiveDenyPolicy(ctx)
	if denyPolicy != nil {
		for _, dep := range staged.Solution.Bundle.Plugins {
			if dep.Kind != solution.PluginKindProvider {
				continue
			}
			if cat := dep.CatalogName(); cat != "" && denyPolicy.IsDenied(cat, dep.ArtifactName()) {
				staged.Cleanup()
				return ctx, nil, nil, nil, handleEnsureError(
					ctx,
					fmt.Errorf("plugin %q: %w", dep.ArtifactName(), plugin.ErrPluginDenied),
					operation,
				)
			}
		}
	}

	catIndex := hctx.CatalogIndex
	if hctx.PluginFetcher != nil && hctx.PluginFetcher.CatalogIndex() != nil {
		catIndex = hctx.PluginFetcher.CatalogIndex()
	}
	var pool ensureAndAcquire = hctx.PluginPool
	if pool != nil && denyPolicy != nil {
		pool = &denyPolicyAcquire{inner: pool, policy: denyPolicy}
	}
	rawExecReg, releasePlugins, err := ensureProviderDependencies(
		ctx, staged.Solution, hctx.CompositeRegistry, catIndex,
		hctx.PluginFetcher, pool, staged.Lock, lockMode,
	)
	var childRelease func()
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			releaseFunc(childRelease)
			releaseFunc(releasePlugins)
			staged.Cleanup()
		})
	}
	if err != nil {
		return ctx, nil, nil, release, handleEnsureError(ctx, err, operation)
	}

	if denyPolicy != nil {
		for _, refName := range staged.Solution.ReferencedProviderNames() {
			p, _, src, found := rawExecReg.GetWithInfo(refName)
			provName := refName
			if found && p != nil {
				if desc := p.Descriptor(); desc != nil && desc.Name != "" {
					provName = desc.Name
				}
			}
			if api.IsProviderDenied(denyPolicy, provName, src) {
				release()
				return ctx, nil, nil, release, handleEnsureError(
					ctx,
					fmt.Errorf("plugin %q: %w", provName, plugin.ErrPluginDenied),
					operation,
				)
			}
		}
	}

	sandboxedReg := &apiExecutionRegistry{
		inner:      rawExecReg,
		denyPolicy: denyPolicy,
	}
	execCtx := staged.Context(ctx)
	execCtx, childRelease = attachChildSolutionPolicy(execCtx, hctx, pool, sandboxedReg, denyPolicy)
	return execCtx, staged.Solution, sandboxedReg, release, nil
}

// attachChildSolutionPolicy propagates the server's deny policy, catalog-aware
// allowlist, pool reference acquisition, and API provider sandboxing into
// nested solution executions via ChildRuntimePolicy without clobbering an
// embedded SolutionProvider's own configured registry or plugin fetcher.
func attachChildSolutionPolicy(
	ctx context.Context,
	hctx *api.HandlerContext,
	pool ensureAndAcquire,
	sandboxedReg *apiExecutionRegistry,
	denyPolicy *plugin.DenyPolicy,
) (context.Context, func()) {
	var trackerRelease func()
	if solutionprovider.ChildClientTrackerFromContext(ctx) == nil {
		tracker := solutionprovider.NewChildClientTracker()
		ctx = solutionprovider.WithChildClientTracker(ctx, tracker)
		trackerRelease = tracker.Close
	}

	type poolOwnerChecker interface {
		OwnsProviderInstance(p provider.Provider) (solution.PluginDependency, bool)
	}
	var poolOwners poolOwnerChecker
	if hctx != nil && hctx.PluginPool != nil {
		poolOwners, _ = hctx.PluginPool.(poolOwnerChecker)
	}

	fallbackReg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	if hctx != nil && hctx.ProviderRegistry != nil {
		for _, p := range hctx.ProviderRegistry.ListProviders() {
			if p == nil || p.Descriptor() == nil {
				continue
			}
			if poolOwners != nil {
				if _, ownedByPool := poolOwners.OwnsProviderInstance(p); ownedByPool {
					continue
				}
			}
			name := p.Descriptor().Name
			_, src := provider.InfoFromInstance(name, p)
			if !api.IsProviderDenied(denyPolicy, name, src) {
				_ = fallbackReg.Register(plugin.WrapAPISandboxedProvider(p))
			}
		}
	}
	if sandboxedReg != nil {
		for _, p := range sandboxedReg.List() {
			if p == nil || p.Descriptor() == nil {
				continue
			}
			_, src, _ := sandboxedReg.ProviderInfo(p.Descriptor().Name)
			if !api.IsProviderDenied(denyPolicy, p.Descriptor().Name, src) {
				_ = fallbackReg.Register(plugin.WrapAPISandboxedProvider(p))
			}
		}
	}

	filteredOfficial := filterOfficialProvidersForAPI(hctx, denyPolicy)
	isAPI := runmode.FromContext(ctx) == runmode.API

	var poolReg *provider.Registry
	var compReg *provider.CompositeRegistry
	var fallbackFetcher *plugin.Fetcher
	if hctx != nil {
		poolReg = hctx.ProviderRegistry
		compReg = hctx.CompositeRegistry
		fallbackFetcher = hctx.PluginFetcher
	}

	policy := &solutionprovider.ChildRuntimePolicy{
		FallbackRegistry:          fallbackReg,
		FallbackOfficialProviders: filteredOfficial,
		FallbackFetcher:           fallbackFetcher,
		ServerPool:                pool,
		PoolRegistry:              poolReg,
		CompositeRegistry:         compReg,
		CheckDependency: func(dep solution.PluginDependency, alreadyCached bool) error {
			cat := dep.CatalogName()
			if cat == "" {
				cat = official.CatalogName
			}
			if denyPolicy != nil && (denyPolicy.IsDenied(cat, dep.ArtifactName()) || denyPolicy.IsDenied(cat, dep.LocalName())) {
				return fmt.Errorf("plugin %q: %w", dep.DisplayName(), plugin.ErrPluginDenied)
			}
			if !alreadyCached && isAPI && hctx != nil && hctx.Config != nil {
				if !hctx.Config.APIServer.Plugins.AllowExternal {
					return fmt.Errorf("plugin %q: %w", dep.DisplayName(), plugin.ErrExternalDisabled)
				}
				if allowedCats := hctx.Config.APIServer.Plugins.AllowedCatalogs; len(allowedCats) > 0 {
					if err := catalogindex.FromConfig(nil).WithAllowed(allowedCats).CheckAllowed(cat); err != nil {
						return fmt.Errorf("plugin %q: %w: %w", dep.DisplayName(), plugin.ErrPluginNotAllowed, err)
					}
				}
				allowed := hctx.Config.APIServer.Plugins.AllowedPlugins
				if len(allowed) > 0 &&
					!plugin.MatchesAllowedPlugins(allowed, cat, dep.ArtifactName()) &&
					!plugin.MatchesAllowedPlugins(allowed, cat, dep.LocalName()) {
					return fmt.Errorf("plugin %q: %w", dep.DisplayName(), plugin.ErrPluginNotAllowed)
				}
			}
			return nil
		},
		FilterAndWrap: func(p provider.Provider) (provider.Provider, error) {
			if p == nil || p.Descriptor() == nil {
				return p, nil
			}
			name := p.Descriptor().Name
			_, src := provider.InfoFromInstance(name, p)
			if api.IsProviderDenied(denyPolicy, name, src) {
				return nil, fmt.Errorf("plugin %q: %w", name, plugin.ErrPluginDenied)
			}
			return plugin.WrapAPISandboxedProvider(p), nil
		},
	}

	ctx = solutionprovider.WithChildRuntimePolicy(ctx, policy)
	return ctx, trackerRelease
}

func filterOfficialProvidersForAPI(hctx *api.HandlerContext, denyPolicy *plugin.DenyPolicy) *official.Registry {
	var srcReg *official.Registry
	if hctx != nil && hctx.OfficialProviders != nil {
		srcReg = hctx.OfficialProviders
	} else {
		srcReg = official.NewRegistry()
	}
	if denyPolicy == nil {
		return srcReg
	}
	allowed := make([]official.Provider, 0, srcReg.Len())
	for _, name := range srcReg.Names() {
		if api.IsProviderDenied(denyPolicy, name, official.CatalogName) {
			continue
		}
		if op, ok := srcReg.Get(name); ok {
			allowed = append(allowed, op)
		}
	}
	return official.NewRegistryFrom(allowed)
}

type denyPolicyAcquire struct {
	inner  ensureAndAcquire
	policy *plugin.DenyPolicy
}

func (d *denyPolicyAcquire) EnsureAndAcquire(ctx context.Context, deps []solution.PluginDependency) (func(), error) {
	for _, dep := range deps {
		if dep.Kind != solution.PluginKindProvider {
			continue
		}
		cat := dep.CatalogName()
		if cat == "" {
			cat = official.CatalogName
		}
		if d.policy.IsDenied(cat, dep.ArtifactName()) {
			return nil, fmt.Errorf("plugin %q: %w", dep.ArtifactName(), plugin.ErrPluginDenied)
		}
	}
	return d.inner.EnsureAndAcquire(ctx, deps)
}

func (d *denyPolicyAcquire) OwnsProviderInstance(p provider.Provider) (solution.PluginDependency, bool) {
	if owner, ok := d.inner.(interface {
		OwnsProviderInstance(provider.Provider) (solution.PluginDependency, bool)
	}); ok {
		return owner.OwnsProviderInstance(p)
	}
	return solution.PluginDependency{}, false
}

func (d *denyPolicyAcquire) RequiresCatalogBinding() bool {
	if binder, ok := d.inner.(interface{ RequiresCatalogBinding() bool }); ok {
		return binder.RequiresCatalogBinding()
	}
	return false
}

// apiExecutionRegistry wraps a per-request ExecutionRegistry so every resolved
// provider (whether from the base tier or preloaded/adopted in the external
// composite tier) passes through WrapAPISandboxedProvider and respects the
// server's effective plugin deny policy.
type apiExecutionRegistry struct {
	inner      *executionregistry.ExecutionRegistry[solution.PluginDependency]
	denyPolicy *plugin.DenyPolicy
}

func (r *apiExecutionRegistry) Get(name string) (provider.Provider, bool) {
	p, _, _, ok := r.GetWithInfo(name)
	return p, ok
}

func (r *apiExecutionRegistry) Has(name string) bool {
	_, ok := r.Get(name)
	return ok
}

func (r *apiExecutionRegistry) GetWithInfo(name string) (provider.Provider, string, string, bool) {
	if r == nil || r.inner == nil {
		return nil, "", "", false
	}
	p, ver, src, found := r.inner.GetWithInfo(name)
	if !found || p == nil {
		return nil, "", "", false
	}
	provName := name
	if desc := p.Descriptor(); desc != nil && desc.Name != "" {
		provName = desc.Name
	}
	if api.IsProviderDenied(r.denyPolicy, provName, src) {
		return nil, "", "", false
	}
	return plugin.WrapAPISandboxedProvider(p), ver, src, true
}

func (r *apiExecutionRegistry) ProviderInfo(name string) (string, string, bool) {
	_, ver, src, found := r.GetWithInfo(name)
	return ver, src, found
}

func (r *apiExecutionRegistry) DescriptorLookup() provider.DescriptorLookup {
	return func(name string) *provider.Descriptor {
		p, ok := r.Get(name)
		if !ok || p == nil {
			return nil
		}
		return p.Descriptor()
	}
}

func (r *apiExecutionRegistry) List() []provider.Provider {
	if r == nil || r.inner == nil {
		return nil
	}
	raw := r.inner.List()
	out := make([]provider.Provider, 0, len(raw))
	for _, p := range raw {
		if p == nil || p.Descriptor() == nil {
			continue
		}
		name := p.Descriptor().Name
		_, src := provider.InfoFromInstance(name, p)
		if _, infoSrc, ok := r.inner.ProviderInfo(name); ok && infoSrc != "" {
			src = infoSrc
		}
		if api.IsProviderDenied(r.denyPolicy, name, src) {
			continue
		}
		out = append(out, plugin.WrapAPISandboxedProvider(p))
	}
	return out
}

// handleStageError maps errors from prepare.Stage to an HTTP status. A bad lock
// or bundle is a property of the requested solution (400); anything else is a
// server-side failure (500) whose detail, such as temp paths, is not returned.
func handleStageError(ctx context.Context, err error, operation string) error {
	switch {
	case errors.Is(err, prepare.ErrInvalidLock):
		return api.HandleError(ctx, err, operation, http.StatusBadRequest, "failed to parse solution lock")
	case errors.Is(err, bundler.ErrBundleTooLarge):
		return api.HandleError(ctx, err, operation, http.StatusBadRequest, "solution bundle exceeds the maximum extracted size")
	case errors.Is(err, prepare.ErrInvalidBundle):
		return api.HandleError(ctx, err, operation, http.StatusBadRequest, "failed to extract solution bundle")
	default:
		return api.HandleError(ctx, err, operation, http.StatusInternalServerError, "failed to stage solution")
	}
}

func ensureProviderDependencies(
	ctx context.Context,
	sol *solution.Solution,
	compositeRegistry *provider.CompositeRegistry,
	resolver prepare.RegistryAliasResolver,
	fetcher *plugin.Fetcher,
	ensureAndAcquire ensureAndAcquire,
	locked *bundler.LockFile,
	mode prepare.LockMode,
) (*executionregistry.ExecutionRegistry[solution.PluginDependency], func(), error) {
	if sol == nil {
		return nil, nil, errEnsureNilSolution
	}
	if compositeRegistry == nil {
		return nil, nil, errEnsureNilCompositeReg
	}

	var ensureFunc prepare.EnsureAndAcquireFunc
	if ensureAndAcquire != nil {
		ensureFunc = ensureAndAcquire.EnsureAndAcquire
	}
	var resolvePlugin prepare.ResolvePluginsFunc
	if fetcher != nil {
		resolvePlugin = fetcher.ResolvePlugins
	}
	return prepare.BuildExecutionRegistryAPI(
		ctx, sol, compositeRegistry, resolver,
		resolvePlugin, ensureFunc,
		mode.OrDefault(), locked,
	)
}

func releaseFunc(releaseFunc func()) {
	if releaseFunc != nil {
		releaseFunc()
	}
}

// handleEnsureError maps errors from ensureProviderDependencies to the
// appropriate HTTP status code. Pool policy errors (disabled, not allowed,
// full) get their dedicated status; everything else falls back to 500.
func handleEnsureError(ctx context.Context, err error, operation string) error {
	// A missing lock file is a client/config condition (the solution references
	// an external provider under strict/constrained mode but carries no lock),
	// not an upstream plugin failure. Classify it as 400 before the pool-error
	// mapping, whose default is 502.
	if errors.Is(err, prepare.ErrMissingLockFile) {
		return api.HandleError(ctx, err, operation, http.StatusBadRequest, err.Error())
	}
	// A malformed plugin source is a client error; a registry the server has no
	// catalog for is refused like plugin.ErrUnconfiguredRegistry.
	if errors.Is(err, solution.ErrInvalidPluginSource) {
		return api.HandleError(ctx, err, operation, http.StatusBadRequest, err.Error())
	}
	if errors.Is(err, prepare.ErrUnconfiguredCatalog) {
		return api.HandleError(ctx, err, operation, http.StatusForbidden, err.Error())
	}
	if status := plugin.PoolErrorHTTPStatus(err); status != 0 {
		return api.HandleError(ctx, err, operation, status, err.Error())
	}
	return api.HandleError(ctx, err, operation, http.StatusInternalServerError, "failed to ensure provider dependencies")
}
