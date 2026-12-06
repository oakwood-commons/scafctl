// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

// MissingStateLoadParams returns the deduplicated, sorted list of CLI
// parameters missing at state-load time, covering both direct __params.*
// references in state.enabled / state.load.inputs and Phase A pre-load
// resolvers.
func MissingStateLoadParams(
	ctx context.Context,
	sol *solution.Solution,
	stateCfg *state.Config,
	allResolvers []*resolver.Resolver,
	lookup resolver.DescriptorLookup,
	params map[string]any,
) []string {
	if stateCfg == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var missing []string
	add := func(k string) {
		if k == "" {
			return
		}
		if _, dup := seen[k]; dup {
			return
		}
		seen[k] = struct{}{}
		missing = append(missing, k)
	}

	for _, k := range state.MissingParams(ctx, stateCfg, params) {
		add(k)
	}

	if phaseA := execute.StatePhaseAResolvers(sol, stateCfg, allResolvers, lookup); len(phaseA) > 0 {
		phaseAMissing, _ := MissingParameters(ctx, phaseA, params)
		for _, k := range phaseAMissing {
			add(k)
		}
	}

	sort.Strings(missing)
	return missing
}
