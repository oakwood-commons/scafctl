// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/executionregistry"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type actionProvStub struct {
	name    string
	version string
	fail    bool
	onExec  func(ctx context.Context)
}

func (p *actionProvStub) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         p.name,
		APIVersion:   "v1",
		Version:      semver.MustParse(p.version),
		Description:  "Action provider stub for provenance testing",
		Capabilities: []provider.Capability{provider.CapabilityAction},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: {
				Type:       "object",
				Properties: map[string]*jsonschema.Schema{"success": {Type: "boolean"}},
			},
		},
	}
}

func (p *actionProvStub) Execute(ctx context.Context, input any) (*provider.Output, error) {
	if p.onExec != nil {
		p.onExec(ctx)
	}
	if p.fail {
		return nil, errors.New("boom")
	}
	inputs, _ := input.(map[string]any)
	return &provider.Output{Data: inputs["value"]}, nil
}

type actionTestArtifact struct {
	name    string
	catalog string
	version string
}

func (a actionTestArtifact) ArtifactName() string      { return a.name }
func (a actionTestArtifact) CatalogName() string       { return a.catalog }
func (a actionTestArtifact) VersionConstraint() string { return a.version }
func (a actionTestArtifact) Registry() string          { return "" }
func (a actionTestArtifact) HasBuilt() bool            { return false }

