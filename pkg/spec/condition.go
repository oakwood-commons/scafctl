// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"context"
	"maps"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
)

// Condition is an alias for celexp.Condition, representing a conditional
// execution clause backed by a boolean CEL expression.
type Condition = celexp.Condition

// EvaluateCondition evaluates c with authoritative __request metadata bound in
// additionalVars and stripped from the root _ map, delegating boolean checking
// and nil-expression fail-closed behavior to celexp.Condition.
func EvaluateCondition(ctx context.Context, c *Condition, resolverData, additionalVars map[string]any) (bool, error) {
	if c == nil || c.Expr == nil {
		return false, celexp.ErrNoCondition
	}

	evalVars := additionalVars
	if _, hasReq := additionalVars[celexp.VarRequest]; !hasReq {
		reqMeta := ResolveRequestMetadata(ctx, resolverData)
		if additionalVars != nil {
			evalVars = maps.Clone(additionalVars)
		} else {
			evalVars = make(map[string]any, 1)
		}
		evalVars[celexp.VarRequest] = reqMeta
	}

	evalData := resolverData
	if _, hasReq := resolverData[celexp.VarRequest]; hasReq {
		evalData = maps.Clone(resolverData)
		delete(evalData, celexp.VarRequest)
	}

	return c.EvaluateWithAdditionalVars(ctx, evalData, evalVars)
}
