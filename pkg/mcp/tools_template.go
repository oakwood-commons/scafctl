// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	gotmplext "github.com/oakwood-commons/scafctl/pkg/gotmpl/ext"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"sigs.k8s.io/yaml"
)

// registerTemplateTools registers Go template and expression validation tools.
func (s *Server) registerTemplateTools() {
	// evaluate_go_template
	evaluateGoTemplateTool := mcp.NewTool("evaluate_go_template",
		mcp.WithDescription("Evaluate a Go template against provided data. Go templates use {{ .FieldName }} syntax and support pipelines, conditionals (if/else), ranges, and custom functions. Data is accessible via dot notation (e.g., {{ .Name }}, {{ .Items }}). Use this to test tmpl: fields in solution YAML before committing them."),
		mcp.WithTitleAnnotation("Evaluate Go Template"),
		mcp.WithToolIcons(toolIcons["template"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("template",
			mcp.Required(),
			mcp.Description("Go template content to evaluate (e.g., 'Hello {{ .Name }}', '{{ range .Items }}{{ . }}{{ end }}')"),
		),
		mcp.WithObject("data",
			mcp.Description("Data object accessible via dot notation in the template (e.g., {\"Name\": \"world\", \"Items\": [\"a\", \"b\"]})"),
		),
		mcp.WithString("data_file",
			mcp.Description("Path to a YAML/JSON file to load as template data (alternative to 'data')"),
		),
		mcp.WithString("left_delim",
			mcp.Description("Left delimiter for the template (default: '{{')"),
		),
		mcp.WithString("right_delim",
			mcp.Description("Right delimiter for the template (default: '}}')"),
		),
		mcp.WithString("missing_key",
			mcp.Description("Behavior when a map key is missing: 'default' (prints '<no value>'), 'zero' (uses zero value), 'error' (returns error). Default: 'default'"),
			enumOpt("default", "zero", "error"),
		),
	)
	s.addTool(evaluateGoTemplateTool, s.handleEvaluateGoTemplate)

	// validate_expression
	validateExpressionTool := mcp.NewTool("validate_expression",
		mcp.WithDescription("Validate a CEL expression or Go template for syntax errors WITHOUT executing it. Returns whether the expression/template is valid and any parse errors found. Use this for quick syntax checking of when clauses, expr fields, and tmpl fields in solution YAML."),
		mcp.WithTitleAnnotation("Validate Expression"),
		mcp.WithToolIcons(toolIcons["template"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("expression",
			mcp.Required(),
			mcp.Description("The expression or template content to validate"),
		),
		mcp.WithString("type",
			mcp.Required(),
			mcp.Description("Expression type: 'cel' for CEL expressions, 'go-template' for Go templates"),
			enumOpt("cel", "go-template"),
		),
		mcp.WithString("left_delim",
			mcp.Description("Left delimiter for Go templates (default: '{{')"),
		),
		mcp.WithString("right_delim",
			mcp.Description("Right delimiter for Go templates (default: '}}')"),
		),
	)
	s.addTool(validateExpressionTool, s.handleValidateExpression)

	// validate_expressions (batch)
	validateExpressionsTool := mcp.NewTool("validate_expressions",
		mcp.WithDescription("Batch-validate multiple CEL and Go-template expressions in a single call. Each expression includes its content and type ('cel' or 'go-template'). Returns per-expression results with validity, errors, and references, plus a summary. More efficient than calling validate_expression multiple times."),
		mcp.WithTitleAnnotation("Validate Expressions (Batch)"),
		mcp.WithToolIcons(toolIcons["template"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithArray("expressions",
			mcp.Required(),
			mcp.Description("Array of objects with 'expression' (string) and 'type' ('cel' or 'go-template') fields"),
			mcp.Items(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"expression": map[string]any{"type": "string", "description": "The expression to validate"},
					"type":       map[string]any{"type": "string", "description": "Expression type: 'cel' or 'go-template'"},
				},
				"required": []string{"expression", "type"},
			}),
		),
	)
	s.addTool(validateExpressionsTool, s.handleValidateExpressions)

	// list_go_template_functions
	listGoTemplateFunctionsTool := mcp.NewTool("list_go_template_functions",
		mcp.WithDescription("List all available Go template extension functions. Includes sprig functions (upper, lower, toJson, dict, etc.), custom scafctl-specific functions (toHcl, toYaml, fromYaml, mustToYaml, mustFromYaml), and any functions registered by an embedding application. Each result carries a 'source' tag: sprig, custom, or embedder."),
		mcp.WithTitleAnnotation("List Go Template Functions"),
		mcp.WithToolIcons(toolIcons["template"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithBoolean("custom_only",
			mcp.Description("If true, only return scafctl custom functions (e.g., toHcl, toYaml, fromYaml)"),
		),
		mcp.WithBoolean("sprig_only",
			mcp.Description("If true, only return sprig library functions"),
		),
		mcp.WithBoolean("embedder_only",
			mcp.Description("If true, only return functions registered by the embedding application"),
		),
		mcp.WithString("name",
			mcp.Description("Get details for a specific function by name (substring match)"),
		),
	)
	s.addTool(listGoTemplateFunctionsTool, s.handleListGoTemplateFunctions)
}

// handleEvaluateGoTemplate evaluates a Go template against provided data.
func (s *Server) handleEvaluateGoTemplate(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	evalCtx, cancel := s.requestContext(ctx)
	defer cancel()

	tmplContent, err := request.RequireString("template")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("template"),
			WithSuggestion("Provide the Go template string to evaluate"),
		), nil
	}

	args := request.GetArguments()

	// Get data from inline or file
	var data any
	inlineData, hasInlineData := args["data"]
	dataFile := request.GetString("data_file", "")

	if hasInlineData && inlineData != nil && dataFile != "" {
		return newStructuredError(ErrCodeInvalidInput, "cannot specify both 'data' and 'data_file' — use one or the other",
			WithField("data"),
			WithSuggestion("Use 'data' for inline JSON data or 'data_file' for file-based data, not both"),
		), nil
	}

	if dataFile != "" {
		fileBytes, err := os.ReadFile(dataFile)
		if err != nil {
			return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("failed to read data file %q: %v", dataFile, err),
				WithField("data_file"),
				WithSuggestion("Check the file path exists and is readable"),
			), nil
		}
		var fileData any
		if err := yaml.Unmarshal(fileBytes, &fileData); err != nil {
			return newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("failed to parse data file %q: %v", dataFile, err),
				WithField("data_file"),
				WithSuggestion("Ensure the file contains valid YAML or JSON"),
			), nil
		}
		data = fileData
	} else if hasInlineData && inlineData != nil {
		data = inlineData
	}

	if data == nil {
		data = map[string]any{
			celexp.VarRequest: spec.RequestMetadataOrDefault(evalCtx),
		}
	} else if dataMap, ok := data.(map[string]any); ok {
		cloned := maps.Clone(dataMap)
		if reqMeta, hasAuthMeta := spec.RequestMetadataFromContext(evalCtx); hasAuthMeta {
			cloned[celexp.VarRequest] = reqMeta
		} else if _, exists := cloned[celexp.VarRequest]; !exists {
			cloned[celexp.VarRequest] = spec.ResolveRequestMetadata(evalCtx, dataMap)
		}
		data = cloned
	}

	// Build template options
	opts := gotmpl.TemplateOptions{
		Content: tmplContent,
		Name:    "mcp-evaluate",
		Data:    data,
	}

	if leftDelim := request.GetString("left_delim", ""); leftDelim != "" {
		opts.LeftDelim = leftDelim
	}
	if rightDelim := request.GetString("right_delim", ""); rightDelim != "" {
		opts.RightDelim = rightDelim
	}
	if missingKey := request.GetString("missing_key", ""); missingKey != "" {
		opts.MissingKey = gotmpl.MissingKeyOption(missingKey)
	}

	// Execute the template
	svc := gotmpl.NewService(nil)
	result, err := svc.Execute(evalCtx, opts)
	if err != nil {
		return newStructuredError(ErrCodeExecFailed, fmt.Sprintf("template execution failed: %v", err),
			WithField("template"),
			WithSuggestion("Use validate_expression with type='go-template' to check syntax first"),
			WithRelatedTools("validate_expression"),
		), nil
	}

	// Also extract references for debugging help
	refs, _ := svc.GetReferences(evalCtx, opts)

	response := map[string]any{
		"template": tmplContent,
		"output":   result.Output,
	}
	if len(refs) > 0 {
		response["referencedFields"] = refs
	}

	return mcp.NewToolResultJSON(response)
}

// handleListGoTemplateFunctions lists available Go template extension functions.
func (s *Server) handleListGoTemplateFunctions(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	customOnly := request.GetBool("custom_only", false)
	sprigOnly := request.GetBool("sprig_only", false)
	embedderOnly := request.GetBool("embedder_only", false)
	name := request.GetString("name", "")

	var functions gotmpl.ExtFunctionList
	switch {
	case customOnly:
		functions = gotmplext.Custom()
	case sprigOnly:
		functions = gotmplext.Sprig()
	case embedderOnly:
		functions = gotmpl.RegisteredFuncs()
	default:
		functions = gotmpl.CombinedFuncs(gotmplext.All(), gotmpl.RegisteredFuncs())
	}

	return filterAndReturnNamedFunctions(
		functions, name,
		"Go template function", "list_go_template_functions",
	)
}

// handleValidateExpression validates a CEL expression or Go template for syntax errors.
func (s *Server) handleValidateExpression(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	expression, err := request.RequireString("expression")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("expression"),
			WithSuggestion("Provide the expression to validate"),
		), nil
	}

	exprType, err := request.RequireString("type")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("type"),
			WithSuggestion("Specify 'cel' or 'go-template' as the expression type"),
		), nil
	}

	switch exprType {
	case "cel":
		return s.validateCELExpression(ctx, expression)
	case "go-template":
		leftDelim := request.GetString("left_delim", "")
		rightDelim := request.GetString("right_delim", "")
		return s.validateGoTemplate(expression, leftDelim, rightDelim)
	default:
		return newStructuredError(ErrCodeInvalidInput, fmt.Sprintf("unknown expression type %q — use 'cel' or 'go-template'", exprType),
			WithField("type"),
			WithSuggestion("Valid types are 'cel' and 'go-template'"),
		), nil
	}
}

