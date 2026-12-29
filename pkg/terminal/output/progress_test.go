// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package output

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func TestParseProgressMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		raw     string
		want    ProgressMode
		wantErr bool
	}{
		{raw: "", want: ProgressModeAuto},
		{raw: "auto", want: ProgressModeAuto},
		{raw: " AUTO ", want: ProgressModeAuto},
		{raw: "tty", want: ProgressModeTTY},
		{raw: "TTY", want: ProgressModeTTY},
		{raw: "true", want: ProgressModeTTY},
		{raw: "TRUE", want: ProgressModeTTY},
		{raw: "plain", want: ProgressModePlain},
		{raw: "none", want: ProgressModeNone},
		{raw: "false", want: ProgressModeNone},
		{raw: "FALSE", want: ProgressModeNone},
		{raw: "invalid", wantErr: true},
		{raw: "live", wantErr: true},
	}

	for _, tc := range tests {
		t.Run("raw="+tc.raw, func(t *testing.T) {
			t.Parallel()
			got, err := ParseProgressMode(tc.raw)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "invalid progress mode")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestValidProgressModes(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"auto", "tty", "plain", "none"}, ValidProgressModes())
}

func TestResolveProgressMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		opts ProgressResolveOptions
		want ProgressMode
	}{
		{
			name: "auto on TTY selects tty",
			raw:  "auto",
			opts: ProgressResolveOptions{IsTTY: true},
			want: ProgressModeTTY,
		},
		{
			name: "auto on non-TTY selects plain",
			raw:  "auto",
			opts: ProgressResolveOptions{IsTTY: false},
			want: ProgressModePlain,
		},
		{
			name: "auto on non-TTY with SilentWhenAutoPlain selects none",
			raw:  "auto",
			opts: ProgressResolveOptions{IsTTY: false, SilentWhenAutoPlain: true},
			want: ProgressModeNone,
		},
		{
			name: "auto in CI even with TTY selects plain",
			raw:  "auto",
			opts: ProgressResolveOptions{IsTTY: true, IsCI: true},
			want: ProgressModePlain,
		},
		{
			name: "auto in CI with SilentWhenAutoPlain selects none",
			raw:  "auto",
			opts: ProgressResolveOptions{IsTTY: true, IsCI: true, SilentWhenAutoPlain: true},
			want: ProgressModeNone,
		},
		{
			name: "explicit plain on TTY selects plain",
			raw:  "plain",
			opts: ProgressResolveOptions{IsTTY: true},
			want: ProgressModePlain,
		},
		{
			name: "explicit tty or true selects tty",
			raw:  "true",
			opts: ProgressResolveOptions{IsTTY: false},
			want: ProgressModeTTY,
		},
		{
			name: "explicit none or false selects none",
			raw:  "false",
			opts: ProgressResolveOptions{IsTTY: true},
			want: ProgressModeNone,
		},
		{
			name: "quiet suppresses tty",
			raw:  "tty",
			opts: ProgressResolveOptions{IsTTY: true, Quiet: true},
			want: ProgressModeNone,
		},
		{
			name: "interactive suppresses tty",
			raw:  "tty",
			opts: ProgressResolveOptions{IsTTY: true, Interactive: true},
			want: ProgressModeNone,
		},
		{
			name: "structured output suppresses tty without verbose",
			raw:  "tty",
			opts: ProgressResolveOptions{IsTTY: true, StructuredOutput: true},
			want: ProgressModeNone,
		},
		{
			name: "verbose switches TTY to plain transcript",
			raw:  "auto",
			opts: ProgressResolveOptions{IsTTY: true, Verbose: true},
			want: ProgressModePlain,
		},
		{
			name: "verbose with structured output emits plain transcript on stderr",
			raw:  "auto",
			opts: ProgressResolveOptions{IsTTY: true, StructuredOutput: true, Verbose: true},
			want: ProgressModePlain,
		},
		{
			name: "explicit none overrides verbose",
			raw:  "none",
			opts: ProgressResolveOptions{IsTTY: true, Verbose: true},
			want: ProgressModeNone,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ResolveProgressMode(tc.raw, tc.opts)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestIsTerminalWriter(t *testing.T) {
	t.Parallel()
	assert.False(t, IsTerminalWriter(nil))
	assert.False(t, IsTerminalWriter(&bytes.Buffer{}))
	assert.False(t, IsTerminalWriter(io.Discard))
}

func TestLiveRenderer_AntiFlickerDelay(t *testing.T) {
	t.Parallel()

	t.Run("fast run under anti-flicker delay never paints spinner", func(t *testing.T) {
		t.Parallel()
		var buf syncBuffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModeTTY),
			WithNoColor(true),
			WithAntiFlickerDelay(DefaultAntiFlickerDelay),
			WithSpinnerInterval(20*time.Millisecond),
		)
		r.Start()
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "fast-step"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "fast-step", Elapsed: 2 * time.Millisecond})
		r.Stop()

		out := buf.String()
		assert.NotContains(t, out, ansiClearLine, "fast run must not flash spinner clear sequences")
		assert.Contains(t, out, "[ok] fast-step (2ms)")
	})

	t.Run("slow run paints pinned spinner and erases cleanly on Stop", func(t *testing.T) {
		t.Parallel()
		var buf syncBuffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModeTTY),
			WithNoColor(false),
			WithAntiFlickerDelay(15*time.Millisecond),
			WithSpinnerInterval(15*time.Millisecond),
			WithTerminalWidth(80),
		)
		r.Start()
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "slow-build"})

		require.Eventually(t, func() bool {
			return strings.Contains(buf.String(), "slow-build")
		}, time.Second, 5*time.Millisecond, "spinner should paint after anti-flicker delay")

		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "slow-build", Elapsed: 50 * time.Millisecond})
		r.Stop()

		out := buf.String()
		assert.Contains(t, out, ansiClearLine)
		assert.Contains(t, out, "✓")
		assert.Contains(t, out, "slow-build (50ms)")
		assert.True(t, strings.HasSuffix(out, "\n"), "Stop must leave cursor cleanly at start of line")
	})
}

