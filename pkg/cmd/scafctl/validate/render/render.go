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

// Column width limits for table rendering so 120-column terminals display full
// rule names and locations without premature truncation while 80-column
// terminals remain cleanly bounded with priority-based shrinking.
const (
	maxFileWidth     = 24
	maxSeverityWidth = 8
	maxRuleWidth     = 32
	maxLocationWidth = 32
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

	renderTarget := *result
	if outputFlags.Where != "" {
		filtered, err := kvx.FilterSliceWhere(outputFlags.Where, result.Findings, findingFilterMap)
		if err != nil {
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		renderTarget.Findings = filtered
		kvxOpts.Where = ""
	}

	var outputData any = &renderTarget
	if !kvx.IsStructuredFormat(kvxOpts.Format) &&
		!kvx.IsDiagramFormat(kvxOpts.Format) &&
		kvxOpts.Format != kvx.OutputFormatTest &&
		outputFlags.Expression == "" {
		if len(renderTarget.Findings) == 0 && !outputFlags.Interactive && outputFlags.Where == "" && !outputFlags.FormatExplicit {
			if w := writer.FromContext(ctx); w != nil {
				if renderTarget.File != "" && renderTarget.File != "-" {
					w.Successf("Solution is valid (%s).", renderTarget.File)
				} else {
					w.Success("Solution is valid.")
				}
			}
			return nil
		}
		if outputFlags.Interactive {
			findings := renderTarget.Findings
			if findings == nil {
				findings = []*pkglint.Finding{}
			}
			outputData = findings
		} else {
			outputData = projectFindings(renderTarget.Findings)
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

	renderBatch := *batch
	if outputFlags.Where != "" {
		filtered, err := kvx.FilterSliceWhere(outputFlags.Where, batch.Findings, findingFilterMap)
		if err != nil {
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		renderBatch.Findings = filtered
		kvxOpts.Where = ""
	}

	var outputData any = &renderBatch
	if !kvx.IsStructuredFormat(kvxOpts.Format) &&
		!kvx.IsDiagramFormat(kvxOpts.Format) &&
		kvxOpts.Format != kvx.OutputFormatTest &&
		outputFlags.Expression == "" {
		w := writer.FromContext(ctx)
		if len(renderBatch.Findings) == 0 && !outputFlags.Interactive && outputFlags.Where == "" && !outputFlags.FormatExplicit {
			if w != nil {
				w.Successf("All %d solution file(s) are valid.", renderBatch.TotalFiles)
			}
			return nil
		}
		if outputFlags.Interactive {
			findings := renderBatch.Findings
			if findings == nil {
				findings = []*pkglint.Finding{}
			}
			outputData = findings
		} else {
			outputData = projectBatchFindings(renderBatch.Findings)
		}
		if ioStreams != nil {
			if err := kvxOpts.Write(outputData); err != nil {
				return exitcode.WithCode(err, exitcode.GeneralError)
			}
		}
		if w != nil && len(renderBatch.Findings) > 0 {
			w.PlainStderr(fmt.Sprintf(
				"Validated %d file(s): %d valid, %d with errors (%d error(s), %d warning(s), %d info).",
				renderBatch.TotalFiles, renderBatch.CleanFiles, renderBatch.FilesWithErrors,
				renderBatch.ErrorCount, renderBatch.WarnCount, renderBatch.InfoCount,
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
		"severity":   {MaxWidth: maxSeverityWidth, Priority: 20, Required: true, DisplayName: "Severity"},
		"ruleName":   {MaxWidth: maxRuleWidth, Priority: 18, Required: true, DisplayName: "Rule"},
		"location":   {MaxWidth: maxLocationWidth, Priority: 12, DisplayName: "Location"},
		"message":    {MaxWidth: minMessageWidth, Priority: 10, DisplayName: "Message", Flex: true},
		"category":   {Hidden: true},
		"suggestion": {Hidden: true},
		"sourceFile": {Hidden: true},
		"line":       {Hidden: true},
		"column":     {Hidden: true},
	}
}

func batchFindingsColumnHints() map[string]tui.ColumnHint {
	return map[string]tui.ColumnHint{
		"sourceFile": {MaxWidth: maxFileWidth, Priority: 16, DisplayName: "File"},
		"severity":   {MaxWidth: maxSeverityWidth, Priority: 20, Required: true, DisplayName: "Severity"},
		"ruleName":   {MaxWidth: maxRuleWidth, Priority: 18, Required: true, DisplayName: "Rule"},
		"location":   {MaxWidth: maxLocationWidth, Priority: 12, DisplayName: "Location"},
		"message":    {MaxWidth: minMessageWidth, Priority: 10, DisplayName: "Message", Flex: true},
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

func findingFilterMap(f *pkglint.Finding) any {
	if f == nil {
		return map[string]any{}
	}
	return map[string]any{
		"severity":   string(f.Severity),
		"ruleName":   f.RuleName,
		"location":   f.Location,
		"message":    f.Message,
		"category":   f.Category,
		"suggestion": f.Suggestion,
		"sourceFile": f.SourceFile,
		"line":       f.Line,
		"column":     f.Column,
	}
}
