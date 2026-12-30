// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package graphview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLineRingBuffer_BoundedEvictionAndFormatting(t *testing.T) {
	t.Parallel()

	var writeCallbacks atomic.Int32
	buf := NewLineRingBuffer(
		5,
		WithRingBufferMaxLineBytes(24),
		WithRingBufferOnWrite(func() { writeCallbacks.Add(1) }),
		WithRingBufferRedact(func(s string) string {
			return strings.ReplaceAll(s, "TOPSECRET", "[REDACTED]")
		}),
	)

	// Write 8 lines: only lines 4..8 should remain.
	for i := 1; i <= 8; i++ {
		_, err := fmt.Fprintf(buf, "line-%d\r\n", i)
		require.NoError(t, err)
	}
	assert.True(t, buf.Truncated())
	assert.Equal(t, 5, buf.LineCount())
	assert.Equal(t, []string{"line-4", "line-5", "line-6", "line-7", "line-8"}, buf.Lines())
	assert.Equal(t, "line-7\nline-8", buf.Tail(2))
	assert.Equal(t, "line-8", buf.LastNonEmptyLine())
	assert.Equal(t, int32(8), writeCallbacks.Load())

	// Standalone '\r' resets in-place; ANSI/CSI escapes are stripped; redaction scrubs secrets; long line is capped on valid UTF-8 boundary.
	_, err := buf.Write([]byte("progress 10%\r\x1b[32mprogress 100%\x1b[0m TOPSECRET\n"))
	require.NoError(t, err)
	assert.Contains(t, buf.LastNonEmptyLine(), "progress 100%")
	assert.NotContains(t, buf.String(), "TOPSECRET")
	assert.NotContains(t, buf.String(), "\x1b[")

	// Multi-byte UTF-8 rune right at maxLineBytes boundary must stay valid UTF-8.
	utf8Buf := NewLineRingBuffer(4, WithRingBufferMaxLineBytes(5))
	_, err = utf8Buf.Write([]byte("abcd\u2603tail\n")) // 4 ASCII bytes + 3-byte snowman rune
	require.NoError(t, err)
	assert.Equal(t, "abcd...", utf8Buf.LastNonEmptyLine())

	// Partial line without trailing newline is preserved.
	_, err = buf.Write([]byte("partial-tail"))
	require.NoError(t, err)
	assert.Equal(t, "partial-tail", buf.LastNonEmptyLine())
}

func TestLineRingBuffer_ConcurrentWritesRace(t *testing.T) {
	t.Parallel()

	buf := NewLineRingBuffer(DefaultOutputBufferLines)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 100 {
				_, _ = fmt.Fprintf(buf, "worker-%d line-%d\n", id, i)
				_ = buf.Tail(5)
				_ = buf.LastNonEmptyLine()
			}
		}(g)
	}
	wg.Wait()

	assert.Equal(t, DefaultOutputBufferLines, buf.LineCount())
	assert.True(t, buf.Truncated())
}

func TestNewFailureGraphView(t *testing.T) {
	t.Parallel()

	v := NewFailureGraphView("deploy-app", "first error line\nsecond detail line")
	require.NotNil(t, v)
	assert.Equal(t, "deploy-app (failed)", v.Title)
	require.Len(t, v.Nodes, 1)
	assert.Equal(t, "__error", v.Nodes[0].ID)
	assert.Equal(t, "Error", v.Nodes[0].Label)
	assert.Equal(t, "summary", v.Nodes[0].Kind)
	assert.Equal(t, 1, v.Nodes[0].Phase)
	assert.Equal(t, "failed", v.Nodes[0].Status)
	assert.Equal(t, "first error line", v.Nodes[0].Subtitle)
	assert.Equal(t, "first error line\nsecond detail line", v.Nodes[0].Error)
	assert.Equal(t, "failed", v.Summary["status"])

	fallback := NewFailureGraphView("   ", "boom")
	assert.Equal(t, "Execution Failed (failed)", fallback.Title)
}

func TestLiveActionAdapter_CoalescingUnderBursts(t *testing.T) {
	t.Parallel()

	g := &action.Graph{
		Actions: map[string]*action.ExpandedAction{
			"build": {
				Action:  &action.Action{Name: "build", Provider: "exec"},
				Section: "actions",
			},
		},
		ExecutionOrder: [][]string{{"build"}},
	}

	adapter := NewLiveActionAdapter(g, LiveOptions{
		Title:        "burst-test",
		TickInterval: -1,
	})
	defer adapter.Close()

	// Flood 500 updates WITHOUT reading from Updates() — must never block.
	done := make(chan struct{})
	go func() {
		defer close(done)
		adapter.OnPhaseStart(0, []string{"build"})
		adapter.OnActionStart("build", "building")
		for i := range 500 {
			adapter.OnForEachProgress("build", i+1, 500)
		}
		adapter.OnActionComplete("build", nil)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("burst updates blocked producer instead of coalescing")
	}

	// Single latest snapshot should be buffered and reflect the completed state.
	raw, ok := <-adapter.Updates()
	require.True(t, ok)
	view, ok := raw.(*View)
	require.True(t, ok)
	require.Len(t, view.Nodes, 1)
	assert.Equal(t, "succeeded", view.Nodes[0].Status)
}

func TestLiveActionAdapter_GraphLifecycleWithStreamsAndTerminalOutputs(t *testing.T) {
	t.Parallel()

	g := &action.Graph{
		Actions: map[string]*action.ExpandedAction{
			"build": {
				Action:  &action.Action{Name: "build", Provider: "exec"},
				Section: "actions",
			},
			"deploy": {
				Action:       &action.Action{Name: "deploy", Provider: "exec"},
				Section:      "actions",
				Dependencies: []string{"build"},
			},
			"cleanup": {
				Action:  &action.Action{Name: "cleanup", Provider: "message"},
				Section: "finally",
			},
		},
		ExecutionOrder: [][]string{{"build"}, {"deploy"}},
		FinallyOrder:   [][]string{{"cleanup"}},
	}

	adapter := NewLiveActionAdapter(g, LiveOptions{
		Title:                 "deploy-app",
		TickInterval:          20 * time.Millisecond,
		StreamPublishInterval: -1,
		RedactString: func(s string) string {
			return strings.ReplaceAll(s, "SECRET_TOKEN", redact.RedactedPlaceholder)
		},
		RedactValue: func(v any) any {
			if s, ok := v.(string); ok {
				return strings.ReplaceAll(s, "RESOLVER_SECRET", redact.RedactedPlaceholder)
			}
			return v
		},
	})
	defer adapter.Close()

	adapter.Start()
	adapter.OnPhaseStart(0, []string{"build"})
	adapter.OnActionStart("build", "Build container")

	// Stream stdout/stderr into per-action ring buffer.
	streams := adapter.StreamFactory()("build")
	_, err := fmt.Fprintln(streams.Out, "compiling binary with SECRET_TOKEN")
	require.NoError(t, err)
	_, err = fmt.Fprintln(streams.ErrOut, "warning: cache miss")
	require.NoError(t, err)

	time.Sleep(30 * time.Millisecond)
	adapter.OnActionComplete("build", nil)

	adapter.OnPhaseStart(1, []string{"deploy"})
	adapter.OnActionStart("deploy", "Deploy service")
	adapter.OnRetryAttempt("deploy", 1, 3, errors.New("transient"))
	adapter.OnActionFailed("deploy", errors.New("failed with SECRET_TOKEN"))

	adapter.OnFinallyStart()
	adapter.OnPhaseStart(0, []string{"cleanup"})
	adapter.OnActionSkipped("cleanup", "condition")
	adapter.OnFinallyComplete()

	snap := adapter.Snapshot()
	view, ok := snap.(*View)
	require.True(t, ok)
	require.Len(t, view.Nodes, 3)
	assert.Equal(t, 1, view.Nodes[0].Phase)
	assert.Equal(t, "Action Phase 1", view.Nodes[0].Stage)
	assert.Equal(t, "succeeded", view.Nodes[0].Status)
	assert.Contains(t, view.Nodes[0].Output, "compiling binary with "+redact.RedactedPlaceholder)
	assert.NotContains(t, view.Nodes[0].Output, "SECRET_TOKEN")
	assert.Equal(t, 2, view.Nodes[1].Phase)
	assert.Equal(t, "Action Phase 2", view.Nodes[1].Stage)
	assert.Equal(t, "failed", view.Nodes[1].Status)
	assert.NotContains(t, view.Nodes[1].Error, "SECRET_TOKEN")
	assert.Equal(t, "skipped", view.Nodes[2].Status)
	assert.Equal(t, 3, view.Nodes[2].Phase)
	assert.Equal(t, "Finally", view.Nodes[2].Stage)

	// FinalGraphView enriches with captured outputs, redacted workflow outputs,
	// and appends the terminal __outputs node at maxPhase + 1.
	now := time.Now()
	t0 := now.Add(-200 * time.Millisecond)
	finalRes := &action.ExecutionResult{
		Graph:       g,
		FinalStatus: action.ExecutionFailed,
		StartTime:   t0,
		EndTime:     now,
		Actions: map[string]*action.ActionResult{
			"build":  {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
			"deploy": {Status: action.StatusFailed, Provider: "exec", Error: "failed with SECRET_TOKEN", StartTime: &t0, EndTime: &now},
		},
		Outputs: map[string]action.OutputResult{
			"url":    {Value: "https://example.invalid"},
			"secret": {Value: "super-secret", Sensitive: true},
			"echoed": {Value: "token=RESOLVER_SECRET"},
		},
	}
	finalGraph, err := adapter.FinalGraphView(finalRes)
	require.NoError(t, err)
	require.NotNil(t, finalGraph.Summary)
	outputsMap, ok := finalGraph.Summary["outputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "https://example.invalid", outputsMap["url"])
	assert.Equal(t, redact.RedactedPlaceholder, outputsMap["secret"])
	assert.Equal(t, "token="+redact.RedactedPlaceholder, outputsMap["echoed"])
	assert.Contains(t, finalGraph.Nodes[0].Output, "compiling binary")

	require.Len(t, finalGraph.Nodes, 4)
	term := finalGraph.Nodes[3]
	assert.Equal(t, "__outputs", term.ID)
	assert.Equal(t, "Outputs", term.Label)
	assert.Equal(t, "outputs", term.Kind)
	assert.Equal(t, 4, term.Phase)
	assert.Equal(t, "Outputs", term.Stage)
	assert.Nil(t, term.DependsOn)
	assert.Equal(t, "failed", term.Status)
	assert.Contains(t, term.Subtitle, "3 outputs")
	assert.Contains(t, term.Subtitle, "1 failed")
	assert.Equal(t, []OutputItem{
		{Name: "echoed", Value: "token=" + redact.RedactedPlaceholder},
		{Name: "secret", Value: redact.RedactedPlaceholder},
		{Name: "url", Value: "https://example.invalid"},
	}, term.Outputs)

	adapter.Finish(finalGraph)
	var drained any
	for v := range adapter.Updates() {
		drained = v
	}
	assert.Same(t, finalGraph, drained)
}

func TestLiveActionAdapter_FinalGraphView_SummaryStatusesCollisionAndWhere(t *testing.T) {
	t.Parallel()

	t.Run("no outputs appends __summary for succeeded, failed, and partial-success", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name        string
			finalStatus action.ExecutionStatus
			actionStat  action.ActionStatus
			wantLabel   string
			wantStatus  string
			wantSubPart string
		}{
			{
				name:        "succeeded",
				finalStatus: action.ExecutionSucceeded,
				actionStat:  action.StatusSucceeded,
				wantLabel:   "Run Complete",
				wantStatus:  "succeeded",
				wantSubPart: "1/1 succeeded",
			},
			{
				name:        "failed",
				finalStatus: action.ExecutionFailed,
				actionStat:  action.StatusFailed,
				wantLabel:   "Run Failed",
				wantStatus:  "failed",
				wantSubPart: "1 failed",
			},
			{
				name:        "partial-success maps to warning",
				finalStatus: action.ExecutionPartialSuccess,
				actionStat:  action.StatusFailed,
				wantLabel:   "Partial Success",
				wantStatus:  "warning",
				wantSubPart: "1 failed",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				g := &action.Graph{
					Actions: map[string]*action.ExpandedAction{
						"step": {Action: &action.Action{Name: "step", Provider: "exec"}, Section: "actions"},
					},
					ExecutionOrder: [][]string{{"step"}},
				}
				adapter := NewLiveActionAdapter(g, LiveOptions{Title: "sum-demo", TickInterval: -1})
				defer adapter.Close()

				now := time.Now()
				t0 := now.Add(-50 * time.Millisecond)
				fv, err := adapter.FinalGraphView(&action.ExecutionResult{
					Graph:       g,
					FinalStatus: tc.finalStatus,
					StartTime:   t0,
					EndTime:     now,
					Actions: map[string]*action.ActionResult{
						"step": {Status: tc.actionStat, StartTime: &t0, EndTime: &now},
					},
				})
				require.NoError(t, err)
				require.Len(t, fv.Nodes, 2)
				term := fv.Nodes[1]
				assert.Equal(t, "__summary", term.ID)
				assert.Equal(t, "summary", term.Kind)
				assert.Equal(t, "Summary", term.Stage)
				assert.Equal(t, tc.wantLabel, term.Label)
				assert.Equal(t, tc.wantStatus, term.Status)
				assert.Equal(t, 2, term.Phase)
				assert.Nil(t, term.DependsOn)
				assert.Contains(t, term.Subtitle, tc.wantSubPart)
			})
		}
	})

	t.Run("collision-safe terminal node IDs when action uses reserved name", func(t *testing.T) {
		t.Parallel()
		g := &action.Graph{
			Actions: map[string]*action.ExpandedAction{
				"__outputs": {Action: &action.Action{Name: "__outputs", Provider: "exec"}, Section: "actions"},
				"__summary": {Action: &action.Action{Name: "__summary", Provider: "exec"}, Section: "actions"},
			},
			ExecutionOrder: [][]string{{"__outputs", "__summary"}},
		}
		adapter := NewLiveActionAdapter(g, LiveOptions{Title: "collision-demo", TickInterval: -1})
		defer adapter.Close()

		now := time.Now()
		t0 := now.Add(-20 * time.Millisecond)

		fvOutputs, err := adapter.FinalGraphView(&action.ExecutionResult{
			Graph:       g,
			FinalStatus: action.ExecutionSucceeded,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"__outputs": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"__summary": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
			},
			Outputs: map[string]action.OutputResult{
				"k": {Value: "v"},
			},
		})
		require.NoError(t, err)
		require.Len(t, fvOutputs.Nodes, 3)
		assert.Equal(t, "__outputs_2", fvOutputs.Nodes[2].ID)
		assert.Equal(t, 2, fvOutputs.Nodes[2].Phase)
		assert.Contains(t, fvOutputs.Nodes[2].Subtitle, "1 output")

		fvSummary, err := adapter.FinalGraphView(&action.ExecutionResult{
			Graph:       g,
			FinalStatus: action.ExecutionSucceeded,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"__outputs": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"__summary": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
			},
		})
		require.NoError(t, err)
		require.Len(t, fvSummary.Nodes, 3)
		assert.Equal(t, "__summary_2", fvSummary.Nodes[2].ID)
	})

	t.Run("terminal node appended before Where filter", func(t *testing.T) {
		t.Parallel()
		g := &action.Graph{
			Actions: map[string]*action.ExpandedAction{
				"build": {Action: &action.Action{Name: "build", Provider: "exec"}, Section: "actions"},
			},
			ExecutionOrder: [][]string{{"build"}},
		}
		now := time.Now()
		t0 := now.Add(-15 * time.Millisecond)
		res := &action.ExecutionResult{
			Graph:       g,
			FinalStatus: action.ExecutionSucceeded,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"build": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
			},
			Outputs: map[string]action.OutputResult{"url": {Value: "https://example.invalid"}},
		}

		onlyOutputs := NewLiveActionAdapter(g, LiveOptions{Title: "where-out", Where: `_.kind == "outputs"`, TickInterval: -1})
		defer onlyOutputs.Close()
		fv1, err := onlyOutputs.FinalGraphView(res)
		require.NoError(t, err)
		require.Len(t, fv1.Nodes, 1)
		assert.Equal(t, "__outputs", fv1.Nodes[0].ID)

		onlyBuild := NewLiveActionAdapter(g, LiveOptions{Title: "where-build", Where: `_.id == "build"`, TickInterval: -1})
		defer onlyBuild.Close()
		fv2, err := onlyBuild.FinalGraphView(res)
		require.NoError(t, err)
		require.Len(t, fv2.Nodes, 1)
		assert.Equal(t, "build", fv2.Nodes[0].ID)
	})
}

