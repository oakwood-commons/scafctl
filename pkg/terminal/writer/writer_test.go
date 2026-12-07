// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package writer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestWriter(opts ...Option) (*Writer, *bytes.Buffer, *bytes.Buffer) {
	outBuf := &bytes.Buffer{}
	errBuf := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{
		In:           io.NopCloser(bytes.NewReader([]byte{})),
		Out:          outBuf,
		ErrOut:       errBuf,
		ColorEnabled: false,
	}
	cliParams := settings.NewCliParams()
	w := New(ioStreams, cliParams, opts...)
	return w, outBuf, errBuf
}

func TestNew(t *testing.T) {
	w, _, _ := newTestWriter()
	assert.NotNil(t, w)
	assert.NotNil(t, w.ioStreams)
	assert.NotNil(t, w.cliParams)
}

func TestSuccess(t *testing.T) {
	w, outBuf, _ := newTestWriter()

	w.Success("Operation completed")
	assert.Contains(t, outBuf.String(), "Operation completed")
	assert.Contains(t, outBuf.String(), "✓")
}

func TestSuccessf(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.NoColor = true

	w.Successf("Processed %d items in %s", 42, "5s")
	assert.Contains(t, outBuf.String(), "[ok] Processed 42 items in 5s")
}

func TestSuccess_NoColor(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.NoColor = true

	w.Success("Operation completed")
	assert.Contains(t, outBuf.String(), "[ok] Operation completed")
	assert.NotContains(t, outBuf.String(), "✓")
}

func TestSuccess_Quiet(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.IsQuiet = true

	w.Success("Operation completed")
	assert.Empty(t, outBuf.String())
}

func TestWarning(t *testing.T) {
	w, outBuf, errBuf := newTestWriter()

	w.Warning("Something might be wrong")
	assert.Empty(t, outBuf.String(), "Warning must write to stderr, not stdout")
	assert.Contains(t, errBuf.String(), "Something might be wrong")
	assert.Contains(t, errBuf.String(), "!")
}

func TestWarningf(t *testing.T) {
	w, outBuf, errBuf := newTestWriter()
	w.cliParams.NoColor = true

	w.Warningf("Item %s not found", "foo")
	assert.Empty(t, outBuf.String(), "Warningf must write to stderr, not stdout")
	assert.Contains(t, errBuf.String(), "Item foo not found")
}

func TestWarning_Quiet(t *testing.T) {
	w, outBuf, errBuf := newTestWriter()
	w.cliParams.IsQuiet = true

	w.Warning("Something might be wrong")
	assert.Empty(t, outBuf.String())
	assert.Empty(t, errBuf.String())
}

func TestWarnStderr(t *testing.T) {
	w, outBuf, errBuf := newTestWriter()

	w.WarnStderr("System diagnostic")
	assert.Empty(t, outBuf.String(), "WarnStderr should not write to stdout")
	assert.Contains(t, errBuf.String(), "System diagnostic")
	assert.Contains(t, errBuf.String(), "!")
}

func TestWarnStderrf(t *testing.T) {
	w, outBuf, errBuf := newTestWriter()
	w.cliParams.NoColor = true

	w.WarnStderrf("Feature %s unavailable", "secrets")
	assert.Empty(t, outBuf.String(), "WarnStderrf should not write to stdout")
	assert.Contains(t, errBuf.String(), "Feature secrets unavailable")
}

func TestWarnStderr_Quiet(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.IsQuiet = true

	w.WarnStderr("System diagnostic")
	assert.Empty(t, errBuf.String())
}

func TestPlainStderr(t *testing.T) {
	w, outBuf, errBuf := newTestWriter()

	w.PlainStderr("diagnostic output")
	assert.Empty(t, outBuf.String(), "PlainStderr should not write to stdout")
	assert.Contains(t, errBuf.String(), "diagnostic output")
	assert.NotContains(t, errBuf.String(), " ! ", "PlainStderr should not add warning styling")
}

func TestPlainStderrf(t *testing.T) {
	w, outBuf, errBuf := newTestWriter()

	w.PlainStderrf("step %d: %s", 1, "completed")
	assert.Empty(t, outBuf.String(), "PlainStderrf should not write to stdout")
	assert.Contains(t, errBuf.String(), "step 1: completed")
}

func TestPlainStderr_Quiet(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.IsQuiet = true

	w.PlainStderr("diagnostic output")
	assert.Empty(t, errBuf.String())
}

func TestError(t *testing.T) {
	w, _, errBuf := newTestWriter()

	w.Error("Something went wrong")
	assert.Contains(t, errBuf.String(), "Something went wrong")
	assert.Contains(t, errBuf.String(), "✗")
}

func TestErrorf(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.NoColor = true

	w.Errorf("Failed to open %s: %v", "file.txt", "not found")
	assert.Contains(t, errBuf.String(), "[fail] Failed to open file.txt: not found")
}

func TestError_NoColor(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.NoColor = true

	w.Error("Something went wrong")
	assert.Contains(t, errBuf.String(), "[fail] Something went wrong")
	assert.NotContains(t, errBuf.String(), "✗")
}