func TestLiveRenderer_StreamInterceptor_PauseAndLullResume(t *testing.T) {
	t.Parallel()

	t.Run("pauses spinner during active writes and resumes after 250ms lull", func(t *testing.T) {
		t.Parallel()
		var errBuf, outBuf syncBuffer
		r := NewLiveRenderer(&errBuf,
			WithProgressMode(ProgressModeTTY),
			WithNoColor(true),
			WithAntiFlickerDelay(10*time.Millisecond),
			WithSpinnerInterval(15*time.Millisecond),
			WithStreamLullDuration(DefaultStreamLullDuration),
			WithTerminalWidth(80),
		)
		wrappedOut := r.WrapWriter(&outBuf)
		r.Start()
		defer r.Stop()

		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "stream-job"})

		// Wait for initial pinned spinner paint.
		require.Eventually(t, func() bool {
			return strings.Contains(errBuf.String(), "stream-job")
		}, time.Second, 5*time.Millisecond)

		// Stream lines rapidly (faster than the 250ms lull): spinner must stay paused.
		_, err := io.WriteString(wrappedOut, "line 1\n")
		require.NoError(t, err)
		errLenAfterFirstWrite := errBuf.Len()

		for i := 2; i <= 6; i++ {
			time.Sleep(25 * time.Millisecond)
			_, err := fmt.Fprintf(wrappedOut, "line %d\n", i)
			require.NoError(t, err)
		}

		// Zero spinner redraws or ANSI clears while lines are actively streaming.
		assert.Equal(t, errLenAfterFirstWrite, errBuf.Len(), "spinner must remain paused during rapid streamed lines")

		// Wait past the 250ms lull while the action is still active: spinner must return.
		require.Eventually(t, func() bool {
			return errBuf.Len() > errLenAfterFirstWrite && strings.Contains(errBuf.String()[errLenAfterFirstWrite:], "stream-job")
		}, time.Second, 20*time.Millisecond, "spinner should reappear after ~250ms stream lull")

		// Writing another line erases the reappeared spinner cleanly and preserves all streamed bytes.
		_, err = io.WriteString(wrappedOut, "line 7\n")
		require.NoError(t, err)

		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "stream-job", Elapsed: 400 * time.Millisecond})
		r.Stop()

		assert.Equal(t, "line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\n", outBuf.String())
	})

	t.Run("partial streamed line without newline gets newline before spinner resumes", func(t *testing.T) {
		t.Parallel()
		var combined syncBuffer
		r := NewLiveRenderer(&combined,
			WithProgressMode(ProgressModeTTY),
			WithNoColor(true),
			WithAntiFlickerDelay(5*time.Millisecond),
			WithSpinnerInterval(10*time.Millisecond),
			WithStreamLullDuration(40*time.Millisecond),
		)
		wrapped := r.WrapWriter(&combined)
		r.Start()
		defer r.Stop()

		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "prompt-job"})
		require.Eventually(t, func() bool {
			return strings.Contains(combined.String(), "prompt-job")
		}, time.Second, 5*time.Millisecond)

		_, err := io.WriteString(wrapped, "partial-no-nl")
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			return strings.Contains(combined.String(), "partial-no-nl\n"+ansiClearLine)
		}, time.Second, 10*time.Millisecond, "partial streamed line must be followed by newline before spinner redraws")

		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "prompt-job"})
		r.Stop()
	})
}

