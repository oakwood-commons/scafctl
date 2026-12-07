// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package graphview

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
)

func BenchmarkLineRingBuffer_Write(b *testing.B) {
	buf := NewLineRingBuffer(DefaultOutputBufferLines)
	line := []byte("step output line with payload\n")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = buf.Write(line)
	}
}

func BenchmarkLiveActionAdapter_PublishCoalesced(b *testing.B) {
	g := &action.Graph{
		Actions: map[string]*action.ExpandedAction{
			"build":  {Action: &action.Action{Name: "build", Provider: "exec"}, Section: "actions"},
			"deploy": {Action: &action.Action{Name: "deploy", Provider: "exec"}, Section: "actions", Dependencies: []string{"build"}},
		},
		ExecutionOrder: [][]string{{"build"}, {"deploy"}},
	}
	adapter := NewLiveActionAdapter(g, LiveOptions{
		Title:        "bench",
		Mode:         LiveModeGraph,
		TickInterval: -1,
	})
	defer adapter.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		adapter.OnActionStart("build", "Building")
		adapter.OnActionComplete("build", nil)
	}
}
