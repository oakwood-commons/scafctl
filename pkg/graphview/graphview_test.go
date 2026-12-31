// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package graphview

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/charmbracelet/lipgloss"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSchemaJSON_ParsesWithGraphAndDetail(t *testing.T) {
	t.Parallel()

	hints, ds, err := tui.ParseSchemaWithDisplay(SchemaJSON())
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Graph)
	require.NotNil(t, ds.Detail)

	assert.Equal(t, "nodes", ds.Graph.NodesField)
	assert.Equal(t, "id", ds.Graph.IDField)
	assert.Equal(t, "label", ds.Graph.LabelField)
	assert.Equal(t, "phase", ds.Graph.PhaseField)
	assert.Equal(t, "stage", ds.Graph.StageLabelField)
	assert.Equal(t, "dependsOn", ds.Graph.DependsOnField)
	assert.Equal(t, "status", ds.Graph.StatusField)
	assert.Equal(t, "subtitle", ds.Graph.SubtitleField)
	assert.Equal(t, "status", hints["status"].Format)
	assert.Equal(t, "duration", hints["duration"].Format)
	assert.Equal(t, []string{"subtitle", "stage"}, ds.Detail.HiddenFields)
	require.GreaterOrEqual(t, len(ds.Detail.Sections), 3)
	assert.Equal(t, "Overview", ds.Detail.Sections[0].Title)
	assert.Equal(t, "Resolvers", ds.Detail.Sections[1].Title)
	assert.Equal(t, "table", ds.Detail.Sections[1].Layout)
	assert.Equal(t, []string{"resolvers"}, ds.Detail.Sections[1].Fields)
	assert.Equal(t, []string{"name", "phase", "status", "duration", "value"}, ds.Detail.Sections[1].ColumnOrder)
	assert.Equal(t, "Outputs", ds.Detail.Sections[2].Title)
	assert.Equal(t, "table", ds.Detail.Sections[2].Layout)
	assert.Equal(t, []string{"outputs"}, ds.Detail.Sections[2].Fields)
	assert.Equal(t, []string{"name", "value"}, ds.Detail.Sections[2].ColumnOrder)

	sectionsByTitle := make(map[string]struct {
		layout string
		fields []string
	}, len(ds.Detail.Sections))
	for _, sec := range ds.Detail.Sections {
		sectionsByTitle[sec.Title] = struct {
			layout string
			fields []string
		}{layout: sec.Layout, fields: sec.Fields}
	}
	assert.Equal(t, "table", sectionsByTitle["Value"].layout)
	assert.Equal(t, []string{"value"}, sectionsByTitle["Value"].fields)
	assert.Equal(t, "table", sectionsByTitle["Inputs"].layout)
	assert.Equal(t, []string{"inputs", "deferredInputs"}, sectionsByTitle["Inputs"].fields)
}

func TestSchemaJSON_DetailHidesSubtitleAndRendersTableValueAndInputs(t *testing.T) {
	t.Parallel()

	view := &View{
		Title: "Detail Render Check",
		Nodes: []Node{
			{
				ID:       "config",
				Label:    "config",
				Kind:     "action",
				Phase:    1,
				Stage:    "Action Phase 1",
				Status:   "succeeded",
				Duration: "135ms",
				Subtitle: "unique-subtitle-marker",
				Value: map[string]any{
					"host": "db.internal",
					"port": 5432,
				},
				Inputs: map[string]any{
					"env": "staging",
				},
			},
		},
	}

	out, err := kvx.Snapshot(view,
		kvx.WithDisplaySchemaJSON(SchemaJSON()),
		kvx.WithDimensions(120, 28),
		kvx.WithNoColor(true),
	)
	require.NoError(t, err)
	assert.Contains(t, out, "Action Phase 1", "graph canvas should render stage header")
	assert.Contains(t, out, "unique-subtitle-marker", "graph card should keep rendering subtitle")
	assert.NotContains(t, out, "Summary  unique-subtitle-marker", "hiddenFields should suppress trailing Summary detail row")
	assert.NotContains(t, out, "Other", "hiddenFields should suppress Other detail section for stage")
	assert.Contains(t, out, "db.internal")
	assert.Contains(t, out, "staging")
}

func TestNormalizeStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{"success", "succeeded"},
		{"SUCCESS", "succeeded"},
		{"succeeded", "succeeded"},
		{"partial-success", "warning"},
		{"partial_success", "warning"},
		{"PARTIAL-SUCCESS", "warning"},
		{"failed", "failed"},
		{"error", "failed"},
		{"skipped", "skipped"},
		{"running", "running"},
		{"pending", "pending"},
		{"custom", "custom"},
		{"", ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, NormalizeStatus(tt.in))
	}
}

