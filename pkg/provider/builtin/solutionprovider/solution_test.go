// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"text/template"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/httpprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// --- Mock Loader ---

type mockLoader struct {
	solutions map[string]*solution.Solution
	err       error
}

func (m *mockLoader) Get(_ context.Context, path string) (*solution.Solution, error) {
	if m.err != nil {
		return nil, m.err
	}
	sol, ok := m.solutions[path]
	if !ok {
		return nil, fmt.Errorf("solution %q not found", path)
	}
	return sol, nil
}

// --- Mock Provider ---

type mockProvider struct {
	name   string
	output *provider.Output
	err    error
}

func (m *mockProvider) Descriptor() *provider.Descriptor {
	v, _ := semver.NewVersion("1.0.0")
	return &provider.Descriptor{
		Name:        m.name,
		APIVersion:  "v1",
		Version:     v,
		Description: "mock provider for testing purposes only",
		Capabilities: []provider.Capability{
			provider.CapabilityFrom,
			provider.CapabilityAction,
		},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.ObjectSchema(nil, nil),
			provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"success": schemahelper.BoolProp("success"),
			}),
		},
	}
}

func (m *mockProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return m.output, m.err
}

// --- Helper Functions ---

func testContext() context.Context {
	ctx := context.Background()
	lgr := logger.GetNoopLogger()
	ctx = logger.WithLogger(ctx, lgr)
	return ctx
}

func boolPtr(b bool) *bool {
	return &b
}

func intPtr(i int) *int {
	return &i
}

// newTestSolution creates a minimal solution with the given resolvers and optional workflow.
func newTestSolution(resolvers map[string]*resolver.Resolver, workflow *action.Workflow) *solution.Solution { //nolint:unparam // workflow is nil in current tests but exists for future test expansion
	return &solution.Solution{
		Spec: solution.Spec{
			Resolvers: resolvers,
			Workflow:  workflow,
		},
	}
}

// --- Descriptor Tests ---

func TestDescriptor(t *testing.T) {
	p := New()
	desc := p.Descriptor()

	assert.Equal(t, ProviderName, desc.Name)
	assert.Equal(t, "v1", desc.APIVersion)
	assert.NotNil(t, desc.Version)
	assert.Equal(t, "1.0.0", desc.Version.String())
	assert.NotEmpty(t, desc.Description)
	assert.Contains(t, desc.Capabilities, provider.CapabilityFrom)
	assert.Contains(t, desc.Capabilities, provider.CapabilityAction)
	assert.NotNil(t, desc.Schema)
	assert.NotNil(t, desc.OutputSchemas)
	assert.NotNil(t, desc.OutputSchemas[provider.CapabilityFrom])
	assert.NotNil(t, desc.OutputSchemas[provider.CapabilityAction])
	assert.NotNil(t, desc.Decode)
	assert.NotNil(t, desc.ExtractDependencies)
	assert.GreaterOrEqual(t, len(desc.Examples), 4)

	actionsSchema := desc.Schema.Properties["actions"]
	require.NotNil(t, actionsSchema)
	assert.Equal(t, "array", actionsSchema.Type)
	require.NotNil(t, actionsSchema.MaxItems)
	assert.Equal(t, MaxActionTargets, *actionsSchema.MaxItems)
	require.NotNil(t, actionsSchema.Items)
	assert.Equal(t, "string", actionsSchema.Items.Type)
	assert.Nil(t, actionsSchema.Items.MinLength, "item schema must not enforce minLength ahead of Execute")
	assert.Empty(t, actionsSchema.Items.Pattern, "item schema must not enforce pattern ahead of Execute")

	// Validate descriptor passes validation
	err := provider.ValidateDescriptor(desc)
	assert.NoError(t, err)
}

// --- Decode Tests ---

func TestDecodeInput(t *testing.T) {
	tests := []struct {
		name    string
		input   map[string]any
		want    *Input
		wantErr bool
	}{
		{
			name: "minimal input",
			input: map[string]any{
				"source": "./child.yaml",
			},
			want: &Input{
				Source: "./child.yaml",
			},
		},
		{
			name: "full input",
			input: map[string]any{
				"source":          "deploy@2.0.0",
				"inputs":          map[string]any{"env": "prod"},
				"propagateErrors": false,
				"maxDepth":        5,
			},
			want: &Input{
				Source:          "deploy@2.0.0",
				Inputs:          map[string]any{"env": "prod"},
				PropagateErrors: boolPtr(false),
				MaxDepth:        intPtr(5),
			},
		},
		{
			name: "maxDepth as float64",
			input: map[string]any{
				"source":   "test.yaml",
				"maxDepth": float64(8),
			},
			want: &Input{
				Source:   "test.yaml",
				MaxDepth: intPtr(8),
			},
		},
		{
			name:    "missing source",
			input:   map[string]any{},
			wantErr: true,
		},
		{
			name: "empty source",
			input: map[string]any{
				"source": "",
			},
			wantErr: true,
		},
		{
			name: "invalid propagateErrors type",
			input: map[string]any{
				"source":          "test.yaml",
				"propagateErrors": "yes",
			},
			wantErr: true,
		},
		{
			name: "invalid maxDepth type",
			input: map[string]any{
				"source":   "test.yaml",
				"maxDepth": "ten",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := decodeInput(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			got := result.(*Input)
			assert.Equal(t, tt.want.Source, got.Source)
			assert.Equal(t, tt.want.Inputs, got.Inputs)
			if tt.want.PropagateErrors != nil {
				require.NotNil(t, got.PropagateErrors)
				assert.Equal(t, *tt.want.PropagateErrors, *got.PropagateErrors)
			} else {
				assert.Nil(t, got.PropagateErrors)
			}
			if tt.want.MaxDepth != nil {
				require.NotNil(t, got.MaxDepth)
				assert.Equal(t, *tt.want.MaxDepth, *got.MaxDepth)
			} else {
				assert.Nil(t, got.MaxDepth)
			}
		})
	}
}

// --- Input Defaults Tests ---

func TestInput_ShouldPropagateErrors(t *testing.T) {
	t.Run("nil defaults to true", func(t *testing.T) {
		in := &Input{}
		assert.True(t, in.shouldPropagateErrors())
	})

	t.Run("explicit true", func(t *testing.T) {
		in := &Input{PropagateErrors: boolPtr(true)}
		assert.True(t, in.shouldPropagateErrors())
	})

	t.Run("explicit false", func(t *testing.T) {
		in := &Input{PropagateErrors: boolPtr(false)}
		assert.False(t, in.shouldPropagateErrors())
	})
}

func TestInput_MaxDepthOrDefault(t *testing.T) {
	t.Run("nil defaults to 10", func(t *testing.T) {
		in := &Input{}
		assert.Equal(t, defaultMaxDepth, in.maxDepthOrDefault())
	})

	t.Run("explicit value", func(t *testing.T) {
		in := &Input{MaxDepth: intPtr(5)}
		assert.Equal(t, 5, in.maxDepthOrDefault())
	})
}

// --- Dependency Extraction Tests ---

func TestExtractDependencies(t *testing.T) {
	tests := []struct {
		name   string
		inputs map[string]any
		want   []string
	}{
		{
			name:   "empty inputs",
			inputs: map[string]any{},
			want:   nil,
		},
		{
			name: "CEL expression in source",
			inputs: map[string]any{
				"source": "_.config",
			},
			want: []string{"config"},
		},
		{
			name: "resolver ref in inputs",
			inputs: map[string]any{
				"source": "child.yaml",
				"inputs": map[string]any{
					"env": map[string]any{"rslvr": "environment"},
				},
			},
			want: []string{"environment"},
		},
		{
			name: "CEL expr in inputs",
			inputs: map[string]any{
				"source": "child.yaml",
				"inputs": map[string]any{
					"msg": map[string]any{"expr": "_.greeting + ' world'"},
				},
			},
			want: []string{"greeting"},
		},
		{
			name: "Go template in inputs",
			inputs: map[string]any{
				"source": "child.yaml",
				"inputs": map[string]any{
					"msg": map[string]any{"tmpl": "Hello {{.name}}!"},
				},
			},
			want: []string{"name"},
		},
		{
			name: "Go template preserves non-reserved __region while ignoring __cwd",
			inputs: map[string]any{
				"source": "{{ .__cwd }}/{{ .__region }}/child.yaml",
				"inputs": map[string]any{
					"msg": map[string]any{"tmpl": "{{ .__self }}:{{ .__region }}"},
				},
			},
			want: []string{"__region"},
		},
		{
			name: "multiple refs",
			inputs: map[string]any{
				"source": "_.base_path",
				"inputs": map[string]any{
					"a": map[string]any{"rslvr": "first"},
					"b": map[string]any{"expr": "_.second + _.third"},
				},
			},
			want: []string{"base_path", "first", "second", "third"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractDependencies(tt.inputs)
			assert.Equal(t, tt.want, got)
		})
	}
}

// --- Extract Refs Tests ---

func TestExtractRefsFromString(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{
			name:  "simple ref",
			input: "_.env",
			want:  []string{"env"},
		},
		{
			name:  "multiple refs",
			input: "_.first + _.second",
			want:  []string{"first", "second"},
		},
		{
			name:  "no refs",
			input: "hello world",
			want:  nil,
		},
		{
			name:  "underscored identifiers",
			input: "_.my_var_1",
			want:  []string{"my_var_1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractRefsFromString(tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestExtractRefsFromTemplate(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{
			name:  "simple template",
			input: "{{.env}}",
			want:  []string{"env"},
		},
		{
			name:  "multiple fields",
			input: "{{.first}}-{{.second}}",
			want:  []string{"first", "second"},
		},
		{
			name:  "no templates",
			input: "plain text",
			want:  nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractRefsFromTemplate(tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

// --- WorkflowResult Builder Tests ---

func TestBuildWorkflowResult(t *testing.T) {
	t.Run("succeeded", func(t *testing.T) {
		result := &action.ExecutionResult{
			FinalStatus:    action.ExecutionSucceeded,
			FailedActions:  nil,
			SkippedActions: nil,
		}
		wr := buildWorkflowResult(result)
		assert.Equal(t, "succeeded", wr.FinalStatus)
		assert.Empty(t, wr.FailedActions)
		assert.Empty(t, wr.SkippedActions)
	})

	t.Run("failed", func(t *testing.T) {
		result := &action.ExecutionResult{
			FinalStatus:   action.ExecutionFailed,
			FailedActions: []string{"deploy"},
		}
		wr := buildWorkflowResult(result)
		assert.Equal(t, "failed", wr.FinalStatus)
		assert.Equal(t, []string{"deploy"}, wr.FailedActions)
		assert.Empty(t, wr.SkippedActions)
	})

	t.Run("partial success", func(t *testing.T) {
		result := &action.ExecutionResult{
			FinalStatus:    action.ExecutionPartialSuccess,
			FailedActions:  []string{"deploy"},
			SkippedActions: []string{"notify"},
		}
		wr := buildWorkflowResult(result)
		assert.Equal(t, "partial-success", wr.FinalStatus)
		assert.Equal(t, []string{"deploy"}, wr.FailedActions)
		assert.Equal(t, []string{"notify"}, wr.SkippedActions)
	})
}

// --- Execute Tests ---

func TestExecute_NilLoader(t *testing.T) {
	// A bare provider (no loader, no registry) should return a clear error.
	p := New()
	_, err := p.Execute(context.Background(), map[string]any{
		"source": "child-solution",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no solution loader configured")
}

func TestExecute_NilLoaderWithRegistryOnly(t *testing.T) {
	// Provider with registry but no loader should still error about loader.
	p := New(WithRegistry(provider.NewRegistry()))
	_, err := p.Execute(context.Background(), map[string]any{
		"source": "child-solution",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no solution loader configured")
}

func TestExecute_LoaderFromContext(t *testing.T) {
	// A bare provider should resolve loader and registry from context.
	loader := &mockLoader{
		solutions: map[string]*solution.Solution{
			"ctx-child": {
				APIVersion: "scafctl.io/v1",
				Kind:       "Solution",
				Metadata:   solution.Metadata{Name: "ctx-child"},
				Spec:       solution.Spec{},
			},
		},
	}
	reg := provider.NewRegistry()
	ctx := WithLoaderCtx(context.Background(), loader)
	ctx = WithProviderRegistry(ctx, reg)

	p := New() // bare — no struct-level deps
	out, err := p.Execute(ctx, map[string]any{
		"source": "ctx-child",
	})
	require.NoError(t, err)
	data, ok := out.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "success", data["status"])
}

func TestConfigure(t *testing.T) {
	p := New()
	assert.Nil(t, p.loader)
	assert.Nil(t, p.registry)

	loader := &mockLoader{}
	reg := provider.NewRegistry()
	p.Configure(WithLoader(loader), WithRegistry(reg))

	assert.NotNil(t, p.loader)
	assert.NotNil(t, p.registry)
}

func TestContextRoundTrip(t *testing.T) {
	ctx := context.Background()

	t.Run("OfficialProviders", func(t *testing.T) {
		reg := official.NewRegistry()
		ctx := WithOfficialProvidersCtx(ctx, reg)
		assert.Equal(t, reg, OfficialProvidersFromContext(ctx))
	})

	t.Run("PluginFetcher", func(t *testing.T) {
		f := &plugin.Fetcher{}
		ctx := WithPluginFetcherCtx(ctx, f)
		assert.Equal(t, f, PluginFetcherFromContext(ctx))
	})

	t.Run("PluginConfig", func(t *testing.T) {
		cfg := &plugin.ProviderConfig{}
		ctx := WithPluginConfigCtx(ctx, cfg)
		assert.Equal(t, cfg, PluginConfigFromContext(ctx))
	})

	t.Run("ClientOptions", func(t *testing.T) {
		opts := []plugin.ClientOption{}
		ctx := WithClientOptionsCtx(ctx, opts)
		assert.Equal(t, opts, ClientOptionsFromContext(ctx))
	})

	t.Run("nil returns nil", func(t *testing.T) {
		assert.Nil(t, OfficialProvidersFromContext(ctx))
		assert.Nil(t, PluginFetcherFromContext(ctx))
		assert.Nil(t, PluginConfigFromContext(ctx))
		assert.Nil(t, ClientOptionsFromContext(ctx))
	})

	t.Run("ChildClientTracker", func(t *testing.T) {
		tracker := NewChildClientTracker()
		ctx := WithChildClientTracker(ctx, tracker)
		assert.Equal(t, tracker, ChildClientTrackerFromContext(ctx))
	})

	t.Run("ChildClientTracker nil", func(t *testing.T) {
		assert.Nil(t, ChildClientTrackerFromContext(ctx))
	})
}

func TestChildClientTracker(t *testing.T) {
	t.Run("Add and Close", func(t *testing.T) {
		tracker := NewChildClientTracker()
		// Close on empty tracker should not panic.
		tracker.Close()

		tracker.Add()                    // no-op, zero clients
		assert.Empty(t, tracker.clients) //nolint:govet // test accesses unexported field
	})

	t.Run("Close clears list", func(t *testing.T) {
		tracker := NewChildClientTracker()
		tracker.Close()
		// After Close, clients should be nil.
		assert.Nil(t, tracker.clients)
	})
}

func TestContextOverridesStructFields(t *testing.T) {
	// When both struct fields and context are set, context should win.
	structLoader := &mockLoader{solutions: map[string]*solution.Solution{
		"struct-child": newTestSolution(nil, nil),
	}}
	ctxLoader := &mockLoader{solutions: map[string]*solution.Solution{
		"ctx-child": newTestSolution(nil, nil),
	}}
	structReg := provider.NewRegistry()
	ctxReg := provider.NewRegistry()

	p := New(WithLoader(structLoader), WithRegistry(structReg))

	// Put different deps in context.
	ctx := WithLoaderCtx(context.Background(), ctxLoader)
	ctx = WithProviderRegistry(ctx, ctxReg)

	// Execute with a source that only the context loader knows about.
	out, err := p.Execute(ctx, map[string]any{
		"source": "ctx-child",
	})
	require.NoError(t, err)
	data, ok := out.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "success", data["status"])

	// Verify the struct loader's solution is NOT loaded (context won).
	_, err = p.Execute(ctx, map[string]any{
		"source": "struct-child",
	})
	// struct-child is not in ctxLoader, so this should fail with a load error.
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load")
}

func TestExecute_CircularDetection(t *testing.T) {
	loader := &mockLoader{
		solutions: map[string]*solution.Solution{
			"./a.yaml": newTestSolution(nil, nil),
		},
	}

	p := New(
		WithLoader(loader),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := testContext()
	// Simulate already being inside a.yaml by pushing it as an ancestor
	ctx = WithAncestorStack(ctx, []string{})
	var err error
	ctx, err = PushAncestor(ctx, Canonicalize(ctx, "./a.yaml"))
	require.NoError(t, err)

	// Now try to execute a.yaml again — should detect circular reference
	input := &Input{Source: "./a.yaml"}
	_, execErr := p.Execute(ctx, input)
	require.Error(t, execErr)
	assert.Contains(t, execErr.Error(), "circular reference detected")
}

func TestExecute_MaxDepthExceeded(t *testing.T) {
	loader := &mockLoader{
		solutions: map[string]*solution.Solution{
			"./deep.yaml": newTestSolution(nil, nil),
		},
	}

	p := New(
		WithLoader(loader),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := testContext()
	// Fill the ancestor stack to exactly maxDepth
	stack := make([]string, 3)
	for i := range stack {
		stack[i] = fmt.Sprintf("level-%d", i)
	}
	ctx = WithAncestorStack(ctx, stack)

	input := &Input{
		Source:   "./deep.yaml",
		MaxDepth: intPtr(3), // stack already has 3 entries, pushed ancestor makes 4
	}

	_, err := p.Execute(ctx, input)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "max nesting depth")
}

func TestExecute_LoaderError(t *testing.T) {
	loader := &mockLoader{
		err: fmt.Errorf("network timeout"),
	}

	p := New(
		WithLoader(loader),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := testContext()
	input := &Input{Source: "https://example.com/missing.yaml"}

	_, err := p.Execute(ctx, input)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load")
	assert.Contains(t, err.Error(), "network timeout")
}

func TestExecute_LoadFailure_PropagateFalse_From(t *testing.T) {
	loader := &mockLoader{
		err: fmt.Errorf("YAML parse error at line 12"),
	}

	p := New(
		WithLoader(loader),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := testContext()
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityFrom)
	input := &Input{
		Source:          "./broken-child.yaml",
		PropagateErrors: boolPtr(false),
	}

	output, err := p.Execute(ctx, input)
	require.NoError(t, err)
	require.NotNil(t, output)

	data, ok := output.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "failed", data["status"])

	errors, ok := data["errors"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, errors, 1)
	assert.Equal(t, "_loader", errors[0]["resolver"])
	assert.Contains(t, errors[0]["message"], "YAML parse error")
	assert.Contains(t, errors[0]["message"], "./broken-child.yaml")

	// from capability should not have workflow or success fields
	_, hasWorkflow := data["workflow"]
	assert.False(t, hasWorkflow)
	_, hasSuccess := data["success"]
	assert.False(t, hasSuccess)

	// Should have a warning
	require.NotEmpty(t, output.Warnings)
	assert.Contains(t, output.Warnings[0], "failed to load")
}

func TestExecute_LoadFailure_PropagateFalse_Action(t *testing.T) {
	loader := &mockLoader{
		err: fmt.Errorf("child resolver cycle detected"),
	}

	p := New(
		WithLoader(loader),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := testContext()
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)
	input := &Input{
		Source:          "./cyclic-child.yaml",
		PropagateErrors: boolPtr(false),
	}

	output, err := p.Execute(ctx, input)
	require.NoError(t, err)
	require.NotNil(t, output)

	data, ok := output.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "failed", data["status"])
	assert.Equal(t, false, data["success"])

	errors, ok := data["errors"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, errors, 1)
	assert.Equal(t, "_loader", errors[0]["resolver"])
	assert.Contains(t, errors[0]["message"], "resolver cycle")
	assert.Contains(t, errors[0]["message"], "./cyclic-child.yaml")

	require.NotEmpty(t, output.Warnings)
	assert.Contains(t, output.Warnings[0], "failed to load")
}

func TestExecute_CircularRef_PropagateFalse_StillErrors(t *testing.T) {
	// Circular reference detection is a hard error regardless of propagateErrors.
	loader := &mockLoader{
		solutions: map[string]*solution.Solution{
			"./self.yaml": newTestSolution(nil, nil),
		},
	}

	p := New(
		WithLoader(loader),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := testContext()
	// Push the canonical name as ancestor to simulate a cycle.
	ctx = WithAncestorStack(ctx, []string{})
	var err error
	ctx, err = PushAncestor(ctx, Canonicalize(ctx, "./self.yaml"))
	require.NoError(t, err)

	input := &Input{
		Source:          "./self.yaml",
		PropagateErrors: boolPtr(false),
	}

	_, execErr := p.Execute(ctx, input)
	require.Error(t, execErr)
	assert.Contains(t, execErr.Error(), "circular")
}

func TestExecute_DepthExceeded_PropagateFalse_StillErrors(t *testing.T) {
	// Depth limit is a hard error regardless of propagateErrors.
	loader := &mockLoader{
		solutions: map[string]*solution.Solution{
			"./deep.yaml": newTestSolution(nil, nil),
		},
	}

	p := New(
		WithLoader(loader),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := testContext()
	// Push enough ancestors to exceed MaxDepth of 1.
	ctx = WithAncestorStack(ctx, []string{"/parent.yaml"})

	input := &Input{
		Source:          "./deep.yaml",
		MaxDepth:        intPtr(1),
		PropagateErrors: boolPtr(false),
	}

	_, err := p.Execute(ctx, input)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "depth")
}

func TestExecute_DryRun_From(t *testing.T) {
	loader := &mockLoader{
		solutions: map[string]*solution.Solution{
			"./child.yaml": newTestSolution(nil, nil),
		},
	}

	p := New(
		WithLoader(loader),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := testContext()
	ctx = provider.WithDryRun(ctx, true)
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityFrom)

	input := &Input{Source: "./child.yaml"}
	output, err := p.Execute(ctx, input)
	require.NoError(t, err)
	require.NotNil(t, output)

	data, ok := output.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "success", data["status"])
	assert.Equal(t, true, data["dryRun"])
	// from capability should NOT have workflow or success
	_, hasWorkflow := data["workflow"]
	assert.False(t, hasWorkflow)
	_, hasSuccess := data["success"]
	assert.False(t, hasSuccess)
}

func TestExecute_DryRun_Action(t *testing.T) {
	loader := &mockLoader{
		solutions: map[string]*solution.Solution{
			"./child.yaml": newTestSolution(nil, nil),
		},
	}

	p := New(
		WithLoader(loader),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := testContext()
	ctx = provider.WithDryRun(ctx, true)
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)

	input := &Input{Source: "./child.yaml"}
	output, err := p.Execute(ctx, input)
	require.NoError(t, err)
	require.NotNil(t, output)

	data, ok := output.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "success", data["status"])
	assert.Equal(t, true, data["dryRun"])
	assert.Equal(t, true, data["success"])
	assert.NotNil(t, data["workflow"])
}

func TestExecute_InvalidInputType(t *testing.T) {
	p := New()
	ctx := testContext()

	_, err := p.Execute(ctx, "not-an-input")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected *Input")
}

func TestExecute_NoResolvers(t *testing.T) {
	// Solution with no resolvers should return an empty envelope.
	loader := &mockLoader{
		solutions: map[string]*solution.Solution{
			"./empty.yaml": newTestSolution(nil, nil),
		},
	}

	p := New(
		WithLoader(loader),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := testContext()
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityFrom)

	input := &Input{Source: "./empty.yaml"}
	output, err := p.Execute(ctx, input)
	require.NoError(t, err)
	require.NotNil(t, output)

	data, ok := output.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "success", data["status"])
	resolvers, ok := data["resolvers"].(map[string]any)
	require.True(t, ok)
	assert.Empty(t, resolvers)
}

type dummyBinder struct{}

func (dummyBinder) Bind(context.Context) template.FuncMap {
	return template.FuncMap{"parentOnly": func() string { return "leaked" }}
}

func (dummyBinder) Fingerprint() string { return "parent-fp" }

func TestExecute_ContextIsolation(t *testing.T) {
	ctx := testContext()

	// Populate parent-only state across all isolated keys.
	ctx = provider.WithResolverContext(ctx, map[string]any{"parent_value": "secret"})
	ctx = provider.WithParameters(ctx, map[string]any{"parent_param": "leaked"})
	ctx = provider.WithIterationContext(ctx, &provider.IterationContext{
		Item:      "server-a",
		Index:     2,
		ItemAlias: "srv",
	})
	ctx = provider.WithTemplateFuncBinder(ctx, dummyBinder{})
	ctx = state.WithState(ctx, &state.Data{})
	ctx = provider.WithSecretProperties(ctx, map[string]bool{"source": true})
	ctx = provider.WithPreResolvedInputs(ctx)
	ctx = provider.WithDeclaredScalarType(ctx, "int")
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)
	ctx = provider.WithWorkingDirectory(ctx, "/parent/work")
	ctx = provider.WithSolutionDirectory(ctx, "/parent/solution")
	ctx = provider.WithOutputDirectory(ctx, "/parent/output")
	parentResCtx := resolver.NewContext()
	parentResCtx.Set("parent_res", "secret")
	ctx = resolver.WithContext(ctx, parentResCtx)

	subCtx := buildIsolatedContext(ctx, "child", map[string]any{"param1": "value1"}, "/child/solution")

	// Sub-context has empty resolver context.
	resolverCtx, ok := provider.ResolverContextFromContext(subCtx)
	require.True(t, ok)
	assert.Empty(t, resolverCtx)

	// Sub-context replaces parent parameters with explicit inputs.
	params, ok := provider.ParametersFromContext(subCtx)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"param1": "value1"}, params)

	// Parent working directory is masked; solution directory is replaced with child's;
	// parent output directory remains visible for child action writes.
	workDir, hasWork := provider.WorkingDirectoryFromContext(subCtx)
	assert.False(t, hasWork)
	assert.Empty(t, workDir)

	solDir, hasSol := provider.SolutionDirectoryFromContext(subCtx)
	assert.True(t, hasSol)
	assert.Equal(t, "/child/solution", solDir)

	outDir, hasOut := provider.OutputDirectoryFromContext(subCtx)
	assert.True(t, hasOut)
	assert.Equal(t, "/parent/output", outDir)

	// Parent iteration context, template func binder, state data, and step metadata are stripped.
	iterCtx, ok := provider.IterationContextFromContext(subCtx)
	assert.False(t, ok)
	assert.Nil(t, iterCtx)

	binder, ok := provider.TemplateFuncBinderFromContext(subCtx)
	assert.False(t, ok)
	assert.Nil(t, binder)

	stData, ok := state.FromContext(subCtx)
	assert.False(t, ok)
	assert.Nil(t, stData)

	assert.Nil(t, provider.SecretPropertiesFromContext(subCtx))
	assert.False(t, provider.PreResolvedInputsFromContext(subCtx))

	scalarType, ok := provider.DeclaredScalarTypeFromContext(subCtx)
	assert.False(t, ok)
	assert.Empty(t, scalarType)

	mode, ok := provider.ExecutionModeFromContext(subCtx)
	assert.False(t, ok)
	assert.Empty(t, mode)

	rc, ok := resolver.FromContext(subCtx)
	assert.False(t, ok)
	assert.Nil(t, rc)
}

func TestExecute_ContextIsolation_NilParams(t *testing.T) {
	ctx := provider.WithParameters(testContext(), map[string]any{"parent_param": "leaked"})
	ctx = provider.WithSolutionDirectory(ctx, "/parent/solution")
	subCtx := buildIsolatedContext(ctx, "child", nil, "")

	// Resolver context should be empty.
	resolverCtx, ok := provider.ResolverContextFromContext(subCtx)
	require.True(t, ok)
	assert.Empty(t, resolverCtx)

	// Parent parameters and parent solution directory are stripped when childSolutionDir is empty.
	_, ok = provider.ParametersFromContext(subCtx)
	assert.False(t, ok)
	_, hasSol := provider.SolutionDirectoryFromContext(subCtx)
	assert.False(t, hasSol)
}

// --- Composition, Workflow Filtering & Inheritance Tests ---

type callbackProvider struct {
	name string
	fn   func(ctx context.Context, input any) (*provider.Output, error)
}

func (c *callbackProvider) Descriptor() *provider.Descriptor {
	v := semver.MustParse("1.0.0")
	return &provider.Descriptor{
		Name:        c.name,
		APIVersion:  "v1",
		Version:     v,
		Description: "callback provider for testing composed execution",
		Capabilities: []provider.Capability{
			provider.CapabilityFrom,
			provider.CapabilityAction,
		},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.AnyProp("value"),
			provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"success": schemahelper.BoolProp("success"),
			}),
		},
	}
}

