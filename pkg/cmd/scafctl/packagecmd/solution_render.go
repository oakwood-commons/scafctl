// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package packagecmd

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/builder"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

//go:embed dryrun_schema.json
var dryRunSchemaJSON []byte

var parsedDryRunDisplaySchema = sync.OnceValues(func() (*tui.DisplaySchema, error) {
	_, ds, err := tui.ParseSchemaWithDisplay(dryRunSchemaJSON)
	return ds, err
})

// preflightBlockedHint tells the user how to get past failed pre-flight checks.
const preflightBlockedHint = "build blocked by pre-flight checks (use --skip-lint/--skip-tests to skip, or --ignore-preflight to override)"

// packageRenderer prints the outcome of a package run and maps pipeline
// errors to exit codes.
type packageRenderer struct {
	ctx         context.Context
	w           *writer.Writer
	opts        *SolutionOptions
	catalogPath string
	src         *builder.SolutionSource
	id          *builder.Identity
}

// render prints the progress collected in res, then the outcome: a failure,
// a cache hit, a dry run, or a stored artifact. res is nil only when the
// Packager rejected its configuration.
func (r *packageRenderer) render(res *builder.PackageResult, err error) error {
	if res == nil {
		res = &builder.PackageResult{}
	}
	r.progress(res)
	switch {
	case err != nil:
		return r.failure(res, err)
	case res.CacheHit():
		return r.cacheHit(res)
	case res.DryRun:
		return r.dryRun(res)
	default:
		return r.stored(res)
	}
}

// progress prints the status lines the pipeline collected, in stage order.
func (r *packageRenderer) progress(res *builder.PackageResult) {
	if res.Preflight != nil {
		for _, msg := range res.Preflight.Messages {
			r.w.Subline(msg)
		}
	}
	for _, msg := range res.Messages {
		r.w.Subline(msg)
	}
	if res.Build != nil && res.Build.Discovery != nil {
		r.w.Verbosef("Discovered %d local file(s), %d catalog ref(s)",
			len(res.Build.Discovery.LocalFiles), len(res.Build.Discovery.CatalogRefs))
	}
	if res.ComposedOut != "" {
		r.w.SuccessStderrf("Composed solution written: %s", res.ComposedOut)
	}
}

