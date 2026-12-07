// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
)

// registerRunTools registers solution execution MCP tools.
func (s *Server) registerRunTools() {
	runSolutionTool := mcp.NewTool("run_solution",
		mcp.WithDescription(fmt.Sprintf(
			"Execute a solution end-to-end: resolves all inputs, then runs the action workflow. "+
				"This is the MCP equivalent of '%s run solution <path>'. "+
				"Solutions are loaded from file paths, catalog names, or URLs. "+
				"Use 'catalog_search' or 'catalog_list_solutions' to discover solutions, "+
				"then 'inspect_solution' to see required parameters before running. "+
				"Use 'dry_run_solution' first to preview what will happen without making changes.", s.name,
		)),
		mcp.WithTitleAnnotation("Run Solution"),
		mcp.WithToolIcons(toolIcons["action"]),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(true),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithString("path",
			mcp.Required(),
			mcp.Description("Path to solution file, catalog name (e.g. 'hello-world'), or URL"),
		),
		mcp.WithObject("params",
			mcp.Description("Input parameters as key-value pairs for parameter-type resolvers. Use 'inspect_solution' to see which parameters are available."),
		),
		mcp.WithArray("actions",
			mcp.Description("Optional list of workflow action names (or aliases) to execute selectively, along with their transitive dependsOn dependencies and finally actions. Equivalent to repeating '--action <name>' on the CLI. When omitted, all default (non-explicit) workflow actions run."),
			mcp.WithStringItems(),
		),
		mcp.WithString("output_dir",
			mcp.Description("Target directory for file output. Actions resolve relative paths against this directory instead of CWD. Created automatically if it does not exist."),
		),
		mcp.WithString("on_conflict",
			mcp.Description("Conflict strategy for file write actions when a target file already exists. Valid values: error (fail), overwrite (replace), skip (keep existing), skip-unchanged (overwrite only if content differs), append (add to end)."),
			enumOpt(onConflictEnumValues...),
		),
		mcp.WithBoolean("backup",
			mcp.Description("Create .bak backup files before overwriting existing files."),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescSolutionAwareNoWhenSet),
		),
		mcp.WithBoolean("show_execution",
			mcp.Description("Include execution metadata (timing, phases, providers) in the response."),
		),
	)
	s.addTool(runSolutionTool, s.handleRunSolution)
}

