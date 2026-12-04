// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/validate/render"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// RunSolutionFix implements '--fix', '--fix-dry-run', and '--diff' across single
// and multi-file solution targets.
func RunSolutionFix(ctx context.Context, opts *SolutionOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts == nil {
		opts = &SolutionOptions{}
	}
	runOpts := *opts
	opts = &runOpts

	if opts.BinaryName == "" && opts.CliParams != nil && opts.CliParams.BinaryName != "" {
		opts.BinaryName = opts.CliParams.BinaryName
	}
	if opts.BinaryName == "" {
		opts.BinaryName = settings.CliBinaryName
	}
	if opts.Severity == "" {
		opts.Severity = string(pkglint.SeverityInfo)
	}
	if err := validateSeverityAndStrict(opts.Severity, opts.Strict); err != nil {
		return failFix(ctx, opts, exitcode.InvalidInput, err)
	}
	opts.Severity = strings.ToLower(strings.TrimSpace(opts.Severity))

	w := writer.FromContext(ctx)

	if opts.Fix && opts.FixDryRun {
		return failFix(ctx, opts, exitcode.InvalidInput, errors.New("--fix and --fix-dry-run are mutually exclusive"))
	}
	if opts.Diff && !opts.Fix && !opts.FixDryRun {
		return failFix(ctx, opts, exitcode.InvalidInput, errors.New("--diff requires --fix or --fix-dry-run"))
	}
	if opts.Diff {
		kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags)
		if kvx.IsStructuredFormat(kvxOpts.Format) {
			return failFix(ctx, opts, exitcode.InvalidInput, fmt.Errorf("--diff cannot be combined with structured output format %q", opts.KvxOutputFlags.Output))
		}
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
			return failFix(ctx, opts, code, fmt.Errorf("failed to expand targets: %w", expErr))
		}
		if !expanded.IsBatch && len(expanded.Files) == 1 {
			opts.File = expanded.Files[0]
			opts.Files = nil
		} else {
			return runSolutionFixBatch(ctx, opts, expanded)
		}
	}
	if len(targets) == 1 && opts.File == "" {
		opts.File = targets[0]
	}

	var logVal logr.Logger
	if lgr := logger.FromContext(ctx); lgr != nil {
		logVal = *lgr
	}
	sel, err := load.NewRouterFromContext(ctx, logVal).Select(ctx, opts.File, nil, load.ArgsAreNames)
	if err != nil {
		code := exitcode.FileNotFound
		if errors.Is(err, source.ErrInvalidRef) {
			code = exitcode.InvalidInput
		}
		return failFix(ctx, opts, code, fmt.Errorf("failed to resolve solution: %w", err))
	}

	fixCmd := opts.fixCommandLabel()
	var resolvedPath string
	switch sel.Source.Kind {
	case source.KindAutoDiscover:
		resolvedPath, err = sel.DiscoveredPath(load.DiscoveryRiskHigh)
		if err != nil {
			return failFix(ctx, opts, exitcode.FileNotFound, fmt.Errorf("failed to resolve solution: %w", err))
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
		return failFix(ctx, opts, exitcode.ValidationFailed, fmt.Errorf("%s requires a file path; stdin ('-') is not supported", fixCmd))
	case source.KindUnknown, source.KindURL, source.KindRemoteRef, source.KindCatalogQualified, source.KindBareName:
		return failFix(ctx, opts, exitcode.ValidationFailed, fmt.Errorf("%s requires a local solution file; %q is a %s", fixCmd, opts.File, sel.Source.Kind))
	}
	opts.File = resolvedPath

	raw, err := fs.ReadFileConfined(resolvedPath)
	if err != nil {
		return failFix(ctx, opts, exitcode.FileNotFound, fmt.Errorf("failed to read %s: %w", resolvedPath, err))
	}

	registry := defaultRegistry(ctx)
	plan, err := pkglint.ComputeFixPlan(raw, resolvedPath, registry)
	if err != nil {
		return failFix(ctx, opts, exitcode.GeneralError, fmt.Errorf("failed to compute fixes: %w", err))
	}

	isQuiet := opts.isQuietOutput()

	if opts.Diff {
		diff, derr := plan.UnifiedDiff(resolvedPath, raw)
		if derr != nil {
			return failFix(ctx, opts, exitcode.GeneralError, fmt.Errorf("failed to render diff: %w", derr))
		}
		if !isQuiet {
			if w != nil && diff != "" {
				w.Data(diff)
			}
			reportFixOutcomes(w, plan, true)
		}
		if pendingErr := pendingFixesExit(plan); pendingErr != nil {
			return pendingErr
		}
		return checkResidualFailure(ctx, opts, plan.NewContent, registry)
	}

	write := opts.Fix
	if write && plan.Changed {
		mode := os.FileMode(0o644)
		if fi, statErr := os.Stat(resolvedPath); statErr == nil {
			mode = fi.Mode().Perm()
		}
		if werr := fs.WriteFileAtomic(resolvedPath, plan.NewContent, mode); werr != nil {
			return failFix(ctx, opts, exitcode.GeneralError, fmt.Errorf("failed to write %s: %w", resolvedPath, werr))
		}
	}

	if !isQuiet {
		reportFixOutcomes(w, plan, !write)
	}

	if residualErr := renderResidualFindings(ctx, opts, plan.NewContent, registry); residualErr != nil {
		return residualErr
	}
	if !write {
		return pendingFixesExit(plan)
	}
	return nil
}