func TestLiveRenderer_ForEachCollapsing(t *testing.T) {
	t.Parallel()

	t.Run("collapses all-succeeded forEach iterations into one summary line", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
		)
		r.Emit(ProgressEvent{
			Kind:      ProgressEventPhaseStart,
			Phase:     1,
			ItemNames: []string{"createDirs[0]", "createDirs[1]", "createDirs[2]"},
		})
		for i := range 3 {
			name := fmt.Sprintf("createDirs[%d]", i)
			r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: name})
			r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: name, Elapsed: 2 * time.Millisecond})
		}
		r.Emit(ProgressEvent{Kind: ProgressEventPhaseComplete, Phase: 1})
		r.Stop()

		out := buf.String()
		assert.Contains(t, out, "[ok] createDirs (3/3,")
		assert.NotContains(t, out, "createDirs[0]")
		assert.NotContains(t, out, "createDirs[1]")
		assert.NotContains(t, out, "createDirs[2]")
	})

	t.Run("surfaces failed forEach iteration and summarizes mixed group", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
		)
		r.Emit(ProgressEvent{
			Kind:      ProgressEventPhaseStart,
			Phase:     1,
			ItemNames: []string{"deploy[0]", "deploy[1]"},
		})
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "deploy[0]"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "deploy[0]", Elapsed: 5 * time.Millisecond})
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "deploy[1]"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemFailed, Name: "deploy[1]", ErrText: "disk full"})
		r.Stop()

		out := buf.String()
		assert.Contains(t, out, "[fail] deploy[1]")
		assert.Contains(t, out, "disk full")
		assert.Contains(t, out, "[fail] deploy (1/2 succeeded, 1 failed,")
	})

	t.Run("verbose mode prints each forEach iteration individually", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
			WithVerbose(true),
		)
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "deploy[0]"})
		r.Emit(ProgressEvent{Kind: ProgressEventForEachUpdate, Name: "deploy", Completed: 1, Total: 2})
		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "deploy[0]", Elapsed: time.Millisecond})
		r.Stop()

		out := buf.String()
		assert.Contains(t, out, "==> deploy[0]")
		assert.Contains(t, out, "[ACTION] deploy: 1/2 iterations complete")
		assert.Contains(t, out, "done: deploy[0]")
	})

	t.Run("collapses cancelled and up-to-date forEach groups cleanly", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
		)
		r.Emit(ProgressEvent{
			Kind:      ProgressEventPhaseStart,
			Phase:     1,
			ItemNames: []string{"cancelAll[0]", "cancelAll[1]", "cached[0]", "cached[1]", "mixed[0]", "mixed[1]"},
		})
		r.Emit(ProgressEvent{Kind: ProgressEventItemCancelled, Name: "cancelAll[0]"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemCancelled, Name: "cancelAll[1]"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "cached[0]", Reason: "up-to-date"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "cached[1]", Reason: "up-to-date"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "mixed[0]"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "mixed[0]", Elapsed: time.Millisecond})
		r.Emit(ProgressEvent{Kind: ProgressEventItemCancelled, Name: "mixed[1]"})
		r.Stop()

		out := buf.String()
		assert.Contains(t, out, "[cancel] cancelAll (2/2 cancelled,")
		assert.Contains(t, out, "[skip] cached (2/2 up-to-date)")
		assert.Contains(t, out, "[cancel] mixed (1/2 succeeded, 1 cancelled,")
		assert.NotContains(t, out, "0 failed")
	})
}

