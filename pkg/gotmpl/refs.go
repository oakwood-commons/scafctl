// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmpl

import (
	"context"
	"fmt"
	"strings"
	"text/template/parse"

	"github.com/oakwood-commons/scafctl/pkg/logger"
)

// TemplateReference represents a reference to data in a template
type TemplateReference struct {
	// Path is the dot-notation path to the data (e.g., ".User.Name", ".Items")
	Path string

	// Position is the line:column position in the template (if available)
	Position string

	// Scoped indicates the reference is inside a {{ with }} or {{ range }} body
	// where dot has been rebound. Scoped references refer to fields of the
	// narrowed context, not the root data.
	//
	// Deduplication: if the same path appears both scoped and unscoped, the
	// entry is marked Scoped=false (unscoped wins) so that dependency
	// extractors do not miss a real top-level reference.
	Scoped bool
}

// goTemplateBuiltins lists the function names that text/template provides
// out of the box. parse.Parse needs these declared explicitly so it can
// recognise them during parsing.
var goTemplateBuiltins = []string{
	"and", "call", "html", "index", "slice", "js", "len", "not", "or",
	"print", "printf", "println", "urlquery",
	"eq", "ne", "lt", "le", "gt", "ge",
}

// GetReferences extracts all references to Data from a Go template
// This method parses the template and extracts variable references (e.g., .User, .Items)
// It excludes function calls and Go template control variables (like $var)
func (s *Service) GetReferences(ctx context.Context, opts TemplateOptions) ([]TemplateReference, error) {
	lgr := logger.FromContext(ctx)

	// Validate required fields
	if opts.Content == "" {
		return nil, fmt.Errorf("template content cannot be empty")
	}
	if opts.Name == "" {
		opts.Name = "unnamed-template"
		lgr.V(2).Info("template name not provided, using default", "name", opts.Name)
	}

	lgr.V(2).Info("extracting template references",
		"name", opts.Name,
		"contentLength", len(opts.Content))

	// Use default delimiters if not specified
	leftDelim := opts.LeftDelim
	rightDelim := opts.RightDelim
	if leftDelim == "" {
		leftDelim = DefaultLeftDelim
	}
	if rightDelim == "" {
		rightDelim = DefaultRightDelim
	}

	// Parse the template using text/template/parse.
	// Pass the service's function map so the parser recognises built-in and
	// extension functions (e.g. index, printf, sprig helpers). Unknown
	// author-defined functions (spec.functions) are tolerated so their invoking
	// templates still yield references rather than failing to parse.
	trees, err := parseTemplatesTolerant(opts.Name, opts.Content, leftDelim, rightDelim, s.templateFuncNamesWith(opts.DeclaredFuncs))
	if err != nil {
		lgr.Error(err, "failed to parse template for reference extraction",
			"name", opts.Name)
		return nil, fmt.Errorf("failed to parse template: %w", err)
	}

	references := make([]TemplateReference, 0)
	visited := make(map[string]int) // path → index in references slice

	// Walk the parse tree to extract data references
	// parse.Parse returns a map of tree names to trees
	for _, tree := range trees {
		if tree.Root != nil {
			walkNodes(tree.Root, &references, visited, 0)
		}
	}

	lgr.V(2).Info("extracted template references",
		"name", opts.Name,
		"referenceCount", len(references))

	return references, nil
}

// GetGoTemplateReferences is a convenience function that creates a service and extracts references
// For one-off reference extraction without needing to create a service
func GetGoTemplateReferences(templateContent, leftDelim, rightDelim string) ([]TemplateReference, error) {
	return getGoTemplateReferencesWithFuncs(templateContent, leftDelim, rightDelim, nil)
}

// getGoTemplateReferencesWithFuncs is GetGoTemplateReferences with additional
// author-defined function names registered so a template invoking them parses.
func getGoTemplateReferencesWithFuncs(templateContent, leftDelim, rightDelim string, declaredFuncs []string) ([]TemplateReference, error) {
	svc := NewService(nil)
	return svc.GetReferences(context.Background(), TemplateOptions{
		Content:       templateContent,
		LeftDelim:     leftDelim,
		RightDelim:    rightDelim,
		DeclaredFuncs: declaredFuncs,
	})
}

