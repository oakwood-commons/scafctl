// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	cmdflags "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/graphview"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowStreamProvider is a test provider that optionally delays, streams lines
// into provider.IOStreams, and returns structured output or an error.
type slowStreamProvider struct {
	name      string
	delay     time.Duration
	started   chan struct{}
	cancelled chan struct{}
	fail      bool
	lines     []string
}

func (p *slowStreamProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:        p.name,
		APIVersion:  "v1",
		Version:     semver.MustParse("1.0.0"),
		Description: "Test streaming provider",
		Capabilities: []provider.Capability{
			provider.CapabilityAction,
			provider.CapabilityFrom,
		},
		Schema: &jsonschema.Schema{
			Type:       "object",
			Properties: map[string]*jsonschema.Schema{"value": {Type: "string"}},
		},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"success": {Type: "boolean"},
					"value":   {Type: "string"},
				},
			},
			provider.CapabilityFrom: {
				Type:       "object",
				Properties: map[string]*jsonschema.Schema{"value": {Type: "string"}},
			},
		},
	}
}

func (p *slowStreamProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	if p.started != nil {
		select {
		case p.started <- struct{}{}:
		default:
		}
	}
	if streams, ok := provider.IOStreamsFromContext(ctx); ok && streams != nil && streams.Out != nil {
		for _, line := range p.lines {
			_, _ = fmt.Fprintln(streams.Out, line)
		}
	}
	if p.delay > 0 {
		timer := time.NewTimer(p.delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			if p.cancelled != nil {
				select {
				case p.cancelled <- struct{}{}:
				default:
				}
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	if p.fail {
		return nil, errors.New("boom from slow provider")
	}
	val := "ok"
	if m, ok := input.(map[string]any); ok {
		if s, ok := m["value"].(string); ok && s != "" {
			val = s
		}
	}
	return &provider.Output{
		Data:     map[string]any{"success": true, "value": val},
		Streamed: len(p.lines) > 0,
	}, nil
}

func newTestRegistryWithSlow(t *testing.T, prov *slowStreamProvider) *provider.Registry {
	t.Helper()
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	cloned := provider.NewRegistry()
	for _, p := range reg.ListProviders() {
		require.NoError(t, cloned.Register(p))
	}
	if prov != nil {
		require.NoError(t, cloned.Register(prov))
	}
	return cloned
}

// headlessLiveTUIRunner launches the real kvx interactive Bubble Tea model
// without a terminal, records every rendered frame until donePredicate matches
// (or timeout), and then sends "q" to exit cleanly.
func headlessLiveTUIRunner(
	t *testing.T,
	onFrame func(view string),
	donePredicate func(view string) bool,
) func(*kvx.OutputOptions, any) error {
	t.Helper()
	return func(kvxOpts *kvx.OutputOptions, initial any) error {
		pr, pw := io.Pipe()
		defer pr.Close()
		defer pw.Close()

		var quitSent atomic.Bool
		stopProbe := make(chan struct{})
		sendQuit := func() {
			if quitSent.CompareAndSwap(false, true) {
				close(stopProbe)
				go func() {
					_, _ = pw.Write([]byte("q"))
					_ = pw.Close()
				}()
			}
		}

		// Periodically send a harmless key ("k") so WithFilter inspects m.View()
		// after liveUpdateMsg is applied even once UpdatesChan closes.
		go func() {
			ticker := time.NewTicker(25 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopProbe:
					return
				case <-ticker.C:
					_, _ = pw.Write([]byte("k"))
				}
			}
		}()

		// Safety fallback so a test never hangs forever if predicate doesn't match.
		timer := time.AfterFunc(5*time.Second, sendQuit)
		defer timer.Stop()
		defer sendQuit()

		return kvx.View(initial,
			kvx.WithInteractive(true),
			kvx.WithNoColor(true),
			kvx.WithDimensions(120, 28),
			kvx.WithAppName(kvxOpts.AppName),
			kvx.WithDisplaySchemaJSON(kvxOpts.DisplaySchemaJSON),
			kvx.WithUpdates(kvxOpts.Updates),
			kvx.WithProgramOptions(
				tea.WithoutRenderer(),
				tea.WithInput(pr),
				tea.WithWindowSize(120, 28),
				tea.WithFilter(func(m tea.Model, msg tea.Msg) tea.Msg {
					view := m.View().Content
					if onFrame != nil {
						onFrame(view)
					}
					if donePredicate(view) {
						sendQuit()
					}
					return msg
				}),
			),
		)
	}
}

func TestShouldStreamLiveInteractive(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		opts sharedResolverOptions
		want bool
	}{
		{
			name: "plain -i defaults to auto -> live",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true}},
			want: true,
		},
		{
			name: "-o graph -i -> live",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: "graph"}},
			want: true,
		},
		{
			name: "non-interactive -> false",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: false, Output: "graph"}},
			want: false,
		},
		{
			name: "-i with --quiet -> false",
			opts: sharedResolverOptions{
				KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true},
				CliParams:      &settings.Run{IsQuiet: true},
			},
			want: false,
		},
		{
			name: "-i with -o quiet -> false",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: "quiet"}},
			want: false,
		},
		{
			name: "-i with -o test -> false",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: "test"}},
			want: false,
		},
		{
			name: "-i with -o text -> false",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: "text"}},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.opts.shouldStreamLiveInteractive())
		})
	}
}