func TestFromResolverGraph(t *testing.T) {
	t.Parallel()

	t.Run("nil graph", func(t *testing.T) {
		t.Parallel()
		view := FromResolverGraph(nil)
		require.NotNil(t, view)
		assert.Empty(t, view.Nodes)
	})

	t.Run("multi-phase dependency graph", func(t *testing.T) {
		t.Parallel()
		graph := &resolver.Graph{
			Nodes: []*resolver.GraphNode{
				{
					Name:        "url",
					Type:        resolver.TypeString,
					Phase:       2,
					Conditional: true,
					Dependencies: []resolver.GraphDependency{
						{Resolver: "host"},
						{Resolver: "env"},
						{Resolver: "env"},
					},
				},
				{Name: "env", Type: resolver.TypeString, Phase: 1},
				{Name: "host", Type: resolver.TypeString, Phase: 1},
				nil,
			},
			Stats: &resolver.GraphStats{
				TotalResolvers: 3,
				TotalPhases:    2,
				MaxParallelism: 2,
				CriticalPath:   []string{"env", "url"},
				CriticalDepth:  2,
			},
		}

		view := FromResolverGraph(graph)
		require.Len(t, view.Nodes, 3)
		assert.Equal(t, "env", view.Nodes[0].ID)
		assert.Equal(t, 1, view.Nodes[0].Phase)
		assert.Empty(t, view.Nodes[0].Stage, "resolver graph nodes must leave Stage empty so Phase N headers are preserved")
		assert.True(t, view.Nodes[0].OnCriticalPath)
		assert.Equal(t, "host", view.Nodes[1].ID)
		assert.False(t, view.Nodes[1].OnCriticalPath)
		assert.Equal(t, "url", view.Nodes[2].ID)
		assert.Equal(t, 2, view.Nodes[2].Phase)
		assert.Equal(t, []string{"env", "host"}, view.Nodes[2].DependsOn)
		assert.True(t, view.Nodes[2].Conditional)
		assert.True(t, view.Nodes[2].OnCriticalPath)
		assert.Contains(t, view.Nodes[2].Subtitle, "conditional")
		assert.Contains(t, view.Nodes[2].Subtitle, "critical")

		// Verify rendering through kvx FormatGraph.
		root, err := core.LoadObject(view)
		require.NoError(t, err)
		_, ds, err := tui.ParseSchemaWithDisplay(SchemaJSON())
		require.NoError(t, err)
		out := tui.Render(root, tui.FormatGraph, tui.TableOptions{
			Width:   100,
			NoColor: true,
			Schema:  ds,
		})
		assert.Contains(t, out, "Phase 1")
		assert.Contains(t, out, "Phase 2")
		assert.Contains(t, out, "env")
		assert.Contains(t, out, "url")
		assert.Contains(t, out, "dependsOn: env, host")
	})
}