func TestError_NotSuppressedByQuiet(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.IsQuiet = true

	w.Error("Critical error")
	assert.Contains(t, errBuf.String(), "Critical error")
}

func TestErrorWithExit(t *testing.T) {
	var exitCode int
	w, _, errBuf := newTestWriter(WithExitFunc(func(code int) {
		exitCode = code
	}))

	w.ErrorWithExit("Fatal error")
	assert.Contains(t, errBuf.String(), "Fatal error")
	assert.Equal(t, 1, exitCode)
}

func TestErrorWithExitf(t *testing.T) {
	var exitCode int
	w, _, errBuf := newTestWriter(WithExitFunc(func(code int) {
		exitCode = code
	}))

	w.ErrorWithExitf("Fatal error: %s", "reason")
	assert.Contains(t, errBuf.String(), "Fatal error: reason")
	assert.Equal(t, 1, exitCode)
}

func TestErrorWithCode(t *testing.T) {
	var exitCode int
	w, _, errBuf := newTestWriter(WithExitFunc(func(code int) {
		exitCode = code
	}))

	w.ErrorWithCode(42, "Custom exit code error")
	assert.Contains(t, errBuf.String(), "Custom exit code error")
	assert.Equal(t, 42, exitCode)
}

func TestErrorWithCodef(t *testing.T) {
	var exitCode int
	w, _, errBuf := newTestWriter(WithExitFunc(func(code int) {
		exitCode = code
	}))

	w.ErrorWithCodef(42, "Exit %d: %s", 42, "reason")
	assert.Contains(t, errBuf.String(), "Exit 42: reason")
	assert.Equal(t, 42, exitCode)
}

func TestInfo(t *testing.T) {
	w, outBuf, _ := newTestWriter()

	w.Info("Here's some information")
	assert.Contains(t, outBuf.String(), "Here's some information")
	assert.Contains(t, outBuf.String(), " i ")
}

func TestInfof(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.NoColor = true

	w.Infof("Processing %d files", 10)
	assert.Contains(t, outBuf.String(), "Processing 10 files")
}

func TestInfo_Quiet(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.IsQuiet = true

	w.Info("Here's some information")
	assert.Empty(t, outBuf.String())
}

func TestDebug(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.MinLogLevel = "debug" // Enable debug

	w.Debug("Debug information")
	assert.Contains(t, outBuf.String(), "Debug information")
	assert.Contains(t, outBuf.String(), " * ")
}

func TestDebugf(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.MinLogLevel = "debug" // Enable debug
	w.cliParams.NoColor = true

	w.Debugf("Variable x = %d", 42)
	assert.Contains(t, outBuf.String(), "Variable x = 42")
}

func TestDebug_NotEnabled(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.MinLogLevel = "none" // Logs disabled, debug not enabled

	w.Debug("Debug information")
	assert.Empty(t, outBuf.String())
}

func TestDebug_Quiet(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.MinLogLevel = "debug" // Enable debug
	w.cliParams.IsQuiet = true

	w.Debug("Debug information")
	assert.Empty(t, outBuf.String())
}

func TestPlain(t *testing.T) {
	w, outBuf, _ := newTestWriter()

	w.Plain("Plain text without newline")
	assert.Equal(t, "Plain text without newline", outBuf.String())
}

func TestPlainf(t *testing.T) {
	w, outBuf, _ := newTestWriter()

	w.Plainf("Value: %d", 100)
	assert.Equal(t, "Value: 100", outBuf.String())
}

func TestPlain_Quiet(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.IsQuiet = true

	w.Plain("Plain text")
	assert.Empty(t, outBuf.String())
}

func TestPlainln(t *testing.T) {
	w, outBuf, _ := newTestWriter()

	w.Plainln("Plain text with newline")
	assert.Equal(t, "Plain text with newline\n", outBuf.String())
}

func TestPlainlnf(t *testing.T) {
	w, outBuf, _ := newTestWriter()

	w.Plainlnf("Result: %s", "success")
	assert.Equal(t, "Result: success\n", outBuf.String())
}

func TestPlainln_Quiet(t *testing.T) {
	w, outBuf, _ := newTestWriter()
	w.cliParams.IsQuiet = true

	w.Plainln("Plain text")
	assert.Empty(t, outBuf.String())
}

func TestIOStreams(t *testing.T) {
	w, _, _ := newTestWriter()
	assert.NotNil(t, w.IOStreams())
}

func TestCliParams(t *testing.T) {
	w, _, _ := newTestWriter()
	assert.NotNil(t, w.CliParams())
}

func TestNoColor(t *testing.T) {
	w, _, _ := newTestWriter()
	assert.False(t, w.NoColor())

	w.cliParams.NoColor = true
	assert.True(t, w.NoColor())
}

func TestIsQuiet(t *testing.T) {
	w, _, _ := newTestWriter()
	assert.False(t, w.IsQuiet())

	w.cliParams.IsQuiet = true
	assert.True(t, w.IsQuiet())
}

// Context tests