func TestExecutor_ActionProvenance(t *testing.T) {
	provider.GlobalMetrics.Reset()
	provider.GlobalMetrics.Enable()
	t.Cleanup(func() {
		provider.GlobalMetrics.Reset()
		provider.GlobalMetrics.Disable()
	})

	shared := provider.NewCompositeRegistry()
	require.NoError(t, shared.RegisterBase(&actionProvStub{name: "http", version: "1.0.0"}))
	require.NoError(t, shared.RegisterBase(&actionProvStub{name: "file", version: "1.0.0", fail: true}))
	// External plugin self-reports 0.1.0 while catalog registration pins 3.1.0.
	require.NoError(t, shared.RegisterExternal(
		&actionProvStub{name: "deploy-ext", version: "0.1.0"},
		provider.WithCatalogName("oci-catalog"),
		provider.WithRegistrationVersion(semver.MustParse("3.1.0")),
	))

	execReg := executionregistry.NewExecutionRegistry(shared, map[string]actionTestArtifact{
		"deploy-ext": {name: "deploy-ext", catalog: "oci-catalog", version: "3.1.0"},
	})

	calls := map[string]*spec.Call{
		"ping": {
			Provider: "http",
			Inputs:   map[string]*spec.ValueRef{"value": {Literal: "pong"}},
		},
	}

	executor := action.NewExecutor(
		action.WithRegistry(execReg),
		action.WithCalls(calls),
		action.WithDefaultTimeout(5*time.Second),
	)

	workflow := &action.Workflow{
		Actions: map[string]*action.Action{
			"builtinAct": {
				Provider: "http",
				Inputs:   map[string]*spec.ValueRef{"value": {Literal: "ok"}},
			},
			"pluginAct": {
				Provider: "deploy-ext",
				Inputs:   map[string]*spec.ValueRef{"value": {Literal: "deployed"}},
			},
			"callAct": {
				CallRef: spec.CallRef{Call: "ping"},
			},
			"failAct": {
				Provider: "file",
				OnError:  spec.OnErrorContinue,
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)

	builtinRes := result.Actions["builtinAct"]
	require.NotNil(t, builtinRes)
	assert.Equal(t, "http", builtinRes.Provider)
	assert.Equal(t, "1.0.0", builtinRes.ProviderVersion)
	assert.Equal(t, provider.SourceBuiltin, builtinRes.ProviderSource)

	pluginRes := result.Actions["pluginAct"]
	require.NotNil(t, pluginRes)
	assert.Equal(t, "deploy-ext", pluginRes.Provider)
	assert.Equal(t, "3.1.0", pluginRes.ProviderVersion)
	assert.Equal(t, "oci-catalog", pluginRes.ProviderSource)

	callRes := result.Actions["callAct"]
	require.NotNil(t, callRes)
	assert.Equal(t, "http", callRes.Provider)
	assert.Equal(t, "1.0.0", callRes.ProviderVersion)
	assert.Equal(t, provider.SourceBuiltin, callRes.ProviderSource)

	failRes := result.Actions["failAct"]
	require.NotNil(t, failRes)
	assert.Equal(t, action.StatusFailed, failRes.Status)
	assert.Equal(t, "file", failRes.Provider)
	assert.Equal(t, "1.0.0", failRes.ProviderVersion)
	assert.Equal(t, provider.SourceBuiltin, failRes.ProviderSource)

	allMetrics := provider.GlobalMetrics.GetAllMetrics()
	require.Contains(t, allMetrics, "deploy-ext")
	assert.Equal(t, "3.1.0", allMetrics["deploy-ext"].Version)
	require.Contains(t, allMetrics, "http")
	assert.Equal(t, "1.0.0", allMetrics["http"].Version)
}

func TestExecutor_ActionProvenance_SnapshotIsolation(t *testing.T) {
	provider.GlobalMetrics.Reset()
	provider.GlobalMetrics.Enable()
	t.Cleanup(func() {
		provider.GlobalMetrics.Reset()
		provider.GlobalMetrics.Disable()
	})

	shared := provider.NewCompositeRegistry()
	require.NoError(t, shared.RegisterExternal(
		&actionProvStub{
			name:    "deploy-ext",
			version: "0.1.0",
			onExec: func(ctx context.Context) {
				_ = shared.RegisterExternal(
					&actionProvStub{name: "deploy-ext", version: "0.1.0"},
					provider.WithCatalogName("oci-catalog"),
					provider.WithRegistrationVersion(semver.MustParse("1.5.0")),
				)
				assert.Equal(t, "1.4.2", provider.ResolvedVersionFromContext(ctx))
			},
		},
		provider.WithCatalogName("oci-catalog"),
		provider.WithRegistrationVersion(semver.MustParse("1.4.2")),
	))

	execReg := executionregistry.NewExecutionRegistry(shared, map[string]actionTestArtifact{
		"deploy-ext": {name: "deploy-ext", catalog: "oci-catalog", version: "^1.0.0"},
	})

	executor := action.NewExecutor(
		action.WithRegistry(execReg),
		action.WithDefaultTimeout(5*time.Second),
	)
	workflow := &action.Workflow{
		Actions: map[string]*action.Action{
			"pluginAct": {
				Provider: "deploy-ext",
				Inputs:   map[string]*spec.ValueRef{"value": {Literal: "deployed"}},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)

	res := result.Actions["pluginAct"]
	require.NotNil(t, res)
	assert.Equal(t, "deploy-ext", res.Provider)
	assert.Equal(t, "1.4.2", res.ProviderVersion)
	assert.Equal(t, "oci-catalog", res.ProviderSource)

	m142 := provider.GlobalMetrics.GetMetricsForVersion("deploy-ext", "1.4.2")
	require.NotNil(t, m142)
	assert.Equal(t, uint64(1), m142.ExecutionCount)
	assert.Nil(t, provider.GlobalMetrics.GetMetricsForVersion("deploy-ext", "1.5.0"))
}

func TestExecutor_ActionProvenance_DedupCall(t *testing.T) {
	t.Parallel()

	var callCount atomic.Int32
	shared := provider.NewCompositeRegistry()
	require.NoError(t, shared.RegisterExternal(
		&actionProvStub{
			name:    "deploy-ext",
			version: "0.1.0",
			onExec: func(_ context.Context) {
				callCount.Add(1)
				_ = shared.RegisterExternal(
					&actionProvStub{name: "deploy-ext", version: "0.1.0"},
					provider.WithCatalogName("oci-catalog"),
					provider.WithRegistrationVersion(semver.MustParse("1.5.0")),
				)
			},
		},
		provider.WithCatalogName("oci-catalog"),
		provider.WithRegistrationVersion(semver.MustParse("1.4.2")),
	))

	execReg := executionregistry.NewExecutionRegistry(shared, map[string]actionTestArtifact{
		"deploy-ext": {name: "deploy-ext", catalog: "oci-catalog", version: "^1.0.0"},
	})

	calls := map[string]*spec.Call{
		"deployShared": {
			Provider: "deploy-ext",
			Dedup:    true,
			Inputs:   map[string]*spec.ValueRef{"value": {Literal: "same-payload"}},
		},
	}

	executor := action.NewExecutor(
		action.WithRegistry(execReg),
		action.WithCalls(calls),
		action.WithDefaultTimeout(5*time.Second),
	)
	workflow := &action.Workflow{
		Actions: map[string]*action.Action{
			"act1": {
				CallRef: spec.CallRef{Call: "deployShared"},
			},
			"act2": {
				DependsOn: []string{"act1"},
				CallRef:   spec.CallRef{Call: "deployShared"},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, int32(1), callCount.Load())

	res1 := result.Actions["act1"]
	require.NotNil(t, res1)
	assert.Equal(t, "deploy-ext", res1.Provider)
	assert.Equal(t, "1.4.2", res1.ProviderVersion)
	assert.Equal(t, "oci-catalog", res1.ProviderSource)

	res2 := result.Actions["act2"]
	require.NotNil(t, res2)
	assert.Equal(t, "deploy-ext", res2.Provider)
	assert.Equal(t, "1.4.2", res2.ProviderVersion)
	assert.Equal(t, "oci-catalog", res2.ProviderSource)
}

func BenchmarkExecutor_ActionProvenance(b *testing.B) {
	shared := provider.NewCompositeRegistry()
	_ = shared.RegisterBase(&actionProvStub{name: "http", version: "1.0.0"})
	_ = shared.RegisterExternal(
		&actionProvStub{name: "deploy-ext", version: "0.1.0"},
		provider.WithCatalogName("oci-catalog"),
		provider.WithRegistrationVersion(semver.MustParse("3.1.0")),
	)
	execReg := executionregistry.NewExecutionRegistry(shared, map[string]actionTestArtifact{
		"deploy-ext": {name: "deploy-ext", catalog: "oci-catalog", version: "3.1.0"},
	})
	workflow := &action.Workflow{
		Actions: map[string]*action.Action{
			"pluginAct": {
				Provider: "deploy-ext",
				Inputs:   map[string]*spec.ValueRef{"value": {Literal: "deployed"}},
			},
		},
	}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		exec := action.NewExecutor(action.WithRegistry(execReg), action.WithDefaultTimeout(5*time.Second))
		_, _ = exec.Execute(ctx, workflow)
	}
}
