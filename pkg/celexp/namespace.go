// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package celexp

import (
	"context"
	"strings"

	"github.com/google/cel-go/cel"
	exprpb "google.golang.org/genproto/googleapis/api/expr/v1alpha1"
)

// ExpressionReferencesWholeNamespace reports whether a CEL expression accesses
// the "_" resolver map as a whole or via a dynamic key (for example
// json.marshal(_), _.env == 'prod' ? _ : {}, or _[_.lookup]) rather than solely
// through static field/key accesses (_.name, _["name"], _.?name, _[?"name"]).
func ExpressionReferencesWholeNamespace(exprStr string) bool {
	if !strings.Contains(exprStr, "_") {
		return false
	}
	env, err := NewParseEnv(context.Background())
	if err != nil {
		return false
	}
	parsed, issues := env.Parse(exprStr)
	if issues != nil && issues.Err() != nil {
		return false
	}
	parsedExpr, err := cel.AstToParsedExpr(parsed)
	if err != nil {
		return false
	}
	return astReferencesWholeUnderscore(parsedExpr.GetExpr(), nil)
}

func astReferencesWholeUnderscore(expr *exprpb.Expr, shadowed map[string]bool) bool {
	if expr == nil {
		return false
	}
	switch expr.GetExprKind().(type) {
	case *exprpb.Expr_IdentExpr:
		name := expr.GetIdentExpr().GetName()
		return name == "_" && !shadowed["_"]
	case *exprpb.Expr_SelectExpr:
		op := expr.GetSelectExpr().GetOperand()
		if op != nil && op.GetIdentExpr() != nil && op.GetIdentExpr().GetName() == "_" && !shadowed["_"] {
			return false
		}
		return astReferencesWholeUnderscore(op, shadowed)
	case *exprpb.Expr_CallExpr:
		call := expr.GetCallExpr()
		fn := call.GetFunction()
		args := call.GetArgs()
		if (fn == "_[_]" || fn == "_[?_]" || fn == "_?._") && len(args) == 2 {
			if args[0].GetIdentExpr() != nil && args[0].GetIdentExpr().GetName() == "_" && !shadowed["_"] {
				if c := args[1].GetConstExpr(); c != nil {
					if _, isStr := c.GetConstantKind().(*exprpb.Constant_StringValue); isStr {
						return false
					}
				}
			}
		}
		if astReferencesWholeUnderscore(call.GetTarget(), shadowed) {
			return true
		}
		for _, arg := range args {
			if astReferencesWholeUnderscore(arg, shadowed) {
				return true
			}
		}
	case *exprpb.Expr_ListExpr:
		for _, elem := range expr.GetListExpr().GetElements() {
			if astReferencesWholeUnderscore(elem, shadowed) {
				return true
			}
		}
	case *exprpb.Expr_StructExpr:
		for _, entry := range expr.GetStructExpr().GetEntries() {
			if astReferencesWholeUnderscore(entry.GetMapKey(), shadowed) ||
				astReferencesWholeUnderscore(entry.GetValue(), shadowed) {
				return true
			}
		}
	case *exprpb.Expr_ComprehensionExpr:
		comp := expr.GetComprehensionExpr()
		if astReferencesWholeUnderscore(comp.GetIterRange(), shadowed) ||
			astReferencesWholeUnderscore(comp.GetAccuInit(), shadowed) {
			return true
		}
		local := make(map[string]bool, len(shadowed)+3)
		for k, v := range shadowed {
			local[k] = v
		}
		if v := comp.GetIterVar(); v != "" {
			local[v] = true
		}
		if v := comp.GetIterVar2(); v != "" {
			local[v] = true
		}
		if v := comp.GetAccuVar(); v != "" {
			local[v] = true
		}
		return astReferencesWholeUnderscore(comp.GetLoopCondition(), local) ||
			astReferencesWholeUnderscore(comp.GetLoopStep(), local) ||
			astReferencesWholeUnderscore(comp.GetResult(), local)
	}
	return false
}
