// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package resolver_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/executionregistry"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type provenanceTestProvider struct {
	name    string
	version string
	execFn  func(ctx context.Context, inputs map[string]any) (*provider.Output, error)
}

func (p *provenanceTestProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         p.name,
		APIVersion:   "v1",
		Version:      semver.MustParse(p.version),
		Description:  "test provider for provenance verification",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: {
				Type:       "object",
				Properties: map[string]*jsonschema.Schema{"result": {Type: "string"}},
			},
		},
	}
}

func (p *provenanceTestProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	if p.execFn != nil {
		inputs, _ := input.(map[string]any)
		return p.execFn(ctx, inputs)
	}
	return &provider.Output{Data: "ok"}, nil
}

type resolverTestArtifact struct {
	name    string
	catalog string
	version string
	reg     string
	built   bool
}

func (a resolverTestArtifact) ArtifactName() string      { return a.name }
func (a resolverTestArtifact) CatalogName() string       { return a.catalog }
func (a resolverTestArtifact) VersionConstraint() string { return a.version }
func (a resolverTestArtifact) Registry() string          { return a.reg }
func (a resolverTestArtifact) HasBuilt() bool            { return a.built }

func provenanceExpr(s string) *spec.ValueRef {
	e := celexp.Expression(s)
	return &spec.ValueRef{Expr: &e}
}

func TestExecutor_ProviderProvenance_BuiltinAndExternal(t *testing.T) {
	provider.GlobalMetrics.Reset()
	provider.GlobalMetrics.Enable()
	t.Cleanup(func() {
		provider.GlobalMetrics.Reset()
		provider.GlobalMetrics.Disable()
	})

	shared := provider.NewCompositeRegistry()
	require.NoError(t, shared.RegisterBase(&provenanceTestProvider{
		name:    "static",
		version: "1.0.0",
		execFn: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	}))
	// Self-reported descriptor version is 0.1.0 while catalog registration pins 2.4.1.
	require.NoError(t, shared.RegisterExternal(
		&provenanceTestProvider{
			name:    "ext-fetch",
			version: "0.1.0",
			execFn: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
				assert.Equal(t, "2.4.1", provider.ResolvedVersionFromContext(ctx))
				return &provider.Output{Data: inputs["endpoint"]}, nil
			},
		},
		provider.WithCatalogName("team-catalog"),
		provider.WithRegistrationVersion(semver.MustParse("2.4.1")),
	))

	execReg := executionregistry.NewExecutionRegistry(shared, map[string]resolverTestArtifact{
		"ext-fetch": {
			name:    "ext-fetch",
			catalog: "team-catalog",
			version: "^2.0.0",
		},
	})

	exec := resolver.NewExecutor(execReg)
	resolvers := []*resolver.Resolver{
		{
			Name: "env",
			Type: resolver.TypeString,
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "static",
					Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "prod"}},
				}},
			},
		},
		{
			Name: "remote",
			Type: resolver.TypeString,
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "ext-fetch",
					Inputs:   map[string]*resolver.ValueRef{"endpoint": {Literal: "https://api.example.com"}},
				}},
			},
		},
	}

	ctx, err := exec.Execute(context.Background(), resolvers, nil)
	require.NoError(t, err)

	rCtx, ok := resolver.FromContext(ctx)
	require.True(t, ok)

	envRes, ok := rCtx.GetResult("env")
	require.True(t, ok)
	assert.Equal(t, "static", envRes.Provider)
	assert.Equal(t, "1.0.0", envRes.ProviderVersion)
	assert.Equal(t, provider.SourceBuiltin, envRes.ProviderSource)

	remoteRes, ok := rCtx.GetResult("remote")
	require.True(t, ok)
	assert.Equal(t, "ext-fetch", remoteRes.Provider)
	assert.Equal(t, "2.4.1", remoteRes.ProviderVersion)
	assert.Equal(t, "team-catalog", remoteRes.ProviderSource)

	allMetrics := provider.GlobalMetrics.GetAllMetrics()
	require.Contains(t, allMetrics, "static")
	assert.Equal(t, "1.0.0", allMetrics["static"].Version)
	require.Contains(t, allMetrics, "ext-fetch")
	assert.Equal(t, "2.4.1", allMetrics["ext-fetch"].Version)
}

