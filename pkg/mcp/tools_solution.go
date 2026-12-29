// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/config"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/effective"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
)

// registerSolutionTools registers all solution-related MCP tools.
func (s *Server) registerSolutionTools() {
	// list_solutions
	listSolutionsTool := mcp.NewTool("list_solutions",
		mcp.WithDescription("List available solutions from the local catalog. Returns solution names, versions, descriptions, and tags."),
		mcp.WithTitleAnnotation("List Solutions"),
		mcp.WithToolIcons(toolIcons["solution"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithRawOutputSchema(outputSchemaListSolutions),
		mcp.WithString("name",
			mcp.Description("Filter solutions by name (substring match). Omit to list all."),
		),
	)
	s.addTool(listSolutionsTool, s.handleListSolutions)

	// inspect_solution
	inspectSolutionTool := mcp.NewTool("inspect_solution",
		mcp.WithDescription("Get full solution metadata including resolvers, actions, tags, links, maintainers, and catalog info. Accepts a local file path, catalog name, or URL."),
		mcp.WithTitleAnnotation("Inspect Solution"),
		mcp.WithToolIcons(toolIcons["solution"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithRawOutputSchema(outputSchemaInspectSolution),
		mcp.WithString("path",
			mcp.Required(),
			mcp.Description("Path to solution file, catalog name, or URL"),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescDefault),
		),
	)
	s.addTool(inspectSolutionTool, s.handleInspectSolution)

	// lint_solution
	lintSolutionTool := mcp.NewTool("lint_solution",
		mcp.WithDescription(fmt.Sprintf("Validate a solution file and return structured findings (equivalent to '%s validate'). Checks JSON Schema conformance, unused resolvers, invalid dependencies, missing providers, invalid expressions, and authoring rules.", s.name)),
		mcp.WithTitleAnnotation("Lint Solution"),
		mcp.WithToolIcons(toolIcons["lint"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithRawOutputSchema(outputSchemaLintResult),
		mcp.WithString("file",
			mcp.Required(),
			mcp.Description("Path to the solution YAML file"),
		),
		mcp.WithString("severity",
			mcp.Description("Minimum severity to return: error, warning, info (default: info)"),
			enumOpt("error", "warning", "info"),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescDefault),
		),
	)
	s.addTool(lintSolutionTool, s.handleLintSolution)

	// render_solution
	renderSolutionTool := mcp.NewTool("render_solution",
		mcp.WithDescription("Render a solution's action graph, resolver dependency graph, or action dependency graph. Executes resolvers and builds the graph as structured JSON. Use graph_type to select the visualization: 'action' (default) renders the executable action graph, 'resolver' shows resolver dependency phases, 'action-deps' shows action dependency visualization."),
		mcp.WithTitleAnnotation("Render Solution"),
		mcp.WithToolIcons(toolIcons["solution"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithRawOutputSchema(outputSchemaRenderSolution),
		mcp.WithString("path",
			mcp.Required(),
			mcp.Description("Path to solution file, catalog name, or URL"),
		),
		mcp.WithObject("params",
			mcp.Description("Resolver input parameters as key-value pairs (e.g., {\"env\": \"prod\", \"region\": \"us-east-1\"})"),
		),
		mcp.WithString("graph_type",
			mcp.Description("Graph type to render: action (default, executable action graph), resolver (resolver dependency graph), action-deps (action dependency visualization)"),
			enumOpt("action", "resolver", "action-deps"),
		),
		mcp.WithString("output_dir",
			mcp.Description("Target directory for action output. When set, actions resolve relative paths against this directory instead of CWD. Resolvers always use CWD regardless of this setting."),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescSolutionAware),
		),
	)
	s.addTool(renderSolutionTool, s.handleRenderSolution)

	// render_effective_solution
	renderEffectiveSolutionTool := mcp.NewTool("render_effective_solution",
		mcp.WithDescription("Render the effective (fully-composed) solution document as deterministic YAML or JSON WITHOUT executing resolvers or providers. This is the post-compose merge of the solution and its compose: partials, suitable for golden-file fidelity diffing, code review, and debugging composition (analogous to 'docker compose config' / 'kustomize build'). Use 'section' to scope the output to the whole document, spec.workflow, or spec.resolvers."),
		mcp.WithTitleAnnotation("Render Effective Solution"),
		mcp.WithToolIcons(toolIcons["solution"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		// openWorld: the path may be a catalog name or URL that inspect.LoadSolution
		// resolves against remote catalogs, so this tool can touch the network --
		// matching inspect_solution and render_solution.
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithString("path",
			mcp.Required(),
			mcp.Description("Path to solution file, catalog name, or URL"),
		),
		mcp.WithString("section",
			mcp.Description("Scope the output: all (default, whole document), workflow (spec.workflow), resolvers (spec.resolvers)"),
			enumOpt(effective.ValidSections...),
		),
		mcp.WithString("format",
			mcp.Description("Output format: yaml (default) or json"),
			enumOpt(string(effective.FormatYAML), string(effective.FormatJSON)),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescDefault),
		),
	)
	s.addTool(renderEffectiveSolutionTool, s.handleRenderEffectiveSolution)

	// preview_resolvers
	previewResolversTool := mcp.NewTool("preview_resolvers",
		mcp.WithDescription("Execute a solution's resolver chain and return each resolver's resolved value, type, and status. Accepts optional input parameters for parameter-type resolvers. Use 'resolver' to debug a single resolver's resolve/transform/validate pipeline. Validation failures are non-fatal by default (resolved values plus 'diagnostics' are returned, dependents still run); resolve/transform failures remain fatal. Set 'strict' to report an error on validation failure (values still included)."),
		mcp.WithTitleAnnotation("Preview Resolvers"),
		mcp.WithToolIcons(toolIcons["solution"]),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithRawOutputSchema(outputSchemaPreviewResolvers),
		mcp.WithString("path",
			mcp.Required(),
			mcp.Description("Path to solution file, catalog name, or URL"),
		),
		mcp.WithObject("params",
			mcp.Description("Input parameters as key-value pairs for parameter-type resolvers (e.g., {\"env\": \"prod\", \"region\": \"us-east-1\"})"),
		),
		mcp.WithString("resolver",
			mcp.Description("Debug a single resolver by name. Returns detailed pipeline info (resolve, transform, validate phases) for just this resolver and its dependencies."),
		),
		mcp.WithBoolean("strict",
			mcp.Description("Report an error result when any resolver fails validation. The resolved values and diagnostics are still included. Default: false (validation failures are non-fatal)."),
		),
		mcp.WithString("output_dir",
			mcp.Description("Target directory for action output. Included for path preview purposes — resolvers always use CWD regardless of this setting."),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescSolutionAware),
		),
	)
	s.addTool(previewResolversTool, s.handlePreviewResolvers)

	// run_solution_tests
	runSolutionTestsTool := mcp.NewTool("run_solution_tests",
		mcp.WithDescription("Execute functional tests defined in a solution YAML file (spec.testing.cases) or in a tests/ directory. Returns structured test results with pass/fail status, duration, and assertion details. Snapshot tests that declare masks are reported with 'relaxed': true and a 'maskMatches' map of per-mask replacement counts (also aggregated as summary.relaxed), indicating snapshot fidelity was intentionally loosened for volatile regions. Closes the write → lint → test loop entirely within the AI session."),
		mcp.WithTitleAnnotation("Run Solution Tests"),
		mcp.WithToolIcons(toolIcons["testing"]),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithString("path",
			mcp.Required(),
			mcp.Description("Solution YAML file or directory containing solution files with tests, or a URL or catalog reference (name[@version])"),
		),
		mcp.WithString("filter",
			mcp.Description("Glob pattern to filter test names (e.g., 'render-*', 'validation-*')"),
		),
		mcp.WithString("tag",
			mcp.Description("Run only tests with this tag (e.g., 'smoke', 'validation')"),
		),
		mcp.WithBoolean("skip_builtins",
			mcp.Description("Skip built-in tests (lint, parse). Default: false"),
		),
		mcp.WithBoolean("verbose",
			mcp.Description("Include assertion details for ALL tests (not just failures). Useful for verifying why tests pass. Default: false"),
		),
		mcp.WithString("output_dir",
			mcp.Description("Target directory for action output during test execution. When set, actions resolve relative paths against this directory instead of CWD."),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescSolutionPathOnly),
		),
	)
	s.addTool(runSolutionTestsTool, s.handleRunSolutionTests)

	// get_run_command
	getRunCommandTool := mcp.NewTool("get_run_command",
		mcp.WithDescription("Get the exact CLI command to run a solution. Analyzes the solution to determine whether to use 'run solution' or 'run resolver', identifies required parameter-type resolvers, and returns the complete command alongside catalogCommand (for published catalog execution) and explicitActions (selective '--action <name>' commands for opt-in actions). Eliminates guesswork about which command form to use."),
		mcp.WithTitleAnnotation("Get Run Command"),
		mcp.WithToolIcons(toolIcons["action"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithString("path",
			mcp.Required(),
			mcp.Description("Path to solution file, catalog name, or URL"),
		),
		mcp.WithString("on_conflict",
			mcp.Description("Include --on-conflict flag in the generated command. Controls file write behavior when targets exist. Valid values: error, overwrite, skip, skip-unchanged, append."),
			enumOpt(onConflictEnumValues...),
		),
		mcp.WithBoolean("backup",
			mcp.Description("Include --backup flag in the generated command. Creates .bak backups before overwriting existing files."),
		),
		mcp.WithBoolean("show_execution",
			mcp.Description("Include --show-execution flag in the generated command. Adds __execution metadata (timing, phases, providers) to the output. Useful when debugging resolver performance or building execution-aware pipelines."),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescDefault),
		),
	)
	s.addTool(getRunCommandTool, s.handleGetRunCommand)

	// get_solution_usage
	getSolutionUsageTool := mcp.NewTool("get_solution_usage",
		mcp.WithDescription("Get the user-facing usage view for a solution: a synopsis, the user-supplied parameters (with types, defaults, and discovered allowed values), and each runnable action with the exact command to invoke it and its scoped parameters. Internal helper actions and internal parameters are omitted by default unless 'all' is true. Pass 'action' to drill into a single workflow action and its parameters. Accepts a local file path, catalog name, or URL."),
		mcp.WithTitleAnnotation("Get Solution Usage"),
		mcp.WithToolIcons(toolIcons["solution"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithString("path",
			mcp.Required(),
			mcp.Description("Path to solution file, catalog name, or URL"),
		),
		mcp.WithString("action",
			mcp.Description("Optional workflow action name or alias to scope parameters and usage output to a single action and its transitive dependencies"),
		),
		mcp.WithBoolean("all",
			mcp.Description("Include internal workflow actions and internal parameters (default: false)"),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescDefault),
		),
	)
	s.addTool(getSolutionUsageTool, s.handleGetSolutionUsage)
}

// handleListSolutions lists available solutions from the local catalog.
func (s *Server) handleListSolutions(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name := request.GetString("name", "")
	reqCtx, cancel := s.requestContext(ctx)
	defer cancel()

	localCatalog, err := catalog.NewLocalCatalog(s.logger)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("failed to initialize local catalog: %v", err),
			WithSuggestion("Check your catalog configuration with get_config"),
			WithRelatedTools("get_config", "catalog_list"),
		), nil
	}

	items, err := localCatalog.List(reqCtx, catalog.ArtifactKindSolution, name)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("failed to list solutions: %v", err),
			WithSuggestion("Check your catalog configuration with get_config"),
			WithRelatedTools("get_config", "catalog_list"),
		), nil
	}

	if len(items) == 0 {
		// If catalog has no solutions, try discovering from workspace roots
		workspaceFiles := s.discoverSolutionFiles(reqCtx)
		if len(workspaceFiles) > 0 {
			type discoveredSolution struct {
				Path   string `json:"path"`
				Source string `json:"source"`
			}
			discovered := make([]discoveredSolution, 0, len(workspaceFiles))
			for _, f := range workspaceFiles {
				discovered = append(discovered, discoveredSolution{
					Path:   f,
					Source: "workspace",
				})
			}
			return mcp.NewToolResultJSON(map[string]any{
				"solutions": discovered,
				"message":   "No solutions in catalog, but found solution files in workspace roots",
				"source":    "workspace_roots",
			})
		}

		return mcp.NewToolResultJSON(map[string]any{
			"solutions": []any{},
			"message":   "No solutions found in local catalog or workspace",
		})
	}

	return mcp.NewToolResultJSON(map[string]any{"solutions": items})
}

// handleInspectSolution gets full solution metadata.
func (s *Server) handleInspectSolution(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	path, err := request.RequireString("path")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("path"),
			WithSuggestion("Provide a solution file path, catalog name, or URL"),
		), nil
	}
	cwd := request.GetString("cwd", "")

	ctx, err := s.contextWithCwd(cwd)
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("cwd"),
			WithSuggestion("Provide a valid existing directory path"),
		), nil
	}

	sol, err := inspect.LoadSolution(ctx, path)
	if err != nil {
		return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
			WithField("path"),
			WithSuggestion("Check the file exists and contains valid YAML"),
			WithRelatedTools("lint_solution"),
		), nil
	}

	explanation := inspect.BuildSolutionExplanation(sol)

	result, err := mcp.NewToolResultJSON(explanation)
	if err != nil {
		return nil, err
	}
	result.Content = append(result.Content,
		mcp.NewResourceLink("solution://"+path, "Solution YAML", "Raw solution YAML content", "application/x-yaml"),
		mcp.NewResourceLink("solution://"+path+"/schema", "Input Schema", "Solution input schema", "application/schema+json"),
		mcp.NewResourceLink("solution://"+path+"/graph", "Dependency Graph", "Resolver dependency graph", "application/json"),
	)
	return result, nil
}