// walkNodes recursively walks the template parse tree to find data references.
// scopeDepth tracks how many {{ with }} or {{ range }} bodies we are inside.
// When scopeDepth > 0, dot has been rebound, so field references are scoped
// to the narrowed context rather than the root data.
func walkNodes(node parse.Node, references *[]TemplateReference, visited map[string]int, scopeDepth int) {
	if node == nil {
		return
	}

	switch n := node.(type) {
	case *parse.ListNode:
		if n != nil {
			for _, child := range n.Nodes {
				walkNodes(child, references, visited, scopeDepth)
			}
		}

	case *parse.ActionNode:
		if n.Pipe != nil {
			walkPipe(n.Pipe, references, visited, n.Pos, scopeDepth)
		}

	case *parse.IfNode:
		if n.Pipe != nil {
			walkPipe(n.Pipe, references, visited, n.Pos, scopeDepth)
		}
		walkNodes(n.List, references, visited, scopeDepth)
		if n.ElseList != nil {
			walkNodes(n.ElseList, references, visited, scopeDepth)
		}

	case *parse.RangeNode:
		// The pipe is evaluated in the outer scope (dot is still the parent).
		if n.Pipe != nil {
			walkPipe(n.Pipe, references, visited, n.Pos, scopeDepth)
		}
		// The body has dot rebound to each element.
		walkNodes(n.List, references, visited, scopeDepth+1)
		// The else clause runs when the collection is empty; dot is NOT rebound.
		if n.ElseList != nil {
			walkNodes(n.ElseList, references, visited, scopeDepth)
		}

	case *parse.WithNode:
		// The pipe is evaluated in the outer scope (dot is still the parent).
		if n.Pipe != nil {
			walkPipe(n.Pipe, references, visited, n.Pos, scopeDepth)
		}
		// The body has dot rebound to the pipe value.
		walkNodes(n.List, references, visited, scopeDepth+1)
		// The else clause runs when the value is falsy; dot is NOT rebound.
		if n.ElseList != nil {
			walkNodes(n.ElseList, references, visited, scopeDepth)
		}

	case *parse.TemplateNode:
		if n.Pipe != nil {
			walkPipe(n.Pipe, references, visited, n.Pos, scopeDepth)
		}
	}
}

// walkPipe walks a pipe node to extract field references
func walkPipe(pipe *parse.PipeNode, references *[]TemplateReference, visited map[string]int, pos parse.Pos, scopeDepth int) {
	if pipe == nil {
		return
	}

	for _, cmd := range pipe.Cmds {
		walkCommand(cmd, references, visited, pos, scopeDepth)
	}
}

// walkCommand walks a command node to extract field references
func walkCommand(cmd *parse.CommandNode, references *[]TemplateReference, visited map[string]int, pos parse.Pos, scopeDepth int) {
	if cmd == nil {
		return
	}

	if path, ok := extractIndexRootPath(cmd, scopeDepth); ok {
		if !isTemplateVariable(path) {
			addOrUpgradeRef(references, visited, path, fmt.Sprintf("pos:%d", pos), false)
		}
		for _, arg := range cmd.Args[2:] {
			walkArg(arg, references, visited, pos, scopeDepth)
		}
		return
	}

	for _, arg := range cmd.Args {
		walkArg(arg, references, visited, pos, scopeDepth)
	}
}

// extractIndexRootPath recognizes built-in `index` lookups against the root
// template context (`index . "foo"`, `index (.) "foo"`, `index $ "foo"`,
// `index ._ "foo"`, `index ($._) "foo"`, `index .__actions "foo"`,
// `index $.__actions "foo"`). When the first key is non-literal (e.g.
// `index ._ $k` or `index . $k`), it emits an internal `.__dynamic_*` marker
// so callers can treat dynamic root-map lookups conservatively without
// registering synthetic resolver names in lint or dependency extractors.
func extractIndexRootPath(cmd *parse.CommandNode, scopeDepth int) (string, bool) {
	if len(cmd.Args) < 3 {
		return "", false
	}
	ident, ok := cmd.Args[0].(*parse.IdentifierNode)
	if !ok || ident.Ident != "index" {
		return "", false
	}
	var keys []string
	for _, arg := range cmd.Args[2:] {
		sn, isStr := arg.(*parse.StringNode)
		if !isStr || sn.Text == "" {
			break
		}
		keys = append(keys, sn.Text)
	}

	switch target := unwrapSinglePipeArg(cmd.Args[1]).(type) {
	case *parse.DotNode:
		if scopeDepth == 0 {
			if len(keys) == 0 {
				return ".__dynamic_root", true
			}
			return "." + strings.Join(keys, "."), true
		}
	case *parse.FieldNode:
		if scopeDepth == 0 && len(target.Ident) == 1 {
			switch target.Ident[0] {
			case "_":
				if len(keys) == 0 {
					return ".__dynamic_resolvers", true
				}
				return "._." + strings.Join(keys, "."), true
			case "__actions":
				if len(keys) == 0 {
					return ".__dynamic_actions", true
				}
				return ".__actions." + strings.Join(keys, "."), true
			}
		}
	case *parse.VariableNode:
		if len(target.Ident) == 1 && target.Ident[0] == "$" {
			if len(keys) == 0 {
				return ".__dynamic_root", true
			}
			return "." + strings.Join(keys, "."), true
		}
		if len(target.Ident) == 2 && target.Ident[0] == "$" {
			switch target.Ident[1] {
			case "_":
				if len(keys) == 0 {
					return ".__dynamic_resolvers", true
				}
				return "._." + strings.Join(keys, "."), true
			case "__actions":
				if len(keys) == 0 {
					return ".__dynamic_actions", true
				}
				return ".__actions." + strings.Join(keys, "."), true
			}
		}
	}
	return "", false
}