func TestExecutor_ProviderProvenance_FallbackCallFailedAndSeeded(t *testing.T) {
	t.Parallel()

	mkRegistry := func(t *testing.T) *provider.Registry {
		t.Helper()
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&provenanceTestProvider{
			name:    "http",
			version: "1.0.0",
			execFn: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
				if inputs["fail"] == true {
					return nil, errors.New("connection refused")
				}
				return &provider.Output{Data: inputs["url"]}, nil
			},
		}))
		require.NoError(t, reg.Register(&provenanceTestProvider{
			name:    "static",
			version: "1.0.0",
			execFn: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
				return &provider.Output{Data: inputs["value"]}, nil
			},
		}))
		return reg
	}

	t.Run("fallback chain records winning step provider", func(t *testing.T) {
		t.Parallel()
		reg := mkRegistry(t)
		exec := resolver.NewExecutor(reg)
		resolvers := []*resolver.Resolver{
			{
				Name: "cfg",
				Type: resolver.TypeString,
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{
							Provider: "http",
							Inputs:   map[string]*resolver.ValueRef{"fail": {Literal: true}},
							OnError:  resolver.ErrorBehaviorContinue,
						},
						{
							Provider: "static",
							Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "fallback-ok"}},
						},
					},
				},
			},
		}

		ctx, err := exec.Execute(context.Background(), resolvers, nil)
		require.NoError(t, err)
		rCtx, _ := resolver.FromContext(ctx)
		res, ok := rCtx.GetResult("cfg")
		require.True(t, ok)
		assert.Equal(t, "static", res.Provider)
		assert.Equal(t, "1.0.0", res.ProviderVersion)
		assert.Equal(t, provider.SourceBuiltin, res.ProviderSource)
		require.Len(t, res.FailedAttempts, 1)
		assert.Equal(t, "http", res.FailedAttempts[0].Provider)
	})

	t.Run("call-backed resolver records underlying call provider", func(t *testing.T) {
		t.Parallel()
		reg := mkRegistry(t)
		calls := map[string]*spec.Call{
			"fetchUrl": {
				Provider: "http",
				Args:     map[string]*spec.ArgDef{"u": {Type: spec.TypeString}},
				Inputs:   map[string]*spec.ValueRef{"url": provenanceExpr(`_.args.u`)},
			},
		}
		exec := resolver.NewExecutor(reg, resolver.WithCalls(calls))
		resolvers := []*resolver.Resolver{
			{
				Name: "api",
				Type: resolver.TypeString,
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						CallRef: spec.CallRef{
							Call: "fetchUrl",
							Args: map[string]*spec.ValueRef{"u": {Literal: "https://example.org"}},
						},
					}},
				},
			},
		}

		ctx, err := exec.Execute(context.Background(), resolvers, nil)
		require.NoError(t, err)
		rCtx, _ := resolver.FromContext(ctx)
		res, ok := rCtx.GetResult("api")
		require.True(t, ok)
		assert.Equal(t, "http", res.Provider)
		assert.Equal(t, "1.0.0", res.ProviderVersion)
		assert.Equal(t, provider.SourceBuiltin, res.ProviderSource)
	})

	t.Run("failed resolver records attempted provider provenance", func(t *testing.T) {
		t.Parallel()
		reg := mkRegistry(t)
		exec := resolver.NewExecutor(reg)
		resolvers := []*resolver.Resolver{
			{
				Name: "broken",
				Type: resolver.TypeString,
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "http",
						Inputs:   map[string]*resolver.ValueRef{"fail": {Literal: true}},
					}},
				},
			},
		}

		ctx, err := exec.Execute(context.Background(), resolvers, nil)
		require.Error(t, err)
		rCtx, ok := resolver.FromContext(ctx)
		require.True(t, ok)
		res, ok := rCtx.GetResult("broken")
		require.True(t, ok)
		assert.Equal(t, resolver.ExecutionStatusFailed, res.Status)
		assert.Equal(t, "http", res.Provider)
		assert.Equal(t, "1.0.0", res.ProviderVersion)
		assert.Equal(t, provider.SourceBuiltin, res.ProviderSource)
	})

	t.Run("seeded result populates missing provenance from registry", func(t *testing.T) {
		t.Parallel()
		reg := mkRegistry(t)
		exec := resolver.NewExecutor(reg, resolver.WithSeededResults(map[string]*resolver.ExecutionResult{
			"seeded": {Value: "cached", Status: resolver.ExecutionStatusSuccess},
		}))
		resolvers := []*resolver.Resolver{
			{
				Name: "seeded",
				Type: resolver.TypeString,
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "static",
						Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "unused"}},
					}},
				},
			},
		}

		ctx, err := exec.Execute(context.Background(), resolvers, nil)
		require.NoError(t, err)
		rCtx, _ := resolver.FromContext(ctx)
		res, ok := rCtx.GetResult("seeded")
		require.True(t, ok)
		assert.Equal(t, "static", res.Provider)
		assert.Equal(t, "1.0.0", res.ProviderVersion)
		assert.Equal(t, provider.SourceBuiltin, res.ProviderSource)
	})
}