// handleRenderEffectiveSolution renders the effective (post-compose) solution
// document as deterministic YAML or JSON without executing resolvers.
func (s *Server) handleRenderEffectiveSolution(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	path, err := request.RequireString("path")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("path"),
			WithSuggestion("Provide a solution file path, catalog name, or URL"),
		), nil
	}
	cwd := request.GetString("cwd", "")
	section := request.GetString("section", string(effective.SectionAll))
	format := request.GetString("format", string(effective.FormatYAML))

	ctx, err := s.contextWithCwd(cwd)
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("cwd"),
			WithSuggestion("Provide a valid existing directory path"),
		), nil
	}

	sol, err := inspect.LoadSolution(ctx, path)
	if err != nil {
		return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
			WithField("path"),
			WithSuggestion("Check the file exists and contains valid YAML"),
			WithRelatedTools("lint_solution"),
		), nil
	}

	rendered, err := effective.Render(sol, effective.Options{
		Section: effective.Section(section),
		Format:  effective.Format(format),
	})
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, fmt.Sprintf("rendering effective solution: %v", err),
			WithField("section"),
			WithSuggestion("Use section=all, workflow, or resolvers; the solution must define the requested section"),
		), nil
	}

	return mcp.NewToolResultText(string(rendered)), nil
}