func TestLiveResolverAdapter_TransitionsAndFinalView(t *testing.T) {
	t.Parallel()

	g := &resolver.Graph{
		Nodes: []*resolver.GraphNode{
			{Name: "env", Phase: 1, Type: resolver.TypeString},
			{
				Name:         "url",
				Phase:        2,
				Type:         resolver.TypeString,
				Dependencies: []resolver.GraphDependency{{Resolver: "env"}},
			},
		},
	}

	adapter := NewLiveResolverAdapter(g, LiveOptions{
		Title:        "demo-resolvers",
		TickInterval: -1,
	})
	defer adapter.Close()

	initView, ok := adapter.InitialSnapshot().(*View)
	require.True(t, ok)
	require.Len(t, initView.Nodes, 2)
	assert.Empty(t, initView.Nodes[0].Stage, "LiveResolverAdapter must leave Stage empty to preserve Phase N headers")
	assert.Equal(t, "pending", initView.Nodes[0].Status)
	assert.Equal(t, "string", initView.Nodes[0].Subtitle, "pending resolver subtitle carries type instead of duplicating pending")

	adapter.OnPhaseStart(1, []string{"env"})
	midView := adapter.Snapshot().(*View)
	assert.Equal(t, "running", midView.Nodes[0].Status)
	assert.Equal(t, "pending", midView.Nodes[1].Status)

	adapter.OnResolverComplete("env", 15*time.Millisecond)
	adapter.OnPhaseStart(2, []string{"url"})
	adapter.OnResolverSkipped("url")

	doneView := adapter.Snapshot().(*View)
	assert.Equal(t, "succeeded", doneView.Nodes[0].Status)
	assert.Equal(t, "skipped", doneView.Nodes[1].Status)

	rctx := resolver.NewContext()
	rctx.SetResult("env", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, Value: "dev"})
	rctx.SetResult("url", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSkipped})

	fv, err := adapter.FinalGraphView(rctx, map[string]any{"env": "dev"}, ExecutionOptions{})
	require.NoError(t, err)
	require.Len(t, fv.Nodes, 3)
	term := fv.Nodes[2]
	assert.Equal(t, "__summary", term.ID)
	assert.Equal(t, "summary", term.Kind)
	assert.Empty(t, term.Stage)
	assert.Equal(t, "Resolvers Complete", term.Label)
	assert.Equal(t, 3, term.Phase)
	assert.Equal(t, "succeeded", term.Status)
	assert.Contains(t, term.Subtitle, "1/2 succeeded")
	assert.Contains(t, fv.Banner, "Completed in")
	assert.Contains(t, fv.Banner, "1 succeeded, 1 skipped")
	assert.Equal(t, fv.Banner, fv.Summary["banner"])
	assert.Equal(t, fv.Banner, term.RunStatus)

	adapter.Finish(fv)
	var last any
	for msg := range adapter.Updates() {
		last = msg
	}
	assert.Same(t, fv, last)
}