func TestRunSolution_LivePlainInteractive_TransitionsToFinalOutputs(t *testing.T) {
	// Not parallel: invokes upstream kvx tui.Run which mutates unsynchronized
	// package-level state in kvx/internal/ui concurrently read by direct
	// tui.RenderSnapshot tests in this package.

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: live-plain-demo
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello-world
  workflow:
    actions:
      step1:
        provider: slow-stream
        inputs:
          value:
            rslvr: greeting
      step2:
        dependsOn: [step1]
        provider: message
        inputs:
          message: "all done"
    outputs:
      result:
        value:
          expr: "__actions.step1.results.value"
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	prov := &slowStreamProvider{
		name:  "slow-stream",
		delay: 40 * time.Millisecond,
		lines: []string{"building artifact...", "artifact ready"},
	}
	reg := newTestRegistryWithSlow(t, prov)

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	var sawFinalOutputs atomic.Bool
	opts := &SolutionOptions{
		BinaryName:    "scafctl",
		ActionTimeout: settings.DefaultActionTimeout,
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       ioStreams,
			CliParams:       cliParams,
			File:            solPath,
			registry:        reg,
			ResolverTimeout: settings.DefaultResolverTimeout,
			PhaseTimeout:    settings.DefaultPhaseTimeout,
			KvxOutputFlags: cmdflags.KvxOutputFlags{
				Interactive: true,
				Output:      "auto",
			},
			liveTUIRunner: headlessLiveTUIRunner(t, nil, func(view string) bool {
				if strings.Contains(view, "outputs") && strings.Contains(view, "succeeded") {
					sawFinalOutputs.Store(true)
					return true
				}
				return false
			}),
		},
	}

	err := opts.Run(ctx)
	require.NoError(t, err)
	assert.True(t, sawFinalOutputs.Load(), "expected plain -i TUI to transition in-place to final results containing workflow outputs")
	// Raw stdout/stderr must remain clean during live -i execution (alt-screen isolation).
	assert.Empty(t, outBuf.String(), "raw stdout should not be written during live -i execution")
	assert.Empty(t, errBuf.String(), "raw stderr/LiveRenderer should stay silent during live -i execution")
}

func TestRunSolution_LiveGraphInteractive_StreamsNodeTransitions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: live-graph-demo
  version: 1.0.0