// handleLintSolution validates a solution file and returns structured findings.
func (s *Server) handleLintSolution(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	file, err := request.RequireString("file")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("file"),
			WithSuggestion("Provide the path to a solution YAML file"),
		), nil
	}
	severity := request.GetString("severity", "info")
	cwd := request.GetString("cwd", "")

	ctx, err := s.contextWithCwd(cwd)
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("cwd"),
			WithSuggestion("Provide a valid existing directory path"),
		), nil
	}

	// Lint must not prepare/execute the solution. Execution preparation
	// classifies providers and fetches plugins, which turns an undeclared
	// provider into a load error instead of a structured missing-provider
	// finding, and rejects disabled official dependencies before lint's
	// machine-independent rules run. Load leniently, then lint with the host
	// registry plus the official view.
	//
	// A URL, registry, or catalog reference is materialized with its bundle
	// into a temporary directory first, so file-based rules (test fixtures,
	// templates, child solutions) inspect the bundled files rather than the
	// server's working directory.
	lintPath := file
	router := load.NewRouterFromContext(ctx, *logger.FromContext(ctx), load.WithLenient())
	local, err := load.Local(ctx, router, file, load.DiscoveryRiskLow)
	var sol *solution.Solution
	if err == nil {
		defer func() { _ = local.Close() }()
		lintPath = local.Path
		sol, err = inspect.LoadSolution(ctx, lintPath, load.WithLenient())
	}
	if err != nil {
		errMsg := err.Error()

		// Detect cycle errors and provide actionable __self guidance
		if strings.Contains(errMsg, "cycle detected") {
			return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
				WithField("file"),
				WithSuggestion("Circular dependency detected in resolvers. "+
					"If a resolver's validate or transform phase references its own resolved value "+
					"(e.g., _.myResolver.statusCode), replace it with __self (e.g., __self.statusCode). "+
					"Using _.resolverName in validate/transform creates a self-referencing cycle. "+
					"__self is the correct way to reference the current resolver's value in transform and validate phases."),
				WithRelatedTools("render_solution", "lint_solution"),
			), nil
		}

		// Detect YAML unmarshal errors and provide structural guidance
		if strings.Contains(errMsg, "cannot unmarshal") {
			return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
				WithField("file"),
				WithSuggestion("YAML structure error. Each phase (resolve, transform, validate) must use the 'with' key "+
					"containing an array of provider entries. Example:\n"+
					"  validate:\n    with:\n      - provider: validation\n        inputs:\n          expression: \"__self.size() > 0\"\n"+
					"Do NOT use a bare array directly under the phase key."),
				WithRelatedTools("explain_kind", "get_solution_schema"),
			), nil
		}

		return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
			WithField("file"),
			WithSuggestion("Check the file exists and contains valid solution YAML"),
			WithRelatedTools("inspect_solution"),
		), nil
	}
	reg := s.registry
	if reg == nil {
		// The CLI supplies a builtin registry; an embedder that did not pass
		// one still needs builtins treated as host providers.
		if builtinReg, builtinErr := builtin.DefaultRegistry(ctx); builtinErr == nil {
			reg = builtinReg
		}
	}

	// Run linting
	lintOpts := []pkglint.Option{pkglint.WithOfficialFromContext(s.ctx)}
	if _, polErr := s.runtimeProviderPolicy(ctx); polErr == nil {
		lintOpts = append(lintOpts, pkglint.WithDescriptorCache(plugin.OfflineDescriptorConfig{
			Fetcher:         s.pluginFetcher,
			DescriptorCache: s.descriptorCache,
			CacheDir:        s.pluginCacheDir(),
			BinaryName:      s.name,
		}))
	}
	result := pkglint.SolutionWithContext(ctx, sol, lintPath, reg, lintOpts...)
	if local.Fetched() {
		// Report the reference the caller linted, not the removed temp copy.
		result.File = file
	}

	// Filter by severity
	if severity != "info" {
		result = pkglint.FilterBySeverity(result, severity)
	}

	return mcp.NewToolResultJSON(result)
}

// handleRenderSolution renders a solution's action graph, resolver graph, or action dependency graph.
func (s *Server) handleRenderSolution(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	path, err := request.RequireString("path")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("path"),
			WithSuggestion("Provide a solution file path, catalog name, or URL"),
		), nil
	}

	graphType := request.GetString("graph_type", "action")
	outputDir := request.GetString("output_dir", "")
	cwd := request.GetString("cwd", "")

	ctx, err := s.contextWithCwd(cwd)
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("cwd"),
			WithSuggestion("Provide a valid existing directory path"),
		), nil
	}

	// Parse params from arguments
	var params map[string]any
	args := request.GetArguments()
	if p, ok := args["params"]; ok && p != nil {
		if pm, ok := p.(map[string]any); ok {
			params = pm
		} else {
			return newStructuredError(ErrCodeInvalidInput, "'params' must be an object (key-value pairs)",
				WithField("params"),
				WithSuggestion("Provide params as a JSON object, e.g. {\"key\": \"value\"}"),
			), nil
		}
	}

	// Capture the caller's CWD for the action context.
	originalCwd, err := provider.GetWorkingDirectory(ctx)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("failed to get working directory: %v", err),
			WithSuggestion("This is an internal error — please report it"),
		), nil
	}

	// Load and prepare the solution
	pooled, ctx, err := s.preparePooled(ctx, path)
	if err != nil {
		errMsg := err.Error()

		// Detect cycle errors and provide actionable __self guidance
		if strings.Contains(errMsg, "cycle detected") {
			return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
				WithField("path"),
				WithSuggestion("Circular dependency detected in resolvers. "+
					"If a resolver's validate or transform phase references its own resolved value "+
					"(e.g., _.myResolver.statusCode), replace it with __self (e.g., __self.statusCode). "+
					"__self is the correct way to reference the current resolver's value in transform and validate phases."),
				WithRelatedTools("lint_solution", "inspect_solution"),
			), nil
		}

		// Detect YAML unmarshal errors and provide structural guidance
		if strings.Contains(errMsg, "cannot unmarshal") {
			return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
				WithField("path"),
				WithSuggestion("YAML structure error. Each phase (resolve, transform, validate) must use the 'with' key "+
					"containing an array of provider entries. Do NOT use a bare array directly under the phase key."),
				WithRelatedTools("explain_kind", "get_solution_schema"),
			), nil
		}

		return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
			WithField("path"),
			WithSuggestion("Check the file exists and contains valid solution YAML"),
			WithRelatedTools("lint_solution", "inspect_solution"),
		), nil
	}
	defer pooled.Release()

	// Inject placeholder CredentialResolver so render-only operations never touch
	// keyrings, mint live tokens, or invoke an embedder's real credential resolver.
	ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())

	// Separate action context resolves paths against the caller's CWD.
	actionCtx := provider.WithWorkingDirectory(ctx, originalCwd)
	if outputDir == "" {
		outputDir = execute.ActionExecutionConfigFromContext(actionCtx).OutputDir
	}
	if outputDir != "" {
		expandedDir, expandErr := execute.ResolveUserOutputDir(actionCtx, outputDir, true)
		if expandErr != nil {
			return newStructuredError(ErrCodeInvalidInput, expandErr.Error(),
				WithField("output_dir"),
				WithSuggestion("Provide a valid directory path for output_dir"),
			), nil
		}
		if expandedDir != "" {
			outputDir = expandedDir
			actionCtx = provider.WithOutputDirectory(actionCtx, expandedDir)
		}
	}

	sol := pooled.Staged.Solution
	reg := pooled.Registry

	// Auto-fallback: if the user requested the default "action" graph but the
	// solution has no workflow, automatically switch to the resolver graph
	// instead of returning an error. This is the most common mistake when an
	// AI agent calls render_solution on a resolver-only solution.
	if graphType == "action" && !sol.Spec.HasWorkflow() && sol.Spec.HasResolvers() {
		graphType = "resolver"
	}

	switch graphType {
	case "resolver":
		return s.renderResolverGraph(sol, reg)
	case "action-deps":
		return s.renderActionDepsGraph(ctx, actionCtx, sol, params, outputDir, reg)
	default:
		return s.renderActionGraph(ctx, actionCtx, sol, params, outputDir, reg)
	}
}