func TestLiveRenderer_SkipCollapsingAndVerboseGating(t *testing.T) {
	t.Parallel()

	t.Run("default hides condition skips and collapses dependency-failed skips", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(false),
		)
		r.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "cleanup", Reason: "condition"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "build", Description: "Build app"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemFailed, Name: "build", ErrText: "compile error"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "test", Reason: "dependency-failed"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "package", Reason: "dependency-failed"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "deploy", Reason: "dependency-failed"})
		r.Stop()

		out := buf.String()
		assert.NotContains(t, out, "==> build", "scrolling ==> banners must be gated behind --verbose")
		assert.NotContains(t, out, "cleanup", "condition skips must be hidden without --verbose")
		assert.NotContains(t, out, "skipped: test")
		assert.Contains(t, out, "✗")
		assert.Contains(t, out, "compile error")
		assert.Contains(t, out, "○")
		assert.Contains(t, out, "3 downstream actions skipped (use --verbose for full list)")

		snap := r.Snapshot()
		assert.Equal(t, 1, snap.ConditionSkipped)
		assert.Equal(t, 3, snap.DepFailedSkipped)
	})

	t.Run("singular dependency-failed skip uses singular noun and no-color ASCII fallback", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
		)
		r.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "downstream", Reason: "dependency-failed"})
		r.Stop()

		out := buf.String()
		assert.NotContains(t, out, "\x1b[")
		assert.Contains(t, out, "[skip] 1 downstream action skipped (use --verbose for full list)")
	})

	t.Run("verbose prints condition and dependency-failed skips individually without collapsed footer", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
			WithVerbose(true),
		)
		r.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "cleanup", Reason: "condition"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "deploy", Reason: "dependency-failed"})
		r.Stop()

		out := buf.String()
		assert.Contains(t, out, "skipped: cleanup (condition)")
		assert.Contains(t, out, "skipped: deploy (dependency-failed)")
		assert.NotContains(t, out, "downstream action")
	})

	t.Run("WithShowConditionSkips emits condition-false skip line in plain mode only", func(t *testing.T) {
		t.Parallel()
		var plainNoColor bytes.Buffer
		rPlain := NewLiveRenderer(&plainNoColor,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
			WithShowConditionSkips(true),
		)
		rPlain.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "prod_secrets", Reason: "condition"})
		rPlain.Stop()
		assert.Contains(t, plainNoColor.String(), "[skip] prod_secrets (condition false)")

		var plainColor bytes.Buffer
		rColor := NewLiveRenderer(&plainColor,
			WithProgressMode(ProgressModePlain),
			WithNoColor(false),
			WithShowConditionSkips(true),
		)
		rColor.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "prod_secrets", Reason: "condition"})
		rColor.Stop()
		assert.Contains(t, plainColor.String(), "○ prod_secrets (condition false)")

		var ttyBuf bytes.Buffer
		rTTY := NewLiveRenderer(&ttyBuf,
			WithProgressMode(ProgressModeTTY),
			WithNoColor(true),
			WithCommitCompleted(false),
			WithShowConditionSkips(true),
		)
		rTTY.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "prod_secrets", Reason: "condition"})
		rTTY.Stop()
		assert.NotContains(t, ttyBuf.String(), "prod_secrets", "transient TTY mode must not emit condition skip scrollback")
	})

	t.Run("WithItemNoun customizes dependency-failed skip summary without emitting condition false", func(t *testing.T) {
		t.Parallel()
		var singleBuf bytes.Buffer
		rSingle := NewLiveRenderer(&singleBuf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
			WithShowConditionSkips(true),
			WithItemNoun("resolver", "resolvers"),
		)
		rSingle.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "downstream", Reason: "dependency-failed"})
		rSingle.Stop()
		assert.Contains(t, singleBuf.String(), "[skip] 1 downstream resolver skipped (use --verbose for full list)")
		assert.NotContains(t, singleBuf.String(), "condition false")

		var pluralBuf bytes.Buffer
		rPlural := NewLiveRenderer(&pluralBuf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
			WithShowConditionSkips(true),
			WithItemNoun("resolver", "resolvers"),
		)
		rPlural.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "depA", Reason: "dependency-failed"})
		rPlural.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "depB", Reason: "dependency-failed"})
		rPlural.Stop()
		assert.Contains(t, pluralBuf.String(), "[skip] 2 downstream resolvers skipped (use --verbose for full list)")
		assert.NotContains(t, pluralBuf.String(), "condition false")
	})
}

