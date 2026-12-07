// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package soltesting

import (
	_ "embed"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
)

//go:embed test_list_schema.json
var testListSchemaJSON []byte

//go:embed test_results_schema.json
var testResultsSchemaJSON []byte

// TestResultsDisplaySchemaJSON returns the embedded kvx display schema for
// interactive functional test result exploration.
func TestResultsDisplaySchemaJSON() []byte { return testResultsSchemaJSON }

// ResultSummary holds aggregated counts for reporting.
type ResultSummary struct {
	Passed       int           `json:"passed" yaml:"passed"`
	Failed       int           `json:"failed" yaml:"failed"`
	Errors       int           `json:"errors" yaml:"errors"`
	Skipped      int           `json:"skipped" yaml:"skipped"`
	Relaxed      int           `json:"relaxed,omitempty" yaml:"relaxed,omitempty"`
	Total        int           `json:"total" yaml:"total"`
	Duration     time.Duration `json:"duration" yaml:"duration"`
	WallDuration time.Duration `json:"wallDuration,omitempty" yaml:"wallDuration,omitempty"`
}

// ElapsedDuration returns WallDuration if set, otherwise falls back to
// the summed individual Duration. Use this for summary display so that
// parallel runs show wall-clock time instead of cumulative CPU time.
func (s ResultSummary) ElapsedDuration() time.Duration {
	if s.WallDuration > 0 {
		return s.WallDuration
	}
	return s.Duration
}

// Summarize computes a ResultSummary from a slice of TestResults.
func Summarize(results []TestResult) ResultSummary {
	var s ResultSummary
	s.Total = len(results)
	for _, r := range results {
		s.Duration += r.Duration
		switch r.Status {
		case StatusPass:
			s.Passed++
		case StatusFail:
			s.Failed++
		case StatusError:
			s.Errors++
		case StatusSkip:
			s.Skipped++
		}
		if r.Relaxed {
			s.Relaxed++
		}
	}
	return s
}

// ReportResults formats and writes test results using the given output options.
// For table format it writes a human-readable table with summary.
// For JSON/YAML it delegates to kvx.OutputOptions.Write.
// For quiet format it writes nothing.
// The elapsed parameter, when > 0, overrides the summed individual durations
// in the summary line with the actual wall-clock time.
// When progress is non-nil and format is table, only failures and the summary
// line are printed — per-test rows were already shown by the progress callback.
func ReportResults(results []TestResult, opts *kvx.OutputOptions, verbose bool, elapsed time.Duration, progress TestProgressCallback) error {
	whereFiltered := false
	if opts != nil && opts.Where != "" {
		filtered, err := kvx.FilterSliceWhere(opts.Where, results, func(r TestResult) any {
			return toTestResultOutput(r)
		})
		if err != nil {
			return err
		}
		results = filtered
		optsCopy := *opts
		optsCopy.Where = ""
		opts = &optsCopy
		whereFiltered = true
	}

	switch {
	case kvx.IsQuietFormat(opts.Format):
		return nil
	case opts.Interactive && opts.Expression == "":
		optsCopy := *opts
		optsCopy.AppName = testResultsAppName(optsCopy.AppName)
		if len(optsCopy.DisplaySchemaJSON) == 0 {
			optsCopy.DisplaySchemaJSON = testResultsSchemaJSON
		}
		optsCopy.SummaryFooter = formatSummaryText(results, elapsed)
		return optsCopy.Write(buildReportData(results, elapsed).Results)
	case (opts.Format == kvx.OutputFormatTable || opts.Format == kvx.OutputFormatAuto || opts.Format == "" || opts.Format == kvx.OutputFormatList || opts.Format == kvx.OutputFormatText) && !opts.Interactive && opts.Expression == "":
		// When Where filtered the slice, always render matching rows instead of
		// assuming live progress displayed them.
		progressShown := progress != nil && !whereFiltered
		return reportTable(results, opts, verbose, elapsed, progressShown)
	default:
		// JSON / YAML / CSV / TOML / Tree / CEL expression (-e)
		return opts.Write(buildReportData(results, elapsed))
	}
}

// reportData is the structured output for JSON/YAML.
type reportData struct {
	Results []testResultOutput `json:"results" yaml:"results"`
	Summary ResultSummary      `json:"summary" yaml:"summary"`
}