spec:
  workflow:
    actions:
      build:
        provider: slow-stream
        inputs:
          value: built
      deploy:
        dependsOn: [build]
        provider: message
        inputs:
          message: "deployed"
    outputs:
      status:
        value:
          expr: "__actions.build.results.value"
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	prov := &slowStreamProvider{
		name:  "slow-stream",
		delay: 40 * time.Millisecond,
		lines: []string{"step log line 1"},
	}
	reg := newTestRegistryWithSlow(t, prov)

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	var capturedPayloads []any
	opts := &SolutionOptions{
		BinaryName:    "scafctl",
		ActionTimeout: settings.DefaultActionTimeout,
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       ioStreams,
			CliParams:       cliParams,
			File:            solPath,
			registry:        reg,
			ResolverTimeout: settings.DefaultResolverTimeout,
			PhaseTimeout:    settings.DefaultPhaseTimeout,
			KvxOutputFlags: cmdflags.KvxOutputFlags{
				Interactive: true,
				Output:      "graph",
			},
			liveTUIRunner: func(kvxOpts *kvx.OutputOptions, initial any) error {
				capturedPayloads = append(capturedPayloads, initial)
				for upd := range kvxOpts.Updates {
					capturedPayloads = append(capturedPayloads, upd)
				}
				return nil
			},
		},
	}

	err := opts.Run(ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(capturedPayloads), 2)

	// Initial payload must be a pending graphview.View.
	initView, ok := capturedPayloads[0].(*graphview.View)
	require.True(t, ok)
	require.Len(t, initView.Nodes, 2)
	assert.Equal(t, "pending", initView.Nodes[0].Status)

	// Verify every intermediate graph snapshot keeps build in Phase 1 and deploy in Phase 2
	// (0-based action.Executor phase indices must not collapse Phase 2 into Phase 1).
	for idx, p := range capturedPayloads {
		v, ok := p.(*graphview.View)
		require.True(t, ok, "payload %d must be *graphview.View", idx)
		for _, n := range v.Nodes {
			switch n.ID {
			case "build":
				assert.Equal(t, 1, n.Phase, "payload %d: build must stay in phase 1", idx)
			case "deploy":
				assert.Equal(t, 2, n.Phase, "payload %d: deploy must stay in phase 2", idx)
			}
		}
	}

	// Final payload must be a succeeded graphview.View with captured output and workflow outputs.
	finalView, ok := capturedPayloads[len(capturedPayloads)-1].(*graphview.View)
	require.True(t, ok)
	require.Len(t, finalView.Nodes, 2)
	assert.Equal(t, "succeeded", finalView.Nodes[0].Status)
	assert.Contains(t, finalView.Nodes[0].Output, "step log line 1")
	assert.Equal(t, "succeeded", finalView.Nodes[1].Status)
	require.NotNil(t, finalView.Summary)
	outputsMap, ok := finalView.Summary["outputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "built", outputsMap["status"])

	assert.Empty(t, outBuf.String())
	assert.Empty(t, errBuf.String())
}

func TestRunAction_LiveInteractive_EmbedderBinaryName(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "actions.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: embedder-actions
  version: 1.0.0
spec:
  workflow:
    actions:
      hello:
        provider: message
        inputs:
          message: "hi from mycli"
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	reg := newTestRegistryWithSlow(t, nil)
	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	var seenAppName string
	var finalPayload any
	opts := &ActionOptions{
		BinaryName:    "mycli",
		ActionTimeout: settings.DefaultActionTimeout,
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       ioStreams,
			CliParams:       cliParams,
			File:            solPath,
			registry:        reg,
			ResolverTimeout: settings.DefaultResolverTimeout,
			PhaseTimeout:    settings.DefaultPhaseTimeout,
			KvxOutputFlags: cmdflags.KvxOutputFlags{
				Interactive: true,
				Output:      "auto",
			},
			liveTUIRunner: func(kvxOpts *kvx.OutputOptions, initial any) error {
				seenAppName = kvxOpts.AppName
				_, isSteps := initial.([]graphview.LiveStep)
				assert.True(t, isSteps, "expected initial plain -i payload to be []graphview.LiveStep")
				for upd := range kvxOpts.Updates {
					finalPayload = upd
				}
				return nil
			},
		},
	}

	err := opts.Run(ctx)
	require.NoError(t, err)
	assert.Equal(t, "mycli run action", seenAppName)
	finalMap, ok := finalPayload.(map[string]any)
	require.True(t, ok, "expected final plain -i payload to transition to structured action result map")
	assert.Equal(t, "succeeded", finalMap["status"])
	assert.Empty(t, errBuf.String())
}

