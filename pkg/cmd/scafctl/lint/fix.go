// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// runLintFix implements 'lint --fix', 'lint --fix-dry-run', and '--diff'.
//
// Output separation: the fix outcome summary and the unified diff are workflow
// status, so the summary is written to stderr (never corrupting structured
// stdout) while residual findings are rendered to stdout through the shared
// RenderResult path (respecting -o and --severity). The diff is the primary
// artifact of --diff and goes to stdout so it can be piped to 'patch'.
//
// Write policy mirrors ruff: a file is written only for --fix WITHOUT --diff.
// --fix-dry-run and any --diff run preview without writing.
//
// Exit code: --fix returns non-zero only when residual errors remain after
// fixing. The preview modes (--fix-dry-run and --diff) return validation-failed
// (exit 2) when there are pending fixes, so they can gate CI (ruff --diff /
// --check parity); they exit 0 only when nothing would change.
func runLintFix(ctx context.Context, opts *Options) error {
	if opts.BinaryName == "" {
		opts.BinaryName = settings.CliBinaryName
	}
	w := writer.FromContext(ctx)

	if opts.Fix && opts.FixDryRun {
		return failFix(opts, exitcode.ValidationFailed, errors.New("--fix and --fix-dry-run are mutually exclusive"))
	}
	if opts.Diff && !opts.Fix && !opts.FixDryRun {
		return failFix(opts, exitcode.ValidationFailed, errors.New("--diff requires --fix or --fix-dry-run"))
	}

	targets := opts.effectiveTargets()
	if !opts.positionalRef && pkglint.ShouldUseBatchLint(ctx, targets, opts.Exclude) {
		expanded, expErr := pkglint.ExpandTargets(ctx, targets, opts.Exclude, opts.BinaryName)
		if expErr != nil {
			code := exitcode.GeneralError
			switch {
			case errors.Is(expErr, pkglint.ErrInvalidLintTarget):
				code = exitcode.InvalidInput
			case errors.Is(expErr, pkglint.ErrNoMatchedFiles), errors.Is(expErr, os.ErrNotExist):
				code = exitcode.FileNotFound
			}
			return failFix(opts, code, fmt.Errorf("failed to expand lint targets: %w", expErr))
		}
		if !expanded.IsBatch && len(expanded.Files) == 1 {
			opts.File = expanded.Files[0]
			opts.Files = nil
		} else {
			return runLintFixBatch(ctx, opts, expanded)
		}
	}
	if len(targets) == 1 && opts.File == "" {
		opts.File = targets[0]
	}

	lgr := logger.FromContext(ctx)
	sel, err := load.NewRouterFromContext(ctx, *lgr).Select(ctx, opts.File, nil, load.ArgsAreNames)
	if err != nil {
		code := exitcode.FileNotFound
		if errors.Is(err, source.ErrInvalidRef) {
			code = exitcode.InvalidInput
		}
		return failFix(opts, code, fmt.Errorf("failed to resolve solution: %w", err))
	}

	var resolvedPath string
	switch sel.Source.Kind {
	case source.KindAutoDiscover:
		// Fixing mutates a file, so ambiguous auto-discovery must error (high
		// risk) rather than silently pick one of several matches, matching
		// 'refactor rename'.
		resolvedPath, err = sel.DiscoveredPath(load.DiscoveryRiskHigh)
		if err != nil {
			return failFix(opts, exitcode.FileNotFound, fmt.Errorf("failed to resolve solution: %w", err))
		}
		if w != nil {
			w.Verbosef("Using %s", resolvedPath)
		}
	case source.KindLocalFile:
		resolvedPath, err = provider.AbsFromContext(ctx, sel.Source.Ref)
		if err != nil {
			resolvedPath = sel.Source.Ref
		}
	case source.KindStdin:
		return failFix(opts, exitcode.ValidationFailed, errors.New("lint --fix requires a file path; stdin ('-') is not supported"))
	case source.KindUnknown, source.KindURL, source.KindRemoteRef, source.KindCatalogQualified, source.KindBareName:
		return failFix(opts, exitcode.ValidationFailed, fmt.Errorf("lint --fix requires a local solution file; %q is a %s", opts.File, sel.Source.Kind))
	}
	opts.File = resolvedPath

	raw, err := fs.ReadFileConfined(resolvedPath)
	if err != nil {
		return failFix(opts, exitcode.FileNotFound, fmt.Errorf("failed to read %s: %w", resolvedPath, err))
	}

	registry := getRegistry(ctx)
	plan, err := pkglint.ComputeFixPlan(raw, resolvedPath, registry)
	if err != nil {
		return failFix(opts, exitcode.GeneralError, fmt.Errorf("failed to compute fixes: %w", err))
	}

	// --diff is a focused preview: emit only the diff (to stdout) plus the
	// outcome summary (to stderr). No write, no residual render.
	if opts.Diff {
		diff, derr := plan.UnifiedDiff(resolvedPath, raw)
		if derr != nil {
			return failFix(opts, exitcode.GeneralError, fmt.Errorf("failed to render diff: %w", derr))
		}
		if w != nil && diff != "" {
			w.Plain(diff)
		}
		reportFixOutcomes(w, plan, true)
		// Preview modes gate CI: a pending fix is a non-zero exit (ruff --diff
		// parity), so `lint --fix-dry-run` can fail a build that needs fixing.
		return pendingFixesExit(plan)
	}

	write := opts.Fix // reaching here means --diff is not set
	if write && plan.Changed {
		mode := os.FileMode(0o644)
		if fi, statErr := os.Stat(resolvedPath); statErr == nil {
			mode = fi.Mode().Perm()
		}
		if werr := fs.WriteFileAtomic(resolvedPath, plan.NewContent, mode); werr != nil {
			return failFix(opts, exitcode.GeneralError, fmt.Errorf("failed to write %s: %w", resolvedPath, werr))
		}
	}

	reportFixOutcomes(w, plan, !write)

	// Surface what still needs manual attention by linting the post-fix content
	// (in-memory, so --fix-dry-run reflects the would-be result accurately).
	residualErr := renderResidualFindings(ctx, opts, plan.NewContent, registry)
	if residualErr != nil {
		return residualErr
	}
	// --fix-dry-run is a preview: pending fixes gate CI even when no residual
	// errors remain (ruff --check parity). --fix already applied them, so the
	// plan reflects the written result and this is a no-op.
	if !write {
		return pendingFixesExit(plan)
	}
	return nil
}

