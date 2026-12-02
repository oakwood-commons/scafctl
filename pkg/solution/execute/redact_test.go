// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execute

import (
	"errors"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedactDisplayValue_PreservesEnvelopeMetadataAndMasksStructuredLeaves(t *testing.T) {
	t.Parallel()

	ctxTracker := redact.NewTracker()
	ctxTracker.Track("tracked-cred-token")

	// Include a 4-digit string PIN ("2026") that matches the year in RFC3339 timestamps
	// and a structured map sensitive value with short string + integer leaves.
	sensitiveValues := []any{
		"2026",
		map[string]any{"pin": int(12345), "short": "xy"},
	}

	envelope := map[string]any{
		"status":    "succeeded",
		"startTime": "2026-12-01T22:00:00Z",
		"endTime":   "2026-12-01T22:00:01Z",
		"duration":  "2026ms",
		"actions": map[string]any{
			"deploy": map[string]any{
				"status":          "succeeded",
				"provider":        "static",
				"providerVersion": "2026.1.0",
				"results": map[string]any{
					"extractedPin":   float64(12345),
					"extractedShort": "xy",
					"yearSecret":     "year=2026",
					"wholeMap":       map[string]any{"pin": float64(12345), "short": "xy"},
					"keyedSecret":    map[string]any{"xy": "public"},
					"renderTree": []map[string]any{
						{"path": "a.yaml", "content": "cred=tracked-cred-token short=xy", "pin": 12345},
					},
				},
			},
		},
	}

	redacted, ok := RedactDisplayValue(envelope, sensitiveValues, ctxTracker).(map[string]any)
	require.True(t, ok)

	// Envelope metadata must never be corrupted by sensitive values like "2026".
	assert.Equal(t, "2026-12-01T22:00:00Z", redacted["startTime"])
	assert.Equal(t, "2026-12-01T22:00:01Z", redacted["endTime"])
	assert.Equal(t, "2026ms", redacted["duration"])

	deploy := redacted["actions"].(map[string]any)["deploy"].(map[string]any)
	assert.Equal(t, "2026.1.0", deploy["providerVersion"])

	results := deploy["results"].(map[string]any)
	assert.Equal(t, redact.RedactedPlaceholder, results["extractedPin"])
	assert.Equal(t, redact.RedactedPlaceholder, results["extractedShort"])
	assert.Equal(t, "year=[REDACTED]", results["yearSecret"])
	assert.Equal(t, redact.RedactedPlaceholder, results["wholeMap"])
	assert.Equal(t, redact.RedactedPlaceholder, results["keyedSecret"])

	tree := results["renderTree"].([]map[string]any)
	assert.Equal(t, "cred=[REDACTED] short=xy", tree[0]["content"])
	assert.Equal(t, redact.RedactedPlaceholder, tree[0]["pin"])
}

func TestRedactDisplayValue_ScrubsDiagnosticsAndPreservesDeclaredResolverKeys(t *testing.T) {
	t.Parallel()

	ctxTracker := redact.NewTracker()
	ctxTracker.Track("tracked-cred-token")

	sensitiveValues := []any{"env", int(987654), "xy", "sensitive-token-9999"}

	envelope := map[string]any{
		"status":  "succeeded",
		"actions": map[string]any{"noop": map[string]any{"status": "succeeded"}},
		"__execution": map[string]any{
			"deferredValidation": map[string]any{
				"results": []map[string]any{
					{"resolver": "env", "messages": []string{"token sensitive-token-9999 failed"}},
				},
			},
		},
	}
	envelope = InjectSolutionDiagnostics(
		envelope,
		errors.New("validation failed: token sensitive-token-9999 pin 987654 cred tracked-cred-token"),
		map[string]any{
			"env":    "prod",
			"secret": "sensitive-token-9999",
		},
	)

	redacted, ok := RedactDisplayValue(envelope, sensitiveValues, ctxTracker).(map[string]any)
	require.True(t, ok)

	diags, ok := redacted[DiagnosticsFieldKey].([]ResolverDiagnostic)
	require.True(t, ok)
	require.Len(t, diags, 1)
	assert.Equal(t, "validation failed: token [REDACTED] pin [REDACTED] cred [REDACTED]", diags[0].Message)

	resolversMap, ok := redacted[ResolversFieldKey].(map[string]any)
	require.True(t, ok, "declared resolver map must not collapse when a resolver name matches a sensitive scalar")
	assert.Equal(t, "prod", resolversMap["env"])
	assert.Equal(t, redact.RedactedPlaceholder, resolversMap["secret"])

	dvResults := redacted["__execution"].(map[string]any)["deferredValidation"].(map[string]any)["results"].([]map[string]any)
	assert.Equal(t, "env", dvResults[0]["resolver"])
	assert.Equal(t, []string{"token [REDACTED] failed"}, dvResults[0]["messages"])
}