func (c *callbackProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	return c.fn(ctx, input)
}

type progressLog struct {
	events []string
}

func (p *progressLog) OnActionStart(name, _ string) {
	p.events = append(p.events, "start:"+name)
}

func (p *progressLog) OnActionComplete(name string, _ any) {
	p.events = append(p.events, "complete:"+name)
}

func (p *progressLog) OnActionFailed(name string, _ error) {
	p.events = append(p.events, "failed:"+name)
}

func (p *progressLog) OnActionSkipped(name, _ string) {
	p.events = append(p.events, "skipped:"+name)
}

func (p *progressLog) OnActionTimeout(name string, _ time.Duration) {
	p.events = append(p.events, "timeout:"+name)
}

func (p *progressLog) OnActionCancelled(name string) {
	p.events = append(p.events, "cancelled:"+name)
}
func (p *progressLog) OnRetryAttempt(string, int, int, error) {}
func (p *progressLog) OnForEachProgress(string, int, int)     {}
func (p *progressLog) OnPhaseStart(int, []string)             {}
func (p *progressLog) OnPhaseComplete(int)                    {}
func (p *progressLog) OnFinallyStart()                        {}
func (p *progressLog) OnFinallyComplete()                     {}

func TestExecute_ActionMode_NoWorkflow_ReturnsActionEnvelope(t *testing.T) {
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&mockProvider{
		name:   "static",
		output: &provider.Output{Data: "hello"},
	}))

	child := newTestSolution(map[string]*resolver.Resolver{
		"greeting": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
	}, nil)

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": child}}),
		WithRegistry(reg),
	)

	ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
	out, err := p.Execute(ctx, &Input{Source: "child"})
	require.NoError(t, err)
	require.NotNil(t, out)

	data, ok := out.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "success", data["status"])
	assert.Equal(t, true, data["success"], "action capability must emit success boolean even without child workflow")
	_, hasWorkflow := data["workflow"]
	assert.False(t, hasWorkflow)
	resolversMap, ok := data["resolvers"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "hello", resolversMap["greeting"])
}

func TestExecute_ActionMode_ExplicitActionsExcluded(t *testing.T) {
	var mu sync.Mutex
	var executed []string

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&callbackProvider{
		name: "recorder",
		fn: func(_ context.Context, input any) (*provider.Output, error) {
			m, _ := input.(map[string]any)
			step, _ := m["step"].(string)
			mu.Lock()
			executed = append(executed, step)
			mu.Unlock()
			return &provider.Output{Data: map[string]any{"success": true}}, nil
		},
	}))

	lit := func(v string) *spec.ValueRef { return &spec.ValueRef{Literal: v} }
	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "child-explicit"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"prep": {
						Provider: "recorder",
						Explicit: true,
						Inputs:   map[string]*spec.ValueRef{"step": lit("prep")},
					},
					"build": {
						Provider:  "recorder",
						DependsOn: []string{"prep"},
						Inputs:    map[string]*spec.ValueRef{"step": lit("build")},
					},
					"deploy-optional": {
						Provider: "recorder",
						Explicit: true,
						Inputs:   map[string]*spec.ValueRef{"step": lit("deploy-optional")},
					},
					"post-optional": {
						Provider:  "recorder",
						Explicit:  true,
						DependsOn: []string{"deploy-optional"},
						Inputs:    map[string]*spec.ValueRef{"step": lit("post-optional")},
					},
				},
				Finally: map[string]*action.Action{
					"cleanup": {
						Provider: "recorder",
						Inputs:   map[string]*spec.ValueRef{"step": lit("cleanup")},
					},
				},
			},
		},
	}

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": child}}),
		WithRegistry(reg),
	)

	ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
	out, err := p.Execute(ctx, &Input{Source: "child"})
	require.NoError(t, err)

	data := out.Data.(map[string]any)
	assert.Equal(t, "success", data["status"])
	assert.Equal(t, true, data["success"])

	assert.Equal(t, []string{"prep", "build", "cleanup"}, executed,
		"non-explicit action must pull in its explicit dependency and run finally, while standalone explicit actions stay excluded")
}

func TestExecute_ActionMode_InvalidWorkflow_Validation(t *testing.T) {
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&mockProvider{
		name:   "static",
		output: &provider.Output{Data: "resolved-val"},
	}))

	// Action references unregistered provider -> fails action.ValidateWorkflow.
	invalidChild := &solution.Solution{
		Metadata: solution.Metadata{Name: "bad-wf"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"r1": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "static"}},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"broken": {Provider: "missing-provider"},
				},
			},
		},
	}

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"bad": invalidChild}}),
		WithRegistry(reg),
	)

	t.Run("propagateErrors true returns validation error", func(t *testing.T) {
		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
		_, err := p.Execute(ctx, &Input{Source: "bad"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "workflow validation failed")
	})

	t.Run("propagateErrors false records _workflow error in failed envelope", func(t *testing.T) {
		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
		out, err := p.Execute(ctx, &Input{
			Source:          "bad",
			PropagateErrors: boolPtr(false),
		})
		require.NoError(t, err)
		require.NotNil(t, out)
		require.NotEmpty(t, out.Warnings)

		data := out.Data.(map[string]any)
		assert.Equal(t, "failed", data["status"])
		assert.Equal(t, false, data["success"])

		resolversMap := data["resolvers"].(map[string]any)
		assert.Equal(t, "resolved-val", resolversMap["r1"], "resolved values must survive workflow validation failure")

		errs := data["errors"].([]map[string]any)
		require.Len(t, errs, 1)
		assert.Equal(t, "_workflow", errs[0]["resolver"])
		assert.Contains(t, errs[0]["message"], "workflow validation failed")
	})
}

func TestExecute_ActionMode_WorkflowFailure_PropagateFalse_PreservesPartialResult(t *testing.T) {
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&callbackProvider{
		name: "failer",
		fn: func(_ context.Context, input any) (*provider.Output, error) {
			m, _ := input.(map[string]any)
			if m["fail"] == true {
				return nil, errors.New("boom")
			}
			return &provider.Output{Data: map[string]any{"success": true}}, nil
		},
	}))

	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "partial-wf"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"step1": {
						Provider: "failer",
						Inputs:   map[string]*spec.ValueRef{"fail": {Literal: true}},
					},
					"step2": {
						Provider:  "failer",
						DependsOn: []string{"step1"},
						Inputs:    map[string]*spec.ValueRef{"fail": {Literal: false}},
					},
				},
			},
		},
	}

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": child}}),
		WithRegistry(reg),
	)

	ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
	out, err := p.Execute(ctx, &Input{
		Source:          "child",
		PropagateErrors: boolPtr(false),
	})
	require.NoError(t, err)
	require.NotEmpty(t, out.Warnings)

	data := out.Data.(map[string]any)
	assert.Equal(t, "failed", data["status"])
	assert.Equal(t, false, data["success"])

	wf, ok := data["workflow"].(map[string]any)
	require.True(t, ok, "PartialResult must populate workflow summary on action failure")
	assert.Equal(t, "failed", wf["finalStatus"])
	assert.Equal(t, []string{"step1"}, wf["failedActions"])
	assert.Equal(t, []string{"step2"}, wf["skippedActions"])
}

func TestExecute_PartialResolverValuesOnFailure_PropagateFalse(t *testing.T) {
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&mockProvider{
		name:   "ok-prov",
		output: &provider.Output{Data: "good-val"},
	}))
	require.NoError(t, reg.Register(&mockProvider{
		name: "bad-prov",
		err:  errors.New("step2 failed"),
	}))

	child := newTestSolution(map[string]*resolver.Resolver{
		"good": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "ok-prov"}},
			},
		},
		"bad": {
			DependsOn: []string{"good"},
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "bad-prov"}},
			},
		},
	}, nil)

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": child}}),
		WithRegistry(reg),
	)

	ctx := provider.WithExecutionMode(testContext(), provider.CapabilityFrom)
	out, err := p.Execute(ctx, &Input{
		Source:          "child",
		PropagateErrors: boolPtr(false),
	})
	require.NoError(t, err)
	require.NotEmpty(t, out.Warnings)

	data := out.Data.(map[string]any)
	assert.Equal(t, "failed", data["status"])
	resolversMap := data["resolvers"].(map[string]any)
	assert.Equal(t, "good-val", resolversMap["good"])
}

func TestExecute_ChildMetadataAndCELCostLimit(t *testing.T) {
	globalLimit := celexp.GetDefaultCostLimit()
	if globalLimit == 0 {
		t.Skip("global CEL cost limit is disabled")
	}

	var capturedMeta *provider.SolutionMeta
	var capturedLimit uint64
	var hasLimit bool

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&callbackProvider{
		name: "inspector",
		fn: func(ctx context.Context, _ any) (*provider.Output, error) {
			capturedMeta, _ = provider.SolutionMetadataFromContext(ctx)
			capturedLimit, hasLimit = celexp.CostLimitFromContext(ctx)
			return &provider.Output{Data: map[string]any{"success": true}}, nil
		},
	}))

	childVer := semver.MustParse("2.3.4")
	childCost := uint64(800)
	child := &solution.Solution{
		Metadata: solution.Metadata{
			Name:    "child-meta-sol",
			Version: childVer,
		},
		Spec: solution.Spec{
			Options: &solution.SpecOptions{
				CEL: &solution.CELOptions{CostLimit: &childCost},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"inspect": {Provider: "inspector"},
				},
			},
		},
	}

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": child}}),
		WithRegistry(reg),
	)

	t.Run("child receives its own metadata and CEL cost limit", func(t *testing.T) {
		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
		ctx = provider.WithSolutionMetadata(ctx, &provider.SolutionMeta{Name: "parent-sol"})

		_, err := p.Execute(ctx, &Input{Source: "child"})
		require.NoError(t, err)
		require.NotNil(t, capturedMeta)
		assert.Equal(t, "child-meta-sol", capturedMeta.Name)
		assert.Equal(t, "2.3.4", capturedMeta.Version)
		assert.True(t, hasLimit)
		assert.Equal(t, uint64(800), capturedLimit)
	})

	t.Run("parent CEL cost limit caps higher child limit", func(t *testing.T) {
		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
		ctx = celexp.ContextWithCostLimit(ctx, 300)

		_, err := p.Execute(ctx, &Input{Source: "child"})
		require.NoError(t, err)
		assert.True(t, hasLimit)
		assert.Equal(t, uint64(300), capturedLimit)
	})
}

func TestExecute_InheritsParentExecutorConfig(t *testing.T) {
	t.Run("inherits max concurrency, progress prefix, ioStreams, and cwd", func(t *testing.T) {
		var inFlight atomic.Int32
		var maxInFlight atomic.Int32
		var streamBuf bytes.Buffer
		var observedCwd string
		var mu sync.Mutex

		reg := provider.NewRegistry()
		solProv := New(WithRegistry(reg))
		require.NoError(t, reg.Register(solProv))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "worker",
			fn: func(ctx context.Context, input any) (*provider.Output, error) {
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				inFlight.Add(-1)

				if streams, ok := provider.IOStreamsFromContext(ctx); ok && streams != nil && streams.Out != nil {
					mu.Lock()
					_, _ = streams.Out.Write([]byte("x"))
					mu.Unlock()
				}
				if m, ok := input.(map[string]any); ok {
					if cwd, isStr := m["cwd"].(string); isStr && cwd != "" {
						mu.Lock()
						observedCwd = cwd
						mu.Unlock()
					}
				}
				return &provider.Output{Data: map[string]any{"success": true}}, nil
			},
		}))

		cwdExpr := celexp.Expression("__cwd")
		child := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-conc"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"a1": {Provider: "worker", Inputs: map[string]*spec.ValueRef{"cwd": {Expr: &cwdExpr}}},
						"a2": {Provider: "worker"},
						"a3": {Provider: "worker"},
					},
				},
			},
		}
		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{"child-pkg@1.0.0": child},
		}))

		rec := &progressLog{}
		streams := &provider.IOStreams{Out: &streamBuf}
		parentExec := action.NewExecutor(
			action.WithRegistry(reg),
			action.WithMaxConcurrency(1),
			action.WithProgressCallback(rec),
			action.WithIOStreams(streams),
			action.WithCwd("/inherited/parent/cwd"),
		)

		parentWorkflow := &action.Workflow{
			Actions: map[string]*action.Action{
				"invoke-child": {
					Provider: ProviderName,
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "child-pkg@1.0.0"},
					},
				},
			},
		}

		res, err := parentExec.Execute(testContext(), parentWorkflow)
		require.NoError(t, err)
		assert.Equal(t, action.ExecutionSucceeded, res.FinalStatus)
		assert.Equal(t, int32(1), maxInFlight.Load(), "child workflow must respect parent MaxConcurrency=1")
		assert.Equal(t, "xxx", streamBuf.String(), "child actions must inherit parent IOStreams")
		assert.Equal(t, "/inherited/parent/cwd", observedCwd, "child actions must inherit parent Cwd")

		assert.Contains(t, rec.events, "start:invoke-child")
		assert.Contains(t, rec.events, "start:[solution:child-pkg@1.0.0] a1")
		assert.Contains(t, rec.events, "complete:[solution:child-pkg@1.0.0] a1")
		assert.Contains(t, rec.events, "complete:invoke-child")
	})

	t.Run("inherits parent default timeout", func(t *testing.T) {
		reg := provider.NewRegistry()
		solProv := New(WithRegistry(reg))
		require.NoError(t, reg.Register(solProv))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "sleeper",
			fn: func(ctx context.Context, _ any) (*provider.Output, error) {
				select {
				case <-time.After(2 * time.Second):
					return &provider.Output{Data: map[string]any{"success": true}}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}))

		child := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-timeout"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"slow": {Provider: "sleeper"},
					},
				},
			},
		}
		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{"child-slow": child},
		}))

		parentExec := action.NewExecutor(
			action.WithRegistry(reg),
			action.WithDefaultTimeout(40*time.Millisecond),
		)

		parentWorkflow := &action.Workflow{
			Actions: map[string]*action.Action{
				"invoke": {
					Provider: ProviderName,
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "child-slow"},
					},
				},
			},
		}

		start := time.Now()
		_, err := parentExec.Execute(testContext(), parentWorkflow)
		require.Error(t, err)
		assert.Less(t, time.Since(start), time.Second, "child action must time out quickly under inherited DefaultTimeout")
	})
}

func TestExecute_ConcurrentSharedSolution_RaceFree(t *testing.T) {
	reg := provider.NewRegistry()
	solProv := New(WithRegistry(reg))
	require.NoError(t, reg.Register(solProv))
	require.NoError(t, reg.Register(&callbackProvider{
		name: "noop-step",
		fn: func(_ context.Context, _ any) (*provider.Output, error) {
			return &provider.Output{Data: map[string]any{"success": true}}, nil
		},
	}))

	// Intentionally leave Resolver.Name and Action.Name empty on the shared
	// struct literal to verify concurrent executions do not race under -race.
	sharedChild := &solution.Solution{
		Metadata: solution.Metadata{Name: "shared-child"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"val": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "noop-step"}},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"step-a": {Provider: "noop-step"},
					"step-b": {Provider: "noop-step", DependsOn: []string{"step-a"}},
				},
				Finally: map[string]*action.Action{
					"cleanup": {Provider: "noop-step"},
				},
			},
		},
	}
	solProv.Configure(WithLoader(&mockLoader{
		solutions: map[string]*solution.Solution{"shared@1.0.0": sharedChild},
	}))

	rec := &progressLog{}
	parentActions := make(map[string]*action.Action, 8)
	for i := range 8 {
		parentActions[fmt.Sprintf("caller-%d", i)] = &action.Action{
			Provider: ProviderName,
			Inputs: map[string]*spec.ValueRef{
				"source": {Literal: "shared@1.0.0"},
			},
		}
	}

	parentExec := action.NewExecutor(
		action.WithRegistry(reg),
		action.WithProgressCallback(rec),
	)
	res, err := parentExec.Execute(testContext(), &action.Workflow{Actions: parentActions})
	require.NoError(t, err)
	assert.Equal(t, action.ExecutionSucceeded, res.FinalStatus)
	assert.NotEmpty(t, rec.events)
}

