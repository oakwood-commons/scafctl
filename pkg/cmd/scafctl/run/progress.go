// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"io"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// ProgressReporter adapts output.LiveRenderer for resolver execution progress.
type ProgressReporter struct {
	renderer *output.LiveRenderer
	total    int
}

// NewProgressReporter creates a resolver progress reporter writing to w using
// the unified LiveRenderer. The total parameter indicates the expected number
// of resolvers to execute.
func NewProgressReporter(w io.Writer, total int) *ProgressReporter {
	mode := output.ProgressModePlain
	if output.IsTerminalWriter(w) {
		mode = output.ProgressModeTTY
	}
	r := output.NewLiveRenderer(w,
		output.WithProgressMode(mode),
		output.WithTotal(total),
		output.WithLabel("Resolving"),
		output.WithItemNoun("resolver", "resolvers"),
		output.WithCommitCompleted(false),
		output.WithShowConditionSkips(true),
	)
	return NewProgressReporterWithRenderer(r, total)
}

// NewProgressReporterWithRenderer wraps a pre-configured LiveRenderer for
// resolver execution progress.
func NewProgressReporterWithRenderer(r *output.LiveRenderer, total int) *ProgressReporter {
	if r == nil {
		r = output.NewLiveRenderer(io.Discard, output.WithProgressMode(output.ProgressModeNone))
	}
	return &ProgressReporter{
		renderer: r,
		total:    total,
	}
}

// Renderer returns the underlying LiveRenderer.
func (p *ProgressReporter) Renderer() *output.LiveRenderer {
	return p.renderer
}

// WrapWriter synchronizes w with the underlying LiveRenderer so streamed
// provider output pauses the pinned spinner cleanly.
func (p *ProgressReporter) WrapWriter(w io.Writer) io.Writer {
	return p.renderer.WrapWriter(w)
}

// StartPhase records the start of a resolver execution phase and activates
// each resolver in the phase.
func (p *ProgressReporter) StartPhase(phaseNum int, resolverNames []string) {
	p.renderer.Emit(output.ProgressEvent{
		Kind:      output.ProgressEventPhaseStart,
		Phase:     phaseNum,
		ItemNames: resolverNames,
	})
	for _, name := range resolverNames {
		p.renderer.Emit(output.ProgressEvent{
			Kind:  output.ProgressEventItemStart,
			Phase: phaseNum,
			Name:  name,
		})
	}
}

// Complete marks a resolver as successfully completed.
func (p *ProgressReporter) Complete(resolverName string, elapsed time.Duration) {
	p.renderer.Emit(output.ProgressEvent{
		Kind:    output.ProgressEventItemComplete,
		Name:    resolverName,
		Elapsed: elapsed,
	})
}

// Failed marks a resolver as failed without printing raw error details before
// post-execution secret redaction runs.
func (p *ProgressReporter) Failed(resolverName string, _ error) {
	p.renderer.Emit(output.ProgressEvent{
		Kind: output.ProgressEventItemFailed,
		Name: resolverName,
	})
}

// Skipped marks a resolver as skipped due to a when condition.
func (p *ProgressReporter) Skipped(resolverName string) {
	p.SkippedWithReason(resolverName, resolver.SkipReasonCondition)
}

// SkippedWithReason marks a resolver as skipped with the given skip reason.
func (p *ProgressReporter) SkippedWithReason(resolverName, reason string) {
	if reason == "" {
		reason = resolver.SkipReasonCondition
	}
	p.renderer.Emit(output.ProgressEvent{
		Kind:   output.ProgressEventItemSkipped,
		Name:   resolverName,
		Reason: reason,
	})
}

// Wait stops the live renderer, clears any pinned spinner, and returns total
// elapsed duration.
func (p *ProgressReporter) Wait() time.Duration {
	return p.renderer.Stop()
}

// TotalDuration returns the elapsed time since the reporter was created.
func (p *ProgressReporter) TotalDuration() time.Duration {
	return p.renderer.TotalDuration()
}