// renderResolverGraph builds and returns the resolver dependency graph.
func (s *Server) renderResolverGraph(sol *solution.Solution, reg providerLookup) (*mcp.CallToolResult, error) {
	if !sol.Spec.HasResolvers() {
		return newStructuredError(ErrCodeValidationError, "solution does not define any resolvers",
			WithSuggestion("Add resolvers to the solution spec.resolvers section"),
			WithRelatedTools("get_solution_schema", "scaffold_solution"),
		), nil
	}

	resolvers := sol.Spec.ResolversToSlice()

	var lookup resolver.DescriptorLookup
	if reg != nil {
		lookup = reg.DescriptorLookup()
	}

	graph, err := resolver.BuildGraph(resolvers, lookup)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("failed to build resolver graph: %v", err),
			WithSuggestion("Check resolver dependencies for cycles or missing references"),
			WithRelatedTools("lint_solution", "extract_resolver_refs"),
		), nil
	}

	// Also include ASCII diagram in the response for readability
	var asciiBuf bytes.Buffer
	if err := graph.RenderASCII(&asciiBuf); err == nil {
		graph.Diagrams = &resolver.GraphDiagrams{
			ASCII: asciiBuf.String(),
		}
		var mermaidBuf bytes.Buffer
		if err := graph.RenderMermaid(&mermaidBuf); err == nil {
			graph.Diagrams.Mermaid = mermaidBuf.String()
		}
	}

	return mcp.NewToolResultJSON(graph)
}

// renderActionGraph executes resolvers, builds, and renders the action graph.
func (s *Server) renderActionGraph(resolverCtx, actionCtx context.Context, sol *solution.Solution, params map[string]any, outputDir string, regs ...execute.ProviderLookup) (*mcp.CallToolResult, error) { //nolint:unparam // error is always nil per MCP pattern
	if !sol.Spec.HasWorkflow() {
		suggestion := "Add a spec.workflow section with actions to the solution"
		if sol.Spec.HasResolvers() {
			suggestion = "This solution only has resolvers and no workflow. Use graph_type='resolver' to render the resolver dependency graph, or add a spec.workflow section with actions"
		}
		return newStructuredError(ErrCodeValidationError, "solution does not define a workflow",
			WithSuggestion(suggestion),
			WithRelatedTools("get_solution_schema", "scaffold_solution"),
		), nil
	}

	// Execute resolvers to get data for action inputs
	previewResult, err := s.executeResolversWithContextForRender(resolverCtx, sol, params, regs...)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("resolver execution failed: %v", err),
			WithSuggestion("Check resolver configuration with preview_resolvers"),
			WithRelatedTools("preview_resolvers", "lint_solution"),
		), nil
	}
	resolverData := previewResult.Data
	if outputDir == "" && runmode.FromContext(actionCtx) != runmode.API && sol.Spec.Workflow.DefaultOutputDir != nil {
		resolvedOutDir, defErr := execute.EvaluateDefaultOutputDir(actionCtx, sol, sol.Spec.Workflow, resolverData, "", true, execute.SensitiveResolverNames(sol, previewResult.Context))
		if defErr != nil {
			return newStructuredError(ErrCodeInvalidInput, redact.FromContext(resolverCtx).RedactString(defErr.Error()),
				WithField("workflow.defaultOutputDir"),
				WithRelatedTools("lint_solution"),
			), nil
		}
		if resolvedOutDir != "" {
			outputDir = resolvedOutDir
			actionCtx = provider.WithOutputDirectory(actionCtx, resolvedOutDir)
		}
	}

	// Build the action graph and scrub sensitive/credential-backed materialized inputs
	graph, err := action.BuildGraph(actionCtx, sol.Spec.Workflow, resolverData, &action.BuildGraphOptions{
		Registry:      s.registry,
		Calls:         sol.Spec.Calls,
		PluginAliases: sol.PluginAliasMap(),
	})
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("failed to build action graph: %v", err),
			WithSuggestion("Check action dependencies and provider configurations"),
			WithRelatedTools("lint_solution"),
		), nil
	}
	action.RedactGraphInputs(graph, redact.FromContext(resolverCtx), execute.SensitiveResolverNames(sol, previewResult.Context))

	// Render as JSON
	renderOpts := &action.RenderOptions{
		Format:           "json",
		IncludeTimestamp: false,
		PrettyPrint:      true,
	}

	rendered, err := action.Render(graph, renderOpts)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("failed to render action graph: %v", err),
			WithSuggestion("This is an internal error — please report it"),
		), nil
	}

	// Embed sanitized resolver data alongside the graph for a complete picture
	sanitizedResolvers := execute.SanitizeResolverDataForResponse(sol, previewResult.Context, resolverData, redact.FromContext(resolverCtx))
	if len(sanitizedResolvers) > 0 || outputDir != "" {
		type actionGraphWithResolvers struct {
			Graph        json.RawMessage `json:"graph"`
			ResolverData map[string]any  `json:"resolverData,omitempty"`
			OutputDir    string          `json:"outputDir,omitempty"`
		}
		return mcp.NewToolResultJSON(actionGraphWithResolvers{
			Graph:        json.RawMessage(rendered),
			ResolverData: sanitizedResolvers,
			OutputDir:    outputDir,
		})
	}

	return mcp.NewToolResultText(string(rendered)), nil
}