func TestExecute_ActionMode_RedactsSensitiveChildResolvers(t *testing.T) {
	var actionObservedPin string
	var actionObservedCode any

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&mockProvider{
		name:   "short-pin",
		output: &provider.Output{Data: "99"},
	}))
	require.NoError(t, reg.Register(&mockProvider{
		name:   "num-code",
		output: &provider.Output{Data: 7},
	}))
	require.NoError(t, reg.Register(&mockProvider{
		name:   "pub-val",
		output: &provider.Output{Data: "visible"},
	}))
	require.NoError(t, reg.Register(&callbackProvider{
		name: "consumer",
		fn: func(_ context.Context, input any) (*provider.Output, error) {
			m, _ := input.(map[string]any)
			actionObservedPin, _ = m["pin"].(string)
			actionObservedCode = m["code"]
			return &provider.Output{Data: map[string]any{"success": true}}, nil
		},
	}))

	pinExpr := celexp.Expression("_.pin")
	codeExpr := celexp.Expression("_.code")
	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "child-sensitive"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"pin": {
					Sensitive: true,
					Resolve:   &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "short-pin"}}},
				},
				"code": {
					Sensitive: true,
					Resolve:   &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "num-code"}}},
				},
				"public": {
					Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "pub-val"}}},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"consume": {
						Provider: "consumer",
						Inputs: map[string]*spec.ValueRef{
							"pin":  {Expr: &pinExpr},
							"code": {Expr: &codeExpr},
						},
					},
				},
			},
		},
	}

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": child}}),
		WithRegistry(reg),
	)

	ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
	out, err := p.Execute(ctx, &Input{Source: "child"})
	require.NoError(t, err)

	// Child actions still consume raw sensitive values internally.
	assert.Equal(t, "99", actionObservedPin)
	assert.EqualValues(t, 7, actionObservedCode)

	// Parent-visible action envelope masks sensitive resolvers regardless of length or scalar type.
	data := out.Data.(map[string]any)
	resolversMap := data["resolvers"].(map[string]any)
	assert.Equal(t, redact.RedactedPlaceholder, resolversMap["pin"])
	assert.Equal(t, redact.RedactedPlaceholder, resolversMap["code"])
	assert.Equal(t, "visible", resolversMap["public"])
}

func TestExecute_TimeoutVsCallerCancellation(t *testing.T) {
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&callbackProvider{
		name: "slow",
		fn: func(ctx context.Context, _ any) (*provider.Output, error) {
			select {
			case <-time.After(2 * time.Second):
				return &provider.Output{Data: "late"}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}))

	child := newTestSolution(map[string]*resolver.Resolver{
		"r": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "slow"}}}},
	}, nil)

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"slow-child": child}}),
		WithRegistry(reg),
	)

	short := "25ms"

	t.Run("input timeout with propagateErrors false returns failed envelope", func(t *testing.T) {
		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityFrom)
		out, err := p.Execute(ctx, &Input{
			Source:          "slow-child",
			Timeout:         &short,
			PropagateErrors: boolPtr(false),
		})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, "failed", data["status"])
	})

	t.Run("input timeout with propagateErrors true returns error", func(t *testing.T) {
		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityFrom)
		_, err := p.Execute(ctx, &Input{
			Source:  "slow-child",
			Timeout: &short,
		})
		require.Error(t, err)
	})

	t.Run("caller context cancellation propagates even when propagateErrors is false", func(t *testing.T) {
		ctx, cancel := context.WithCancel(provider.WithExecutionMode(testContext(), provider.CapabilityFrom))
		cancel()

		_, err := p.Execute(ctx, &Input{
			Source:          "slow-child",
			PropagateErrors: boolPtr(false),
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestExecute_ActionMode_GraphBuildFailure_PropagateFalse(t *testing.T) {
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&mockProvider{
		name:   "noop",
		output: &provider.Output{Data: map[string]any{"success": true}},
	}))

	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "bad-graph"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"step": {
						Provider: "noop",
						ForEach:  &spec.ForEachClause{In: &spec.ValueRef{Literal: "not-an-array"}},
					},
				},
			},
		},
	}

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"bad-graph": child}}),
		WithRegistry(reg),
	)

	ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
	out, err := p.Execute(ctx, &Input{
		Source:          "bad-graph",
		PropagateErrors: boolPtr(false),
	})
	require.NoError(t, err)
	data := out.Data.(map[string]any)
	assert.Equal(t, "failed", data["status"])
	assert.Equal(t, false, data["success"])

	errs := data["errors"].([]map[string]any)
	require.Len(t, errs, 1)
	assert.Equal(t, "_workflow", errs[0]["resolver"])
	assert.Contains(t, errs[0]["message"], "forEach.in must evaluate to an array")
}

func TestExecute_SolutionDirectoryCanonicalizesRelativeSource(t *testing.T) {
	reg := provider.NewRegistry()
	solProv := New(WithRegistry(reg))
	require.NoError(t, reg.Register(solProv))
	require.NoError(t, reg.Register(&mockProvider{
		name:   "noop",
		output: &provider.Output{Data: map[string]any{"success": true}},
	}))

	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "nested-child"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"step": {Provider: "noop"},
				},
			},
		},
	}

	const resolvedPath = "/bundle/parent/sub/child.yaml"
	solProv.Configure(WithLoader(&mockLoader{
		solutions: map[string]*solution.Solution{resolvedPath: child},
	}))

	rec := &progressLog{}
	parentExec := action.NewExecutor(
		action.WithRegistry(reg),
		action.WithProgressCallback(rec),
	)

	ctx := testContext()
	ctx = provider.WithWorkingDirectory(ctx, "/unrelated/cwd")
	ctx = provider.WithSolutionDirectory(ctx, "/bundle/parent")

	res, err := parentExec.Execute(ctx, &action.Workflow{
		Actions: map[string]*action.Action{
			"run-nested": {
				Provider: ProviderName,
				Inputs: map[string]*spec.ValueRef{
					"source": {Literal: "./sub/child.yaml"},
				},
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, action.ExecutionSucceeded, res.FinalStatus)
	assert.Contains(t, rec.events, "start:[solution:/bundle/parent/sub/child.yaml] step")
}

func TestExecute_PreservesParentZeroConcurrencyAndEmptyOutputDirOverrides(t *testing.T) {
	unwantedOutDir := filepath.Join(t.TempDir(), "app-config-default-out")
	appCfg := &config.Config{
		Action: config.ActionConfig{
			DefaultTimeout: "30s",
			GracePeriod:    "5s",
			MaxConcurrency: 1,
			OutputDir:      unwantedOutDir,
		},
	}

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once

	reg := provider.NewRegistry()
	solProv := New(WithRegistry(reg))
	require.NoError(t, reg.Register(solProv))
	require.NoError(t, reg.Register(&callbackProvider{
		name: "barrier-worker",
		fn: func(ctx context.Context, _ any) (*provider.Output, error) {
			outDir, hasOut := provider.OutputDirectoryFromContext(ctx)
			if hasOut && outDir != "" {
				return nil, fmt.Errorf("unexpected child output directory %q", outDir)
			}
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur >= 2 {
				releaseOnce.Do(func() { close(release) })
			}
			select {
			case <-release:
			case <-ctx.Done():
				inFlight.Add(-1)
				return nil, ctx.Err()
			}
			inFlight.Add(-1)
			return &provider.Output{Data: map[string]any{"success": true}}, nil
		},
	}))

	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "child-overrides"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"p1": {Provider: "barrier-worker"},
					"p2": {Provider: "barrier-worker"},
				},
			},
		},
	}
	solProv.Configure(WithLoader(&mockLoader{
		solutions: map[string]*solution.Solution{"child-overrides": child},
	}))

	// Parent explicitly runs with MaxConcurrency=0 (unlimited) and no OutputDirectory
	// on context (equivalent to --max-action-concurrency=0 --output-dir=""), while
	// application config carries MaxConcurrency=1 and OutputDir=unwantedOutDir.
	parentExec := action.NewExecutor(
		action.WithRegistry(reg),
		action.WithMaxConcurrency(0),
		action.WithDefaultTimeout(2*time.Second),
	)

	ctx := config.WithConfig(testContext(), appCfg)
	res, err := parentExec.Execute(ctx, &action.Workflow{
		Actions: map[string]*action.Action{
			"run-child": {
				Provider: ProviderName,
				Inputs: map[string]*spec.ValueRef{
					"source": {Literal: "child-overrides"},
				},
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, action.ExecutionSucceeded, res.FinalStatus)
	assert.GreaterOrEqual(t, maxInFlight.Load(), int32(2), "child workflow must inherit parent MaxConcurrency=0 (unlimited) instead of reverting to config MaxConcurrency=1")

	_, statErr := os.Stat(unwantedOutDir)
	assert.True(t, os.IsNotExist(statErr), "child workflow must not recreate application-config OutputDir when parent opted out")
}

func TestExecute_RedactsCredentialsFromProgressAndWarnings(t *testing.T) {
	const (
		trackedMarker = "tracked-fixture-value"
		rawURL        = "https://example.com/deploy.yaml?ref=" + trackedMarker
		redactedURL   = "https://example.com/deploy.yaml?ref=" + redact.RedactedPlaceholder
	)

	t.Run("redacts tracked URL credential from progress, warnings, WhatIf, and errors while preserving errors.Is", func(t *testing.T) {
		var observedAncestors []string
		sentinelErr := errors.New("step failed with " + trackedMarker)

		reg := provider.NewRegistry()
		solProv := New(WithRegistry(reg))
		require.NoError(t, reg.Register(solProv))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "step-runner",
			fn: func(ctx context.Context, input any) (*provider.Output, error) {
				observedAncestors = AncestorStackFromContext(ctx)
				m, _ := input.(map[string]any)
				if m["fail"] == true {
					return nil, sentinelErr
				}
				return &provider.Output{Data: map[string]any{"success": true}}, nil
			},
		}))

		okChild := &solution.Solution{
			Metadata: solution.Metadata{Name: "url-child"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"deploy": {Provider: "step-runner"},
					},
				},
			},
		}
		failChildURL := "https://example.com/fail.yaml?ref=" + trackedMarker
		failChild := &solution.Solution{
			Metadata: solution.Metadata{Name: "url-fail-child"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"deploy": {
							Provider: "step-runner",
							Inputs:   map[string]*spec.ValueRef{"fail": {Literal: true}},
						},
					},
				},
			},
		}
		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{
				rawURL:       okChild,
				failChildURL: failChild,
			},
		}))

		tracker := redact.NewTracker()
		tracker.Track(trackedMarker)
		ctx := redact.WithTracker(testContext(), tracker)

		// WhatIf scrubs tracked credentials.
		whatIfMsg, err := solProv.Descriptor().WhatIf(ctx, &Input{Source: rawURL})
		require.NoError(t, err)
		assert.Contains(t, whatIfMsg, redactedURL)
		assert.NotContains(t, whatIfMsg, trackedMarker)

		rec := &progressLog{}
		parentExec := action.NewExecutor(
			action.WithRegistry(reg),
			action.WithProgressCallback(rec),
		)

		res, err := parentExec.Execute(ctx, &action.Workflow{
			Actions: map[string]*action.Action{
				"invoke-url": {
					Provider: ProviderName,
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: rawURL},
					},
				},
			},
		})
		require.NoError(t, err)
		assert.Equal(t, action.ExecutionSucceeded, res.FinalStatus)
		assert.Equal(t, []string{rawURL}, observedAncestors)
		assert.Contains(t, rec.events, "start:[solution:"+redactedURL+"] deploy")
		for _, ev := range rec.events {
			assert.NotContains(t, ev, trackedMarker)
		}

		// propagateErrors: false scrubs Warnings as well.
		actionCtx := provider.WithExecutionMode(ctx, provider.CapabilityAction)
		out, err := solProv.Execute(actionCtx, &Input{
			Source:          failChildURL,
			PropagateErrors: boolPtr(false),
		})
		require.NoError(t, err)
		require.NotEmpty(t, out.Warnings)
		for _, w := range out.Warnings {
			assert.NotContains(t, w, trackedMarker)
		}

		// propagateErrors: true scrubs error text while preserving errors.Is.
		_, err = solProv.Execute(actionCtx, &Input{
			Source:          failChildURL,
			PropagateErrors: boolPtr(true),
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), trackedMarker)
		assert.ErrorIs(t, err, sentinelErr)
	})

	t.Run("redacts short marked source inputs across load and cycle errors", func(t *testing.T) {
		const shortSourceFixture = "s9"
		loadSentinel := fmt.Errorf("missing catalog entry %q", shortSourceFixture)

		solProv := New(
			WithLoader(&mockLoader{err: loadSentinel}),
			WithRegistry(provider.NewRegistry()),
		)

		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
		ctx = provider.WithSecretProperties(ctx, map[string]bool{"source": true})

		// propagateErrors: false load failure scrubs both _loader message and Warnings.
		out, err := solProv.Execute(ctx, &Input{
			Source:          shortSourceFixture,
			PropagateErrors: boolPtr(false),
		})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		errs := data["errors"].([]map[string]any)
		require.Len(t, errs, 1)
		assert.NotContains(t, errs[0]["message"], shortSourceFixture)
		require.NotEmpty(t, out.Warnings)
		assert.NotContains(t, out.Warnings[0], shortSourceFixture)

		// propagateErrors: true load failure scrubs error text while preserving errors.Is.
		_, err = solProv.Execute(ctx, &Input{
			Source:          shortSourceFixture,
			PropagateErrors: boolPtr(true),
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), shortSourceFixture)
		assert.ErrorIs(t, err, loadSentinel)

		// Circular reference error also scrubs the short source value.
		cycleCtx, pushErr := PushAncestor(ctx, shortSourceFixture)
		require.NoError(t, pushErr)
		_, err = solProv.Execute(cycleCtx, &Input{Source: shortSourceFixture})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "circular reference detected")
		assert.NotContains(t, err.Error(), shortSourceFixture)
	})
}

// --- New Constructor Tests ---

func TestNew(t *testing.T) {
	loader := &mockLoader{}
	reg := provider.NewRegistry()

	p := New(
		WithLoader(loader),
		WithRegistry(reg),
	)

	assert.NotNil(t, p)
	assert.NotNil(t, p.loader)
	assert.NotNil(t, p.registry)
	assert.NotNil(t, p.descriptor)
}

func TestNew_NoOptions(t *testing.T) {
	p := New()
	assert.NotNil(t, p)
	assert.Nil(t, p.loader)
	assert.Nil(t, p.registry)
	assert.NotNil(t, p.descriptor)
}

// --- ident helpers ---

func TestIsIdentChar(t *testing.T) {
	assert.True(t, isIdentChar('a'))
	assert.True(t, isIdentChar('Z'))
	assert.True(t, isIdentChar('0'))
	assert.True(t, isIdentChar('_'))
	assert.False(t, isIdentChar('.'))
	assert.False(t, isIdentChar(' '))
	assert.False(t, isIdentChar('-'))
}

func TestIsIdentStartChar(t *testing.T) {
	assert.True(t, isIdentStartChar('a'))
	assert.True(t, isIdentStartChar('Z'))
	assert.True(t, isIdentStartChar('_'))
	assert.False(t, isIdentStartChar('0'))
	assert.False(t, isIdentStartChar('.'))
}

// --- filterResolvers Tests ---

func TestFilterResolvers(t *testing.T) {
	allResolvers := []*resolver.Resolver{
		{Name: "greeting"},
		{Name: "echo-param"},
		{Name: "db-config"},
	}

	t.Run("empty allowlist returns all", func(t *testing.T) {
		result, err := filterResolvers(allResolvers, nil)
		require.NoError(t, err)
		assert.Len(t, result, 3)
	})

	t.Run("empty slice allowlist returns all", func(t *testing.T) {
		result, err := filterResolvers(allResolvers, []string{})
		require.NoError(t, err)
		assert.Len(t, result, 3)
	})

	t.Run("single resolver selected", func(t *testing.T) {
		result, err := filterResolvers(allResolvers, []string{"greeting"})
		require.NoError(t, err)
		require.Len(t, result, 1)
		assert.Equal(t, "greeting", result[0].Name)
	})

	t.Run("multiple resolvers selected", func(t *testing.T) {
		result, err := filterResolvers(allResolvers, []string{"greeting", "db-config"})
		require.NoError(t, err)
		require.Len(t, result, 2)
		assert.Equal(t, "greeting", result[0].Name)
		assert.Equal(t, "db-config", result[1].Name)
	})

	t.Run("preserves requested order", func(t *testing.T) {
		result, err := filterResolvers(allResolvers, []string{"db-config", "greeting"})
		require.NoError(t, err)
		require.Len(t, result, 2)
		assert.Equal(t, "db-config", result[0].Name)
		assert.Equal(t, "greeting", result[1].Name)
	})

	t.Run("nonexistent resolver returns error", func(t *testing.T) {
		_, err := filterResolvers(allResolvers, []string{"greeting", "nonexistent"})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "nonexistent")
		assert.Contains(t, err.Error(), "does not exist")
	})
}

// --- timeout Tests ---

func TestInput_TimeoutDuration(t *testing.T) {
	t.Run("nil timeout returns false", func(t *testing.T) {
		in := &Input{Source: "test.yaml"}
		_, ok, err := in.timeoutDuration()
		assert.NoError(t, err)
		assert.False(t, ok)
	})

	t.Run("empty string returns false", func(t *testing.T) {
		empty := ""
		in := &Input{Source: "test.yaml", Timeout: &empty}
		_, ok, err := in.timeoutDuration()
		assert.NoError(t, err)
		assert.False(t, ok)
	})

	t.Run("valid duration", func(t *testing.T) {
		s := "30s"
		in := &Input{Source: "test.yaml", Timeout: &s}
		d, ok, err := in.timeoutDuration()
		assert.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, 30*time.Second, d)
	})

	t.Run("invalid duration string", func(t *testing.T) {
		s := "not-a-duration"
		in := &Input{Source: "test.yaml", Timeout: &s}
		_, _, err := in.timeoutDuration()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid timeout")
	})

	t.Run("negative duration", func(t *testing.T) {
		s := "-5s"
		in := &Input{Source: "test.yaml", Timeout: &s}
		_, _, err := in.timeoutDuration()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "must be positive")
	})
}

// --- decodeInput Tests for new fields ---

func TestDecodeInput_Resolvers(t *testing.T) {
	t.Run("resolvers as []any of strings", func(t *testing.T) {
		result, err := decodeInput(map[string]any{
			"source":    "child.yaml",
			"resolvers": []any{"greeting", "config"},
		})
		require.NoError(t, err)
		in := result.(*Input)
		assert.Equal(t, []string{"greeting", "config"}, in.Resolvers)
	})

	t.Run("resolvers as []string", func(t *testing.T) {
		caller := []string{"greeting"}
		result, err := decodeInput(map[string]any{
			"source":    "child.yaml",
			"resolvers": caller,
		})
		require.NoError(t, err)
		in := result.(*Input)
		assert.Equal(t, []string{"greeting"}, in.Resolvers)
		caller[0] = "mutated"
		assert.Equal(t, []string{"greeting"}, in.Resolvers)
	})

	t.Run("resolvers as empty []string preserves non-nil slice", func(t *testing.T) {
		result, err := decodeInput(map[string]any{
			"source":    "child.yaml",
			"resolvers": []string{},
		})
		require.NoError(t, err)
		in := result.(*Input)
		require.NotNil(t, in.Resolvers)
		assert.Empty(t, in.Resolvers)
	})

	t.Run("resolvers with non-string element", func(t *testing.T) {
		_, err := decodeInput(map[string]any{
			"source":    "child.yaml",
			"resolvers": []any{"greeting", 42},
		})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "resolvers[1]")
	})

	t.Run("resolvers invalid type", func(t *testing.T) {
		_, err := decodeInput(map[string]any{
			"source":    "child.yaml",
			"resolvers": "not-an-array",
		})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "array of strings")
	})
}

func TestDecodeInput_Timeout(t *testing.T) {
	t.Run("valid timeout", func(t *testing.T) {
		result, err := decodeInput(map[string]any{
			"source":  "child.yaml",
			"timeout": "30s",
		})
		require.NoError(t, err)
		in := result.(*Input)
		require.NotNil(t, in.Timeout)
		assert.Equal(t, "30s", *in.Timeout)
	})

	t.Run("timeout invalid type", func(t *testing.T) {
		_, err := decodeInput(map[string]any{
			"source":  "child.yaml",
			"timeout": 30,
		})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "timeout")
	})
}

func TestBuildDescriptor_WhatIf(t *testing.T) {
	p := New()
	ctx := context.Background()
	desc := p.Descriptor()
	require.NotNil(t, desc.WhatIf)

	t.Run("struct input with source", func(t *testing.T) {
		src := "my-solution.yaml"
		input := &Input{Source: src}
		msg, err := desc.WhatIf(ctx, input)
		require.NoError(t, err)
		assert.Contains(t, msg, "my-solution.yaml")
	})

	t.Run("map input with source", func(t *testing.T) {
		input := map[string]any{"source": "child.yaml"}
		msg, err := desc.WhatIf(ctx, input)
		require.NoError(t, err)
		assert.Contains(t, msg, "child.yaml")
	})

	t.Run("map input without source", func(t *testing.T) {
		input := map[string]any{}
		msg, err := desc.WhatIf(ctx, input)
		require.NoError(t, err)
		assert.Contains(t, msg, "sub-solution")
	})

	t.Run("unknown input type", func(t *testing.T) {
		msg, err := desc.WhatIf(ctx, 42)
		require.NoError(t, err)
		assert.Contains(t, msg, "sub-solution")
	})
}

func TestExtractRefsFromValue_Default(t *testing.T) {
	// nil and other non-string/non-map types hit the default branch
	result := extractRefsFromValue(nil)
	assert.Nil(t, result)

	result = extractRefsFromValue(42)
	assert.Nil(t, result)

	result = extractRefsFromValue([]string{"a", "b"})
	assert.Nil(t, result)
}

func TestIsLocalFileSource(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   bool
	}{
		{"absolute path", "/home/user/solution.yaml", true},
		{"relative dot-slash", "./child.yaml", true},
		{"relative parent", "../sibling/child.yaml", true},
		{"yaml extension", "child.yaml", true},
		{"yml extension", "child.yml", true},
		{"json extension", "child.json", true},
		{"subpath without extension", "sub/child", true},
		{"https url ending in yaml", "https://example.com/sol.yaml", false},
		{"http url ending in json", "http://example.com/sol.json", false},
		{"oci remote ref", "ghcr.io/example-org/deploy@2.0.0", false},
		{"oci scheme ref", "oci://ghcr.io/example-org/deploy:latest", false},
		{"catalog reference", "deploy-to-k8s@2.0.0", false},
		{"bare name", "my-solution", false},
		{"catalog with version", "infra-config@1.0.0", false},
		{"stdin", "-", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isLocalFileSource(tt.source))
		})
	}
}

func TestClose_NoClients(t *testing.T) {
	p := New()
	// Must not panic.
	p.Close()
}