func TestWithWriter_FromContext(t *testing.T) {
	w, _, _ := newTestWriter()
	ctx := context.Background()

	ctx = WithWriter(ctx, w)
	retrieved := FromContext(ctx)

	assert.Equal(t, w, retrieved)
}

func TestFromContext_NoWriter(t *testing.T) {
	ctx := context.Background()
	retrieved := FromContext(ctx)
	assert.Nil(t, retrieved)
}

// Integration-style tests

func TestMultipleMessages(t *testing.T) {
	w, outBuf, errBuf := newTestWriter()
	w.cliParams.NoColor = true

	w.Info("Starting process")
	w.Warning("This is a warning")
	w.Success("Process completed")
	w.Error("But there was an error")

	out := outBuf.String()
	assert.True(t, strings.Contains(out, "Starting process"))
	assert.True(t, strings.Contains(out, "Process completed"))
	assert.False(t, strings.Contains(out, "This is a warning"))
	assert.True(t, strings.Contains(errBuf.String(), "This is a warning"))
	assert.True(t, strings.Contains(errBuf.String(), "But there was an error"))
}

func TestDebugOut(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.NoColor = true

	w.DebugOut("debug output message")
	assert.Contains(t, errBuf.String(), "debug output message")
}

func TestDebugOut_Quiet(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.IsQuiet = true

	w.DebugOut("silent")
	assert.Empty(t, errBuf.String())
}

func TestDebugOutf(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.NoColor = true

	w.DebugOutf("value=%d", 42)
	assert.Contains(t, errBuf.String(), "value=42")
}

func TestDebugOutf_Quiet(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.IsQuiet = true

	w.DebugOutf("quiet value=%d", 99)
	assert.Empty(t, errBuf.String())
}

func TestVerbose(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.Verbose = true
	w.cliParams.NoColor = true

	w.Verbose("verbose message")
	assert.Contains(t, errBuf.String(), "verbose message")
}

func TestVerbose_NotEnabled(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.Verbose = false

	w.Verbose("should not appear")
	assert.Empty(t, errBuf.String())
}

func TestVerbose_Quiet(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.Verbose = true
	w.cliParams.IsQuiet = true

	w.Verbose("quiet verbose")
	assert.Empty(t, errBuf.String())
}

func TestVerbosef(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.Verbose = true
	w.cliParams.NoColor = true

	w.Verbosef("registry=%s scope=%s", "ghcr.io", "repo:write")
	assert.Contains(t, errBuf.String(), "registry=ghcr.io scope=repo:write")
}

func TestVerbosef_NotEnabled(t *testing.T) {
	w, _, errBuf := newTestWriter()
	w.cliParams.Verbose = false

	w.Verbosef("value=%d", 42)
	assert.Empty(t, errBuf.String())
}

func TestVerbose_WritesToStderr(t *testing.T) {
	w, outBuf, errBuf := newTestWriter()
	w.cliParams.Verbose = true
	w.cliParams.NoColor = true

	w.Verbose("stderr check")
	assert.Empty(t, outBuf.String())
	assert.Contains(t, errBuf.String(), "stderr check")
}

func TestVerboseEnabled(t *testing.T) {
	t.Run("true when verbose and not quiet", func(t *testing.T) {
		w, _, _ := newTestWriter()
		w.cliParams.Verbose = true
		w.cliParams.IsQuiet = false
		assert.True(t, w.VerboseEnabled())
	})

	t.Run("false when not verbose", func(t *testing.T) {
		w, _, _ := newTestWriter()
		w.cliParams.Verbose = false
		assert.False(t, w.VerboseEnabled())
	})

	t.Run("false when quiet overrides verbose", func(t *testing.T) {
		w, _, _ := newTestWriter()
		w.cliParams.Verbose = true
		w.cliParams.IsQuiet = true
		assert.False(t, w.VerboseEnabled())
	})
}

func TestWithHumanToStderr(t *testing.T) {
	t.Run("routes human output to stderr", func(t *testing.T) {
		w, outBuf, errBuf := newTestWriter(WithHumanToStderr())
		w.cliParams.NoColor = true

		w.Success("done")
		w.Info("informational")
		w.Warning("careful")
		w.SectionHeader("section")
		w.Plain("plain")
		w.Plainln("plainln")

		assert.Empty(t, outBuf.String(), "stdout must stay clean for machine-readable output")
		combined := errBuf.String()
		assert.Contains(t, combined, "done")
		assert.Contains(t, combined, "informational")
		assert.Contains(t, combined, "careful")
		assert.Contains(t, combined, "section")
		assert.Contains(t, combined, "plain")
		assert.Contains(t, combined, "plainln")
	})

	t.Run("default routes human output to stdout", func(t *testing.T) {
		w, outBuf, errBuf := newTestWriter()
		w.cliParams.NoColor = true

		w.Success("done")
		w.Info("informational")

		assert.Contains(t, outBuf.String(), "done")
		assert.Contains(t, outBuf.String(), "informational")
		assert.Empty(t, errBuf.String())
	})
}

