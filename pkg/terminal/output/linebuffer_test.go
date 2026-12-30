// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package output

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type syncTestBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncTestBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncTestBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestLineBufferedWriter_FlushesCompleteLinesAndPartialTail(t *testing.T) {
	t.Parallel()

	var dst syncTestBuffer
	lw := NewLineBufferedWriter(&dst, 0)

	_, err := lw.Write([]byte("hel"))
	require.NoError(t, err)
	assert.Empty(t, dst.String(), "partial write without newline must remain buffered")

	_, err = lw.Write([]byte("lo\nwor"))
	require.NoError(t, err)
	assert.Equal(t, "hello\n", dst.String(), "complete line must flush immediately while tail stays buffered")

	require.NoError(t, lw.Flush())
	assert.Equal(t, "hello\nwor", dst.String(), "Flush must emit partial trailing bytes")
}

func TestLineBufferedWriter_MaxBufferCapsLongUnterminatedLine(t *testing.T) {
	t.Parallel()

	var dst syncTestBuffer
	lw := NewLineBufferedWriter(&dst, 8)

	_, err := lw.Write([]byte("1234567890"))
	require.NoError(t, err)
	assert.Equal(t, "1234567890", dst.String())
}

func TestLineBufferedWriter_ConcurrentStreamsNeverInterleaveSubLine(t *testing.T) {
	t.Parallel()

	var dst syncTestBuffer
	group := NewLineStreamGroup(&dst, &dst)

	const workers = 6
	const linesPerWorker = 40

	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			outW, _ := group.StreamsFor(fmt.Sprintf("act-%d", workerID))
			for i := range linesPerWorker {
				_, _ = io.WriteString(outW, fmt.Sprintf("worker-%02d-", workerID))
				_, _ = io.WriteString(outW, fmt.Sprintf("line-%02d\n", i))
			}
			_, _ = io.WriteString(outW, fmt.Sprintf("worker-%02d-tail\n", workerID))
		}(w)
	}
	wg.Wait()
	require.NoError(t, group.FlushAll())

	raw := dst.String()
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	assert.Len(t, lines, workers*(linesPerWorker+1))
	for _, line := range lines {
		assert.Regexp(t, `^worker-\d{2}-(line-\d{2}|tail)$`, line, "sub-line fragments interleaved into %q", line)
	}
}

func TestLineBufferedWriter_WriteDirectiveLineFlushesPartialAndAligns(t *testing.T) {
	t.Parallel()

	var dst syncTestBuffer
	lw := NewLineBufferedWriter(&dst, 0)

	_, err := lw.Write([]byte("partial"))
	require.NoError(t, err)
	require.NoError(t, lw.WriteDirectiveLine("::group::build"))
	assert.Equal(t, "partial\n::group::build\n", dst.String())
}

func TestLineStreamGroup_NilBaseAndCaching(t *testing.T) {
	t.Parallel()

	var nilGroup *LineStreamGroup
	outW, errW := nilGroup.StreamsFor("a")
	assert.Nil(t, outW)
	assert.Nil(t, errW)
	assert.NoError(t, nilGroup.FlushAll())

	var outDst, errDst syncTestBuffer
	group := NewLineStreamGroup(&outDst, &errDst)
	o1, e1 := group.StreamsFor("alpha")
	o2, e2 := group.StreamsFor("alpha")
	assert.Same(t, o1, o2)
	assert.Same(t, e1, e2)

	_, err := io.WriteString(o1, "unterminated")
	require.NoError(t, err)
	assert.Empty(t, outDst.String())

	require.NoError(t, group.FlushAll())
	assert.Equal(t, "unterminated", outDst.String())
}

func TestLineStreamGroup_UnsynchronizedBufferAndDirectiveAlignment(t *testing.T) {
	t.Parallel()

	// Exercise a raw unsynchronized bytes.Buffer directly under -race to verify
	// LineStreamGroup serializes destination writes and shares line-start tracking.
	var rawDst bytes.Buffer
	group := NewLineStreamGroup(&rawDst, &rawDst)

	const workers = 6
	const lines = 25
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			outW, errW := group.StreamsFor(fmt.Sprintf("w-%d", id))
			for i := range lines {
				_, err := io.WriteString(outW, fmt.Sprintf("w%02d-a-", id))
				assert.NoError(t, err)
				_, err = io.WriteString(outW, fmt.Sprintf("b-%02d\n", i))
				assert.NoError(t, err)
			}
			_, err := io.WriteString(errW, fmt.Sprintf("partial-%02d", id))
			assert.NoError(t, err)
		}(w)
	}
	wg.Wait()
	require.NoError(t, group.FlushAll())

	s1Out, _ := group.StreamsFor("w-0")
	dlw, ok := s1Out.(interface{ WriteDirectiveLine(string) error })
	require.True(t, ok)
	require.NoError(t, dlw.WriteDirectiveLine("::notice::done"))

	got := rawDst.String()
	assert.Contains(t, got, "\n::notice::done\n")
	for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if strings.HasPrefix(line, "::") || strings.Contains(line, "partial-") {
			continue
		}
		assert.Regexp(t, `^w\d{2}-a-b-\d{2}$`, line)
	}
}