func TestClose_KillsClients(t *testing.T) {
	// Close should clear childClients even when they're nil (simulating no actual processes).
	p := New()
	p.mu.Lock()
	p.childClients = nil
	p.mu.Unlock()
	p.Close()
	assert.Nil(t, p.childClients)
}

func TestAutoResolveChildProviders_NilOfficialProviders(t *testing.T) {
	reg := provider.NewRegistry()
	p := New(WithRegistry(reg))
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"test": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "exec"}}}},
			},
		},
	}
	// Should return immediately — no panic, no error, nothing fetched.
	_, err := p.autoResolveChildProviders(context.Background(), sol, reg)
	assert.NoError(t, err)
	assert.Empty(t, p.childClients)
}

func TestAutoResolveChildProviders_NilPluginFetcher(t *testing.T) {
	officialReg := official.NewRegistry()
	reg := provider.NewRegistry()
	p := New(
		WithRegistry(reg),
		WithOfficialProviders(officialReg),
		// No WithPluginFetcher — simulates missing fetcher.
	)
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"test": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "exec"}}}},
			},
		},
	}
	_, err := p.autoResolveChildProviders(context.Background(), sol, reg)
	assert.NoError(t, err)
	assert.Empty(t, p.childClients)
}

func TestAutoResolveChildProviders_AllRegistered(t *testing.T) {
	// When all providers are already registered, nothing should be resolved.
	reg := provider.NewRegistry()
	// Register a dummy "exec" provider.
	_ = reg.Register(&mockProvider{name: "exec"})

	officialReg := official.NewRegistry()
	p := New(
		WithRegistry(reg),
		WithOfficialProviders(officialReg),
	)
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"test": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "exec"}}}},
			},
		},
	}
	_, err := p.autoResolveChildProviders(context.Background(), sol, reg)
	assert.NoError(t, err)
	assert.Empty(t, p.childClients)
}

func TestAutoResolveChildProviders_NoMissing(t *testing.T) {
	// When solution references no providers at all.
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	p := New(
		WithRegistry(reg),
		WithOfficialProviders(officialReg),
		WithPluginFetcher(&plugin.Fetcher{}),
	)
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"test": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "cel"}}}},
			},
		},
	}
	// "cel" is not in the official registry so nothing to resolve.
	_, err := p.autoResolveChildProviders(context.Background(), sol, reg)
	assert.NoError(t, err)
	assert.Empty(t, p.childClients)
}

func TestAutoResolveChildProviders_DeduplicatesProviders(t *testing.T) {
	// When the same provider appears multiple times, it should only appear once.
	reg := provider.NewRegistry()
	_ = reg.Register(&mockProvider{name: "exec"}) // already registered

	officialReg := official.NewRegistry()
	p := New(
		WithRegistry(reg),
		WithOfficialProviders(officialReg),
	)
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"r1": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "exec"}}}},
				"r2": {Transform: &resolver.TransformPhase{With: []resolver.ProviderTransform{{Provider: "exec"}}}},
			},
		},
	}
	_, err := p.autoResolveChildProviders(context.Background(), sol, reg)
	assert.NoError(t, err)
	assert.Empty(t, p.childClients)
}

func TestAutoResolveChildProviders_FetchFails(t *testing.T) {
	// When a provider IS in the official registry but the fetcher returns an
	// error (no catalog has the binary), the function should surface the error.
	reg := provider.NewRegistry()
	officialReg := official.NewRegistryFrom([]official.Provider{
		{Name: "fake-provider", DefaultVersion: "latest"},
	})

	// Create a fetcher with an empty local catalog — resolution will fail.
	local, err := catalog.NewLocalCatalogAt(t.TempDir(), logr.Discard())
	require.NoError(t, err)
	catalogFetcher, err := catalog.NewPluginFetcher(logr.Discard(), local)
	require.NoError(t, err)

	p := New(
		WithRegistry(reg),
		WithOfficialProviders(officialReg),
		WithPluginFetcher(plugin.NewFetcher(plugin.FetcherConfig{
			CatalogFetcher: catalogFetcher,
			Cache:          plugin.NewCache(t.TempDir()),
			Platform:       "linux/amd64",
			Logger:         logr.Discard(),
		})),
	)
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"test": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "fake-provider"}}}},
			},
		},
	}
	_, err = p.autoResolveChildProviders(context.Background(), sol, reg)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "auto-fetching child solution providers")
}

func TestAutoResolveChildProviders_WorkflowActions(t *testing.T) {
	// Providers in workflow.actions and workflow.finally are also resolved.
	reg := provider.NewRegistry()
	_ = reg.Register(&mockProvider{name: "exec"})

	officialReg := official.NewRegistryFrom([]official.Provider{
		{Name: "exec", DefaultVersion: "latest"},
		{Name: "git", DefaultVersion: "latest"},
	})

	local, err := catalog.NewLocalCatalogAt(t.TempDir(), logr.Discard())
	require.NoError(t, err)
	catalogFetcher, err := catalog.NewPluginFetcher(logr.Discard(), local)
	require.NoError(t, err)

	p := New(
		WithRegistry(reg),
		WithOfficialProviders(officialReg),
		WithPluginFetcher(plugin.NewFetcher(plugin.FetcherConfig{
			CatalogFetcher: catalogFetcher,
			Cache:          plugin.NewCache(t.TempDir()),
			Platform:       "linux/amd64",
			Logger:         logr.Discard(),
		})),
	)

	sol := &solution.Solution{
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"a1": {Provider: "exec"}, // already registered
					"a2": {Provider: "git"},  // missing, official, will fail fetch
				},
				Finally: map[string]*action.Action{
					"cleanup": {Provider: "exec"}, // already registered
				},
			},
		},
	}

	// "git" is official but not registered and not in any catalog — errors on fetch.
	_, err = p.autoResolveChildProviders(context.Background(), sol, reg)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "auto-fetching child solution providers")
}

func TestAutoResolveChildProviders_Close(t *testing.T) {
	// Verify Close() can be called on a provider with no child clients.
	p := New(WithRegistry(provider.NewRegistry()))
	p.Close() // should not panic
	assert.Empty(t, p.childClients)
}

// --- Child Path Resolution & Bundle Extraction Tests ---

type mockBundleLoader struct {
	solutions map[string]*solution.Solution
	bundles   map[string][]byte
	err       error
	gotPaths  []string
}

func (m *mockBundleLoader) Get(ctx context.Context, path string) (*solution.Solution, error) {
	sol, _, err := m.GetWithBundle(ctx, path)
	return sol, err
}

func (m *mockBundleLoader) GetWithBundle(_ context.Context, path string) (*solution.Solution, []byte, error) {
	m.gotPaths = append(m.gotPaths, path)
	if m.err != nil {
		return nil, nil, m.err
	}
	sol, ok := m.solutions[path]
	if !ok {
		return nil, nil, fmt.Errorf("solution %q not found", path)
	}
	return sol, m.bundles[path], nil
}

func buildTestBundleTar(t testing.TB, entries map[string]string) []byte {
	t.Helper()
	root := t.TempDir()
	fileEntries := make([]bundler.FileEntry, 0, len(entries))
	for rel, content := range entries {
		full := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
		fileEntries = append(fileEntries, bundler.FileEntry{RelPath: rel})
	}
	snap, err := bundler.ReadFileSnapshot(root, fileEntries)
	require.NoError(t, err)
	tarData, _, err := bundler.CreateBundleTar(snap, nil)
	require.NoError(t, err)
	return tarData
}

func TestExecute_ChildPathResolution_TwoPhaseAndThreeLevel(t *testing.T) {
	parentDir := t.TempDir()
	childDir := filepath.Join(parentDir, "sub")
	grandDir := filepath.Join(childDir, "grand")
	workDir := t.TempDir()
	outDir := t.TempDir()

	require.NoError(t, os.MkdirAll(filepath.Join(childDir, "templates"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(grandDir, "templates"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(childDir, "templates", "child.tmpl"), []byte("from-child-dir"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(grandDir, "templates", "grand.tmpl"), []byte("from-grand-dir"), 0o600))

	// Pre-create an existing file in outDir so ConflictStrategy=overwrite + Backup=true are exercised.
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "written.txt"), []byte("previous"), 0o600))

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(fileprovider.NewFileProvider()))
	solProv := New(WithRegistry(reg))
	require.NoError(t, reg.Register(solProv))

	grandPath := filepath.Join(grandDir, "grandchild.yaml")
	grandSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "grandchild"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"grand_tmpl": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "read"},
								"path":      {Literal: "templates/grand.tmpl"},
							},
						}},
					},
				},
			},
		},
	}
	grandSol.SetPath(grandPath)

	childPath := filepath.Join(childDir, "child.yaml")
	childTmplRef := "child_tmpl"
	childSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "child"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"child_tmpl": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "read"},
								"path":      {Literal: "templates/child.tmpl"},
							},
						}},
					},
				},
				"grand": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "./grand/grandchild.yaml"},
							},
						}},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"write_out": {
						Provider: "file",
						Inputs: map[string]*spec.ValueRef{
							"operation": {Literal: "write"},
							"path":      {Literal: "written.txt"},
							"content":   {Resolver: &childTmplRef},
						},
					},
				},
			},
		},
	}
	childSol.SetPath(childPath)

	solProv.Configure(WithLoader(&mockLoader{
		solutions: map[string]*solution.Solution{
			childPath: childSol,
			grandPath: grandSol,
		},
	}))

	// Simulate parent action context: WorkingDirectory AND SolutionDirectory are both set!
	// Without masking parentWorkingDirectoryKey in isolatedContext, child resolver reads
	// would hit workDir instead of childDir.
	ctx := testContext()
	ctx = provider.WithWorkingDirectory(ctx, workDir)
	ctx = provider.WithSolutionDirectory(ctx, parentDir)
	ctx = provider.WithOutputDirectory(ctx, outDir)
	ctx = provider.WithConflictStrategy(ctx, "overwrite")
	ctx = provider.WithBackup(ctx, true)
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)

	// Child write_out references child_tmpl.content via CEL expression.
	contentExpr := celexp.Expression("_.child_tmpl.content + ':' + _.grand.resolvers.grand_tmpl.content")
	childSol.Spec.Workflow.Actions["write_out"].Inputs["content"] = &spec.ValueRef{Expr: &contentExpr}

	out, err := solProv.Execute(ctx, &Input{Source: "./sub/child.yaml"})
	require.NoError(t, err)

	data := out.Data.(map[string]any)
	assert.Equal(t, "success", data["status"])
	assert.Equal(t, true, data["success"])

	written, err := os.ReadFile(filepath.Join(outDir, "written.txt"))
	require.NoError(t, err)
	assert.Equal(t, "from-child-dir:from-grand-dir", string(written))
	assert.FileExists(t, filepath.Join(outDir, "written.txt.bak"), "parent Backup setting must propagate to child action writes")
	assert.NoFileExists(t, filepath.Join(workDir, "written.txt"))
	assert.NoFileExists(t, filepath.Join(childDir, "written.txt"))
}

func TestExecute_URLSource_NotCorruptedByParentSolutionDirectory(t *testing.T) {
	var childObservedSolDir string
	var childHasSolDir bool

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&callbackProvider{
		name: "probe",
		fn: func(ctx context.Context, _ any) (*provider.Output, error) {
			childObservedSolDir, childHasSolDir = provider.SolutionDirectoryFromContext(ctx)
			return &provider.Output{Data: "ok"}, nil
		},
	}))

	urlSrc := "https://example.com/reusable/sol.yaml"
	urlSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "url-child"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"check": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "probe"}},
					},
				},
			},
		},
	}

	loader := &mockBundleLoader{
		solutions: map[string]*solution.Solution{urlSrc: urlSol},
	}
	p := New(WithLoader(loader), WithRegistry(reg))

	ctx := testContext()
	ctx = provider.WithSolutionDirectory(ctx, "/parent/solution")
	ctx = provider.WithWorkingDirectory(ctx, "/parent/work")
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityFrom)

	out, err := p.Execute(ctx, &Input{Source: urlSrc})
	require.NoError(t, err)
	assert.Equal(t, []string{urlSrc}, loader.gotPaths, "URL source must not be joined with parent SolutionDirectory")
	assert.False(t, childHasSolDir, "URL child must not inherit parent SolutionDirectory")
	assert.Empty(t, childObservedSolDir)
	assert.Equal(t, "success", out.Data.(map[string]any)["status"])
}

func TestExecute_BundleLoader_ExtractionCleanupAndDryRun(t *testing.T) {
	t.Run("extracts bundle with custom binary name, resolves child files, writes to parent cwd, and removes temp dir", func(t *testing.T) {
		bundleData := buildTestBundleTar(t, map[string]string{
			"templates/msg.tmpl": "bundled-hello",
		})
		parentWorkDir := t.TempDir()

		var capturedResolverSolDir string
		var capturedResolverWorkDir string
		var capturedResolverHasWork bool
		var capturedActionWorkDir string
		var capturedActionSolDir string

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(fileprovider.NewFileProvider()))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "ctx-inspector",
			fn: func(ctx context.Context, _ any) (*provider.Output, error) {
				mode, _ := provider.ExecutionModeFromContext(ctx)
				if mode == provider.CapabilityFrom {
					capturedResolverSolDir, _ = provider.SolutionDirectoryFromContext(ctx)
					capturedResolverWorkDir, capturedResolverHasWork = provider.WorkingDirectoryFromContext(ctx)
					return &provider.Output{Data: "inspected"}, nil
				}
				capturedActionWorkDir, _ = provider.WorkingDirectoryFromContext(ctx)
				capturedActionSolDir, _ = provider.SolutionDirectoryFromContext(ctx)
				return &provider.Output{Data: map[string]any{"success": true}}, nil
			},
		}))

		contentExpr := celexp.Expression("_.tmpl.content")
		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "bundled-child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"inspect": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "ctx-inspector"}},
						},
					},
					"tmpl": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "file",
								Inputs: map[string]*spec.ValueRef{
									"operation": {Literal: "read"},
									"path":      {Literal: "templates/msg.tmpl"},
								},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"inspect_action": {Provider: "ctx-inspector"},
						"write_file": {
							Provider: "file",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write"},
								"path":      {Literal: "out.txt"},
								"content":   {Expr: &contentExpr},
							},
						},
					},
				},
			},
		}
		childSol.SetPath("catalog:reusable@1.0.0")

		loader := &mockBundleLoader{
			solutions: map[string]*solution.Solution{"reusable@1.0.0": childSol},
			bundles:   map[string][]byte{"reusable@1.0.0": bundleData},
		}
		p := New(WithLoader(loader), WithRegistry(reg))

		// Verify embedder custom BinaryName is honored in temp directory prefix.
		ctx := settings.IntoContext(testContext(), &settings.Run{BinaryName: "mycli"})
		ctx = provider.WithWorkingDirectory(ctx, parentWorkDir)
		ctx = provider.WithSolutionDirectory(ctx, "/parent/irrelevant")
		ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)

		out, err := p.Execute(ctx, &Input{Source: "reusable@1.0.0"})
		require.NoError(t, err)
		assert.Equal(t, "success", out.Data.(map[string]any)["status"])

		// Resolver saw child bundle dir with WorkingDirectory masked.
		require.NotEmpty(t, capturedResolverSolDir)
		assert.Contains(t, filepath.Base(capturedResolverSolDir), "mycli-bundle-")
		assert.False(t, capturedResolverHasWork)
		assert.Empty(t, capturedResolverWorkDir)

		// Action saw restored parentWorkDir alongside child SolutionDirectory.
		assert.Equal(t, parentWorkDir, capturedActionWorkDir)
		assert.Equal(t, capturedResolverSolDir, capturedActionSolDir)

		// Action write landed in parentWorkDir, and ephemeral bundle dir was cleaned up.
		written, err := os.ReadFile(filepath.Join(parentWorkDir, "out.txt"))
		require.NoError(t, err)
		assert.Equal(t, "bundled-hello", string(written))
		assert.NoDirExists(t, capturedResolverSolDir, "bundle temp dir must be cleaned up when Execute returns")
	})

	t.Run("cleans up bundle temp dir when child fails or context cancels", func(t *testing.T) {
		bundleData := buildTestBundleTar(t, map[string]string{"data.txt": "val"})
		var observedBundleDir string

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&callbackProvider{
			name: "fail-after-capture",
			fn: func(ctx context.Context, _ any) (*provider.Output, error) {
				observedBundleDir, _ = provider.SolutionDirectoryFromContext(ctx)
				return nil, errors.New("boom")
			},
		}))

		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "failing-bundled-child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"r": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "fail-after-capture"}},
						},
					},
				},
			},
		}

		p := New(
			WithLoader(&mockBundleLoader{
				solutions: map[string]*solution.Solution{"fail-pkg@1.0.0": childSol},
				bundles:   map[string][]byte{"fail-pkg@1.0.0": bundleData},
			}),
			WithRegistry(reg),
		)

		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityFrom)
		_, err := p.Execute(ctx, &Input{Source: "fail-pkg@1.0.0"})
		require.Error(t, err)
		require.NotEmpty(t, observedBundleDir)
		assert.NoDirExists(t, observedBundleDir, "bundle temp dir must be removed on child error")
	})

	t.Run("corrupt bundle tar honors propagateErrors and cleans up temp dir", func(t *testing.T) {
		childSol := newTestSolution(nil, nil)
		p := New(
			WithLoader(&mockBundleLoader{
				solutions: map[string]*solution.Solution{"bad-bundle@1.0.0": childSol},
				bundles:   map[string][]byte{"bad-bundle@1.0.0": []byte("corrupt-tar-bytes")},
			}),
			WithRegistry(provider.NewRegistry()),
		)

		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityFrom)

		// propagateErrors: true returns error.
		_, err := p.Execute(ctx, &Input{Source: "bad-bundle@1.0.0"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "extracting bundle")

		// propagateErrors: false returns degraded envelope with _loader error.
		out, err := p.Execute(ctx, &Input{
			Source:          "bad-bundle@1.0.0",
			PropagateErrors: boolPtr(false),
		})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, "failed", data["status"])
		errs := data["errors"].([]map[string]any)
		require.Len(t, errs, 1)
		assert.Equal(t, "_loader", errs[0]["resolver"])
		require.NotEmpty(t, out.Warnings)
	})

	t.Run("dry-run returns before extracting bundle archive", func(t *testing.T) {
		// Pass deliberately invalid tar bytes: if DryRun attempted bundle extraction,
		// Execute would fail with a tar parse error instead of succeeding.
		childSol := newTestSolution(nil, nil)
		p := New(
			WithLoader(&mockBundleLoader{
				solutions: map[string]*solution.Solution{"dry-pkg@1.0.0": childSol},
				bundles:   map[string][]byte{"dry-pkg@1.0.0": []byte("invalid-tar-must-not-extract-in-dry-run")},
			}),
			WithRegistry(provider.NewRegistry()),
		)

		ctx := provider.WithDryRun(testContext(), true)
		ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)

		out, err := p.Execute(ctx, &Input{Source: "dry-pkg@1.0.0"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, true, data["dryRun"])
		assert.Equal(t, "success", data["status"])
	})

	t.Run("merges child bundle plugin defaults across nil inputs, finally actions, and concurrent runs", func(t *testing.T) {
		var mu sync.Mutex
		var resolverSeen []map[string]any
		var finallySeen []map[string]any

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&callbackProvider{
			name: "custom-prov",
			fn: func(ctx context.Context, input any) (*provider.Output, error) {
				m, _ := input.(map[string]any)
				copied := make(map[string]any, len(m))
				for k, v := range m {
					copied[k] = v
				}
				mode, _ := provider.ExecutionModeFromContext(ctx)
				mu.Lock()
				if mode == provider.CapabilityFrom {
					resolverSeen = append(resolverSeen, copied)
				} else {
					finallySeen = append(finallySeen, copied)
				}
				mu.Unlock()
				if mode == provider.CapabilityAction {
					return &provider.Output{Data: map[string]any{"success": true}}, nil
				}
				return &provider.Output{Data: "ok"}, nil
			},
		}))

		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "plugin-defaults-child"},
			Bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{{
					Name:    "custom-prov",
					Kind:    solution.PluginKindProvider,
					Version: "^1.0.0",
					Defaults: map[string]*spec.ValueRef{
						"region": {Literal: "us-west-2"},
						"tier":   {Literal: "default-tier"},
					},
				}},
			},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"with_override": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "custom-prov",
								Inputs: map[string]*spec.ValueRef{
									"tier": {Literal: "inline-override"},
								},
							}},
						},
					},
					"nil_inputs": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "custom-prov",
								// Inputs omitted (nil) -- must still receive plugin defaults.
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"act": {Provider: "custom-prov"},
					},
					Finally: map[string]*action.Action{
						"cleanup": {Provider: "custom-prov"},
					},
				},
			},
		}

		p := New(
			WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"defaults@1.0.0": childSol}}),
			WithRegistry(reg),
		)

		// Concurrent executions sharing the same *solution.Solution must be race-free.
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
				out, err := p.Execute(ctx, &Input{Source: "defaults@1.0.0"})
				assert.NoError(t, err)
				if out != nil {
					assert.Equal(t, "success", out.Data.(map[string]any)["status"])
				}
			}()
		}
		wg.Wait()

		assert.Len(t, resolverSeen, 8)
		for _, seen := range resolverSeen {
			assert.Equal(t, "us-west-2", seen["region"])
			assert.Contains(t, []any{"default-tier", "inline-override"}, seen["tier"])
		}
		assert.Len(t, finallySeen, 8)
		for _, seen := range finallySeen {
			assert.Equal(t, "us-west-2", seen["region"])
			assert.Equal(t, "default-tier", seen["tier"])
		}

		// Nil action entry in a synthetic solution must not panic normalizeSolutionNames.
		nilActionSol := &solution.Solution{
			Bundle: childSol.Bundle,
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{"nil_entry": nil},
					Finally: map[string]*action.Action{"nil_finally": nil},
				},
			},
		}
		p.normalizeSolutionNames(nilActionSol)
	})

	t.Run("relative sol.GetPath resolves against parent SolutionDirectory before WorkingDirectory", func(t *testing.T) {
		parentDir := t.TempDir()
		childDir := filepath.Join(parentDir, "sub")
		otherWorkDir := t.TempDir()

		var gotSolDir string
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&callbackProvider{
			name: "dir-probe",
			fn: func(ctx context.Context, _ any) (*provider.Output, error) {
				gotSolDir, _ = provider.SolutionDirectoryFromContext(ctx)
				return &provider.Output{Data: "ok"}, nil
			},
		}))

		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "rel-path-child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"r": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "dir-probe"}},
						},
					},
				},
			},
		}
		childSol.SetPath("./sub/child.yaml")

		resolvedPath := filepath.Join(childDir, "child.yaml")
		p := New(
			WithLoader(&mockLoader{solutions: map[string]*solution.Solution{resolvedPath: childSol}}),
			WithRegistry(reg),
		)

		ctx := testContext()
		ctx = provider.WithWorkingDirectory(ctx, otherWorkDir)
		ctx = provider.WithSolutionDirectory(ctx, parentDir)
		ctx = provider.WithExecutionMode(ctx, provider.CapabilityFrom)

		out, err := p.Execute(ctx, &Input{Source: "./sub/child.yaml"})
		require.NoError(t, err)
		assert.Equal(t, "success", out.Data.(map[string]any)["status"])
		assert.Equal(t, childDir, gotSolDir)
	})
}

