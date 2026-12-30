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
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/graphview"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowStreamProvider is a test provider that optionally delays, streams lines
// into provider.IOStreams, and returns structured output or an error.
type slowStreamProvider struct {
	name        string
	delay       time.Duration
	started     chan struct{}
	cancelled   chan struct{}
	fail        bool
	lines       []string
	trackSecret string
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
	if p.trackSecret != "" {
		if tr := redact.FromContext(ctx); tr != nil {
			tr.Track(p.trackSecret)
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
			kvx.WithSummaryFooter(kvxOpts.SummaryFooter),
			kvx.WithHelp(kvxOpts.HelpTitle, kvxOpts.HelpLines),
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

func TestShouldStreamLiveGraph(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		opts sharedResolverOptions
		want bool
	}{
		{
			name: "-o graph -i -> true",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: "graph"}},
			want: true,
		},
		{
			name: "-o GRAPH -i (case-insensitive) -> true",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: " GRAPH "}},
			want: true,
		},
		{
			name: "plain -i (empty output) -> false",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true}},
			want: false,
		},
		{
			name: "-i -o auto -> false",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: "auto"}},
			want: false,
		},
		{
			name: "-i -o table -> false",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: "table"}},
			want: false,
		},
		{
			name: "-i -o tree -> false",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: "tree"}},
			want: false,
		},
		{
			name: "-i -o json -> false",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: "json"}},
			want: false,
		},
		{
			name: "non-interactive -o graph -> false",
			opts: sharedResolverOptions{KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: false, Output: "graph"}},
			want: false,
		},
		{
			name: "-o graph -i with --quiet -> false",
			opts: sharedResolverOptions{
				KvxOutputFlags: cmdflags.KvxOutputFlags{Interactive: true, Output: "graph"},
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
			assert.Equal(t, tc.want, tc.opts.shouldStreamLiveGraph())
		})
	}
}

func TestInteractiveProgressSuppression(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		interactive    bool
		output         string
		quiet          bool
		wantSuppressed bool
	}{
		{name: "plain -i empty output allows inline progress", interactive: true, output: "", wantSuppressed: false},
		{name: "-i -o auto allows inline progress", interactive: true, output: "auto", wantSuppressed: false},
		{name: "-i -o table allows inline progress", interactive: true, output: "table", wantSuppressed: false},
		{name: "-i -o list allows inline progress", interactive: true, output: "list", wantSuppressed: false},
		{name: "-i -o card allows inline progress", interactive: true, output: "card", wantSuppressed: false},
		{name: "-i -o tree allows inline progress", interactive: true, output: "tree", wantSuppressed: false},
		{name: "-i -o graph suppresses inline progress", interactive: true, output: "graph", wantSuppressed: true},
		{name: "-i -o json suppresses inline progress", interactive: true, output: "json", wantSuppressed: true},
		{name: "-i -o yaml suppresses inline progress", interactive: true, output: "yaml", wantSuppressed: true},
		{name: "-i -o quiet suppresses inline progress", interactive: true, output: "quiet", wantSuppressed: true},
		{name: "-i --quiet suppresses inline progress", interactive: true, output: "auto", quiet: true, wantSuppressed: true},
		{name: "non-interactive default allows inline progress", interactive: false, output: "", wantSuppressed: false},
		{name: "non-interactive -o json suppresses inline progress", interactive: false, output: "json", wantSuppressed: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			shared := sharedResolverOptions{
				CliParams: &settings.Run{IsQuiet: tc.quiet},
				KvxOutputFlags: cmdflags.KvxOutputFlags{
					Interactive:    tc.interactive,
					Output:         tc.output,
					FormatExplicit: tc.output != "",
				},
			}
			assert.Equal(t, tc.wantSuppressed, shared.isProgressSuppressedForResolvers(), "resolvers")
			sol := &SolutionOptions{sharedResolverOptions: shared}
			assert.Equal(t, tc.wantSuppressed, sol.isProgressSuppressedForActions(), "actions")
			if tc.interactive {
				assert.False(t, sol.isHumanActionOutput(), "isHumanActionOutput must remain false for interactive runs")
			}
		})
	}
}

func TestRunSolution_PlainInteractive_InlineProgressThenPostRunKvx(t *testing.T) {
	// Not parallel: invokes upstream kvx tui.Run.

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plain-interactive-demo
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
		delay: 20 * time.Millisecond,
	}
	reg := newTestRegistryWithSlow(t, prov)

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	var sawFinalOutputs atomic.Bool
	var gotUpdatesNil bool
	var capturedData any
	headless := headlessLiveTUIRunner(t, nil, func(view string) bool {
		if strings.Contains(view, "outputs") && strings.Contains(view, "succeeded") {
			sawFinalOutputs.Store(true)
			return true
		}
		return false
	})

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
			liveTUIRunner: func(kvxOpts *kvx.OutputOptions, data any) error {
				gotUpdatesNil = kvxOpts.Updates == nil
				capturedData = data
				return headless(kvxOpts, data)
			},
		},
	}

	err := opts.Run(ctx)
	require.NoError(t, err)
	assert.True(t, gotUpdatesNil, "plain -i must open post-run kvx without a live Updates channel")
	assert.True(t, sawFinalOutputs.Load(), "expected post-run kvx TUI to render completed workflow outputs")
	assert.Empty(t, outBuf.String(), "raw stdout should stay clean for kvx")
	assert.Contains(t, errBuf.String(), "[ok] step1", "plain -i should render inline progress on stderr during execution")
	assert.Contains(t, errBuf.String(), "[ok] step2")

	finalMap, ok := capturedData.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "succeeded", finalMap["status"])
	outputsMap, ok := finalMap["outputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "hello-world", outputsMap["result"])
}

