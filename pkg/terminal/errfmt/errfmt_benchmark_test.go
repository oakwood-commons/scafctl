// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package errfmt

import (
	"fmt"
	"io/fs"
	"syscall"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/solution/load"
)

func BenchmarkFormat_WrappedPathError(b *testing.B) {
	err := fmt.Errorf("loading solution: %w",
		fmt.Errorf("reading solution %q: %w", "/work/nonexistent.yaml", &fs.PathError{
			Op:   "open",
			Path: "/work/nonexistent.yaml",
			Err:  syscall.ENOENT,
		}),
	)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = Format(err, "scafctl", false)
	}
}

func BenchmarkFormat_SentinelWithHint(b *testing.B) {
	err := fmt.Errorf("loading solution: %w", load.ErrNoSolutionFound)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = Format(err, "mycli", false)
	}
}

func BenchmarkFormat_DebugPassthrough(b *testing.B) {
	err := fmt.Errorf("loading solution: %w", load.ErrNoSolutionFound)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = Format(err, "scafctl", true)
	}
}
