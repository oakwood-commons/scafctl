// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type perActionStreamMockProvider struct {
	name     string
	execFunc func(ctx context.Context, input any) (*provider.Output, error)
}

func (p *perActionStreamMockProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         p.name,
		APIVersion:   "v1",
		Description:  "Per-action stream test provider",
		Capabilities: []provider.Capability{provider.CapabilityAction},
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"label": {Type: "string"},
				"msg":   {Type: "string"},
			},
		},
	}
}

func (p *perActionStreamMockProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	return p.execFunc(ctx, input)
}

func TestWithPerActionStreams_IsolationAndConcurrency(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	captured := make(map[string]*bytes.Buffer)
	getBuf := func(name string) *bytes.Buffer {
		mu.Lock()
		defer mu.Unlock()
		if b, ok := captured[name]; ok {
			return b
		}
		b := &bytes.Buffer{}
		captured[name] = b
		return b
	}

	var sharedOut bytes.Buffer
	reg := newMockRegistry()
	reg.Register("stream-prov", &perActionStreamMockProvider{
		name: "stream-prov",
		execFunc: func(ctx context.Context, input any) (*provider.Output, error) {
			in, _ := input.(map[string]any)
			label, _ := in["label"].(string)
			streams, ok := provider.IOStreamsFromContext(ctx)
			if !ok || streams == nil || streams.Out == nil {
				return nil, fmt.Errorf("missing IOStreams for %s", label)
			}
			// Verify InheritedExecutorConfig also carries the isolated per-action stream.
			inherited, hasInherited := InheritedExecutorConfigFromContext(ctx)
			if !hasInherited || inherited.IOStreams != streams {
				return nil, fmt.Errorf("InheritedExecutorConfig.IOStreams mismatch for %s", label)
			}
			for i := range 10 {
				_, _ = fmt.Fprintf(streams.Out, "%s-out-%d\n", label, i)
				_, _ = fmt.Fprintf(streams.ErrOut, "%s-err-%d\n", label, i)
			}
			return &provider.Output{
				Data:     map[string]any{"label": label},
				Streamed: true,
			}, nil
		},
	})

	wf := &Workflow{
		Actions: map[string]*Action{
			"alpha": {
				Provider: "stream-prov",
				Inputs:   map[string]*spec.ValueRef{"label": {Literal: "alpha"}},
			},
			"beta": {
				Provider: "stream-prov",
				Inputs:   map[string]*spec.ValueRef{"label": {Literal: "beta"}},
			},
			"gamma": {
				Provider: "stream-prov",
				Inputs:   map[string]*spec.ValueRef{"label": {Literal: "gamma"}},
			},
		},
	}

	exec := NewExecutor(
		WithRegistry(reg),
		WithIOStreams(&provider.IOStreams{Out: &sharedOut, ErrOut: &sharedOut}),
		WithPerActionStreams(func(actionName string) *provider.IOStreams {
			buf := getBuf(actionName)
			return &provider.IOStreams{Out: buf, ErrOut: buf}
		}),
	)

	res, err := exec.Execute(context.Background(), wf)
	require.NoError(t, err)
	require.Equal(t, ExecutionSucceeded, res.FinalStatus)

	// Shared terminal IOStreams must remain completely untouched.
	assert.Empty(t, sharedOut.String(), "shared IOStreams should not receive per-action isolated writes")

	for _, name := range []string{"alpha", "beta", "gamma"} {
		got := getBuf(name).String()
		assert.Contains(t, got, name+"-out-0")
		assert.Contains(t, got, name+"-err-9")
		for _, other := range []string{"alpha", "beta", "gamma"} {
			if other != name {
				assert.NotContains(t, got, other+"-out-", "action %s buffer should not contain %s output", name, other)
			}
		}
	}
}

func TestWithPerActionStreams_FallbackAndBufferedFlush(t *testing.T) {
	t.Parallel()

	var fallbackOut, isolatedOut bytes.Buffer
	reg := newMockRegistry()
	reg.Register("buffered-prov", &perActionStreamMockProvider{
		name: "buffered-prov",
		execFunc: func(_ context.Context, input any) (*provider.Output, error) {
			in, _ := input.(map[string]any)
			msg, _ := in["msg"].(string)
			// Return non-streamed stdout so flushBufferedActionOutput writes it
			// to the action's resolved IOStreams.
			return &provider.Output{
				Data:     map[string]any{"stdout": msg + "\n"},
				Streamed: false,
			}, nil
		},
	})

	wf := &Workflow{
		Actions: map[string]*Action{
			"isolated": {
				Provider: "buffered-prov",
				Inputs:   map[string]*spec.ValueRef{"msg": {Literal: "isolated-line"}},
			},
			"shared": {
				Provider: "buffered-prov",
				Inputs:   map[string]*spec.ValueRef{"msg": {Literal: "shared-line"}},
			},
		},
	}

	exec := NewExecutor(
		WithRegistry(reg),
		WithIOStreams(&provider.IOStreams{Out: &fallbackOut, ErrOut: io.Discard}),
		WithPerActionStreams(func(actionName string) *provider.IOStreams {
			if actionName == "isolated" {
				return &provider.IOStreams{Out: &isolatedOut, ErrOut: &isolatedOut}
			}
			return nil
		}),
	)

	res, err := exec.Execute(context.Background(), wf)
	require.NoError(t, err)
	require.Equal(t, ExecutionSucceeded, res.FinalStatus)

	assert.Equal(t, "isolated-line\n", isolatedOut.String())
	assert.Equal(t, "shared-line\n", fallbackOut.String())
}