func TestRunSolution_PlainInteractive_ActionHardFailReturnsActionFailedWithoutTUI(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plain-fail-demo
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

	prov := &slowStreamProvider{name: "slow-stream", fail: true}
	reg := newTestRegistryWithSlow(t, prov)

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	tuiLaunched := false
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
			liveTUIRunner: func(_ *kvx.OutputOptions, _ any) error {
				tuiLaunched = true
				return nil
			},
		},
	}

	err := opts.Run(ctx)
	require.Error(t, err)
	assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(err))
	assert.False(t, tuiLaunched, "plain -i should not launch kvx TUI on action hard failure")
	assert.Contains(t, errBuf.String(), "boom from slow provider")
}

func TestRunSolution_LiveGraphInteractive_StreamsNodeTransitionsAndTerminalOutputs(t *testing.T) {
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
				require.NotNil(t, kvxOpts.Updates)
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

	// Final payload must be a succeeded graphview.View with captured output,
	// workflow outputs in Summary, and terminal __outputs node at Phase 3.
	finalView, ok := capturedPayloads[len(capturedPayloads)-1].(*graphview.View)
	require.True(t, ok)
	require.Len(t, finalView.Nodes, 3)
	assert.Equal(t, "succeeded", finalView.Nodes[0].Status)
	assert.Contains(t, finalView.Nodes[0].Output, "step log line 1")
	assert.Equal(t, "succeeded", finalView.Nodes[1].Status)
	term := finalView.Nodes[2]
	assert.Equal(t, "__outputs", term.ID)
	assert.Equal(t, "Outputs", term.Label)
	assert.Equal(t, "outputs", term.Kind)
	assert.Equal(t, 3, term.Phase)
	assert.Equal(t, "succeeded", term.Status)
	assert.Equal(t, []graphview.OutputItem{{Name: "status", Value: "built"}}, term.Outputs)

	require.NotNil(t, finalView.Summary)
	outputsMap, ok := finalView.Summary["outputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "built", outputsMap["status"])

	assert.Empty(t, outBuf.String())
	assert.Empty(t, errBuf.String())
}

func TestRunAction_PlainInteractive_EmbedderBinaryName(t *testing.T) {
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
	var gotUpdatesNil bool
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
			liveTUIRunner: func(kvxOpts *kvx.OutputOptions, data any) error {
				seenAppName = kvxOpts.AppName
				gotUpdatesNil = kvxOpts.Updates == nil
				finalPayload = data
				return nil
			},
		},
	}

	err := opts.Run(ctx)
	require.NoError(t, err)
	assert.Equal(t, "mycli run action", seenAppName)
	assert.True(t, gotUpdatesNil, "plain -i on run action must open post-run kvx without Updates")
	finalMap, ok := finalPayload.(map[string]any)
	require.True(t, ok, "expected final plain -i payload to be structured action result map")
	assert.Equal(t, "succeeded", finalMap["status"])
	assert.Contains(t, errBuf.String(), "[ok] hello", "plain -i on run action should emit inline progress on stderr")
}