// renderActionDepsGraph builds and returns the action dependency visualization.
func (s *Server) renderActionDepsGraph(resolverCtx, actionCtx context.Context, sol *solution.Solution, params map[string]any, outputDir string, regs ...execute.ProviderLookup) (*mcp.CallToolResult, error) {
	if !sol.Spec.HasWorkflow() {
		return newStructuredError(ErrCodeValidationError, "solution does not define a workflow",
			WithSuggestion("Add a spec.workflow section with actions to the solution"),
			WithRelatedTools("get_solution_schema", "scaffold_solution"),
		), nil
	}

	// Execute resolvers to get data for action inputs
	previewResult, err := s.executeResolversWithContextForRender(resolverCtx, sol, params, regs...)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("resolver execution failed: %v", err),
			WithSuggestion("Check resolver configuration with preview_resolvers"),
			WithRelatedTools("preview_resolvers", "lint_solution"),
		), nil
	}
	resolverData := previewResult.Data
	if outputDir == "" && runmode.FromContext(actionCtx) != runmode.API && sol.Spec.Workflow.DefaultOutputDir != nil {
		resolvedOutDir, defErr := execute.EvaluateDefaultOutputDir(actionCtx, sol, sol.Spec.Workflow, resolverData, "", true, execute.SensitiveResolverNames(sol, previewResult.Context))
		if defErr != nil {
			return newStructuredError(ErrCodeInvalidInput, redact.FromContext(resolverCtx).RedactString(defErr.Error()),
				WithField("workflow.defaultOutputDir"),
				WithRelatedTools("lint_solution"),
			), nil
		}
		if resolvedOutDir != "" {
			outputDir = resolvedOutDir
			actionCtx = provider.WithOutputDirectory(actionCtx, resolvedOutDir)
		}
	}

	// Build the action graph
	graph, err := action.BuildGraph(actionCtx, sol.Spec.Workflow, resolverData, &action.BuildGraphOptions{
		Registry:      s.registry,
		Calls:         sol.Spec.Calls,
		PluginAliases: sol.PluginAliasMap(),
	})
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("failed to build action graph: %v", err),
			WithSuggestion("Check action dependencies and provider configurations"),
			WithRelatedTools("lint_solution"),
		), nil
	}
	action.RedactGraphInputs(graph, redact.FromContext(resolverCtx), execute.SensitiveResolverNames(sol, previewResult.Context))

	// Build visualization
	viz := action.BuildVisualization(graph)

	// Build response with ASCII and Mermaid diagrams
	type vizResponse struct {
		*action.GraphVisualization
		Diagrams  map[string]string `json:"diagrams,omitempty"`
		OutputDir string            `json:"outputDir,omitempty"`
	}
	resp := vizResponse{GraphVisualization: viz, OutputDir: outputDir}

	var asciiBuf bytes.Buffer
	if err := viz.RenderASCII(&asciiBuf); err == nil {
		resp.Diagrams = map[string]string{
			"ascii": asciiBuf.String(),
		}
		var mermaidBuf bytes.Buffer
		if err := viz.RenderMermaid(&mermaidBuf); err == nil {
			resp.Diagrams["mermaid"] = mermaidBuf.String()
		}
	}

	return mcp.NewToolResultJSON(resp)
}

func (s *Server) executeResolversWithContextForRender(ctx context.Context, sol *solution.Solution, params map[string]any, regs ...execute.ProviderLookup) (*execute.ResolverExecutionResult, error) {
	var reg execute.ProviderLookup
	if len(regs) > 0 && regs[0] != nil {
		reg = regs[0]
	} else {
		reg = s.providerLookup()
	}
	if reg == nil {
		defaultReg, err := builtin.DefaultRegistry(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to create provider registry: %w", err)
		}
		reg = defaultReg
	}
	return execute.ResolversWithContextForPreview(ctx, sol, params, reg)
}