// pendingFixesExit returns a validation-failed exit when a preview run still has
// fixes to apply, so `--fix-dry-run` / `--diff` can gate CI. It returns nil when
// nothing would change. The error carries only an exit code (root silences the
// message), so a clean preview of pending changes is not printed as an error.
func pendingFixesExit(plan *pkglint.FixPlan) error {
	if plan == nil || !plan.Changed {
		return nil
	}
	return exitcode.WithCode(
		errors.New("fixable findings remain; re-run with --fix to apply"),
		exitcode.ValidationFailed,
	)
}

// reportFixOutcomes writes the per-finding fix summary to stderr so it never
// corrupts structured stdout. dryRun switches the phrasing to the conditional
// ("would fix") used by --fix-dry-run and --diff.
func reportFixOutcomes(w *writer.Writer, plan *pkglint.FixPlan, dryRun bool) {
	if w == nil {
		return
	}

	applied := plan.AppliedCount()
	skipped := plan.SkippedCount()

	if applied == 0 && skipped == 0 {
		w.SuccessStderr("No auto-fixable findings.")
		return
	}

	fixedVerb := "fixed"
	summaryVerb := "Fixed"
	if dryRun {
		fixedVerb = "would fix"
		summaryVerb = "Would fix"
	}

	for _, o := range plan.Outcomes {
		if o.Applied {
			w.SuccessStderrf("  %s: %s", fixedVerb, o.Detail)
		} else {
			w.WarnStderrf("  skipped %s: %s", o.Location, trimNotFixable(o.Detail))
		}
	}
	w.PlainStderr(fmt.Sprintf("%s %d finding(s); %d skipped.", summaryVerb, applied, skipped))
}

// trimNotFixable strips the trailing ErrNotFixable sentinel text from a skip
// reason so the user sees the underlying cause without the internal marker.
func trimNotFixable(detail string) string {
	suffix := ": " + pkglint.ErrNotFixable.Error()
	return strings.TrimSuffix(detail, suffix)
}