func TestClone(t *testing.T) {
	t.Run("preserves exit func while applying new options", func(t *testing.T) {
		var exitCode int
		base, outBuf, errBuf := newTestWriter(WithExitFunc(func(code int) {
			exitCode = code
		}))
		base.cliParams.NoColor = true

		clone := base.Clone(WithHumanToStderr())

		// The clone keeps the exit function from the base writer.
		clone.ErrorWithCode(7, "boom")
		assert.Equal(t, 7, exitCode)
		assert.Contains(t, errBuf.String(), "boom")

		// The clone applies the new option: human output goes to stderr.
		clone.Success("done")
		assert.Empty(t, outBuf.String(), "cloned writer must keep stdout clean")
		assert.Contains(t, errBuf.String(), "done")
	})

	t.Run("does not mutate the original writer", func(t *testing.T) {
		base, outBuf, _ := newTestWriter()
		base.cliParams.NoColor = true

		_ = base.Clone(WithHumanToStderr())

		// The original still routes human output to stdout.
		base.Success("original")
		assert.Contains(t, outBuf.String(), "original")
	})
}

func TestNilCliParamsSafety(t *testing.T) {
	t.Parallel()
	outBuf := &bytes.Buffer{}
	errBuf := &bytes.Buffer{}
	w := New(&terminal.IOStreams{Out: outBuf, ErrOut: errBuf}, nil)

	assert.False(t, w.NoColor())
	assert.False(t, w.IsQuiet())
	assert.False(t, w.VerboseEnabled())

	var nilWriter *Writer
	assert.False(t, nilWriter.NoColor())
	assert.False(t, nilWriter.IsQuiet())
	assert.False(t, nilWriter.VerboseEnabled())
	nilWriter.Stderrln("ignored")

	w.Success("ok")
	w.Error("err")
	w.Debug("ignored-debug")
	assert.Contains(t, outBuf.String(), "ok")
	assert.Contains(t, errBuf.String(), "err")
	assert.NotContains(t, outBuf.String(), "ignored-debug")
}

func TestStderrln_NotSuppressedByQuiet(t *testing.T) {
	t.Parallel()
	w, outBuf, errBuf := newTestWriter()
	w.cliParams.IsQuiet = true

	w.Stderrln("::error title=build::exit status 1")
	w.Stderrlnf("code=%d", 6)

	assert.Empty(t, outBuf.String())
	assert.Equal(t, "::error title=build::exit status 1\ncode=6\n", errBuf.String())
}

func TestClone_WithIOStreams_PreservesOptions(t *testing.T) {
	t.Parallel()
	var origOut, origErr, newOut, newErr bytes.Buffer
	var exitCode int
	base := New(
		&terminal.IOStreams{Out: &origOut, ErrOut: &origErr},
		&settings.Run{NoColor: true, ExitOnError: true},
		WithHumanToStderr(),
		WithExitFunc(func(code int) { exitCode = code }),
	)

	cloned := base.Clone(WithIOStreams(&terminal.IOStreams{Out: &newOut, ErrOut: &newErr}))
	cloned.Success("routed-to-new-stderr")
	cloned.ErrorWithCode(7, "fatal")

	assert.Empty(t, origOut.String())
	assert.Empty(t, origErr.String())
	assert.Empty(t, newOut.String())
	assert.Contains(t, newErr.String(), "routed-to-new-stderr")
	assert.Contains(t, newErr.String(), "fatal")
	assert.Equal(t, 7, exitCode)
}

type mockDirectiveBuffer struct {
	buf         bytes.Buffer
	atLineStart bool
}

func (m *mockDirectiveBuffer) Write(p []byte) (int, error) {
	n, err := m.buf.Write(p)
	if n > 0 {
		m.atLineStart = p[n-1] == '\n'
	}
	return n, err
}

func (m *mockDirectiveBuffer) WriteDirectiveLine(line string) error {
	if !m.atLineStart {
		_, _ = m.buf.Write([]byte{'\n'})
	}
	_, err := m.buf.WriteString(strings.TrimRight(line, "\r\n") + "\n")
	m.atLineStart = true
	return err
}

func TestDirectiveStderr_AlignsViaDirectiveLineWriterAndRespectsQuiet(t *testing.T) {
	t.Parallel()

	mdb := &mockDirectiveBuffer{atLineStart: true}
	cliParams := &settings.Run{NoColor: true}
	w := New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: mdb}, cliParams)

	_, err := mdb.Write([]byte("unterminated"))
	assert.NoError(t, err)
	w.PlainStderrDirective("::endgroup::")
	assert.Equal(t, "unterminated\n::endgroup::\n", mdb.buf.String())

	// Quiet suppresses PlainStderrDirective, while StderrDirective remains visible.
	cliParams.IsQuiet = true
	w.PlainStderrDirective("::group::ignored")
	_, err = mdb.Write([]byte("tail"))
	assert.NoError(t, err)
	w.StderrDirective("::error title=test::boom")
	assert.Equal(t, "unterminated\n::endgroup::\ntail\n::error title=test::boom\n", mdb.buf.String())

	// Fallback path when ErrOut does not implement WriteDirectiveLine.
	var plainErr bytes.Buffer
	wPlain := New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &plainErr}, &settings.Run{NoColor: true})
	wPlain.PlainStderrDirective("::group::step")
	wPlain.StderrDirective("::error title=step::fail")
	assert.Equal(t, "::group::step\n::error title=step::fail\n", plainErr.String())

	var nilWriter *Writer
	nilWriter.PlainStderrDirective("::group::noop")
	nilWriter.StderrDirective("::error::noop")
}