func TestLineBufferedWriter_ExactMaxBoundariesAndStreamInterceptor(t *testing.T) {
	t.Parallel()

	var dst syncTestBuffer
	lw := NewLineBufferedWriter(&dst, 8)

	_, err := lw.Write([]byte("1234567"))
	require.NoError(t, err)
	assert.Empty(t, dst.String(), "maxBuf-1 bytes without newline must remain buffered")

	_, err = lw.Write([]byte("8"))
	require.NoError(t, err)
	assert.Equal(t, "12345678", dst.String(), "reaching exact maxBuf must flush early")

	_, err = lw.Write([]byte("a\n123456789"))
	require.NoError(t, err)
	assert.Equal(t, "12345678a\n123456789", dst.String(), "newline line plus >=maxBuf tail must both flush")

	var lrBuf bytes.Buffer
	renderer := NewLiveRenderer(&lrBuf, WithProgressMode(ProgressModePlain))
	renderer.Start()
	defer renderer.Stop()

	group := NewLineStreamGroup(renderer.WrapWriter(&lrBuf), renderer.WrapWriter(&lrBuf))
	wOut, _ := group.StreamsFor("act")
	_, err = io.WriteString(wOut, "half")
	require.NoError(t, err)
	dlw := wOut.(interface{ WriteDirectiveLine(string) error })
	require.NoError(t, dlw.WriteDirectiveLine("::warning::check"))
	require.NoError(t, group.FlushAll())
	assert.Contains(t, lrBuf.String(), "half\n::warning::check\n")
}

type failingAfterFirstWriter struct {
	mu    sync.Mutex
	calls int
	out   bytes.Buffer
}

func (f *failingAfterFirstWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls == 1 {
		// Accept line completely on first write, then fail subsequent write.
		return f.out.Write(p)
	}
	return 0, io.ErrClosedPipe
}

func TestLineStreamGroup_SiblingPartialTailSeparatedAndSameActionPreserved(t *testing.T) {
	t.Parallel()

	var dst syncTestBuffer
	group := NewLineStreamGroup(&dst, &dst)

	alphaOut, _ := group.StreamsFor("alpha")
	betaOut, _ := group.StreamsFor("beta")

	_, err := io.WriteString(alphaOut, "alpha-part1")
	require.NoError(t, err)
	require.NoError(t, alphaOut.(interface{ Flush() error }).Flush())

	// Same action continuing after a flush must not inject a separator.
	_, err = io.WriteString(alphaOut, "-part2")
	require.NoError(t, err)
	require.NoError(t, alphaOut.(interface{ Flush() error }).Flush())

	// Sibling action writing after alpha's unterminated tail must start on a new line.
	_, err = io.WriteString(betaOut, "beta-line\n")
	require.NoError(t, err)

	assert.Equal(t, "alpha-part1-part2\nbeta-line\n", dst.String())
}

func TestLineBufferedWriter_ErrorDoesNotDuplicateFlushedBytes(t *testing.T) {
	t.Parallel()

	dst := &failingAfterFirstWriter{}
	lw := NewLineBufferedWriter(dst, 0)

	_, err := lw.Write([]byte("ok\n"))
	require.NoError(t, err)
	_, err = lw.Write([]byte("second\n"))
	require.ErrorIs(t, err, io.ErrClosedPipe)

	assert.Equal(t, "ok\n", dst.out.String())
}

func BenchmarkLineBufferedWriter(b *testing.B) {
	lw := NewLineBufferedWriter(io.Discard, 0)
	chunk1 := []byte("prefix-chunk-")
	chunk2 := []byte("suffix-line\n")

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = lw.Write(chunk1)
		_, _ = lw.Write(chunk2)
	}
	_ = lw.Flush()
}