func TestExecutor_ProviderProvenance_SnapshotIsolationAndPinnedAliases(t *testing.T) {
	provider.GlobalMetrics.Reset()
	provider.GlobalMetrics.Enable()
	t.Cleanup(func() {
		provider.GlobalMetrics.Reset()
		provider.GlobalMetrics.Disable()
	})

	t.Run("concurrent registration mid-invocation keeps invoked version snapshot", func(t *testing.T) {
		for _, mode := range []string{"direct", "forEach", "call", "callForEach"} {
			t.Run(mode, func(t *testing.T) {
				provider.GlobalMetrics.Reset()
				shared := provider.NewCompositeRegistry()

				registerNewer := func() {
					_ = shared.RegisterExternal(
						&provenanceTestProvider{name: "ext-range", version: "0.1.0"},
						provider.WithCatalogName("team-catalog"),
						provider.WithRegistrationVersion(semver.MustParse("1.5.0")),
					)
				}

				require.NoError(t, shared.RegisterExternal(
					&provenanceTestProvider{
						name:    "ext-range",
						version: "0.1.0",
						execFn: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
							registerNewer()
							assert.Equal(t, "1.4.2", provider.ResolvedVersionFromContext(ctx))
							return &provider.Output{Data: inputs["val"]}, nil
						},
					},
					provider.WithCatalogName("team-catalog"),
					provider.WithRegistrationVersion(semver.MustParse("1.4.2")),
				))

				execReg := executionregistry.NewExecutionRegistry(shared, map[string]resolverTestArtifact{
					"ext-range": {name: "ext-range", catalog: "team-catalog", version: "^1.0.0"},
				})

				calls := map[string]*spec.Call{
					"runExt": {
						Provider: "ext-range",
						Args:     map[string]*spec.ArgDef{"v": {Type: spec.TypeString}},
						Inputs:   map[string]*spec.ValueRef{"val": provenanceExpr(`_.args.v`)},
					},
				}

				var src resolver.ProviderSource
				resType := resolver.TypeString
				switch mode {
				case "direct":
					src = resolver.ProviderSource{
						Provider: "ext-range",
						Inputs:   map[string]*resolver.ValueRef{"val": {Literal: "ok"}},
					}
				case "forEach":
					resType = resolver.TypeArray
					src = resolver.ProviderSource{
						Provider: "ext-range",
						ForEach:  &spec.ForEachClause{In: &spec.ValueRef{Literal: []any{"only"}}},
						Inputs:   map[string]*resolver.ValueRef{"val": provenanceExpr(`__item`)},
					}
				case "call":
					src = resolver.ProviderSource{
						CallRef: spec.CallRef{
							Call: "runExt",
							Args: map[string]*spec.ValueRef{"v": {Literal: "ok"}},
						},
					}
				case "callForEach":
					resType = resolver.TypeArray
					src = resolver.ProviderSource{
						ForEach: &spec.ForEachClause{In: &spec.ValueRef{Literal: []any{"only"}}},
						CallRef: spec.CallRef{
							Call: "runExt",
							Args: map[string]*spec.ValueRef{"v": provenanceExpr(`__item`)},
						},
					}
				}

				exec := resolver.NewExecutor(execReg, resolver.WithCalls(calls))
				ctx, err := exec.Execute(context.Background(), []*resolver.Resolver{{
					Name:    "target",
					Type:    resType,
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{src}},
				}}, nil)
				require.NoError(t, err)

				rCtx, ok := resolver.FromContext(ctx)
				require.True(t, ok)
				res, ok := rCtx.GetResult("target")
				require.True(t, ok)
				assert.Equal(t, "ext-range", res.Provider)
				assert.Equal(t, "1.4.2", res.ProviderVersion)
				assert.Equal(t, "team-catalog", res.ProviderSource)

				m142 := provider.GlobalMetrics.GetMetricsForVersion("ext-range", "1.4.2")
				require.NotNil(t, m142)
				assert.Equal(t, uint64(1), m142.ExecutionCount)
				assert.Nil(t, provider.GlobalMetrics.GetMetricsForVersion("ext-range", "1.5.0"))
			})
		}
	})

	t.Run("pinned plugin aliases record separate version metrics", func(t *testing.T) {
		provider.GlobalMetrics.Reset()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterExternal(
			&provenanceTestProvider{name: "ext-plugin", version: "0.1.0"},
			provider.WithCatalogName("team-catalog"),
			provider.WithRegistrationVersion(semver.MustParse("1.4.2")),
		))
		require.NoError(t, shared.RegisterExternal(
			&provenanceTestProvider{name: "ext-plugin", version: "0.1.0"},
			provider.WithCatalogName("team-catalog"),
			provider.WithRegistrationVersion(semver.MustParse("2.0.0")),
		))

		execReg := executionregistry.NewExecutionRegistry(shared, map[string]resolverTestArtifact{
			"ext-v1": {name: "ext-plugin", catalog: "team-catalog", version: "1.4.2"},
			"ext-v2": {name: "ext-plugin", catalog: "team-catalog", version: "2.0.0"},
		})

		exec := resolver.NewExecutor(execReg)
		ctx, err := exec.Execute(context.Background(), []*resolver.Resolver{
			{
				Name:    "r1",
				Type:    resolver.TypeString,
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "ext-v1"}}},
			},
			{
				Name:    "r2",
				Type:    resolver.TypeString,
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "ext-v2"}}},
			},
		}, nil)
		require.NoError(t, err)

		rCtx, _ := resolver.FromContext(ctx)
		res1, _ := rCtx.GetResult("r1")
		res2, _ := rCtx.GetResult("r2")
		assert.Equal(t, "1.4.2", res1.ProviderVersion)
		assert.Equal(t, "2.0.0", res2.ProviderVersion)

		agg := provider.GlobalMetrics.GetMetrics("ext-plugin")
		require.NotNil(t, agg)
		assert.Equal(t, provider.VersionMultiple, agg.Version)
		assert.Equal(t, uint64(2), agg.ExecutionCount)

		m1 := provider.GlobalMetrics.GetMetricsForVersion("ext-plugin", "1.4.2")
		require.NotNil(t, m1)
		assert.Equal(t, uint64(1), m1.ExecutionCount)
		m2 := provider.GlobalMetrics.GetMetricsForVersion("ext-plugin", "2.0.0")
		require.NotNil(t, m2)
		assert.Equal(t, uint64(1), m2.ExecutionCount)
	})
}

