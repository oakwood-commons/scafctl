// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"errors"
	"sort"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func strptr(s string) *string { return &s }

func exprPtr(expr string) *celexp.Expression {
	e := celexp.Expression(expr)
	return &e
}

// staticResolver builds a state-independent resolver.
func staticResolver(name string) *resolver.Resolver {
	return &resolver.Resolver{
		Name:    name,
		Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*resolver.ValueRef{"value": {Literal: "x"}}}}},
	}
}

// stateReadingResolver builds a resolver that reads the state snapshot.
func stateReadingResolver(name string) *resolver.Resolver {
	return &resolver.Resolver{
		Name:    name,
		Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: ReadProviderName}}},
	}
}

// rslvrRef builds a ValueRef that references another resolver by name.
func rslvrRef(name string) *spec.ValueRef {
	return &spec.ValueRef{Resolver: strptr(name)}
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestBuildPartition(t *testing.T) {
	resolvers := []*resolver.Resolver{
		staticResolver("independent"),
		stateReadingResolver("reads_state"),
	}
	part := BuildPartition(resolvers, nil, nil, ReadProviderName)

	assert.True(t, part.IsKnown("independent"))
	assert.True(t, part.IsKnown("reads_state"))
	assert.False(t, part.IsKnown("missing"))

	assert.False(t, part.IsStateDependent("independent"))
	assert.True(t, part.IsStateDependent("reads_state"))
}

func TestPartition_NilSafe(t *testing.T) {
	var part *Partition
	assert.False(t, part.IsKnown("anything"))
	assert.False(t, part.IsStateDependent("anything"))
}

func TestValidateStateRefs_AllowsStateIndependent(t *testing.T) {
	resolvers := []*resolver.Resolver{staticResolver("app_name")}
	part := BuildPartition(resolvers, nil, nil, ReadProviderName)

	cfg := &Config{
		Enabled: &spec.ValueRef{Literal: true},
		Load: &LoadConfig{
			Provider: "file",
			Inputs:   map[string]*spec.ValueRef{"path": rslvrRef("app_name")},
		},
	}

	assert.NoError(t, ValidateStateRefs(cfg, part))
}

func TestValidateStateRefs_DeferredValidationWholeNamespaceDoesNotCreateStateCycle(t *testing.T) {
	statePath := staticResolver("statePath")
	statePath.Validate = &resolver.ValidatePhase{
		When: &resolver.Condition{Expr: exprPtr("size(_) > 0")},
		With: []resolver.ProviderValidation{{
			Provider: "validation",
			Inputs:   map[string]*resolver.ValueRef{"expression": {Literal: "size(_) > 0"}},
		}},
	}

	resolvers := []*resolver.Resolver{
		statePath,
		stateReadingResolver("saved"),
	}
	part := BuildPartition(resolvers, nil, nil, ReadProviderName)

	assert.False(t, part.IsStateDependent("statePath"))
	assert.True(t, part.IsStateDependent("saved"))

	cfg := &Config{
		Enabled: &spec.ValueRef{Literal: true},
		Load: &LoadConfig{
			Provider: "file",
			Inputs:   map[string]*spec.ValueRef{"path": rslvrRef("statePath")},
		},
	}

	require.NoError(t, ValidateStateRefs(cfg, part))
	assert.Equal(t, []string{"statePath"}, sortedKeys(PhaseARoots(cfg, part)))
}

func TestValidateStateRefs_RejectsStateDependent(t *testing.T) {
	resolvers := []*resolver.Resolver{stateReadingResolver("saved")}
	part := BuildPartition(resolvers, nil, nil, ReadProviderName)

	cfg := &Config{
		Enabled: rslvrRef("saved"),
		Load:    &LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": {Literal: "s.json"}}},
	}

	err := ValidateStateRefs(cfg, part)
	require.Error(t, err)
	var cycleErr *CycleError
	require.True(t, errors.As(err, &cycleErr))
	assert.Equal(t, "state.enabled", cycleErr.Location)
	assert.Equal(t, []string{"saved"}, cycleErr.Refs)
}

func TestValidateStateRefs_RejectsUnknown(t *testing.T) {
	resolvers := []*resolver.Resolver{staticResolver("known")}
	part := BuildPartition(resolvers, nil, nil, ReadProviderName)

	cfg := &Config{
		Enabled: &spec.ValueRef{Literal: true},
		Load:    &LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": rslvrRef("typo")}},
	}

	err := ValidateStateRefs(cfg, part)
	require.Error(t, err)
	var unknownErr *UnknownStateRefError
	require.True(t, errors.As(err, &unknownErr))
	assert.Equal(t, "state.load.inputs.path", unknownErr.Location)
	assert.Equal(t, []string{"typo"}, unknownErr.Refs)
}

func TestValidateStateRefs_UnknownTakesPriorityOverDependent(t *testing.T) {
	// A single field references both an unknown and a state-dependent resolver;
	// the unknown reference is reported first.
	resolvers := []*resolver.Resolver{stateReadingResolver("saved")}
	part := BuildPartition(resolvers, nil, nil, ReadProviderName)

	cfg := &Config{
		Enabled: &spec.ValueRef{Expr: exprPtr("_.saved + _.ghost")},
		Load:    &LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": {Literal: "s.json"}}},
	}

	err := ValidateStateRefs(cfg, part)
	require.Error(t, err)
	var unknownErr *UnknownStateRefError
	require.True(t, errors.As(err, &unknownErr), "unknown ref should take priority: got %T", err)
	assert.Equal(t, []string{"ghost"}, unknownErr.Refs)
}

func TestPhaseARoots(t *testing.T) {
	resolvers := []*resolver.Resolver{
		staticResolver("app_name"),
		staticResolver("region"),
		stateReadingResolver("saved"),
	}
	part := BuildPartition(resolvers, nil, nil, ReadProviderName)

	cfg := &Config{
		Enabled: rslvrRef("region"),
		Load: &LoadConfig{
			Provider: "file",
			Inputs:   map[string]*spec.ValueRef{"path": rslvrRef("app_name")},
		},
	}

	roots := PhaseARoots(cfg, part)
	assert.Equal(t, []string{"app_name", "region"}, sortedKeys(roots))
}

func TestPhaseARoots_ExcludesStateDependentAndUnknown(t *testing.T) {
	resolvers := []*resolver.Resolver{
		staticResolver("ok"),
		stateReadingResolver("saved"),
	}
	part := BuildPartition(resolvers, nil, nil, ReadProviderName)

	cfg := &Config{
		Enabled: &spec.ValueRef{Expr: exprPtr("_.ok")},
		Load: &LoadConfig{
			Provider: "file",
			// "saved" is state-dependent and "ghost" is unknown; neither is a root.
			Inputs: map[string]*spec.ValueRef{"path": {Expr: exprPtr("_.saved + _.ghost")}},
		},
	}

	roots := PhaseARoots(cfg, part)
	assert.Equal(t, []string{"ok"}, sortedKeys(roots))
}

// TestStateRefs_SaveTargetsAreNotLoadTime verifies that save-target fields are
// outside the pre-load analysis: they resolve at save time, so they may
// reference any resolver -- including a state-dependent or not-yet-run one --
// and never become Phase-A roots. It also covers a config without a load block.
func TestStateRefs_SaveTargetsAreNotLoadTime(t *testing.T) {
	resolvers := []*resolver.Resolver{
		staticResolver("region"),
		stateReadingResolver("saved"),
	}
	part := BuildPartition(resolvers, nil, nil, ReadProviderName)

	cfg := &Config{
		Enabled: rslvrRef("region"),
		Save: []SaveTarget{{
			Provider: "file",
			Enabled:  rslvrRef("saved"),
			Inputs:   map[string]*spec.ValueRef{"path": {Expr: exprPtr("_.saved + _.ghost")}},
		}},
	}

	assert.NoError(t, ValidateStateRefs(cfg, part), "save targets are never validated as load-time fields")
	assert.Equal(t, []string{"region"}, sortedKeys(PhaseARoots(cfg, part)))
}

func TestExtractConfigResolverRefs(t *testing.T) {
	t.Parallel()

	t.Run("nil or empty config returns nil", func(t *testing.T) {
		t.Parallel()
		assert.Nil(t, ExtractConfigResolverRefs(nil))
		assert.Nil(t, ExtractConfigResolverRefs(&Config{Enabled: &spec.ValueRef{Literal: true}}))
	})

	t.Run("extracts from enabled, load inputs, save enabled, save inputs, and extends load", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Enabled: rslvrRef("stateEnabled"),
			Load: &LoadConfig{
				Provider: "file",
				Inputs: map[string]*spec.ValueRef{
					"path": {Expr: exprPtr(`_.loadDir + "/state.json"`)},
				},
			},
			Save: []SaveTarget{
				{
					Extends: ExtendsLoad,
					Enabled: rslvrRef("saveGate"),
				},
				{
					Provider: "file",
					Inputs: map[string]*spec.ValueRef{
						"path": rslvrRef("auditPath"),
					},
				},
			},
		}

		assert.Equal(t, []string{"auditPath", "loadDir", "saveGate", "stateEnabled"}, ExtractConfigResolverRefs(cfg))
	})

	t.Run("ignores statically disabled save targets and inert literal strings in load and save inputs", func(t *testing.T) {
		t.Parallel()
		assert.Nil(t, ExtractConfigResolverRefs(&Config{
			Enabled: &spec.ValueRef{Literal: false},
			Load:    &LoadConfig{Provider: "file", Inputs: map[string]*spec.ValueRef{"path": rslvrRef("broken")}},
		}))

		cfg := &Config{
			Load: &LoadConfig{
				Provider: "file",
				Inputs: map[string]*spec.ValueRef{
					"path": {Literal: "./{{ .brokenLoad }}.json"},
					"meta": {Literal: map[string]any{
						"inert":   "_.brokenLoadExpr",
						"wrapped": map[string]any{"rslvr": "activeLoadDep"},
					}},
				},
			},
			Save: []SaveTarget{
				{
					Provider: "file",
					Enabled:  &spec.ValueRef{Literal: false},
					Inputs:   map[string]*spec.ValueRef{"path": rslvrRef("disabledTargetDep")},
				},
				{
					Provider: "file",
					Enabled:  &spec.ValueRef{Expr: exprPtr("false")},
					Inputs:   map[string]*spec.ValueRef{"path": rslvrRef("disabledExprTargetDep")},
				},
				{
					Provider: "file",
					Inputs: map[string]*spec.ValueRef{
						"path": {Literal: "./{{ .brokenSave }}.json"},
						"nested": {Literal: []any{
							"_.brokenSaveExpr",
							map[string]any{"rslvr": "activeSaveDep"},
						}},
					},
				},
			},
		}
		assert.Equal(t, []string{"activeLoadDep", "activeSaveDep"}, ExtractConfigResolverRefs(cfg))
		assert.False(t, ConfigReferencesWholeNamespace(cfg))

		wholeCfg := &Config{
			Save: []SaveTarget{{
				Provider: "file",
				Inputs: map[string]*spec.ValueRef{
					"meta": {Expr: exprPtr("size(_)")},
				},
			}},
		}
		assert.True(t, ConfigReferencesWholeNamespace(wholeCfg))

		// Verify ValidateStateRefs and PhaseARoots also ignore inert load-path
		// literals, skip statically disabled state.enabled, and handle whole-namespace load refs.
		part := BuildPartition([]*resolver.Resolver{staticResolver("indep")}, nil, nil, ReadProviderName)
		literalLoadCfg := &Config{
			Load: &LoadConfig{
				Provider: "file",
				Inputs:   map[string]*spec.ValueRef{"path": {Literal: "./{{ .broken }}.json"}},
			},
		}
		assert.NoError(t, ValidateStateRefs(literalLoadCfg, part))
		assert.Empty(t, PhaseARoots(literalLoadCfg, part))

		wholeLoadCfg := &Config{
			Enabled: &spec.ValueRef{Expr: exprPtr("size(_) > 0")},
		}
		assert.NoError(t, ValidateStateRefs(wholeLoadCfg, part))
		assert.Equal(t, []string{"indep"}, sortedKeys(PhaseARoots(wholeLoadCfg, part)))
	})
}