// testResultOutput is the JSON/YAML representation of a single test result.
type testResultOutput struct {
	Solution     string            `json:"solution" yaml:"solution"`
	Test         string            `json:"test" yaml:"test"`
	Status       Status            `json:"status" yaml:"status"`
	Duration     string            `json:"duration" yaml:"duration"`
	Message      string            `json:"message,omitempty" yaml:"message,omitempty"`
	Stdout       string            `json:"stdout,omitempty" yaml:"stdout,omitempty"`
	Stderr       string            `json:"stderr,omitempty" yaml:"stderr,omitempty"`
	Assertions   []assertionOutput `json:"assertions,omitempty" yaml:"assertions,omitempty"`
	RetryAttempt int               `json:"retryAttempt,omitempty" yaml:"retryAttempt,omitempty"`
	SandboxPath  string            `json:"sandboxPath,omitempty" yaml:"sandboxPath,omitempty"`
	Relaxed      bool              `json:"relaxed,omitempty" yaml:"relaxed,omitempty"`
	MaskMatches  map[string]int    `json:"maskMatches,omitempty" yaml:"maskMatches,omitempty"`
}

// assertionOutput is the JSON/YAML representation of an assertion result.
type assertionOutput struct {
	Type    string `json:"type" yaml:"type"`
	Input   string `json:"input" yaml:"input"`
	Passed  bool   `json:"passed" yaml:"passed"`
	Message string `json:"message,omitempty" yaml:"message,omitempty"`
}

func toTestResultOutput(r TestResult) testResultOutput {
	out := testResultOutput{
		Solution:     r.Solution,
		Test:         r.Test,
		Status:       r.Status,
		Duration:     format.Duration(r.Duration),
		Message:      r.Message,
		Stdout:       r.Stdout,
		Stderr:       r.Stderr,
		RetryAttempt: r.RetryAttempt,
		SandboxPath:  r.SandboxPath,
		Relaxed:      r.Relaxed,
		MaskMatches:  r.MaskMatches,
	}
	for _, a := range r.Assertions {
		out.Assertions = append(out.Assertions, assertionOutput{
			Type:    a.Type,
			Input:   a.Input,
			Passed:  a.Passed,
			Message: a.Message,
		})
	}
	return out
}

func buildReportData(results []TestResult, elapsed time.Duration) reportData {
	summary := Summarize(results)
	summary.WallDuration = elapsed
	outputs := make([]testResultOutput, 0, len(results))
	for _, r := range results {
		outputs = append(outputs, toTestResultOutput(r))
	}
	return reportData{
		Results: outputs,
		Summary: summary,
	}
}

// reportTable writes a kvx grouped table (by solution) with failure/relaxed
// details and a summary footer. When progressShown is true, per-test rows are
// omitted (they were already displayed by the progress callback) and only
// failures, relaxed notes, and the summary line are shown.
func reportTable(results []TestResult, opts *kvx.OutputOptions, verbose bool, elapsed time.Duration, progressShown bool) error {
	w := opts.IOStreams.Out
	if len(results) == 0 {
		fmt.Fprintln(w, "No tests found.")
		return nil
	}

	hasFailures := false
	hasRelaxed := false
	for _, r := range results {
		if r.Status == StatusFail || r.Status == StatusError {
			hasFailures = true
		}
		if r.Relaxed {
			hasRelaxed = true
		}
	}

	summaryText := formatSummaryText(results, elapsed)

	// When progress was not shown, render the grouped kvx per-test table.
	if !progressShown {
		rows := make([]map[string]any, 0, len(results))
		for _, r := range results {
			row := map[string]any{
				"solution": r.Solution,
				"test":     r.Test,
				"status":   statusLabel(r),
				"duration": format.Duration(r.Duration),
			}
			if verbose {
				row["assertions"] = formatAssertionCounts(r.Assertions)
			}
			rows = append(rows, row)
		}

		colOrder := []string{"test", "status", "duration"}
		if verbose {
			colOrder = append(colOrder, "assertions")
		}
		colHints := map[string]tui.ColumnHint{
			"solution":   {DisplayName: "Solution", MaxWidth: 28, Priority: 6},
			"test":       {DisplayName: "Test", MaxWidth: 48, Priority: 10},
			"status":     {DisplayName: "Status", MaxWidth: 8, Priority: 10, Format: "status"},
			"duration":   {DisplayName: "Duration", MaxWidth: 12, Priority: 8, Align: "right"},
			"assertions": {DisplayName: "Assertions", MaxWidth: 12, Priority: 7, Align: "right"},
		}

		optsCopy := *opts
		optsCopy.AppName = testResultsAppName(optsCopy.AppName)
		if optsCopy.Format == kvx.OutputFormatList {
			optsCopy.Format = kvx.OutputFormatTable
		}
		optsCopy.DisplaySchemaJSON = testResultsSchemaJSON
		optsCopy.SchemaJSON = testResultsSchemaJSON
		optsCopy.ColumnOrder = colOrder
		optsCopy.ColumnHints = colHints
		optsCopy.ColumnarMode = tui.ColumnarModeAlways
		optsCopy.ArrayStyle = tui.ArrayStyleNone
		if !hasFailures && !hasRelaxed {
			optsCopy.SummaryFooter = summaryText
		}
		if err := optsCopy.Write(rows); err != nil {
			return err
		}
		if !hasFailures && !hasRelaxed {
			return nil
		}
	}

	// Show failure/relaxed details and trailing summary line.
	reportFailures(results, w, verbose)
	reportRelaxed(results, w)
	fmt.Fprintln(w)
	fmt.Fprintln(w, summaryText)

	return nil
}

