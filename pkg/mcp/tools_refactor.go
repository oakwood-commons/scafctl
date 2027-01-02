// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/refactor"
	"github.com/oakwood-commons/scafctl/pkg/refindex"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// registerRefactorTools registers positioned reference-finding and rename tools.
func (s *Server) registerRefactorTools() {
	s.addTool(newFindReferencesTool(
		"find_resolver_references", "Find Resolver References", "resolver",
		"Find every reference to a resolver in a solution file -- its definition and all uses (dependsOn entries, rslvr values, CEL '_.name' expressions, and explicit template '._.name') with source locations. Use this to understand the impact of changing a resolver before editing, or to navigate a solution. Distinct from extract_resolver_refs, which analyses a single expression rather than a whole solution.",
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.handleFindReferences(ctx, request, refindex.SymbolResolver, "resolver")
	})

	s.addTool(newRenameTool(
		"rename_resolver", "Rename Resolver", "resolver",
		"Rename a resolver and every reference to it in a solution YAML file -- and optionally in discovered in-tree external Go template files when include_templates is true -- returning per-file rewritten content with comments and formatting preserved (only the affected identifiers change). Refuses without changes if the solution is split across files with compose (either a root with compose entries or a composed partial lacking apiVersion, kind, and metadata), if the new name is invalid or collides with an existing resolver, or if any reference in the solution or discovered in-tree templates cannot be located byte-exact -- so it never produces a partial, broken rename. External template discovery is heuristic (runtime-chosen directory paths cannot be statically resolved); top-level incomplete and reasons report any caveats or skipped out-of-tree files. Strictly read-only (never writes to disk); returns per-file rewritten content keyed by path under 'files' (and solution YAML under 'content') for you to write back.",
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.handleRename(ctx, request, refindex.SymbolResolver, "resolver")
	})

	s.addTool(newFindReferencesTool(
		"find_action_references", "Find Action References", "action",
		"Find every reference to a workflow action in a solution file -- its definition and all uses (dependsOn entries, CEL '__actions.name' expressions, and explicit template '.__actions.name') with source locations. Use this to understand the impact of changing an action before editing, or to navigate a solution's workflow. Note: an action's 'alias' is a separate name and is not reported as a reference to the action.",
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.handleFindReferences(ctx, request, refindex.SymbolAction, "action")
	})

	s.addTool(newRenameTool(
		"rename_action", "Rename Action", "action",
		"Rename a workflow action and every reference to it in a solution YAML file -- and optionally in discovered in-tree external Go template files when include_templates is true -- returning per-file rewritten content with comments and formatting preserved (only the affected identifiers change). Rewrites dependsOn entries, CEL '__actions.name' uses, explicit template '.__actions.name' uses, and the definition. Refuses without changes if the solution is split across files with compose (either a root with compose entries or a composed partial lacking apiVersion, kind, and metadata), if the new name is invalid or collides with an existing action, or if any reference in the solution or discovered in-tree templates cannot be located byte-exact -- so it never produces a partial, broken rename. An action's 'alias' is independent and is not changed. External template discovery is heuristic; top-level incomplete and reasons report any caveats or skipped out-of-tree files. Strictly read-only (never writes to disk); returns per-file rewritten content keyed by path under 'files' (and solution YAML under 'content') for you to write back.",
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.handleRename(ctx, request, refindex.SymbolAction, "action")
	})

	s.addTool(newFindReferencesTool(
		"find_call_references", "Find Call References", "call",
		"Find every reference to a reusable call (spec.calls) in a solution file -- its definition and all 'call:' uses in resolver with/transform/validate steps and workflow actions -- with source locations. Calls are only referenced structurally via the 'call:' field, never from CEL or templates. Use before editing to see impact.",
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.handleFindReferences(ctx, request, refindex.SymbolCall, "call")
	})

	s.addTool(newRenameTool(
		"rename_call", "Rename Call", "call",
		"Rename a reusable call (spec.calls) and every 'call:' reference to it in a solution YAML file, returning rewritten content with comments and formatting preserved (only the affected identifiers change). Refuses without changes if the solution is split across files with compose (either a root with compose entries or a composed partial lacking apiVersion, kind, and metadata), if the new name is invalid or collides with an existing call, or if any reference cannot be located byte-exact -- so it never produces a partial, broken rename. Accepts include_templates for parity across rename tools, though external template scanning is a no-op because spec.calls are only referenced structurally via 'call:' in YAML, never in Go templates. Strictly read-only (never writes to disk); returns per-file rewritten content keyed by path under 'files' (and solution YAML under 'content') for you to write back.",
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.handleRename(ctx, request, refindex.SymbolCall, "call")
	})

	s.addTool(newFindReferencesTool(
		"find_function_references", "Find Function References", "function",
		"Find every reference to an author-defined function (spec.functions) in a solution file -- its definition and all '{{ name ... }}' invocations across templates (including inside other function bodies) -- with source locations. Built-in and extension functions that share the name are not reported. Use before editing to see impact.",
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.handleFindReferences(ctx, request, refindex.SymbolFunction, "function")
	})

	s.addTool(newRenameTool(
		"rename_function", "Rename Function", "function",
		"Rename an author-defined function (spec.functions) and every '{{ name ... }}' invocation of it across templates (including other function bodies) in a solution YAML file -- and optionally in discovered in-tree external Go template files when include_templates is true -- returning per-file rewritten content with comments and formatting preserved (only the affected identifiers change). Built-in and extension functions that share the name are not touched. Refuses without changes if the solution is split across files with compose (either a root with compose entries or a composed partial lacking apiVersion, kind, and metadata), if the new name is invalid or collides with an existing function, or if any invocation in the solution or discovered in-tree templates cannot be located byte-exact -- so it never produces a partial, broken rename. External template discovery is heuristic; top-level incomplete and reasons report any caveats or skipped out-of-tree files. Strictly read-only (never writes to disk); returns per-file rewritten content keyed by path under 'files' (and solution YAML under 'content') for you to write back.",
	), func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.handleRename(ctx, request, refindex.SymbolFunction, "function")
	})
}