func TestLiveRenderer_CommitCompletedFalse_SuppressesTTYFailureLine(t *testing.T) {
	t.Parallel()

	t.Run("TTY mode with commitCompleted=false suppresses item failure line", func(t *testing.T) {
		t.Parallel()
		var buf syncBuffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModeTTY),
			WithNoColor(true),
			WithCommitCompleted(false),
		)
		r.Start()
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "email"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemFailed, Name: "email", Elapsed: 0})
		r.Stop()

		out := buf.String()
		assert.NotContains(t, out, "[fail] email")
		assert.False(t, r.PrintedFailure())
		assert.Equal(t, 1, r.Snapshot().Failed)
	})

	t.Run("TTY mode with default commitCompleted=true retains item failure line", func(t *testing.T) {
		t.Parallel()
		var buf syncBuffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModeTTY),
			WithNoColor(true),
		)
		r.Start()
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "deploy"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemFailed, Name: "deploy", ErrText: "exit 1"})
		r.Stop()

		out := buf.String()
		assert.Contains(t, out, "[fail] deploy")
		assert.True(t, r.PrintedFailure())
		assert.Equal(t, 1, r.Snapshot().Failed)
	})

	t.Run("plain and verbose modes still emit item failure line when commitCompleted=false", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			mode    ProgressMode
			verbose bool
		}{
			{name: "plain", mode: ProgressModePlain, verbose: false},
			{name: "tty verbose", mode: ProgressModeTTY, verbose: true},
		} {
			var buf syncBuffer
			r := NewLiveRenderer(&buf,
				WithProgressMode(tc.mode),
				WithNoColor(true),
				WithCommitCompleted(false),
				WithVerbose(tc.verbose),
			)
			r.Start()
			r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "email"})
			r.Emit(ProgressEvent{Kind: ProgressEventItemFailed, Name: "email", Elapsed: 0})
			r.Stop()

			assert.Contains(t, buf.String(), "[fail] email", tc.name)
			assert.True(t, r.PrintedFailure(), tc.name)
		}
	})
}

func TestLiveRenderer_GlyphsNoColorAndCIDialect(t *testing.T) {
	t.Parallel()

	t.Run("no-color plain emits pure ASCII without ANSI escapes", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
		)
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "a"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemRetry, Name: "a", Attempt: 1, MaxAttempts: 3, Err: errors.New("flaky")})
		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "a", Elapsed: 10 * time.Millisecond})
		r.Emit(ProgressEvent{Kind: ProgressEventItemSkipped, Name: "b", Reason: "up-to-date"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemCancelled, Name: "c"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemTimeout, Name: "d", Timeout: 5 * time.Second})
		r.Stop()

		out := buf.String()
		assert.NotContains(t, out, "\x1b[")
		assert.Contains(t, out, "[warn] retry 1/3: a: flaky")
		assert.Contains(t, out, "[ok] a (10ms)")
		assert.Contains(t, out, "[skip] b (up-to-date)")
		assert.Contains(t, out, "[cancel] c (cancelled,")
		assert.Contains(t, out, "[fail] timeout: d")
	})

	t.Run("non-TTY plain with color enabled emits unstyled Unicode glyphs without ANSI escapes", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(false),
		)
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "build"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "build", Elapsed: 5 * time.Millisecond})
		r.Emit(ProgressEvent{Kind: ProgressEventItemFailed, Name: "test", ErrText: "failed", Hints: []string{"Hint: run locally"}})
		r.Stop()

		out := buf.String()
		assert.NotContains(t, out, "\x1b[", "non-TTY plain output must not emit ANSI color escapes")
		assert.Contains(t, out, "✓ build (5ms)")
		assert.Contains(t, out, "✗ test (0ms): failed")
		assert.Contains(t, out, "  Hint: run locally")
		assert.NotContains(t, out, "Hint: Hint:")
	})

	t.Run("quiet suppresses failure hints while preserving error line", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModeNone),
			WithNoColor(true),
			WithQuiet(true),
		)
		r.Emit(ProgressEvent{Kind: ProgressEventItemFailed, Name: "test", ErrText: "failed", Hints: []string{"check logs"}})
		r.Stop()

		out := buf.String()
		assert.Contains(t, out, "[fail] test (0ms): failed")
		assert.NotContains(t, out, "Hint:")
	})

	t.Run("CI mode preserves groups and error annotations even under ProgressModeNone", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModeNone),
			WithCIDialect(GitHubActionsDialect()),
			WithNoColor(true),
		)
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "test", Description: "Run tests"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemFailed, Name: "test", ErrText: "exit 1", Hints: []string{"check logs"}})
		r.Stop()

		out := buf.String()
		assert.Contains(t, out, "::group::test: Run tests\n")
		assert.Contains(t, out, "::endgroup::\n")
		assert.Contains(t, out, "::error title=test::exit 1\n")
		assert.Contains(t, out, "Hint: check logs")
		assert.True(t, r.PrintedFailure())
	})
}