// handlePreviewResolvers executes a solution's resolver chain and returns each resolver's value.
func (s *Server) handlePreviewResolvers(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	path, err := request.RequireString("path")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("path"),
			WithSuggestion("Provide the path to a solution file"),
		), nil
	}

	outputDir := request.GetString("output_dir", "")
	cwd := request.GetString("cwd", "")

	ctx, err := s.contextWithCwd(cwd)
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("cwd"),
			WithSuggestion("Provide a valid existing directory path"),
		), nil
	}
	if reqCtx != nil {
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		if reqCtx.Err() != nil {
			cancel(context.Cause(reqCtx))
		} else {
			stop := context.AfterFunc(reqCtx, func() {
				cancel(context.Cause(reqCtx))
			})
			defer stop()
		}
		defer cancel(nil)
	}

	// Parse params
	var params map[string]any
	args := request.GetArguments()
	if p, ok := args["params"]; ok && p != nil {
		if pm, ok := p.(map[string]any); ok {
			params = pm
		} else {
			return newStructuredError(ErrCodeInvalidInput, "'params' must be an object (key-value pairs)",
				WithField("params"),
				WithSuggestion("Pass params as a JSON object, e.g. {\"key\": \"value\"}"),
			), nil
		}
	}

	// Load solution
	pooled, ctx, err := s.preparePooled(ctx, path)
	if err != nil {
		errMsg := err.Error()

		if strings.Contains(errMsg, "cycle detected") {
			return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
				WithField("path"),
				WithSuggestion("Circular dependency detected. In validate/transform phases, use __self instead of _.resolverName to reference the resolver's own value."),
				WithRelatedTools("lint_solution"),
			), nil
		}

		if strings.Contains(errMsg, "cannot unmarshal") {
			return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
				WithField("path"),
				WithSuggestion("YAML structure error. Each phase (resolve, transform, validate) must use the 'with' key containing an array. Do NOT use a bare array."),
				WithRelatedTools("explain_kind", "get_solution_schema"),
			), nil
		}

		return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
			WithField("path"),
			WithSuggestion("Check that the path points to a valid solution file"),
			WithRelatedTools("lint_solution"),
		), nil
	}
	defer pooled.Release()

	sol := pooled.Staged.Solution
	reg := pooled.Registry

	resolverFilter := request.GetString("resolver", "")
	strict := request.GetBool("strict", false)

	if !sol.Spec.HasResolvers() && resolverFilter == "" {
		return mcp.NewToolResultJSON(map[string]any{
			"resolvers": map[string]any{},
			"message":   "Solution does not define any resolvers",
		})
	}

	if resolverFilter != "" {
		if _, exists := sol.Spec.Resolvers[resolverFilter]; !exists {
			availableNames := make([]string, 0, len(sol.Spec.Resolvers))
			for name, r := range sol.Spec.Resolvers {
				if r != nil {
					availableNames = append(availableNames, name)
				}
			}
			sort.Strings(availableNames)
			return newStructuredError(ErrCodeInvalidInput,
				fmt.Sprintf("resolver %q not found. Available resolvers: %v", resolverFilter, availableNames),
				WithField("resolver"),
				WithSuggestion(fmt.Sprintf("Use one of the available resolver names: %v", availableNames)),
				WithRelatedTools("inspect_solution"),
			), nil
		}
	}

	resolverNames := make([]string, 0, len(sol.Spec.Resolvers))
	for name := range sol.Spec.Resolvers {
		resolverNames = append(resolverNames, name)
	}
	sort.Strings(resolverNames)
	for _, name := range resolverNames {
		if sol.Spec.Resolvers[name] == nil {
			return newStructuredError(ErrCodeLoadFailed,
				fmt.Sprintf("invalid resolver %q: resolver definition is null", name),
				WithField(fmt.Sprintf("resolvers.%s", name)),
				WithSuggestion("Resolver entries must be objects, not null. Define the resolver steps or remove this entry."),
				WithRelatedTools("lint_solution"),
			), nil
		}
	}

	cfg := execute.ResolverExecutionConfigFromContext(ctx)
	// Validation failures must not withhold resolved values: enable non-fatal
	// mode so resolver execution returns partial values plus diagnostics.
	cfg.NonFatalValidation = true

	allResolvers := sol.Spec.ResolversToSlice()
	activeResolvers := allResolvers
	var targetSet map[string]struct{}
	if resolverFilter != "" {
		subgraph := execute.FilterResolversWithDependencies(allResolvers, []string{resolverFilter}, reg.DescriptorLookup())
		cfg.Resolvers = subgraph
		activeResolvers = subgraph
		targetSet = make(map[string]struct{}, len(subgraph))
		for _, r := range subgraph {
			targetSet[r.Name] = struct{}{}
		}
	}

	// Elicit missing parameter values only for active resolvers without provided values or defaults.
	if params == nil {
		params = make(map[string]any)
	}
	ctx = execute.ApplySolutionCELCostLimit(ctx, sol)
	missingParamNames, missingDescriptions := inspect.MissingParameters(ctx, activeResolvers, params)
	if len(missingParamNames) > 0 {
		elicitCtx := reqCtx
		if elicitCtx == nil {
			elicitCtx = ctx
		}
		for k, v := range s.elicitMissingParams(elicitCtx, missingParamNames, missingDescriptions) {
			params[k] = v
		}
	}

	// Send progress notifications during execution
	progress := newProgressReporter(s, request)
	progress.setTotal(3)
	progress.report(ctx, 1, "Loading and validating solution")

	progress.report(ctx, 2, fmt.Sprintf("Executing %d resolvers", len(activeResolvers)))
	ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())
	result, err := execute.Resolvers(ctx, sol, params, reg, cfg)
	if err != nil {
		return buildResolverExecutionError(err, sol), nil
	}

	progress.report(ctx, 3, "Building response")

	// Build structured response with per-resolver details
	type resolverPhaseInfo struct {
		Provider string `json:"provider,omitempty"`
		Inputs   any    `json:"inputs,omitempty"`
	}

	type resolverPreview struct {
		Value        any                 `json:"value"`
		Type         string              `json:"type,omitempty"`
		Description  string              `json:"description,omitempty"`
		Status       string              `json:"status"`
		Provider     string              `json:"provider,omitempty"`
		OutputSchema any                 `json:"outputSchema,omitempty"`
		DependsOn    []string            `json:"dependsOn,omitempty"`
		Resolve      []resolverPhaseInfo `json:"resolve,omitempty"`
		Transform    []resolverPhaseInfo `json:"transform,omitempty"`
		Validate     []resolverPhaseInfo `json:"validate,omitempty"`
		When         string              `json:"when,omitempty"`
		SourcePos    *sourcepos.Position `json:"sourcePos,omitempty"`
	}

	previewCap := len(sol.Spec.Resolvers)
	if targetSet != nil {
		previewCap = len(targetSet)
	}
	resolvers := make(map[string]resolverPreview, previewCap)
	for name, rslvr := range sol.Spec.Resolvers {
		// Note: nil resolvers are caught earlier before execution with a
		// structured error, so we can safely skip them here.
		if rslvr == nil {
			continue
		}
		if targetSet != nil {
			if _, ok := targetSet[name]; !ok {
				continue
			}
		}

		preview := resolverPreview{
			Description: rslvr.Description,
			Type:        string(rslvr.Type),
		}

		// Enrich with source position if available
		if sm := sol.SourceMap(); sm != nil {
			if pos, ok := sm.Get("spec.resolvers." + name); ok {
				preview.SourcePos = &pos
			}
		}

		// Get the primary provider name
		if rslvr.Resolve != nil && len(rslvr.Resolve.With) > 0 {
			preview.Provider = rslvr.Resolve.With[0].Provider
		}

		// Determine output schema: last transform provider's transform schema,
		// or first resolve provider's from schema if no transforms exist.
		{
			var outputProviderName string
			var outputCap provider.Capability
			if rslvr.Transform != nil && len(rslvr.Transform.With) > 0 {
				last := rslvr.Transform.With[len(rslvr.Transform.With)-1]
				outputProviderName = last.Provider
				outputCap = provider.CapabilityTransform
			} else if rslvr.Resolve != nil && len(rslvr.Resolve.With) > 0 {
				outputProviderName = rslvr.Resolve.With[0].Provider
				outputCap = provider.CapabilityFrom
			}
			if outputProviderName != "" && reg != nil {
				if p, ok := reg.Get(outputProviderName); ok {
					desc := p.Descriptor()
					if schema, ok := desc.OutputSchemas[outputCap]; ok {
						preview.OutputSchema = provdetail.BuildSchemaOutput(schema)
					}
				}
			}
		}

		// Add pipeline details for single-resolver debugging
		if resolverFilter != "" {
			preview.DependsOn = rslvr.DependsOn
			if rslvr.When != nil && rslvr.When.Expr != nil {
				preview.When = string(*rslvr.When.Expr)
			}
			if rslvr.Resolve != nil {
				for _, step := range rslvr.Resolve.With {
					preview.Resolve = append(preview.Resolve, resolverPhaseInfo{
						Provider: step.Provider,
						Inputs:   step.Inputs,
					})
				}
			}
			if rslvr.Transform != nil {
				for _, step := range rslvr.Transform.With {
					preview.Transform = append(preview.Transform, resolverPhaseInfo{
						Provider: step.Provider,
						Inputs:   step.Inputs,
					})
				}
			}
			if rslvr.Validate != nil {
				for _, step := range rslvr.Validate.With {
					preview.Validate = append(preview.Validate, resolverPhaseInfo{
						Provider: step.Provider,
						Inputs:   step.Inputs,
					})
				}
			}
		}

		previewTracker := redact.FromContext(ctx)
		if res, ok := result.Context.GetResult(name); ok {
			switch {
			case rslvr.Sensitive || res.CredentialBacked:
				preview.Value = redact.RedactedPlaceholder
			case previewTracker != nil:
				preview.Value = previewTracker.RedactAny(res.Value)
			default:
				preview.Value = res.Value
			}
			switch res.Status {
			case resolver.ExecutionStatusSuccess:
				preview.Status = "resolved"
			case resolver.ExecutionStatusFailed:
				preview.Status = "failed"
			case resolver.ExecutionStatusSkipped:
				preview.Status = "skipped"
			default:
				preview.Status = "unresolved"
			}
		} else if val, ok := result.Data[name]; ok {
			switch {
			case rslvr.Sensitive:
				preview.Value = redact.RedactedPlaceholder
			case previewTracker != nil:
				preview.Value = previewTracker.RedactAny(val)
			default:
				preview.Value = val
			}
			preview.Status = "resolved"
		} else {
			preview.Status = "unresolved"
		}

		resolvers[name] = preview
	}

	totalCount := len(sol.Spec.Resolvers)
	resolvedCount := len(result.Data)
	if targetSet != nil {
		totalCount = len(targetSet)
		resolvedCount = 0
		for name := range targetSet {
			if _, ok := result.Data[name]; ok {
				resolvedCount++
			}
		}
	}

	response := map[string]any{
		"resolvers": resolvers,
		"total":     totalCount,
		"resolved":  resolvedCount,
	}
	if resolverFilter != "" {
		response["filter"] = resolverFilter
	}
	if outputDir != "" {
		response["outputDir"] = outputDir
	}
	// Include __plan topology: phase, dependsOn, dependencyCount for each resolver.
	// This lets AI agents understand execution order without re-parsing the YAML.
	if planRaw, ok := result.Context.Get(celexp.VarPlan); ok {
		response["plan"] = planRaw
	}

	// Surface non-fatal diagnostics so agents can troubleshoot while still
	// seeing the resolved values. This covers both validation-only failures and
	// resolve/transform failures -- in every case the successfully-resolved
	// values remain in the response. When strict is requested, report the
	// result as an error (values remain included for context).
	diags := execute.DiagnosticsFromError(result.Diagnostics)
	if len(diags) > 0 {
		response["diagnostics"] = diags
		response["valid"] = false
		if strict {
			result2, jsonErr := mcp.NewToolResultJSON(response)
			if jsonErr != nil {
				return nil, jsonErr
			}
			result2.IsError = true
			result2.Content = append(result2.Content,
				mcp.NewResourceLink("solution://"+path, "Solution YAML", "Raw solution YAML content", "application/x-yaml"),
				mcp.NewResourceLink("solution://"+path+"/graph", "Dependency Graph", "Resolver dependency graph", "application/json"),
			)
			return result2, nil
		}
	} else {
		response["valid"] = true
	}

	result2, err := mcp.NewToolResultJSON(response)
	if err != nil {
		return nil, err
	}
	result2.Content = append(result2.Content,
		mcp.NewResourceLink("solution://"+path, "Solution YAML", "Raw solution YAML content", "application/x-yaml"),
		mcp.NewResourceLink("solution://"+path+"/graph", "Dependency Graph", "Resolver dependency graph", "application/json"),
	)
	return result2, nil
}

