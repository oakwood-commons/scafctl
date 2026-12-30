// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type safeSyncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeSyncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeSyncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type chunkedStreamProvider struct{}

func (p *chunkedStreamProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "chunk-stream",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Description:  "Test provider that emits half-lines separated by a pause",
		Capabilities: []provider.Capability{provider.CapabilityAction},
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"prefix":  {Type: "string"},
				"partial": {Type: "string"},
			},
		},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"success": {Type: "boolean"},
				},
			},
		},
	}
}

func (p *chunkedStreamProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	in, _ := input.(map[string]any)
	prefix, _ := in["prefix"].(string)
	partial, _ := in["partial"].(string)
	streams, ok := provider.IOStreamsFromContext(ctx)
	if !ok || streams == nil || streams.Out == nil {
		return nil, fmt.Errorf("missing IOStreams")
	}
	for i := range 5 {
		_, _ = fmt.Fprintf(streams.Out, "%s-halfA-", prefix)
		time.Sleep(2 * time.Millisecond)
		_, _ = fmt.Fprintf(streams.Out, "halfB-%d\n", i)
	}
	if partial != "" {
		_, _ = io.WriteString(streams.Out, partial)
	}
	return &provider.Output{Data: map[string]any{"success": true}, Streamed: true}, nil
}

func TestWrapPerActionLineBuffers_SiblingAndForEachIsolation(t *testing.T) {
	t.Parallel()

	var sharedOut safeSyncBuf
	actionStreams := &provider.IOStreams{
		Out:    &sharedOut,
		ErrOut: &sharedOut,
	}
	perActionOpt, flushAll := wrapPerActionLineBuffers(actionStreams)
	defer func() {
		_ = flushAll()
	}()

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&chunkedStreamProvider{}))

	forEachExpr := celexp.Expression(`["w0", "w1", "w2"]`)
	itemExpr := celexp.Expression("__item")

	wf := &action.Workflow{
		Actions: map[string]*action.Action{
			"alpha": {
				Provider: "chunk-stream",
				Inputs:   map[string]*spec.ValueRef{"prefix": {Literal: "alpha"}},
			},
			"beta": {
				Provider: "chunk-stream",
				Inputs:   map[string]*spec.ValueRef{"prefix": {Literal: "beta"}},
			},
			"worker": {
				Provider: "chunk-stream",
				ForEach: &spec.ForEachClause{
					In:          &spec.ValueRef{Expr: &forEachExpr},
					Concurrency: 3,
				},
				Inputs: map[string]*spec.ValueRef{
					"prefix": {Expr: &itemExpr},
				},
			},
		},
	}

	exec := action.NewExecutor(
		action.WithRegistry(reg),
		action.WithIOStreams(actionStreams),
		perActionOpt,
	)

	res, err := exec.Execute(context.Background(), wf)
	require.NoError(t, flushAll())
	require.NoError(t, err)
	assert.Equal(t, action.ExecutionSucceeded, res.FinalStatus)

	lines := strings.Split(strings.TrimSuffix(sharedOut.String(), "\n"), "\n")
	assert.Len(t, lines, 25)
	for _, line := range lines {
		assert.Regexp(t, `^(alpha|beta|w0|w1|w2)-halfA-halfB-[0-4]$`, line, "interleaved sub-line output: %q", line)
	}
}

func TestWrapPerActionLineBuffers_FlushesPartialOnCompletion(t *testing.T) {
	t.Parallel()

	var sharedOut safeSyncBuf
	actionStreams := &provider.IOStreams{
		Out:    &sharedOut,
		ErrOut: &sharedOut,
	}
	perActionOpt, flushAll := wrapPerActionLineBuffers(actionStreams)

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&chunkedStreamProvider{}))

	wf := &action.Workflow{
		Actions: map[string]*action.Action{
			"tail": {
				Provider: "chunk-stream",
				Inputs: map[string]*spec.ValueRef{
					"prefix":  {Literal: "tail"},
					"partial": {Literal: "trailing-no-nl"},
				},
			},
		},
	}

	exec := action.NewExecutor(
		action.WithRegistry(reg),
		action.WithIOStreams(actionStreams),
		perActionOpt,
	)

	_, err := exec.Execute(context.Background(), wf)
	require.NoError(t, err)
	assert.Contains(t, sharedOut.String(), "trailing-no-nl")
	require.NoError(t, flushAll())
}
