// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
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

func TestNewPerActionLineBufferedStreams_NilAndFailureTimeoutFlush(t *testing.T) {
	t.Parallel()

	optNil, flushNil := NewPerActionLineBufferedStreams(nil)
	assert.Nil(t, optNil)
	require.NoError(t, flushNil())

	var shared bytes.Buffer
	reg := newMockRegistry()
	reg.Register("partial-outcome-prov", &perActionStreamMockProvider{
		name: "partial-outcome-prov",
		execFunc: func(ctx context.Context, input any) (*provider.Output, error) {
			in, _ := input.(map[string]any)
			mode, _ := in["msg"].(string)
			streams, ok := provider.IOStreamsFromContext(ctx)
			require.True(t, ok)
			switch mode {
			case "fail":
				_, _ = io.WriteString(streams.Out, "partial-before-fail;")
				return nil, errors.New("intentional boom")
			case "timeout":
				_, _ = io.WriteString(streams.Out, "partial-before-timeout;")
				<-ctx.Done()
				return nil, ctx.Err()
			default:
				return &provider.Output{Data: map[string]any{"success": true}}, nil
			}
		},
	})

	perOpt, flushAll := NewPerActionLineBufferedStreams(&provider.IOStreams{Out: &shared, ErrOut: &shared})
	defer func() {
		_ = flushAll()
	}()

	wfFail := &Workflow{
		Actions: map[string]*Action{
			"broken": {
				Provider: "partial-outcome-prov",
				Inputs:   map[string]*spec.ValueRef{"msg": {Literal: "fail"}},
			},
		},
	}
	execFail := NewExecutor(WithRegistry(reg), perOpt)
	_, err := execFail.Execute(context.Background(), wfFail)
	require.Error(t, err)
	assert.Contains(t, shared.String(), "partial-before-fail;")

	shared.Reset()
	wfTimeout := &Workflow{
		Actions: map[string]*Action{
			"hang": {
				Provider: "partial-outcome-prov",
				Inputs:   map[string]*spec.ValueRef{"msg": {Literal: "timeout"}},
			},
		},
	}
	execTimeout := NewExecutor(WithRegistry(reg), perOpt, WithDefaultTimeout(20*time.Millisecond))
	_, err = execTimeout.Execute(context.Background(), wfTimeout)
	require.Error(t, err)
	assert.Contains(t, shared.String(), "partial-before-timeout;")
	require.NoError(t, flushAll())
}

type failingFlushWriter struct {
	err error
}

func (f *failingFlushWriter) Write([]byte) (int, error) {
	return 0, f.err
}

type flushTestProgress struct {
	NoOpProgressCallback
	completed []string
	failed    []string
}

func (p *flushTestProgress) OnActionComplete(name string, _ any) {
	p.completed = append(p.completed, name)
}

func (p *flushTestProgress) OnActionFailed(name string, _ error) {
	p.failed = append(p.failed, name)
}

func TestNewPerActionLineBufferedStreams_FlushFailureFailsActionAndSkipsFingerprint(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "input.txt"), []byte("hello"), 0o600))

	reg := newMockRegistry()
	reg.Register("partial-prov", &perActionStreamMockProvider{
		name: "partial-prov",
		execFunc: func(ctx context.Context, _ any) (*provider.Output, error) {
			streams, ok := provider.IOStreamsFromContext(ctx)
			require.True(t, ok)
			// Write without newline so the write buffers until action flush.
			_, err := io.WriteString(streams.Out, "unterminated-tail")
			require.NoError(t, err)
			return &provider.Output{
				Data:     map[string]any{"ok": true},
				Streamed: true,
			}, nil
		},
	})

	stateData := state.NewData()
	fpChecker := fingerprint.NewChecker(stateData)
	cb := &flushTestProgress{}
	perOpt, flushAll := NewPerActionLineBufferedStreams(&provider.IOStreams{
		Out:    &failingFlushWriter{err: io.ErrClosedPipe},
		ErrOut: io.Discard,
	})

	wf := &Workflow{
		Actions: map[string]*Action{
			"emit": {
				Provider: "partial-prov",
				Sources:  []string{"input.txt"},
			},
		},
	}

	exec := NewExecutor(
		WithRegistry(reg),
		perOpt,
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithProgressCallback(cb),
	)

	res, err := exec.Execute(context.Background(), wf)
	require.Error(t, err)
	assert.ErrorIs(t, err, io.ErrClosedPipe)
	assert.Equal(t, ExecutionFailed, res.FinalStatus)
	assert.Contains(t, res.FailedActions, "emit")
	assert.Equal(t, []string{"emit"}, cb.failed)
	assert.Empty(t, cb.completed)
	assert.Empty(t, stateData.Fingerprints, "failed flush must not record action fingerprint")

	// FlushAll cleanup also surfaces any remaining buffered flush error.
	flushErr := flushAll()
	assert.ErrorIs(t, flushErr, io.ErrClosedPipe)
}

func TestNewPerActionLineBufferedStreams_SharedStreamInterceptorOutErrSeparation(t *testing.T) {
	t.Parallel()

	var dst bytes.Buffer
	renderer := output.NewLiveRenderer(&dst, output.WithProgressMode(output.ProgressModePlain))
	renderer.Start()
	defer renderer.Stop()

	reg := newMockRegistry()
	reg.Register("stream-choice", &perActionStreamMockProvider{
		name: "stream-choice",
		execFunc: func(ctx context.Context, input any) (*provider.Output, error) {
			in, _ := input.(map[string]any)
			msg, _ := in["msg"].(string)
			useErr, _ := in["label"].(string)
			streams, ok := provider.IOStreamsFromContext(ctx)
			require.True(t, ok)
			if useErr == "err" {
				_, err := io.WriteString(streams.ErrOut, msg)
				require.NoError(t, err)
			} else {
				_, err := io.WriteString(streams.Out, msg)
				require.NoError(t, err)
			}
			return &provider.Output{Data: map[string]any{"ok": true}, Streamed: true}, nil
		},
	})

	perOpt, flushAll := NewPerActionLineBufferedStreams(&provider.IOStreams{
		Out:    renderer.WrapWriter(&dst),
		ErrOut: renderer.WrapWriter(&dst),
	})

	wf := &Workflow{
		Actions: map[string]*Action{
			"alpha": {
				Provider: "stream-choice",
				Inputs: map[string]*spec.ValueRef{
					"msg":   {Literal: "alpha-tail"},
					"label": {Literal: "out"},
				},
			},
			"beta": {
				Provider:  "stream-choice",
				DependsOn: []string{"alpha"},
				Inputs: map[string]*spec.ValueRef{
					"msg":   {Literal: "beta-line\n"},
					"label": {Literal: "err"},
				},
			},
		},
	}

	exec := NewExecutor(WithRegistry(reg), perOpt)
	res, err := exec.Execute(context.Background(), wf)
	require.NoError(t, err)
	require.Equal(t, ExecutionSucceeded, res.FinalStatus)
	require.NoError(t, flushAll())

	assert.Equal(t, "alpha-tail\nbeta-line\n", dst.String())
}
