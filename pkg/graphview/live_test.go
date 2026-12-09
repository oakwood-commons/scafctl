// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package graphview

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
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
		Mode:         LiveModeGraph,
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

func TestLiveActionAdapter_PlanAndGraphLifecycleWithStreams(t *testing.T) {
	t.Parallel()

	for _, mode := range []LiveMode{LiveModePlan, LiveModeGraph} {
		t.Run(string(mode), func(t *testing.T) {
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
				Mode:                  mode,
				TickInterval:          20 * time.Millisecond,
				StreamPublishInterval: -1,
				RedactString: func(s string) string {
					return strings.ReplaceAll(s, "SECRET_TOKEN", redact.RedactedPlaceholder)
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
			switch mode {
			case LiveModeGraph:
				view, ok := snap.(*View)
				require.True(t, ok)
				require.Len(t, view.Nodes, 3)
				assert.Equal(t, 1, view.Nodes[0].Phase)
				assert.Equal(t, "succeeded", view.Nodes[0].Status)
				assert.Contains(t, view.Nodes[0].Output, "compiling binary with "+redact.RedactedPlaceholder)
				assert.NotContains(t, view.Nodes[0].Output, "SECRET_TOKEN")
				assert.Equal(t, 2, view.Nodes[1].Phase)
				assert.Equal(t, "failed", view.Nodes[1].Status)
				assert.NotContains(t, view.Nodes[1].Error, "SECRET_TOKEN")
				assert.Equal(t, "skipped", view.Nodes[2].Status)
				assert.Equal(t, 3, view.Nodes[2].Phase)
			case LiveModePlan:
				steps, ok := snap.([]LiveStep)
				require.True(t, ok)
				require.Len(t, steps, 3)
				assert.Equal(t, 1, steps[0].Phase)
				assert.Equal(t, "succeeded", steps[0].Status)
				assert.Contains(t, steps[0].OutputPreview, redact.RedactedPlaceholder)
				assert.Equal(t, 2, steps[1].Phase)
				assert.Equal(t, "failed", steps[1].Status)
				assert.Equal(t, 3, steps[2].Phase)
				assert.Equal(t, "skipped", steps[2].Status)
			}

			// FinalGraphView enriches with captured outputs and redacted workflow outputs.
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
				},
			}
			finalGraph, err := adapter.FinalGraphView(finalRes)
			require.NoError(t, err)
			require.NotNil(t, finalGraph.Summary)
			outputsMap, ok := finalGraph.Summary["outputs"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, "https://example.invalid", outputsMap["url"])
			assert.Equal(t, redact.RedactedPlaceholder, outputsMap["secret"])
			assert.Contains(t, finalGraph.Nodes[0].Output, "compiling binary")

			adapter.Finish(finalGraph)
			// Channel must close cleanly after delivering the final payload.
			var drained any
			for v := range adapter.Updates() {
				drained = v
			}
			assert.Same(t, finalGraph, drained)
		})
	}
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
		Mode:         LiveModeGraph,
		TickInterval: -1,
	})
	defer adapter.Close()

	initView, ok := adapter.InitialSnapshot().(*View)
	require.True(t, ok)
	require.Len(t, initView.Nodes, 2)
	assert.Equal(t, "pending", initView.Nodes[0].Status)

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

	finalPayload := map[string]any{"env": "dev"}
	adapter.Finish(finalPayload)

	var last any
	for msg := range adapter.Updates() {
		last = msg
	}
	assert.Equal(t, finalPayload, last)
}

func TestLiveSteps_TransitionsInKvx(t *testing.T) {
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
		Title:        "transition-demo",
		Mode:         LiveModePlan,
		TickInterval: -1,
	})

	// Snapshot of live steps renders the pending step row.
	snapOut, err := kvx.Snapshot(adapter.InitialSnapshot(),
		kvx.WithAppName("scafctl run solution"),
		kvx.WithDimensions(120, 24),
		kvx.WithNoColor(true),
	)
	require.NoError(t, err)
	assert.Contains(t, snapOut, "build")
	assert.Contains(t, snapOut, "pending")

	// Headless Bubble Tea run verifying live -> final results (with outputs) transition
	// and clean immediate quit via 'q'.
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	var sawFinalView atomic.Bool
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
		adapter.Finish(map[string]any{
			"status":   "succeeded",
			"duration": "60ms",
			"actions": map[string]any{
				"build": map[string]any{"status": "succeeded"},
			},
			"outputs": map[string]any{
				"endpoint": "https://service.local",
			},
		})
	}()

	err = kvx.View(adapter.InitialSnapshot(),
		kvx.WithInteractive(true),
		kvx.WithNoColor(true),
		kvx.WithDimensions(120, 26),
		kvx.WithUpdates(adapter.Updates()),
		kvx.WithProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(pr),
			tea.WithWindowSize(120, 26),
			tea.WithFilter(func(m tea.Model, msg tea.Msg) tea.Msg {
				if v := m.View().Content; strings.Contains(v, "outputs") && strings.Contains(v, "succeeded") {
					if sawFinalView.CompareAndSwap(false, true) {
						sendQuit()
					}
				}
				return msg
			}),
		),
	)
	sendQuit()
	require.NoError(t, err)
	assert.True(t, sawFinalView.Load(), "expected kvx TUI to transition in-place from []LiveStep to final results containing outputs")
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
		Mode:         LiveModeGraph,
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
	require.Len(t, resView.Nodes, 3)
	for _, n := range resView.Nodes {
		if n.ID == "cfg" {
			assert.Equal(t, "failed", n.Status)
			assert.Empty(t, n.Error, "in-flight resolver failure must omit raw error text prior to post-execution redaction")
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
	require.Len(t, view.Nodes, 3)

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
		Mode:         LiveModeGraph,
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
		Mode:  LiveModeGraph,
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
	require.Len(t, fv.Nodes, 1)
	assert.NotContains(t, fv.Nodes[0].Output, "42")
	assert.Contains(t, fv.Nodes[0].Output, redact.RedactedPlaceholder)
	outputs, ok := fv.Summary["outputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, redact.RedactedPlaceholder, outputs["pin"])
	assert.NotContains(t, fmt.Sprint(outputs["echo"]), "42")
}