func TestExecute_ChildWorkflowActionReads_LocalAndBundled_WithAndWithoutOutputDir(t *testing.T) {
	buildActionReadChild := func(name string) *solution.Solution {
		writeExpr := celexp.Expression("__actions['read_tmpl'].results.content + ':exists=' + string(__actions['check_tmpl'].results.exists)")
		return &solution.Solution{
			Metadata: solution.Metadata{Name: name},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"check_tmpl": {
							Provider: "file",
							Inputs: map[string]*spec.ValueRef{
								"operation":  {Literal: "exists"},
								"path":       {Literal: "templates/action.tmpl"},
								"relativeTo": {Literal: "solution"},
							},
						},
						"read_tmpl": {
							Provider:  "file",
							DependsOn: []string{"check_tmpl"},
							Inputs: map[string]*spec.ValueRef{
								"operation":  {Literal: "read"},
								"path":       {Literal: "templates/action.tmpl"},
								"relativeTo": {Literal: "solution"},
							},
						},
						"write_out": {
							Provider:  "file",
							DependsOn: []string{"read_tmpl"},
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write"},
								"path":      {Literal: "action-read-result.txt"},
								"content":   {Expr: &writeExpr},
							},
						},
					},
				},
			},
		}
	}

	t.Run("local child workflow reads relativeTo solution with and without output-dir", func(t *testing.T) {
		parentDir := t.TempDir()
		childDir := filepath.Join(parentDir, "sub")
		require.NoError(t, os.MkdirAll(filepath.Join(childDir, "templates"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(childDir, "templates", "action.tmpl"), []byte("local-action-tmpl"), 0o600))

		childPath := filepath.Join(childDir, "child.yaml")
		childSol := buildActionReadChild("local-action-read")
		childSol.SetPath(childPath)

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(fileprovider.NewFileProvider()))
		p := New(
			WithLoader(&mockLoader{solutions: map[string]*solution.Solution{childPath: childSol}}),
			WithRegistry(reg),
		)

		// Without --output-dir: writes land in workDir, read comes from childDir.
		workDir := t.TempDir()
		ctxNoOut := testContext()
		ctxNoOut = provider.WithWorkingDirectory(ctxNoOut, workDir)
		ctxNoOut = provider.WithSolutionDirectory(ctxNoOut, parentDir)
		ctxNoOut = provider.WithExecutionMode(ctxNoOut, provider.CapabilityAction)

		out, err := p.Execute(ctxNoOut, &Input{Source: "./sub/child.yaml"})
		require.NoError(t, err)
		assert.Equal(t, "success", out.Data.(map[string]any)["status"])
		gotNoOut, err := os.ReadFile(filepath.Join(workDir, "action-read-result.txt"))
		require.NoError(t, err)
		assert.Equal(t, "local-action-tmpl:exists=true", string(gotNoOut))

		// With --output-dir: writes land in outDir, read still succeeds from childDir.
		outDir := t.TempDir()
		ctxWithOut := provider.WithOutputDirectory(ctxNoOut, outDir)
		out, err = p.Execute(ctxWithOut, &Input{Source: "./sub/child.yaml"})
		require.NoError(t, err)
		assert.Equal(t, "success", out.Data.(map[string]any)["status"])
		gotWithOut, err := os.ReadFile(filepath.Join(outDir, "action-read-result.txt"))
		require.NoError(t, err)
		assert.Equal(t, "local-action-tmpl:exists=true", string(gotWithOut))
	})

	t.Run("bundled catalog child workflow reads relativeTo solution with and without output-dir and blocks escape", func(t *testing.T) {
		bundleData := buildTestBundleTar(t, map[string]string{
			"templates/action.tmpl": "bundled-action-tmpl",
		})

		childSol := buildActionReadChild("bundled-action-read")
		childSol.SetPath("catalog:action-pkg@1.0.0")

		escapeSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "bundled-escape-read"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"escape_read": {
							Provider: "file",
							Inputs: map[string]*spec.ValueRef{
								"operation":  {Literal: "read"},
								"path":       {Literal: "../outside.txt"},
								"relativeTo": {Literal: "solution"},
							},
						},
					},
				},
			},
		}
		escapeSol.SetPath("catalog:escape-pkg@1.0.0")

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(fileprovider.NewFileProvider()))
		p := New(
			WithLoader(&mockBundleLoader{
				solutions: map[string]*solution.Solution{
					"action-pkg@1.0.0": childSol,
					"escape-pkg@1.0.0": escapeSol,
				},
				bundles: map[string][]byte{
					"action-pkg@1.0.0": bundleData,
					"escape-pkg@1.0.0": bundleData,
				},
			}),
			WithRegistry(reg),
		)

		workDir := t.TempDir()
		outDir := t.TempDir()
		baseCtx := testContext()
		baseCtx = provider.WithWorkingDirectory(baseCtx, workDir)
		baseCtx = provider.WithExecutionMode(baseCtx, provider.CapabilityAction)

		// Without --output-dir.
		out, err := p.Execute(baseCtx, &Input{Source: "action-pkg@1.0.0"})
		require.NoError(t, err)
		assert.Equal(t, "success", out.Data.(map[string]any)["status"])
		gotNoOut, err := os.ReadFile(filepath.Join(workDir, "action-read-result.txt"))
		require.NoError(t, err)
		assert.Equal(t, "bundled-action-tmpl:exists=true", string(gotNoOut))

		// With --output-dir.
		out, err = p.Execute(provider.WithOutputDirectory(baseCtx, outDir), &Input{Source: "action-pkg@1.0.0"})
		require.NoError(t, err)
		assert.Equal(t, "success", out.Data.(map[string]any)["status"])
		gotWithOut, err := os.ReadFile(filepath.Join(outDir, "action-read-result.txt"))
		require.NoError(t, err)
		assert.Equal(t, "bundled-action-tmpl:exists=true", string(gotWithOut))

		// Traversal out of extracted bundle dir fails containment.
		_, err = p.Execute(provider.WithOutputDirectory(baseCtx, outDir), &Input{Source: "escape-pkg@1.0.0"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "outside solution directory")
	})
}

// --- Action Targets (actions input) Tests ---

func TestDecodeInput_Actions(t *testing.T) {
	maxItemsAny := make([]any, MaxActionTargets)
	maxItemsStr := make([]string, MaxActionTargets)
	for i := range MaxActionTargets {
		s := fmt.Sprintf("act-%d", i)
		maxItemsAny[i] = s
		maxItemsStr[i] = s
	}
	overMaxAny := append(append([]any(nil), maxItemsAny...), "extra")
	overMaxStr := append(append([]string(nil), maxItemsStr...), "extra")

	tests := []struct {
		name        string
		input       map[string]any
		wantActions []string
		wantNonNil  bool
		wantErr     string
	}{
		{
			name:        "actions omitted leaves nil slice",
			input:       map[string]any{"source": "child.yaml"},
			wantActions: nil,
			wantNonNil:  false,
		},
		{
			name:        "actions as []any of strings",
			input:       map[string]any{"source": "child.yaml", "actions": []any{"plan", "deploy"}},
			wantActions: []string{"plan", "deploy"},
			wantNonNil:  true,
		},
		{
			name:        "actions as []string",
			input:       map[string]any{"source": "child.yaml", "actions": []string{"deploy"}},
			wantActions: []string{"deploy"},
			wantNonNil:  true,
		},
		{
			name:        "actions as empty []any preserves non-nil slice",
			input:       map[string]any{"source": "child.yaml", "actions": []any{}},
			wantActions: []string{},
			wantNonNil:  true,
		},
		{
			name:        "actions as empty []string preserves non-nil slice",
			input:       map[string]any{"source": "child.yaml", "actions": []string{}},
			wantActions: []string{},
			wantNonNil:  true,
		},
		{
			name:        "actions as typed nil []string still marks actions key present",
			input:       map[string]any{"source": "child.yaml", "actions": ([]string)(nil)},
			wantActions: []string{},
			wantNonNil:  true,
		},
		{
			name:        "actions at MaxActionTargets succeeds",
			input:       map[string]any{"source": "child.yaml", "actions": maxItemsAny},
			wantActions: maxItemsStr,
			wantNonNil:  true,
		},
		{
			name:    "actions []any exceeding MaxActionTargets fails",
			input:   map[string]any{"source": "child.yaml", "actions": overMaxAny},
			wantErr: fmt.Sprintf("'actions' exceeds maximum of %d items", MaxActionTargets),
		},
		{
			name:    "actions []string exceeding MaxActionTargets fails",
			input:   map[string]any{"source": "child.yaml", "actions": overMaxStr},
			wantErr: fmt.Sprintf("'actions' exceeds maximum of %d items", MaxActionTargets),
		},
		{
			name:    "actions with non-string element fails",
			input:   map[string]any{"source": "child.yaml", "actions": []any{"plan", 99}},
			wantErr: "actions[1]",
		},
		{
			name:    "actions with non-array type fails",
			input:   map[string]any{"source": "child.yaml", "actions": "deploy"},
			wantErr: "array of strings",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotAny, err := decodeInput(tt.input)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			got := gotAny.(*Input)
			if tt.wantNonNil {
				require.NotNil(t, got.Actions)
			} else {
				assert.Nil(t, got.Actions)
			}
			assert.Equal(t, tt.wantActions, got.Actions)
		})
	}

	t.Run("defensively copies []string input", func(t *testing.T) {
		callerSlice := []string{"deploy"}
		gotAny, err := decodeInput(map[string]any{
			"source":  "child.yaml",
			"actions": callerSlice,
		})
		require.NoError(t, err)
		callerSlice[0] = "mutated"
		assert.Equal(t, []string{"deploy"}, gotAny.(*Input).Actions)
	})
}

func TestBuildDescriptor_WhatIf_Actions(t *testing.T) {
	desc := New().Descriptor()
	require.NotNil(t, desc.WhatIf)

	tracker := redact.NewTracker()
	tracker.Track("secret-token-val")
	trackedCtx := redact.WithTracker(context.Background(), tracker)

	tests := []struct {
		name  string
		ctx   context.Context
		input any
		want  string
	}{
		{
			name:  "struct input with single action",
			ctx:   context.Background(),
			input: &Input{Source: "deploy-app@2.0.0", Actions: []string{"deploy"}},
			want:  `Would execute solution "deploy-app@2.0.0" (actions: deploy)`,
		},
		{
			name:  "struct input with multiple actions",
			ctx:   context.Background(),
			input: &Input{Source: "deploy-app@2.0.0", Actions: []string{"plan", "deploy"}},
			want:  `Would execute solution "deploy-app@2.0.0" (actions: plan, deploy)`,
		},
		{
			name:  "struct input with empty actions omits suffix",
			ctx:   context.Background(),
			input: &Input{Source: "deploy-app@2.0.0", Actions: []string{}},
			want:  `Would execute solution "deploy-app@2.0.0"`,
		},
		{
			name:  "nil struct pointer falls back cleanly",
			ctx:   context.Background(),
			input: (*Input)(nil),
			want:  "Would execute sub-solution",
		},
		{
			name:  "map input with []any actions",
			ctx:   context.Background(),
			input: map[string]any{"source": "./child.yaml", "actions": []any{"build", "test"}},
			want:  `Would execute solution "./child.yaml" (actions: build, test)`,
		},
		{
			name:  "map input with []string actions",
			ctx:   context.Background(),
			input: map[string]any{"source": "./child.yaml", "actions": []string{"lint"}},
			want:  `Would execute solution "./child.yaml" (actions: lint)`,
		},
		{
			name:  "missing source with actions",
			ctx:   context.Background(),
			input: &Input{Actions: []string{"deploy"}},
			want:  "Would execute sub-solution (actions: deploy)",
		},
		{
			name:  "redacts tracked secret in actions",
			ctx:   trackedCtx,
			input: &Input{Source: "child.yaml", Actions: []string{"deploy-secret-token-val"}},
			want:  `Would execute solution "child.yaml" (actions: deploy-` + redact.RedactedPlaceholder + `)`,
		},
		{
			name:  "whole-property masked actions string from RedactGraphInputs",
			ctx:   context.Background(),
			input: map[string]any{"source": "child.yaml", "actions": redact.RedactedPlaceholder},
			want:  fmt.Sprintf(`Would execute solution "child.yaml" (actions: %s)`, redact.RedactedPlaceholder),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := desc.WhatIf(tt.ctx, tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestExecute_ActionTargets_SelectionAndClosure(t *testing.T) {
	lit := func(v string) *spec.ValueRef { return &spec.ValueRef{Literal: v} }

	tests := []struct {
		name         string
		actions      []string
		wantExecuted []string
	}{
		{
			name:         "subset target runs transitive dependsOn closure and finally",
			actions:      []string{"test"},
			wantExecuted: []string{"setup", "build", "test", "cleanup"},
		},
		{
			name:         "explicit action target runs with its dependsOn closure and finally",
			actions:      []string{"destroy"},
			wantExecuted: []string{"setup", "destroy", "cleanup"},
		},
		{
			name:         "alias target resolves to canonical action plus closure and finally",
			actions:      []string{"d"},
			wantExecuted: []string{"setup", "build", "deploy", "cleanup"},
		},
		{
			name:         "empty actions slice runs all non-explicit actions and finally",
			actions:      []string{},
			wantExecuted: []string{"setup", "build", "test", "lint", "cleanup"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var executed []string

			reg := provider.NewRegistry()
			require.NoError(t, reg.Register(&callbackProvider{
				name: "recorder",
				fn: func(_ context.Context, input any) (*provider.Output, error) {
					m, _ := input.(map[string]any)
					step, _ := m["step"].(string)
					mu.Lock()
					executed = append(executed, step)
					mu.Unlock()
					return &provider.Output{Data: map[string]any{"success": true}}, nil
				},
			}))

			child := &solution.Solution{
				Metadata: solution.Metadata{Name: "multi-entry-child"},
				Spec: solution.Spec{
					Workflow: &action.Workflow{
						Actions: map[string]*action.Action{
							"setup": {
								Provider: "recorder",
								Explicit: true,
								Inputs:   map[string]*spec.ValueRef{"step": lit("setup")},
							},
							"build": {
								Provider:  "recorder",
								DependsOn: []string{"setup"},
								Inputs:    map[string]*spec.ValueRef{"step": lit("build")},
							},
							"test": {
								Provider:  "recorder",
								DependsOn: []string{"build"},
								Inputs:    map[string]*spec.ValueRef{"step": lit("test")},
							},
							"lint": {
								Provider: "recorder",
								Inputs:   map[string]*spec.ValueRef{"step": lit("lint")},
							},
							"deploy": {
								Provider:  "recorder",
								Explicit:  true,
								Alias:     "d",
								DependsOn: []string{"build"},
								Inputs:    map[string]*spec.ValueRef{"step": lit("deploy")},
							},
							"destroy": {
								Provider:  "recorder",
								Explicit:  true,
								DependsOn: []string{"setup"},
								Inputs:    map[string]*spec.ValueRef{"step": lit("destroy")},
							},
						},
						Finally: map[string]*action.Action{
							"cleanup": {
								Provider: "recorder",
								Inputs:   map[string]*spec.ValueRef{"step": lit("cleanup")},
							},
						},
					},
				},
			}

			p := New(
				WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": child}}),
				WithRegistry(reg),
			)

			ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
			out, err := p.Execute(ctx, &Input{
				Source:  "child",
				Actions: tt.actions,
			})
			require.NoError(t, err)
			data := out.Data.(map[string]any)
			assert.Equal(t, "success", data["status"])
			assert.Equal(t, true, data["success"])
			assert.ElementsMatch(t, tt.wantExecuted, executed)
			// Verify cleanup ran last.
			require.NotEmpty(t, executed)
			assert.Equal(t, "cleanup", executed[len(executed)-1])
		})
	}
}

func TestExecute_ActionTargets_ChildResolverScoping(t *testing.T) {
	planRef := "planEnv"
	finallyRef := "auditTag"
	destroyRef := "destroyCred"

	buildChild := func(planRefsResolver bool) *solution.Solution {
		planInputs := map[string]*spec.ValueRef{"step": {Literal: "plan"}}
		if planRefsResolver {
			planInputs["env"] = &spec.ValueRef{Resolver: &planRef}
		}
		finallyInputs := map[string]*spec.ValueRef{"step": {Literal: "cleanup"}}
		if planRefsResolver {
			finallyInputs["tag"] = &spec.ValueRef{Resolver: &finallyRef}
		}
		return &solution.Solution{
			Metadata: solution.Metadata{Name: "scoped-resolvers-child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"baseEnv": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "env-prov"}},
						},
					},
					"planEnv": {
						DependsOn: []string{"baseEnv"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "env-prov",
								Inputs:   map[string]*spec.ValueRef{"dep": {Resolver: &[]string{"baseEnv"}[0]}},
							}},
						},
					},
					"auditTag": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "tag-prov"}},
						},
					},
					"extraStatic": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "extra-prov"}},
						},
					},
					"destroyCred": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "failing-cred-prov"}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"plan": {
							Provider: "act-noop",
							Inputs:   planInputs,
						},
						"destroy": {
							Provider: "act-noop",
							Explicit: true,
							Inputs: map[string]*spec.ValueRef{
								"cred": {Resolver: &destroyRef},
							},
						},
					},
					Finally: map[string]*action.Action{
						"cleanup": {
							Provider: "act-noop",
							Inputs:   finallyInputs,
						},
					},
				},
			},
		}
	}

	tests := []struct {
		name             string
		planRefsResolver bool
		actions          []string
		resolvers        []string
		wantResolvers    []string
	}{
		{
			name:             "scopes resolvers to targeted action transitive deps and finally, skipping failing unselected resolver",
			planRefsResolver: true,
			actions:          []string{"plan"},
			wantResolvers:    []string{"baseEnv", "planEnv", "auditTag"},
		},
		{
			name:             "executes zero resolvers when targeted action and finally reference none",
			planRefsResolver: false,
			actions:          []string{"plan"},
			wantResolvers:    []string{},
		},
		{
			name:             "explicit resolvers input overrides automatic action resolver scoping",
			planRefsResolver: false,
			actions:          []string{"plan"},
			resolvers:        []string{"extraStatic"},
			wantResolvers:    []string{"extraStatic"},
		},
		{
			name:             "explicit empty resolvers slice overrides automatic scoping and runs all child resolvers",
			planRefsResolver: false,
			actions:          []string{"plan"},
			resolvers:        []string{},
			wantResolvers:    []string{"baseEnv", "planEnv", "auditTag", "extraStatic", "destroyCred"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var failingResolverCalled atomic.Bool
			reg := provider.NewRegistry()
			require.NoError(t, reg.Register(&mockProvider{name: "env-prov", output: &provider.Output{Data: "staging"}}))
			require.NoError(t, reg.Register(&mockProvider{name: "tag-prov", output: &provider.Output{Data: "audit-1"}}))
			require.NoError(t, reg.Register(&mockProvider{name: "extra-prov", output: &provider.Output{Data: "extra-val"}}))
			require.NoError(t, reg.Register(&mockProvider{name: "act-noop", output: &provider.Output{Data: map[string]any{"success": true}}}))
			require.NoError(t, reg.Register(&callbackProvider{
				name: "failing-cred-prov",
				fn: func(_ context.Context, _ any) (*provider.Output, error) {
					failingResolverCalled.Store(true)
					if tt.resolvers != nil && len(tt.resolvers) == 0 {
						return &provider.Output{Data: "all-resolvers-ran"}, nil
					}
					return nil, errors.New("missing destroy credentials")
				},
			}))

			p := New(
				WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": buildChild(tt.planRefsResolver)}}),
				WithRegistry(reg),
			)

			ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
			out, err := p.Execute(ctx, &Input{
				Source:    "child",
				Actions:   tt.actions,
				Resolvers: tt.resolvers,
			})
			require.NoError(t, err)
			if tt.resolvers != nil && len(tt.resolvers) == 0 {
				assert.True(t, failingResolverCalled.Load(), "explicit empty resolvers slice must execute all child resolvers")
			} else {
				assert.False(t, failingResolverCalled.Load(), "unselected action's failing resolver must not execute")
			}

			data := out.Data.(map[string]any)
			assert.Equal(t, "success", data["status"])
			assert.Equal(t, true, data["success"])

			gotResolversMap := data["resolvers"].(map[string]any)
			gotNames := make([]string, 0, len(gotResolversMap))
			for k := range gotResolversMap {
				gotNames = append(gotNames, k)
			}
			assert.ElementsMatch(t, tt.wantResolvers, gotNames)
		})
	}

	t.Run("decoded empty resolvers []any with actions runs all child resolvers", func(t *testing.T) {
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&mockProvider{name: "env-prov", output: &provider.Output{Data: "staging"}}))
		require.NoError(t, reg.Register(&mockProvider{name: "tag-prov", output: &provider.Output{Data: "audit-1"}}))
		require.NoError(t, reg.Register(&mockProvider{name: "extra-prov", output: &provider.Output{Data: "extra-val"}}))
		require.NoError(t, reg.Register(&mockProvider{name: "failing-cred-prov", output: &provider.Output{Data: "cred-ok"}}))
		require.NoError(t, reg.Register(&mockProvider{name: "act-noop", output: &provider.Output{Data: map[string]any{"success": true}}}))

		p := New(
			WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": buildChild(false)}}),
			WithRegistry(reg),
		)
		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
		out, err := p.Execute(ctx, map[string]any{
			"source":    "child",
			"actions":   []any{"plan"},
			"resolvers": []any{},
		})
		require.NoError(t, err)
		gotResolversMap := out.Data.(map[string]any)["resolvers"].(map[string]any)
		assert.Len(t, gotResolversMap, 5)
	})
}

