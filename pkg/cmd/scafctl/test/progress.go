// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package test

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// LiveTestProgress displays live execution progress per functional test using
// the shared output.LiveRenderer (commit-above scrollback + pinned spinner).
type LiveTestProgress struct {
	renderer *output.LiveRenderer
}

// NewLiveTestProgress creates a LiveRenderer-backed test progress reporter
// writing to w. The underlying renderer starts lazily on the first test event
// so early watch-mode aborts never leak a background ticker goroutine.
func NewLiveTestProgress(w io.Writer, noColor bool) *LiveTestProgress {
	mode := output.ProgressModePlain
	if output.IsTerminalWriter(w) {
		mode = output.ProgressModeTTY
	}
	r := output.NewLiveRenderer(w,
		output.WithProgressMode(mode),
		output.WithNoColor(noColor),
		output.WithLabel("Testing"),
	)
	return &LiveTestProgress{
		renderer: r,
	}
}

func (p *LiveTestProgress) barKey(solution, test string) string {
	return solution + " :: " + test
}

// OnTestStart records a test starting execution.
func (p *LiveTestProgress) OnTestStart(solution, test string) {
	key := p.barKey(solution, test)
	p.renderer.Emit(output.ProgressEvent{
		Kind: output.ProgressEventItemStart,
		Name: key,
	})
}

// OnTestComplete records the result and commits the completed test line.
func (p *LiveTestProgress) OnTestComplete(result soltesting.TestResult) {
	key := p.barKey(result.Solution, result.Test)

	switch result.Status {
	case soltesting.StatusPass:
		p.renderer.Emit(output.ProgressEvent{
			Kind:    output.ProgressEventItemComplete,
			Name:    key,
			Elapsed: result.Duration,
		})
	case soltesting.StatusFail, soltesting.StatusError:
		errText := result.Message
		if errText == "" {
			errText = string(result.Status)
		}
		p.renderer.Emit(output.ProgressEvent{
			Kind:    output.ProgressEventItemFailed,
			Name:    key,
			Elapsed: result.Duration,
			ErrText: errText,
		})
	case soltesting.StatusSkip:
		p.renderer.Emit(output.ProgressEvent{
			Kind:   output.ProgressEventItemSkipped,
			Name:   key,
			Reason: string(soltesting.StatusSkip),
		})
	default:
		p.renderer.Emit(output.ProgressEvent{
			Kind:    output.ProgressEventItemComplete,
			Name:    key,
			Elapsed: result.Duration,
		})
	}
}

// Wait stops the live renderer and flushes any remaining output.
func (p *LiveTestProgress) Wait() {
	p.renderer.Stop()
}

// ---------------------------------------------------------------------------
// LineTestProgress — non-TTY fallback
// ---------------------------------------------------------------------------

// LineTestProgress prints one line per completed test.
// Suitable for non-interactive output (CI logs, piped streams).
type LineTestProgress struct {
	w  *writer.Writer
	mu sync.Mutex
}

// NewLineTestProgress creates a line-based progress reporter.
func NewLineTestProgress(w *writer.Writer) *LineTestProgress {
	return &LineTestProgress{w: w}
}

// OnTestStart is a no-op for line-based output.
func (r *LineTestProgress) OnTestStart(_, _ string) {}

// OnTestComplete prints a single status line.
func (r *LineTestProgress) OnTestComplete(result soltesting.TestResult) {
	r.mu.Lock()
	defer r.mu.Unlock()

	icon := "✓"
	switch result.Status {
	case soltesting.StatusPass:
		// icon already set to "✓"
	case soltesting.StatusFail:
		icon = "✗"
	case soltesting.StatusError:
		icon = "!"
	case soltesting.StatusSkip:
		icon = "⊘"
	}

	dur := ""
	if result.Duration > 0 {
		dur = fmt.Sprintf("  (%s)", fmtDuration(result.Duration))
	}

	r.w.Plainlnf("%s %-5s  %s :: %s%s", icon, result.Status, result.Solution, result.Test, dur)
}

// Wait is a no-op for line-based output.
func (r *LineTestProgress) Wait() {}

// ---------------------------------------------------------------------------

// fmtDuration formats a duration in compact human-readable form.
func fmtDuration(d time.Duration) string {
	switch {
	case d < time.Millisecond:
		return fmt.Sprintf("%dµs", d.Microseconds())
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	default:
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
}