func TestRunResolver_LiveInteractive_PlainAndGraph(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: live-resolver-demo
  version: 1.0.0
spec:
  resolvers:
    env:
      resolve:
        with:
          - provider: slow-stream
            inputs:
              value: staging
    banner:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'env=' + _.env.value"
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	for _, outFmt := range []string{"auto", "graph"} {
		t.Run("format_"+outFmt, func(t *testing.T) {
			t.Parallel()

			prov := &slowStreamProvider{
				name:  "slow-stream",
				delay: 30 * time.Millisecond,
				lines: []string{"resolver stream noise that must be suppressed"},
			}
			reg := newTestRegistryWithSlow(t, prov)

			var outBuf, errBuf bytes.Buffer
			ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
			cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
			ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

			var initialPayload, finalPayload any
			opts := &ResolverOptions{
				BinaryName: "scafctl",
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:       ioStreams,
					CliParams:       cliParams,
					File:            solPath,
					registry:        reg,
					ResolverTimeout: settings.DefaultResolverTimeout,
					PhaseTimeout:    settings.DefaultPhaseTimeout,
					KvxOutputFlags: cmdflags.KvxOutputFlags{
						Interactive: true,
						Output:      outFmt,
					},
					liveTUIRunner: func(kvxOpts *kvx.OutputOptions, initial any) error {
						initialPayload = initial
						for upd := range kvxOpts.Updates {
							finalPayload = upd
						}
						return nil
					},
				},
			}

			err := opts.Run(ctx)
			require.NoError(t, err)
			assert.Empty(t, outBuf.String())
			assert.Empty(t, errBuf.String(), "resolver provider streams must not leak to stderr during live -i")

			if outFmt == "graph" {
				_, ok := initialPayload.(*graphview.View)
				require.True(t, ok)
				fv, ok := finalPayload.(*graphview.View)
				require.True(t, ok)
				require.Len(t, fv.Nodes, 2)
				assert.Equal(t, "succeeded", fv.Nodes[0].Status)
				assert.Equal(t, "succeeded", fv.Nodes[1].Status)
			} else {
				_, ok := initialPayload.([]graphview.LiveStep)
				require.True(t, ok)
				fm, ok := finalPayload.(map[string]any)
				require.True(t, ok)
				assert.Equal(t, map[string]any{"success": true, "value": "staging"}, fm["env"])
			}
		})
	}
}

func TestRunSolution_LiveInteractive_EarlyExitCancelsWithInterrupted(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cancel-demo
  version: 1.0.0
spec:
  workflow:
    actions:
      longStep:
        provider: slow-stream
        inputs:
          value: wait
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	prov := &slowStreamProvider{
		name:      "slow-stream",
		delay:     10 * time.Second,
		started:   make(chan struct{}, 1),
		cancelled: make(chan struct{}, 1),
	}
	reg := newTestRegistryWithSlow(t, prov)

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	opts := &SolutionOptions{
		BinaryName:    "scafctl",
		ActionTimeout: settings.DefaultActionTimeout,
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       ioStreams,
			CliParams:       cliParams,
			File:            solPath,
			registry:        reg,
			ResolverTimeout: settings.DefaultResolverTimeout,
			PhaseTimeout:    settings.DefaultPhaseTimeout,
			KvxOutputFlags: cmdflags.KvxOutputFlags{
				Interactive: true,
				Output:      "graph",
			},
			liveTUIRunner: func(_ *kvx.OutputOptions, _ any) error {
				// Wait until the action actually starts running, then simulate early 'q' exit.
				select {
				case <-prov.started:
				case <-time.After(3 * time.Second):
					return errors.New("timed out waiting for slow action to start")
				}
				return nil
			},
		},
	}

	err := opts.Run(ctx)
	require.Error(t, err)
	assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(err), "early TUI exit must return exitcode.Interrupted (130)")

	select {
	case <-prov.cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected running action context to be cancelled on early TUI exit")
	}
}

