// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package render formats single-file and multi-file validation results through kvx.
package render

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

//go:embed findings_schema.json
var findingsSchemaJSON []byte

// Column width limits for table rendering so visible columns fit an 80-100 column terminal.
const (
	maxFileWidth     = 24
	maxSeverityWidth = 8
	maxRuleWidth     = 18
	maxLocationWidth = 16
	minMessageWidth  = 20
)

// Result renders a single-solution validation result via kvx and returns an
// error only if writing fails, leaving exit-code policy to the caller.
//
// In human-readable (non-structured) formats with zero findings, a validation
// confirmation line is written via the context writer. The 'quiet' format
// emits nothing on stdout or stderr.
func Result(
	ctx context.Context,
	result *pkglint.Result,
	appName string,
	ioStreams *terminal.IOStreams,
	outputFlags flags.KvxOutputFlags,
	noColor bool,
) error {
	if result == nil || strings.EqualFold(strings.TrimSpace(outputFlags.Output), "quiet") {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	kvxOpts := flags.ToKvxOutputOptions(&outputFlags,
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputDisplaySchemaJSON(findingsSchemaJSON),
		kvx.WithOutputColumnHints(findingsColumnHints()),
		kvx.WithOutputColumnOrder([]string{"severity", "ruleName", "location", "message"}),
	)

	var outputData any = result
	if !kvx.IsStructuredFormat(kvxOpts.Format) && kvxOpts.Format != kvx.OutputFormatTest && outputFlags.Expression == "" {
		if len(result.Findings) == 0 {
			if w := writer.FromContext(ctx); w != nil {
				if result.File != "" && result.File != "-" {
					w.Successf("Solution is valid (%s).", result.File)
				} else {
					w.Success("Solution is valid.")
				}
			}
			return nil
		}
		if outputFlags.Interactive {
			outputData = result.Findings
		} else {
			outputData = projectFindings(result.Findings)
		}
	}

	if ioStreams == nil {
		return nil
	}
	if err := kvxOpts.Write(outputData); err != nil {
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	return nil
}

// BatchResult renders aggregated multi-file validation results via kvx.
func BatchResult(
	ctx context.Context,
	batch *pkglint.BatchResult,
	appName string,
	ioStreams *terminal.IOStreams,
	outputFlags flags.KvxOutputFlags,
	noColor bool,
) error {
	if batch == nil || strings.EqualFold(strings.TrimSpace(outputFlags.Output), "quiet") {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	kvxOpts := flags.ToKvxOutputOptions(&outputFlags,
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputDisplaySchemaJSON(findingsSchemaJSON),
		kvx.WithOutputColumnHints(batchFindingsColumnHints()),
		kvx.WithOutputColumnOrder([]string{"sourceFile", "severity", "ruleName", "location", "message"}),
	)

	var outputData any = batch
	if !kvx.IsStructuredFormat(kvxOpts.Format) && kvxOpts.Format != kvx.OutputFormatTest && outputFlags.Expression == "" {
		w := writer.FromContext(ctx)
		if len(batch.Findings) == 0 {
			if w != nil {
				w.Successf("All %d solution file(s) are valid.", batch.TotalFiles)
			}
			return nil
		}
		if outputFlags.Interactive {
			outputData = batch.Findings
		} else {
			outputData = projectBatchFindings(batch.Findings)
		}
		if ioStreams != nil {
			if err := kvxOpts.Write(outputData); err != nil {
				return exitcode.WithCode(err, exitcode.GeneralError)
			}
		}
		if w != nil {
			w.PlainStderr(fmt.Sprintf(
				"Validated %d file(s): %d valid, %d with errors (%d error(s), %d warning(s), %d info).",
				batch.TotalFiles, batch.CleanFiles, batch.FilesWithErrors,
				batch.ErrorCount, batch.WarnCount, batch.InfoCount,
			))
		}
		return nil
	}

	if ioStreams == nil {
		return nil
	}
	if err := kvxOpts.Write(outputData); err != nil {
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	return nil
}

func findingsColumnHints() map[string]tui.ColumnHint {
	return map[string]tui.ColumnHint{
		"severity":   {MaxWidth: maxSeverityWidth, DisplayName: "Severity"},
		"ruleName":   {MaxWidth: maxRuleWidth, DisplayName: "Rule"},
		"location":   {MaxWidth: maxLocationWidth, DisplayName: "Location"},
		"message":    {MaxWidth: minMessageWidth, DisplayName: "Message", Flex: true},
		"category":   {Hidden: true},
		"suggestion": {Hidden: true},
		"sourceFile": {Hidden: true},
		"line":       {Hidden: true},
		"column":     {Hidden: true},
	}
}

func batchFindingsColumnHints() map[string]tui.ColumnHint {
	return map[string]tui.ColumnHint{
		"sourceFile": {MaxWidth: maxFileWidth, DisplayName: "File"},
		"severity":   {MaxWidth: maxSeverityWidth, DisplayName: "Severity"},
		"ruleName":   {MaxWidth: maxRuleWidth, DisplayName: "Rule"},
		"location":   {MaxWidth: maxLocationWidth, DisplayName: "Location"},
		"message":    {MaxWidth: minMessageWidth, DisplayName: "Message", Flex: true},
		"category":   {Hidden: true},
		"suggestion": {Hidden: true},
		"line":       {Hidden: true},
		"column":     {Hidden: true},
	}
}

func projectFindings(findings []*pkglint.Finding) []any {
	rows := make([]any, len(findings))
	for i, f := range findings {
		rows[i] = map[string]any{
			"severity": string(f.Severity),
			"location": f.Location,
			"message":  f.Message,
			"ruleName": f.RuleName,
		}
	}
	return rows
}

func projectBatchFindings(findings []*pkglint.Finding) []any {
	rows := make([]any, len(findings))
	for i, f := range findings {
		rows[i] = map[string]any{
			"sourceFile": f.SourceFile,
			"severity":   string(f.Severity),
			"ruleName":   f.RuleName,
			"location":   f.Location,
			"message":    f.Message,
		}
	}
	return rows
}