func TestExecute_ActionTargets_ErrorsAndCapabilityGuard(t *testing.T) {
	t.Run("capability guard rejects actions outside action capability before loading child", func(t *testing.T) {
		overMax := make([]string, MaxActionTargets+1)
		for i := range overMax {
			overMax[i] = fmt.Sprintf("a-%d", i)
		}

		cases := []struct {
			name        string
			setMode     bool
			mode        provider.Capability
			input       *Input
			wantErrPart string
		}{
			{
				name:        "nil Input pointer",
				setMode:     true,
				mode:        provider.CapabilityAction,
				input:       nil,
				wantErrPart: "input cannot be nil",
			},
			{
				name:        "Execute enforces MaxActionTargets on direct *Input",
				setMode:     true,
				mode:        provider.CapabilityAction,
				input:       &Input{Source: "child", Actions: overMax},
				wantErrPart: fmt.Sprintf("'actions' exceeds maximum of %d items", MaxActionTargets),
			},
			{
				name:        "CapabilityFrom with non-empty actions and propagateErrors true",
				setMode:     true,
				mode:        provider.CapabilityFrom,
				input:       &Input{Source: "child", Actions: []string{"deploy"}, PropagateErrors: boolPtr(true)},
				wantErrPart: `'actions' input is only supported in "action" capability`,
			},
			{
				name:        "CapabilityFrom with non-empty actions and propagateErrors false still returns hard error",
				setMode:     true,
				mode:        provider.CapabilityFrom,
				input:       &Input{Source: "child", Actions: []string{"deploy"}, PropagateErrors: boolPtr(false)},
				wantErrPart: `'actions' input is only supported in "action" capability`,
			},
			{
				name:        "CapabilityFrom with empty non-nil actions slice and propagateErrors false still returns hard error",
				setMode:     true,
				mode:        provider.CapabilityFrom,
				input:       &Input{Source: "child", Actions: []string{}, PropagateErrors: boolPtr(false)},
				wantErrPart: `'actions' input is only supported in "action" capability`,
			},
			{
				name:        "unset execution mode with actions returns hard error",
				setMode:     false,
				input:       &Input{Source: "child", Actions: []string{"deploy"}, PropagateErrors: boolPtr(false)},
				wantErrPart: `'actions' input is only supported in "action" capability`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var loaderCalled atomic.Bool
				loader := &mockBundleLoader{
					err: errors.New("loader should not be called"),
				}
				p := New(WithLoader(loader), WithRegistry(provider.NewRegistry()))

				ctx := testContext()
				if tc.setMode {
					ctx = provider.WithExecutionMode(ctx, tc.mode)
				}
				_, err := p.Execute(ctx, tc.input)
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErrPart)
				assert.Empty(t, loader.gotPaths, "loader must not be invoked when capability/input guard rejects request")
				assert.False(t, loaderCalled.Load())
			})
		}
	})

	t.Run("unknown target and workflow-less child validate before child resolvers and honor propagateErrors and dry-run", func(t *testing.T) {
		var childResolverCalled atomic.Bool
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&callbackProvider{
			name: "must-not-run",
			fn: func(_ context.Context, _ any) (*provider.Output, error) {
				childResolverCalled.Store(true)
				return nil, errors.New("child resolver should not have run")
			},
		}))
		require.NoError(t, reg.Register(&mockProvider{
			name:   "noop",
			output: &provider.Output{Data: map[string]any{"success": true}},
		}))

		withWorkflow := &solution.Solution{
			Metadata: solution.Metadata{Name: "wf-child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"r": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "must-not-run"}}}},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"build":  {Provider: "noop"},
						"deploy": {Provider: "noop", Explicit: true},
					},
				},
			},
		}
		noWorkflow := &solution.Solution{
			Metadata: solution.Metadata{Name: "resolver-only-child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"r": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "must-not-run"}}}},
				},
			},
		}

		p := New(
			WithLoader(&mockLoader{solutions: map[string]*solution.Solution{
				"wf-child": withWorkflow,
				"no-wf":    noWorkflow,
			}}),
			WithRegistry(reg),
		)

		cases := []struct {
			name            string
			dryRun          bool
			source          string
			actions         []string
			propagate       bool
			wantDryRunOK    bool
			wantErrContains string
		}{
			{
				name:            "unknown action propagateErrors true",
				source:          "wf-child",
				actions:         []string{"nonexistent"},
				propagate:       true,
				wantErrContains: `action "nonexistent" not found in workflow`,
			},
			{
				name:            "unknown action propagateErrors false",
				source:          "wf-child",
				actions:         []string{"nonexistent"},
				propagate:       false,
				wantErrContains: `action "nonexistent" not found in workflow`,
			},
			{
				name:            "workflow-less child propagateErrors true",
				source:          "no-wf",
				actions:         []string{"deploy"},
				propagate:       true,
				wantErrContains: `solution "resolver-only-child" has no workflow defined`,
			},
			{
				name:            "workflow-less child propagateErrors false",
				source:          "no-wf",
				actions:         []string{"deploy"},
				propagate:       false,
				wantErrContains: `solution "resolver-only-child" has no workflow defined`,
			},
			{
				name:         "dry-run valid explicit target succeeds",
				dryRun:       true,
				source:       "wf-child",
				actions:      []string{"deploy"},
				propagate:    true,
				wantDryRunOK: true,
			},
			{
				name:            "dry-run unknown action propagateErrors true",
				dryRun:          true,
				source:          "wf-child",
				actions:         []string{"nonexistent"},
				propagate:       true,
				wantErrContains: `action "nonexistent" not found in workflow`,
			},
			{
				name:            "dry-run unknown action propagateErrors false",
				dryRun:          true,
				source:          "wf-child",
				actions:         []string{"nonexistent"},
				propagate:       false,
				wantErrContains: `action "nonexistent" not found in workflow`,
			},
			{
				name:            "dry-run workflow-less child propagateErrors true",
				dryRun:          true,
				source:          "no-wf",
				actions:         []string{"deploy"},
				propagate:       true,
				wantErrContains: `solution "resolver-only-child" has no workflow defined`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				childResolverCalled.Store(false)
				ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
				if tc.dryRun {
					ctx = provider.WithDryRun(ctx, true)
				}

				out, err := p.Execute(ctx, &Input{
					Source:          tc.source,
					Actions:         tc.actions,
					PropagateErrors: boolPtr(tc.propagate),
				})
				assert.False(t, childResolverCalled.Load(), "child resolvers must not execute when target validation fails or in dry-run")

				if tc.wantDryRunOK {
					require.NoError(t, err)
					data := out.Data.(map[string]any)
					assert.Equal(t, true, data["dryRun"])
					assert.Equal(t, "success", data["status"])
					assert.Equal(t, true, data["success"])
					return
				}

				if tc.propagate {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tc.wantErrContains)
					return
				}

				require.NoError(t, err)
				require.NotNil(t, out)
				require.NotEmpty(t, out.Warnings)
				data := out.Data.(map[string]any)
				assert.Equal(t, "failed", data["status"])
				assert.Equal(t, false, data["success"])
				errs := data["errors"].([]map[string]any)
				require.Len(t, errs, 1)
				assert.Equal(t, "_workflow", errs[0]["resolver"])
				assert.Contains(t, errs[0]["message"], tc.wantErrContains)
			})
		}
	})

	t.Run("mixed literal and sensitive actions via action.Executor does not poison tracker with non-secret literal", func(t *testing.T) {
		const (
			literalTarget   = "deploy"
			sensitiveTarget = "secret-target-step"
		)

		reg := provider.NewRegistry()
		solProv := New(WithRegistry(reg))
		require.NoError(t, reg.Register(solProv))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "echo-step",
			fn: func(_ context.Context, input any) (*provider.Output, error) {
				m, _ := input.(map[string]any)
				return &provider.Output{Data: map[string]any{"success": true, "echo": m["msg"]}}, nil
			},
		}))

		child := &solution.Solution{
			Metadata: solution.Metadata{Name: "mixed-actions-child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"statusMsg": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "echo-step",
								Inputs:   map[string]*spec.ValueRef{"msg": {Literal: "deploy completed for " + sensitiveTarget}},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						literalTarget: {
							Provider: "echo-step",
							Explicit: true,
							Inputs:   map[string]*spec.ValueRef{"msg": {Literal: "deploy"}},
						},
						sensitiveTarget: {
							Provider: "echo-step",
							Explicit: true,
							Inputs:   map[string]*spec.ValueRef{"msg": {Literal: sensitiveTarget}},
						},
					},
				},
			},
		}
		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{"mixed@1.0.0": child},
		}))

		tracker := redact.NewTracker()
		tracker.Track(sensitiveTarget)
		ctx := redact.WithTracker(testContext(), tracker)

		rec := &progressLog{}
		parentExec := action.NewExecutor(
			action.WithRegistry(reg),
			action.WithResolverData(map[string]any{"sensitiveTarget": sensitiveTarget}),
			action.WithSensitiveResolvers(map[string]bool{"sensitiveTarget": true}),
			action.WithProgressCallback(rec),
		)

		res, err := parentExec.Execute(ctx, &action.Workflow{
			Actions: map[string]*action.Action{
				"run-mixed": {
					Provider: ProviderName,
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "mixed@1.0.0"},
						"actions": {Literal: []any{
							literalTarget,
							map[string]any{"rslvr": "sensitiveTarget"},
						}},
						"resolvers": {Literal: []any{"statusMsg"}},
					},
				},
			},
		})
		require.NoError(t, err)
		assert.Equal(t, action.ExecutionSucceeded, res.FinalStatus)

		// Tracker must NOT redact "deploy" while still redacting sensitiveTarget.
		assert.Equal(t, "deploy completed for "+redact.RedactedPlaceholder, tracker.RedactString("deploy completed for "+sensitiveTarget))
		assert.Contains(t, rec.events, "start:[solution:mixed@1.0.0] deploy")
	})

	t.Run("live target validation scrubs short secret source on workflow-less child and skips bundle extraction", func(t *testing.T) {
		const shortSource = "s9"
		noWfChild := &solution.Solution{
			Metadata: solution.Metadata{Name: shortSource},
			Spec:     solution.Spec{},
		}

		p := New(
			WithLoader(&mockBundleLoader{
				solutions: map[string]*solution.Solution{shortSource: noWfChild},
				// Deliberately invalid tar bytes: if Execute extracted the bundle before
				// target validation, this would fail with an extraction error instead.
				bundles: map[string][]byte{shortSource: []byte("corrupt-tar-must-not-extract")},
			}),
			WithRegistry(provider.NewRegistry()),
		)

		ctx := provider.WithExecutionMode(testContext(), provider.CapabilityAction)
		ctx = provider.WithSecretProperties(ctx, map[string]bool{"source": true})

		_, err := p.Execute(ctx, &Input{
			Source:          shortSource,
			Actions:         []string{"deploy"},
			PropagateErrors: boolPtr(true),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "has no workflow defined")
		assert.NotContains(t, err.Error(), shortSource)
		assert.Contains(t, err.Error(), redact.RedactedPlaceholder)

		out, err := p.Execute(ctx, &Input{
			Source:          shortSource,
			Actions:         []string{"deploy"},
			PropagateErrors: boolPtr(false),
		})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, "failed", data["status"])
		errs := data["errors"].([]map[string]any)
		require.Len(t, errs, 1)
		assert.Equal(t, "_workflow", errs[0]["resolver"])
		assert.Contains(t, errs[0]["message"], "has no workflow defined")
		assert.NotContains(t, errs[0]["message"], shortSource)
		assert.Contains(t, errs[0]["message"], redact.RedactedPlaceholder)
		require.NotEmpty(t, out.Warnings)
		assert.NotContains(t, out.Warnings[0], shortSource)
	})
}

func TestExecute_ActionTargets_ConcurrentSharedSolutionAndCustomBinary(t *testing.T) {
	t.Run("concurrent different action targets on shared Solution are race-free", func(t *testing.T) {
		reg := provider.NewRegistry()
		solProv := New(WithRegistry(reg))
		require.NoError(t, reg.Register(solProv))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "noop-step",
			fn: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{"success": true}}, nil
			},
		}))

		rRef := "cfg"
		sharedChild := &solution.Solution{
			Metadata: solution.Metadata{Name: "shared-targeted-child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"cfg": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "noop-step"}},
						},
					},
					"other": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "noop-step"}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"prep":   {Provider: "noop-step", Explicit: true},
						"build":  {Provider: "noop-step", DependsOn: []string{"prep"}, Inputs: map[string]*spec.ValueRef{"c": {Resolver: &rRef}}},
						"deploy": {Provider: "noop-step", Explicit: true, Alias: "d", DependsOn: []string{"build"}},
					},
					Finally: map[string]*action.Action{
						"cleanup": {Provider: "noop-step"},
					},
				},
			},
		}
		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{"shared@1.0.0": sharedChild},
		}))

		targetSets := [][]any{
			{"prep"},
			{"build"},
			{"d"},
			{},
		}
		parentActions := make(map[string]*action.Action, 8)
		for i := range 8 {
			inputs := map[string]*spec.ValueRef{
				"source": {Literal: "shared@1.0.0"},
			}
			if targets := targetSets[i%len(targetSets)]; len(targets) > 0 {
				inputs["actions"] = &spec.ValueRef{Literal: targets}
			}
			parentActions[fmt.Sprintf("caller-%d", i)] = &action.Action{
				Provider: ProviderName,
				Inputs:   inputs,
			}
		}

		parentExec := action.NewExecutor(
			action.WithRegistry(reg),
			action.WithProgressCallback(action.NoOpProgressCallback{}),
		)
		res, err := parentExec.Execute(testContext(), &action.Workflow{Actions: parentActions})
		require.NoError(t, err)
		assert.Equal(t, action.ExecutionSucceeded, res.FinalStatus)
	})

	t.Run("custom embedder binary name mycli with bundled targeted action execution", func(t *testing.T) {
		bundleData := buildTestBundleTar(t, map[string]string{
			"templates/deploy.tmpl": "mycli-targeted-payload",
		})
		parentWorkDir := t.TempDir()
		var observedBundleDir string

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(fileprovider.NewFileProvider()))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "dir-spy",
			fn: func(ctx context.Context, _ any) (*provider.Output, error) {
				observedBundleDir, _ = provider.SolutionDirectoryFromContext(ctx)
				return &provider.Output{Data: "spied"}, nil
			},
		}))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "fail-if-called",
			fn: func(_ context.Context, _ any) (*provider.Output, error) {
				return nil, errors.New("unselected resolver or action should not execute")
			},
		}))

		spyRef := "spy"
		contentExpr := celexp.Expression("_.tmpl.content")
		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "mycli-bundled-child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"spy": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "dir-spy"}},
						},
					},
					"tmpl": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "file",
								Inputs: map[string]*spec.ValueRef{
									"operation": {Literal: "read"},
									"path":      {Literal: "templates/deploy.tmpl"},
								},
							}},
						},
					},
					"unused_bad": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "fail-if-called"}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"unselected_default": {Provider: "fail-if-called"},
						"deploy": {
							Provider: "file",
							Explicit: true,
							Alias:    "ship",
							Inputs: map[string]*spec.ValueRef{
								"operation": {Literal: "write"},
								"path":      {Literal: "deployed.txt"},
								"content":   {Expr: &contentExpr},
								"meta":      {Resolver: &spyRef},
							},
						},
					},
				},
			},
		}
		childSol.SetPath("catalog:deploy-pkg@1.0.0")

		p := New(
			WithLoader(&mockBundleLoader{
				solutions: map[string]*solution.Solution{"deploy-pkg@1.0.0": childSol},
				bundles:   map[string][]byte{"deploy-pkg@1.0.0": bundleData},
			}),
			WithRegistry(reg),
		)

		ctx := settings.IntoContext(testContext(), &settings.Run{BinaryName: "mycli"})
		ctx = provider.WithWorkingDirectory(ctx, parentWorkDir)
		ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)

		out, err := p.Execute(ctx, &Input{
			Source:  "deploy-pkg@1.0.0",
			Actions: []string{"ship"},
		})
		require.NoError(t, err)
		assert.Equal(t, "success", out.Data.(map[string]any)["status"])
		assert.Contains(t, filepath.Base(observedBundleDir), "mycli-bundle-")
		assert.NoDirExists(t, observedBundleDir)

		written, err := os.ReadFile(filepath.Join(parentWorkDir, "deployed.txt"))
		require.NoError(t, err)
		assert.Equal(t, "mycli-targeted-payload", string(written))
	})

	t.Run("threads invoking __cwd to bundled child resolvers while keeping bundle SolutionDirectory", func(t *testing.T) {
		parentCallerDir := t.TempDir()
		bundleSrcDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(bundleSrcDir, "templates"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(bundleSrcDir, "templates", "foo.tmpl"), []byte("bundled-child-asset"), 0o600))

		snap, err := bundler.ReadFileSnapshot(bundleSrcDir, []bundler.FileEntry{{RelPath: "templates/foo.tmpl"}})
		require.NoError(t, err)
		bundleData, _, err := bundler.CreateBundleTar(snap, nil)
		require.NoError(t, err)

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&callbackProvider{
			name: "echo",
			fn: func(_ context.Context, input any) (*provider.Output, error) {
				return &provider.Output{Data: input.(map[string]any)["value"]}, nil
			},
		}))
		require.NoError(t, reg.Register(fileprovider.NewFileProvider()))

		cwdExpr := celexp.Expression("__cwd")
		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-cwd-bundle"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"callerDir": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "echo",
								Inputs:   map[string]*spec.ValueRef{"value": {Expr: &cwdExpr}},
							}},
						},
					},
					"bundledAsset": {
						Type: resolver.TypeAny,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "file",
								Inputs: map[string]*spec.ValueRef{
									"operation": {Literal: "read"},
									"path":      {Literal: "./templates/foo.tmpl"},
								},
							}},
						},
					},
				},
			},
		}
		childSol.SetPath("catalog:child-cwd-bundle@1.0.0")

		p := New(
			WithLoader(&mockBundleLoader{
				solutions: map[string]*solution.Solution{"child-cwd-bundle@1.0.0": childSol},
				bundles:   map[string][]byte{"child-cwd-bundle@1.0.0": bundleData},
			}),
			WithRegistry(reg),
		)

		ctx := provider.WithInvokingDirectory(testContext(), parentCallerDir)
		ctx = provider.WithExecutionMode(ctx, provider.CapabilityFrom)

		out, err := p.Execute(ctx, &Input{Source: "child-cwd-bundle@1.0.0"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, "success", data["status"])
		resolversMap := data["resolvers"].(map[string]any)
		assert.Equal(t, parentCallerDir, resolversMap["callerDir"])
		assetMap := resolversMap["bundledAsset"].(map[string]any)
		assert.Equal(t, "bundled-child-asset", assetMap["content"])
	})

	t.Run("propagates parent __request metadata to nested child solution", func(t *testing.T) {
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&callbackProvider{
			name: "echo",
			fn: func(_ context.Context, input any) (*provider.Output, error) {
				return &provider.Output{Data: input.(map[string]any)["value"]}, nil
			},
		}))

		reqExpr := celexp.Expression(`__request.callerType + ":" + string(__request.claims.sub)`)
		childSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-request-meta"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"caller": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "echo",
								Inputs:   map[string]*spec.ValueRef{"value": {Expr: &reqExpr}},
							}},
						},
					},
				},
			},
		}

		p := New(
			WithLoader(&mockLoader{
				solutions: map[string]*solution.Solution{"child.yaml": childSol},
			}),
			WithRegistry(reg),
		)

		ctx := provider.WithRequestMetadata(testContext(), map[string]any{
			"authenticated": true,
			"callerType":    "user",
			"claims":        map[string]any{"sub": "nested-sub"},
		})
		ctx = provider.WithExecutionMode(ctx, provider.CapabilityFrom)

		out, err := p.Execute(ctx, &Input{Source: "child.yaml"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, "success", data["status"])
		resolversMap := data["resolvers"].(map[string]any)
		assert.Equal(t, "user:nested-sub", resolversMap["caller"])
	})
}

