// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package graphview

import (
	"fmt"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
)

func BenchmarkFromResolverGraph(b *testing.B) {
	graph := &resolver.Graph{
		Nodes: make([]*resolver.GraphNode, 0, 30),
		Stats: &resolver.GraphStats{
			TotalResolvers: 30,
			TotalPhases:    3,
			MaxParallelism: 10,
			CriticalPath:   []string{"r0", "r10", "r20"},
			CriticalDepth:  3,
		},
	}
	for i := range 30 {
		phase := (i / 10) + 1
		var deps []resolver.GraphDependency
		if phase > 1 {
			deps = []resolver.GraphDependency{{Resolver: fmt.Sprintf("r%d", i-10)}}
		}
		graph.Nodes = append(graph.Nodes, &resolver.GraphNode{
			Name:         fmt.Sprintf("r%d", i),
			Type:         resolver.TypeString,
			Phase:        phase,
			Dependencies: deps,
		})
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = FromResolverGraph(graph)
	}
}

func BenchmarkFromActionGraph(b *testing.B) {
	graph := &action.Graph{
		Actions:        make(map[string]*action.ExpandedAction, 20),
		ExecutionOrder: [][]string{make([]string, 0, 10), make([]string, 0, 10)},
	}
	for i := range 20 {
		name := fmt.Sprintf("act%d", i)
		phase := i / 10
		var deps []string
		if phase > 0 {
			deps = []string{fmt.Sprintf("act%d", i-10)}
		}
		graph.ExecutionOrder[phase] = append(graph.ExecutionOrder[phase], name)
		graph.Actions[name] = &action.ExpandedAction{
			Action:       &action.Action{Name: name, Provider: "exec"},
			ExpandedName: name,
			Section:      "actions",
			Dependencies: deps,
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = FromActionGraph(graph)
	}
}

func BenchmarkFromSnapshotAndSummary(b *testing.B) {
	snap := &resolver.Snapshot{
		Metadata:  resolver.SnapshotMetadata{Solution: "bench", Version: "1.0.0", Status: "success", TotalDuration: "100ms"},
		Resolvers: make(map[string]*resolver.SnapshotResolver, 30),
		Phases:    []resolver.SnapshotPhase{{Phase: 1, Duration: "50ms"}, {Phase: 2, Duration: "50ms"}},
	}
	for i := range 30 {
		name := fmt.Sprintf("r%d", i)
		snap.Resolvers[name] = &resolver.SnapshotResolver{
			Status:        "success",
			Phase:         (i % 2) + 1,
			Duration:      "10ms",
			ProviderCalls: 1,
			Value:         "ok",
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = FromSnapshot(snap)
		_ = BuildSnapshotSummary(snap, true)
		_ = BuildSnapshotResolverRows(snap)
	}
}