func TestRunResolver_PlainAndGraphInteractive(t *testing.T) {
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

	t.Run("plain -i runs with inline progress then opens post-run kvx", func(t *testing.T) {
		t.Parallel()

		prov := &slowStreamProvider{
			name:  "slow-stream",
			delay: 20 * time.Millisecond,
			lines: []string{"sensitive-resolver-stream-must-be-suppressed"},
		}
		reg := newTestRegistryWithSlow(t, prov)

		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		var gotUpdatesNil bool
		var finalPayload any
		opts := &ResolverOptions{
			BinaryName: "scafctl",
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       ioStreams,
				CliParams:       cliParams,
				File:            solPath,
				Progress:        "plain",
				registry:        reg,
				ResolverTimeout: settings.DefaultResolverTimeout,
				PhaseTimeout:    settings.DefaultPhaseTimeout,
				KvxOutputFlags: cmdflags.KvxOutputFlags{
					Interactive: true,
					Output:      "auto",
				},
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, data any) error {
					gotUpdatesNil = kvxOpts.Updates == nil
					finalPayload = data
					return nil
				},
			},
		}

		require.NoError(t, opts.Run(ctx))
		assert.True(t, gotUpdatesNil)
		assert.Empty(t, outBuf.String())
		assert.Contains(t, errBuf.String(), "[ok] env", "plain -i resolver run should emit inline progress on stderr")
		assert.NotContains(t, errBuf.String(), "sensitive-resolver-stream-must-be-suppressed", "plain -i resolver run must suppress provider output streams")
		fm, ok := finalPayload.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, map[string]any{"success": true, "value": "staging"}, fm["env"])
		assert.Equal(t, "env=staging", fm["banner"])
	})

	t.Run("-o graph -i streams live DAG and appends terminal summary node", func(t *testing.T) {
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
		var resolverFooter string
		var resolverHelp []string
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
					Output:      "graph",
				},
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, initial any) error {
					require.NotNil(t, kvxOpts.Updates)
					resolverFooter = kvxOpts.SummaryFooter
					resolverHelp = kvxOpts.HelpLines
					initialPayload = initial
					for upd := range kvxOpts.Updates {
						finalPayload = upd
					}
					return nil
				},
			},
		}

		require.NoError(t, opts.Run(ctx))
		assert.Equal(t, graphview.LiveNavigationHint, resolverFooter)
		assert.Contains(t, resolverHelp, graphview.LiveNavigationHint)
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String(), "resolver provider streams must not leak to stderr during live -o graph -i")

		_, ok := initialPayload.(*graphview.View)
		require.True(t, ok)
		fv, ok := finalPayload.(*graphview.View)
		require.True(t, ok)
		require.Len(t, fv.Nodes, 3)
		assert.Equal(t, "succeeded", fv.Nodes[0].Status)
		assert.Equal(t, "succeeded", fv.Nodes[1].Status)
		assert.Equal(t, "__summary", fv.Nodes[2].ID)
		assert.Equal(t, "Resolvers Complete", fv.Nodes[2].Label)
		assert.Equal(t, "summary", fv.Nodes[2].Kind)
		assert.Equal(t, 3, fv.Nodes[2].Phase)
	})

	t.Run("-o graph -i phase timeout falls back to failure graph view", func(t *testing.T) {
		t.Parallel()

		prov := &slowStreamProvider{
			name:  "slow-stream",
			delay: 200 * time.Millisecond,
		}
		reg := newTestRegistryWithSlow(t, prov)

		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		var finalPayload any
		opts := &ResolverOptions{
			BinaryName: "scafctl",
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:       ioStreams,
				CliParams:       cliParams,
				File:            solPath,
				registry:        reg,
				ResolverTimeout: settings.DefaultResolverTimeout,
				PhaseTimeout:    time.Nanosecond,
				KvxOutputFlags: cmdflags.KvxOutputFlags{
					Interactive: true,
					Output:      "graph",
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

		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
		fv, ok := finalPayload.(*graphview.View)
		require.True(t, ok)
		assert.Equal(t, "failed", fv.Summary["status"], "phase timeout must render a failed graph view instead of Resolvers Complete")
		for _, n := range fv.Nodes {
			assert.NotEqual(t, "Resolvers Complete", n.Label)
		}
	})
}

func TestRunSolution_LiveGraphInteractive_EarlyExitCancelsWithInterrupted(t *testing.T) {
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

func TestRunResolver_LiveGraphInteractive_EarlyExitCancelsWithInterrupted(t *testing.T) {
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
				Output:      "graph",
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

func TestRunSolution_LiveGraphInteractive_ActionFailureReturnsActionFailedAfterTUIExit(t *testing.T) {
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
				Output:      "graph",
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
	fv, ok := finalPayload.(*graphview.View)
	require.True(t, ok)
	require.Len(t, fv.Nodes, 2)
	assert.Equal(t, "failed", fv.Nodes[0].Status)
	assert.Equal(t, "__summary", fv.Nodes[1].ID)
	assert.Equal(t, "Run Failed", fv.Nodes[1].Label)
	assert.Equal(t, "failed", fv.Nodes[1].Status)
	assert.Contains(t, errBuf.String(), "boom from slow provider")
}

func TestRunSolution_LiveGraphInteractive_ExpressionRedactionAndFailures(t *testing.T) {
	t.Parallel()

	t.Run("expression projection applied on final graph payload", func(t *testing.T) {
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
					Output:      "graph",
					Expression:  "_.summary.outputs.greeting",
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

	t.Run("invalid expression emits NewFailureGraphView and exits GeneralError", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bad-expr-demo
  version: 1.0.0
spec:
  workflow:
    actions:
      hello:
        provider: message
        inputs:
          message: "hi"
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
					Output:      "graph",
					Expression:  "invalid ===",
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
		fv, ok := finalPayload.(*graphview.View)
		require.True(t, ok, "failure fallback must be a *graphview.View")
		require.Len(t, fv.Nodes, 1)
		assert.Equal(t, "__error", fv.Nodes[0].ID)
		assert.Equal(t, "failed", fv.Nodes[0].Status)
	})

	t.Run("resolver failure surfaces failure graph view and returns GeneralError", func(t *testing.T) {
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
					Output:      "graph",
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
		fv, ok := finalPayload.(*graphview.View)
		require.True(t, ok)
		assert.Contains(t, fv.Title, "res-fail-live-demo")
		require.Len(t, fv.Nodes, 3)
		assert.Equal(t, "__resolvers", fv.Nodes[0].ID)
		assert.Equal(t, "failed", fv.Nodes[0].Status)
		require.Len(t, fv.Nodes[0].Resolvers, 1)
		assert.Equal(t, "broken", fv.Nodes[0].Resolvers[0].Name)
		assert.Equal(t, "failed", fv.Nodes[0].Resolvers[0].Status)
		assert.Equal(t, "hello", fv.Nodes[1].ID)
		assert.Equal(t, 2, fv.Nodes[1].Phase)
		assert.Equal(t, "skipped", fv.Nodes[1].Status)
		assert.Contains(t, fv.Nodes[1].Subtitle, "skipped (resolver failed)")
		assert.Equal(t, "__summary", fv.Nodes[2].ID)
		assert.Equal(t, 3, fv.Nodes[2].Phase)
		assert.Equal(t, "Resolvers Failed", fv.Nodes[2].Label)
		assert.Equal(t, "failed", fv.Nodes[2].Status)
	})

	t.Run("plain -i and -o graph -i both scrub sensitive resolver outputs", func(t *testing.T) {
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
      envelopeShaped:
        value:
          expr: '{"status": __actions.work.results.value, "actions": {}}'
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))
		prov := &slowStreamProvider{
			name:  "slow-stream",
			lines: []string{"captured line alpha", "leaked super-secret-value-12345"},
		}
		reg := newTestRegistryWithSlow(t, prov)

		// 1. Plain -i redacts sensitive resolver values in post-run kvx payload.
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
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, data any) error {
					assert.Nil(t, kvxOpts.Updates)
					plainFinal = data
					return nil
				},
			},
		}
		require.NoError(t, opts.Run(ctx))
		plainMap, ok := plainFinal.(map[string]any)
		require.True(t, ok)
		assert.NotContains(t, fmt.Sprintf("%v", plainMap), "super-secret-value-12345")

		// 2. -o graph -i redacts sensitive resolver values in Phase-1 Resolvers table, Summary["outputs"], and terminal __outputs node.
		var graphSnapshots []*graphview.View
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
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, initial any) error {
					if iv, ok := initial.(*graphview.View); ok {
						graphSnapshots = append(graphSnapshots, iv)
					}
					for upd := range kvxOpts.Updates {
						if uv, ok := upd.(*graphview.View); ok {
							graphSnapshots = append(graphSnapshots, uv)
						}
					}
					return nil
				},
			},
		}
		require.NoError(t, graphOpts.Run(ctx))
		require.NotEmpty(t, graphSnapshots)
		for idx, snap := range graphSnapshots {
			assert.NotContains(t, fmt.Sprintf("%+v", snap), "super-secret-value-12345", "snapshot %d must never expose raw sensitive value", idx)
		}
		fv := graphSnapshots[len(graphSnapshots)-1]
		outMap, ok := fv.Summary["outputs"].(map[string]any)
		require.True(t, ok)
		assert.NotContains(t, fmt.Sprintf("%v", outMap["echoed"]), "super-secret-value-12345")
		assert.NotContains(t, fmt.Sprintf("%v", outMap["envelopeShaped"]), "super-secret-value-12345")
		require.Len(t, fv.Nodes, 3)
		assert.Equal(t, "__resolvers", fv.Nodes[0].ID)
		assert.Equal(t, 1, fv.Nodes[0].Phase)
		require.Len(t, fv.Nodes[0].Resolvers, 1)
		assert.Equal(t, "apiSecret", fv.Nodes[0].Resolvers[0].Name)
		assert.Equal(t, redact.RedactedPlaceholder, fv.Nodes[0].Resolvers[0].Value)
		assert.Equal(t, "work", fv.Nodes[1].ID)
		assert.Equal(t, 2, fv.Nodes[1].Phase)
		assert.Equal(t, "__outputs", fv.Nodes[2].ID)
		assert.Equal(t, 3, fv.Nodes[2].Phase)
		require.Len(t, fv.Nodes[2].Outputs, 2)
		assert.NotContains(t, fmt.Sprintf("%v", fv.Nodes[2].Outputs[0].Value), "super-secret-value-12345")
		assert.NotContains(t, fmt.Sprintf("%v", fv.Nodes[2].Outputs[1].Value), "super-secret-value-12345")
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

		// Plain -i with ValidationError policy + ShowExecution + BinaryName fallback from CliParams.
		var seenAppName string
		var gotUpdatesNil bool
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
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, data any) error {
					seenAppName = kvxOpts.AppName
					gotUpdatesNil = kvxOpts.Updates == nil
					finalRes = data
					return nil
				},
			},
		}
		err = valOpts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
		assert.Equal(t, "mycli run resolver", seenAppName)
		assert.True(t, gotUpdatesNil)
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

