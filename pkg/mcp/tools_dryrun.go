// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// registerDryRunTools registers dry-run related MCP tools.
func (s *Server) registerDryRunTools() {
	dryRunTool := mcp.NewTool("dry_run_solution",
		mcp.WithDescription("Perform a WhatIf dry-run of a solution: resolves required resolvers normally (they are side-effect-free), then builds the action graph and generates provider-specific WhatIf messages describing what each action WOULD do with the real resolver data. Returns the structured WhatIf report with action plan, phases, and any warnings."),
		mcp.WithTitleAnnotation("Dry-Run Solution"),
		mcp.WithToolIcons(toolIcons["dryrun"]),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithRawOutputSchema(outputSchemaDryRun),
		mcp.WithString("path",
			mcp.Required(),
			mcp.Description("Path to solution file, catalog name, or URL"),
		),
		mcp.WithObject("params",
			mcp.Description("Input parameters as key-value pairs for parameter-type resolvers"),
		),
		mcp.WithArray("actions",
			mcp.WithStringItems(),
			mcp.Description("Specific action names (or aliases) to dry-run (default: all non-explicit actions in workflow.actions). Transitive dependencies of named actions and finally actions are automatically included."),
		),
		mcp.WithObject("resolver_overrides",
			mcp.Description("Override specific resolver values instead of using the real resolved output. Keys are resolver names, values are the override values. Useful for testing action behavior with specific resolver outputs. Example: {\"api_url\": \"https://staging.example.com\", \"config\": {\"env\": \"test\"}}"),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescSolutionAware),
		),
		mcp.WithString("on_conflict",
			mcp.Description("Default conflict strategy for file write actions. Controls what happens when a target file already exists. Valid values: error (fail if exists), overwrite (always replace), skip (never write if exists), skip-unchanged (overwrite only when content differs, default), append (add to end of file)."),
			enumOpt(onConflictEnumValues...),
		),
		mcp.WithBoolean("backup",
			mcp.Description("Create .bak backup files before overwriting existing files. Only applies to file provider write/write-tree actions that modify existing files."),
		),
		mcp.WithBoolean("verbose",
			mcp.Description("Include materialized inputs in the report for each action. Useful for debugging what values were resolved for each provider input."),
		),
	)
	s.addTool(dryRunTool, s.handleDryRunSolution)
}