// reportFailures writes detailed failure/error information.
// When verbose is true, assertion counts are included in each failure entry.
func reportFailures(results []TestResult, w io.Writer, verbose bool) {
	var failures []TestResult
	for _, r := range results {
		if r.Status == StatusFail || r.Status == StatusError {
			failures = append(failures, r)
		}
	}

	if len(failures) == 0 {
		return
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, "Failures:")
	for _, f := range failures {
		if verbose {
			counts := formatAssertionCounts(f.Assertions)
			if counts != "" {
				fmt.Fprintf(w, "  %s/%s: %s %s\n", f.Solution, f.Test, f.Message, counts)
			} else {
				fmt.Fprintf(w, "  %s/%s: %s\n", f.Solution, f.Test, f.Message)
			}
		} else {
			fmt.Fprintf(w, "  %s/%s: %s\n", f.Solution, f.Test, f.Message)
		}
		for _, a := range f.Assertions {
			if !a.Passed {
				fmt.Fprintf(w, "    [%s] %s: %s\n", a.Type, a.Input, a.Message)
			}
		}
		// Show stderr from the inner command when available.
		if f.Stderr != "" {
			fmt.Fprintf(w, "    stderr: %s\n", strings.TrimRight(f.Stderr, "\n"))
		}
	}
}

// formatSummaryText formats the one-line summary (e.g. "5 passed, 1 failed, ...").
func formatSummaryText(results []TestResult, elapsed time.Duration) string {
	summary := Summarize(results)
	summary.WallDuration = elapsed
	relaxed := ""
	if summary.Relaxed > 0 {
		relaxed = fmt.Sprintf(", %d relaxed", summary.Relaxed)
	}
	return fmt.Sprintf("%d passed, %d failed, %d errors, %d skipped%s (%s)",
		summary.Passed, summary.Failed, summary.Errors, summary.Skipped, relaxed,
		format.Duration(summary.ElapsedDuration()))
}

// reportRelaxed lists tests whose snapshot fidelity was loosened via masks,
// including per-mask replacement counts.
func reportRelaxed(results []TestResult, w io.Writer) {
	var relaxed []TestResult
	for _, r := range results {
		if r.Relaxed {
			relaxed = append(relaxed, r)
		}
	}
	if len(relaxed) == 0 {
		return
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, "Relaxed (snapshot fidelity loosened):")
	for _, r := range relaxed {
		if counts := formatMaskCounts(r.MaskMatches); counts != "" {
			fmt.Fprintf(w, "  %s/%s: %s\n", r.Solution, r.Test, counts)
		} else {
			fmt.Fprintf(w, "  %s/%s: no volatile regions matched\n", r.Solution, r.Test)
		}
	}
}

// formatMaskCounts renders per-mask replacement counts in a stable order,
// e.g. "entra-group=6, uuid=2".
func formatMaskCounts(counts map[string]int) string {
	if len(counts) == 0 {
		return ""
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, counts[k]))
	}
	return strings.Join(parts, ", ")
}

// listEntry holds test information for list display.
type listEntry struct {
	Solution string `json:"solution" yaml:"solution"`
	Test     string `json:"test" yaml:"test"`
	Command  string `json:"command" yaml:"command"`
	Tags     string `json:"tags" yaml:"tags"`
	Skip     string `json:"skip" yaml:"skip"`
}