func TestLiveRenderer_DecoupledListenerAndSnapshot(t *testing.T) {
	t.Parallel()

	var events []ProgressEventKind
	var r *LiveRenderer
	r = NewLiveRenderer(io.Discard,
		WithProgressMode(ProgressModeNone),
		WithTotal(2),
		WithProgressListener(ProgressListenerFunc(func(ev ProgressEvent) {
			// Calling Snapshot() inside the listener verifies events are dispatched
			// outside the renderer lock (no deadlock).
			_ = r.Snapshot()
			events = append(events, ev.Kind)
		})),
	)

	r.Emit(ProgressEvent{Kind: ProgressEventPhaseStart, Phase: 1, ItemNames: []string{"a", "b"}})
	r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "a"})
	r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "a", Elapsed: time.Millisecond})
	r.Emit(ProgressEvent{Kind: ProgressEventFinallyStart})
	r.Emit(ProgressEvent{Kind: ProgressEventFinallyComplete})
	r.Stop()

	assert.Equal(t, []ProgressEventKind{
		ProgressEventPhaseStart,
		ProgressEventItemStart,
		ProgressEventItemComplete,
		ProgressEventFinallyStart,
		ProgressEventFinallyComplete,
	}, events)
}

func TestLiveRenderer_ConcurrentRaceStress(t *testing.T) {
	t.Parallel()

	var errBuf, outBuf syncBuffer
	r := NewLiveRenderer(&errBuf,
		WithProgressMode(ProgressModeTTY),
		WithNoColor(true),
		WithAntiFlickerDelay(5*time.Millisecond),
		WithSpinnerInterval(5*time.Millisecond),
		WithStreamLullDuration(15*time.Millisecond),
	)
	wrappedOut := r.WrapWriter(&outBuf)
	wrappedErr := r.WrapWriter(&errBuf)
	r.Start()

	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("task-%d", idx)
			r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: name})
			_, _ = fmt.Fprintf(wrappedOut, "out-%d\n", idx)
			_, _ = fmt.Fprintf(wrappedErr, "err-%d\n", idx)
			_ = r.Snapshot()
			r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: name, Elapsed: time.Millisecond})
		}(i)
	}
	wg.Wait()
	r.Stop()
	// Second Stop must be idempotent.
	r.Stop()

	snap := r.Snapshot()
	assert.Equal(t, 10, snap.Succeeded)
	assert.Empty(t, snap.Active)
}