func TestRunResolver_LiveInteractive_EarlyExitCancelsWithInterrupted(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cancel-resolver-demo
  version: 1.0.0
spec:
  resolvers:
    slow:
      resolve:
        with:
          - provider: slow-stream
            inputs:
              value: wait
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	prov := &slowStreamProvider{
		name:      "slow-stream",
		delay:     10 * time.Second,
		started:   make(chan struct{}, 1),
		cancelled: make(chan struct{}, 1),
	}
	reg := newTestRegistryWithSlow(t, prov)

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	opts := &ResolverOptions{
		BinaryName: "scafctl",
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       ioStreams,
			CliParams:       cliParams,
			File:            solPath,
			registry:        reg,
			ResolverTimeout: settings.DefaultResolverTimeout,
			PhaseTimeout:    settings.DefaultPhaseTimeout,
			KvxOutputFlags: cmdflags.KvxOutputFlags{
				Interactive: true,
				Output:      "auto",
			},
			liveTUIRunner: func(_ *kvx.OutputOptions, _ any) error {
				select {
				case <-prov.started:
				case <-time.After(3 * time.Second):
					return errors.New("timed out waiting for slow resolver to start")
				}
				return nil
			},
		},
	}

	err := opts.Run(ctx)
	require.Error(t, err)
	assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(err))

	select {
	case <-prov.cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected running resolver context to be cancelled on early TUI exit")
	}
}

func TestRunSolution_LiveInteractive_ActionFailureReturnsActionFailedAfterTUIExit(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: fail-demo
  version: 1.0.0
spec:
  workflow:
    actions:
      failing:
        provider: slow-stream
        inputs:
          value: fail
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	prov := &slowStreamProvider{
		name: "slow-stream",
		fail: true,
	}
	reg := newTestRegistryWithSlow(t, prov)

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	var finalPayload any
	opts := &SolutionOptions{
		BinaryName:    "scafctl",
		ActionTimeout: settings.DefaultActionTimeout,
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       ioStreams,
			CliParams:       cliParams,
			File:            solPath,
			registry:        reg,
			ResolverTimeout: settings.DefaultResolverTimeout,
			PhaseTimeout:    settings.DefaultPhaseTimeout,
			KvxOutputFlags: cmdflags.KvxOutputFlags{
				Interactive: true,
				Output:      "auto",
			},
			liveTUIRunner: func(kvxOpts *kvx.OutputOptions, _ any) error {
				for upd := range kvxOpts.Updates {
					finalPayload = upd
				}
				return nil
			},
		},
	}

	err := opts.Run(ctx)
	require.Error(t, err)
	assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(err))
	fm, ok := finalPayload.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "failed", fm["status"])
	assert.Contains(t, errBuf.String(), "boom from slow provider")
}