// validateCELExpression checks a CEL expression for syntax errors without executing it.
func (s *Server) validateCELExpression(ctx context.Context, expression string) (*mcp.CallToolResult, error) {
	if err := celexp.ValidateSyntax(ctx, expression); err != nil {
		return mcp.NewToolResultJSON(map[string]any{
			"valid":      false,
			"type":       "cel",
			"expression": expression,
			"error":      err.Error(),
			"suggestion": "Check CEL syntax. Common issues: missing quotes around strings, using == instead of =, unbalanced parentheses. Use list_cel_functions to see available functions.",
		})
	}

	return mcp.NewToolResultJSON(map[string]any{
		"valid":      true,
		"type":       "cel",
		"expression": expression,
	})
}

// validateGoTemplate checks a Go template for parse errors without executing it.
func (s *Server) validateGoTemplate(content, leftDelim, rightDelim string) (*mcp.CallToolResult, error) {
	if err := gotmpl.ValidateSyntax(content, leftDelim, rightDelim); err != nil {
		errMsg := err.Error()
		suggestion := "Check Go template syntax. Common issues: missing closing braces '}}', unclosed {{ if }}/{{ range }}/{{ with }} blocks, undefined functions."
		if strings.Contains(errMsg, "function") {
			suggestion = "The template references an unknown function. Use standard Go template functions or check available custom functions."
		}

		return mcp.NewToolResultJSON(map[string]any{
			"valid":      false,
			"type":       "go-template",
			"template":   content,
			"error":      errMsg,
			"suggestion": suggestion,
		})
	}

	// Also extract field references via gotmpl for extra help
	opts := gotmpl.TemplateOptions{
		Content: content,
		Name:    "mcp-validate",
	}
	if leftDelim != "" {
		opts.LeftDelim = leftDelim
	}
	if rightDelim != "" {
		opts.RightDelim = rightDelim
	}

	svc := gotmpl.NewService(nil)
	refs, _ := svc.GetReferences(s.ctx, opts)

	response := map[string]any{
		"valid":    true,
		"type":     "go-template",
		"template": content,
	}
	if len(refs) > 0 {
		response["referencedFields"] = refs
	}

	return mcp.NewToolResultJSON(response)
}