// newFindReferencesTool builds a find-references tool for a given symbol kind.
// symbolParam is both the tool's required parameter name and appears in the
// description ("resolver"/"action").
func newFindReferencesTool(name, title, symbolParam, description string) mcp.Tool {
	return mcp.NewTool(name,
		mcp.WithDescription(description),
		mcp.WithTitleAnnotation(title),
		mcp.WithToolIcons(toolIcons["refs"]),
		mcp.WithDeferLoading(true),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("file",
			mcp.Description("Path to the solution YAML file"),
			mcp.Required(),
		),
		mcp.WithString(symbolParam,
			mcp.Description(fmt.Sprintf("Name of the %s to find references for", symbolParam)),
			mcp.Required(),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescFilePaths),
		),
	)
}

// newRenameTool builds a rename tool for a given symbol kind. symbolLabel
// ("resolver"/"action") appears only in parameter descriptions.
func newRenameTool(name, title, symbolLabel, description string) mcp.Tool {
	return mcp.NewTool(name,
		mcp.WithDescription(description),
		mcp.WithTitleAnnotation(title),
		mcp.WithToolIcons(toolIcons["refs"]),
		mcp.WithDeferLoading(true),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("file",
			mcp.Description("Path to the solution YAML file"),
			mcp.Required(),
		),
		mcp.WithString("old_name",
			mcp.Description(fmt.Sprintf("Current %s name", symbolLabel)),
			mcp.Required(),
		),
		mcp.WithString("new_name",
			mcp.Description(fmt.Sprintf("New %s name", symbolLabel)),
			mcp.Required(),
		),
		mcp.WithBoolean("include_templates",
			mcp.Description("Also rewrite byte-exact references in discovered in-tree external Go template files (bundle.include globs and directory provider paths); defaults to false"),
		),
		mcp.WithString("cwd",
			mcp.Description(cwdDescFilePaths),
		),
	)
}

// handleFindReferences returns the definition and all references of a symbol of
// the given kind within a solution file. symbolParam names the request field and
// the primary key in the JSON result ("resolver"/"action").
func (s *Server) handleFindReferences(_ context.Context, request mcp.CallToolRequest, kind refindex.SymbolKind, symbolParam string) (*mcp.CallToolResult, error) {
	file, err := request.RequireString("file")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(), WithField("file"),
			WithSuggestion("Provide the path to a solution YAML file")), nil
	}
	name, err := request.RequireString(symbolParam)
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(), WithField(symbolParam),
			WithSuggestion(fmt.Sprintf("Provide the %s name to find references for", symbolParam))), nil
	}
	cwd := request.GetString("cwd", "")

	sol, loadErr := s.loadSolutionRaw(file, cwd)
	if loadErr != nil {
		return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", loadErr),
			WithField("file"), WithSuggestion("Check the file exists and contains valid solution YAML")), nil
	}

	idx, err := refindex.Build(sol)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("indexing solution: %v", err), WithField("file")), nil
	}

	def, defined := idx.Definition(kind, name)
	result := map[string]any{
		symbolParam:  name,
		"defined":    defined,
		"references": referencesJSON(idx.References(kind, name)),
		"unresolved": idx.UnresolvedFor(kind, name),
	}
	if defined {
		result["definition"] = locationJSON(def)
	}
	return mcp.NewToolResultJSON(result)
}