func TestSublineAndSublinef(t *testing.T) {
	tests := []struct {
		name          string
		noColor       bool
		isQuiet       bool
		humanToStderr bool
		useFormat     bool
		wantOut       string
		wantErr       string
	}{
		{
			name:    "color enabled indents 3 spaces on stdout",
			noColor: false,
			wantOut: "   Run 'scafctl update' to upgrade.\n",
		},
		{
			name:    "no-color indents 2 spaces on stdout",
			noColor: true,
			wantOut: "  Run 'scafctl update' to upgrade.\n",
		},
		{
			name:      "Sublinef formats with color indent",
			noColor:   false,
			useFormat: true,
			wantOut:   "   Run 'scafctl update' to upgrade.\n",
		},
		{
			name:          "WithHumanToStderr routes subline to stderr",
			noColor:       false,
			humanToStderr: true,
			wantErr:       "   Run 'scafctl update' to upgrade.\n",
		},
		{
			name:    "quiet suppresses subline",
			noColor: false,
			isQuiet: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var opts []Option
			if tt.humanToStderr {
				opts = append(opts, WithHumanToStderr())
			}
			w, outBuf, errBuf := newTestWriter(opts...)
			w.cliParams.NoColor = tt.noColor
			w.cliParams.IsQuiet = tt.isQuiet

			if tt.useFormat {
				w.Sublinef("Run '%s update' to upgrade.", "scafctl")
			} else {
				w.Subline("Run 'scafctl update' to upgrade.")
			}

			assert.Equal(t, tt.wantOut, outBuf.String())
			assert.Equal(t, tt.wantErr, errBuf.String())
		})
	}

	var nilWriter *Writer
	nilWriter.Subline("ignored")
}

func TestStepAndStepf(t *testing.T) {
	tests := []struct {
		name      string
		noColor   bool
		isQuiet   bool
		useFormat bool
		wantErr   string
	}{
		{
			name:    "color enabled writes chevron prefix to stderr",
			noColor: false,
			wantErr: " ▸ Verifying release authenticity...\n",
		},
		{
			name:    "no-color writes plain step to stderr",
			noColor: true,
			wantErr: "Verifying release authenticity...\n",
		},
		{
			name:      "Stepf formats arguments to stderr",
			noColor:   false,
			useFormat: true,
			wantErr:   " ▸ Downloading scafctl_1.2.0.tar.gz...\n",
		},
		{
			name:    "quiet suppresses step output",
			noColor: false,
			isQuiet: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, outBuf, errBuf := newTestWriter()
			w.cliParams.NoColor = tt.noColor
			w.cliParams.IsQuiet = tt.isQuiet

			if tt.useFormat {
				w.Stepf("Downloading %s...", "scafctl_1.2.0.tar.gz")
			} else {
				w.Step("Verifying release authenticity...")
			}

			assert.Empty(t, outBuf.String(), "Step must never write to stdout")
			assert.Equal(t, tt.wantErr, errBuf.String())
		})
	}

	var nilWriter *Writer
	nilWriter.Step("ignored")
}

func TestTransientStep(t *testing.T) {
	tests := []struct {
		name        string
		isTTY       bool
		noColor     bool
		isQuiet     bool
		verbose     bool
		termEnv     string
		wantDuring  string
		wantCleaned string
	}{
		{
			name:        "interactive TTY writes transient step and clears idempotently",
			isTTY:       true,
			termEnv:     "xterm-256color",
			wantDuring:  "\r ▸ Checking releases for scafctl...",
			wantCleaned: "\r ▸ Checking releases for scafctl...\r\x1b[K",
		},
		{
			name:        "non-TTY without verbose emits nothing",
			isTTY:       false,
			termEnv:     "xterm-256color",
			wantDuring:  "",
			wantCleaned: "",
		},
		{
			name:        "non-TTY with verbose falls back to Verbose line",
			isTTY:       false,
			verbose:     true,
			noColor:     true,
			termEnv:     "xterm-256color",
			wantDuring:  "Checking releases for scafctl...\n",
			wantCleaned: "Checking releases for scafctl...\n",
		},
		{
			name:        "TERM=dumb suppresses transient escape codes",
			isTTY:       true,
			termEnv:     "dumb",
			wantDuring:  "",
			wantCleaned: "",
		},
		{
			name:        "no-color suppresses transient escape codes",
			isTTY:       true,
			noColor:     true,
			termEnv:     "xterm-256color",
			wantDuring:  "",
			wantCleaned: "",
		},
		{
			name:        "quiet suppresses transient step even on TTY",
			isTTY:       true,
			isQuiet:     true,
			termEnv:     "xterm-256color",
			wantDuring:  "",
			wantCleaned: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TERM", tt.termEnv)
			w, outBuf, errBuf := newTestWriter()
			w.cliParams.NoColor = tt.noColor
			w.cliParams.IsQuiet = tt.isQuiet
			w.cliParams.Verbose = tt.verbose
			isTTY := tt.isTTY
			w.isErrTTY = func() bool { return isTTY }

			stop := w.TransientStep("Checking releases for scafctl...")
			assert.Empty(t, outBuf.String(), "TransientStep must never write to stdout")
			assert.Equal(t, tt.wantDuring, errBuf.String())

			// Calling stop multiple times must be idempotent.
			stop()
			stop()
			assert.Equal(t, tt.wantCleaned, errBuf.String())
		})
	}

	t.Run("default errOutIsTTY detects non-terminal os.Pipe file", func(t *testing.T) {
		r, pipeW, err := os.Pipe()
		require.NoError(t, err)
		defer r.Close()
		defer pipeW.Close()

		w := New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: pipeW}, settings.NewCliParams())
		assert.False(t, w.errOutIsTTY())
		stop := w.TransientStep("Checking...")
		stop()
	})

	var nilWriter *Writer
	stopNil := nilWriter.TransientStep("ignored")
	stopNil()
}