func TestRunSolution_LiveInteractive_ExpressionProjectionAndResolverFailure(t *testing.T) {
	t.Parallel()

	t.Run("expression projection applied on final payload", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: expr-live-demo
  version: 1.0.0
spec:
  workflow:
    actions:
      hello:
        provider: message
        inputs:
          message: "hi"
    outputs:
      greeting:
        value: "world"
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))
		reg := newTestRegistryWithSlow(t, nil)
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		var finalPayload any
		opts := &SolutionOptions{
			BinaryName:    "scafctl",
			ActionTimeout: settings.DefaultActionTimeout,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       ioStreams,
				CliParams:       cliParams,
				File:            solPath,
				registry:        reg,
				ResolverTimeout: settings.DefaultResolverTimeout,
				PhaseTimeout:    settings.DefaultPhaseTimeout,
				KvxOutputFlags: cmdflags.KvxOutputFlags{
					Interactive: true,
					Output:      "auto",
					Expression:  "_.outputs.greeting",
				},
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, _ any) error {
					for upd := range kvxOpts.Updates {
						finalPayload = upd
					}
					return nil
				},
			},
		}

		require.NoError(t, opts.Run(ctx))
		assert.Equal(t, "world", finalPayload)
	})

	t.Run("resolver failure surfaces failure envelope and returns GeneralError", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: res-fail-live-demo
  version: 1.0.0
spec:
  resolvers:
    broken:
      resolve:
        with:
          - provider: slow-stream
            inputs:
              value: fail
  workflow:
    actions:
      hello:
        provider: message
        inputs:
          message: "hi"
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))
		prov := &slowStreamProvider{name: "slow-stream", fail: true}
		reg := newTestRegistryWithSlow(t, prov)

		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		var finalPayload any
		opts := &SolutionOptions{
			BinaryName:    "scafctl",
			ActionTimeout: settings.DefaultActionTimeout,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       ioStreams,
				CliParams:       cliParams,
				File:            solPath,
				registry:        reg,
				ResolverTimeout: settings.DefaultResolverTimeout,
				PhaseTimeout:    settings.DefaultPhaseTimeout,
				KvxOutputFlags: cmdflags.KvxOutputFlags{
					Interactive: true,
					Output:      "auto",
				},
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, _ any) error {
					for upd := range kvxOpts.Updates {
						finalPayload = upd
					}
					return nil
				},
			},
		}

		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
		fm, ok := finalPayload.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "failed", fm["status"])
	})

	t.Run("plain -i preserves captured stream output and graph -i scrubs sensitive resolver outputs", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: redact-live-demo
  version: 1.0.0
spec:
  resolvers:
    apiSecret:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: "super-secret-value-12345"
  workflow:
    actions:
      work:
        provider: slow-stream
        inputs:
          value:
            rslvr: apiSecret
    outputs:
      echoed:
        value:
          expr: "__actions.work.results.value"
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))
		prov := &slowStreamProvider{
			name:  "slow-stream",
			lines: []string{"captured line alpha", "leaked super-secret-value-12345"},
		}
		reg := newTestRegistryWithSlow(t, prov)

		// 1. Plain -i preserves captured output on action entry and redacts sensitive value.
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		var plainFinal any
		opts := &SolutionOptions{
			BinaryName:    "scafctl",
			ActionTimeout: settings.DefaultActionTimeout,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       ioStreams,
				CliParams:       cliParams,
				File:            solPath,
				registry:        reg,
				ResolverTimeout: settings.DefaultResolverTimeout,
				PhaseTimeout:    settings.DefaultPhaseTimeout,
				KvxOutputFlags:  cmdflags.KvxOutputFlags{Interactive: true, Output: "auto"},
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, _ any) error {
					for upd := range kvxOpts.Updates {
						plainFinal = upd
					}
					return nil
				},
			},
		}
		require.NoError(t, opts.Run(ctx))
		plainMap, ok := plainFinal.(map[string]any)
		require.True(t, ok)
		actionsMap, ok := plainMap["actions"].(map[string]any)
		require.True(t, ok)
		workMap, ok := actionsMap["work"].(map[string]any)
		require.True(t, ok)
		captured, _ := workMap["output"].(string)
		assert.Contains(t, captured, "captured line alpha")
		assert.NotContains(t, captured, "super-secret-value-12345")

		// 2. -o graph -i redacts sensitive resolver values echoed into workflow outputs.
		var graphFinal any
		graphOpts := &SolutionOptions{
			BinaryName:    "scafctl",
			ActionTimeout: settings.DefaultActionTimeout,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       ioStreams,
				CliParams:       cliParams,
				File:            solPath,
				registry:        reg,
				ResolverTimeout: settings.DefaultResolverTimeout,
				PhaseTimeout:    settings.DefaultPhaseTimeout,
				KvxOutputFlags:  cmdflags.KvxOutputFlags{Interactive: true, Output: "graph"},
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, _ any) error {
					for upd := range kvxOpts.Updates {
						graphFinal = upd
					}
					return nil
				},
			},
		}
		require.NoError(t, graphOpts.Run(ctx))
		fv, ok := graphFinal.(*graphview.View)
		require.True(t, ok)
		outMap, ok := fv.Summary["outputs"].(map[string]any)
		require.True(t, ok)
		assert.NotContains(t, fmt.Sprintf("%v", outMap["echoed"]), "super-secret-value-12345")
	})

	t.Run("run resolver -i show-execution, validation error, invalid where, and binary fallback", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-edge-demo
  version: 1.0.0
spec:
  resolvers:
    good:
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
    bad:
      resolve:
        with:
          - provider: static
            inputs:
              value: invalid
      validate:
        with:
          - provider: validation
            inputs:
              expression: "false"
              message: "must fail"
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))
		reg := newTestRegistryWithSlow(t, nil)

		// Invalid --where in -o graph -i fails fast before launching TUI.
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
		invalidWhereOpts := &ResolverOptions{
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       ioStreams,
				CliParams:       cliParams,
				File:            solPath,
				registry:        reg,
				ResolverTimeout: settings.DefaultResolverTimeout,
				PhaseTimeout:    settings.DefaultPhaseTimeout,
				KvxOutputFlags: cmdflags.KvxOutputFlags{
					Interactive: true,
					Output:      "graph",
					Where:       "not valid cel ===",
				},
				liveTUIRunner: func(_ *kvx.OutputOptions, _ any) error {
					t.Fatal("TUI should not launch when --where is invalid")
					return nil
				},
			},
		}
		err := invalidWhereOpts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

		// ValidationError policy + ShowExecution + BinaryName fallback from CliParams.
		var seenAppName string
		var finalRes any
		valOpts := &ResolverOptions{
			ShowExecution: true,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:         ioStreams,
				CliParams:         cliParams,
				File:              solPath,
				registry:          reg,
				OnValidationError: "error",
				ResolverTimeout:   settings.DefaultResolverTimeout,
				PhaseTimeout:      settings.DefaultPhaseTimeout,
				KvxOutputFlags:    cmdflags.KvxOutputFlags{Interactive: true, Output: "auto"},
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, _ any) error {
					seenAppName = kvxOpts.AppName
					for upd := range kvxOpts.Updates {
						finalRes = upd
					}
					return nil
				},
			},
		}
		err = valOpts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
		assert.Equal(t, "mycli run resolver", seenAppName)
		resMap, ok := finalRes.(map[string]any)
		require.True(t, ok)
		assert.Contains(t, resMap, "__execution")
	})
}

