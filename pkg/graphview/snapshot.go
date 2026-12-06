// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package graphview

import (
	"fmt"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/resolver"
)

// SnapshotPhaseSummary describes a single recorded execution phase for display
// in a snapshot summary card.
type SnapshotPhaseSummary struct {
	Phase     int    `json:"phase" yaml:"phase" doc:"1-based execution phase number" maximum:"1000" example:"1"`
	Duration  string `json:"duration" yaml:"duration" doc:"Phase execution duration" maxLength:"32" example:"250ms"`
	Resolvers int    `json:"resolvers" yaml:"resolvers" doc:"Number of resolvers in this phase" maximum:"10000" example:"4"`
}

// SnapshotParameterEntry represents a single key-value input parameter row for
// tabular display on a snapshot summary card.
type SnapshotParameterEntry struct {
	Key   string `json:"key" yaml:"key" doc:"Parameter name" maxLength:"256" example:"env"`
	Value string `json:"value" yaml:"value" doc:"Formatted parameter value" maxLength:"4096" example:"prod"`
}

// SnapshotSummary is the structured view model for rendering a snapshot
// overview as a kvx detail card.
type SnapshotSummary struct {
	Title          string                   `json:"title" yaml:"title" doc:"Summary card title" maxLength:"256" example:"Snapshot Summary"`
	Solution       string                   `json:"solution" yaml:"solution" doc:"Solution name" maxLength:"512" example:"my-solution"`
	Version        string                   `json:"version,omitempty" yaml:"version,omitempty" doc:"Solution version" maxLength:"64" example:"1.0.0"`
	Status         string                   `json:"status" yaml:"status" doc:"Normalized overall execution status" maxLength:"32" example:"succeeded"`
	TotalDuration  string                   `json:"totalDuration" yaml:"totalDuration" doc:"Total execution duration" maxLength:"32" example:"1.5s"`
	Timestamp      string                   `json:"timestamp,omitempty" yaml:"timestamp,omitempty" doc:"Capture timestamp" maxLength:"64" example:"2026-01-01 12:00:00"`
	Engine         string                   `json:"engine,omitempty" yaml:"engine,omitempty" doc:"Execution engine identity" maxLength:"128" example:"scafctl 0.5.0"`
	CLI            string                   `json:"cli,omitempty" yaml:"cli,omitempty" doc:"Invoking CLI identity" maxLength:"128" example:"scafctl 0.5.0"`
	TotalResolvers int                      `json:"totalResolvers" yaml:"totalResolvers" doc:"Total resolver count" maximum:"10000" example:"6"`
	Success        int                      `json:"success" yaml:"success" doc:"Succeeded resolver count" maximum:"10000" example:"5"`
	Failed         int                      `json:"failed" yaml:"failed" doc:"Failed resolver count" maximum:"10000" example:"1"`
	Skipped        int                      `json:"skipped" yaml:"skipped" doc:"Skipped resolver count" maximum:"10000" example:"0"`
	PhaseCount     int                      `json:"phaseCount,omitempty" yaml:"phaseCount,omitempty" doc:"Total execution phases" maximum:"1000" example:"3"`
	ParameterCount int                      `json:"parameterCount,omitempty" yaml:"parameterCount,omitempty" doc:"Total input parameters" maximum:"1000" example:"2"`
	Phases         []SnapshotPhaseSummary   `json:"phases,omitempty" yaml:"phases,omitempty" doc:"Per-phase breakdown (populated in verbose mode)" maxItems:"1000"`
	Parameters     []SnapshotParameterEntry `json:"parameters,omitempty" yaml:"parameters,omitempty" doc:"Input parameters (populated in verbose mode)" maxItems:"1000"`
}

// SnapshotResolverRow represents a single resolver execution record for tabular
// and interactive card-list rendering via kvx.
type SnapshotResolverRow struct {
	Name           string          `json:"name" yaml:"name" doc:"Resolver name" maxLength:"256" example:"environment"`
	Status         string          `json:"status" yaml:"status" doc:"Normalized execution status" maxLength:"32" example:"succeeded"`
	Phase          int             `json:"phase" yaml:"phase" doc:"1-based execution phase" maximum:"1000" example:"1"`
	Duration       string          `json:"duration" yaml:"duration" doc:"Execution duration" maxLength:"32" example:"100ms"`
	ProviderCalls  int             `json:"providerCalls" yaml:"providerCalls" doc:"Number of provider calls" maximum:"10000" example:"1"`
	Value          any             `json:"value,omitempty" yaml:"value,omitempty" doc:"Resolved value"`
	ValueSizeBytes int64           `json:"valueSizeBytes,omitempty" yaml:"valueSizeBytes,omitempty" doc:"Serialized value size in bytes" maximum:"1073741824" example:"128"`
	Sensitive      bool            `json:"sensitive,omitempty" yaml:"sensitive,omitempty" doc:"Whether value was marked sensitive/redacted"`
	Error          string          `json:"error,omitempty" yaml:"error,omitempty" doc:"Error message if failed" maxLength:"4096" example:"connection refused"`
	FailedAttempts []FailedAttempt `json:"failedAttempts,omitempty" yaml:"failedAttempts,omitempty" doc:"Failed provider attempts" maxItems:"100"`
}