func TestLiveRenderer_NestedSolutionProgressAndPerTargetDirectives(t *testing.T) {
	t.Parallel()

	t.Run("separate stdout directive aligns to column 0 after unterminated write in plain mode", func(t *testing.T) {
		t.Parallel()
		var outBuf, errBuf bytes.Buffer
		r := NewLiveRenderer(&errBuf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
		)
		wOut1 := r.WrapWriter(&outBuf)
		wOut2 := r.WrapWriter(&outBuf)
		_, err := io.WriteString(wOut1, "::notice::building")
		require.NoError(t, err)

		dlw, ok := wOut2.(interface{ WriteDirectiveLine(string) error })
		require.True(t, ok)
		require.NoError(t, dlw.WriteDirectiveLine("::add-mask::secret"))
		assert.Equal(t, "::notice::building\n::add-mask::secret\n", outBuf.String())
		assert.Empty(t, errBuf.String())
	})

	t.Run("repeated child solution forEach invocations each flush collapsed summary", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
		)

		for range 2 {
			r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "[solution:child] deploy[0]"})
			r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "[solution:child] deploy[0]", Elapsed: time.Millisecond})
			r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "[solution:child] deploy[1]"})
			r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "[solution:child] deploy[1]", Elapsed: time.Millisecond})
			r.Emit(ProgressEvent{Kind: ProgressEventForEachUpdate, Name: "[solution:child] deploy", Completed: 2, Total: 2})
		}
		r.Stop()

		assert.Equal(t, 2, strings.Count(buf.String(), "[ok] [solution:child] deploy (2/2,"), "output:\n%s", buf.String())
	})

	t.Run("narrow terminal spinner never exceeds terminal width", func(t *testing.T) {
		t.Parallel()
		for _, width := range []int{1, 2, 5, 10, 16, 20, 40, 80} {
			var buf bytes.Buffer
			r := NewLiveRenderer(&buf,
				WithProgressMode(ProgressModeTTY),
				WithNoColor(true),
				WithTerminalWidth(width),
			)
			r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "long-running-action-name"})
			r.mu.Lock()
			line := r.formatSpinnerLineLocked()
			r.mu.Unlock()
			r.Stop()

			if width <= 1 {
				assert.Empty(t, line, "width=%d should skip painting", width)
			} else {
				assert.Less(t, len(line), width, "width=%d spinner line %q must stay strictly narrower than terminal to prevent wrapping", width, line)
			}
		}
	})

	t.Run("nested child completions do not inflate root progress total", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := NewLiveRenderer(&buf,
			WithProgressMode(ProgressModeTTY),
			WithNoColor(true),
			WithTotal(2),
			WithTerminalWidth(80),
		)

		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "invoke-child"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "[solution:child] a"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "[solution:child] a", Elapsed: time.Millisecond})
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "[solution:child] b"})
		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "[solution:child] b", Elapsed: time.Millisecond})
		r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: "invoke-child", Elapsed: 2 * time.Millisecond})
		r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: "next"})

		r.mu.Lock()
		summary := r.buildActiveSummaryLocked()
		r.mu.Unlock()
		r.Stop()

		assert.Equal(t, "Running (1/2): next", summary)
	})
}

func TestParseForEachName(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in       string
		wantBase string
		wantOK   bool
	}{
		{in: "deploy[0]", wantBase: "deploy", wantOK: true},
		{in: "[solution:sub] deploy[12]", wantBase: "[solution:sub] deploy", wantOK: true},
		{in: "deploy", wantBase: "", wantOK: false},
		{in: "deploy[]", wantBase: "", wantOK: false},
		{in: "deploy[abc]", wantBase: "", wantOK: false},
		{in: "[0]", wantBase: "", wantOK: false},
	}

	for _, tc := range cases {
		base, ok := parseForEachName(tc.in)
		assert.Equal(t, tc.wantOK, ok, "input=%q", tc.in)
		assert.Equal(t, tc.wantBase, base, "input=%q", tc.in)
	}
}

func BenchmarkLiveRenderer_Lifecycle(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		r := NewLiveRenderer(io.Discard,
			WithProgressMode(ProgressModePlain),
			WithNoColor(true),
			WithTotal(3),
		)
		r.Emit(ProgressEvent{Kind: ProgressEventPhaseStart, Phase: 1, ItemNames: []string{"a", "b", "c"}})
		for _, name := range []string{"a", "b", "c"} {
			r.Emit(ProgressEvent{Kind: ProgressEventItemStart, Name: name})
			r.Emit(ProgressEvent{Kind: ProgressEventItemComplete, Name: name, Elapsed: time.Millisecond})
		}
		r.Stop()
	}
}