// handleRunSolutionTests executes functional tests for a solution.
func (s *Server) handleRunSolutionTests(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	path, err := request.RequireString("path")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("path"),
			WithSuggestion("Provide the path to a solution or directory containing solutions"),
		), nil
	}

	filter := request.GetString("filter", "")
	tag := request.GetString("tag", "")
	outputDir := request.GetString("output_dir", "")
	cwd := request.GetString("cwd", "")
	skipBuiltins := false
	if sb, ok := request.GetArguments()["skip_builtins"]; ok {
		if b, ok := sb.(bool); ok {
			skipBuiltins = b
		}
	}

	ctx, cwdErr := s.contextWithCwd(cwd)
	if cwdErr != nil {
		return newStructuredError(ErrCodeInvalidInput, cwdErr.Error(),
			WithField("cwd"),
			WithSuggestion("Provide a valid existing directory path"),
		), nil
	}

	// Resolve a local path against the working directory, or fetch a
	// URL, registry, or catalog reference.
	local, errResult := localSolution(ctx, path)
	if errResult != nil {
		return errResult, nil
	}
	defer func() { _ = local.Close() }()

	// Discover solutions with tests
	solutions, err := soltesting.DiscoverSolutions(local.Path)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("test discovery failed: %v", err),
			WithField("path"),
			WithSuggestion("Ensure the path contains valid solutions with test configurations"),
		), nil
	}

	if len(solutions) == 0 {
		return mcp.NewToolResultJSON(map[string]any{
			"results": []any{},
			"summary": map[string]any{
				"total":   0,
				"message": "No solutions with tests found",
			},
		})
	}

	// Apply skip builtins
	if skipBuiltins {
		for i := range solutions {
			if solutions[i].Config == nil {
				solutions[i].Config = &soltesting.TestConfig{}
			}
			solutions[i].Config.SkipBuiltins = soltesting.SkipBuiltinsValue{All: true}
		}
	}

	// Resolve binary path for subprocess execution
	binaryPath, err := os.Executable()
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("failed to resolve executable path: %v", err),
			WithSuggestion("Ensure the scafctl binary is accessible"),
		), nil
	}

	// Build runner
	// TODO: drop IOStreams (pre-existing since #88). Runner never reads it --
	// each test captures its output in a buffer -- so os.Stdout here does not
	// reach the stdio MCP stream today, but it would if Runner started using it.
	runner := &soltesting.Runner{
		BinaryPath:    binaryPath,
		BinaryName:    s.name,
		CommandPrefix: settings.CommandPrefixFromContext(ctx),
		Concurrency:   1, // Sequential for MCP to keep output clean
		FailFast:      false,
		TestTimeout:   30 * time.Second,
		IOStreams:     &terminal.IOStreams{Out: os.Stdout, ErrOut: os.Stderr},
	}

	// Apply filters
	if filter != "" {
		runner.Filter.NamePatterns = []string{filter}
	}
	if tag != "" {
		runner.Filter.Tags = []string{tag}
	}

	// Send progress notifications during test execution
	progress := newProgressReporter(s, request)
	progress.setTotal(float64(len(solutions) + 2))
	progress.report(ctx, 1, fmt.Sprintf("Discovered %d solution(s) with tests", len(solutions)))

	// Execute tests
	if activeCfg := s.activeProviderConfig(ctx); activeCfg != nil {
		ctx = config.WithConfig(ctx, activeCfg)
	}
	start := time.Now()
	progress.report(ctx, 2, "Running tests...")
	results, err := runner.Run(ctx, solutions)
	elapsed := time.Since(start)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("test execution failed: %v", err),
			WithSuggestion("Review test configurations and solution definitions"),
			WithRelatedTools("lint_solution", "inspect_solution"),
		), nil
	}
	progress.report(ctx, float64(len(solutions)+2), fmt.Sprintf("Tests complete (%s)", elapsed.String()))

	// Build structured response
	summary := soltesting.Summarize(results)
	summary.WallDuration = elapsed

	items := buildTestResultItems(results, request.GetBool("verbose", false))

	response := map[string]any{
		"results": items,
		"summary": map[string]any{
			"total":    summary.Total,
			"passed":   summary.Passed,
			"failed":   summary.Failed,
			"errors":   summary.Errors,
			"skipped":  summary.Skipped,
			"relaxed":  summary.Relaxed,
			"duration": summary.ElapsedDuration().String(),
		},
	}
	if outputDir != "" {
		response["outputDir"] = outputDir
	}

	return mcp.NewToolResultJSON(response)
}

// testResultItem is the JSON shape for a single functional test result in the
// run_solution_tests response.
type testResultItem struct {
	Solution    string                       `json:"solution"`
	Test        string                       `json:"test"`
	Status      string                       `json:"status"`
	Duration    string                       `json:"duration"`
	Message     string                       `json:"message,omitempty"`
	Assertions  []soltesting.AssertionResult `json:"assertions,omitempty"`
	Relaxed     bool                         `json:"relaxed,omitempty"`
	MaskMatches map[string]int               `json:"maskMatches,omitempty"`
}

// buildTestResultItems maps runner results to the run_solution_tests JSON
// items. Assertions are included for failed tests always, or for every test
// when verbose. Relaxed snapshot fidelity and per-mask replacement counts are
// surfaced so callers can see where exact comparison was loosened.
func buildTestResultItems(results []soltesting.TestResult, verbose bool) []testResultItem {
	items := make([]testResultItem, 0, len(results))
	for _, r := range results {
		item := testResultItem{
			Solution: r.Solution,
			Test:     r.Test,
			Status:   string(r.Status),
			Duration: r.Duration.String(),
			Message:  r.Message,
		}
		if len(r.Assertions) > 0 && (verbose || r.Status == soltesting.StatusFail) {
			item.Assertions = r.Assertions
		}
		if r.Relaxed {
			item.Relaxed = true
			item.MaskMatches = r.MaskMatches
		}
		items = append(items, item)
	}
	return items
}

