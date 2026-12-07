// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"maps"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/redact"
)

// BuildOutputData transforms an ExecutionResult and optional execution metadata
// into a structured map suitable for JSON/YAML output or programmatic consumption.
//
// The returned map contains:
//   - "status": the final execution status string
//   - "startTime", "endTime": RFC3339 timestamps
//   - "duration": human-readable duration
//   - "actions": map of action name → {status, provider?, providerVersion?, providerSource?, results?, error?, skipReason?}
//   - "outputs": map of evaluated workflow output name → value (when declared; sensitive values masked)
//   - "failedActions", "skippedActions": lists (if non-empty)
//   - "__execution": execution metadata (if provided)
func BuildOutputData(result *ExecutionResult, executionData map[string]any) map[string]any {
	output := map[string]any{
		"status":    string(result.FinalStatus),
		"startTime": result.StartTime.Format(time.RFC3339),
		"endTime":   result.EndTime.Format(time.RFC3339),
		"duration":  result.Duration().String(),
	}

	actions := make(map[string]any)
	for name, ar := range result.Actions {
		actionOutput := map[string]any{
			"status": string(ar.Status),
		}
		if ar.Provider != "" {
			actionOutput["provider"] = ar.Provider
		}
		if ar.ProviderVersion != "" {
			actionOutput["providerVersion"] = ar.ProviderVersion
		}
		if ar.ProviderSource != "" {
			actionOutput["providerSource"] = ar.ProviderSource
		}
		if ar.Results != nil {
			actionOutput["results"] = ar.Results
		}
		if ar.Error != "" {
			actionOutput["error"] = ar.Error
		}
		if ar.SkipReason != "" {
			actionOutput["skipReason"] = string(ar.SkipReason)
		}
		actions[name] = actionOutput
	}
	output["actions"] = actions

	if len(result.Outputs) > 0 {
		outputs := make(map[string]any, len(result.Outputs))
		for name, out := range result.Outputs {
			if out.Sensitive && out.Value != nil {
				outputs[name] = redact.RedactedPlaceholder
			} else {
				outputs[name] = out.Value
			}
		}
		output["outputs"] = outputs
	}

	if len(result.FailedActions) > 0 {
		output["failedActions"] = result.FailedActions
	}
	if len(result.SkippedActions) > 0 {
		output["skippedActions"] = result.SkippedActions
	}

	if executionData != nil {
		execMeta := maps.Clone(executionData)
		if len(result.Actions) > 0 && execMeta["actions"] == nil {
			actionExec := make(map[string]any, len(result.Actions))
			for name, ar := range result.Actions {
				meta := map[string]any{
					"status":   string(ar.Status),
					"duration": ar.Duration().Round(time.Millisecond).String(),
				}
				if ar.Provider != "" {
					meta["provider"] = ar.Provider
				}
				if ar.ProviderVersion != "" {
					meta["providerVersion"] = ar.ProviderVersion
				}
				if ar.ProviderSource != "" {
					meta["providerSource"] = ar.ProviderSource
				}
				if ar.Attempts > 0 {
					meta["attempts"] = ar.Attempts
				}
				if ar.SkipReason != "" {
					meta["skipReason"] = string(ar.SkipReason)
				}
				actionExec[name] = meta
			}
			execMeta["actions"] = actionExec
		}
		output["__execution"] = execMeta
	}

	return output
}