func TestFromResolverExecution(t *testing.T) {
	t.Parallel()

	graph := &resolver.Graph{
		Nodes: []*resolver.GraphNode{
			{Name: "credSecret", Type: resolver.TypeString, Phase: 1},
			{Name: "specSecret", Type: resolver.TypeString, Phase: 1},
			{Name: "internalDep", Type: resolver.TypeString, Phase: 1},
			{Name: "failing", Type: resolver.TypeString, Phase: 2, Dependencies: []resolver.GraphDependency{{Resolver: "credSecret"}}},
		},
	}

	execCtx := resolver.NewContext()
	execCtx.SetResult("credSecret", &resolver.ExecutionResult{
		Value:             "raw-cred-must-not-leak",
		Status:            resolver.ExecutionStatusSuccess,
		Phase:             1,
		TotalDuration:     25 * time.Millisecond,
		Provider:          "secret",
		ProviderCallCount: 1,
		CredentialBacked:  true,
		ValueSizeBytes:    22,
	})
	execCtx.SetResult("specSecret", &resolver.ExecutionResult{
		Value:             "raw-pin-9876",
		Status:            resolver.ExecutionStatusSuccess,
		Phase:             1,
		TotalDuration:     15 * time.Millisecond,
		Provider:          "static",
		ProviderCallCount: 1,
		CredentialBacked:  false,
		ValueSizeBytes:    12,
	})
	execCtx.SetResult("internalDep", &resolver.ExecutionResult{
		Value:             "internal-only",
		Status:            resolver.ExecutionStatusSuccess,
		Phase:             1,
		TotalDuration:     10 * time.Millisecond,
		Provider:          "static",
		ProviderCallCount: 1,
		ValueSizeBytes:    13,
	})
	execCtx.SetResult("failing", &resolver.ExecutionResult{
		Status:            resolver.ExecutionStatusFailed,
		Phase:             2,
		TotalDuration:     100 * time.Millisecond,
		Provider:          "http",
		ProviderCallCount: 2,
		Error:             errors.New("request failed with raw-pin-9876"),
		FailedAttempts: []resolver.ProviderAttempt{
			{Provider: "http", SourceStep: 0, Error: "bearer raw-cred-must-not-leak rejected", Duration: 50 * time.Millisecond, Timestamp: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		},
	})

	redacted := map[string]any{
		"credSecret": "<redacted>",
		"specSecret": "<redacted>",
	}

	opts := ExecutionOptions{
		SensitiveNames: map[string]bool{"credSecret": true, "specSecret": true},
		ShowSensitive:  false,
		RedactString: func(s string) string {
			s = strings.ReplaceAll(s, "raw-pin-9876", "[REDACTED]")
			return strings.ReplaceAll(s, "raw-cred-must-not-leak", "[REDACTED]")
		},
	}

	view := FromResolverExecution(graph, execCtx, redacted, opts)
	require.Len(t, view.Nodes, 4)

	byID := make(map[string]Node, len(view.Nodes))
	for _, n := range view.Nodes {
		byID[n.ID] = n
	}

	credNode := byID["credSecret"]
	assert.Empty(t, credNode.Stage)
	assert.Equal(t, "succeeded", credNode.Status)
	assert.Equal(t, "<redacted>", credNode.Value)
	assert.True(t, credNode.Sensitive)
	assert.Equal(t, int64(0), credNode.ValueSizeBytes)
	assert.NotEmpty(t, credNode.Duration)

	specNode := byID["specSecret"]
	assert.True(t, specNode.Sensitive, "spec-declared sensitive resolver must be marked sensitive")
	assert.Equal(t, int64(0), specNode.ValueSizeBytes, "sensitive resolver byte size must be zeroed unless ShowSensitive is set")

	internalNode := byID["internalDep"]
	assert.Nil(t, internalNode.Value)
	assert.Equal(t, int64(0), internalNode.ValueSizeBytes, "omitted resolver must not expose ValueSizeBytes")

	failNode := byID["failing"]
	assert.Equal(t, "failed", failNode.Status)
	assert.Equal(t, "request failed with [REDACTED]", failNode.Error)
	require.Len(t, failNode.FailedAttempts, 1)
	assert.Equal(t, "http", failNode.FailedAttempts[0].Provider)
	assert.Equal(t, "bearer [REDACTED] rejected", failNode.FailedAttempts[0].Error)
}

func TestFromActionExecutionAndDryRunAndFilterWhere(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(150 * time.Millisecond)
	graph := &action.Graph{
		ExecutionOrder: [][]string{{"build"}, {"deploy"}},
		FinallyOrder:   [][]string{{"cleanup"}},
		Actions: map[string]*action.ExpandedAction{
			"build":   {Action: &action.Action{Name: "build", Provider: "exec"}, ExpandedName: "build", Section: "actions"},
			"deploy":  {Action: &action.Action{Name: "deploy", Provider: "exec"}, ExpandedName: "deploy", Section: "actions", Dependencies: []string{"build"}},
			"cleanup": {Action: &action.Action{Name: "cleanup", Provider: "exec"}, ExpandedName: "cleanup", Section: "finally"},
			"orphan":  {Action: &action.Action{Name: "orphan", Provider: "exec"}, ExpandedName: "orphan", Section: "finally"},
		},
	}

	result := &action.ExecutionResult{
		Graph: graph,
		Actions: map[string]*action.ActionResult{
			"build":   {Status: action.StatusSucceeded, Provider: "exec", StartTime: &start, EndTime: &end},
			"deploy":  {Status: action.StatusFailed, Provider: "exec", StartTime: &start, EndTime: &end, Error: "secret-tok failed"},
			"cleanup": {Status: action.StatusSucceeded, Provider: "exec", StartTime: &start, EndTime: &end},
		},
	}

	execView := FromActionExecution(nil, result, func(s string) string {
		return strings.ReplaceAll(s, "secret-tok", "[REDACTED]")
	})
	require.Len(t, execView.Nodes, 4)
	assert.Equal(t, "build", execView.Nodes[0].ID)
	assert.Equal(t, 1, execView.Nodes[0].Phase)
	assert.Equal(t, "Action Phase 1", execView.Nodes[0].Stage)
	assert.Equal(t, "succeeded", execView.Nodes[0].Status)
	assert.Equal(t, "deploy", execView.Nodes[1].ID)
	assert.Equal(t, 2, execView.Nodes[1].Phase)
	assert.Equal(t, "Action Phase 2", execView.Nodes[1].Stage)
	assert.Equal(t, "[REDACTED] failed", execView.Nodes[1].Error)
	// Orphan finally action must land after main phases (phase 3), not Phase 1.
	assert.Equal(t, 3, execView.Nodes[2].Phase)
	assert.Equal(t, "Finally", execView.Nodes[2].Stage)
	assert.Equal(t, 3, execView.Nodes[3].Phase)
	assert.Equal(t, "Finally", execView.Nodes[3].Stage)

	// Nil-graph fallback still populates 1-based Action Phase 1 stage label.
	nilGraphView := FromActionExecution(nil, &action.ExecutionResult{
		Actions: map[string]*action.ActionResult{
			"build": {Status: action.StatusSucceeded, Provider: "exec"},
		},
	}, nil)
	require.Len(t, nilGraphView.Nodes, 1)
	assert.Equal(t, 1, nilGraphView.Nodes[0].Phase)
	assert.Equal(t, "Action Phase 1", nilGraphView.Nodes[0].Stage)

	// FilterWhere filters graph nodes while preserving View wrapper.
	filtered, err := FilterWhere(execView, `_.status == "failed"`)
	require.NoError(t, err)
	require.Len(t, filtered.Nodes, 1)
	assert.Equal(t, "deploy", filtered.Nodes[0].ID)

	// FromDryRunReport converts WhatIfAction dependencies and offsets multi-phase finally chains
	// strictly past all main phases (even when the finally chain is longer than the main chain).
	report := &dryrun.Report{
		DryRun:       true,
		Solution:     "release",
		Version:      "1.0.0",
		TotalActions: 4,
		TotalPhases:  1,
		ActionPlan: []dryrun.WhatIfAction{
			{Name: "build", Provider: "exec", Phase: 1, Section: "actions", WhatIf: "Would build binary"},
			{Name: "canary", Provider: "exec", Phase: 1, Section: "actions", When: "false", WhenSkipped: true, WhatIf: "Would be skipped"},
			{Name: "notify", Provider: "http", Phase: 1, Section: "finally", WhatIf: "Would post status"},
			{Name: "archive", Provider: "exec", Phase: 2, Section: "finally", Dependencies: []string{"notify"}, WhatIf: "Would archive logs"},
		},
	}
	dryView := FromDryRunReport(report)
	require.Len(t, dryView.Nodes, 4)
	assert.Equal(t, 3, dryView.Summary["totalPhases"])
	assert.Equal(t, "build", dryView.Nodes[0].ID)
	assert.Equal(t, 1, dryView.Nodes[0].Phase)
	assert.Equal(t, "Action Phase 1", dryView.Nodes[0].Stage)
	assert.Equal(t, "canary", dryView.Nodes[1].ID)
	assert.Equal(t, "Action Phase 1", dryView.Nodes[1].Stage)
	assert.Equal(t, "skipped", dryView.Nodes[1].Status)
	assert.Contains(t, dryView.Nodes[1].Subtitle, "skipped")
	assert.Equal(t, "notify", dryView.Nodes[2].ID)
	assert.Equal(t, 2, dryView.Nodes[2].Phase)
	assert.Equal(t, "Finally Phase 1", dryView.Nodes[2].Stage)
	assert.Equal(t, "Would post status", dryView.Nodes[2].WouldDo)
	assert.Equal(t, "archive", dryView.Nodes[3].ID)
	assert.Equal(t, 3, dryView.Nodes[3].Phase)
	assert.Equal(t, "Finally Phase 2", dryView.Nodes[3].Stage)
	assert.Equal(t, []string{"notify"}, dryView.Nodes[3].DependsOn)
}

func TestFromActionGraph(t *testing.T) {
	t.Parallel()

	t.Run("nil graph", func(t *testing.T) {
		t.Parallel()
		view := FromActionGraph(nil)
		require.NotNil(t, view)
		assert.Empty(t, view.Nodes)
	})

	t.Run("main and finally phases", func(t *testing.T) {
		t.Parallel()
		graph := &action.Graph{
			ExecutionOrder: [][]string{
				{"build"},
				{"deploy[0]", "skippedStep"},
			},
			FinallyOrder: [][]string{
				{"cleanup"},
			},
			Actions: map[string]*action.ExpandedAction{
				"build": {
					Action:             &action.Action{Name: "build", Call: "ci/build"},
					ExpandedName:       "build",
					Section:            "actions",
					MaterializedInputs: map[string]any{"command": "go build"},
				},
				"deploy[0]": {
					Action:          &action.Action{Name: "deploy", Provider: "exec"},
					ExpandedName:    "deploy[0]",
					Section:         "actions",
					Dependencies:    []string{"build"},
					ForEachMetadata: &action.ForEachExpansionMetadata{ExpandedFrom: "deploy", Index: 0},
					DeferredInputs:  map[string]*action.DeferredValue{"artifact": {}},
				},
				"skippedStep": {
					Action:       &action.Action{Name: "skippedStep", Provider: "exec", When: &spec.Condition{}},
					ExpandedName: "skippedStep",
					Section:      "actions",
					Dependencies: []string{"build"},
					WhenSkipped:  true,
				},
				"cleanup": {
					Action:           &action.Action{Name: "cleanup", Provider: "exec"},
					ExpandedName:     "cleanup",
					Section:          "finally",
					CrossSectionRefs: []string{"deploy[0]"},
				},
			},
		}

		view := FromActionGraph(graph)
		require.Len(t, view.Nodes, 4)

		assert.Equal(t, "build", view.Nodes[0].ID)
		assert.Equal(t, 1, view.Nodes[0].Phase)
		assert.Equal(t, "Action Phase 1", view.Nodes[0].Stage)
		assert.Equal(t, "action", view.Nodes[0].Kind)
		assert.Equal(t, "call:ci/build", view.Nodes[0].Provider)

		assert.Equal(t, "deploy[0]", view.Nodes[1].ID)
		assert.Equal(t, 2, view.Nodes[1].Phase)
		assert.Equal(t, "Action Phase 2", view.Nodes[1].Stage)
		assert.Equal(t, "deploy", view.Nodes[1].ForEachFrom)
		assert.Equal(t, []string{"artifact"}, view.Nodes[1].DeferredInputs)

		assert.Equal(t, "skippedStep", view.Nodes[2].ID)
		assert.Equal(t, 2, view.Nodes[2].Phase)
		assert.Equal(t, "Action Phase 2", view.Nodes[2].Stage)
		assert.Equal(t, "skipped", view.Nodes[2].Status)
		assert.True(t, view.Nodes[2].Conditional)

		assert.Equal(t, "cleanup", view.Nodes[3].ID)
		assert.Equal(t, 3, view.Nodes[3].Phase)
		assert.Equal(t, "Finally", view.Nodes[3].Stage)
		assert.Equal(t, "finally", view.Nodes[3].Kind)
		assert.Equal(t, []string{"deploy[0]"}, view.Nodes[3].CrossSectionRefs)
		assert.Contains(t, view.Nodes[3].Subtitle, "finally")

		// Verify rendered kvx snapshot displays explicit Action Phase / Finally headers in both LR and TD layouts.
		wideSnap, err := kvx.Snapshot(view,
			kvx.WithAppName("scafctl render solution"),
			kvx.WithDisplaySchemaJSON(SchemaJSON()),
			kvx.WithDimensions(180, 28),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Regexp(t, `Action Phase 1\s+->\s+Action Phase 2\s+->\s+Finally`, wideSnap)
		assert.Contains(t, wideSnap, "dependsOn: build")

		narrowSnap, err := kvx.Snapshot(view,
			kvx.WithAppName("scafctl render solution"),
			kvx.WithDisplaySchemaJSON(SchemaJSON()),
			kvx.WithDimensions(58, 34),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Contains(t, narrowSnap, "Action Phase 1")
		assert.Contains(t, narrowSnap, "Action Phase 2")
		assert.Contains(t, narrowSnap, "Finally")
		assert.Contains(t, narrowSnap, "▼")
	})
}

func TestGraphView_FooterNavigationHints(t *testing.T) {
	// Not parallelized: direct tui.RenderSnapshot mutates package-level kvx expression state.
	graph := &action.Graph{
		ExecutionOrder: [][]string{{"build"}, {"deploy"}},
		Actions: map[string]*action.ExpandedAction{
			"build":  {Action: &action.Action{Name: "build", Provider: "exec"}, ExpandedName: "build", Section: "actions"},
			"deploy": {Action: &action.Action{Name: "deploy", Provider: "exec"}, ExpandedName: "deploy", Section: "actions", Dependencies: []string{"build"}},
		},
	}
	view := FromActionGraph(graph)
	root, err := core.LoadObject(view)
	require.NoError(t, err)
	_, ds, err := tui.ParseSchemaWithDisplay(SchemaJSON())
	require.NoError(t, err)

	cfg := tui.DefaultConfig()
	cfg.AppName = "scafctl render solution"
	cfg.Width = 140
	cfg.Height = 24
	cfg.NoColor = true
	cfg.DisplaySchema = ds
	snap := tui.RenderSnapshot(root, cfg)
	assert.Contains(t, snap, "←/→ phase")
	assert.Contains(t, snap, "↑/↓ node")
}

func TestFromSnapshot(t *testing.T) {
	t.Parallel()

	t.Run("nil snapshot", func(t *testing.T) {
		t.Parallel()
		view := FromSnapshot(nil)
		require.NotNil(t, view)
		assert.Empty(t, view.Nodes)
	})

	t.Run("multi-phase snapshot", func(t *testing.T) {
		t.Parallel()
		snap := &resolver.Snapshot{
			Metadata: resolver.SnapshotMetadata{
				Solution:      "demo-app",
				Version:       "1.2.3",
				Status:        "failed",
				TotalDuration: "450ms",
			},
			Phases: []resolver.SnapshotPhase{
				{Phase: 1, Duration: "50ms", Resolvers: []string{"env"}},
				{Phase: 2, Duration: "400ms", Resolvers: []string{"api"}},
			},
			Resolvers: map[string]*resolver.SnapshotResolver{
				"env": {Status: "success", Phase: 1, Duration: "50ms", ProviderCalls: 1, Value: "prod"},
				"api": {
					Status:        "failed",
					Phase:         0, // falls back to Phases slice -> 2
					Duration:      "400ms",
					ProviderCalls: 2,
					Error:         "502 bad gateway",
					FailedAttempts: []resolver.SnapshotFailedAttempt{
						{Provider: "http", Error: "502 bad gateway", Duration: "200ms"},
					},
				},
				"nilEntry": nil,
			},
		}

		view := FromSnapshot(snap)
		assert.Equal(t, "demo-app (v1.2.3)", view.Title)
		require.Len(t, view.Nodes, 2)
		assert.Equal(t, "env", view.Nodes[0].ID)
		assert.Equal(t, 1, view.Nodes[0].Phase)
		assert.Empty(t, view.Nodes[0].Stage, "resolver graph nodes must leave Stage empty so Phase N headers are preserved")
		assert.Equal(t, "succeeded", view.Nodes[0].Status)
		assert.Equal(t, "api", view.Nodes[1].ID)
		assert.Equal(t, 2, view.Nodes[1].Phase)
		assert.Equal(t, "failed", view.Nodes[1].Status)
		assert.Equal(t, "502 bad gateway", view.Nodes[1].Error)
		require.Len(t, view.Nodes[1].FailedAttempts, 1)
	})
}

func TestGraphView_ResizeSnapshots(t *testing.T) {
	t.Parallel()

	snap := &resolver.Snapshot{
		Metadata: resolver.SnapshotMetadata{
			Solution:      "resize-demo",
			Version:       "1.0.0",
			Status:        "success",
			TotalDuration: "320ms",
		},
		Phases: []resolver.SnapshotPhase{
			{Phase: 1, Duration: "100ms", Resolvers: []string{"env", "region"}},
			{Phase: 2, Duration: "220ms", Resolvers: []string{"endpoint"}},
		},
		Resolvers: map[string]*resolver.SnapshotResolver{
			"env":      {Status: "success", Phase: 1, Duration: "80ms", ProviderCalls: 1, Value: "prod"},
			"region":   {Status: "success", Phase: 1, Duration: "100ms", ProviderCalls: 1, Value: "us-east-1"},
			"endpoint": {Status: "failed", Phase: 2, Duration: "220ms", ProviderCalls: 2, Error: "dial tcp timeout"},
		},
	}

	view := FromSnapshot(snap)
	sizes := []struct {
		name   string
		width  int
		height int
	}{
		{name: "narrow_60x18", width: 60, height: 18},
		{name: "medium_96x24", width: 96, height: 24},
		{name: "wide_140x32", width: 140, height: 32},
	}

	for _, sz := range sizes {
		t.Run(sz.name, func(t *testing.T) {
			t.Parallel()
			out, err := kvx.Snapshot(view,
				kvx.WithAppName("scafctl get snapshot"),
				kvx.WithDisplaySchemaJSON(SchemaJSON()),
				kvx.WithDimensions(sz.width, sz.height),
				kvx.WithNoColor(true),
			)
			require.NoError(t, err)
			assert.Contains(t, out, "Phase 1")
			assert.Contains(t, out, "env")
			assert.Contains(t, out, "endpoint")

			for line := range strings.SplitSeq(out, "\n") {
				assert.LessOrEqual(t, lipgloss.Width(line), sz.width,
					"rendered line exceeds viewport width %d: %q", sz.width, line)
			}
		})
	}
}

func TestBuildSnapshotSummaryAndRows(t *testing.T) {
	t.Parallel()

	t.Run("nil snapshot", func(t *testing.T) {
		t.Parallel()
		summary := BuildSnapshotSummary(nil, true)
		require.NotNil(t, summary)
		assert.Equal(t, "Snapshot Summary", summary.Title)
		assert.Equal(t, 0, summary.TotalResolvers)

		rows := BuildSnapshotResolverRows(nil)
		require.NotNil(t, rows)
		assert.Empty(t, rows)
	})

	t.Run("verbose summary and sorted rows", func(t *testing.T) {
		t.Parallel()
		snap := &resolver.Snapshot{
			Metadata: resolver.SnapshotMetadata{
				Solution:      "demo",
				Version:       "1.0.0",
				Timestamp:     time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC),
				Runtime:       resolver.SnapshotRuntime{Engine: resolver.SnapshotRuntimeComponent{Name: "scafctl", Version: "1.0.0"}, CLI: resolver.SnapshotRuntimeComponent{Name: "mycli", Version: "2.0.0"}},
				TotalDuration: "250ms",
				Status:        "success",
			},
			Parameters: map[string]any{"region": "us-east-1", "env": "prod"},
			Phases: []resolver.SnapshotPhase{
				{Phase: 2, Duration: "200ms", Resolvers: []string{"b"}},
				{Phase: 1, Duration: "50ms", Resolvers: []string{"a"}},
			},
			Resolvers: map[string]*resolver.SnapshotResolver{
				"b":   {Status: "failed", Phase: 0, Duration: "200ms", ProviderCalls: 2, Error: "boom", FailedAttempts: []resolver.SnapshotFailedAttempt{{Provider: "http", Error: "boom"}}},
				"a":   {Status: "success", Phase: 1, Duration: "50ms", ProviderCalls: 1, Value: "ok"},
				"c":   {Status: "skipped", Phase: 1, Duration: "0s"},
				"nil": nil,
			},
		}

		summary := BuildSnapshotSummary(snap, true)
		assert.Equal(t, 3, summary.TotalResolvers)
		assert.Equal(t, 1, summary.Success)
		assert.Equal(t, 1, summary.Failed)
		assert.Equal(t, 1, summary.Skipped)
		assert.Equal(t, "scafctl 1.0.0", summary.Engine)
		assert.Equal(t, "mycli 2.0.0", summary.CLI)
		require.Len(t, summary.Phases, 2)
		assert.Equal(t, 1, summary.Phases[0].Phase)
		assert.Equal(t, 2, summary.Phases[1].Phase)
		require.Len(t, summary.Parameters, 2)
		assert.Equal(t, "env", summary.Parameters[0].Key)
		assert.Equal(t, "region", summary.Parameters[1].Key)

		rows := BuildSnapshotResolverRows(snap)
		require.Len(t, rows, 3)
		assert.Equal(t, "a", rows[0].Name)
		assert.Equal(t, "succeeded", rows[0].Status)
		assert.Equal(t, "c", rows[1].Name)
		assert.Equal(t, "skipped", rows[1].Status)
		assert.Equal(t, "b", rows[2].Name)
		assert.Equal(t, 2, rows[2].Phase)
		assert.Equal(t, "failed", rows[2].Status)
		require.Len(t, rows[2].FailedAttempts, 1)
	})
}

type stubSnapshotProvider struct {
	name string
}

func (p *stubSnapshotProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         p.name,
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}
}

func (p *stubSnapshotProvider) Execute(_ context.Context, input any) (*provider.Output, error) {
	if m, ok := input.(map[string]any); ok {
		return &provider.Output{Data: m["value"]}, nil
	}
	return &provider.Output{Data: input}, nil
}

type stubSnapshotRegistry struct {
	providers map[string]provider.Provider
}

func (r *stubSnapshotRegistry) Register(p provider.Provider) error {
	r.providers[p.Descriptor().Name] = p
	return nil
}

func (r *stubSnapshotRegistry) Get(name string) (provider.Provider, bool) {
	p, ok := r.providers[name]
	return p, ok
}

func (r *stubSnapshotRegistry) List() []provider.Provider {
	out := make([]provider.Provider, 0, len(r.providers))
	for _, p := range r.providers {
		out = append(out, p)
	}
	return out
}

func (r *stubSnapshotRegistry) DescriptorLookup() resolver.DescriptorLookup {
	return func(name string) *provider.Descriptor {
		if p, ok := r.providers[name]; ok {
			return p.Descriptor()
		}
		return nil
	}
}

func TestFromSnapshot_RoundTripDependencyEdges(t *testing.T) {
	t.Parallel()

	reg := &stubSnapshotRegistry{providers: map[string]provider.Provider{}}
	require.NoError(t, reg.Register(&stubSnapshotProvider{name: "static"}))

	aRef := "a"
	bRef := "b"
	resolvers := []*resolver.Resolver{
		{
			Name: "a",
			Type: resolver.TypeString,
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "static",
						Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "base"}},
					},
				},
			},
		},
		{
			Name: "b",
			Type: resolver.TypeString,
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "static",
						Inputs:   map[string]*resolver.ValueRef{"value": {Resolver: &aRef}},
					},
				},
			},
		},
		{
			Name:      "c",
			Type:      resolver.TypeString,
			DependsOn: []string{"a"},
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "static",
						Inputs:   map[string]*resolver.ValueRef{"value": {Resolver: &bRef}},
					},
				},
			},
		},
	}

	exec := resolver.NewExecutor(reg)
	execCtx, err := exec.Execute(context.Background(), resolvers, nil)
	require.NoError(t, err)

	snap, err := resolver.CaptureSnapshot(execCtx, "edge-app", "1.0.0", "dev", nil, 10*time.Millisecond, resolver.ExecutionStatusSuccess)
	require.NoError(t, err)

	snapPath := filepath.Join(t.TempDir(), "edge-snapshot.json")
	require.NoError(t, resolver.SaveSnapshot(snap, snapPath))

	loaded, err := resolver.LoadSnapshot(snapPath)
	require.NoError(t, err)

	view := FromSnapshot(loaded)
	byID := make(map[string]Node, len(view.Nodes))
	for _, n := range view.Nodes {
		byID[n.ID] = n
	}

	require.Contains(t, byID, "a")
	require.Contains(t, byID, "b")
	require.Contains(t, byID, "c")
	assert.Empty(t, byID["a"].DependsOn)
	assert.Equal(t, []string{"a"}, byID["b"].DependsOn)
	assert.Equal(t, []string{"a", "b"}, byID["c"].DependsOn)

	var renderedBuf bytes.Buffer
	require.NoError(t, kvx.View(view,
		kvx.WithIO(strings.NewReader(""), &renderedBuf),
		kvx.WithAppName("scafctl get snapshot"),
		kvx.WithLayout("graph"),
		kvx.WithNoColor(true),
		kvx.WithDisplaySchemaJSON(SchemaJSON()),
	))
	rendered := renderedBuf.String()
	assert.Contains(t, rendered, "Phase 1")
	assert.Contains(t, rendered, "Phase 2")
	assert.Contains(t, rendered, "Phase 3")
	assert.Contains(t, rendered, "dependsOn: a")
	assert.Contains(t, rendered, "dependsOn: a, b")
}