// BuildSnapshotSummary builds a SnapshotSummary card model from a resolver
// snapshot. When verbose is true, per-phase summaries and input parameters are
// included on the card.
func BuildSnapshotSummary(snapshot *resolver.Snapshot, verbose bool) *SnapshotSummary {
	summary := &SnapshotSummary{
		Title: "Snapshot Summary",
	}
	if snapshot == nil {
		return summary
	}

	summary.Solution = snapshot.Metadata.Solution
	summary.Version = snapshot.Metadata.Version
	summary.Status = NormalizeStatus(snapshot.Metadata.Status)
	summary.TotalDuration = snapshot.Metadata.TotalDuration
	if !snapshot.Metadata.Timestamp.IsZero() {
		summary.Timestamp = snapshot.Metadata.Timestamp.Format("2006-01-02 15:04:05")
	}
	if snapshot.Metadata.Runtime.Engine.Name != "" {
		summary.Engine = fmt.Sprintf("%s %s", snapshot.Metadata.Runtime.Engine.Name, snapshot.Metadata.Runtime.Engine.Version)
	}
	if snapshot.Metadata.Runtime.CLI.Name != "" {
		summary.CLI = fmt.Sprintf("%s %s", snapshot.Metadata.Runtime.CLI.Name, snapshot.Metadata.Runtime.CLI.Version)
	}

	var success, failed, skipped int
	for _, res := range snapshot.Resolvers {
		if res == nil {
			continue
		}
		summary.TotalResolvers++
		switch NormalizeStatus(res.Status) {
		case "succeeded":
			success++
		case "failed":
			failed++
		case "skipped":
			skipped++
		}
	}
	summary.Success = success
	summary.Failed = failed
	summary.Skipped = skipped
	summary.PhaseCount = len(snapshot.Phases)
	summary.ParameterCount = len(snapshot.Parameters)

	if verbose {
		if len(snapshot.Phases) > 0 {
			phases := make([]SnapshotPhaseSummary, 0, len(snapshot.Phases))
			for _, p := range snapshot.Phases {
				phases = append(phases, SnapshotPhaseSummary{
					Phase:     p.Phase,
					Duration:  p.Duration,
					Resolvers: len(p.Resolvers),
				})
			}
			sort.Slice(phases, func(i, j int) bool {
				return phases[i].Phase < phases[j].Phase
			})
			summary.Phases = phases
		}
		if len(snapshot.Parameters) > 0 {
			params := make([]SnapshotParameterEntry, 0, len(snapshot.Parameters))
			for k, v := range snapshot.Parameters {
				params = append(params, SnapshotParameterEntry{
					Key:   k,
					Value: fmt.Sprintf("%v", v),
				})
			}
			sort.Slice(params, func(i, j int) bool {
				return params[i].Key < params[j].Key
			})
			summary.Parameters = params
		}
	}

	return summary
}

// BuildSnapshotResolverRows converts snapshot resolvers into a deterministic,
// phase-and-name-sorted non-nil slice for kvx table/card-list rendering.
func BuildSnapshotResolverRows(snapshot *resolver.Snapshot) []SnapshotResolverRow {
	rows := []SnapshotResolverRow{}
	if snapshot == nil {
		return rows
	}

	phaseFromPhases := make(map[string]int)
	for _, sp := range snapshot.Phases {
		for _, name := range sp.Resolvers {
			phaseFromPhases[name] = sp.Phase
		}
	}

	for name, res := range snapshot.Resolvers {
		if res == nil {
			continue
		}
		phase := res.Phase
		if phase <= 0 {
			phase = phaseFromPhases[name]
		}
		if phase <= 0 {
			phase = 1
		}
		var attempts []FailedAttempt
		if len(res.FailedAttempts) > 0 {
			attempts = make([]FailedAttempt, 0, len(res.FailedAttempts))
			for _, fa := range res.FailedAttempts {
				attempts = append(attempts, FailedAttempt{
					Provider:   fa.Provider,
					SourceStep: fa.SourceStep,
					Error:      fa.Error,
					Duration:   fa.Duration,
					Timestamp:  fa.Timestamp,
				})
			}
		}
		rows = append(rows, SnapshotResolverRow{
			Name:           name,
			Status:         NormalizeStatus(res.Status),
			Phase:          phase,
			Duration:       res.Duration,
			ProviderCalls:  res.ProviderCalls,
			Value:          res.Value,
			ValueSizeBytes: res.ValueSizeBytes,
			Sensitive:      res.Sensitive,
			Error:          res.Error,
			FailedAttempts: attempts,
		})
	}

	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Phase != rows[j].Phase {
			return rows[i].Phase < rows[j].Phase
		}
		return rows[i].Name < rows[j].Name
	})

	return rows
}