// handleValidateExpressions batch-validates multiple CEL and Go-template expressions.
func (s *Server) handleValidateExpressions(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := request.GetArguments()
	exprsRaw, ok := args["expressions"]
	if !ok || exprsRaw == nil {
		return newStructuredError(ErrCodeInvalidInput, "'expressions' is required",
			WithField("expressions"),
			WithSuggestion("Provide an array of {expression, type} objects"),
		), nil
	}

	exprList, ok := exprsRaw.([]any)
	if !ok {
		return newStructuredError(ErrCodeInvalidInput, "'expressions' must be an array of {expression, type} objects",
			WithField("expressions"),
			WithSuggestion("Use an array format: [{\"expression\": \"...\", \"type\": \"cel\"}]"),
		), nil
	}

	if len(exprList) == 0 {
		return newStructuredError(ErrCodeInvalidInput, "'expressions' array must not be empty",
			WithField("expressions"),
			WithSuggestion("Provide at least one expression to validate"),
		), nil
	}

	type validationResult struct {
		Index      int      `json:"index"`
		Expression string   `json:"expression"`
		Type       string   `json:"type"`
		Valid      bool     `json:"valid"`
		Error      string   `json:"error,omitempty"`
		References []string `json:"references,omitempty"`
	}

	results := make([]validationResult, 0, len(exprList))
	validCount := 0
	invalidCount := 0

	for i, item := range exprList {
		obj, ok := item.(map[string]any)
		if !ok {
			results = append(results, validationResult{
				Index: i,
				Valid: false,
				Error: "each item must be an object with 'expression' and 'type' fields",
			})
			invalidCount++
			continue
		}

		expr, _ := obj["expression"].(string)
		exprType, _ := obj["type"].(string)

		if expr == "" {
			results = append(results, validationResult{
				Index: i,
				Type:  exprType,
				Valid: false,
				Error: "'expression' field is required and must not be empty",
			})
			invalidCount++
			continue
		}

		entry := validationResult{
			Index:      i,
			Expression: expr,
			Type:       exprType,
		}

		switch exprType {
		case "cel":
			valid, errMsg := s.validateCELExpressionDirect(ctx, expr)
			entry.Valid = valid
			if errMsg != "" {
				entry.Error = errMsg
			}
		case "go-template":
			valid, errMsg, refs := s.validateGoTemplateDirect(expr)
			entry.Valid = valid
			if errMsg != "" {
				entry.Error = errMsg
			}
			if len(refs) > 0 {
				entry.References = refs
			}
		default:
			entry.Valid = false
			entry.Error = fmt.Sprintf("unknown expression type %q — use 'cel' or 'go-template'", exprType)
		}

		if entry.Valid {
			validCount++
		} else {
			invalidCount++
		}
		results = append(results, entry)
	}

	return mcp.NewToolResultJSON(map[string]any{
		"results": results,
		"summary": map[string]any{
			"total":   len(results),
			"valid":   validCount,
			"invalid": invalidCount,
		},
	})
}

// validateCELExpressionDirect validates a CEL expression and returns (valid, errorMsg).
func (s *Server) validateCELExpressionDirect(ctx context.Context, expression string) (bool, string) {
	if err := celexp.ValidateSyntax(ctx, expression); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// validateGoTemplateDirect validates a Go template and returns (valid, errorMsg, references).
func (s *Server) validateGoTemplateDirect(content string) (bool, string, []string) {
	if err := gotmpl.ValidateSyntax(content, "", ""); err != nil {
		return false, err.Error(), nil
	}

	// Extract references
	opts := gotmpl.TemplateOptions{
		Content: content,
		Name:    "mcp-batch-validate",
	}
	svc := gotmpl.NewService(nil)
	tmplRefs, _ := svc.GetReferences(s.ctx, opts)

	var refs []string
	for _, r := range tmplRefs {
		refs = append(refs, r.Path)
	}

	return true, "", refs
}
