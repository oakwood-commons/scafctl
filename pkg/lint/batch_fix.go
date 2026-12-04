// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"fmt"
	"os"

	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/provider"
)

// BatchFixConfig configures multi-file auto-fix execution across ExpandedTargets.
type BatchFixConfig struct {
	// Write persists fixed content atomically when true and Diff is false.
	Write bool

	// Diff computes unified diffs without writing files or computing residual findings.
	Diff bool

	// MinSeverity filters residual findings at or above the specified severity level.
	MinSeverity string

	// BaseDir normalizes composed finding source paths relative to the working directory.
	BaseDir string
}

// BatchFixResult holds aggregated multi-file auto-fix outcomes, unified diffs, and residual lint results.
type BatchFixResult struct {
	AnyChanged   bool
	TotalApplied int
	TotalSkipped int
	FileCount    int
	Diffs        []string
	Residual     *BatchResult
}

// FixBatch computes (and optionally writes) auto-fixes across expanded target files,
// re-composing and re-linting the post-fix content in memory when Diff is false.
func FixBatch(
	ctx context.Context,
	expanded *ExpandedTargets,
	cfg BatchFixConfig,
	registry *provider.Registry,
	opts ...Option,
) (*BatchFixResult, error) {
	if expanded == nil {
		return &BatchFixResult{Residual: &BatchResult{}}, nil
	}

	baseDir := cfg.BaseDir
	if baseDir == "" {
		baseDir, _ = provider.GetWorkingDirectory(ctx)
		if baseDir == "" {
			baseDir, _ = os.Getwd()
		}
	}

	var lookup providerLookup
	if registry != nil {
		lookup = registry
	}

	writeFiles := cfg.Write && !cfg.Diff
	out := &BatchFixResult{
		FileCount: len(expanded.Files),
		Residual: &BatchResult{
			Files:    make([]*BatchFileSummary, 0, len(expanded.Files)),
			Findings: make([]*Finding, 0),
		},
	}

	for _, absPath := range expanded.Files {
		disp := expanded.DisplayPaths[absPath]
		if disp == "" {
			disp = absPath
		}
		raw, readErr := fs.ReadFileConfined(absPath)
		if readErr != nil {
			return nil, fmt.Errorf("failed to read %s: %w", disp, readErr)
		}
		plan, planErr := ComputeFixPlan(raw, absPath, registry)
		if planErr != nil {
			return nil, fmt.Errorf("failed to compute fixes for %s: %w", disp, planErr)
		}
		if plan.Changed {
			out.AnyChanged = true
		}
		out.TotalApplied += plan.AppliedCount()
		out.TotalSkipped += plan.SkippedCount()

		if cfg.Diff {
			diff, derr := plan.UnifiedDiff(disp, raw)
			if derr != nil {
				return nil, fmt.Errorf("failed to render diff for %s: %w", disp, derr)
			}
			if diff != "" {
				out.Diffs = append(out.Diffs, diff)
			}
			continue
		}

		if writeFiles && plan.Changed {
			mode := os.FileMode(0o644)
			if fi, statErr := os.Stat(absPath); statErr == nil {
				mode = fi.Mode().Perm()
			}
			if werr := fs.WriteFileAtomic(absPath, plan.NewContent, mode); werr != nil {
				return nil, fmt.Errorf("failed to write %s: %w", disp, werr)
			}
		}

		sol, loadErr := LoadComposedFromBytes(plan.NewContent, absPath)
		if loadErr != nil {
			return nil, fmt.Errorf("failed to re-lint fixed content in %s: %w", disp, loadErr)
		}
		res := SolutionWithContext(ctx, sol, absPath, lookup, opts...)
		res.File = disp
		res = FilterBySeverity(res, cfg.MinSeverity)
		NormalizeFindingSourceFiles(res.Findings, absPath, disp, baseDir)
		findings := res.Findings
		if findings == nil {
			findings = []*Finding{}
		}
		summary := &BatchFileSummary{
			File:       disp,
			Findings:   findings,
			ErrorCount: res.ErrorCount,
			WarnCount:  res.WarnCount,
			InfoCount:  res.InfoCount,
		}
		out.Residual.Files = append(out.Residual.Files, summary)
		out.Residual.Findings = append(out.Residual.Findings, findings...)
		out.Residual.TotalFiles++
		if summary.ErrorCount > 0 {
			out.Residual.FilesWithErrors++
		} else {
			out.Residual.CleanFiles++
		}
		out.Residual.ErrorCount += summary.ErrorCount
		out.Residual.WarnCount += summary.WarnCount
		out.Residual.InfoCount += summary.InfoCount
	}

	return out, nil
}