func TestLiveGraphView_TransitionsAndOutputsInKvx(t *testing.T) {
	// Not parallel: invokes upstream kvx tui.Run.
	widths := []struct {
		name   string
		width  int
		height int
	}{
		{name: "wide_120x28", width: 120, height: 28},
		{name: "narrow_70x24", width: 70, height: 24},
	}

	for _, dims := range widths {
		t.Run(dims.name, func(t *testing.T) {
			g := &action.Graph{
				Actions: map[string]*action.ExpandedAction{
					"build": {
						Action:  &action.Action{Name: "build", Provider: "exec"},
						Section: "actions",
					},
					"deploy": {
						Action:       &action.Action{Name: "deploy", Provider: "exec"},
						Section:      "actions",
						Dependencies: []string{"build"},
					},
				},
				ExecutionOrder: [][]string{{"build"}, {"deploy"}},
			}
			adapter := NewLiveActionAdapter(g, LiveOptions{
				Title:        "graph-transition-demo",
				TickInterval: -1,
			})

			// Snapshot of initial pending graph renders both actions.
			snapOut, err := kvx.Snapshot(adapter.InitialSnapshot(),
				kvx.WithAppName("scafctl run solution"),
				kvx.WithDisplaySchemaJSON(SchemaJSON()),
				kvx.WithDimensions(dims.width, dims.height),
				kvx.WithNoColor(true),
			)
			require.NoError(t, err)
			assert.Contains(t, snapOut, "build")
			assert.Contains(t, snapOut, "deploy")

			// Headless Bubble Tea run verifying live graph updates -> final graph
			// containing the terminal Outputs node and clean immediate quit via 'q'.
			pr, pw := io.Pipe()
			defer pr.Close()
			defer pw.Close()

			var sawOutputsCard atomic.Bool
			var sawOutputsDetail atomic.Bool
			var navigatedToOutputs atomic.Bool
			var lastViewMu sync.Mutex
			var lastView string
			var quitOnce sync.Once
			stopProbe := make(chan struct{})
			sendQuit := func() {
				quitOnce.Do(func() {
					close(stopProbe)
					go func() {
						_, _ = pw.Write([]byte("q"))
						_ = pw.Close()
					}()
				})
			}
			safetyTimer := time.AfterFunc(5*time.Second, sendQuit)
			defer safetyTimer.Stop()

			go func() {
				ticker := time.NewTicker(25 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-stopProbe:
						return
					case <-ticker.C:
						if sawOutputsCard.Load() && navigatedToOutputs.CompareAndSwap(false, true) {
							// Navigate from Phase 1 -> Phase 3 (Outputs): Right advances phases in
							// kvx graph view; wide split-preview updates detail inline while narrow
							// layout opens detail on Enter.
							if dims.width >= 100 {
								_, _ = pw.Write([]byte("\x1b[C\x1b[C"))
							} else {
								_, _ = pw.Write([]byte("\x1b[C\x1b[C\r"))
							}
							continue
						}
						// Harmless key to trigger filter inspection after live update arrives.
						_, _ = pw.Write([]byte("k"))
					}
				}
			}()

			go func() {
				time.Sleep(30 * time.Millisecond)
				adapter.OnPhaseStart(0, []string{"build"})
				adapter.OnActionStart("build", "Building")
				time.Sleep(30 * time.Millisecond)
				adapter.OnActionComplete("build", nil)
				adapter.OnPhaseStart(1, []string{"deploy"})
				adapter.OnActionStart("deploy", "Deploying")
				time.Sleep(20 * time.Millisecond)
				adapter.OnActionComplete("deploy", nil)

				now := time.Now()
				t0 := now.Add(-80 * time.Millisecond)
				fv, fvErr := adapter.FinalGraphView(&action.ExecutionResult{
					Graph:       g,
					FinalStatus: action.ExecutionSucceeded,
					StartTime:   t0,
					EndTime:     now,
					Actions: map[string]*action.ActionResult{
						"build":  {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
						"deploy": {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
					},
					Outputs: map[string]action.OutputResult{
						"endpoint": {Value: "https://service.local"},
					},
				})
				if fvErr == nil {
					adapter.Finish(fv)
				} else {
					adapter.Finish(NewFailureGraphView("graph-transition-demo", fvErr.Error()))
				}
			}()

			err = kvx.View(adapter.InitialSnapshot(),
				kvx.WithInteractive(true),
				kvx.WithNoColor(true),
				kvx.WithDimensions(dims.width, dims.height),
				kvx.WithDisplaySchemaJSON(SchemaJSON()),
				kvx.WithUpdates(adapter.Updates()),
				kvx.WithProgramOptions(
					tea.WithoutRenderer(),
					tea.WithInput(pr),
					tea.WithWindowSize(dims.width, dims.height),
					tea.WithFilter(func(m tea.Model, msg tea.Msg) tea.Msg {
						v := m.View().Content
						lastViewMu.Lock()
						lastView = v
						lastViewMu.Unlock()
						if strings.Contains(v, "✓ Outputs") && strings.Contains(v, "Action Phase 1") {
							sawOutputsCard.Store(true)
						}
						if strings.Contains(v, "endpoint") && strings.Contains(v, "https://service.local") {
							if sawOutputsDetail.CompareAndSwap(false, true) {
								sendQuit()
							}
						}
						return msg
					}),
				),
			)
			sendQuit()
			require.NoError(t, err)
			lastViewMu.Lock()
			captured := lastView
			lastViewMu.Unlock()
			assert.True(t, sawOutputsCard.Load(), "expected kvx graph TUI (%s) to render terminal Outputs node card; last view:\n%s", dims.name, captured)
			assert.True(t, sawOutputsDetail.Load(), "expected kvx graph TUI (%s) to render Outputs detail table with endpoint value; last view:\n%s", dims.name, captured)
		})
	}
}

func TestLiveActionAdapter_ResolverBridgeTimeoutCancelledAndDynamicNodes(t *testing.T) {
	t.Parallel()

	resGraph := &resolver.Graph{
		Nodes: []*resolver.GraphNode{
			{Name: "env", Phase: 1, Type: resolver.TypeString},
			{Name: "cfg", Phase: 2, Type: resolver.TypeString},
		},
	}
	adapter := NewLiveActionAdapter(nil, LiveOptions{
		Title:        "bridge-demo",
		TickInterval: -1,
		RedactString: func(s string) string {
			return strings.ReplaceAll(s, "SECRET", redact.RedactedPlaceholder)
		},
	})
	defer adapter.Close()

	adapter.SetResolverGraph(resGraph)
	rcb := adapter.ResolverCallback()
	rcb.OnPhaseStart(1, []string{"env"})
	rcb.OnResolverComplete("env", 10*time.Millisecond)
	rcb.OnPhaseStart(2, []string{"cfg", "dynamic"})
	rcb.OnResolverFailed("cfg", errors.New("bad SECRET"))
	rcb.OnResolverSkipped("dynamic")

	resView := adapter.Snapshot().(*View)
	require.Len(t, resView.Nodes, 1)
	assert.Equal(t, "__resolvers", resView.Nodes[0].ID)
	assert.Equal(t, "resolvers", resView.Nodes[0].Kind)
	assert.Equal(t, "failed", resView.Nodes[0].Status)
	require.Len(t, resView.Nodes[0].Resolvers, 3)
	for _, r := range resView.Nodes[0].Resolvers {
		if r.Name == "cfg" {
			assert.Equal(t, "failed", r.Status)
			assert.Empty(t, r.Error, "in-flight resolver failure must omit raw error text prior to post-execution redaction")
		}
	}

	// Transition to action graph and test timeout, cancellation, phase complete, and CapturedOutput.
	actGraph := &action.Graph{
		Actions: map[string]*action.ExpandedAction{
			"slow": {Action: &action.Action{Name: "slow", Provider: "exec"}, Section: "actions"},
			"stop": {Action: &action.Action{Name: "stop", Provider: "exec"}, Section: "actions"},
		},
		ExecutionOrder: [][]string{{"slow", "stop"}},
	}
	adapter.LoadActionGraph(actGraph)
	adapter.OnPhaseStart(0, []string{"slow", "stop"})
	adapter.OnActionStart("slow", "")
	streams := adapter.StreamFactory()("slow")
	_, _ = fmt.Fprintln(streams.Out, "hello SECRET")
	assert.Contains(t, adapter.CapturedOutput("slow"), redact.RedactedPlaceholder)
	assert.Empty(t, adapter.CapturedOutput("missing"))

	adapter.OnActionTimeout("slow", 2*time.Second)
	adapter.OnActionStart("stop", "")
	adapter.OnActionCancelled("stop")
	adapter.OnPhaseComplete(1)

	// Dynamic nested action not in original graph.
	adapter.OnActionStart("[solution:sub] run", "")
	adapter.OnActionComplete("[solution:sub] run", nil)

	view := adapter.Snapshot().(*View)
	require.Len(t, view.Nodes, 4)
	assert.Equal(t, "__resolvers", view.Nodes[0].ID)
	assert.Equal(t, 1, view.Nodes[0].Phase)
	for _, n := range view.Nodes[1:] {
		assert.Equal(t, 2, n.Phase, "action node %s must sit in Phase 2 after Phase-1 Resolvers", n.ID)
	}

	// Verify FinalGraphView fallback to ar.Results stdout/stderr when ring buffer is empty.
	now := time.Now()
	t0 := now.Add(-50 * time.Millisecond)
	finalRes := &action.ExecutionResult{
		Graph:       actGraph,
		FinalStatus: action.ExecutionSucceeded,
		StartTime:   t0,
		EndTime:     now,
		Actions: map[string]*action.ActionResult{
			"slow": {Status: action.StatusTimeout, StartTime: &t0, EndTime: &now},
			"stop": {
				Status:    action.StatusSucceeded,
				StartTime: &t0,
				EndTime:   &now,
				Results:   map[string]any{"stdout": "out-line\n", "stderr": "err-line\n"},
			},
		},
	}
	fv, err := adapter.FinalGraphView(finalRes)
	require.NoError(t, err)
	for _, n := range fv.Nodes {
		if n.ID == "stop" {
			assert.Equal(t, "out-line\nerr-line", n.Output)
		}
	}
}

func TestLiveResolverAdapter_TickerFailureAndFinalGraphView(t *testing.T) {
	t.Parallel()

	g := &resolver.Graph{
		Nodes: []*resolver.GraphNode{
			{Name: "a", Phase: 1, Type: resolver.TypeString},
			{Name: "b", Phase: 2, Type: resolver.TypeString},
		},
	}
	adapter := NewLiveResolverAdapter(g, LiveOptions{
		Title:        "res-ticker",
		Where:        `_.id == "a"`,
		TickInterval: 15 * time.Millisecond,
		RedactString: func(s string) string {
			return strings.ReplaceAll(s, "PASS", redact.RedactedPlaceholder)
		},
	})
	defer adapter.Close()

	adapter.Start()
	adapter.OnPhaseStart(1, []string{"a"})
	time.Sleep(25 * time.Millisecond)
	adapter.OnResolverFailed("a", errors.New("auth PASS failed"))
	adapter.OnPhaseStart(2, []string{"b", "extra"})
	adapter.OnResolverComplete("b", 5*time.Millisecond)
	adapter.Stop()

	rctx := resolver.NewContext()
	rctx.SetResult("a", &resolver.ExecutionResult{Status: resolver.ExecutionStatusFailed, Error: errors.New("auth PASS failed")})
	rctx.SetResult("b", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, Value: "ok"})

	fv, err := adapter.FinalGraphView(rctx, map[string]any{"b": "ok"}, ExecutionOptions{})
	require.NoError(t, err)
	require.Len(t, fv.Nodes, 1)
	assert.Equal(t, "a", fv.Nodes[0].ID)

	// Without Where filter, terminal __summary reflects failure status and
	// LiveOptions.RedactString acts as default when ExecutionOptions.RedactString is nil.
	noFilter := NewLiveResolverAdapter(g, LiveOptions{
		Title:        "res-fail",
		TickInterval: -1,
		RedactString: func(s string) string {
			return strings.ReplaceAll(s, "PASS", redact.RedactedPlaceholder)
		},
	})
	defer noFilter.Close()
	fvFail, err := noFilter.FinalGraphView(rctx, map[string]any{"b": "ok"}, ExecutionOptions{})
	require.NoError(t, err)
	require.Len(t, fvFail.Nodes, 3)
	assert.Contains(t, fvFail.Nodes[0].Error, redact.RedactedPlaceholder)
	assert.NotContains(t, fvFail.Nodes[0].Error, "PASS")
	assert.Equal(t, "__summary", fvFail.Nodes[2].ID)
	assert.Equal(t, "Resolvers Failed", fvFail.Nodes[2].Label)
	assert.Equal(t, "failed", fvFail.Nodes[2].Status)
	assert.Contains(t, fvFail.Nodes[2].Subtitle, "1 failed")

	// Deferred (cross-resolver) validation failures overlay onto nodes and mark summary failed.
	dvCtx := resolver.NewContext()
	dvCtx.SetResult("a", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, Value: "ok"})
	dvCtx.SetResult("b", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, Value: "bad"})
	dvCtx.SetDeferredValidation(&resolver.DeferredValidationSummary{
		Failed: 1,
		Results: []resolver.DeferredValidationFailure{
			{
				ResolverName: "b",
				Failures: []resolver.ValidationFailure{
					{Rule: 0, Message: "cross-check failed with PASS"},
				},
			},
		},
	})
	fvDeferred, err := noFilter.FinalGraphView(dvCtx, map[string]any{"a": "ok", "b": "bad"}, ExecutionOptions{})
	require.NoError(t, err)
	require.Len(t, fvDeferred.Nodes, 3)
	assert.Equal(t, "succeeded", fvDeferred.Nodes[0].Status)
	assert.Equal(t, "failed", fvDeferred.Nodes[1].Status)
	assert.Contains(t, fvDeferred.Nodes[1].Error, redact.RedactedPlaceholder)
	assert.NotContains(t, fvDeferred.Nodes[1].Error, "PASS")
	assert.Equal(t, "__summary", fvDeferred.Nodes[2].ID)
	assert.Equal(t, "Resolvers Failed", fvDeferred.Nodes[2].Label)
	assert.Equal(t, "failed", fvDeferred.Nodes[2].Status)
	assert.Contains(t, fvDeferred.Nodes[2].Subtitle, "1 failed")
}

func TestLivePublisher_RejectsOutOfOrderStaleSnapshot(t *testing.T) {
	t.Parallel()

	pub := tui.NewLivePublisher()
	defer pub.Close()

	assert.True(t, pub.PublishSeq(2, "succeeded"))
	assert.False(t, pub.PublishSeq(1, "running")) // stale out-of-order snapshot must be dropped
	assert.False(t, pub.PublishSeq(2, "duplicate"))

	select {
	case got := <-pub.Channel():
		assert.Equal(t, "succeeded", got)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for published snapshot")
	}

	// Verify a subsequent older sequence after draining is still dropped.
	assert.False(t, pub.PublishSeq(1, "late-stale"))
	select {
	case got := <-pub.Channel():
		t.Fatalf("expected stale snapshot to be dropped, got %v", got)
	default:
	}

	assert.True(t, pub.PublishSeq(3, "final-tick"))
	select {
	case got := <-pub.Channel():
		assert.Equal(t, "final-tick", got)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for newer snapshot")
	}
}