// failure prints a pipeline error and maps it to an exit code.
func (r *packageRenderer) failure(res *builder.PackageResult, err error) error {
	switch {
	case errors.Is(err, builder.ErrPreflightBlocked):
		r.w.Error(preflightBlockedHint)
		return exitcode.WithCode(err, exitcode.GeneralError)
	case errors.Is(err, builder.ErrVerifyFailed):
		return r.verifyFailed(res, err)
	case errors.Is(err, builder.ErrStoreFailed) && catalog.IsExists(err):
		r.w.Errorf("%v\nUse --force to overwrite", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	case errors.Is(err, builder.ErrStoreFailed):
		return fail(r.w, err, exitcode.CatalogError)
	default:
		return fail(r.w, err, exitcode.GeneralError)
	}
}

// verifyFailed prints why the bundle failed verification. Nothing was
// stored, but a report is still emitted so machine consumers see the
// verification errors alongside the non-zero exit.
func (r *packageRenderer) verifyFailed(res *builder.PackageResult, err error) error {
	cmdutil.RenderVerifyResult(r.w, res.Verify, false)
	r.w.Errorf("%v", err)
	if rerr := emitPackageReport(r.ctx, r.opts, r.reportInput(res)); rerr != nil {
		logger.FromContext(r.ctx).V(1).Info("failed to emit failure report", "error", rerr)
	}
	return exitcode.WithCode(err, exitcode.GeneralError)
}

// cacheHit prints the reused artifact.
func (r *packageRenderer) cacheHit(res *builder.PackageResult) error {
	entry := res.Build.CacheEntry
	r.w.Successf("Build cache hit: %s@%s (unchanged)", entry.ArtifactName, entry.ArtifactVersion)
	r.w.Sublinef("Digest: %s", entry.ArtifactDigest)
	r.w.Subline("Use --no-cache to force a full rebuild")
	r.w.Verbosef("Fingerprint: %s (%d input files)", entry.Fingerprint, entry.InputFiles)
	return emitPackageReport(r.ctx, r.opts, r.reportInput(res))
}

// dryRun prints what would be built.
func (r *packageRenderer) dryRun(res *builder.PackageResult) error {
	kvxOpts := r.opts.kvxOptions(r.ctx)
	hasDiscovery := res.Build != nil && res.Build.Discovery != nil
	if hasDiscovery {
		view := dryRunView{
			file:      r.sourceName(),
			solution:  r.src.Solution,
			compose:   r.src.ComposeFiles(),
			discovery: res.Build.Discovery,
			noVendor:  r.opts.NoVendor,
		}
		switch {
		case !cmdutil.ShouldUseKvx(kvxOpts):
			printDryRunOutputWithBorder(r.w, view, false)
			r.w.Infof("Dry run: would build %s@%s", r.id.Ref.Name, r.id.Ref.Version)
			return nil
		case kvxOpts.Format == kvx.OutputFormatCard && !r.opts.Interactive && r.opts.Expression == "" && r.opts.Where == "":
			printDryRunOutputWithBorder(r.w, view, true)
			r.w.PlainStderrf("Dry run: would build %s@%s", r.id.Ref.Name, r.id.Ref.Version)
			return nil
		case r.opts.Interactive && (kvxOpts.Format == kvx.OutputFormatAuto || kvxOpts.Format == kvx.OutputFormatCard) && r.opts.Expression == "" && r.opts.Where == "":
			warnUncoveredDynamicPaths(r.w, view.solution)
			kvxOpts.DisplaySchemaJSON = dryRunSchemaJSON
			return cmdutil.WriteKvxResult(kvxOpts, buildDryRunCardData(view))
		}
	}
	r.w.Infof("Dry run: would build %s@%s", r.id.Ref.Name, r.id.Ref.Version)
	return emitPackageReport(r.ctx, r.opts, r.reportInput(res))
}

// stored prints the verification result and the stored artifact.
func (r *packageRenderer) stored(res *builder.PackageResult) error {
	if res.Verify != nil {
		cmdutil.RenderVerifyResult(r.w, res.Verify, false)
	}
	info := res.Stored.Info
	r.w.Successf("Built %s@%s", info.Reference.Name, info.Reference.Version)
	r.w.Sublinef("Digest: %s", info.Digest)
	r.w.Sublinef("Catalog: %s", r.catalogPath)
	if res.Build != nil && res.Build.BuildFingerprint != "" {
		r.w.Verbosef("Fingerprint: %s (%d input files)", res.Build.BuildFingerprint, res.Build.InputFileCount)
	}
	if r.opts.NoVerify {
		r.w.Verbose("Skipping build-cache entry (--no-verify): unverified artifacts are not cached")
	}
	return emitPackageReport(r.ctx, r.opts, r.reportInput(res))
}

// sourceName names the solution in the dry-run summary.
func (r *packageRenderer) sourceName() string {
	if r.src.IsStdin() {
		return builder.StdinPath
	}
	return r.src.Path()
}

// reportInput collects the machine-readable report fields for res.
func (r *packageRenderer) reportInput(res *builder.PackageResult) builder.PackageReportInput {
	in := builder.PackageReportInput{
		Name:            r.id.Ref.Name,
		Version:         r.id.Ref.Version.String(),
		Solution:        r.src.Solution,
		Build:           res.Build,
		Verify:          res.Verify,
		DryRun:          res.DryRun,
		IncludeSolution: true,
	}
	if !res.DryRun {
		in.CatalogPath = r.catalogPath
	}
	if res.Stored != nil {
		in.Info = &res.Stored.Info
	}
	return in
}

// emitPackageReport writes a structured package report to stdout when explicit
// kvx output flags are requested. It is a no-op on default -o auto.
func emitPackageReport(ctx context.Context, opts *SolutionOptions, in builder.PackageReportInput) error {
	kvxOpts := opts.kvxOptions(ctx)
	if !cmdutil.ShouldUseKvx(kvxOpts) {
		return nil
	}
	report := builder.NewPackageReport(in)
	if err := cmdutil.WriteKvxResult(kvxOpts, report); err != nil {
		if w := writer.FromContext(ctx); w != nil {
			w.Errorf("failed to write %s output: %v", opts.Output, err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	return nil
}

// dryRunView is what the dry-run summary describes.
type dryRunView struct {
	// file names the solution being packaged.
	file string
	// solution is the solution as it would be stored.
	solution *solution.Solution
	// compose are the compose: parts merged into the solution.
	compose []string
	// discovery is what the bundle would contain.
	discovery *bundler.DiscoveryResult
	// noVendor is --no-vendor.
	noVendor bool
}

// printDryRunOutput renders a theme-aware, NoColor-safe kvx detail card without
// an outer box border and emits uncovered dynamic-path warnings to stderr.
func printDryRunOutput(w *writer.Writer, v dryRunView) {
	printDryRunOutputWithBorder(w, v, false)
}

func printDryRunOutputWithBorder(w *writer.Writer, v dryRunView, bordered bool) {
	if w == nil {
		return
	}

	ds, err := parsedDryRunDisplaySchema()
	if err != nil {
		w.Warningf("failed to parse dry-run display schema: %v", err)
	} else {
		card, renderErr := kvx.RenderCard(buildDryRunCardData(v), tui.TableOptions{
			Schema:     ds,
			NoColor:    kvx.ShouldDisableColor(w),
			Bordered:   bordered,
			Borderless: !bordered,
		})
		switch {
		case renderErr != nil:
			w.Warningf("failed to render dry-run summary card: %v", renderErr)
		case bordered:
			w.Data(card)
		default:
			w.Plain(card)
		}
	}

	warnUncoveredDynamicPaths(w, v.solution)
}

func warnUncoveredDynamicPaths(w *writer.Writer, sol *solution.Solution) {
	if w == nil || sol == nil {
		return
	}
	uncovered := bundler.UncoveredDynamicPaths(sol, bundler.DetectDynamicPaths(sol))
	if len(uncovered) == 0 {
		return
	}
	w.Warningf("Dynamic paths detected (ensure these are covered by bundle.include):")
	for _, dw := range uncovered {
		loc := provdetail.SanitizeInlineText(dw.Location)
		kind := provdetail.SanitizeInlineText(dw.Kind)
		expr := provdetail.SanitizeInlineText(dw.Expression)
		w.PlainStderrf("    %s: %s in %s", loc, kind, expr)
	}
	w.PlainStderr("")
}

func buildDryRunCardData(v dryRunView) map[string]any {
	sol, discovery := v.solution, v.discovery
	card := map[string]any{
		"title": fmt.Sprintf("Bundle analysis for %s", v.file),
	}

	if len(v.compose) > 0 {
		composed := make([]string, 0, len(v.compose))
		for _, cf := range v.compose {
			composed = append(composed, fmt.Sprintf("%s -> merged into solution", cf))
		}
		card["composedFiles"] = composed
	}

	var staticFiles, explicitFiles, testFiles []string
	var totalFiles, vendoredCount int
	if discovery != nil {
		totalFiles = len(discovery.LocalFiles)
		vendoredCount = len(discovery.CatalogRefs)
		for _, f := range discovery.LocalFiles {
			switch f.Source {
			case bundler.StaticAnalysis:
				staticFiles = append(staticFiles, f.RelPath)
			case bundler.ExplicitInclude:
				explicitFiles = append(explicitFiles, f.RelPath)
			case bundler.TestInclude:
				testFiles = append(testFiles, f.RelPath)
			}
		}
		if len(discovery.CatalogRefs) > 0 {
			refs := make([]string, 0, len(discovery.CatalogRefs))
			for _, ref := range discovery.CatalogRefs {
				refs = append(refs, fmt.Sprintf("%s -> %s", ref.Ref, ref.VendorPath))
			}
			if v.noVendor {
				card["unvendoredRefs"] = refs
			} else {
				card["vendoredDeps"] = refs
			}
		}
	}

	if len(staticFiles) > 0 {
		card["staticFiles"] = staticFiles
	}
	if len(explicitFiles) > 0 {
		card["explicitFiles"] = explicitFiles
	}
	if len(testFiles) > 0 {
		card["testFiles"] = testFiles
	}

	var pluginCount int
	if sol != nil && len(sol.Bundle.Plugins) > 0 {
		pluginCount = len(sol.Bundle.Plugins)
		plugins := make([]string, 0, pluginCount)
		for _, p := range sol.Bundle.Plugins {
			defaults := ""
			if len(p.Defaults) > 0 {
				keys := make([]string, 0, len(p.Defaults))
				for k := range p.Defaults {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				defaults = fmt.Sprintf("   defaults: %s", strings.Join(keys, ", "))
			}
			plugins = append(plugins, fmt.Sprintf("%s (%s) %s%s", p.DisplayName(), p.Kind, p.Version, defaults))
		}
		card["plugins"] = plugins
	}

	if v.solution != nil {
		dynamicWarnings := bundler.DetectDynamicPaths(v.solution)
		if len(dynamicWarnings) > 0 {
			paths := make([]string, 0, len(dynamicWarnings))
			for _, dw := range dynamicWarnings {
				paths = append(paths, fmt.Sprintf("%s: %s in %s", dw.Location, dw.Kind, dw.Expression))
			}
			card["dynamicPaths"] = paths
		}
	}

	summaryParts := []string{fmt.Sprintf("%d bundled file(s)", totalFiles)}
	if vendoredCount > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("+ %d vendored dependency(ies)", vendoredCount))
	}
	if pluginCount > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("+ %d plugin(s)", pluginCount))
	}
	card["summary"] = strings.Join(summaryParts, " | ")

	return card
}