func TestFormatCompletionBanner(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		status    string
		elapsed   string
		succeeded int
		failed    int
		skipped   int
		want      string
	}{
		{
			name:      "succeeded",
			status:    "succeeded",
			elapsed:   "12ms",
			succeeded: 3,
			skipped:   1,
			want:      "Completed in 12ms (3 succeeded, 1 skipped)",
		},
		{
			name:      "warning",
			status:    "warning",
			elapsed:   "50ms",
			succeeded: 2,
			skipped:   1,
			want:      "Completed with warnings in 50ms (2 succeeded, 1 skipped)",
		},
		{
			name:      "failed",
			status:    "failed",
			elapsed:   "80ms",
			succeeded: 2,
			failed:    1,
			skipped:   1,
			want:      "Failed in 80ms (1 failed, 2 succeeded, 1 skipped)",
		},
		{
			name:      "failed without failed actions (e.g. output eval failure)",
			status:    "failed",
			elapsed:   "35ms",
			succeeded: 2,
			failed:    0,
			skipped:   0,
			want:      "Failed in 35ms (0 failed, 2 succeeded, 0 skipped)",
		},
		{
			name:      "warning with failed continueOnError actions",
			status:    "warning",
			elapsed:   "60ms",
			succeeded: 2,
			failed:    1,
			skipped:   0,
			want:      "Completed with warnings in 60ms (1 failed, 2 succeeded, 0 skipped)",
		},
		{
			name:      "cancelled",
			status:    "cancelled",
			elapsed:   "15ms",
			succeeded: 1,
			failed:    0,
			skipped:   2,
			want:      "Cancelled in 15ms (1 succeeded, 2 skipped)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, FormatCompletionBanner(tc.status, tc.elapsed, tc.succeeded, tc.failed, tc.skipped))
		})
	}
}
