// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildGraphView_OffsetsFinallyPhasesWithoutMutatingReport(t *testing.T) {
	t.Parallel()

	report := &Report{
		DryRun:       true,
		Solution:     "release",
		Version:      "1.0.0",
		HasWorkflow:  true,
		TotalActions: 4,
		TotalPhases:  2,
		ActionPlan: []WhatIfAction{
			{Name: "build", Provider: "exec", Section: "actions", Phase: 1},
			{Name: "deploy", Provider: "exec", Section: "actions", Phase: 2, Dependencies: []string{"build"}},
			{Name: "cleanup", Provider: "exec", Section: "finally", Phase: 1},
			{Name: "report", Provider: "http", Section: "finally", Phase: 2, Dependencies: []string{"cleanup"}, CrossSectionRefs: []string{"build"}},
		},
	}

	view := BuildGraphView(report)
	require.Len(t, view.ActionPlan, 4)
	assert.Equal(t, 4, view.TotalPhases)

	byName := make(map[string]GraphAction, len(view.ActionPlan))
	for _, a := range view.ActionPlan {
		byName[a.Name] = a
	}

	assert.Equal(t, 1, byName["build"].Phase)
	assert.Equal(t, "Action Phase 1", byName["build"].Stage)
	assert.Equal(t, 2, byName["deploy"].Phase)
	assert.Equal(t, "Action Phase 2", byName["deploy"].Stage)
	assert.Equal(t, 3, byName["cleanup"].Phase)
	assert.Equal(t, "Finally Phase 1", byName["cleanup"].Stage)
	assert.Equal(t, []string{"deploy"}, byName["cleanup"].Dependencies)
	assert.Equal(t, 4, byName["report"].Phase)
	assert.Equal(t, "Finally Phase 2", byName["report"].Stage)
	assert.Equal(t, []string{"build", "cleanup"}, byName["report"].Dependencies)

	// Native report must remain completely untouched for JSON/YAML output.
	assert.Equal(t, 2, report.TotalPhases)
	assert.Equal(t, 1, report.ActionPlan[2].Phase)
	assert.Empty(t, report.ActionPlan[2].Dependencies)
	assert.Equal(t, 2, report.ActionPlan[3].Phase)
	assert.Equal(t, []string{"cleanup"}, report.ActionPlan[3].Dependencies)

	// Finally-only report starts at phase 1 without barrier dependencies.
	finallyOnly := BuildGraphView(&Report{
		Solution:    "cleanup-only",
		HasWorkflow: true,
		ActionPlan: []WhatIfAction{
			{Name: "cleanup", Provider: "exec", Section: "finally", Phase: 1},
		},
	})
	require.Len(t, finallyOnly.ActionPlan, 1)
	assert.Equal(t, 1, finallyOnly.ActionPlan[0].Phase)
	assert.Equal(t, "Finally", finallyOnly.ActionPlan[0].Stage)
	assert.Empty(t, finallyOnly.ActionPlan[0].Dependencies)
	assert.Empty(t, BuildGraphView(nil).ActionPlan)
}
