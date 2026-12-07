// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSolutionOptions_WriteWorkflowOutputsDefault(t *testing.T) {
	t.Parallel()

	t.Run("renders human outputs with sensitive masking, null warnings, and CI directive sanitization", func(t *testing.T) {
		t.Parallel()

		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: outBuf, ErrOut: errBuf}
		cliParams := &settings.Run{NoColor: true}
		w := writer.New(ioStreams, cliParams)

		tracker := redact.NewTracker()
		tracker.Track("super-secret-token-xyz")
		ctx := redact.WithTracker(context.Background(), tracker)

		opts := &SolutionOptions{
			IOStreams: ioStreams,
			CliParams: cliParams,
		}

		outputs := map[string]action.OutputResult{
			"url":        {Value: "https://app.example.test"},
			"apiToken":   {Value: "super-secret-token-xyz", Sensitive: true},
			"shortPin":   {Value: "42", Sensitive: true},
			"skipped":    {Value: nil, Warning: `output "skipped" set to null because referenced action(s) did not succeed: opt (skipped)`},
			"count":      {Value: 3},
			"structured": {Value: map[string]any{"ok": true}},
			"multiline":  {Value: "line1\n::stop-commands::endtoken\nline2"},
		}

		opts.writeWorkflowOutputsDefault(ctx, w, output.GitHubActionsDialect(), outputs)

		stdout := outBuf.String()
		stderr := errBuf.String()

		assert.Contains(t, stdout, "Outputs:\n")
		assert.Contains(t, stdout, "  apiToken = <sensitive>\n")
		assert.Contains(t, stdout, "  shortPin = <sensitive>\n")
		assert.Contains(t, stdout, "  skipped = null\n")
		assert.Contains(t, stdout, "  url = https://app.example.test\n")
		assert.Contains(t, stdout, "  count = 3\n")
		assert.Contains(t, stdout, `  structured = {"ok":true}`)
		assert.NotContains(t, stdout, "super-secret-token-xyz")
		assert.NotContains(t, stdout, "\n::stop-commands::")
		assert.Contains(t, stderr, `output "skipped" set to null`)
	})
}

func TestSolutionOptions_FormatWorkflowOutputValue(t *testing.T) {
	t.Parallel()

	tracker := redact.NewTracker()
	tracker.Track("leaked-secret-value")
	ctx := redact.WithTracker(context.Background(), tracker)
	opts := &SolutionOptions{}

	assert.Equal(t, "hello "+redact.RedactedPlaceholder, opts.formatWorkflowOutputValue(ctx, "hello leaked-secret-value"))
	assert.Equal(t, "true", opts.formatWorkflowOutputValue(ctx, true))
	assert.Equal(t, "42", opts.formatWorkflowOutputValue(ctx, 42))
	assert.Equal(t, `["a","b"]`, opts.formatWorkflowOutputValue(ctx, []string{"a", "b"}))
}

func TestCollectSensitiveOutputValues(t *testing.T) {
	t.Parallel()

	assert.Nil(t, collectSensitiveOutputValues(nil))
	assert.Nil(t, collectSensitiveOutputValues(&action.ExecutionResult{}))

	vals := collectSensitiveOutputValues(&action.ExecutionResult{
		Outputs: map[string]action.OutputResult{
			"pub":   {Value: "ok", Sensitive: false},
			"pin":   {Value: "42", Sensitive: true},
			"empty": {Value: nil, Sensitive: true},
		},
	})
	require.Len(t, vals, 1)
	assert.Equal(t, "42", vals[0])
}