// handleRename computes the rewritten solution content for a rename of the given
// symbol kind, or a structured error explaining why the rename was refused.
func (s *Server) handleRename(_ context.Context, request mcp.CallToolRequest, kind refindex.SymbolKind, symbolLabel string) (*mcp.CallToolResult, error) {
	file, err := request.RequireString("file")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(), WithField("file"),
			WithSuggestion("Provide the path to a solution YAML file")), nil
	}
	oldName, err := request.RequireString("old_name")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(), WithField("old_name")), nil
	}
	newName, err := request.RequireString("new_name")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(), WithField("new_name")), nil
	}
	cwd := request.GetString("cwd", "")
	includeTemplates := request.GetBool("include_templates", false)

	sol, loadErr := s.loadSolutionRaw(file, cwd)
	if loadErr != nil {
		return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("loading solution: %v", loadErr),
			WithField("file"), WithSuggestion("Check the file exists and contains valid solution YAML")), nil
	}

	var renameOpts refactor.RenameOptions
	if includeTemplates {
		absPath, absErr := filepath.Abs(sol.GetPath())
		if absErr != nil {
			absPath = sol.GetPath()
		}
		renameOpts = refactor.RenameOptions{
			IncludeTemplates: true,
			SolutionDir:      filepath.Dir(absPath),
		}
	}

	renameResult, err := refactor.RenameSymbolWithTemplates(sol, kind, oldName, newName, renameOpts)
	if err != nil {
		relatedTool := "find_resolver_references"
		switch kind {
		case refindex.SymbolResolver:
			relatedTool = "find_resolver_references"
		case refindex.SymbolAction:
			relatedTool = "find_action_references"
		case refindex.SymbolCall:
			relatedTool = "find_call_references"
		case refindex.SymbolFunction:
			relatedTool = "find_function_references"
		}
		suggestion := fmt.Sprintf("Fix the new name, resolve the collision, or make ambiguous %s references explicit, then retry", symbolLabel)
		if errors.Is(err, refactor.ErrComposeRoot) || errors.Is(err, refactor.ErrComposedFile) {
			suggestion = fmt.Sprintf("Update the %s across the root solution and all composed files manually, then run lint_solution to verify", symbolLabel)
		}
		return newStructuredError(ErrCodeValidationError, err.Error(),
			WithSuggestion(suggestion),
			WithRelatedTools(relatedTool)), nil
	}

	rewritten, err := renameResult.ApplyAll()
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("applying rename: %v", err), WithField("file")), nil
	}

	occurrences := make([]map[string]any, 0, len(renameResult.Edits))
	for _, e := range renameResult.Edits {
		occ := map[string]any{
			"line":   e.Range.Start.Line,
			"column": e.Range.Start.Column,
		}
		if e.Range.Start.File != "" {
			occ["file"] = e.Range.Start.File
		}
		occurrences = append(occurrences, occ)
	}

	filesOut := make(map[string]map[string]any, len(renameResult.Files))
	for _, fe := range renameResult.Files {
		fileOcc := make([]map[string]any, 0, len(fe.Edits))
		for _, e := range fe.Edits {
			fileOcc = append(fileOcc, map[string]any{
				"line":   e.Range.Start.Line,
				"column": e.Range.Start.Column,
			})
		}
		filesOut[fe.Path] = map[string]any{
			"occurrences": fileOcc,
			"content":     string(rewritten[fe.Path]),
		}
	}

	reasons := renameResult.Reasons
	if reasons == nil {
		reasons = []string{}
	}

	return mcp.NewToolResultJSON(map[string]any{
		"oldName":     oldName,
		"newName":     newName,
		"occurrences": occurrences,
		"content":     string(rewritten[sol.GetPath()]),
		"files":       filesOut,
		"incomplete":  renameResult.Incomplete,
		"reasons":     reasons,
	})
}

// loadSolutionRaw reads the raw solution file (resolved relative to cwd when the
// path is relative) and unmarshals it, preserving RawContent for byte-exact
// positions. It intentionally reads the file directly -- like the CLI rename
// command -- so edits align with the on-disk bytes.
func (s *Server) loadSolutionRaw(file, cwd string) (*solution.Solution, error) {
	path := file
	if cwd != "" && !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // path is a user-provided solution reference
	if err != nil {
		return nil, err
	}
	sol := &solution.Solution{}
	// Set the path before unmarshalling so the SourceMap/Range positions built
	// during FromYAML carry a non-empty file, keeping positioned outputs and
	// refindex metadata accurate.
	sol.SetPath(path)
	if err := sol.UnmarshalFromBytes(raw); err != nil {
		return nil, err
	}
	return sol, nil
}

// referencesJSON converts positioned references to a JSON-friendly slice.
func referencesJSON(refs []refindex.Reference) []map[string]any {
	out := make([]map[string]any, 0, len(refs))
	for _, r := range refs {
		out = append(out, locationJSON(r))
	}
	return out
}

// locationJSON renders a reference as a location with its origin.
func locationJSON(r refindex.Reference) map[string]any {
	return map[string]any{
		"line":   r.Range.Start.Line,
		"column": r.Range.Start.Column,
		"origin": r.Origin.String(),
	}
}