// handleGetRunCommand analyzes a solution and returns the exact CLI command to run it.
func (s *Server) handleGetRunCommand(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	path, err := request.RequireString("path")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("path"),
			WithSuggestion("Provide the path to a solution file"),
		), nil
	}
	cwd := request.GetString("cwd", "")

	ctx, err := s.contextWithCwd(cwd)
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("cwd"),
			WithSuggestion("Provide a valid existing directory path"),
		), nil
	}

	sol, err := inspect.LoadSolution(ctx, path)
	if err != nil {
		return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
			WithField("path"),
			WithSuggestion("Check that the path points to a valid solution file"),
			WithRelatedTools("lint_solution"),
		), nil
	}

	cmdInfo, err := inspect.BuildRunCommand(sol, path, settings.InvocationPrefixFromContext(ctx))
	if err != nil {
		return mcp.NewToolResultJSON(map[string]any{
			"error":       err.Error(),
			"explanation": "Nothing to run — the solution needs either resolvers or a workflow section",
		})
	}

	// Append conflict strategy flags to the command if requested.
	// These flags only apply to 'run solution', not 'run resolver'.
	var extraFlags string
	onConflict := request.GetString("on_conflict", "")
	backup := request.GetBool("backup", false)
	if onConflict != "" {
		if !fileprovider.ConflictStrategy(onConflict).IsValid() {
			return newStructuredError(ErrCodeInvalidInput, fmt.Sprintf("invalid on_conflict value: %q", onConflict),
				WithField("on_conflict"),
				WithSuggestion("Use one of: error, overwrite, skip, skip-unchanged, append"),
			), nil
		}
		if cmdInfo.HasWorkflow {
			extraFlags += " --on-conflict " + onConflict
		} else {
			// The --on-conflict flag is not supported by 'run resolver'.
			// Return a structured error so the caller knows the flag was ignored.
			return newStructuredError(ErrCodeInvalidInput,
				fmt.Sprintf("--on-conflict is not supported by %q; it only applies to 'run solution' (solutions with a workflow)", cmdInfo.Subcommand),
				WithField("on_conflict"),
				WithSuggestion("Remove on_conflict, or use a solution that has a workflow with file provider actions."),
			), nil
		}
	}
	if backup {
		if cmdInfo.HasWorkflow {
			extraFlags += " --backup"
		} else {
			return newStructuredError(ErrCodeInvalidInput,
				fmt.Sprintf("--backup is not supported by %q; it only applies to 'run solution' (solutions with a workflow)", cmdInfo.Subcommand),
				WithField("backup"),
				WithSuggestion("Remove backup, or use a solution that has a workflow with file provider actions."),
			), nil
		}
	}
	if request.GetBool("show_execution", false) {
		extraFlags += " --show-execution"
	}
	if extraFlags != "" {
		cmdInfo.Command += extraFlags
		if cmdInfo.CatalogCommand != "" {
			cmdInfo.CatalogCommand += extraFlags
		}
		for i := range cmdInfo.ExplicitActions {
			cmdInfo.ExplicitActions[i].Command += extraFlags
		}
	}

	// Build result with content annotations.
	// The command is primarily for the assistant, the explanation is for both.
	assistantPriority := 1.0
	userPriority := 0.8
	resp := map[string]any{
		"command":      cmdInfo.Command,
		"subcommand":   cmdInfo.Subcommand,
		"explanation":  cmdInfo.Explanation,
		"parameters":   cmdInfo.Parameters,
		"hasWorkflow":  cmdInfo.HasWorkflow,
		"hasResolvers": cmdInfo.HasResolvers,
	}
	if cmdInfo.CatalogCommand != "" {
		resp["catalogCommand"] = cmdInfo.CatalogCommand
	}
	if len(cmdInfo.ExplicitActions) > 0 {
		resp["explicitActions"] = cmdInfo.ExplicitActions
	}
	result, err := mcp.NewToolResultJSON(resp)
	if err != nil {
		return nil, err
	}

	// Add annotated text content: command for assistant, explanation for user
	result.Content = append(result.Content,
		mcp.TextContent{
			Annotated: mcp.Annotated{
				Annotations: &mcp.Annotations{
					Audience: []mcp.Role{mcp.RoleAssistant},
					Priority: &assistantPriority,
				},
			},
			Type: "text",
			Text: fmt.Sprintf("Run command: %s", cmdInfo.Command),
		},
		mcp.TextContent{
			Annotated: mcp.Annotated{
				Annotations: &mcp.Annotations{
					Audience: []mcp.Role{mcp.RoleUser},
					Priority: &userPriority,
				},
			},
			Type: "text",
			Text: fmt.Sprintf("Explanation: %s", cmdInfo.Explanation),
		},
	)

	return result, nil
}

// handleGetSolutionUsage returns the user-facing usage view for a solution.
func (s *Server) handleGetSolutionUsage(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	path, err := request.RequireString("path")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("path"),
			WithSuggestion("Provide a path to a solution file, catalog name, or URL"),
		), nil
	}
	cwd := request.GetString("cwd", "")

	ctx, cancel, err := s.requestContextWithCwd(reqCtx, cwd)
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("cwd"),
			WithSuggestion("Provide a valid existing directory path"),
		), nil
	}
	defer cancel()

	sol, err := inspect.LoadSolution(ctx, path)
	if err != nil {
		return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
			WithField("path"),
			WithSuggestion("Check that the path points to a valid solution file"),
			WithRelatedTools("lint_solution"),
		), nil
	}

	actionName := request.GetString("action", "")
	includeAll := request.GetBool("all", false)

	var opts []inspect.RunCommandOption
	if reg := s.providerLookup(); reg != nil {
		opts = append(opts, inspect.WithDescriptorLookup(reg.DescriptorLookup()))
	}
	if actionName != "" {
		opts = append(opts, inspect.WithAction(actionName))
	}
	if includeAll {
		opts = append(opts, inspect.WithIncludeInternal(true))
	}

	usage, err := inspect.BuildUsage(ctx, sol, path, settings.InvocationPrefixFromContext(ctx), opts...)
	if err != nil {
		field := "path"
		suggestion := "The solution needs either resolvers or a workflow section to have a usage view"
		if actionName != "" && (sol.Spec.HasResolvers() || sol.Spec.HasWorkflow()) {
			field = "action"
			suggestion = "Use get_solution_usage without 'action' or inspect_solution to list available workflow actions"
		}
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField(field),
			WithSuggestion(suggestion),
			WithRelatedTools("inspect_solution"),
		), nil
	}

	return mcp.NewToolResultJSON(usage)
}

// buildResolverExecutionError converts resolver execution errors into rich structured
// error responses with typed diagnostics and actionable suggestions.
func buildResolverExecutionError(err error, sol *solution.Solution) *mcp.CallToolResult {
	diag := inspect.DiagnoseExecutionError(err, sol)

	opts := make([]ErrorOption, 0, len(diag.Suggestions))
	opts = append(opts, WithRelatedTools("lint_solution", "inspect_solution"))
	for _, s := range diag.Suggestions {
		opts = append(opts, WithSuggestion(s))
	}

	return newStructuredError(ErrCodeExecFailed,
		fmt.Sprintf("resolver execution failed: %s", diag.Details),
		opts...,
	)
}