// addOrUpgradeRef adds a new reference or upgrades an existing scoped
// reference to unscoped when the same path is encountered at root scope.
func addOrUpgradeRef(references *[]TemplateReference, visited map[string]int, path, position string, scoped bool) {
	if idx, ok := visited[path]; ok {
		// Path already seen. If the existing ref is scoped but this one is not,
		// upgrade to unscoped so dependency extractors don't miss it.
		if !scoped && (*references)[idx].Scoped {
			(*references)[idx].Scoped = false
		}

		return
	}

	visited[path] = len(*references)
	*references = append(*references, TemplateReference{
		Path:     path,
		Position: position,
		Scoped:   scoped,
	})
}

// walkArg walks an argument node to extract field references.
// When scopeDepth > 0, references are marked as Scoped because dot has been
// rebound by a {{ with }} or {{ range }} block.
func walkArg(arg parse.Node, references *[]TemplateReference, visited map[string]int, pos parse.Pos, scopeDepth int) {
	scoped := scopeDepth > 0

	switch n := arg.(type) {
	case *parse.FieldNode:
		// This is a field reference like .User.Name or .Items
		path := buildFieldPath(n.Ident)
		if !isTemplateVariable(path) {
			addOrUpgradeRef(references, visited, path, fmt.Sprintf("pos:%d", pos), scoped)
		}

	case *parse.VariableNode:
		// Variable nodes represent $, $.Field, $var, $var.Field.
		// $ (root variable) refers to the root data even inside with/range,
		// so $.Field references are recorded as unscoped data references.
		// Other variables ($var, $var.Field) are user-defined pipeline
		// variables and are not data references.
		if len(n.Ident) >= 2 && n.Ident[0] == "$" {
			path := "." + strings.Join(n.Ident[1:], ".")
			if !isTemplateVariable(path) {
				addOrUpgradeRef(references, visited, path, fmt.Sprintf("pos:%d", pos), false)
			}
		}

	case *parse.ChainNode:
		// Handle chained field access
		if n.Node != nil {
			walkArg(n.Node, references, visited, pos, scopeDepth)
		}
		if len(n.Field) > 0 {
			base := unwrapSinglePipeArg(n.Node)
			// Check if the chain is rooted at a variable node (($var).Field, ($).Field, ($._).Field).
			if vn, ok := base.(*parse.VariableNode); ok {
				if len(vn.Ident) >= 1 && vn.Ident[0] == "$" {
					// $ always refers to the root data, even inside with/range,
					// so ($).resolver and ($._).resolver must be recorded as unscoped.
					parts := make([]string, 0, len(vn.Ident)-1+len(n.Field))
					parts = append(parts, vn.Ident[1:]...)
					parts = append(parts, n.Field...)
					path := "." + strings.Join(parts, ".")
					if !isTemplateVariable(path) {
						addOrUpgradeRef(references, visited, path, fmt.Sprintf("pos:%d", pos), false)
					}
				}
				// For any other variable ($var.Field), skip entirely -- these
				// are user-defined pipeline variables, not data references.
				break
			}

			// Check if the chain is rooted at an index lookup pipe, e.g.
			// (index .__actions "create-app").results.appId.
			if pn, ok := n.Node.(*parse.PipeNode); ok && len(pn.Cmds) == 1 {
				if idxPath, isIdx := extractIndexRootPath(pn.Cmds[0], scopeDepth); isIdx {
					if !strings.HasPrefix(idxPath, ".__dynamic_") {
						path := idxPath + "." + strings.Join(n.Field, ".")
						if !isTemplateVariable(path) {
							addOrUpgradeRef(references, visited, path, fmt.Sprintf("pos:%d", pos), false)
						}
					}
					break
				}
			}

			// Extract the base path from the chain's base node
			basePath := extractBasePath(base)
			if basePath == "." {
				basePath = ""
			}
			path := basePath + "." + strings.Join(n.Field, ".")
			if !isTemplateVariable(path) {
				addOrUpgradeRef(references, visited, path, fmt.Sprintf("pos:%d", pos), scoped)
			}
		}

	case *parse.PipeNode:
		// Handle nested pipes
		walkPipe(n, references, visited, pos, scopeDepth)
	}
}

// buildFieldPath constructs a dot-notation path from field identifiers
func buildFieldPath(idents []string) string {
	if len(idents) == 0 {
		return ""
	}
	return "." + strings.Join(idents, ".")
}

// extractBasePath extracts the base path from a node (for chained fields)
func extractBasePath(node parse.Node) string {
	switch n := node.(type) {
	case *parse.FieldNode:
		return buildFieldPath(n.Ident)
	case *parse.VariableNode:
		// Variable nodes start with $ - not data references
		return ""
	case *parse.DotNode:
		return "."
	default:
		return ""
	}
}

// isTemplateVariable checks if a path is a template variable (starts with $)
func isTemplateVariable(path string) bool {
	return strings.HasPrefix(path, "$")
}