func TestRunSolution_Interactive_ScrubsShortNumericSensitiveWorkflowOutput(t *testing.T) {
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
          value: "PIN: 42"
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
						if kvxOpts.Updates != nil {
							for upd := range kvxOpts.Updates {
								finalPayload = upd
							}
						}
						return nil
					},
				},
			}

			require.NoError(t, opts.Run(ctx))

			if outFmt == "graph" {
				fv, ok := finalPayload.(*graphview.View)
				require.True(t, ok)
				require.Len(t, fv.Nodes, 2)
				assert.NotContains(t, fv.Nodes[0].Output, "42")
				assert.Contains(t, fv.Nodes[0].Output, redact.RedactedPlaceholder)
				outputs, ok := fv.Summary["outputs"].(map[string]any)
				require.True(t, ok)
				assert.Equal(t, redact.RedactedPlaceholder, outputs["pin"])
				assert.Equal(t, "__outputs", fv.Nodes[1].ID)
				assert.Equal(t, []graphview.OutputItem{{Name: "pin", Value: redact.RedactedPlaceholder}}, fv.Nodes[1].Outputs)
			} else {
				fm, ok := finalPayload.(map[string]any)
				require.True(t, ok)
				outputs, ok := fm["outputs"].(map[string]any)
				require.True(t, ok)
				assert.Equal(t, redact.RedactedPlaceholder, outputs["pin"])
				actionsMap, ok := fm["actions"].(map[string]any)
				require.True(t, ok)
				emitMap, ok := actionsMap["emit"].(map[string]any)
				require.True(t, ok)
				assert.NotContains(t, fmt.Sprintf("%v", emitMap["results"]), "42")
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

func TestRunResolver_LiveGraphInteractive_DefersWarnValueSizeLogUntilPostTUI(t *testing.T) {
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
				Output:      "graph",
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

func TestRunSolution_LiveGraphInteractive_ContinuousResolversAndForEachWithoutFlip(t *testing.T) {
	// Not parallel: invokes upstream kvx tui.Run.

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: continuous-dag-demo
  version: 1.0.0
spec:
  resolvers:
    env:
      resolve:
        with:
          - provider: slow-stream
            inputs:
              value: staging
    targets:
      type: array
      resolve:
        with:
          - provider: cel
            inputs:
              expression: '["api-" + _.env.value, "web-" + _.env.value]'
  workflow:
    actions:
      preflight:
        provider: slow-stream
        inputs:
          value: ready
      deploy:
        dependsOn: [preflight]
        forEach:
          in:
            rslvr: targets
          item: svc
        provider: message
        inputs:
          message:
            expr: '"deployed " + __item'
    finally:
      cleanup:
        provider: message
        inputs:
          message: "cleaned"
    outputs:
      envUsed:
        value:
          expr: "_.env.value"
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	prov := &slowStreamProvider{
		name:  "slow-stream",
		delay: 25 * time.Millisecond,
	}
	reg := newTestRegistryWithSlow(t, prov)

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	var snapshots []*graphview.View
	var renderedFrames []string
	var framesMu sync.Mutex
	var updatesClosed atomic.Bool

	headless := headlessLiveTUIRunner(t, func(frame string) {
		framesMu.Lock()
		renderedFrames = append(renderedFrames, frame)
		framesMu.Unlock()
	}, func(frame string) bool {
		return updatesClosed.Load() && strings.Contains(frame, "✓ deploy[0]") && strings.Contains(frame, "✓ deploy[1]")
	})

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
				if iv, ok := initial.(*graphview.View); ok {
					snapshots = append(snapshots, iv)
				}
				intercepted := make(chan any, 16)
				origUpdates := kvxOpts.Updates
				go func() {
					defer func() {
						updatesClosed.Store(true)
						close(intercepted)
					}()
					for upd := range origUpdates {
						if uv, ok := upd.(*graphview.View); ok {
							framesMu.Lock()
							snapshots = append(snapshots, uv)
							framesMu.Unlock()
						}
						intercepted <- upd
					}
				}()
				kvxCopy := *kvxOpts
				kvxCopy.Updates = intercepted
				return headless(&kvxCopy, initial)
			},
		},
	}

	require.NoError(t, opts.Run(ctx))

	framesMu.Lock()
	defer framesMu.Unlock()

	require.GreaterOrEqual(t, len(snapshots), 3)

	// Frame 0 must already show Phase 1 Resolvers + Phases 2..4 actions/finally + Phase 5 pending Outputs.
	initSnap := snapshots[0]
	require.Len(t, initSnap.Nodes, 5)
	assert.Equal(t, "__resolvers", initSnap.Nodes[0].ID)
	assert.Equal(t, 1, initSnap.Nodes[0].Phase)
	assert.Equal(t, "Resolvers", initSnap.Nodes[0].Stage)
	assert.Equal(t, "preflight", initSnap.Nodes[1].ID)
	assert.Equal(t, 2, initSnap.Nodes[1].Phase)
	assert.Equal(t, "Action Phase 1", initSnap.Nodes[1].Stage)
	assert.Equal(t, "deploy", initSnap.Nodes[2].ID)
	assert.Equal(t, 3, initSnap.Nodes[2].Phase)
	assert.Equal(t, "Action Phase 2", initSnap.Nodes[2].Stage)
	assert.Equal(t, "cleanup", initSnap.Nodes[3].ID)
	assert.Equal(t, 4, initSnap.Nodes[3].Phase)
	assert.Equal(t, "Finally", initSnap.Nodes[3].Stage)
	assert.Equal(t, "__outputs", initSnap.Nodes[4].ID)
	assert.Equal(t, 5, initSnap.Nodes[4].Phase)
	assert.Equal(t, "Outputs", initSnap.Nodes[4].Stage)
	assert.Equal(t, "pending", initSnap.Nodes[4].Status)

	// Every intermediate snapshot before the final payload must preserve __resolvers in Phase 1
	// and never prematurely flash "(succeeded" before the final payload.
	for i, snap := range snapshots[:len(snapshots)-1] {
		require.NotEmpty(t, snap.Nodes, "snapshot %d must not be empty", i)
		assert.Equal(t, "__resolvers", snap.Nodes[0].ID, "snapshot %d must retain __resolvers at index 0", i)
		assert.Equal(t, 1, snap.Nodes[0].Phase, "snapshot %d must keep __resolvers at Phase 1", i)
	}

	finalSnap := snapshots[len(snapshots)-1]
	require.Len(t, finalSnap.Nodes, 6)
	assert.Equal(t, "__resolvers", finalSnap.Nodes[0].ID)
	assert.Equal(t, 1, finalSnap.Nodes[0].Phase)
	assert.Equal(t, "Resolvers", finalSnap.Nodes[0].Stage)
	assert.Equal(t, "succeeded", finalSnap.Nodes[0].Status)
	require.Len(t, finalSnap.Nodes[0].Resolvers, 2)
	assert.Equal(t, "preflight", finalSnap.Nodes[1].ID)
	assert.Equal(t, 2, finalSnap.Nodes[1].Phase)
	assert.Equal(t, "Action Phase 1", finalSnap.Nodes[1].Stage)
	assert.Equal(t, "deploy[0]", finalSnap.Nodes[2].ID)
	assert.Equal(t, 3, finalSnap.Nodes[2].Phase)
	assert.Equal(t, "Action Phase 2", finalSnap.Nodes[2].Stage)
	assert.Equal(t, "deploy[1]", finalSnap.Nodes[3].ID)
	assert.Equal(t, 3, finalSnap.Nodes[3].Phase)
	assert.Equal(t, "Action Phase 2", finalSnap.Nodes[3].Stage)
	assert.Equal(t, "cleanup", finalSnap.Nodes[4].ID)
	assert.Equal(t, 4, finalSnap.Nodes[4].Phase)
	assert.Equal(t, "Finally", finalSnap.Nodes[4].Stage)
	assert.Equal(t, "__outputs", finalSnap.Nodes[5].ID)
	assert.Equal(t, 5, finalSnap.Nodes[5].Phase)
	assert.Equal(t, "Outputs", finalSnap.Nodes[5].Stage)

	require.NotEmpty(t, renderedFrames)
	lastRendered := renderedFrames[len(renderedFrames)-1]
	assert.Contains(t, lastRendered, "Resolvers")
	assert.Contains(t, lastRendered, "Action Phase 1")
	assert.Contains(t, lastRendered, "Action Phase 2")
	for i, rf := range renderedFrames {
		assert.NotContains(t, rf, "pending · pending", "rendered TUI frame %d must not contain duplicate pending subtitle", i)
	}

	// Verify full-height TD and wide LR snapshots render all 5 stage headings cleanly.
	fullTD, snapErr := kvx.Snapshot(finalSnap,
		kvx.WithAppName("scafctl run solution"),
		kvx.WithDisplaySchemaJSON(graphview.SchemaJSON()),
		kvx.WithDimensions(120, 48),
		kvx.WithNoColor(true),
	)
	require.NoError(t, snapErr)
	for _, hdr := range []string{"Resolvers", "Action Phase 1", "Action Phase 2", "Finally", "Outputs"} {
		assert.Contains(t, fullTD, hdr)
	}

	wideLR, snapErr := kvx.Snapshot(finalSnap,
		kvx.WithAppName("scafctl run solution"),
		kvx.WithDisplaySchemaJSON(graphview.SchemaJSON()),
		kvx.WithDimensions(280, 28),
		kvx.WithNoColor(true),
	)
	require.NoError(t, snapErr)
	assert.Regexp(t, `Resolvers\s+->\s+Action Phase 1\s+->\s+Action Phase 2\s+->\s+Finally\s+->\s+Outputs`, wideLR)
}