// renderResidualFindings lints the post-fix content and renders remaining
// findings through the shared RenderResult path so the fix flow surfaces the
// same output as a plain 'lint'. Findings are rendered to stdout; a non-zero
// error count yields the ValidationFailed exit code.
func renderResidualFindings(ctx context.Context, opts *Options, content []byte, registry *provider.Registry) error {
	absPath := opts.File
	if resolved, err := provider.AbsFromContext(ctx, opts.File); err == nil {
		absPath = resolved
	}

	sol, err := pkglint.LoadComposedFromBytes(content, absPath)
	if err != nil {
		writeError(opts, fmt.Sprintf("failed to re-lint fixed content: %v", err))
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	result := pkglint.Solution(sol, opts.File, registry, opts.lintOptions(ctx)...)
	result = pkglint.FilterBySeverity(result, opts.Severity)

	if opts.KvxOutputFlags.Output == "quiet" {
		if result.ErrorCount > 0 {
			return exitcode.WithCode(fmt.Errorf("found %d errors", result.ErrorCount), exitcode.ValidationFailed)
		}
		return nil
	}

	if renderErr := RenderResult(ctx, result, opts.BinaryName+" lint", opts.IOStreams, opts.KvxOutputFlags, opts.CliParams.NoColor); renderErr != nil {
		writeError(opts, fmt.Sprintf("failed to write output: %v", renderErr))
		return renderErr
	}

	if result.ErrorCount > 0 {
		return exitcode.WithCode(fmt.Errorf("found %d errors", result.ErrorCount), exitcode.ValidationFailed)
	}
	return nil
}

// failFix reports err to stderr and returns it wrapped with the given exit code.
func failFix(opts *Options, code int, err error) error {
	writeError(opts, err.Error())
	return exitcode.WithCode(err, code)
}

func runLintFixBatch(ctx context.Context, opts *Options, expanded *pkglint.ExpandedTargets) error {
	w := writer.FromContext(ctx)

	registry := getRegistry(ctx)
	baseDir, _ := provider.GetWorkingDirectory(ctx)
	if baseDir == "" {
		baseDir, _ = os.Getwd()
	}
	write := opts.Fix && !opts.Diff
	anyChanged := false
	totalApplied := 0
	totalSkipped := 0

	batchResidual := &pkglint.BatchResult{
		Files:    make([]*pkglint.BatchFileSummary, 0, len(expanded.Files)),
		Findings: make([]*pkglint.Finding, 0),
	}

	for _, absPath := range expanded.Files {
		disp := expanded.DisplayPaths[absPath]
		if disp == "" {
			disp = absPath
		}
		raw, readErr := fs.ReadFileConfined(absPath)
		if readErr != nil {
			return failFix(opts, exitcode.FileNotFound, fmt.Errorf("failed to read %s: %w", disp, readErr))
		}
		plan, planErr := pkglint.ComputeFixPlan(raw, absPath, registry)
		if planErr != nil {
			return failFix(opts, exitcode.GeneralError, fmt.Errorf("failed to compute fixes for %s: %w", disp, planErr))
		}
		if plan.Changed {
			anyChanged = true
		}
		totalApplied += plan.AppliedCount()
		totalSkipped += plan.SkippedCount()

		if opts.Diff {
			diff, derr := plan.UnifiedDiff(disp, raw)
			if derr != nil {
				return failFix(opts, exitcode.GeneralError, fmt.Errorf("failed to render diff for %s: %w", disp, derr))
			}
			if w != nil && diff != "" {
				w.Plain(diff)
			}
			continue
		}

		if write && plan.Changed {
			mode := os.FileMode(0o644)
			if fi, statErr := os.Stat(absPath); statErr == nil {
				mode = fi.Mode().Perm()
			}
			if werr := fs.WriteFileAtomic(absPath, plan.NewContent, mode); werr != nil {
				return failFix(opts, exitcode.GeneralError, fmt.Errorf("failed to write %s: %w", disp, werr))
			}
		}

		sol, loadErr := pkglint.LoadComposedFromBytes(plan.NewContent, absPath)
		if loadErr != nil {
			return failFix(opts, exitcode.GeneralError, fmt.Errorf("failed to re-lint fixed content in %s: %w", disp, loadErr))
		}
		res := pkglint.SolutionWithContext(ctx, sol, absPath, registry, opts.lintOptions(ctx)...)
		res.File = disp
		res = pkglint.FilterBySeverity(res, opts.Severity)
		pkglint.NormalizeFindingSourceFiles(res.Findings, absPath, disp, baseDir)
		findings := res.Findings
		if findings == nil {
			findings = []*pkglint.Finding{}
		}
		summary := &pkglint.BatchFileSummary{
			File:       disp,
			Findings:   findings,
			ErrorCount: res.ErrorCount,
			WarnCount:  res.WarnCount,
			InfoCount:  res.InfoCount,
		}
		batchResidual.Files = append(batchResidual.Files, summary)
		batchResidual.Findings = append(batchResidual.Findings, findings...)
		batchResidual.TotalFiles++
		if summary.ErrorCount > 0 {
			batchResidual.FilesWithErrors++
		} else {
			batchResidual.CleanFiles++
		}
		batchResidual.ErrorCount += summary.ErrorCount
		batchResidual.WarnCount += summary.WarnCount
		batchResidual.InfoCount += summary.InfoCount
	}

	if w != nil {
		if totalApplied == 0 && totalSkipped == 0 {
			w.SuccessStderr("No auto-fixable findings.")
		} else {
			summaryVerb := "Fixed"
			if !write {
				summaryVerb = "Would fix"
			}
			w.PlainStderr(fmt.Sprintf("%s %d finding(s); %d skipped across %d file(s).", summaryVerb, totalApplied, totalSkipped, len(expanded.Files)))
		}
	}

	if opts.Diff {
		if anyChanged {
			return exitcode.WithCode(errors.New("fixable findings remain; re-run with --fix to apply"), exitcode.ValidationFailed)
		}
		return nil
	}

	if opts.KvxOutputFlags.Output != "quiet" {
		if renderErr := RenderBatchResult(ctx, batchResidual, opts.BinaryName+" lint", opts.IOStreams, opts.KvxOutputFlags, opts.CliParams.NoColor); renderErr != nil {
			writeError(opts, fmt.Sprintf("failed to write output: %v", renderErr))
			return renderErr
		}
	}
	if batchResidual.ErrorCount > 0 {
		return exitcode.WithCode(fmt.Errorf("found %d errors across %d file(s)", batchResidual.ErrorCount, batchResidual.FilesWithErrors), exitcode.ValidationFailed)
	}
	if !write && anyChanged {
		return exitcode.WithCode(errors.New("fixable findings remain; re-run with --fix to apply"), exitcode.ValidationFailed)
	}
	return nil
}