func TestWriter_DataAndDataln_BypassHumanToStderrAndRespectQuiet(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	w := New(ioStreams, &settings.Run{}, WithHumanToStderr())

	w.Info("progress")
	w.Dataln("{\"ok\":true}")
	w.Data("raw")

	assert.Equal(t, "{\"ok\":true}\nraw", outBuf.String())
	assert.Contains(t, errBuf.String(), "progress")

	ioStreamsQ, outQ, _ := terminal.NewTestIOStreams()
	wQuiet := New(ioStreamsQ, &settings.Run{IsQuiet: true}, WithHumanToStderr())
	wQuiet.Dataln("suppressed")
	wQuiet.Data("suppressed")
	assert.Empty(t, outQ.String())

	var nilWriter *Writer
	nilWriter.Data("safe")
	nilWriter.Dataln("safe")
}

func TestWriteError_ErrorFormatterAndQuietNoColorDebug(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("sentinel failure")
	wrapped := fmt.Errorf("outer context: %w", sentinel)

	newRecorderFormatter := func() (ErrorFormatter, *string, *bool, *bool) {
		var seenPrefix string
		var seenDebug bool
		var seenIsSentinel bool
		fn := func(err error, binaryPrefix string, debug bool) FormattedError {
			seenPrefix = binaryPrefix
			seenDebug = debug
			seenIsSentinel = errors.Is(err, sentinel)
			if debug {
				return FormattedError{
					Message: err.Error(),
					Hints:   []string{fmt.Sprintf("run '%s doctor'", binaryPrefix)},
				}
			}
			return FormattedError{
				Message: "concise failure",
				Hints:   []string{fmt.Sprintf("run '%s doctor'", binaryPrefix)},
			}
		}
		return fn, &seenPrefix, &seenDebug, &seenIsSentinel
	}

	t.Run("formats WriteError and emits Hint on stderr only", func(t *testing.T) {
		t.Parallel()
		formatter, seenPrefix, seenDebug, seenIsSentinel := newRecorderFormatter()
		w, outBuf, errBuf := newTestWriter(WithErrorFormatter(formatter))
		w.cliParams.BinaryName = "mycli"
		w.cliParams.CommandPrefix = []string{"platform"}
		w.cliParams.NoColor = true

		w.WriteError(wrapped)

		assert.Empty(t, outBuf.String(), "WriteError and Hints must never write to stdout")
		assert.Equal(t, "[fail] concise failure\n  Hint: run 'mycli platform doctor'\n", errBuf.String())
		assert.Equal(t, "mycli platform", *seenPrefix)
		assert.False(t, *seenDebug)
		assert.True(t, *seenIsSentinel)
		assert.True(t, w.WasHinted(wrapped))
		assert.True(t, w.WasHinted(sentinel))
		assert.Equal(t, []string{"run 'mycli platform doctor'"}, w.LastHintsFor(sentinel))
		assert.Nil(t, w.LastHintsFor(errors.New("unrelated")))
	})

	t.Run("color mode indents Hint by 3 spaces", func(t *testing.T) {
		t.Parallel()
		formatter, _, _, _ := newRecorderFormatter()
		w, _, errBuf := newTestWriter(WithErrorFormatter(formatter))
		w.cliParams.NoColor = false

		w.WriteError(wrapped)
		assert.Contains(t, errBuf.String(), "\n   Hint: run 'scafctl doctor'\n")
	})

	t.Run("quiet keeps primary error visible and suppresses Hints", func(t *testing.T) {
		t.Parallel()
		formatter, _, _, _ := newRecorderFormatter()
		w, outBuf, errBuf := newTestWriter(WithErrorFormatter(formatter))
		w.cliParams.NoColor = true
		w.cliParams.IsQuiet = true

		w.WriteError(wrapped)
		assert.Empty(t, outBuf.String())
		assert.Equal(t, "[fail] concise failure\n", errBuf.String())
	})

	t.Run("debug passes debug=true to ErrorFormatter", func(t *testing.T) {
		t.Parallel()
		formatter, _, seenDebug, _ := newRecorderFormatter()
		w, _, errBuf := newTestWriter(WithErrorFormatter(formatter))
		w.cliParams.NoColor = true
		w.cliParams.MinLogLevel = "debug"

		w.WriteError(wrapped)
		assert.Contains(t, errBuf.String(), "outer context: sentinel failure\n")
		assert.True(t, *seenDebug)
	})

	t.Run("Errorf and ErrorWithCodef synthesize %w for trailing errors", func(t *testing.T) {
		t.Parallel()
		formatter, _, _, seenIsSentinel := newRecorderFormatter()
		var gotCode int
		w, _, errBuf := newTestWriter(
			WithErrorFormatter(formatter),
			WithExitFunc(func(code int) { gotCode = code }),
		)
		w.cliParams.NoColor = true

		w.Errorf("%v", sentinel)
		assert.True(t, *seenIsSentinel)
		assert.Contains(t, errBuf.String(), "Hint: run 'scafctl doctor'")

		errBuf.Reset()
		*seenIsSentinel = false
		w.Errorf("failed to read %q: %s", "solution.yaml", sentinel)
		assert.True(t, *seenIsSentinel, "Errorf('<prefix>: %s', ..., err) must preserve error chain")
		assert.Contains(t, errBuf.String(), "Hint: run 'scafctl doctor'")

		errBuf.Reset()
		*seenIsSentinel = false
		w.ErrorWithCodef(4, "loading %s (100%%): %v", "solution.yaml", sentinel)
		assert.Equal(t, 4, gotCode)
		assert.True(t, *seenIsSentinel)

		errBuf.Reset()
		gotCode = 0
		*seenIsSentinel = false
		w.ErrorWithExitf("--cwd: %v", sentinel)
		assert.Equal(t, 1, gotCode)
		assert.True(t, *seenIsSentinel)

		errBuf.Reset()
		gotCode = 0
		w.WriteErrorWithExit(wrapped)
		assert.Equal(t, 1, gotCode)
		assert.Contains(t, errBuf.String(), "concise failure")

		errBuf.Reset()
		w.Hintf("check %s", "keyring")
		assert.Equal(t, "  Hint: check keyring\n", errBuf.String())

		// Non-error trailing arguments and indexed format verbs fall back cleanly.
		errBuf.Reset()
		w.Errorf("plain string: %v", "not-an-error")
		assert.Equal(t, "[fail] plain string: not-an-error\n", errBuf.String())

		errBuf.Reset()
		w.Errorf("indexed %[1]s: %v", "label", sentinel)
		assert.Contains(t, errBuf.String(), "indexed label: sentinel failure")
	})

	t.Run("typed-nil error pointers never panic and blank hints clear WasHinted", func(t *testing.T) {
		t.Parallel()
		w, _, errBuf := newTestWriter(WithErrorFormatter(func(err error, _ string, _ bool) FormattedError {
			return FormattedError{Message: err.Error(), Hints: []string{"   ", ""}}
		}))
		w.cliParams.NoColor = true

		var typedNil *os.PathError
		assert.NotPanics(t, func() {
			w.WriteError(typedNil)
			w.Errorf("%v", typedNil)
			assert.False(t, w.WasHinted(typedNil))
		})
		assert.Equal(t, "[fail] <nil>\n", errBuf.String())

		errBuf.Reset()
		w.WriteError(sentinel)
		assert.False(t, w.WasHinted(sentinel), "whitespace-only hints must not mark error as hinted")
		assert.Equal(t, "[fail] sentinel failure\n", errBuf.String())
	})

	t.Run("Clone preserves WithErrorFormatter and WithErrorFormatter(nil) disables default", func(t *testing.T) {
		t.Parallel()
		formatter, _, _, _ := newRecorderFormatter()
		base, _, _ := newTestWriter(WithErrorFormatter(formatter))
		base.cliParams.NoColor = true

		var cloneErr bytes.Buffer
		cloned := base.Clone(WithIOStreams(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &cloneErr}))
		cloned.WriteError(wrapped)
		assert.Equal(t, "[fail] concise failure\n  Hint: run 'scafctl doctor'\n", cloneErr.String())

		var rawErr bytes.Buffer
		disabled := base.Clone(
			WithIOStreams(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: &rawErr}),
			WithErrorFormatter(nil),
		)
		disabled.WriteError(wrapped)
		assert.Equal(t, "[fail] outer context: sentinel failure\n", rawErr.String())
	})

	t.Run("nil safety on WriteError, Hint, and WasHinted", func(t *testing.T) {
		t.Parallel()
		var nilWriter *Writer
		nilWriter.WriteError(sentinel)
		nilWriter.Hint("ignored")
		assert.False(t, nilWriter.WasHinted(sentinel))
		assert.Nil(t, nilWriter.LastHintsFor(sentinel))

		w, _, errBuf := newTestWriter()
		w.WriteError(nil)
		w.Hint("")
		assert.Empty(t, errBuf.String())
		assert.False(t, w.WasHinted(nil))
		assert.Nil(t, w.LastHintsFor(nil))
	})
}