func TestExecutor_ProviderProvenance_DedupCallAndForEach(t *testing.T) {
	t.Parallel()

	t.Run("later dedup call reuses snapshotted provenance after newer registration", func(t *testing.T) {
		t.Parallel()

		var callCount atomic.Int32
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterExternal(
			&provenanceTestProvider{
				name:    "ext-dedup",
				version: "0.1.0",
				execFn: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
					callCount.Add(1)
					_ = shared.RegisterExternal(
						&provenanceTestProvider{name: "ext-dedup", version: "0.1.0"},
						provider.WithCatalogName("team-catalog"),
						provider.WithRegistrationVersion(semver.MustParse("1.5.0")),
					)
					return &provider.Output{Data: inputs["val"]}, nil
				},
			},
			provider.WithCatalogName("team-catalog"),
			provider.WithRegistrationVersion(semver.MustParse("1.4.2")),
		))

		execReg := executionregistry.NewExecutionRegistry(shared, map[string]resolverTestArtifact{
			"ext-dedup": {name: "ext-dedup", catalog: "team-catalog", version: "^1.0.0"},
		})

		calls := map[string]*spec.Call{
			"fetchOnce": {
				Provider: "ext-dedup",
				Dedup:    true,
				Args:     map[string]*spec.ArgDef{"k": {Type: spec.TypeString}},
				Inputs:   map[string]*spec.ValueRef{"val": provenanceExpr(`_.args.k`)},
			},
		}

		exec := resolver.NewExecutor(execReg, resolver.WithCalls(calls))
		ctx, err := exec.Execute(context.Background(), []*resolver.Resolver{
			{
				Name: "first",
				Type: resolver.TypeString,
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
					CallRef: spec.CallRef{
						Call: "fetchOnce",
						Args: map[string]*spec.ValueRef{"k": {Literal: "shared-key"}},
					},
				}}},
			},
			{
				Name:      "second",
				Type:      resolver.TypeString,
				DependsOn: []string{"first"},
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
					CallRef: spec.CallRef{
						Call: "fetchOnce",
						Args: map[string]*spec.ValueRef{"k": {Literal: "shared-key"}},
					},
				}}},
			},
		}, nil)
		require.NoError(t, err)
		assert.Equal(t, int32(1), callCount.Load())

		rCtx, ok := resolver.FromContext(ctx)
		require.True(t, ok)

		firstRes, ok := rCtx.GetResult("first")
		require.True(t, ok)
		assert.Equal(t, "ext-dedup", firstRes.Provider)
		assert.Equal(t, "1.4.2", firstRes.ProviderVersion)
		assert.Equal(t, "team-catalog", firstRes.ProviderSource)

		secondRes, ok := rCtx.GetResult("second")
		require.True(t, ok)
		assert.Equal(t, "ext-dedup", secondRes.Provider)
		assert.Equal(t, "1.4.2", secondRes.ProviderVersion)
		assert.Equal(t, "team-catalog", secondRes.ProviderSource)
	})

	t.Run("forEach dedup call preserves snapshotted provenance across duplicate items", func(t *testing.T) {
		t.Parallel()

		var callCount atomic.Int32
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterExternal(
			&provenanceTestProvider{
				name:    "ext-dedup",
				version: "0.1.0",
				execFn: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
					callCount.Add(1)
					_ = shared.RegisterExternal(
						&provenanceTestProvider{name: "ext-dedup", version: "0.1.0"},
						provider.WithCatalogName("team-catalog"),
						provider.WithRegistrationVersion(semver.MustParse("1.5.0")),
					)
					return &provider.Output{Data: inputs["val"]}, nil
				},
			},
			provider.WithCatalogName("team-catalog"),
			provider.WithRegistrationVersion(semver.MustParse("1.4.2")),
		))

		execReg := executionregistry.NewExecutionRegistry(shared, map[string]resolverTestArtifact{
			"ext-dedup": {name: "ext-dedup", catalog: "team-catalog", version: "^1.0.0"},
		})

		calls := map[string]*spec.Call{
			"fetchOnce": {
				Provider: "ext-dedup",
				Dedup:    true,
				Args:     map[string]*spec.ArgDef{"k": {Type: spec.TypeString}},
				Inputs:   map[string]*spec.ValueRef{"val": provenanceExpr(`_.args.k`)},
			},
		}

		exec := resolver.NewExecutor(execReg, resolver.WithCalls(calls))
		ctx, err := exec.Execute(context.Background(), []*resolver.Resolver{
			{
				Name: "items",
				Type: resolver.TypeArray,
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
					ForEach: &spec.ForEachClause{In: &spec.ValueRef{Literal: []any{"dup", "dup"}}},
					CallRef: spec.CallRef{
						Call: "fetchOnce",
						Args: map[string]*spec.ValueRef{"k": provenanceExpr(`__item`)},
					},
				}}},
			},
			{
				Name:      "reusedItems",
				Type:      resolver.TypeArray,
				DependsOn: []string{"items"},
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
					ForEach: &spec.ForEachClause{In: &spec.ValueRef{Literal: []any{"dup"}}},
					CallRef: spec.CallRef{
						Call: "fetchOnce",
						Args: map[string]*spec.ValueRef{"k": provenanceExpr(`__item`)},
					},
				}}},
			},
		}, nil)
		require.NoError(t, err)
		assert.Equal(t, int32(1), callCount.Load())

		rCtx, ok := resolver.FromContext(ctx)
		require.True(t, ok)
		itemsRes, ok := rCtx.GetResult("items")
		require.True(t, ok)
		assert.Equal(t, "ext-dedup", itemsRes.Provider)
		assert.Equal(t, "1.4.2", itemsRes.ProviderVersion)
		assert.Equal(t, "team-catalog", itemsRes.ProviderSource)

		reusedRes, ok := rCtx.GetResult("reusedItems")
		require.True(t, ok)
		assert.Equal(t, "ext-dedup", reusedRes.Provider)
		assert.Equal(t, "1.4.2", reusedRes.ProviderVersion)
		assert.Equal(t, "team-catalog", reusedRes.ProviderSource)
	})
}

func BenchmarkExecutor_ProviderProvenance(b *testing.B) {
	reg := provider.NewRegistry()
	_ = reg.Register(&provenanceTestProvider{
		name:    "static",
		version: "1.0.0",
		execFn: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	})
	exec := resolver.NewExecutor(reg)
	resolvers := []*resolver.Resolver{
		{
			Name: "env",
			Type: resolver.TypeString,
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "static",
					Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "prod"}},
				}},
			},
		},
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = exec.Execute(ctx, resolvers, nil)
	}
}