// handleDryRunSolution performs a full dry-run of a solution using the shared dryrun package.
func (s *Server) handleDryRunSolution(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	path, err := request.RequireString("path")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("path"),
			WithSuggestion("Provide the path to a solution file, catalog name, or URL"),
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

	// Parse conflict strategy and backup options.
	onConflict := request.GetString("on_conflict", "")
	if onConflict != "" {
		if !fileprovider.ConflictStrategy(onConflict).IsValid() {
			return newStructuredError(ErrCodeInvalidInput, fmt.Sprintf("invalid on_conflict value %q (valid: error, overwrite, skip, skip-unchanged, append)", onConflict),
				WithField("on_conflict"),
				WithSuggestion("Use one of: error, overwrite, skip, skip-unchanged, append"),
			), nil
		}
		ctx = provider.WithConflictStrategy(ctx, onConflict)
	}
	if backup := request.GetBool("backup", false); backup {
		ctx = provider.WithBackup(ctx, true)
	}

	// Parse params, resolver overrides, and optional target actions.
	var params map[string]any
	var resolverOverrides map[string]any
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
	if m, ok := args["resolver_overrides"]; ok && m != nil {
		if mm, ok := m.(map[string]any); ok {
			resolverOverrides = mm
		} else {
			return newStructuredError(ErrCodeInvalidInput, "'resolver_overrides' must be an object mapping resolver names to override values",
				WithField("resolver_overrides"),
				WithSuggestion("Provide resolver_overrides as {\"resolver_name\": <value>}"),
			), nil
		}
	}
	targetActions, actionArgErr := parseActionTargets(args)
	if actionArgErr != nil {
		return actionArgErr, nil
	}

	// Capture caller's CWD before preparation may os.Chdir to a bundle temp dir.
	originalCwd, err := provider.GetWorkingDirectory(ctx)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("failed to get working directory: %v", err),
			WithSuggestion("This is an internal error -- please report it"),
		), nil
	}

	// Load solution.
	prepResult, err := s.prepareSolution(ctx, path)
	if err != nil {
		msg := fmt.Sprintf("loading solution: %v", err)
		if authRes, ok := s.authRequiredToolError(msg, err, ""); ok {
			return authRes, nil
		}
		return newStructuredError(ErrCodeLoadFailed, msg,
			WithField("path"),
			WithSuggestion("Check the file exists and contains valid solution YAML"),
			WithRelatedTools("lint_solution", "inspect_solution"),
		), nil
	}
	if prepResult.Cleanup != nil {
		defer prepResult.Cleanup()
	}
	if prepResult.ProviderCtx != nil {
		ctx = prepResult.ProviderCtx(ctx)
	}

	// Anchor solution-relative reads (relativeTo: solution, directory, hcl) to
	// the solution file's directory instead of the MCP server's CWD.
	ctx = withSolutionDir(ctx, prepResult.SolutionDir)

	// If bundle extraction changed the process CWD, pin the resolver context
	// to the bundle dir so file reads resolve within the extracted bundle,
	// not against any caller-provided cwd override.
	if bundleCwd, cwdErr := os.Getwd(); cwdErr == nil && bundleCwd != originalCwd {
		ctx = provider.WithWorkingDirectory(ctx, bundleCwd)
	}

	// Inject placeholder CredentialResolver so dry-run never touches keyrings or mints live tokens.
	ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())

	// Separate action context resolves paths against the caller's CWD.
	actionCtx := provider.WithWorkingDirectory(ctx, originalCwd)

	sol := prepResult.Solution
	reg := prepResult.Registry
	if reg == nil {
		reg, err = builtin.DefaultRegistry(s.ctx)
		if err != nil {
			return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("failed to create provider registry: %v", err),
				WithSuggestion("This is an internal error -- please report it"),
			), nil
		}
	}

	// Validate and filter workflow actions before resolver execution so invalid
	// targets fail fast, bare invocations exclude opt-in explicit actions, and
	// targeted runs scope resolver execution to the selected action subgraph.
	if len(targetActions) > 0 && !sol.Spec.HasWorkflow() {
		return newStructuredError(ErrCodeInvalidInput, "solution has no workflow actions defined",
			WithField("actions"),
			WithSuggestion("Remove 'actions' or add spec.workflow.actions to the solution"),
			WithRelatedTools("inspect_solution", "preview_resolvers"),
		), nil
	}

	var filteredWorkflow *action.Workflow
	if sol.Spec.HasWorkflow() {
		var filterErr error
		filteredWorkflow, filterErr = action.FilterWorkflowActions(sol.Spec.Workflow, targetActions)
		if filterErr != nil {
			return newStructuredError(ErrCodeInvalidInput, filterErr.Error(),
				WithField("actions"),
				WithSuggestion("Use inspect_solution to list valid workflow action names"),
				WithRelatedTools("inspect_solution", "get_solution_usage"),
			), nil
		}
	}

	// Send progress notifications during dry-run.
	progress := newProgressReporter(s, request)
	progress.setTotal(3)
	progress.report(ctx, 1, "Loaded solution, executing resolvers")

	// Execute resolvers normally -- resolver providers are side-effect-free,
	// so we get real data for WhatIf message generation.
	var (
		resolverData    map[string]any
		resolverExecCtx *resolver.Context
	)
	if sol.Spec.HasResolvers() {
		cfg := execute.ResolverExecutionConfigFromContext(ctx)
		if len(targetActions) > 0 && filteredWorkflow != nil {
			var lookup resolver.DescriptorLookup
			if reg != nil {
				lookup = reg.DescriptorLookup()
			}
			skipOpt := execute.WithSkipValidationDeps(cfg.SkipValidation || cfg.SkipTransform)
			cfg.Resolvers = execute.ResolversForWorkflow(sol, filteredWorkflow, nil, lookup, skipOpt)
		}

		result, err := execute.Resolvers(ctx, sol, params, reg, cfg)
		if err != nil {
			if ctx.Err() == nil {
				var resExecErr *execute.ResolverExecutionError
				if errors.As(err, &resExecErr) && resExecErr.PartialResult != nil {
					resolverData = resExecErr.PartialResult.Data
					resolverExecCtx = resExecErr.PartialResult.Context
				} else if result != nil {
					resolverData = result.Data
					resolverExecCtx = result.Context
				}
				if resolverData == nil {
					resolverData = make(map[string]any)
				}
			}
		} else if result != nil {
			resolverData = result.Data
			resolverExecCtx = result.Context
		}
	}

	if ctx.Err() != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("dry-run canceled: %v", ctx.Err()),
			WithSuggestion("Retry dry_run_solution if the cancellation was unintentional"),
		), nil
	}

	// Apply resolver overrides -- these take precedence over real resolved values.
	if len(resolverOverrides) > 0 {
		if resolverData == nil {
			resolverData = make(map[string]any)
		}
		for name, val := range resolverOverrides {
			resolverData[name] = val
		}
	}

	progress.report(ctx, 2, "Building action graph and generating WhatIf report")

	// Generate structured report. When graph construction emits warnings in the
	// presence of sensitive or credential-backed resolvers, replace raw warning
	// diagnostics with a redacted summary so short or numeric secrets cannot
	// surface in warning text.
	verbose := request.GetBool("verbose", false)
	report, err := dryrun.Generate(actionCtx, sol, dryrun.Options{
		Registry:        reg,
		ResolverData:    resolverData,
		ResolverContext: resolverExecCtx,
		Verbose:         verbose,
		Workflow:        filteredWorkflow,
		Cwd:             originalCwd,
	})
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("dry-run failed: %v", err),
			WithSuggestion("Check the solution configuration and try lint_solution first"),
			WithRelatedTools("lint_solution", "inspect_solution"),
		), nil
	}
	if ctx.Err() != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("dry-run canceled: %v", ctx.Err()),
			WithSuggestion("Retry dry_run_solution if the cancellation was unintentional"),
		), nil
	}
	if len(report.Warnings) > 0 && len(execute.SensitiveResolverNames(sol, resolverExecCtx)) > 0 {
		report.Warnings = []string{"action graph build failed: [REDACTED]"}
	} else if tr := redact.FromContext(ctx); tr != nil && len(report.Warnings) > 0 {
		for i, w := range report.Warnings {
			report.Warnings[i] = tr.RedactString(w)
		}
	}

	if len(targetActions) == 0 && sol.Spec.HasWorkflow() && filteredWorkflow != nil &&
		len(sol.Spec.Workflow.Actions) > 0 && len(filteredWorkflow.Actions) == 0 {
		explicitNames := make([]string, 0, len(sol.Spec.Workflow.Actions))
		for name, act := range sol.Spec.Workflow.Actions {
			if act != nil && act.Explicit {
				explicitNames = append(explicitNames, name)
			}
		}
		sort.Strings(explicitNames)
		example := "<name>"
		if len(explicitNames) > 0 {
			example = explicitNames[0]
		}
		report.Warnings = append(report.Warnings, fmt.Sprintf(
			"all workflow actions are opt-in (explicit: true: %v); pass actions: [%q] to dry-run specific explicit actions",
			explicitNames, example,
		))
	}

	progress.report(ctx, 3, "Dry-run complete")

	return mcp.NewToolResultJSON(report)
}
