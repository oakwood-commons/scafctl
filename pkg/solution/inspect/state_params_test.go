// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/stretchr/testify/assert"
)

func TestMissingStateLoadParams(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	assert.Nil(t, MissingStateLoadParams(ctx, nil, nil, nil, nil, nil))

	envResolver := &resolver.Resolver{
		Name: "env",
		Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{
				{
					Provider: "parameter",
					Inputs: map[string]*spec.ValueRef{
						"key": {Literal: "env"},
					},
				},
			},
		},
	}
	keyName := "env"
	regionExpr := celexp.Expression("__params.region")
	stateCfg := &state.Config{
		Load: &state.LoadConfig{
			Inputs: map[string]*spec.ValueRef{
				"env":    {Resolver: &keyName},
				"region": {Expr: &regionExpr},
			},
		},
	}
	sol := &solution.Solution{}

	missing := MissingStateLoadParams(ctx, sol, stateCfg, []*resolver.Resolver{envResolver}, nil, map[string]any{})
	assert.Equal(t, []string{"env", "region"}, missing)

	missingAfter := MissingStateLoadParams(ctx, sol, stateCfg, []*resolver.Resolver{envResolver}, nil, map[string]any{"env": "prod", "region": "us-east"})
	assert.Empty(t, missingAfter)
}