// handleRunSolution executes a solution through the domain layer.
func (s *Server) handleRunSolution(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	path, err := request.RequireString("path")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("path"),
			WithSuggestion("Provide a solution file path, catalog name, or URL. Use 'catalog_search' to find solutions."),
			WithRelatedTools("catalog_search", "catalog_list_solutions"),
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

	// Parse conflict strategy.
	onConflict := request.GetString("on_conflict", "")
	if onConflict != "" {
		if !fileprovider.ConflictStrategy(onConflict).IsValid() {
			return newStructuredError(ErrCodeInvalidInput, fmt.Sprintf("invalid on_conflict value %q", onConflict),
				WithField("on_conflict"),
				WithSuggestion("Use one of: error, overwrite, skip, skip-unchanged, append"),
			), nil
		}
		ctx = provider.WithConflictStrategy(ctx, onConflict)
	}
	if backup := request.GetBool("backup", false); backup {
		ctx = provider.WithBackup(ctx, true)
	}

	// Parse params.
	var params map[string]any
	args := request.GetArguments()
	if p, ok := args["params"]; ok && p != nil {
		if pm, ok := p.(map[string]any); ok {
			params = pm
		} else {
			return newStructuredError(ErrCodeInvalidInput, "'params' must be an object (key-value pairs)",
				WithField("params"),
				WithSuggestion("Provide params as a JSON object, e.g. {\"name\": \"my-project\"}"),
			), nil
		}
	}

	// Parse optional target actions.
	targetActions, actionArgErr := parseActionTargets(args)
	if actionArgErr != nil {
		return actionArgErr, nil
	}

	// Attach a fresh run-scoped redaction tracker so secrets resolved during the
	// resolver phase remain tracked across the action phase and response formatting
	// without leaking across unrelated MCP tool calls.
	runTracker := redact.NewTracker()
	ctx = redact.WithTracker(ctx, runTracker)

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
		return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", err),
			WithField("path"),
			WithSuggestion("Check the file exists and contains valid solution YAML. Use 'lint_solution' to diagnose issues."),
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
	// to the bundle dir so file reads resolve within the extracted bundle.
	if bundleCwd, cwdErr := os.Getwd(); cwdErr == nil && bundleCwd != originalCwd {
		ctx = provider.WithWorkingDirectory(ctx, bundleCwd)
	}

	// Action context resolves paths against the caller's CWD.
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

	// Validate the solution.
	validation := execute.ValidateSolution(ctx, sol, reg)
	if !validation.Valid {
		return newStructuredError(ErrCodeInvalidInput, fmt.Sprintf("solution validation failed: %v", validation.Errors),
			WithField("path"),
			WithSuggestion("Fix the validation errors and try again. Use 'lint_solution' for detailed diagnostics."),
			WithRelatedTools("lint_solution"),
		), nil
	}

	// Filter target workflow actions before resolver execution so unknown action
	// names fail fast and resolver execution is scoped to the selected actions.
	var filteredWorkflow *action.Workflow
	if len(targetActions) > 0 {
		if !sol.Spec.HasWorkflow() {
			return newStructuredError(ErrCodeInvalidInput,
				fmt.Sprintf("solution %q has no workflow defined; 'actions' cannot be used on a resolver-only solution", sol.Metadata.Name),
				WithField("actions"),
				WithSuggestion("Omit 'actions' to execute resolvers only, or add a spec.workflow section."),
				WithRelatedTools("inspect_solution", "preview_resolvers"),
			), nil
		}
		var filterErr error
		filteredWorkflow, filterErr = action.FilterWorkflowActions(sol.Spec.Workflow, targetActions)
		if filterErr != nil {
			return newStructuredError(ErrCodeInvalidInput, filterErr.Error(),
				WithField("actions"),
				WithSuggestion("Use 'inspect_solution' or 'get_solution_usage' to see available workflow action names and aliases."),
				WithRelatedTools("inspect_solution", "get_solution_usage"),
			), nil
		}
	}

	// Progress reporting.
	progress := newProgressReporter(s, request)
	totalSteps := float64(2)
	if sol.Spec.HasWorkflow() {
		totalSteps = 3
	}
	progress.setTotal(totalSteps)

	// Step 1: Execute resolvers.
	var (
		resolverData     map[string]any
		resolverExecCtx  *resolver.Context
		resolverElapsed  = execute.ResolverExecutionResult{}.Elapsed
		executedResSlice []*resolver.Resolver
	)
	if sol.Spec.HasResolvers() {
		progress.report(ctx, 1, "Executing resolvers")

		cfg := execute.ResolverExecutionConfigFromContext(ctx)
		executedResSlice = sol.Spec.ResolversToSlice()
		if len(targetActions) > 0 {
			var lookup resolver.DescriptorLookup
			if reg != nil {
				lookup = reg.DescriptorLookup()
			}
			skipOpt := execute.WithSkipValidationDeps(cfg.SkipValidation || cfg.SkipTransform)
			cfg.Resolvers = execute.ResolversForWorkflow(sol, filteredWorkflow, nil, lookup, skipOpt)
			executedResSlice = cfg.Resolvers
		}
		result, resolverErr := execute.Resolvers(ctx, sol, params, reg, cfg)
		if resolverErr != nil {
			msg := fmt.Sprintf("resolver execution failed: %v", resolverErr)
			if authRes, ok := s.authRequiredToolError(msg, resolverErr, ""); ok {
				return authRes, nil
			}
			return newStructuredError(ErrCodeExecFailed, msg,
				WithSuggestion("Check parameter values and resolver configuration. Use 'preview_resolvers' to debug resolver behavior."),
				WithRelatedTools("preview_resolvers", "inspect_solution"),
			), nil
		}
		resolverData = result.Data
		resolverExecCtx = result.Context
		resolverElapsed = result.Elapsed
	} else {
		resolverData = make(map[string]any)
	}

	showExecution := request.GetBool("show_execution", false)
	var executionData map[string]any
	if resolverExecCtx != nil {
		executionData = execute.BuildExecutionData(resolverExecCtx, executedResSlice, resolverElapsed)
	}

	// Step 2: Execute actions (if workflow exists).
	if !sol.Spec.HasWorkflow() {
		progress.report(ctx, 2, "Complete -- resolver-only solution")

		resp := map[string]any{
			"status":       "success",
			"type":         "resolver-only",
			"resolverData": execute.SanitizeResolverDataForResponse(sol, resolverExecCtx, resolverData, runTracker),
			"solution":     sol.Metadata.Name,
		}
		if showExecution && executionData != nil {
			resp["__execution"] = executionData
		}
		return mcp.NewToolResultJSON(resp)
	}

	progress.report(ctx, 2, "Executing actions")

	outputDir := request.GetString("output_dir", "")
	actionCfg := execute.ActionExecutionConfigFromContext(actionCtx)
	if outputDir != "" {
		actionCfg.OutputDir = outputDir
	}
	actionCfg.TargetActions = targetActions
	actionCfg.Cwd = originalCwd
	actionCfg.ResolverContext = resolverExecCtx
	actionCfg.ExecutionData = executionData

	actionResult, err := execute.Actions(actionCtx, sol, resolverData, reg, actionCfg)
	if err != nil {
		var sensVals []any
		var execErr *execute.ActionExecutionError
		if errors.As(err, &execErr) && execErr.PartialResult != nil {
			for _, out := range execErr.PartialResult.Outputs {
				if out.Sensitive && out.Value != nil {
					sensVals = append(sensVals, out.Value)
				}
			}
		}
		scrubbedErr := redact.DisplayError(err, sensVals, runTracker)
		msg := fmt.Sprintf("action execution failed: %v", scrubbedErr)
		if authRes, ok := s.authRequiredToolError(msg, scrubbedErr, ""); ok {
			return authRes, nil
		}
		return newStructuredError(ErrCodeExecFailed, msg,
			WithSuggestion("Use 'dry_run_solution' to preview what a solution does before running it."),
			WithRelatedTools("dry_run_solution", "inspect_solution"),
		), nil
	}

	progress.report(ctx, 3, "Execution complete")

	runResp := buildRunResult(sol, execute.SanitizeResolverDataForResponse(sol, resolverExecCtx, resolverData, runTracker), actionResult.Result, showExecution, runTracker)
	if showExecution {
		if executionData == nil {
			executionData = make(map[string]any)
		}
		if out := action.BuildOutputData(actionResult.Result, executionData); out != nil {
			if execMeta, ok := out["__execution"]; ok {
				runResp["__execution"] = execMeta
			}
		}
	}
	return mcp.NewToolResultJSON(runResp)
}