func TestLiveActionAdapter_FinalGraphView_ScrubsShortNumericSensitiveOutput(t *testing.T) {
	t.Parallel()

	actGraph := &action.Graph{
		Actions: map[string]*action.ExpandedAction{
			"emit": {Action: &action.Action{Name: "emit", Provider: "exec"}},
		},
		ExecutionOrder: [][]string{{"emit"}},
	}
	adapter := NewLiveActionAdapter(actGraph, LiveOptions{
		Title: "pin-demo",
	})
	defer adapter.Close()

	streams := adapter.StreamFactory()("emit")
	_, err := streams.Out.Write([]byte("PIN: 42\n"))
	require.NoError(t, err)

	now := time.Now()
	t0 := now.Add(-10 * time.Millisecond)
	finalRes := &action.ExecutionResult{
		Graph:       actGraph,
		FinalStatus: action.ExecutionSucceeded,
		StartTime:   t0,
		EndTime:     now,
		Actions: map[string]*action.ActionResult{
			"emit": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
		},
		Outputs: map[string]action.OutputResult{
			"pin":  {Value: 42, Sensitive: true},
			"echo": {Value: "PIN: 42", Sensitive: false},
		},
	}

	fv, err := adapter.FinalGraphView(finalRes)
	require.NoError(t, err)
	require.Len(t, fv.Nodes, 2)
	assert.NotContains(t, fv.Nodes[0].Output, "42")
	assert.Contains(t, fv.Nodes[0].Output, redact.RedactedPlaceholder)

	outputs, ok := fv.Summary["outputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, redact.RedactedPlaceholder, outputs["pin"])
	assert.NotContains(t, fmt.Sprint(outputs["echo"]), "42")

	// Terminal Outputs node also reflects redacted values.
	term := fv.Nodes[1]
	assert.Equal(t, "__outputs", term.ID)
	assert.Equal(t, "outputs", term.Kind)
	require.Len(t, term.Outputs, 2)
	assert.Equal(t, "echo", term.Outputs[0].Name)
	assert.NotContains(t, fmt.Sprint(term.Outputs[0].Value), "42")
	assert.Equal(t, "pin", term.Outputs[1].Name)
	assert.Equal(t, redact.RedactedPlaceholder, term.Outputs[1].Value)
}

func TestLiveActionAdapter_ContinuousPipelineForEachCollisionAndSnapshots(t *testing.T) {
	// Not parallel: invokes upstream kvx tui.RenderSnapshot which mutates package-level expression provider state.

	resGraph := &resolver.Graph{
		Nodes: []*resolver.GraphNode{
			{Name: "env", Phase: 1, Type: resolver.TypeString},
			{Name: "secretKey", Phase: 1, Type: resolver.TypeString},
			{Name: "targets", Phase: 2, Type: resolver.TypeArray, Dependencies: []resolver.GraphDependency{{Resolver: "env"}}},
		},
	}

	wf := &action.Workflow{
		Actions: map[string]*action.Action{
			"preflight": {
				Name:     "preflight",
				Provider: "exec",
			},
			"deploy": {
				Name:      "deploy",
				Provider:  "exec",
				DependsOn: []string{"preflight"},
				ForEach:   &spec.ForEachClause{},
			},
		},
		Finally: map[string]*action.Action{
			"cleanup": {
				Name:     "cleanup",
				Provider: "exec",
			},
		},
	}

	adapter := NewLiveActionAdapter(nil, LiveOptions{
		Title:        "continuous-demo",
		TickInterval: -1,
		RedactString: func(s string) string {
			return strings.ReplaceAll(s, "RAW_SECRET", redact.RedactedPlaceholder)
		},
		RedactValue: func(v any) any {
			if s, ok := v.(string); ok {
				return strings.ReplaceAll(s, "RAW_SECRET", redact.RedactedPlaceholder)
			}
			return v
		},
	})
	defer adapter.Close()

	adapter.SetResolverGraph(resGraph)
	adapter.SetWorkflowPreview(wf)

	// Frame 0: Phase 1 Resolvers + Phases 2..4 previewed workflow actions/finally + Phase 5 pending Summary.
	frame0 := adapter.InitialSnapshot().(*View)
	require.Len(t, frame0.Nodes, 5)
	assert.Contains(t, frame0.Title, "(running · ")
	assert.Equal(t, "__resolvers", frame0.Nodes[0].ID)
	assert.Equal(t, "Resolvers", frame0.Nodes[0].Label)
	assert.Equal(t, "resolvers", frame0.Nodes[0].Kind)
	assert.Equal(t, 1, frame0.Nodes[0].Phase)
	assert.Equal(t, "pending", frame0.Nodes[0].Status)
	assert.Equal(t, "3 resolvers", frame0.Nodes[0].Subtitle)
	require.Len(t, frame0.Nodes[0].Resolvers, 3)

	assert.Equal(t, "preflight", frame0.Nodes[1].ID)
	assert.Equal(t, 2, frame0.Nodes[1].Phase)
	assert.Empty(t, frame0.Nodes[1].DependsOn, "Phase-2 root actions keep DependsOn empty")
	assert.Equal(t, "exec", frame0.Nodes[1].Subtitle, "pending action subtitle omits duplicate pending")

	assert.Equal(t, "deploy", frame0.Nodes[2].ID)
	assert.Equal(t, 3, frame0.Nodes[2].Phase)
	assert.Equal(t, []string{"preflight"}, frame0.Nodes[2].DependsOn)

	assert.Equal(t, "cleanup", frame0.Nodes[3].ID)
	assert.Equal(t, 4, frame0.Nodes[3].Phase)
	assert.Equal(t, "finally · exec", frame0.Nodes[3].Subtitle)
	assert.Empty(t, frame0.Nodes[3].DependsOn, "finally preview uses SameSectionDeps without barrier edges")

	assert.Equal(t, "__summary", frame0.Nodes[4].ID)
	assert.Equal(t, 5, frame0.Nodes[4].Phase)
	assert.Equal(t, "pending", frame0.Nodes[4].Status)

	// Stream resolver callbacks and verify overall status stays running when resolvers finish.
	rcb := adapter.ResolverCallback()
	rcb.OnPhaseStart(1, []string{"env", "secretKey"})
	midRes := adapter.Snapshot().(*View)
	assert.Equal(t, "running", midRes.Nodes[0].Status)
	assert.Contains(t, midRes.Nodes[0].Subtitle, "0/3 succeeded")

	rcb.OnResolverComplete("env", 5*time.Millisecond)
	rcb.OnResolverComplete("secretKey", 8*time.Millisecond)
	rcb.OnPhaseStart(2, []string{"targets"})
	rcb.OnResolverComplete("targets", 12*time.Millisecond)

	afterRes := adapter.Snapshot().(*View)
	assert.Equal(t, "succeeded", afterRes.Nodes[0].Status)
	assert.Contains(t, afterRes.Nodes[0].Subtitle, "3/3")
	assert.Equal(t, "running", afterRes.Summary["status"], "overall status must stay running until actions finish")
	assert.Contains(t, afterRes.Title, "(running · ")

	// Populate redacted resolver results before LoadActionGraph.
	rctx := resolver.NewContext()
	rctx.SetResult("env", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, Phase: 1, TotalDuration: 5 * time.Millisecond, Value: "prod"})
	rctx.SetResult("secretKey", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, Phase: 1, TotalDuration: 8 * time.Millisecond, Value: "RAW_SECRET"})
	rctx.SetResult("targets", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, Phase: 2, TotalDuration: 12 * time.Millisecond, Value: []any{"east", "west"}})

	adapter.SetResolverResults(resGraph, rctx, map[string]any{
		"env":       "prod",
		"secretKey": redact.RedactedPlaceholder,
		"targets":   []any{"east", "west"},
	}, ExecutionOptions{
		SensitiveNames: map[string]bool{"secretKey": true},
	})

	// Load built action graph expanding deploy -> deploy[0], deploy[1] in place at Phase 3.
	actGraph := &action.Graph{
		Actions: map[string]*action.ExpandedAction{
			"preflight": {Action: &action.Action{Name: "preflight", Provider: "exec"}, Section: "actions"},
			"deploy[0]": {
				Action:          &action.Action{Name: "deploy", Provider: "exec"},
				ExpandedName:    "deploy[0]",
				Section:         "actions",
				Dependencies:    []string{"preflight"},
				ForEachMetadata: &action.ForEachExpansionMetadata{ExpandedFrom: "deploy", Index: 0},
			},
			"deploy[1]": {
				Action:          &action.Action{Name: "deploy", Provider: "exec"},
				ExpandedName:    "deploy[1]",
				Section:         "actions",
				Dependencies:    []string{"preflight"},
				ForEachMetadata: &action.ForEachExpansionMetadata{ExpandedFrom: "deploy", Index: 1},
			},
			"cleanup": {Action: &action.Action{Name: "cleanup", Provider: "exec"}, Section: "finally"},
		},
		ExecutionOrder: [][]string{{"preflight"}, {"deploy[0]", "deploy[1]"}},
		FinallyOrder:   [][]string{{"cleanup"}},
	}
	adapter.LoadActionGraph(actGraph)

	expandedView := adapter.Snapshot().(*View)
	require.Len(t, expandedView.Nodes, 6)
	assert.Equal(t, "__resolvers", expandedView.Nodes[0].ID)
	assert.Equal(t, 1, expandedView.Nodes[0].Phase)
	assert.Equal(t, "succeeded", expandedView.Nodes[0].Status)
	assert.Equal(t, "preflight", expandedView.Nodes[1].ID)
	assert.Equal(t, 2, expandedView.Nodes[1].Phase)
	assert.Equal(t, "deploy[0]", expandedView.Nodes[2].ID)
	assert.Equal(t, 3, expandedView.Nodes[2].Phase)
	assert.Equal(t, "deploy[1]", expandedView.Nodes[3].ID)
	assert.Equal(t, 3, expandedView.Nodes[3].Phase)
	assert.Equal(t, "cleanup", expandedView.Nodes[4].ID)
	assert.Equal(t, 4, expandedView.Nodes[4].Phase)
	assert.Empty(t, expandedView.Nodes[4].DependsOn, "finally DependsOn stays identical after LoadActionGraph")
	assert.Equal(t, "__summary", expandedView.Nodes[5].ID)
	assert.Equal(t, 5, expandedView.Nodes[5].Phase)

	// Execute action callbacks through completion and FinalGraphView.
	adapter.OnPhaseStart(0, []string{"preflight"})
	adapter.OnActionStart("preflight", "")
	adapter.OnActionComplete("preflight", nil)
	adapter.OnPhaseStart(1, []string{"deploy[0]", "deploy[1]"})
	adapter.OnActionStart("deploy[0]", "")
	adapter.OnActionComplete("deploy[0]", nil)
	adapter.OnActionStart("deploy[1]", "")
	adapter.OnActionComplete("deploy[1]", nil)
	adapter.OnFinallyStart()
	adapter.OnPhaseStart(0, []string{"cleanup"})
	adapter.OnActionStart("cleanup", "")
	adapter.OnActionComplete("cleanup", nil)
	adapter.OnFinallyComplete()

	now := time.Now()
	t0 := now.Add(-120 * time.Millisecond)
	fv, err := adapter.FinalGraphView(&action.ExecutionResult{
		Graph:       actGraph,
		FinalStatus: action.ExecutionSucceeded,
		StartTime:   t0,
		EndTime:     now,
		Actions: map[string]*action.ActionResult{
			"preflight": {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
			"deploy[0]": {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
			"deploy[1]": {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
			"cleanup":   {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
		},
	})
	require.NoError(t, err)
	require.Len(t, fv.Nodes, 6)
	assert.Equal(t, "__resolvers", fv.Nodes[0].ID)
	assert.Equal(t, 1, fv.Nodes[0].Phase)
	assert.Equal(t, "__summary", fv.Nodes[5].ID)
	assert.Equal(t, 5, fv.Nodes[5].Phase)
	assert.Equal(t, "Run Complete", fv.Nodes[5].Label)
	assert.Contains(t, fv.Nodes[5].Subtitle, "4/4 succeeded")

	// Render kvx tui.RenderSnapshot at widths 80 and 120 plus Enter drill-down onto Resolvers.
	_, ds, err := tui.ParseSchemaWithDisplay(SchemaJSON())
	require.NoError(t, err)

	frame0Root, err := core.LoadObject(frame0)
	require.NoError(t, err)
	for _, width := range []int{80, 120} {
		snap0 := tui.RenderSnapshot(frame0Root, tui.Config{
			AppName:       "scafctl run solution",
			Width:         width,
			Height:        30,
			NoColor:       true,
			DisplaySchema: ds,
		})
		assert.Contains(t, snap0, "Resolvers")
		assert.Contains(t, snap0, "preflight")
		assert.NotContains(t, snap0, "pending · pending", "width=%d must not render redundant pending subtitle", width)
	}

	finalRoot, err := core.LoadObject(fv)
	require.NoError(t, err)
	for _, width := range []int{80, 120} {
		snapFinal := tui.RenderSnapshot(finalRoot, tui.Config{
			AppName:       "scafctl run solution",
			Width:         width,
			Height:        44,
			NoColor:       true,
			DisplaySchema: ds,
		})
		assert.Contains(t, snapFinal, "Resolvers")
		assert.Contains(t, snapFinal, "deploy[0]")
		assert.Contains(t, snapFinal, "Run Complete")
		assert.NotContains(t, snapFinal, "RAW_SECRET")
	}

	drilled := tui.RenderSnapshot(finalRoot, tui.Config{
		AppName:       "scafctl run solution",
		Width:         120,
		Height:        30,
		NoColor:       true,
		DisplaySchema: ds,
		StartKeys:     []string{"<Enter>"},
	})
	assert.Contains(t, drilled, "Resolvers")
	assert.Contains(t, drilled, "prod")
	assert.Contains(t, drilled, redact.RedactedPlaceholder)
	assert.NotContains(t, drilled, "RAW_SECRET")
}

func TestLiveActionAdapter_ResolverIDCollisionAndWorkflowFailureView(t *testing.T) {
	// Not parallel: invokes upstream kvx tui.RenderSnapshot which mutates package-level expression provider state.

	resGraph := &resolver.Graph{
		Nodes: []*resolver.GraphNode{
			{Name: "authToken", Phase: 1, Type: resolver.TypeString},
			{Name: "endpoint", Phase: 2, Type: resolver.TypeString, Dependencies: []resolver.GraphDependency{{Resolver: "authToken"}}},
		},
	}
	wf := &action.Workflow{
		Actions: map[string]*action.Action{
			"__resolvers": {Name: "__resolvers", Call: "ci/lint"},
			"deploy":      {Name: "deploy", Provider: "exec", DependsOn: []string{"__resolvers"}},
		},
	}

	adapter := NewLiveActionAdapter(nil, LiveOptions{
		Title:        "collision-and-fail",
		TickInterval: -1,
		RedactString: func(s string) string {
			return strings.ReplaceAll(s, "SECRET_BEARER", redact.RedactedPlaceholder)
		},
	})
	defer adapter.Close()

	adapter.SetWorkflowPreview(wf)
	adapter.SetResolverGraph(resGraph)

	initView := adapter.InitialSnapshot().(*View)
	require.Len(t, initView.Nodes, 4)
	assert.Equal(t, "__resolvers_2", initView.Nodes[0].ID, "synthetic Resolvers stage must disambiguate when action uses __resolvers")
	assert.Equal(t, 1, initView.Nodes[0].Phase)
	assert.Equal(t, "2 resolvers", initView.Nodes[0].Subtitle)
	assert.Equal(t, "__resolvers", initView.Nodes[1].ID)
	assert.Equal(t, 2, initView.Nodes[1].Phase)
	assert.Equal(t, "call:ci/lint", initView.Nodes[1].Provider)
	assert.Equal(t, "deploy", initView.Nodes[2].ID)
	assert.Equal(t, 3, initView.Nodes[2].Phase)
	assert.Equal(t, "__summary", initView.Nodes[3].ID)
	assert.Equal(t, 4, initView.Nodes[3].Phase)

	rcb := adapter.ResolverCallback()
	rcb.OnPhaseStart(1, []string{"authToken"})
	rcb.OnResolverFailed("authToken", errors.New("rejected SECRET_BEARER"))

	rctx := resolver.NewContext()
	rctx.SetResult("authToken", &resolver.ExecutionResult{
		Status:        resolver.ExecutionStatusFailed,
		Phase:         1,
		TotalDuration: 15 * time.Millisecond,
		Error:         errors.New("rejected SECRET_BEARER"),
	})

	failView, err := adapter.FinalWorkflowResolverFailureView(
		resGraph,
		rctx,
		map[string]any{},
		ExecutionOptions{SensitiveNames: map[string]bool{"authToken": true}},
		"resolver authToken failed: rejected SECRET_BEARER",
	)
	require.NoError(t, err)
	require.Len(t, failView.Nodes, 4)

	assert.Equal(t, "__resolvers_2", failView.Nodes[0].ID)
	assert.Equal(t, "failed", failView.Nodes[0].Status)
	assert.NotContains(t, failView.Nodes[0].Error, "SECRET_BEARER")
	assert.Contains(t, failView.Nodes[0].Error, redact.RedactedPlaceholder)
	require.Len(t, failView.Nodes[0].Resolvers, 2)
	assert.Equal(t, "failed", failView.Nodes[0].Resolvers[0].Status)
	assert.Contains(t, failView.Nodes[0].Resolvers[0].Error, redact.RedactedPlaceholder)
	assert.NotContains(t, failView.Nodes[0].Resolvers[0].Error, "SECRET_BEARER")
	assert.Equal(t, "skipped", failView.Nodes[0].Resolvers[1].Status, "unrun downstream resolver marks skipped on failure")

	assert.Equal(t, "__resolvers", failView.Nodes[1].ID)
	assert.Equal(t, "skipped", failView.Nodes[1].Status)
	assert.Contains(t, failView.Nodes[1].Subtitle, "skipped (resolver failed)")

	assert.Equal(t, "deploy", failView.Nodes[2].ID)
	assert.Equal(t, "skipped", failView.Nodes[2].Status)

	assert.Equal(t, "__summary", failView.Nodes[3].ID)
	assert.Equal(t, 4, failView.Nodes[3].Phase)
	assert.Equal(t, "Resolvers Failed", failView.Nodes[3].Label)
	assert.Equal(t, "failed", failView.Nodes[3].Status)

	// Verify kvx RenderSnapshot surfaces the Error column on failed resolver rows.
	_, ds, err := tui.ParseSchemaWithDisplay(SchemaJSON())
	require.NoError(t, err)
	failRoot, err := core.LoadObject(failView)
	require.NoError(t, err)
	snapFail := tui.RenderSnapshot(failRoot, tui.Config{
		AppName:       "scafctl run solution",
		Width:         120,
		Height:        36,
		NoColor:       true,
		DisplaySchema: ds,
	})
	assert.Contains(t, snapFail, "Resolvers Failed")
	assert.Contains(t, snapFail, "Error")
	assert.NotContains(t, snapFail, "SECRET_BEARER")

	// Also verify standalone FinalResolverGraphView on LiveActionAdapter.
	resOnlyView, err := adapter.FinalResolverGraphView(
		resGraph,
		rctx,
		map[string]any{},
		ExecutionOptions{SensitiveNames: map[string]bool{"authToken": true}},
	)
	require.NoError(t, err)
	assert.Equal(t, "failed", resOnlyView.Summary["status"])
	assert.NotContains(t, fmt.Sprintf("%+v", resOnlyView), "SECRET_BEARER")
}

func TestLiveActionAdapter_EmptyForEachBoundaryWidthStickyIDAndDeferredTiming(t *testing.T) {
	// Not parallel: invokes upstream kvx tui.RenderSnapshot which mutates package-level expression provider state.

	t.Run("empty root forEach preserves display phases and sticky __resolvers_2 ID across expansion", func(t *testing.T) {
		resGraph := &resolver.Graph{
			Nodes: []*resolver.GraphNode{
				{Name: "items", Phase: 1, Type: resolver.TypeArray},
			},
		}
		wf := &action.Workflow{
			Actions: map[string]*action.Action{
				"emptyLoop": {
					Name:     "emptyLoop",
					Provider: "exec",
					ForEach:  &spec.ForEachClause{},
				},
				"__resolvers": {
					Name:      "__resolvers",
					Provider:  "exec",
					DependsOn: []string{"emptyLoop"},
					ForEach:   &spec.ForEachClause{},
				},
			},
			Finally: map[string]*action.Action{
				"cleanup": {Name: "cleanup", Provider: "exec"},
			},
			Outputs: map[string]*action.WorkflowOutput{
				"url": {},
			},
		}

		adapter := NewLiveActionAdapter(nil, LiveOptions{
			Title:          "empty-loop-demo",
			TickInterval:   -1,
			ValidationWarn: true,
		})
		defer adapter.Close()

		adapter.SetResolverGraph(resGraph)
		adapter.SetWorkflowPreview(wf)

		frame0 := adapter.InitialSnapshot().(*View)
		require.Len(t, frame0.Nodes, 5)
		assert.Equal(t, "__resolvers_2", frame0.Nodes[0].ID)
		assert.Equal(t, 1, frame0.Nodes[0].Phase)
		assert.Equal(t, "Resolvers", frame0.Nodes[0].Stage)
		assert.Equal(t, "emptyLoop", frame0.Nodes[1].ID)
		assert.Equal(t, 2, frame0.Nodes[1].Phase)
		assert.Equal(t, "Action Phase 1", frame0.Nodes[1].Stage)
		assert.Equal(t, "__resolvers", frame0.Nodes[2].ID)
		assert.Equal(t, 3, frame0.Nodes[2].Phase)
		assert.Equal(t, "Action Phase 2", frame0.Nodes[2].Stage)
		assert.Equal(t, "cleanup", frame0.Nodes[3].ID)
		assert.Equal(t, 4, frame0.Nodes[3].Phase)
		assert.Equal(t, "Finally", frame0.Nodes[3].Stage)
		assert.Equal(t, "__outputs", frame0.Nodes[4].ID)
		assert.Equal(t, 5, frame0.Nodes[4].Phase)
		assert.Equal(t, "Outputs", frame0.Nodes[4].Stage)
		assert.Equal(t, "1 output", frame0.Nodes[4].Subtitle)

		// Inline validation-only callback error under ValidationWarn marks row and stage warning,
		// while resolve-phase errors still classify as failed.
		assert.True(t, isValidationOnlyResolverError(&resolver.ExecutionError{ResolverName: "items", Phase: "validate"}))
		assert.False(t, isValidationOnlyResolverError(&resolver.ExecutionError{ResolverName: "items", Phase: "resolve"}))
		assert.False(t, isValidationOnlyResolverError(errors.New("boom")))
		rcb := adapter.ResolverCallback()
		rcb.OnPhaseStart(1, []string{"items"})
		rcb.OnResolverFailed("items", &resolver.ExecutionError{ResolverName: "items", Phase: "resolve"})
		assert.Equal(t, "failed", adapter.Snapshot().(*View).Nodes[0].Status, "resolve-phase errors remain failed under ValidationWarn")
		rcb.OnResolverFailed("items", &resolver.AggregatedValidationError{ResolverName: "items"})
		inFlightSnap := adapter.Snapshot().(*View)
		assert.Equal(t, "warning", inFlightSnap.Nodes[0].Status)
		assert.Equal(t, "warning", inFlightSnap.Nodes[0].Resolvers[0].Status)

		// Simulate deferred cross-resolver validation elapsed time after callback completion.
		time.Sleep(25 * time.Millisecond)
		rctx := resolver.NewContext()
		rctx.SetResult("items", &resolver.ExecutionResult{
			Status:        resolver.ExecutionStatusSuccess,
			Phase:         1,
			TotalDuration: 2 * time.Millisecond,
			Value:         []any{},
		})
		adapter.SetResolverResults(resGraph, rctx, map[string]any{"items": []any{}}, ExecutionOptions{ValidationWarn: true})

		postResSnap := adapter.Snapshot().(*View)
		assert.NotEqual(t, "2ms", postResSnap.Nodes[0].Duration, "Resolvers stage duration must include post-callback deferred validation wall time")

		// BuildGraph omits emptyLoop and expands __resolvers -> __resolvers[0]:
		// __resolvers_2 must stay sticky (not revert to __resolvers) and phases 2..5 must not shift.
		actGraph := &action.Graph{
			Actions: map[string]*action.ExpandedAction{
				"__resolvers[0]": {
					Action:          &action.Action{Name: "__resolvers", Provider: "exec"},
					ExpandedName:    "__resolvers[0]",
					Section:         "actions",
					ForEachMetadata: &action.ForEachExpansionMetadata{ExpandedFrom: "__resolvers", Index: 0},
				},
				"cleanup": {
					Action:       &action.Action{Name: "cleanup", Provider: "exec"},
					ExpandedName: "cleanup",
					Section:      "finally",
				},
			},
			ExecutionOrder: [][]string{{"__resolvers[0]"}},
			FinallyOrder:   [][]string{{"cleanup"}},
		}
		adapter.LoadActionGraph(actGraph)
		adapter.OnPhaseStart(0, []string{"__resolvers[0]"})
		adapter.OnActionStart("__resolvers[0]", "")
		adapter.OnActionComplete("__resolvers[0]", nil)
		adapter.OnFinallyStart()
		adapter.OnPhaseStart(0, []string{"cleanup"})
		adapter.OnActionStart("cleanup", "")
		adapter.OnActionComplete("cleanup", nil)
		adapter.OnFinallyComplete()

		midSnap := adapter.Snapshot().(*View)
		require.Len(t, midSnap.Nodes, 5)
		assert.Equal(t, "running", midSnap.Summary["status"], "preview-backed live snapshot keeps overall status running while terminal Outputs stage is pending")
		assert.Equal(t, "__resolvers_2", midSnap.Nodes[0].ID, "Resolvers stage ID must stay sticky after __resolvers expands to __resolvers[0]")
		assert.Equal(t, 1, midSnap.Nodes[0].Phase)
		assert.Equal(t, "Resolvers", midSnap.Nodes[0].Stage)
		assert.Equal(t, "emptyLoop", midSnap.Nodes[1].ID)
		assert.Equal(t, 2, midSnap.Nodes[1].Phase)
		assert.Equal(t, "Action Phase 1", midSnap.Nodes[1].Stage)
		assert.Equal(t, "skipped", midSnap.Nodes[1].Status)
		assert.Contains(t, midSnap.Nodes[1].Subtitle, "skipped (empty forEach)")
		assert.Equal(t, "__resolvers[0]", midSnap.Nodes[2].ID)
		assert.Equal(t, 3, midSnap.Nodes[2].Phase)
		assert.Equal(t, "Action Phase 2", midSnap.Nodes[2].Stage)
		assert.Equal(t, []string{"emptyLoop"}, midSnap.Nodes[2].DependsOn)
		assert.Equal(t, "cleanup", midSnap.Nodes[3].ID)
		assert.Equal(t, 4, midSnap.Nodes[3].Phase)
		assert.Equal(t, "Finally", midSnap.Nodes[3].Stage)
		assert.Equal(t, "__outputs", midSnap.Nodes[4].ID)
		assert.Equal(t, 5, midSnap.Nodes[4].Phase)
		assert.Equal(t, "Outputs", midSnap.Nodes[4].Stage)

		now := time.Now()
		t0 := now.Add(-40 * time.Millisecond)
		fv, err := adapter.FinalGraphView(&action.ExecutionResult{
			Graph:       actGraph,
			FinalStatus: action.ExecutionSucceeded,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"__resolvers[0]": {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
				"cleanup":        {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
			},
			Outputs: map[string]action.OutputResult{"url": {Value: "https://example.invalid"}},
		})
		require.NoError(t, err)
		require.Len(t, fv.Nodes, 5)
		assert.Equal(t, "__resolvers_2", fv.Nodes[0].ID)
		assert.Equal(t, 1, fv.Nodes[0].Phase)
		assert.Equal(t, "Resolvers", fv.Nodes[0].Stage)
		assert.Equal(t, "emptyLoop", fv.Nodes[1].ID)
		assert.Equal(t, 2, fv.Nodes[1].Phase)
		assert.Equal(t, "Action Phase 1", fv.Nodes[1].Stage)
		assert.Equal(t, "__resolvers[0]", fv.Nodes[2].ID)
		assert.Equal(t, 3, fv.Nodes[2].Phase)
		assert.Equal(t, "Action Phase 2", fv.Nodes[2].Stage)
		assert.Equal(t, "cleanup", fv.Nodes[3].ID)
		assert.Equal(t, 4, fv.Nodes[3].Phase)
		assert.Equal(t, "Finally", fv.Nodes[3].Stage)
		assert.Equal(t, "__outputs", fv.Nodes[4].ID)
		assert.Equal(t, 5, fv.Nodes[4].Phase)
		assert.Equal(t, "Outputs", fv.Nodes[4].Stage)
	})

	t.Run("boundary width 164 keeps TD orientation from frame 0 through completion without LR-to-TD flip", func(t *testing.T) {
		resGraph := &resolver.Graph{
			Nodes: []*resolver.GraphNode{{Name: "env", Phase: 1, Type: resolver.TypeString}},
		}
		wf := &action.Workflow{
			Actions: map[string]*action.Action{
				"preflight": {Name: "preflight", Provider: "exec"},
				"deploy":    {Name: "deploy", Provider: "exec", DependsOn: []string{"preflight"}},
			},
			Outputs: map[string]*action.WorkflowOutput{"endpoint": {}},
		}
		adapter := NewLiveActionAdapter(nil, LiveOptions{Title: "boundary-demo", TickInterval: -1})
		defer adapter.Close()
		adapter.SetResolverGraph(resGraph)
		adapter.SetWorkflowPreview(wf)

		frame0 := adapter.InitialSnapshot().(*View)
		require.Len(t, frame0.Nodes, 4)

		actGraph := &action.Graph{
			Actions: map[string]*action.ExpandedAction{
				"preflight": {Action: &action.Action{Name: "preflight", Provider: "exec"}, Section: "actions"},
				"deploy":    {Action: &action.Action{Name: "deploy", Provider: "exec"}, Section: "actions", Dependencies: []string{"preflight"}},
			},
			ExecutionOrder: [][]string{{"preflight"}, {"deploy"}},
		}
		adapter.LoadActionGraph(actGraph)
		now := time.Now()
		t0 := now.Add(-10 * time.Millisecond)
		fv, err := adapter.FinalGraphView(&action.ExecutionResult{
			Graph:       actGraph,
			FinalStatus: action.ExecutionSucceeded,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"preflight": {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
				"deploy":    {Status: action.StatusSucceeded, Provider: "exec", StartTime: &t0, EndTime: &now},
			},
			Outputs: map[string]action.OutputResult{"endpoint": {Value: "https://example.invalid"}},
		})
		require.NoError(t, err)
		require.Len(t, fv.Nodes, 4)

		// At width 164 (0.5 split -> ~80-col DAG pane), 3 stages fit LR while 4 stages require TD (vertical arrows ▼, never LR ->).
		snap0, err := kvx.Snapshot(frame0,
			kvx.WithAppName("scafctl run solution"),
			kvx.WithDisplaySchemaJSON(SchemaJSON()),
			kvx.WithDimensions(164, 34),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		snapF, err := kvx.Snapshot(fv,
			kvx.WithAppName("scafctl run solution"),
			kvx.WithDisplaySchemaJSON(SchemaJSON()),
			kvx.WithDimensions(164, 34),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Contains(t, snap0, "▼")
		assert.NotContains(t, snap0, "──▶")
		assert.Contains(t, snap0, "Resolvers")
		assert.Contains(t, snap0, "Action Phase 1")
		assert.Contains(t, snap0, "Action Phase 2")
		assert.Contains(t, snap0, "Outputs")
		assert.Contains(t, snapF, "▼")
		assert.NotContains(t, snapF, "──▶")
		assert.Contains(t, snapF, "Resolvers")
		assert.Contains(t, snapF, "Action Phase 1")
		assert.Contains(t, snapF, "Action Phase 2")
		assert.Contains(t, snapF, "Outputs")

		// Wide viewport renders LR pipeline headers ("Resolvers -> Action Phase 1 -> Action Phase 2 -> Outputs").
		wideSnapF, err := kvx.Snapshot(fv,
			kvx.WithAppName("scafctl run solution"),
			kvx.WithDisplaySchemaJSON(SchemaJSON()),
			kvx.WithDimensions(220, 28),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Regexp(t, `Resolvers\s+->\s+Action Phase 1\s+->\s+Action Phase 2\s+->\s+Outputs`, wideSnapF)
	})

	t.Run("reconciles input-only and expanded forEach preview dependencies, reuses terminal ID across outcomes, and keeps fatal errors failed under ValidationWarn", func(t *testing.T) {
		// 1. ValidationWarn only downgrades validation failures, keeping resolve-phase errors failed even with deferred validation failures.
		rg := &resolver.Graph{
			Nodes: []*resolver.GraphNode{
				{Name: "fatalRes", Phase: 1, Type: resolver.TypeString},
				{Name: "valRes", Phase: 1, Type: resolver.TypeString},
			},
		}
		rc := resolver.NewContext()
		rc.SetResult("fatalRes", &resolver.ExecutionResult{
			Status: resolver.ExecutionStatusFailed,
			Phase:  1,
			Error:  &resolver.ExecutionError{ResolverName: "fatalRes", Phase: "resolve", Cause: errors.New("boom")},
		})
		rc.SetResult("valRes", &resolver.ExecutionResult{
			Status: resolver.ExecutionStatusFailed,
			Phase:  1,
			Error:  &resolver.AggregatedValidationError{ResolverName: "valRes"},
		})
		rc.SetDeferredValidation(&resolver.DeferredValidationSummary{
			Failed: 1,
			Results: []resolver.DeferredValidationFailure{
				{ResolverName: "fatalRes", Failures: []resolver.ValidationFailure{{Rule: 0, Message: "secondary rule"}}},
			},
		})
		execV := FromResolverExecution(rg, rc, map[string]any{}, ExecutionOptions{ValidationWarn: true})
		require.Len(t, execV.Nodes, 2)
		assert.Equal(t, "failed", execV.Nodes[0].Status, "resolve-phase failure must stay failed under ValidationWarn")
		assert.Equal(t, "warning", execV.Nodes[1].Status, "validation-only failure downgrades to warning under ValidationWarn")

		// 2. Preview dependency reconciliation (input-only __actions edge + expanded forEach target on empty loop) and sticky __outputs terminal ID on failure.
		buildRef := celexp.Expression(`__actions.build.results.out`)
		wf := &action.Workflow{
			Actions: map[string]*action.Action{
				"build": {
					Name:     "build",
					Provider: "exec",
					ForEach:  &spec.ForEachClause{},
				},
				"emptyPost": {
					Name:      "emptyPost",
					Provider:  "exec",
					DependsOn: []string{"build"},
					ForEach:   &spec.ForEachClause{},
				},
				"verify": {
					Name:     "verify",
					Provider: "exec",
					Inputs: map[string]*spec.ValueRef{
						"artifact": {Expr: &buildRef},
					},
				},
			},
			Finally: map[string]*action.Action{
				"cleanup": {
					Name:     "cleanup",
					Provider: "exec",
					Inputs: map[string]*spec.ValueRef{
						"artifact": {Expr: &buildRef},
					},
				},
			},
			Outputs: map[string]*action.WorkflowOutput{
				"report": {},
			},
		}

		adapter := NewLiveActionAdapter(nil, LiveOptions{Title: "reconcile-demo", TickInterval: -1, ValidationWarn: true})
		defer adapter.Close()
		adapter.SetResolverGraph(rg)
		adapter.SetWorkflowPreview(wf)

		// Resolver failure reuses the previewed "__outputs" terminal stage ID so drill-down stays open,
		// and inherits LiveOptions.ValidationWarn so valRes stays warning while fatalRes stays failed.
		failV, err := adapter.FinalWorkflowResolverFailureView(rg, rc, map[string]any{}, ExecutionOptions{}, "resolver failed")
		require.NoError(t, err)
		assert.Equal(t, "Resolvers", failV.Nodes[0].Stage)
		assert.Equal(t, "__outputs", failV.Nodes[len(failV.Nodes)-1].ID)
		assert.Equal(t, "Resolvers Failed", failV.Nodes[len(failV.Nodes)-1].Label)
		assert.Equal(t, "Summary", failV.Nodes[len(failV.Nodes)-1].Stage)
		assert.Equal(t, "failed", failV.Nodes[0].Resolvers[0].Status)
		assert.Equal(t, "warning", failV.Nodes[0].Resolvers[1].Status)

		// Lightweight runtime graph (SkipInputMaterialization) omits verify's input-only dep, omits emptyPost,
		// and carries unexpanded CrossSectionRefs: ["build"] on finally cleanup:
		// LoadActionGraph and FinalGraphView must rewrite build -> build[0], build[1] without leaving dangling "build".
		actGraph := &action.Graph{
			Actions: map[string]*action.ExpandedAction{
				"build[0]": {
					Action:          &action.Action{Name: "build", Provider: "exec"},
					ExpandedName:    "build[0]",
					Section:         "actions",
					ForEachMetadata: &action.ForEachExpansionMetadata{ExpandedFrom: "build", Index: 0},
				},
				"build[1]": {
					Action:          &action.Action{Name: "build", Provider: "exec"},
					ExpandedName:    "build[1]",
					Section:         "actions",
					ForEachMetadata: &action.ForEachExpansionMetadata{ExpandedFrom: "build", Index: 1},
				},
				"verify": {
					Action:       &action.Action{Name: "verify", Provider: "exec"},
					ExpandedName: "verify",
					Section:      "actions",
				},
				"cleanup": {
					Action:           &action.Action{Name: "cleanup", Provider: "exec"},
					ExpandedName:     "cleanup",
					Section:          "finally",
					CrossSectionRefs: []string{"build"},
				},
			},
			ExecutionOrder: [][]string{{"build[0]", "build[1]", "verify"}},
			FinallyOrder:   [][]string{{"cleanup"}},
		}
		adapter.LoadActionGraph(actGraph)
		liveSnap := adapter.Snapshot().(*View)
		byID := make(map[string]Node, len(liveSnap.Nodes))
		for _, n := range liveSnap.Nodes {
			byID[n.ID] = n
		}
		assert.Equal(t, []string{"build[0]", "build[1]"}, byID["emptyPost"].DependsOn)
		assert.Equal(t, []string{"build[0]", "build[1]"}, byID["verify"].DependsOn)
		assert.Equal(t, []string{"build[0]", "build[1]"}, byID["cleanup"].CrossSectionRefs)
		assert.Equal(t, 3, byID["verify"].Phase)

		// FinalGraphView when every output failed (len(result.Outputs) == 0) also reuses "__outputs" terminal ID.
		now := time.Now()
		t0 := now.Add(-10 * time.Millisecond)
		finalNoOut, err := adapter.FinalGraphView(&action.ExecutionResult{
			Graph:       actGraph,
			FinalStatus: action.ExecutionFailed,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"build[0]": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"build[1]": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"verify":   {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"cleanup":  {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
			},
		})
		require.NoError(t, err)
		finalByID := make(map[string]Node, len(finalNoOut.Nodes))
		for _, n := range finalNoOut.Nodes {
			finalByID[n.ID] = n
		}
		assert.Equal(t, []string{"build[0]", "build[1]"}, finalByID["emptyPost"].DependsOn)
		assert.Equal(t, []string{"build[0]", "build[1]"}, finalByID["verify"].DependsOn)
		assert.Equal(t, []string{"build[0]", "build[1]"}, finalByID["cleanup"].CrossSectionRefs)
		assert.Equal(t, "__outputs", finalNoOut.Nodes[len(finalNoOut.Nodes)-1].ID)
		assert.Equal(t, "Run Failed", finalNoOut.Nodes[len(finalNoOut.Nodes)-1].Label)
	})
}

func TestLiveActionAdapter_ReappliesRedactionAndConsistentExclusivePhases(t *testing.T) {
	t.Parallel()

	t.Run("reapplies RedactValue on cached resolver rows when run tracker learns credential later", func(t *testing.T) {
		t.Parallel()

		tracker := redact.NewTracker()
		rg := &resolver.Graph{
			Nodes: []*resolver.GraphNode{
				{Name: "cfg", Phase: 1, Type: resolver.TypeObject},
			},
		}
		rc := resolver.NewContext()
		rawCfg := map[string]any{
			"endpoint": "https://api.example.test",
			"token":    "dyn-action-secret-987654",
		}
		rc.SetResult("cfg", &resolver.ExecutionResult{
			Value:         rawCfg,
			Status:        resolver.ExecutionStatusSuccess,
			Phase:         1,
			TotalDuration: 4 * time.Millisecond,
		})

		adapter := NewLiveActionAdapter(nil, LiveOptions{
			Title:        "late-secret-demo",
			TickInterval: -1,
			RedactString: tracker.RedactString,
			RedactValue: func(v any) any {
				return redact.DisplayAny(v, nil, tracker)
			},
		})
		defer adapter.Close()

		wf := &action.Workflow{
			Actions: map[string]*action.Action{
				"deploy": {Name: "deploy", Provider: "exec"},
			},
		}
		adapter.SetResolverGraph(rg)
		adapter.SetWorkflowPreview(wf)
		adapter.SetResolverResults(rg, rc, map[string]any{"cfg": rawCfg}, ExecutionOptions{})

		// Before any credential is tracked, the non-sensitive resolver value is visible.
		beforeSnap := adapter.Snapshot().(*View)
		require.Len(t, beforeSnap.Nodes[0].Resolvers, 1)
		assert.Equal(t, "dyn-action-secret-987654", beforeSnap.Nodes[0].Resolvers[0].Value.(map[string]any)["token"])

		// An action resolves a credential matching the cached resolver field.
		tracker.Track("dyn-action-secret-987654")

		afterSnap := adapter.Snapshot().(*View)
		require.Len(t, afterSnap.Nodes[0].Resolvers, 1)
		assert.Equal(t, redact.RedactedPlaceholder, afterSnap.Nodes[0].Resolvers[0].Value.(map[string]any)["token"])
		assert.Equal(t, "https://api.example.test", afterSnap.Nodes[0].Resolvers[0].Value.(map[string]any)["endpoint"])

		actGraph, err := action.BuildGraph(context.Background(), wf, nil, &action.BuildGraphOptions{SkipInputMaterialization: true})
		require.NoError(t, err)
		adapter.LoadActionGraph(actGraph)

		now := time.Now()
		t0 := now.Add(-5 * time.Millisecond)
		finalV, err := adapter.FinalGraphView(&action.ExecutionResult{
			Graph:       actGraph,
			FinalStatus: action.ExecutionSucceeded,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"deploy": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
			},
		})
		require.NoError(t, err)
		require.Len(t, finalV.Nodes[0].Resolvers, 1)
		assert.Equal(t, redact.RedactedPlaceholder, finalV.Nodes[0].Resolvers[0].Value.(map[string]any)["token"])
	})

	t.Run("preserves consistent display phases for exclusive one-item forEach and build-docs roots", func(t *testing.T) {
		t.Parallel()

		rg := &resolver.Graph{
			Nodes: []*resolver.GraphNode{{Name: "targets", Phase: 1, Type: resolver.TypeArray}},
		}
		targetsExpr := celexp.Expression(`_.targets`)
		wf := &action.Workflow{
			Actions: map[string]*action.Action{
				"build": {
					Name:      "build",
					Provider:  "exec",
					Exclusive: []string{"build-docs"},
					ForEach: &spec.ForEachClause{
						In: &spec.ValueRef{Expr: &targetsExpr},
					},
				},
				"build-docs": {
					Name:      "build-docs",
					Provider:  "exec",
					Exclusive: []string{"build"},
				},
			},
		}

		adapter := NewLiveActionAdapter(nil, LiveOptions{Title: "excl-foreach", TickInterval: -1})
		defer adapter.Close()
		adapter.SetResolverGraph(rg)
		adapter.SetWorkflowPreview(wf)

		initV := adapter.InitialSnapshot().(*View)
		require.Len(t, initV.Nodes, 4)
		assert.Equal(t, "Resolvers", initV.Nodes[0].Label)
		assert.Equal(t, 1, initV.Nodes[0].Phase)
		assert.Equal(t, "build", initV.Nodes[1].ID)
		assert.Equal(t, 2, initV.Nodes[1].Phase)
		assert.Equal(t, "build-docs", initV.Nodes[2].ID)
		assert.Equal(t, 3, initV.Nodes[2].Phase)
		assert.Equal(t, "__summary", initV.Nodes[3].ID)
		assert.Equal(t, 4, initV.Nodes[3].Phase)

		resolverData := map[string]any{"targets": []any{"linux"}}
		lightGraph, err := action.BuildGraph(context.Background(), wf, resolverData, &action.BuildGraphOptions{
			SkipInputMaterialization: true,
		})
		require.NoError(t, err)
		// Expansion reverses lexical order ("build-docs" < "build[0]") in runtime ExecutionOrder.
		require.Equal(t, [][]string{{"build-docs"}, {"build[0]"}}, lightGraph.ExecutionOrder)

		adapter.LoadActionGraph(lightGraph)
		adapter.OnPhaseStart(0, []string{"build-docs"})
		adapter.OnPhaseStart(1, []string{"build[0]"})

		liveV := adapter.Snapshot().(*View)
		require.Len(t, liveV.Nodes, 4)
		assert.Equal(t, "build[0]", liveV.Nodes[1].ID)
		assert.Equal(t, 2, liveV.Nodes[1].Phase, "build[0] must stay in Phase 2 instead of collapsing into Phase 3")
		assert.Equal(t, "Action Phase 1", liveV.Nodes[1].Stage)
		assert.Equal(t, "build-docs", liveV.Nodes[2].ID)
		assert.Equal(t, 3, liveV.Nodes[2].Phase, "build-docs must stay in Phase 3")
		assert.Equal(t, "Action Phase 2", liveV.Nodes[2].Stage)
		assert.Equal(t, 4, liveV.Nodes[3].Phase)
		assert.Equal(t, "Summary", liveV.Nodes[3].Stage)

		fullGraph, err := action.BuildGraph(context.Background(), wf, resolverData, nil)
		require.NoError(t, err)
		now := time.Now()
		t0 := now.Add(-5 * time.Millisecond)
		finalV, err := adapter.FinalGraphView(&action.ExecutionResult{
			Graph:       fullGraph,
			FinalStatus: action.ExecutionSucceeded,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"build[0]":   {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"build-docs": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
			},
		})
		require.NoError(t, err)
		require.Len(t, finalV.Nodes, 4)
		assert.Equal(t, "build[0]", finalV.Nodes[1].ID)
		assert.Equal(t, 2, finalV.Nodes[1].Phase)
		assert.Equal(t, "Action Phase 1", finalV.Nodes[1].Stage)
		assert.Equal(t, "build-docs", finalV.Nodes[2].ID)
		assert.Equal(t, 3, finalV.Nodes[2].Phase)
		assert.Equal(t, "Action Phase 2", finalV.Nodes[2].Stage)
		assert.Equal(t, 4, finalV.Nodes[3].Phase)
		assert.Equal(t, "Summary", finalV.Nodes[3].Stage)
	})

	t.Run("preserves consistent display phases for input-only dependency combined with exclusive", func(t *testing.T) {
		t.Parallel()

		rg := &resolver.Graph{
			Nodes: []*resolver.GraphNode{{Name: "env", Phase: 1, Type: resolver.TypeString}},
		}
		setupRef := celexp.Expression(`__actions.setup.results.url`)
		wf := &action.Workflow{
			Actions: map[string]*action.Action{
				"setup": {
					Name:     "setup",
					Provider: "exec",
				},
				"migrate": {
					Name:      "migrate",
					Provider:  "exec",
					Exclusive: []string{"seed"},
					Inputs: map[string]*spec.ValueRef{
						"url": {Expr: &setupRef},
					},
				},
				"seed": {
					Name:      "seed",
					Provider:  "exec",
					Exclusive: []string{"migrate"},
				},
			},
		}

		adapter := NewLiveActionAdapter(nil, LiveOptions{Title: "excl-input-dep", TickInterval: -1})
		defer adapter.Close()
		adapter.SetResolverGraph(rg)
		adapter.SetWorkflowPreview(wf)

		phaseMap := func(v *View) map[string]int {
			m := make(map[string]int, len(v.Nodes))
			for _, n := range v.Nodes {
				m[n.ID] = n.Phase
			}
			return m
		}

		initPhases := phaseMap(adapter.InitialSnapshot().(*View))
		assert.Equal(t, map[string]int{
			"__resolvers": 1,
			"seed":        2,
			"setup":       2,
			"migrate":     3,
			"__summary":   4,
		}, initPhases)

		resolverData := map[string]any{"env": "dev"}
		lightGraph, err := action.BuildGraph(context.Background(), wf, resolverData, &action.BuildGraphOptions{
			SkipInputMaterialization: true,
		})
		require.NoError(t, err)
		adapter.LoadActionGraph(lightGraph)

		livePhases := phaseMap(adapter.Snapshot().(*View))
		assert.Equal(t, initPhases, livePhases, "lightweight graph handoff must not shift exclusive nodes")

		fullGraph, err := action.BuildGraph(context.Background(), wf, resolverData, nil)
		require.NoError(t, err)
		now := time.Now()
		t0 := now.Add(-5 * time.Millisecond)
		finalV, err := adapter.FinalGraphView(&action.ExecutionResult{
			Graph:       fullGraph,
			FinalStatus: action.ExecutionSucceeded,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"setup":   {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"seed":    {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"migrate": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
			},
		})
		require.NoError(t, err)
		assert.Equal(t, initPhases, phaseMap(finalV), "final graph must preserve identical display phases")
	})

	t.Run("refreshes elapsed timer on preview-backed runs after node callbacks finish until Finish", func(t *testing.T) {
		t.Parallel()

		rg := &resolver.Graph{
			Nodes: []*resolver.GraphNode{{Name: "r1", Phase: 1, Type: resolver.TypeString}},
		}
		wf := &action.Workflow{
			Actions: map[string]*action.Action{
				"act1": {Name: "act1", Provider: "exec"},
			},
			Outputs: map[string]*action.WorkflowOutput{
				"out": {},
			},
		}

		adapter := NewLiveActionAdapter(nil, LiveOptions{
			Title:        "timer-demo",
			TickInterval: 15 * time.Millisecond,
		})
		defer adapter.Close()
		adapter.SetResolverGraph(rg)
		adapter.SetWorkflowPreview(wf)
		adapter.Start()

		rcb := adapter.ResolverCallback()
		rcb.OnPhaseStart(1, []string{"r1"})
		rcb.OnResolverComplete("r1", 2*time.Millisecond)

		// Drain any buffered update from OnResolverComplete, then verify ticker keeps firing
		// during post-resolver deferred validation when no node status is "running".
		select {
		case <-adapter.Updates():
		default:
		}

		select {
		case snap := <-adapter.Updates():
			v, ok := snap.(*View)
			require.True(t, ok)
			assert.Equal(t, "running", v.Summary["status"])
		case <-time.After(500 * time.Millisecond):
			t.Fatal("expected ticker refresh while deferred resolver validation is in flight")
		}

		actGraph, err := action.BuildGraph(context.Background(), wf, nil, &action.BuildGraphOptions{SkipInputMaterialization: true})
		require.NoError(t, err)
		adapter.LoadActionGraph(actGraph)
		adapter.OnPhaseStart(0, []string{"act1"})
		adapter.OnActionStart("act1", "exec")
		adapter.OnActionComplete("act1", nil)

		// Drain callback snapshot, then verify ticker keeps firing while workflow outputs evaluate.
		select {
		case <-adapter.Updates():
		default:
		}

		select {
		case snap := <-adapter.Updates():
			v, ok := snap.(*View)
			require.True(t, ok)
			assert.Equal(t, "running", v.Summary["status"])
		case <-time.After(500 * time.Millisecond):
			t.Fatal("expected ticker refresh while workflow outputs are still evaluating")
		}

		adapter.Finish(&View{Title: "done", Summary: map[string]any{"status": "succeeded"}})
	})

	t.Run("refreshes non-preview resolver stage before LoadActionGraph and pauses once idle", func(t *testing.T) {
		t.Parallel()

		rg := &resolver.Graph{
			Nodes: []*resolver.GraphNode{{Name: "r1", Phase: 1, Type: resolver.TypeString}},
		}
		wf := &action.Workflow{
			Actions: map[string]*action.Action{
				"act1": {Name: "act1", Provider: "exec"},
			},
		}

		adapter := NewLiveActionAdapter(nil, LiveOptions{
			Title:        "non-preview-timer",
			TickInterval: 15 * time.Millisecond,
		})
		defer adapter.Close()
		adapter.SetResolverGraph(rg)
		adapter.Start()

		rcb := adapter.ResolverCallback()
		rcb.OnPhaseStart(1, []string{"r1"})
		rcb.OnResolverComplete("r1", 2*time.Millisecond)

		select {
		case <-adapter.Updates():
		default:
		}

		select {
		case snap := <-adapter.Updates():
			v, ok := snap.(*View)
			require.True(t, ok)
			assert.Equal(t, "running", v.Summary["status"])
		case <-time.After(500 * time.Millisecond):
			t.Fatal("expected ticker refresh before LoadActionGraph on non-preview resolver stage")
		}

		actGraph, err := action.BuildGraph(context.Background(), wf, nil, &action.BuildGraphOptions{SkipInputMaterialization: true})
		require.NoError(t, err)
		adapter.LoadActionGraph(actGraph)

		select {
		case <-adapter.Updates():
		default:
		}

		select {
		case <-adapter.Updates():
			t.Fatal("expected non-preview ticker to pause once LoadActionGraph completes with no running action")
		case <-time.After(60 * time.Millisecond):
		}
	})
}

func TestLiveActionAndResolverStageHeaders_SnapshotsLRAndTD(t *testing.T) {
	t.Parallel()

	t.Run("workflow with resolvers, multi-phase actions, multi-phase finally (including empty forEach), and summary/outputs", func(t *testing.T) {
		t.Parallel()

		rg := &resolver.Graph{
			Nodes: []*resolver.GraphNode{{Name: "items", Phase: 1, Type: resolver.TypeArray}},
		}
		wf := &action.Workflow{
			Actions: map[string]*action.Action{
				"build":  {Name: "build", Provider: "exec"},
				"deploy": {Name: "deploy", Provider: "exec", DependsOn: []string{"build"}},
			},
			Finally: map[string]*action.Action{
				"emptyCleanup": {Name: "emptyCleanup", Provider: "exec", ForEach: &spec.ForEachClause{}},
				"notify":       {Name: "notify", Provider: "http", DependsOn: []string{"emptyCleanup"}},
			},
		}

		adapter := NewLiveActionAdapter(nil, LiveOptions{Title: "stage-headers", TickInterval: -1})
		defer adapter.Close()
		adapter.SetResolverGraph(rg)
		adapter.SetWorkflowPreview(wf)

		actGraph := &action.Graph{
			Actions: map[string]*action.ExpandedAction{
				"build":  {Action: &action.Action{Name: "build", Provider: "exec"}, Section: "actions"},
				"deploy": {Action: &action.Action{Name: "deploy", Provider: "exec"}, Section: "actions", Dependencies: []string{"build"}},
				"notify": {Action: &action.Action{Name: "notify", Provider: "http"}, Section: "finally"},
			},
			ExecutionOrder: [][]string{{"build"}, {"deploy"}},
			FinallyOrder:   [][]string{{"notify"}},
		}
		adapter.LoadActionGraph(actGraph)

		now := time.Now()
		t0 := now.Add(-15 * time.Millisecond)
		fv, err := adapter.FinalGraphView(&action.ExecutionResult{
			Graph:       actGraph,
			FinalStatus: action.ExecutionSucceeded,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"build":  {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"deploy": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"notify": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
			},
		})
		require.NoError(t, err)
		require.Len(t, fv.Nodes, 6)

		stages := make([]string, 0, len(fv.Nodes))
		for _, n := range fv.Nodes {
			stages = append(stages, n.Stage)
		}
		assert.Equal(t, []string{
			"Resolvers",
			"Action Phase 1",
			"Action Phase 2",
			"Finally Phase 1",
			"Finally Phase 2",
			"Summary",
		}, stages)

		wideLR, err := kvx.Snapshot(fv,
			kvx.WithAppName("scafctl run solution"),
			kvx.WithDisplaySchemaJSON(SchemaJSON()),
			kvx.WithDimensions(340, 30),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Regexp(t, `Resolvers\s+->\s+Action Phase 1\s+->\s+Action Phase 2\s+->\s+Finally Phase 1\s+->\s+Finally Phase 2\s+->\s+Summary`, wideLR)
		assert.NotContains(t, wideLR, "Other")

		narrowTD, err := kvx.Snapshot(fv,
			kvx.WithAppName("scafctl run solution"),
			kvx.WithDisplaySchemaJSON(SchemaJSON()),
			kvx.WithDimensions(96, 52),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Contains(t, narrowTD, "Resolvers")
		assert.Contains(t, narrowTD, "Action Phase 1")
		assert.Contains(t, narrowTD, "Action Phase 2")
		assert.Contains(t, narrowTD, "Finally Phase 1")
		assert.Contains(t, narrowTD, "Finally Phase 2")
		assert.Contains(t, narrowTD, "Summary")
		assert.Contains(t, narrowTD, "▼")
	})

	t.Run("callback-only LiveActionAdapter upgrades single Finally to Finally Phase 1..2 and preserves nil-graph FinalGraphView", func(t *testing.T) {
		t.Parallel()

		adapter := NewLiveActionAdapter(nil, LiveOptions{Title: "cb-only", TickInterval: -1})
		defer adapter.Close()

		// Use "verify" (> "cleanA" lexically) to assert phase ordering rather than alphabetical ordering.
		adapter.OnPhaseStart(0, []string{"verify"})
		adapter.OnActionStart("verify", "")
		adapter.OnActionComplete("verify", nil)

		adapter.OnFinallyStart()
		adapter.OnPhaseStart(0, []string{"cleanA"})
		assert.Equal(t, "Finally", adapter.Snapshot().(*View).Nodes[1].Stage)

		adapter.OnPhaseStart(1, []string{"cleanB"})
		snap := adapter.Snapshot().(*View)
		require.Len(t, snap.Nodes, 3)
		assert.Equal(t, "verify", snap.Nodes[0].ID)
		assert.Equal(t, "Action Phase 1", snap.Nodes[0].Stage)
		assert.Equal(t, "cleanA", snap.Nodes[1].ID)
		assert.Equal(t, "Finally Phase 1", snap.Nodes[1].Stage)
		assert.Equal(t, "cleanB", snap.Nodes[2].ID)
		assert.Equal(t, "Finally Phase 2", snap.Nodes[2].Stage)

		now := time.Now()
		t0 := now.Add(-10 * time.Millisecond)
		fv, err := adapter.FinalGraphView(&action.ExecutionResult{
			FinalStatus: action.ExecutionSucceeded,
			StartTime:   t0,
			EndTime:     now,
			Actions: map[string]*action.ActionResult{
				"verify": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"cleanA": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
				"cleanB": {Status: action.StatusSucceeded, StartTime: &t0, EndTime: &now},
			},
		})
		require.NoError(t, err)
		require.Len(t, fv.Nodes, 4)
		assert.Equal(t, "verify", fv.Nodes[0].ID)
		assert.Equal(t, "Action Phase 1", fv.Nodes[0].Stage)
		assert.Equal(t, "cleanA", fv.Nodes[1].ID)
		assert.Equal(t, "Finally Phase 1", fv.Nodes[1].Stage)
		assert.Equal(t, "cleanB", fv.Nodes[2].ID)
		assert.Equal(t, "Finally Phase 2", fv.Nodes[2].Stage)
		assert.Equal(t, "__summary", fv.Nodes[3].ID)
		assert.Equal(t, "Summary", fv.Nodes[3].Stage)
	})

	t.Run("LiveResolverAdapter keeps Phase 1..K headers unchanged in LR and TD snapshots", func(t *testing.T) {
		t.Parallel()

		rg := &resolver.Graph{
			Nodes: []*resolver.GraphNode{
				{Name: "env", Phase: 1, Type: resolver.TypeString},
				{Name: "url", Phase: 2, Type: resolver.TypeString, Dependencies: []resolver.GraphDependency{{Resolver: "env"}}},
			},
		}
		adapter := NewLiveResolverAdapter(rg, LiveOptions{Title: "res-only", TickInterval: -1})
		defer adapter.Close()

		rc := resolver.NewContext()
		rc.SetResult("env", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, Phase: 1, Value: "prod"})
		rc.SetResult("url", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, Phase: 2, Value: "https://example.invalid"})
		fv, err := adapter.FinalGraphView(rc, map[string]any{"env": "prod", "url": "https://example.invalid"}, ExecutionOptions{})
		require.NoError(t, err)

		wideLR, err := kvx.Snapshot(fv,
			kvx.WithAppName("scafctl run resolver"),
			kvx.WithDisplaySchemaJSON(SchemaJSON()),
			kvx.WithDimensions(180, 26),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Regexp(t, `Phase 1\s+->\s+Phase 2\s+->\s+Phase 3`, wideLR)
		assert.NotContains(t, wideLR, "Action Phase")

		narrowTD, err := kvx.Snapshot(fv,
			kvx.WithAppName("scafctl run resolver"),
			kvx.WithDisplaySchemaJSON(SchemaJSON()),
			kvx.WithDimensions(58, 34),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Contains(t, narrowTD, "Phase 1")
		assert.Contains(t, narrowTD, "Phase 2")
		assert.Contains(t, narrowTD, "Phase 3")
		assert.Contains(t, narrowTD, "▼")
		assert.NotContains(t, narrowTD, "Action Phase")
	})
}