func TestRunCommands_InteractiveNonTTYGuard(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: non-tty-demo
  version: 1.0.0
spec:
  resolvers:
    x:
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
  workflow:
    actions:
      a:
        provider: message
        inputs:
          message: hello
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	for _, format := range []string{"auto", "graph"} {
		t.Run("solution_"+format, func(t *testing.T) {
			t.Parallel()
			var outBuf, errBuf bytes.Buffer
			ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
			cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
			ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

			opts := &SolutionOptions{
				BinaryName: "scafctl",
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:      ioStreams,
					CliParams:      cliParams,
					File:           solPath,
					KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: format},
				},
			}
			err := opts.Run(ctx)
			require.Error(t, err)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
			assert.Contains(t, err.Error(), "interactive mode requires a terminal")
		})

		t.Run("action_"+format, func(t *testing.T) {
			t.Parallel()
			var outBuf, errBuf bytes.Buffer
			ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
			cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
			ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

			opts := &ActionOptions{
				BinaryName: "scafctl",
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:      ioStreams,
					CliParams:      cliParams,
					File:           solPath,
					KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: format},
				},
			}
			err := opts.Run(ctx)
			require.Error(t, err)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
			assert.Contains(t, err.Error(), "interactive mode requires a terminal")
		})

		t.Run("resolver_"+format, func(t *testing.T) {
			t.Parallel()
			var outBuf, errBuf bytes.Buffer
			ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
			cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
			ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

			opts := &ResolverOptions{
				BinaryName: "scafctl",
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:      ioStreams,
					CliParams:      cliParams,
					File:           solPath,
					KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: format},
				},
			}
			err := opts.Run(ctx)
			require.Error(t, err)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
			assert.Contains(t, err.Error(), "interactive mode requires a terminal")
		})
	}
}