func TestRunActionAndValidationWarn_LiveGraphInteractive(t *testing.T) {
	t.Parallel()

	t.Run("run action -o graph -i with resolvers preserves embedder AppName and Phase-1 Resolvers", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		solPath := filepath.Join(dir, "actions.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: embedder-graph-actions
  version: 1.0.0
spec:
  resolvers:
    targetEnv:
      resolve:
        with:
          - provider: static
            inputs:
              value: prod
  workflow:
    actions:
      hello:
        provider: message
        inputs:
          message:
            expr: '"hello " + _.targetEnv'
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))
		reg := newTestRegistryWithSlow(t, nil)

		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		var seenAppName string
		var finalView *graphview.View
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
					Output:      "graph",
				},
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, _ any) error {
					seenAppName = kvxOpts.AppName
					for upd := range kvxOpts.Updates {
						if v, ok := upd.(*graphview.View); ok {
							finalView = v
						}
					}
					return nil
				},
			},
		}

		require.NoError(t, opts.Run(ctx))
		assert.Equal(t, "mycli run action", seenAppName)
		require.NotNil(t, finalView)
		require.Len(t, finalView.Nodes, 3)
		assert.Equal(t, "__resolvers", finalView.Nodes[0].ID)
		assert.Equal(t, 1, finalView.Nodes[0].Phase)
		assert.Equal(t, "Resolvers", finalView.Nodes[0].Stage)
		assert.Equal(t, "hello", finalView.Nodes[1].ID)
		assert.Equal(t, 2, finalView.Nodes[1].Phase)
		assert.Equal(t, "Action Phase 1", finalView.Nodes[1].Stage)
		assert.Equal(t, "__summary", finalView.Nodes[2].ID)
		assert.Equal(t, 3, finalView.Nodes[2].Phase)
		assert.Equal(t, "Summary", finalView.Nodes[2].Stage)
	})

	t.Run("run solution -o graph -i with --on-validation-error=warn marks Resolvers warning without flashing failed", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: validation-warn-live
  version: 1.0.0
spec:
  resolvers:
    good:
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
    softInvalid:
      resolve:
        with:
          - provider: static
            inputs:
              value: draft
      validate:
        with:
          - provider: validation
            inputs:
              expression: '_.good == "never"'
              message: "soft cross-resolver warning"
  workflow:
    actions:
      step:
        provider: slow-stream
        inputs:
          value: done
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))
		prov := &slowStreamProvider{name: "slow-stream", delay: 15 * time.Millisecond}
		reg := newTestRegistryWithSlow(t, prov)

		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		var snapshots []*graphview.View
		opts := &SolutionOptions{
			BinaryName:    "scafctl",
			ActionTimeout: settings.DefaultActionTimeout,
			sharedResolverOptions: sharedResolverOptions{
				IOStreams:         ioStreams,
				CliParams:         cliParams,
				File:              solPath,
				registry:          reg,
				OnValidationError: "warn",
				ResolverTimeout:   settings.DefaultResolverTimeout,
				PhaseTimeout:      settings.DefaultPhaseTimeout,
				KvxOutputFlags: cmdflags.KvxOutputFlags{
					Interactive: true,
					Output:      "graph",
				},
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, initial any) error {
					if iv, ok := initial.(*graphview.View); ok {
						snapshots = append(snapshots, iv)
					}
					for upd := range kvxOpts.Updates {
						if uv, ok := upd.(*graphview.View); ok {
							snapshots = append(snapshots, uv)
						}
					}
					return nil
				},
			},
		}

		require.NoError(t, opts.Run(ctx))
		require.NotEmpty(t, snapshots)
		for idx, snap := range snapshots {
			assert.NotEqual(t, "failed", snap.Summary["status"], "snapshot %d must never flash failed under ValidationWarn", idx)
		}
		finalSnap := snapshots[len(snapshots)-1]
		assert.Equal(t, "succeeded", finalSnap.Summary["status"])
		require.Len(t, finalSnap.Nodes, 3)
		assert.Equal(t, "warning", finalSnap.Nodes[0].Status)
		assert.Contains(t, finalSnap.Nodes[0].Subtitle, "1 warning")
		assert.Equal(t, "Run Complete", finalSnap.Nodes[2].Label)
		assert.Equal(t, "succeeded", finalSnap.Nodes[2].Status)
		assert.Contains(t, errBuf.String(), "soft cross-resolver warning", "deferred validation warning flushes after TUI exit")
	})

	t.Run("executeWorkflowLiveInteractive shares redaction tracker root across ctx and actionCtx", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: shared-tracker-live
  version: 1.0.0
spec:
  resolvers:
    plainToken:
      resolve:
        with:
          - provider: static
            inputs:
              value: late-tracked-cred-888888
  workflow:
    actions:
      step:
        provider: track-cred
        inputs:
          value: ok
`
		require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))
		reg := newTestRegistryWithSlow(t, &slowStreamProvider{
			name:        "track-cred",
			trackSecret: "late-tracked-cred-888888",
		})

		sol := &solution.Solution{}
		require.NoError(t, sol.FromYAML([]byte(solYAML)))

		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}

		ctxTracker := redact.NewTracker()
		separateActTracker := redact.NewTracker()
		baseCtx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
		ctx := redact.WithTracker(baseCtx, ctxTracker)
		actionCtx := redact.WithTracker(baseCtx, separateActTracker)

		var finalView *graphview.View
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
				liveTUIRunner: func(kvxOpts *kvx.OutputOptions, _ any) error {
					for upd := range kvxOpts.Updates {
						if uv, ok := upd.(*graphview.View); ok {
							finalView = uv
						}
					}
					return nil
				},
			},
		}

		resolvers := sol.Spec.ResolversToSlice()
		require.NoError(t, opts.executeWorkflowLiveInteractive(ctx, actionCtx, workflowLiveExecInput{
			sol:              sol,
			reg:              reg,
			workflow:         sol.Spec.Workflow,
			resolvers:        resolvers,
			params:           map[string]any{},
			validationPolicy: settings.ValidationError,
			actionCfg: config.ActionConfigValues{
				DefaultTimeout: settings.DefaultActionTimeout,
			},
		}))
		require.NotNil(t, finalView)
		require.NotEmpty(t, finalView.Nodes)
		require.Len(t, finalView.Nodes[0].Resolvers, 1)
		assert.Equal(t, redact.RedactedPlaceholder, finalView.Nodes[0].Resolvers[0].Value)
	})
}

func TestRunSolution_LiveGraphInteractive_FastCompletionBannerAndHelpHints(t *testing.T) {
	solDir := t.TempDir()
	solPath := filepath.Join(solDir, "fast.yaml")
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: fast-live-demo
  version: 1.0.0
spec:
  workflow:
    actions:
      step1:
        provider: message
        inputs:
          message: quick
      step2:
        when: "false"
        provider: message
        inputs:
          message: skipped
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	reg := newTestRegistryWithSlow(t, nil)
	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(io.NopCloser(strings.NewReader("")), &outBuf, &errBuf, false)
	cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	var frames []string
	var framesMu sync.Mutex
	var gotSummaryFooter, gotHelpTitle string
	var gotHelpLines []string
	var finalView *graphview.View
	forwardDone := make(chan struct{})
	delegateRunner := headlessLiveTUIRunner(t,
		func(view string) {
			framesMu.Lock()
			frames = append(frames, view)
			framesMu.Unlock()
		},
		func(view string) bool {
			return strings.Contains(view, "Run Complete") && strings.Contains(view, graphview.LiveNavigationHint)
		},
	)

	opts := &SolutionOptions{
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
				Output:      "graph",
			},
			liveTUIRunner: func(kvxOpts *kvx.OutputOptions, initial any) error {
				gotSummaryFooter = kvxOpts.SummaryFooter
				gotHelpTitle = kvxOpts.HelpTitle
				gotHelpLines = kvxOpts.HelpLines
				intercepted := make(chan any, 16)
				origUpdates := kvxOpts.Updates
				go func() {
					defer close(forwardDone)
					defer close(intercepted)
					for upd := range origUpdates {
						if uv, ok := upd.(*graphview.View); ok {
							finalView = uv
						}
						intercepted <- upd
					}
				}()
				kvxCopy := *kvxOpts
				kvxCopy.Updates = intercepted
				err := delegateRunner(&kvxCopy, initial)
				<-forwardDone
				return err
			},
		},
	}

	require.NoError(t, opts.Run(ctx))
	assert.Equal(t, graphview.LiveNavigationHint, gotSummaryFooter)
	assert.Contains(t, gotHelpTitle, "mycli run solution")
	assert.Contains(t, gotHelpLines, graphview.LiveNavigationHint)
	require.NotNil(t, finalView)
	assert.Contains(t, finalView.Banner, "Completed in")
	assert.Contains(t, finalView.Banner, "1 succeeded, 1 skipped")
	framesMu.Lock()
	require.NotEmpty(t, frames)
	lastFrame := frames[len(frames)-1]
	framesMu.Unlock()
	assert.Contains(t, lastFrame, "Run Complete")
	assert.Contains(t, lastFrame, graphview.LiveNavigationHint)

	// Snapshot focused on the terminal Summary node displays the unclipped banner in Detail.
	termSnap, snapErr := kvx.Snapshot(finalView.Nodes[len(finalView.Nodes)-1],
		kvx.WithAppName("mycli run solution"),
		kvx.WithDisplaySchemaJSON(graphview.SchemaJSON()),
		kvx.WithDimensions(100, 24),
		kvx.WithNoColor(true),
	)
	require.NoError(t, snapErr)
	assert.Contains(t, termSnap, "Completed in")
	assert.Contains(t, termSnap, "1 succeeded, 1 skipped")
}