func pendingFixesExit(plan *pkglint.FixPlan) error {
	if plan == nil || !plan.Changed {
		return nil
	}
	return exitcode.WithCode(
		errors.New("fixable findings remain; re-run with --fix to apply"),
		exitcode.ValidationFailed,
	)
}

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

func trimNotFixable(detail string) string {
	suffix := ": " + pkglint.ErrNotFixable.Error()
	return strings.TrimSuffix(detail, suffix)
}

func evaluateResidualResult(ctx context.Context, opts *SolutionOptions, content []byte, registry *provider.Registry) (*pkglint.Result, error) {
	absPath := opts.File
	if resolved, err := provider.AbsFromContext(ctx, opts.File); err == nil {
		absPath = resolved
	}

	sol, err := pkglint.LoadComposedFromBytes(content, absPath)
	if err != nil {
		wrapped := fmt.Errorf("failed to re-validate fixed content: %w", err)
		writeSolutionError(ctx, opts, wrapped)
		return nil, exitcode.WithCode(wrapped, exitcode.GeneralError)
	}

	result := pkglint.SolutionWithContext(ctx, sol, opts.File, registry, opts.lintOptions(ctx)...)
	result = pkglint.FilterBySeverity(result, opts.Severity)
	return result, nil
}

func checkResidualFailure(ctx context.Context, opts *SolutionOptions, content []byte, registry *provider.Registry) error {
	result, err := evaluateResidualResult(ctx, opts, content, registry)
	if err != nil {
		return err
	}
	return singleResultFailure(result, opts.Strict)
}

func renderResidualFindings(ctx context.Context, opts *SolutionOptions, content []byte, registry *provider.Registry) error {
	result, err := evaluateResidualResult(ctx, opts, content, registry)
	if err != nil {
		return err
	}

	if opts.isQuietOutput() {
		return singleResultFailure(result, opts.Strict)
	}

	if renderErr := render.Result(ctx, result, opts.appName(), opts.IOStreams, opts.KvxOutputFlags, opts.noColor()); renderErr != nil {
		writeSolutionError(ctx, opts, fmt.Errorf("failed to write output: %w", renderErr))
		return renderErr
	}

	emitHumanSingleSummary(ctx, result, opts)

	return singleResultFailure(result, opts.Strict)
}

func failFix(ctx context.Context, opts *SolutionOptions, code int, err error) error {
	writeSolutionError(ctx, opts, err)
	return exitcode.WithCode(err, code)
}

func runSolutionFixBatch(ctx context.Context, opts *SolutionOptions, expanded *pkglint.ExpandedTargets) error {
	w := writer.FromContext(ctx)
	write := opts.Fix && !opts.Diff
	isQuiet := opts.isQuietOutput()

	res, err := pkglint.FixBatch(
		ctx,
		expanded,
		pkglint.BatchFixConfig{
			Write:       write,
			Diff:        opts.Diff,
			MinSeverity: opts.Severity,
		},
		defaultRegistry(ctx),
		opts.lintOptions(ctx)...,
	)
	if err != nil {
		code := exitcode.GeneralError
		if errors.Is(err, os.ErrNotExist) {
			code = exitcode.FileNotFound
		}
		return failFix(ctx, opts, code, err)
	}

	if w != nil && !isQuiet {
		for _, diff := range res.Diffs {
			w.Data(diff)
		}
		if res.TotalApplied == 0 && res.TotalSkipped == 0 {
			w.SuccessStderr("No auto-fixable findings.")
		} else {
			summaryVerb := "Fixed"
			if !write {
				summaryVerb = "Would fix"
			}
			w.PlainStderr(fmt.Sprintf("%s %d finding(s); %d skipped across %d file(s).", summaryVerb, res.TotalApplied, res.TotalSkipped, res.FileCount))
		}
	}

	if opts.Diff {
		if res.AnyChanged {
			return exitcode.WithCode(errors.New("fixable findings remain; re-run with --fix to apply"), exitcode.ValidationFailed)
		}
		return batchResultFailure(res.Residual, opts.Strict)
	}

	if !isQuiet {
		if renderErr := render.BatchResult(ctx, res.Residual, opts.appName(), opts.IOStreams, opts.KvxOutputFlags, opts.noColor()); renderErr != nil {
			writeSolutionError(ctx, opts, fmt.Errorf("failed to write output: %w", renderErr))
			return renderErr
		}
		emitHumanBatchStrictSummary(ctx, res.Residual, opts)
	}
	if batchErr := batchResultFailure(res.Residual, opts.Strict); batchErr != nil {
		return batchErr
	}
	if !write && res.AnyChanged {
		return exitcode.WithCode(errors.New("fixable findings remain; re-run with --fix to apply"), exitcode.ValidationFailed)
	}
	return nil
}