// buildRunResult constructs the structured response from a solution execution.
func buildRunResult(sol *solution.Solution, resolverData map[string]any, result *action.ExecutionResult, showExecution bool, runTracker *redact.Tracker) map[string]any {
	response := map[string]any{
		"status":   string(result.FinalStatus),
		"solution": sol.Metadata.Name,
	}

	var sensVals []any
	for _, out := range result.Outputs {
		if out.Sensitive && out.Value != nil {
			sensVals = append(sensVals, out.Value)
		}
	}
	hasSecrets := len(sensVals) > 0 || (runTracker != nil && runTracker.Count() > 0)

	// Summarize actions.
	actionSummary := make([]map[string]any, 0, len(result.Actions))
	names := make([]string, 0, len(result.Actions))
	for name := range result.Actions {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		ar := result.Actions[name]
		entry := map[string]any{
			"name":   name,
			"status": string(ar.Status),
		}
		if ar.Provider != "" {
			entry["provider"] = ar.Provider
		}
		if ar.ProviderVersion != "" {
			entry["providerVersion"] = ar.ProviderVersion
		}
		if ar.ProviderSource != "" {
			entry["providerSource"] = ar.ProviderSource
		}
		if ar.Error != "" {
			if hasSecrets {
				entry["error"] = redact.DisplayError(errors.New(ar.Error), sensVals, runTracker).Error()
			} else {
				entry["error"] = ar.Error
			}
		}
		if ar.Results != nil {
			if hasSecrets {
				entry["results"] = redact.DisplayAny(ar.Results, sensVals, runTracker)
			} else {
				entry["results"] = ar.Results
			}
		}
		if showExecution {
			entry["duration"] = ar.Duration().String()
		}
		actionSummary = append(actionSummary, entry)
	}
	response["actions"] = actionSummary

	if len(result.FailedActions) > 0 {
		response["failedActions"] = result.FailedActions
	}
	if len(result.SkippedActions) > 0 {
		response["skippedActions"] = result.SkippedActions
	}

	if len(result.Outputs) > 0 {
		outputs := make(map[string]any, len(result.Outputs))
		var outputWarnings []string
		outNames := make([]string, 0, len(result.Outputs))
		for name := range result.Outputs {
			outNames = append(outNames, name)
		}
		sort.Strings(outNames)
		for _, name := range outNames {
			out := result.Outputs[name]
			switch {
			case out.Sensitive && out.Value != nil:
				outputs[name] = redact.RedactedPlaceholder
			case out.Value != nil && hasSecrets:
				outputs[name] = redact.DisplayAny(out.Value, sensVals, runTracker)
			default:
				outputs[name] = out.Value
			}
			if out.Warning != "" {
				warn := out.Warning
				if hasSecrets {
					warn = redact.DisplayError(errors.New(warn), sensVals, runTracker).Error()
				}
				outputWarnings = append(outputWarnings, warn)
			}
		}
		response["outputs"] = outputs
		if len(outputWarnings) > 0 {
			response["outputWarnings"] = outputWarnings
		}
	}

	if showExecution {
		response["duration"] = result.Duration().String()
		if hasSecrets && resolverData != nil {
			response["resolverData"] = redact.DisplayAny(resolverData, sensVals, runTracker)
		} else {
			response["resolverData"] = resolverData
		}
	}

	return response
}