// ProgressCallback adapts ProgressReporter to resolver.ProgressCallback.
type ProgressCallback struct {
	reporter *ProgressReporter
}

// NewProgressCallback creates a new progress callback wrapping the given reporter.
func NewProgressCallback(reporter *ProgressReporter) *ProgressCallback {
	return &ProgressCallback{reporter: reporter}
}

// OnPhaseStart is called when a new execution phase begins.
func (c *ProgressCallback) OnPhaseStart(phaseNum int, resolverNames []string) {
	c.reporter.StartPhase(phaseNum, resolverNames)
}

// OnResolverComplete is called when a resolver completes successfully.
func (c *ProgressCallback) OnResolverComplete(resolverName string, elapsed time.Duration) {
	c.reporter.Complete(resolverName, elapsed)
}

// OnResolverFailed is called when a resolver fails.
func (c *ProgressCallback) OnResolverFailed(resolverName string, err error) {
	c.reporter.Failed(resolverName, err)
}

// OnResolverSkipped is called when a resolver is skipped.
func (c *ProgressCallback) OnResolverSkipped(resolverName string) {
	c.reporter.Skipped(resolverName)
}

// OnResolverSkippedWithReason is called when a resolver is skipped with an explicit reason.
func (c *ProgressCallback) OnResolverSkippedWithReason(resolverName, reason string) {
	c.reporter.SkippedWithReason(resolverName, reason)
}

var _ resolver.SkipReasonProgressCallback = (*ProgressCallback)(nil)

type actionProgressSetup struct {
	writer        *writer.Writer
	actionStreams *provider.IOStreams
	callback      *ActionProgressCallback
	progressCB    action.ProgressCallback
	renderer      *output.LiveRenderer
}

// setupActionProgress resolves the unified --progress mode, constructs a
// LiveRenderer, wraps writer and provider streams with synchronized stream
// interceptors, and returns an ActionProgressCallback wired to the renderer.
func setupActionProgress(
	w *writer.Writer,
	actionStreams *provider.IOStreams,
	rawProgressMode string,
	ciDialect output.CIDialect,
	displayTracker *redact.Tracker,
	totalActions int,
	verbose bool,
	quiet bool,
	interactive bool,
	structured bool,
	redactStr func(string) string,
	redactErr func(error) error,
) actionProgressSetup {
	var rawErrOut io.Writer
	if w != nil && w.IOStreams() != nil {
		rawErrOut = w.IOStreams().ErrOut
	}
	mode, err := output.ResolveProgressMode(rawProgressMode, output.ProgressResolveOptions{
		IsTTY:            output.IsTerminalWriter(rawErrOut),
		IsCI:             ciDialect != nil && ciDialect.IsCI(),
		Quiet:            quiet,
		Interactive:      interactive,
		StructuredOutput: structured,
		Verbose:          verbose,
	})
	if err != nil {
		mode = output.ProgressModePlain
	}

	renderer := output.NewLiveRenderer(rawErrOut,
		output.WithProgressMode(mode),
		output.WithCIDialect(ciDialect),
		output.WithNoColor(w.NoColor()),
		output.WithVerbose(verbose),
		output.WithQuiet(quiet),
		output.WithTotal(totalActions),
		output.WithLabel("Running"),
	)

	cbWriter, syncedStreams := synchronizeActionStreamsWithRenderer(w, actionStreams, renderer)
	cb := NewActionProgressCallbackWithRenderer(cbWriter, renderer, ciDialect)
	cb.tracker = displayTracker
	cb.redactStringFn = redactStr
	cb.redactErrorFn = redactErr

	return actionProgressSetup{
		writer:        cbWriter,
		actionStreams: syncedStreams,
		callback:      cb,
		progressCB:    cb,
		renderer:      renderer,
	}
}

// wrapPerActionLineBuffers wraps streams in line-buffered per-action streams so
// parallel sibling actions and forEach iterations flush complete lines atomically.
func wrapPerActionLineBuffers(streams *provider.IOStreams) (action.ExecutorOption, func() error) {
	return action.NewPerActionLineBufferedStreams(streams)
}
