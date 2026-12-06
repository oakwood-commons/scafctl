// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kvx

import (
	kvxdiff "github.com/oakwood-commons/kvx/pkg/diff"
	"github.com/oakwood-commons/kvx/pkg/tui"
)

// Type aliases and constants re-exported from upstream kvx/pkg/diff.
type (
	// DiffReport is the shared structural diff report model rendered across diff commands.
	DiffReport = kvxdiff.Report
	// DiffEntry represents a single added, removed, modified, or unchanged path.
	DiffEntry = kvxdiff.Entry
	// DiffSummary aggregates counts of changes in a DiffReport.
	DiffSummary = kvxdiff.Summary
	// DiffChangeKind classifies a DiffEntry change.
	DiffChangeKind = kvxdiff.ChangeKind
	// DiffRenderOptions configures static terminal rendering of a DiffReport.
	DiffRenderOptions = kvxdiff.RenderOptions
	// DiffCompareOption configures structural comparison in CompareDiff.
	DiffCompareOption = kvxdiff.Option
)

const (
	// DiffChangeAdded indicates a path present only in the right/after artifact.
	DiffChangeAdded = kvxdiff.ChangeAdded
	// DiffChangeRemoved indicates a path present only in the left/before artifact.
	DiffChangeRemoved = kvxdiff.ChangeRemoved
	// DiffChangeModified indicates a path whose value changed between left and right.
	DiffChangeModified = kvxdiff.ChangeModified
	// DiffChangeUnchanged indicates a path whose value did not change.
	DiffChangeUnchanged = kvxdiff.ChangeUnchanged
)

// NewDiffReport creates an initialized DiffReport with a non-nil Entries slice.
func NewDiffReport(kind, leftRef, rightRef string) *DiffReport {
	return kvxdiff.New(kind, leftRef, rightRef)
}

// CompareDiff computes a structural diff between left and right values.
func CompareDiff(left, right any, opts ...DiffCompareOption) *DiffReport {
	return kvxdiff.Compare(left, right, opts...)
}

// RenderDiff formats a DiffReport as grouped, theme-styled static text.
func RenderDiff(report *DiffReport, opts DiffRenderOptions) string {
	return kvxdiff.Render(report, opts)
}

// FormatDiffInlineValue formats a single diff value compactly for display.
func FormatDiffInlineValue(v any) string {
	return kvxdiff.FormatInlineValue(v)
}

// DefaultDiffDisplaySchema returns the x-kvx-diff DisplaySchema for interactive
// side-by-side Before/After diff viewing of a DiffReport.
func DefaultDiffDisplaySchema() *tui.DisplaySchema {
	return &tui.DisplaySchema{
		Version:         "v1",
		Icon:            "Δ",
		CollectionTitle: "Changes",
		Diff: &tui.DiffDisplayConfig{
			Title:        "Diff",
			EntriesField: "entries",
			PathField:    "path",
			KindField:    "kind",
			BeforeField:  "before",
			AfterField:   "after",
			GroupField:   "group",
			DetailField:  "detail",
		},
	}
}

// ViewDiff launches the interactive x-kvx-diff TUI for a DiffReport.
func ViewDiff(report *DiffReport, opts ...Option) error {
	if report == nil {
		report = NewDiffReport("", "", "")
	}
	allOpts := make([]Option, 0, len(opts)+2)
	allOpts = append(allOpts, WithDisplaySchema(DefaultDiffDisplaySchema()), WithInteractive(true))
	allOpts = append(allOpts, opts...)
	return View(report, allOpts...)
}

// DiffSnapshot renders a non-interactive snapshot of the interactive x-kvx-diff TUI
// for a DiffReport, suitable for tests and multi-width resize verification.
func DiffSnapshot(report *DiffReport, opts ...Option) (string, error) {
	if report == nil {
		report = NewDiffReport("", "", "")
	}
	allOpts := make([]Option, 0, len(opts)+1)
	allOpts = append(allOpts, WithDisplaySchema(DefaultDiffDisplaySchema()))
	allOpts = append(allOpts, opts...)
	return Snapshot(report, allOpts...)
}