func TestGenerateNestedPlan(t *testing.T) {
	t.Parallel()

	newDryRunRegistry := func(t *testing.T, actionCalls *atomic.Int32) (*provider.Registry, *SolutionProvider) {
		t.Helper()
		reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "static-val",
			fn: func(_ context.Context, input any) (*provider.Output, error) {
				m, _ := input.(map[string]any)
				return &provider.Output{Data: m["value"]}, nil
			},
		}))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "parameter",
			fn: func(ctx context.Context, input any) (*provider.Output, error) {
				m, _ := input.(map[string]any)
				key, _ := m["key"].(string)
				params, _ := provider.ParametersFromContext(ctx)
				if v, ok := params[key]; ok {
					return &provider.Output{Data: v}, nil
				}
				return &provider.Output{Data: m["default"]}, nil
			},
		}))
		ver := semver.MustParse("1.0.0")
		sideEffectProv := &callbackProvider{
			name: "deploy-step",
			fn: func(_ context.Context, _ any) (*provider.Output, error) {
				if actionCalls != nil {
					actionCalls.Add(1)
				}
				return nil, errors.New("child action provider must never execute during dry-run")
			},
		}
		require.NoError(t, reg.Register(&mockProviderWithDesc{
			desc: &provider.Descriptor{
				Name:         "deploy-step",
				APIVersion:   "v1",
				Version:      ver,
				Description:  "Side-effecting action provider for dry-run tests",
				Capabilities: []provider.Capability{provider.CapabilityAction},
				Schema: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
					"target": schemahelper.StringProp("target"),
				}),
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
						"success": schemahelper.BoolProp("success"),
					}),
				},
				WhatIf: func(_ context.Context, input any) (string, error) {
					m, _ := input.(map[string]any)
					return fmt.Sprintf("Would deploy to %v", m["target"]), nil
				},
			},
			execFn: sideEffectProv.Execute,
		}))
		solProv := New(WithRegistry(reg))
		require.NoError(t, reg.Register(solProv))
		return reg, solProv
	}

	t.Run("multi-level nesting resolves resolvers and plans actions without executing action providers", func(t *testing.T) {
		t.Parallel()
		var actionCalls atomic.Int32
		reg, solProv := newDryRunRegistry(t, &actionCalls)

		envRef := "env"
		grandchild := &solution.Solution{
			Metadata: solution.Metadata{Name: "grandchild"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"env": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs: map[string]*spec.ValueRef{
									"key":     {Literal: "env"},
									"default": {Literal: "dev"},
								},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"applyLeaf": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &envRef}},
						},
					},
				},
			},
		}

		regionRef := "region"
		child := &solution.Solution{
			Metadata: solution.Metadata{Name: "child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"region": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs: map[string]*spec.ValueRef{
									"key":     {Literal: "region"},
									"default": {Literal: "us-east"},
								},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"prepChild": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &regionRef}},
						},
						"callGrandchild": {
							Provider:  ProviderName,
							DependsOn: []string{"prepChild"},
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "grandchild@1.0.0"},
								"inputs": {Literal: map[string]any{"env": map[string]any{"rslvr": "region"}}},
							},
						},
					},
				},
			},
		}

		parent := &solution.Solution{
			Metadata: solution.Metadata{Name: "parent"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"callChild": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "child@1.0.0"},
								"inputs": {Literal: map[string]any{"region": "eu-west"}},
							},
						},
					},
				},
			},
		}

		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{
				"child@1.0.0":      child,
				"grandchild@1.0.0": grandchild,
			},
		}))

		ctx := settings.IntoContext(testContext(), &settings.Run{BinaryName: "mycli"})
		report, err := dryrun.Generate(ctx, parent, dryrun.Options{
			Registry: reg,
			Verbose:  true,
		})
		require.NoError(t, err)
		assert.Zero(t, actionCalls.Load(), "no child or grandchild action provider may execute during dry-run")
		assert.Equal(t, 1, report.TotalActions)
		require.Len(t, report.ActionPlan, 1)

		childPlan := report.ActionPlan[0].Children
		require.Len(t, childPlan, 2)
		assert.Equal(t, "prepChild", childPlan[0].Name)
		assert.Equal(t, "Would deploy to eu-west", childPlan[0].WhatIf)
		assert.Equal(t, "eu-west", childPlan[0].MaterializedInputs["target"])

		assert.Equal(t, "callGrandchild", childPlan[1].Name)
		require.Len(t, childPlan[1].Children, 1)
		assert.Equal(t, "applyLeaf", childPlan[1].Children[0].Name)
		assert.Equal(t, "Would deploy to eu-west", childPlan[1].Children[0].WhatIf)
	})

	t.Run("honors actions target filter and explicit exclusion while scoping child resolvers", func(t *testing.T) {
		t.Parallel()
		var actionCalls atomic.Int32
		reg, solProv := newDryRunRegistry(t, &actionCalls)

		var unusedResolverCalls atomic.Int32
		require.NoError(t, reg.Register(&callbackProvider{
			name: "broken-resolver",
			fn: func(_ context.Context, _ any) (*provider.Output, error) {
				unusedResolverCalls.Add(1)
				return nil, errors.New("unused resolver should not run when actions target filter scopes it out")
			},
		}))

		targetRef := "targetEnv"
		brokenRef := "unusedBroken"
		child := &solution.Solution{
			Metadata: solution.Metadata{Name: "selective-child"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"targetEnv": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static-val",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "staging"}},
							}},
						},
					},
					"unusedBroken": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "broken-resolver",
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"defaultUntargeted": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &brokenRef}},
						},
						"sharedPrep": {
							Explicit: true,
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Literal: "prep"}},
						},
						"explicitRelease": {
							Explicit:  true,
							DependsOn: []string{"sharedPrep"},
							Provider:  "deploy-step",
							Inputs:    map[string]*spec.ValueRef{"target": {Resolver: &targetRef}},
						},
						"unselectedExplicit": {
							Explicit: true,
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Literal: "ignored"}},
						},
					},
					Finally: map[string]*action.Action{
						"cleanup": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Literal: "clean"}},
						},
					},
				},
			},
		}

		bareChild := &solution.Solution{
			Metadata: solution.Metadata{Name: "bare-child"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"defaultRun": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Literal: "default"}},
						},
						"optInOnly": {
							Explicit: true,
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Literal: "explicit"}},
						},
					},
				},
			},
		}

		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{
				"selective@1.0.0": child,
				"bare@1.0.0":      bareChild,
			},
		}))

		parent := &solution.Solution{
			Metadata: solution.Metadata{Name: "parent-selective"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"aTargeted": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source":  {Literal: "selective@1.0.0"},
								"actions": {Literal: []any{"explicitRelease"}},
							},
						},
						"bBare": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "bare@1.0.0"},
							},
						},
					},
				},
			},
		}

		report, err := dryrun.Generate(testContext(), parent, dryrun.Options{Registry: reg})
		require.NoError(t, err)
		assert.Zero(t, unusedResolverCalls.Load())
		assert.Zero(t, actionCalls.Load())
		require.Len(t, report.ActionPlan, 2)

		targetedChildren := report.ActionPlan[0].Children
		require.Len(t, targetedChildren, 3)
		assert.Equal(t, "sharedPrep", targetedChildren[0].Name)
		assert.Equal(t, "explicitRelease", targetedChildren[1].Name)
		assert.Equal(t, "Would deploy to staging", targetedChildren[1].WhatIf)
		assert.Equal(t, "cleanup", targetedChildren[2].Name)

		bareChildren := report.ActionPlan[1].Children
		require.Len(t, bareChildren, 1)
		assert.Equal(t, "defaultRun", bareChildren[0].Name)
	})

	t.Run("enforces cycle detection and maxDepth even when propagateErrors is false", func(t *testing.T) {
		t.Parallel()
		reg, solProv := newDryRunRegistry(t, nil)

		solA := &solution.Solution{
			Metadata: solution.Metadata{Name: "sol-a"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"toB": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source":          {Literal: "sol-b@1.0.0"},
								"propagateErrors": {Literal: false},
							},
						},
					},
				},
			},
		}
		solB := &solution.Solution{
			Metadata: solution.Metadata{Name: "sol-b"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"backToA": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source":          {Literal: "sol-a@1.0.0"},
								"propagateErrors": {Literal: false},
							},
						},
					},
				},
			},
		}
		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{
				"sol-a@1.0.0": solA,
				"sol-b@1.0.0": solB,
			},
		}))

		_, cycleErr := dryrun.Generate(testContext(), solA, dryrun.Options{Registry: reg})
		require.Error(t, cycleErr)
		assert.Contains(t, cycleErr.Error(), "circular reference detected")

		depthParent := &solution.Solution{
			Metadata: solution.Metadata{Name: "depth-parent"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"tooDeep": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source":          {Literal: "sol-a@1.0.0"},
								"maxDepth":        {Literal: 1},
								"propagateErrors": {Literal: false},
							},
						},
					},
				},
			},
		}
		_, depthErr := dryrun.Generate(testContext(), depthParent, dryrun.Options{Registry: reg})
		require.Error(t, depthErr)
		assert.Contains(t, depthErr.Error(), "max nesting depth 1 exceeded")
	})

	t.Run("load failure respects propagateErrors true vs false", func(t *testing.T) {
		t.Parallel()
		reg, solProv := newDryRunRegistry(t, nil)
		solProv.Configure(WithLoader(&mockLoader{solutions: map[string]*solution.Solution{}}))

		makeParent := func(propagate bool) *solution.Solution {
			return &solution.Solution{
				Metadata: solution.Metadata{Name: "load-fail-parent"},
				Spec: solution.Spec{
					Workflow: &action.Workflow{
						Actions: map[string]*action.Action{
							"missingChild": {
								Provider: ProviderName,
								Inputs: map[string]*spec.ValueRef{
									"source":          {Literal: "missing@1.0.0"},
									"propagateErrors": {Literal: propagate},
								},
							},
							"keepGoing": {
								Provider: "deploy-step",
								Inputs:   map[string]*spec.ValueRef{"target": {Literal: "prod"}},
							},
						},
					},
				},
			}
		}

		_, err := dryrun.Generate(testContext(), makeParent(true), dryrun.Options{Registry: reg})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to load")

		report, err := dryrun.Generate(testContext(), makeParent(false), dryrun.Options{Registry: reg})
		require.NoError(t, err)
		require.Len(t, report.ActionPlan, 2)
		assert.Contains(t, report.ActionPlan[1].WhatIf, "failed to load")
		assert.Empty(t, report.ActionPlan[1].Children)
		require.NotEmpty(t, report.Warnings)
		assert.Contains(t, report.Warnings[0], "failed to load")
	})

	t.Run("masks sensitive numeric parent inputs across child resolvers without tainting unrelated grandchild params", func(t *testing.T) {
		t.Parallel()
		reg, solProv := newDryRunRegistry(t, nil)

		grandPinRef := "pin"
		grandchild := &solution.Solution{
			Metadata: solution.Metadata{Name: "grandchild-public"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"pin": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "pin"}},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"publicStep": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &grandPinRef}},
						},
					},
				},
			},
		}

		derivedExpr := celexp.Expression("'port-' + string(_.pin)")
		derivedRef := "derivedEndpoint"
		child := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-unmarked-param"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"pin": {
						Type: resolver.TypeInt,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "pin"}},
							}},
						},
					},
					"derivedEndpoint": {
						Type:      resolver.TypeString,
						DependsOn: []string{"pin"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static-val",
								Inputs:   map[string]*spec.ValueRef{"value": {Expr: &derivedExpr}},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"secretStep": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &derivedRef}},
						},
						"publicGrandchild": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "grandchild-public@1.0.0"},
								"inputs": {Literal: map[string]any{"pin": "public-value"}},
							},
						},
					},
				},
			},
		}

		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{
				"child-unmarked@1.0.0":    child,
				"grandchild-public@1.0.0": grandchild,
			},
		}))

		parentPinRef := "secretPin"
		parent := &solution.Solution{
			Metadata: solution.Metadata{Name: "parent-sensitive"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"secretPin": {Name: "secretPin", Sensitive: true},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"callChild": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "child-unmarked@1.0.0"},
								"inputs": {Literal: map[string]any{
									"pin": map[string]any{"rslvr": parentPinRef},
								}},
							},
						},
					},
				},
			},
		}

		report, err := dryrun.Generate(testContext(), parent, dryrun.Options{
			Registry:     reg,
			Verbose:      true,
			ResolverData: map[string]any{"secretPin": 94},
		})
		require.NoError(t, err)
		require.Len(t, report.ActionPlan, 1)
		children := report.ActionPlan[0].Children
		require.Len(t, children, 2)

		assert.Equal(t, "publicGrandchild", children[0].Name)
		require.Len(t, children[0].Children, 1)
		assert.Equal(t, "Would deploy to public-value", children[0].Children[0].WhatIf)

		assert.Equal(t, "secretStep", children[1].Name)
		assert.Equal(t, "Would deploy to [REDACTED]", children[1].WhatIf)
		assert.NotContains(t, children[1].WhatIf, "94")
		assert.Equal(t, redact.RedactedPlaceholder, children[1].MaterializedInputs["target"])
	})

	t.Run("propagates sensitive taint across rslvr direct ref, keys alias fallback, and child resolver failure redaction", func(t *testing.T) {
		t.Parallel()
		reg, solProv := newDryRunRegistry(t, nil)
		require.NoError(t, reg.Register(&callbackProvider{
			name: "fail-with-val",
			fn: func(_ context.Context, input any) (*provider.Output, error) {
				m, _ := input.(map[string]any)
				return nil, fmt.Errorf("failed connecting to pin=%v", m["val"])
			},
		}))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "parameter-keys",
			fn: func(ctx context.Context, input any) (*provider.Output, error) {
				m, _ := input.(map[string]any)
				params, _ := provider.ParametersFromContext(ctx)
				if key, ok := m["key"].(string); ok {
					if v, exists := params[key]; exists {
						return &provider.Output{Data: v}, nil
					}
				}
				if keys, ok := m["keys"].([]any); ok {
					for _, k := range keys {
						if ks, isStr := k.(string); isStr {
							if v, exists := params[ks]; exists {
								return &provider.Output{Data: v}, nil
							}
						}
					}
				}
				return nil, errors.New("missing parameter")
			},
		}))

		pinRef := "pin"
		copyRef := "directCopy"
		child := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-rslvr-taint"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"pin": {
						Type: resolver.TypeInt,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs: map[string]*spec.ValueRef{
									"key":  {Literal: "primaryPin"},
									"keys": {Literal: []any{"legacyPin"}},
								},
							}},
						},
					},
					"directCopy": {
						Type:      resolver.TypeInt,
						DependsOn: []string{"pin"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static-val",
								Inputs:   map[string]*spec.ValueRef{"value": {Resolver: &pinRef}},
							}},
						},
					},
					"failingStep": {
						Type:      resolver.TypeString,
						DependsOn: []string{"directCopy"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "fail-with-val",
								Inputs:   map[string]*spec.ValueRef{"val": {Resolver: &copyRef}},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"useCopy": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &copyRef}},
						},
					},
				},
			},
		}
		// Override parameter provider in reg with keys-aware mock for this subtest.
		require.NoError(t, reg.Register(&callbackProvider{
			name: "parameter",
			fn: func(ctx context.Context, input any) (*provider.Output, error) {
				p, _ := reg.Get("parameter-keys")
				return p.Execute(ctx, input)
			},
		}))

		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{"child-rslvr@1.0.0": child},
		}))

		secretRef := "legacySecretPin"
		parent := &solution.Solution{
			Metadata: solution.Metadata{Name: "parent-rslvr-taint"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"legacySecretPin": {Name: "legacySecretPin", Sensitive: true},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"runChild": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "child-rslvr@1.0.0"},
								"inputs": {Literal: map[string]any{
									"legacyPin": map[string]any{"rslvr": secretRef},
								}},
							},
						},
					},
				},
			},
		}

		report, err := dryrun.Generate(testContext(), parent, dryrun.Options{
			Registry:     reg,
			Verbose:      true,
			ResolverData: map[string]any{"legacySecretPin": 77},
		})
		require.NoError(t, err, "child resolver failure during dry-run should degrade to warning/note")
		require.Len(t, report.ActionPlan, 1)
		assert.NotContains(t, report.ActionPlan[0].WhatIf, "77")
		assert.Contains(t, report.ActionPlan[0].WhatIf, redact.RedactedPlaceholder)
		for _, wn := range report.Warnings {
			assert.NotContains(t, wn, "77")
		}
		require.Len(t, report.ActionPlan[0].Children, 1)
		assert.Equal(t, "Would deploy to [REDACTED]", report.ActionPlan[0].Children[0].WhatIf)
		assert.NotContains(t, report.ActionPlan[0].Children[0].WhatIf, "77")
	})

	t.Run("caller context cancellation propagates even when propagateErrors is false", func(t *testing.T) {
		t.Parallel()
		reg, solProv := newDryRunRegistry(t, nil)

		canceledCtx, cancel := context.WithCancel(testContext())
		solProv.Configure(WithLoader(&callbackLoader{
			fn: func(_ context.Context, _ string) (*solution.Solution, error) {
				cancel()
				return nil, context.Canceled
			},
		}))

		parent := &solution.Solution{
			Metadata: solution.Metadata{Name: "cancel-parent"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"callChild": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source":          {Literal: "slow@1.0.0"},
								"propagateErrors": {Literal: false},
							},
						},
					},
				},
			},
		}

		_, err := dryrun.Generate(canceledCtx, parent, dryrun.Options{Registry: reg})
		require.Error(t, err)
		assert.ErrorIs(t, err, context.Canceled)
	})

	t.Run("preserves public sibling parameters across child conditions and grandchildren when sibling input is sensitive", func(t *testing.T) {
		t.Parallel()
		reg, solProv := newDryRunRegistry(t, nil)

		grandEnvRef := "env"
		grandchild := &solution.Solution{
			Metadata: solution.Metadata{Name: "grand-sibling"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"env": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "env"}},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"leafDeploy": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &grandEnvRef}},
						},
					},
				},
			},
		}

		prodCond := celexp.Expression("_.env == 'production'")
		bannerExpr := celexp.Expression("'banner-' + _.env")
		bannerRef := "publicBanner"
		pinRef := "pin"
		child := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-sibling"},
			Spec: solution.Spec{
				Functions: map[string]*spec.Function{
					"renderName": {
						Params: []*spec.ParamDef{{Name: "e", Type: spec.TypeString, Required: true}},
						Cel:    "'child-fn-' + _.args.e",
					},
				},
				Resolvers: map[string]*resolver.Resolver{
					"env": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "env"}},
							}},
						},
					},
					"pin": {
						Type: resolver.TypeInt,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "pin"}},
							}},
						},
					},
					"publicBanner": {
						Type:      resolver.TypeString,
						DependsOn: []string{"env"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static-val",
								Inputs:   map[string]*spec.ValueRef{"value": {Expr: &bannerExpr}},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"conditionalPublic": {
							Provider: "deploy-step",
							When:     &spec.Condition{Expr: &prodCond},
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &bannerRef}},
						},
						"secretChildStep": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &pinRef}},
						},
						"forwardGrand": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "grand-sibling@1.0.0"},
								"inputs": {Literal: map[string]any{
									"env": map[string]any{"rslvr": "env"},
								}},
							},
						},
					},
				},
			},
		}

		// Verify child spec.functions binder (not parent's) is bound on child WhatIf context.
		var sawChildFnResult any
		require.NoError(t, reg.Register(&mockProviderWithDesc{
			desc: &provider.Descriptor{
				Name:         "fn-probe",
				APIVersion:   "v1",
				Version:      semver.MustParse("1.0.0"),
				Description:  "Probes TemplateFuncBinder on WhatIf context",
				Capabilities: []provider.Capability{provider.CapabilityAction},
				Schema:       schemahelper.ObjectSchema(nil, nil),
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
						"success": schemahelper.BoolProp("success"),
					}),
				},
				WhatIf: func(ctx context.Context, _ any) (string, error) {
					if binder, ok := provider.TemplateFuncBinderFromContext(ctx); ok && binder != nil {
						if fn, exists := binder.Bind(ctx)["renderName"]; exists {
							if typedFn, ok := fn.(func(...any) (any, error)); ok {
								sawChildFnResult, _ = typedFn("prod")
							}
						}
					}
					return "Would probe fn", nil
				},
			},
		}))
		child.Spec.Workflow.Actions["probeFn"] = &action.Action{Provider: "fn-probe"}

		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{
				"child-sibling@1.0.0": child,
				"grand-sibling@1.0.0": grandchild,
			},
		}))

		parentPinRef := "secretPin"
		parentTokRef := "secretToken"
		parent := &solution.Solution{
			Metadata: solution.Metadata{Name: "parent-sibling"},
			Spec: solution.Spec{
				Functions: map[string]*spec.Function{
					"renderName": {
						Params: []*spec.ParamDef{{Name: "e", Type: spec.TypeString, Required: true}},
						Cel:    "'parent-fn-' + _.args.e",
					},
				},
				Resolvers: map[string]*resolver.Resolver{
					"secretPin":   {Name: "secretPin", Sensitive: true},
					"secretToken": {Name: "secretToken", Sensitive: true},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"callChild": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "child-sibling@1.0.0"},
								"inputs": {Literal: map[string]any{
									"env":   "production",
									"pin":   map[string]any{"rslvr": parentPinRef},
									"token": map[string]any{"rslvr": parentTokRef},
								}},
							},
						},
					},
				},
			},
		}

		report, err := dryrun.Generate(testContext(), parent, dryrun.Options{
			Registry: reg,
			Verbose:  true,
			ResolverData: map[string]any{
				"secretPin":   77,
				"secretToken": "secret-token-xyz",
			},
		})
		require.NoError(t, err)
		assert.Equal(t, "child-fn-prod", sawChildFnResult, "child spec.functions binder must override isolated parent binder")

		children := report.ActionPlan[0].Children
		require.Len(t, children, 4)

		byName := make(map[string]dryrun.WhatIfAction, len(children))
		for _, c := range children {
			byName[c.Name] = c
		}

		assert.Equal(t, "Would deploy to banner-production", byName["conditionalPublic"].WhatIf,
			"public sibling env='production' must not be scrubbed or pre-skipped")
		assert.Equal(t, "Would deploy to [REDACTED]", byName["secretChildStep"].WhatIf)
		require.Len(t, byName["forwardGrand"].Children, 1)
		assert.Equal(t, "Would deploy to production", byName["forwardGrand"].Children[0].WhatIf)
	})

	t.Run("propagates inherited numeric sensitivity through dynamic _[_.lookup] child resolver reads", func(t *testing.T) {
		t.Parallel()
		reg, solProv := newDryRunRegistry(t, nil)

		dynExpr := celexp.Expression("string(_[_.lookup])")
		selectedRef := "selected"
		child := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-dyn-lookup"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"pin": {
						Type: resolver.TypeInt,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "pin"}},
							}},
						},
					},
					"lookup": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "lookup"}},
							}},
						},
					},
					"selected": {
						Type:      resolver.TypeString,
						DependsOn: []string{"pin", "lookup"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static-val",
								Inputs:   map[string]*spec.ValueRef{"value": {Expr: &dynExpr}},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"deployDyn": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &selectedRef}},
						},
					},
				},
			},
		}
		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{"child-dyn-lookup@1.0.0": child},
		}))

		parentPinRef := "secretPin"
		parent := &solution.Solution{
			Metadata: solution.Metadata{Name: "parent-dyn-lookup"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"secretPin": {Name: "secretPin", Sensitive: true},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"callChild": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "child-dyn-lookup@1.0.0"},
								"inputs": {Literal: map[string]any{
									"pin":    map[string]any{"rslvr": parentPinRef},
									"lookup": "pin",
								}},
							},
						},
					},
				},
			},
		}

		report, err := dryrun.Generate(testContext(), parent, dryrun.Options{
			Registry:     reg,
			Verbose:      true,
			ResolverData: map[string]any{"secretPin": 77},
		})
		require.NoError(t, err)
		require.Len(t, report.ActionPlan, 1)
		require.Len(t, report.ActionPlan[0].Children, 1)
		childAct := report.ActionPlan[0].Children[0]
		assert.Equal(t, "Would deploy to [REDACTED]", childAct.WhatIf)
		assert.Equal(t, redact.RedactedPlaceholder, childAct.MaterializedInputs["target"])
	})

	t.Run("coerces stringified template inputs via schema before decoding", func(t *testing.T) {
		t.Parallel()
		reg, solProv := newDryRunRegistry(t, nil)

		child := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-coerce"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"step": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Literal: "coerced-ok"}},
						},
					},
				},
			},
		}
		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{"child-coerce@1.0.0": child},
		}))

		maxDepthTmpl := gotmpl.GoTemplatingContent("5")
		propErrTmpl := gotmpl.GoTemplatingContent("false")
		parent := &solution.Solution{
			Metadata: solution.Metadata{Name: "parent-coerce"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"callChild": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source":          {Literal: "child-coerce@1.0.0"},
								"maxDepth":        {Tmpl: &maxDepthTmpl},
								"propagateErrors": {Tmpl: &propErrTmpl},
							},
						},
					},
				},
			},
		}

		report, err := dryrun.Generate(testContext(), parent, dryrun.Options{Registry: reg})
		require.NoError(t, err)
		require.Len(t, report.ActionPlan, 1)
		require.Len(t, report.ActionPlan[0].Children, 1)
		assert.Equal(t, "Would deploy to coerced-ok", report.ActionPlan[0].Children[0].WhatIf)
	})

	t.Run("redacts inherited numeric and short-string parameters in logs and telemetry while preserving continueOnError", func(t *testing.T) {
		reg, solProv := newDryRunRegistry(t, nil)
		httpProv := httpprovider.NewHTTPProvider()
		defer func() { _ = httpProv.Close() }()
		require.NoError(t, reg.Register(httpProv))
		require.NoError(t, reg.Register(fileprovider.NewFileProvider()))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "fail-diag",
			fn: func(ctx context.Context, input any) (*provider.Output, error) {
				m, _ := input.(map[string]any)
				bound := logger.FromContext(ctx).WithValues("boundSecret", fmt.Sprintf("pin=%v code=%v", m["pin"], m["code"]))
				bound.V(1).Info("bound diagnostic check", "extraField", fmt.Sprintf("code=%v", m["code"]))
				return nil, fmt.Errorf("auth failed pin=%v code=%v", m["pin"], m["code"])
			},
		}))
		require.NoError(t, reg.Register(&callbackProvider{
			name: "bad-coercion",
			fn: func(_ context.Context, input any) (*provider.Output, error) {
				m, _ := input.(map[string]any)
				return &provider.Output{Data: fmt.Sprintf("bad-int-%v", m["pin"])}, nil
			},
		}))

		tmpDir := t.TempDir()
		secretFilePath := filepath.Join(tmpDir, "xy.txt")
		require.NoError(t, os.WriteFile(secretFilePath, []byte("payload"), 0o600))

		var logMu sync.Mutex
		var logBuf bytes.Buffer
		debugLogger := funcr.New(func(prefix, args string) {
			logMu.Lock()
			defer logMu.Unlock()
			logBuf.WriteString(prefix)
			logBuf.WriteByte(' ')
			logBuf.WriteString(args)
			logBuf.WriteByte('\n')
		}, funcr.Options{Verbosity: 10})

		spanRecorder := &inMemorySpanProcessor{}
		prevTP := otel.GetTracerProvider()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spanRecorder))
		otel.SetTracerProvider(tp)
		defer func() {
			_ = tp.Shutdown(context.Background())
			otel.SetTracerProvider(prevTP)
		}()

		pinRef := "pin"
		codeRef := "shortCode"
		recoverRef := "recoveredConn"
		contExpr := celexp.Expression("__error.contains('pin=77')")
		urlExpr := celexp.Expression("'http://127.0.0.1:1/pin/' + string(_.pin)")
		pathExpr := celexp.Expression("'" + filepath.ToSlash(tmpDir) + "/' + _.shortCode + '.txt'")
		subSolSrcExpr := celexp.Expression("'./sub/' + _.shortCode + '.yaml'")
		customErrExpr := celexp.Expression("'custom-err pin=' + string(_.pin) + ' code=' + _.shortCode")

		leafFromSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "leaf-from"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"out": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "static-val",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "leaf-ok"}},
							}},
						},
					},
				},
			},
		}

		// Child 1 verifies HTTP/file log redaction AND continueOnError fallback preservation.
		childFallback := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-fallback"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"pin": {
						Type: resolver.TypeInt,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "pin"}},
							}},
						},
					},
					"shortCode": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "code"}},
							}},
						},
					},
					"fileProbe": {
						Type:      resolver.TypeAny,
						DependsOn: []string{"shortCode"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "file",
								Inputs: map[string]*spec.ValueRef{
									"operation": {Literal: "read"},
									"path":      {Expr: &pathExpr},
								},
							}},
						},
					},
					"solProbe": {
						Type:      resolver.TypeAny,
						DependsOn: []string{"shortCode"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: ProviderName,
								Inputs: map[string]*spec.ValueRef{
									"source": {Expr: &subSolSrcExpr},
								},
							}},
						},
					},
					"httpProbe": {
						Type:      resolver.TypeAny,
						DependsOn: []string{"pin"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "http",
									Inputs: map[string]*spec.ValueRef{
										"url": {Expr: &urlExpr},
									},
								},
								{
									Provider: "static-val",
									Inputs:   map[string]*spec.ValueRef{"value": {Literal: "http-fallback"}},
								},
							},
						},
					},
					"recoveredConn": {
						Type:      resolver.TypeString,
						DependsOn: []string{"pin", "shortCode"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider:        "fail-diag",
									ContinueOnError: &resolver.Condition{Expr: &contExpr},
									Inputs: map[string]*spec.ValueRef{
										"pin":  {Resolver: &pinRef},
										"code": {Resolver: &codeRef},
									},
								},
								{
									Provider: "static-val",
									Inputs:   map[string]*spec.ValueRef{"value": {Literal: "recovered-via-error-match"}},
								},
							},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"deployRecovered": {
							Provider: "deploy-step",
							Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &recoverRef}},
						},
					},
				},
			},
		}

		// Child 2 fails via TypeCoercionError; Child 3 fails with custom messages.error.
		childCoerce := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-coerce-err"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"pin": {
						Type: resolver.TypeInt,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "pin"}},
							}},
						},
					},
					"badInt": {
						Type:      resolver.TypeInt,
						DependsOn: []string{"pin"},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "bad-coercion",
								Inputs:   map[string]*spec.ValueRef{"pin": {Resolver: &pinRef}},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"noop": {Provider: "deploy-step", Inputs: map[string]*spec.ValueRef{"target": {Literal: "noop"}}},
					},
				},
			},
		}

		childCustomMsg := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-custom-msg"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"pin": {
						Type: resolver.TypeInt,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "pin"}},
							}},
						},
					},
					"shortCode": {
						Type: resolver.TypeString,
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "parameter",
								Inputs:   map[string]*spec.ValueRef{"key": {Literal: "code"}},
							}},
						},
					},
					"customFail": {
						Type:      resolver.TypeString,
						DependsOn: []string{"pin", "shortCode"},
						Messages:  &resolver.Messages{Error: &spec.ValueRef{Expr: &customErrExpr}},
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{
								Provider: "fail-diag",
								Inputs: map[string]*spec.ValueRef{
									"pin":  {Resolver: &pinRef},
									"code": {Resolver: &codeRef},
								},
							}},
						},
					},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"noop": {Provider: "deploy-step", Inputs: map[string]*spec.ValueRef{"target": {Literal: "noop"}}},
					},
				},
			},
		}

		solProv.Configure(WithLoader(&mockLoader{
			solutions: map[string]*solution.Solution{
				"child-fallback@1.0.0":               childFallback,
				"child-coerce-err@1.0.0":             childCoerce,
				"child-custom-msg@1.0.0":             childCustomMsg,
				"./sub/xy.yaml":                      leafFromSol,
				filepath.Join(tmpDir, "sub/xy.yaml"): leafFromSol,
			},
		}))

		pPin := "parentPin"
		pCode := "parentCode"
		sharedInputs := map[string]any{
			"pin":  map[string]any{"rslvr": pPin},
			"code": map[string]any{"rslvr": pCode},
		}
		parent := &solution.Solution{
			Metadata: solution.Metadata{Name: "parent-diag"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"parentPin":  {Name: "parentPin", Sensitive: true},
					"parentCode": {Name: "parentCode", Sensitive: true},
				},
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"1-fallback": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "child-fallback@1.0.0"},
								"inputs": {Literal: sharedInputs},
							},
						},
						"2-coerce": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "child-coerce-err@1.0.0"},
								"inputs": {Literal: sharedInputs},
							},
						},
						"3-custom": {
							Provider: ProviderName,
							Inputs: map[string]*spec.ValueRef{
								"source": {Literal: "child-custom-msg@1.0.0"},
								"inputs": {Literal: sharedInputs},
							},
						},
					},
				},
			},
		}

		ctx := logger.WithLogger(provider.WithWorkingDirectory(context.Background(), tmpDir), &debugLogger)
		report, err := dryrun.Generate(ctx, parent, dryrun.Options{
			Registry: reg,
			ResolverData: map[string]any{
				"parentPin":  77,
				"parentCode": "xy",
			},
		})
		require.NoError(t, err)

		// Verify continueOnError inspected the real __error and recovered via source 2
		// (while recoveredConn remains tainted because it depends on pin/shortCode).
		byParent := make(map[string]dryrun.WhatIfAction, len(report.ActionPlan))
		for _, a := range report.ActionPlan {
			byParent[a.Name] = a
		}
		require.Len(t, byParent["1-fallback"].Children, 1)
		assert.NotContains(t, byParent["1-fallback"].WhatIf, "resolver phase failed")
		assert.Equal(t, "Would deploy to [REDACTED]", byParent["1-fallback"].Children[0].WhatIf)

		logStr := logBuf.String()
		for _, leak := range []string{"pin=77", "code=xy", `"value"=77`, `"value"="xy"`, "/pin/77", "xy.txt", "xy.yaml", "bad-int-77"} {
			assert.NotContains(t, logStr, leak)
		}

		spans := spanRecorder.Snapshot()
		sawSensitiveResolverSpan := false
		for _, sp := range spans {
			for _, attr := range sp.Attributes() {
				s := fmt.Sprint(attr.Value.AsInterface())
				for _, leak := range []string{"pin=77", "code=xy", "bad-int-77", "custom-err"} {
					assert.NotContains(t, s, leak)
				}
				if string(attr.Key) == "resolver.sensitive" && attr.Value.AsBool() {
					sawSensitiveResolverSpan = true
				}
			}
			for _, ev := range sp.Events() {
				for _, attr := range ev.Attributes {
					s := fmt.Sprint(attr.Value.AsInterface())
					for _, leak := range []string{"pin=77", "code=xy", "bad-int-77", "custom-err"} {
						assert.NotContains(t, s, leak)
					}
				}
			}
			for _, leak := range []string{"pin=77", "code=xy", "bad-int-77", "custom-err"} {
				assert.NotContains(t, sp.Status().Description, leak)
			}
		}
		assert.True(t, sawSensitiveResolverSpan, "expected child resolver telemetry spans to carry resolver.sensitive=true")
	})
}