func TestSetDefaultErrorFormatter(t *testing.T) {
	prev := getDefaultErrorFormatter()
	t.Cleanup(func() { SetDefaultErrorFormatter(prev) })

	SetDefaultErrorFormatter(func(err error, bin string, _ bool) FormattedError {
		return FormattedError{
			Message: "default:" + err.Error(),
			Hints:   []string{"Hint: check " + bin},
		}
	})

	w, outBuf, errBuf := newTestWriter()
	w.cliParams.NoColor = true
	w.Errorf("%v", errors.New("boom"))
	assert.Empty(t, outBuf.String())
	assert.Equal(t, "[fail] default:boom\n  Hint: check scafctl\n", errBuf.String())
}

func TestEmptyState(t *testing.T) {
	t.Parallel()

	t.Run("writes message and hint to stderr only", func(t *testing.T) {
		t.Parallel()
		w, outBuf, errBuf := newTestWriter()
		w.EmptyState("No secrets found.", "Run 'scafctl secrets set <name>' to add one.")
		assert.Empty(t, outBuf.String())
		assert.Equal(t, "No secrets found. Run 'scafctl secrets set <name>' to add one.\n", errBuf.String())
	})

	t.Run("writes message alone when hint is empty", func(t *testing.T) {
		t.Parallel()
		w, outBuf, errBuf := newTestWriter()
		w.EmptyState("No resolvers recorded in snapshot.", "")
		assert.Empty(t, outBuf.String())
		assert.Equal(t, "No resolvers recorded in snapshot.\n", errBuf.String())
	})

	t.Run("suppressed when quiet", func(t *testing.T) {
		t.Parallel()
		w, outBuf, errBuf := newTestWriter()
		w.cliParams.IsQuiet = true
		w.EmptyState("No secrets found.", "Run 'scafctl secrets set <name>' to add one.")
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
	})

	t.Run("nil safe and empty no-op", func(t *testing.T) {
		t.Parallel()
		var nilWriter *Writer
		nilWriter.EmptyState("ignored", "ignored")

		w, outBuf, errBuf := newTestWriter()
		w.EmptyState("   ", "  ")
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
	})
}