func TestRunSolution_LiveInteractive_ScrubsShortNumericSensitiveWorkflowOutput(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: pin-redact-demo
  version: 1.0.0
spec:
  workflow:
    actions:
      emit:
        provider: slow-stream
        inputs:
          value: done
    outputs:
      pin:
        value: 42
        sensitive: true
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	for _, outFmt := range []string{"auto", "graph"} {
		t.Run(outFmt, func(t *testing.T) {
			t.Parallel()

			prov := &slowStreamProvider{
				name:  "slow-stream",
				lines: []string{"PIN: 42"},
			}
			reg := newTestRegistryWithSlow(t, prov)

			var outBuf, errBuf bytes.Buffer
			ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
			cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
			ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

			var finalPayload any
			opts := &SolutionOptions{
				BinaryName:    "scafctl",
				ActionTimeout: settings.DefaultActionTimeout,
				sharedResolverOptions: sharedResolverOptions{
					IOStreams:       ioStreams,
					CliParams:       cliParams,
					File:            solPath,
					registry:        reg,
					ResolverTimeout: settings.DefaultResolverTimeout,
					PhaseTimeout:    settings.DefaultPhaseTimeout,
					KvxOutputFlags: cmdflags.KvxOutputFlags{
						Interactive: true,
						Output:      outFmt,
					},
					liveTUIRunner: func(kvxOpts *kvx.OutputOptions, initial any) error {
						finalPayload = initial
						for upd := range kvxOpts.Updates {
							finalPayload = upd
						}
						return nil
					},
				},
			}

			require.NoError(t, opts.Run(ctx))

			if outFmt == "graph" {
				fv, ok := finalPayload.(*graphview.View)
				require.True(t, ok)
				require.Len(t, fv.Nodes, 1)
				assert.NotContains(t, fv.Nodes[0].Output, "42")
				assert.Contains(t, fv.Nodes[0].Output, redact.RedactedPlaceholder)
				outputs, ok := fv.Summary["outputs"].(map[string]any)
				require.True(t, ok)
				assert.Equal(t, redact.RedactedPlaceholder, outputs["pin"])
			} else {
				fm, ok := finalPayload.(map[string]any)
				require.True(t, ok)
				actionsMap, ok := fm["actions"].(map[string]any)
				require.True(t, ok)
				emitMap, ok := actionsMap["emit"].(map[string]any)
				require.True(t, ok)
				captured, _ := emitMap["output"].(string)
				assert.NotContains(t, captured, "42")
				assert.Contains(t, captured, redact.RedactedPlaceholder)
				outputs, ok := fm["outputs"].(map[string]any)
				require.True(t, ok)
				assert.Equal(t, redact.RedactedPlaceholder, outputs["pin"])
			}
		})
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestRunResolver_LiveInteractive_DefersWarnValueSizeLogUntilPostTUI(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: warn-size-demo
  version: 1.0.0
spec:
  resolvers:
    largeVal:
      resolve:
        with:
          - provider: static
            inputs:
              value: "this value is larger than four bytes"
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	var logBuf syncBuffer
	slogger := logr.FromSlogHandler(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	ctx := logger.WithLogger(context.Background(), &slogger)
	ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

	var logsDuringTUI string
	var logLenAtTUIStart int
	opts := &ResolverOptions{
		BinaryName: "scafctl",
		sharedResolverOptions: sharedResolverOptions{
			IOStreams:       ioStreams,
			CliParams:       cliParams,
			File:            solPath,
			ResolverTimeout: settings.DefaultResolverTimeout,
			PhaseTimeout:    settings.DefaultPhaseTimeout,
			WarnValueSize:   4,
			KvxOutputFlags: cmdflags.KvxOutputFlags{
				Interactive: true,
				Output:      "auto",
			},
			liveTUIRunner: func(kvxOpts *kvx.OutputOptions, _ any) error {
				logLenAtTUIStart = len(logBuf.String())
				for range kvxOpts.Updates {
				}
				logsDuringTUI = logBuf.String()[logLenAtTUIStart:]
				return nil
			},
		},
	}

	require.NoError(t, opts.Run(ctx))
	assert.Empty(t, logsDuringTUI, "warn-value-size logs must not write to the terminal while TUI is active")
	assert.Contains(t, logBuf.String()[logLenAtTUIStart:], "resolver value exceeds recommended size", "deferred warn-value-size log should flush after TUI exits")
}