type inMemorySpanProcessor struct {
	mu    sync.Mutex
	spans []sdktrace.ReadOnlySpan
}

func (p *inMemorySpanProcessor) OnStart(_ context.Context, _ sdktrace.ReadWriteSpan) {}
func (p *inMemorySpanProcessor) OnEnd(s sdktrace.ReadOnlySpan) {
	p.mu.Lock()
	p.spans = append(p.spans, s)
	p.mu.Unlock()
}
func (p *inMemorySpanProcessor) Shutdown(_ context.Context) error   { return nil }
func (p *inMemorySpanProcessor) ForceFlush(_ context.Context) error { return nil }
func (p *inMemorySpanProcessor) Snapshot() []sdktrace.ReadOnlySpan {
	p.mu.Lock()
	defer p.mu.Unlock()
	cp := make([]sdktrace.ReadOnlySpan, len(p.spans))
	copy(cp, p.spans)
	return cp
}

type callbackLoader struct {
	fn func(context.Context, string) (*solution.Solution, error)
}

func (c *callbackLoader) Get(ctx context.Context, path string) (*solution.Solution, error) {
	return c.fn(ctx, path)
}

func BenchmarkSolutionProvider_GenerateNestedPlan(b *testing.B) {
	reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	_ = reg.Register(&callbackProvider{
		name: "static-val",
		fn: func(_ context.Context, input any) (*provider.Output, error) {
			m, _ := input.(map[string]any)
			return &provider.Output{Data: m["value"]}, nil
		},
	})
	envRef := "env"
	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "bench-child"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env": {
					Type: resolver.TypeString,
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{
							Provider: "static-val",
							Inputs:   map[string]*spec.ValueRef{"value": {Literal: "prod"}},
						}},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"deploy": {
						Provider: "static-val",
						Inputs:   map[string]*spec.ValueRef{"value": {Resolver: &envRef}},
					},
				},
			},
		},
	}
	solProv := New(
		WithRegistry(reg),
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child@1.0.0": child}}),
	)
	_ = reg.Register(solProv)

	ctx := testContext()
	inputs := map[string]any{"source": "child@1.0.0"}
	opts := dryrun.Options{Registry: reg}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = solProv.GenerateNestedPlan(ctx, inputs, opts)
	}
}

type mockProviderWithDesc struct {
	desc   *provider.Descriptor
	execFn func(context.Context, any) (*provider.Output, error)
}

func (m *mockProviderWithDesc) Descriptor() *provider.Descriptor { return m.desc }
func (m *mockProviderWithDesc) Execute(ctx context.Context, input any) (*provider.Output, error) {
	if m.execFn != nil {
		return m.execFn(ctx, input)
	}
	return nil, nil
}

// pinningChildPool is a ChildAcquirePool fake whose acquisition pins every dep
// to a fixed version, regardless of the declared constraint, and counts releases.
type pinningChildPool struct {
	pinVersion string
	// invalid makes EnsureAndAcquire return an acquisition with no deps,
	// violating the index-alignment contract.
	invalid  bool
	gotDeps  []solution.PluginDependency
	releases atomic.Int32
}

func (p *pinningChildPool) EnsureAndAcquire(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
	p.gotDeps = append(p.gotDeps, deps...)
	if p.invalid {
		return plugin.NewAcquisition(nil, func() { p.releases.Add(1) }), nil
	}
	pinned := make([]solution.PluginDependency, len(deps))
	copy(pinned, deps)
	for i := range pinned {
		pinned[i].Version = p.pinVersion
	}
	return plugin.NewAcquisition(pinned, func() { p.releases.Add(1) }), nil
}

// TestExecute_ChildRuntimePolicy_UsesAcquiredVersion verifies that when a child
// declares a "latest" dependency and the server pool acquires v1, the child
// executes v1 even though a newer v2 is also registered, and the acquisition is
// held during execution and released afterward.
func TestExecute_ChildRuntimePolicy_UsesAcquiredVersion(t *testing.T) {
	const provName = "env"
	pool := &pinningChildPool{pinVersion: "1.0.0"}

	comp := provider.NewCompositeRegistry()
	executed := make(map[string]int)
	var releasesDuringExec int32 = -1
	for _, v := range []string{"1.0.0", "2.0.0"} {
		ver := v
		require.NoError(t, comp.RegisterExternal(&mockProviderWithDesc{
			desc: &provider.Descriptor{
				Name:         provName,
				APIVersion:   "v1",
				Version:      semver.MustParse(ver),
				Description:  "versioned mock provider for acquisition pinning tests",
				Capabilities: []provider.Capability{provider.CapabilityFrom},
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityFrom: schemahelper.ObjectSchema(nil, nil),
				},
			},
			execFn: func(context.Context, any) (*provider.Output, error) {
				executed[ver]++
				releasesDuringExec = pool.releases.Load()
				return &provider.Output{Data: ver}, nil
			},
		},
			provider.WithCatalogName(official.CatalogName),
			provider.WithRegistrationVersion(semver.MustParse(ver)),
		))
	}

	child := newTestSolution(map[string]*resolver.Resolver{
		"version": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: provName}},
			},
		},
	}, nil)

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": child}}),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := provider.WithExecutionMode(testContext(), provider.CapabilityFrom)
	ctx = WithOfficialProvidersCtx(ctx, official.NewRegistry())
	ctx = WithChildRuntimePolicy(ctx, &ChildRuntimePolicy{
		ServerPool:        pool,
		CompositeRegistry: comp,
	})

	out, err := p.Execute(ctx, &Input{Source: "child"})
	require.NoError(t, err)
	require.NotNil(t, out)

	data, ok := out.Data.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "success", data["status"])
	resolvers, ok := data["resolvers"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "1.0.0", resolvers["version"], "child must execute the acquired version")
	assert.Equal(t, map[string]int{"1.0.0": 1}, executed, "v2 must never execute")

	require.Len(t, pool.gotDeps, 1)
	assert.Equal(t, "latest", pool.gotDeps[0].Version, "child must request the declared constraint")
	assert.Equal(t, int32(0), releasesDuringExec, "acquisition must be held while the child executes")
	assert.Equal(t, int32(1), pool.releases.Load(), "acquisition must be released after the child completes")
}

// TestExecute_ChildRuntimePolicy_InvalidAcquisition verifies that a server pool
// returning an acquisition that is not index-aligned with the requested deps
// fails the child with ErrInvalidAcquisition instead of panicking, and the
// acquisition is still released.
func TestExecute_ChildRuntimePolicy_InvalidAcquisition(t *testing.T) {
	pool := &pinningChildPool{invalid: true}

	child := newTestSolution(map[string]*resolver.Resolver{
		"version": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "env"}},
			},
		},
	}, nil)

	p := New(
		WithLoader(&mockLoader{solutions: map[string]*solution.Solution{"child": child}}),
		WithRegistry(provider.NewRegistry()),
	)

	ctx := provider.WithExecutionMode(testContext(), provider.CapabilityFrom)
	ctx = WithOfficialProvidersCtx(ctx, official.NewRegistry())
	ctx = WithChildRuntimePolicy(ctx, &ChildRuntimePolicy{
		ServerPool:        pool,
		CompositeRegistry: provider.NewCompositeRegistry(),
	})

	_, err := p.Execute(ctx, &Input{Source: "child"})
	require.ErrorIs(t, err, plugin.ErrInvalidAcquisition)
	require.Len(t, pool.gotDeps, 1)
	assert.Equal(t, int32(1), pool.releases.Load(), "invalid acquisition must still be released")
}

// ownerLookupPool is a minimal ChildAcquirePool that also answers
// childPoolOwnerLookup and childGrantsMatcher, so a test can make
// resolveExplicitChildDepState see a provider instance in workReg as
// pool-owned by a given dependency (and compare grants with a configured
// sanitization mode) without standing up a real plugin pool.
type ownerLookupPool struct {
	owned       map[provider.Provider]solution.PluginDependency
	grantsMatch func(dep, running solution.PluginDependency) bool
}

func (o *ownerLookupPool) EnsureAndAcquire(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
	return plugin.NewAcquisition(deps, func() {}), nil
}

func (o *ownerLookupPool) OwnsProviderInstance(p provider.Provider) (solution.PluginDependency, bool) {
	dep, ok := o.owned[p]
	return dep, ok
}

func (o *ownerLookupPool) GrantsMatch(dep, running solution.PluginDependency) bool {
	if o.grantsMatch != nil {
		return o.grantsMatch(dep, running)
	}
	return plugin.SameGrants(dep, running)
}

// TestResolveExplicitChildDepState_GrantsMismatch_DoesNotInherit proves that a
// child declaring different grants than the parent-resolved process does not
// reuse it: the parent's grants must never leak to a child that asked for
// less (or different) access.
func TestResolveExplicitChildDepState_GrantsMismatch_DoesNotInherit(t *testing.T) {
	prov := &mockProvider{name: "deploy"}
	ownerDep := solution.PluginDependency{
		Name: "deploy", Kind: solution.PluginKindProvider, Version: "1.0.0",
		Catalog: official.CatalogName, AuthHandlers: []string{"github"}, Secrets: []string{"npm-token"},
	}
	pool := &ownerLookupPool{owned: map[provider.Provider]solution.PluginDependency{prov: ownerDep}}

	workReg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	require.NoError(t, workReg.Register(prov))

	// The child's own declaration grants nothing: it must not inherit the
	// parent's github/npm-token access.
	childDep := solution.PluginDependency{Name: "deploy", Kind: solution.PluginKindProvider, Version: "1.0.0"}
	policy := &ChildRuntimePolicy{ServerPool: pool}

	_, alreadyCached := resolveExplicitChildDepState(testContext(), childDep, workReg, policy, nil, nil)
	assert.False(t, alreadyCached, "a child with other grants must not inherit the parent's process")
	_, stillThere := workReg.Get("deploy")
	assert.False(t, stillThere, "the mismatched instance must be unregistered so it is re-acquired with the child's own grants")
}

// TestResolveExplicitChildDepState_GrantsMatch_Inherits proves that a child
// declaring the same grants as the parent-resolved process does reuse it,
// so a matching child is not starved into spawning a redundant process.
func TestResolveExplicitChildDepState_GrantsMatch_Inherits(t *testing.T) {
	prov := &mockProvider{name: "deploy"}
	ownerDep := solution.PluginDependency{
		Name: "deploy", Kind: solution.PluginKindProvider, Version: "1.0.0",
		Catalog: official.CatalogName, AuthHandlers: []string{"github"}, Secrets: []string{"npm-token"},
	}
	pool := &ownerLookupPool{owned: map[provider.Provider]solution.PluginDependency{prov: ownerDep}}

	workReg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	require.NoError(t, workReg.Register(prov))

	// The child declares the exact same grants as the running process.
	childDep := solution.PluginDependency{
		Name: "deploy", Kind: solution.PluginKindProvider, Version: "1.0.0",
		AuthHandlers: []string{"github"}, Secrets: []string{"npm-token"},
	}
	policy := &ChildRuntimePolicy{ServerPool: pool}

	_, alreadyCached := resolveExplicitChildDepState(testContext(), childDep, workReg, policy, nil, nil)
	assert.True(t, alreadyCached, "a child with matching grants must inherit the parent's process")
	_, stillThere := workReg.Get("deploy")
	assert.True(t, stillThere, "a matching instance must stay registered")
}

// TestResolveExplicitChildDepState_UnsanitizedPool_EnvOnlyDiffInherits proves
// that a pool which does not sanitize environments compares grants without
// env: a child whose declaration differs from the parent-resolved process only
// in env grants still inherits, matching the pool's own reuse decision, since
// an unsanitized process inherits the full host environment either way.
func TestResolveExplicitChildDepState_UnsanitizedPool_EnvOnlyDiffInherits(t *testing.T) {
	prov := &mockProvider{name: "deploy"}
	ownerDep := solution.PluginDependency{
		Name: "deploy", Kind: solution.PluginKindProvider, Version: "1.0.0",
		Catalog: official.CatalogName, Env: []string{"PARENT_*"}, AuthHandlers: []string{"github"},
	}
	pool := &ownerLookupPool{
		owned: map[provider.Provider]solution.PluginDependency{prov: ownerDep},
		grantsMatch: func(dep, running solution.PluginDependency) bool {
			// Unsantized comparator: env ignored, credentials compared.
			return plugin.SameGrants(
				solution.PluginDependency{AuthHandlers: dep.AuthHandlers, Secrets: dep.Secrets},
				solution.PluginDependency{AuthHandlers: running.AuthHandlers, Secrets: running.Secrets},
			)
		},
	}

	workReg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	require.NoError(t, workReg.Register(prov))

	childDep := solution.PluginDependency{
		Name: "deploy", Kind: solution.PluginKindProvider, Version: "1.0.0",
		Env: []string{"CHILD_*"}, AuthHandlers: []string{"github"},
	}
	policy := &ChildRuntimePolicy{ServerPool: pool}

	_, alreadyCached := resolveExplicitChildDepState(testContext(), childDep, workReg, policy, nil, nil)
	assert.True(t, alreadyCached, "an env-only difference must not block inheritance under an unsanitized pool")
	_, stillThere := workReg.Get("deploy")
	assert.True(t, stillThere, "the instance must stay registered")
}