// parseActionTargets extracts and validates the optional "actions" string-array
// argument from a run_solution request.
func parseActionTargets(args map[string]any) ([]string, *mcp.CallToolResult) {
	raw, ok := args["actions"]
	if !ok || raw == nil {
		return nil, nil
	}

	switch v := raw.(type) {
	case []string:
		if len(v) == 0 {
			return nil, newStructuredError(ErrCodeInvalidInput,
				"'actions' must contain at least one action name when provided",
				WithField("actions"),
				WithSuggestion("Provide one or more action names, e.g. [\"build\"], or omit 'actions' to run default workflow actions"),
			)
		}
		out := make([]string, 0, len(v))
		for i, item := range v {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				return nil, newStructuredError(ErrCodeInvalidInput,
					fmt.Sprintf("'actions[%d]' must be a non-empty action name", i),
					WithField("actions"),
					WithSuggestion("Provide non-empty action names, e.g. [\"build\", \"test\"]"),
				)
			}
			out = append(out, trimmed)
		}
		return out, nil
	case []any:
		if len(v) == 0 {
			return nil, newStructuredError(ErrCodeInvalidInput,
				"'actions' must contain at least one action name when provided",
				WithField("actions"),
				WithSuggestion("Provide one or more action names, e.g. [\"build\"], or omit 'actions' to run default workflow actions"),
			)
		}
		out := make([]string, 0, len(v))
		for i, item := range v {
			s, isStr := item.(string)
			if !isStr {
				return nil, newStructuredError(ErrCodeInvalidInput,
					fmt.Sprintf("'actions[%d]' must be a string", i),
					WithField("actions"),
					WithSuggestion("Provide actions as a JSON array of strings, e.g. [\"build\", \"test\"]"),
				)
			}
			trimmed := strings.TrimSpace(s)
			if trimmed == "" {
				return nil, newStructuredError(ErrCodeInvalidInput,
					fmt.Sprintf("'actions[%d]' must be a non-empty action name", i),
					WithField("actions"),
					WithSuggestion("Provide non-empty action names, e.g. [\"build\", \"test\"]"),
				)
			}
			out = append(out, trimmed)
		}
		return out, nil
	default:
		return nil, newStructuredError(ErrCodeInvalidInput,
			"'actions' must be an array of action name strings",
			WithField("actions"),
			WithSuggestion("Provide actions as a JSON array of strings, e.g. [\"build\", \"test\"]"),
		)
	}
}