func TestFormatErrorAndFallback(t *testing.T) {
	t.Parallel()

	sampleErr := errors.New("boom")
	fallback := func(err error, bin string, debug bool) FormattedError {
		return FormattedError{
			Message: fmt.Sprintf("fallback(%s,%t): %s", bin, debug, err.Error()),
			Hints:   []string{"fallback-hint"},
		}
	}

	t.Run("nil receiver and nil/typed-nil errors are safe", func(t *testing.T) {
		t.Parallel()
		var nilWriter *Writer
		assert.Equal(t, FormattedError{}, nilWriter.FormatError(nil))
		assert.Equal(t, FormattedError{}, nilWriter.FormatErrorWithFallback(nil, fallback))

		var typedNil *os.PathError
		w, _, _ := newTestWriter()
		assert.Equal(t, FormattedError{}, w.FormatError(typedNil))
		assert.Equal(t, FormattedError{}, w.FormatErrorWithFallback(typedNil, fallback))
	})

	t.Run("explicit WithErrorFormatter overrides fallback", func(t *testing.T) {
		t.Parallel()
		w, _, _ := newTestWriter(WithErrorFormatter(func(err error, _ string, _ bool) FormattedError {
			return FormattedError{Message: "custom:" + err.Error(), Hints: []string{"custom-hint"}}
		}))
		got := w.FormatError(sampleErr)
		assert.Equal(t, "custom:boom", got.Message)
		assert.Equal(t, []string{"custom-hint"}, got.Hints)

		gotWithFallback := w.FormatErrorWithFallback(sampleErr, fallback)
		assert.Equal(t, got, gotWithFallback)
	})

	t.Run("explicit WithErrorFormatter(nil) disables fallback", func(t *testing.T) {
		t.Parallel()
		w, _, _ := newTestWriter(WithErrorFormatter(nil))
		got := w.FormatErrorWithFallback(sampleErr, fallback)
		assert.Equal(t, "boom", got.Message)
		assert.Empty(t, got.Hints)
	})

	t.Run("unset formatter uses fallback when no default formatter is active", func(t *testing.T) {
		// Isolate against any process-wide default formatter for this check.
		prev := getDefaultErrorFormatter()
		SetDefaultErrorFormatter(nil)
		t.Cleanup(func() { SetDefaultErrorFormatter(prev) })

		w, _, _ := newTestWriter()
		w.cliParams.BinaryName = "mycli"
		w.cliParams.MinLogLevel = "debug"

		got := w.FormatErrorWithFallback(sampleErr, fallback)
		assert.Equal(t, "fallback(mycli,true): boom", got.Message)
		assert.Equal(t, []string{"fallback-hint"}, got.Hints)

		gotNilFallback := w.FormatErrorWithFallback(sampleErr, nil)
		assert.Equal(t, "boom", gotNilFallback.Message)
		assert.Empty(t, gotNilFallback.Hints)
	})
}