// ReportList formats and writes test discovery results.
func ReportList(solutions []SolutionTests, opts *kvx.OutputOptions, includeBuiltins bool) error {
	entries := make([]listEntry, 0)
	for _, st := range solutions {
		if includeBuiltins {
			builtins := BuiltinTests(st.Config)
			for _, b := range builtins {
				entries = append(entries, listEntry{
					Solution: st.SolutionName,
					Test:     b.Name,
					Command:  strings.Join(b.Command, " "),
					Skip:     "false",
				})
			}
		}

		names := SortedTestNames(st)
		for _, name := range names {
			tc := st.Cases[name]
			if tc.IsTemplate() {
				continue
			}
			if IsBuiltin(name) {
				continue // already handled above
			}

			skip := "false"
			if !tc.Skip.IsZero() {
				skip = tc.Skip.String()
			}

			entries = append(entries, listEntry{
				Solution: st.SolutionName,
				Test:     name,
				Command:  strings.Join(tc.Command, " "),
				Tags:     strings.Join(tc.Tags, ", "),
				Skip:     skip,
			})
		}
	}

	if opts != nil && opts.Where != "" {
		filtered, err := kvx.FilterSliceWhere(opts.Where, entries, func(e listEntry) any {
			return e
		})
		if err != nil {
			return err
		}
		entries = filtered
		optsCopy := *opts
		optsCopy.Where = ""
		opts = &optsCopy
	}

	switch {
	case kvx.IsQuietFormat(opts.Format):
		return nil
	case (opts.Format == kvx.OutputFormatTable || opts.Format == kvx.OutputFormatAuto || opts.Format == "" || opts.Format == kvx.OutputFormatList || opts.Format == kvx.OutputFormatText) && !opts.Interactive && opts.Expression == "":
		if len(entries) == 0 {
			fmt.Fprintln(opts.IOStreams.Out, "No tests found.")
			return nil
		}
		solSet := make(map[string]struct{}, len(entries))
		for _, e := range entries {
			solSet[e.Solution] = struct{}{}
		}
		optsCopy := *opts
		optsCopy.AppName = testListAppName(optsCopy.AppName)
		if len(optsCopy.DisplaySchemaJSON) == 0 {
			optsCopy.DisplaySchemaJSON = testListSchemaJSON
		}
		optsCopy.SchemaJSON = testListSchemaJSON
		// Omit "solution" from ColumnOrder so kvx auto-hides the grouped column.
		optsCopy.ColumnOrder = []string{"test", "command", "tags", "skip"}
		optsCopy.ColumnHints = map[string]tui.ColumnHint{
			"solution": {DisplayName: "Solution", MaxWidth: 24, Priority: 6},
			"test":     {DisplayName: "Test", MaxWidth: 36, Priority: 10},
			"command":  {DisplayName: "Command", MaxWidth: 32, Priority: 9},
			"tags":     {DisplayName: "Tags", MaxWidth: 24, Priority: 7},
			"skip":     {DisplayName: "Skip", MaxWidth: 24, Priority: 5},
		}
		optsCopy.ColumnarMode = tui.ColumnarModeAlways
		optsCopy.ArrayStyle = tui.ArrayStyleNone
		optsCopy.SummaryFooter = fmt.Sprintf("%d test(s) across %d solution(s)", len(entries), len(solSet))
		return optsCopy.Write(entries)
	default:
		optsCopy := *opts
		optsCopy.AppName = testListAppName(optsCopy.AppName)
		if len(optsCopy.DisplaySchemaJSON) == 0 {
			optsCopy.DisplaySchemaJSON = testListSchemaJSON
		}
		return optsCopy.Write(entries)
	}
}

func testResultsAppName(appName string) string {
	trimmed := strings.TrimSpace(appName)
	if trimmed == "" {
		return settings.CliBinaryName + " test"
	}
	if !strings.HasSuffix(trimmed, " test") {
		return trimmed + " test"
	}
	return trimmed
}

func testListAppName(appName string) string {
	trimmed := strings.TrimSpace(appName)
	if trimmed == "" {
		return settings.CliBinaryName + " test list"
	}
	if strings.HasSuffix(trimmed, " test list") {
		return trimmed
	}
	if strings.HasSuffix(trimmed, " test") {
		return trimmed + " list"
	}
	return trimmed + " test list"
}

// statusIcon returns a human-readable status string.
func statusIcon(s Status) string {
	switch s {
	case StatusPass:
		return "PASS"
	case StatusFail:
		return "FAIL"
	case StatusSkip:
		return "SKIP"
	case StatusError:
		return "ERROR"
	default:
		return string(s)
	}
}

// statusLabel returns the status string for a result, marking relaxed passes
// with a trailing marker so loosened fidelity is visible in the table.
func statusLabel(r TestResult) string {
	if r.Relaxed && r.Status == StatusPass {
		return "PASS*"
	}
	return statusIcon(r.Status)
}

// formatAssertionCounts returns a string like "(3/5)" showing passed/total assertions.
func formatAssertionCounts(assertions []AssertionResult) string {
	if len(assertions) == 0 {
		return ""
	}
	passed := 0
	for _, a := range assertions {
		if a.Passed {
			passed++
		}
	}
	return fmt.Sprintf("(%d/%d)", passed, len(assertions))
}
