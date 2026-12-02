// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"context"
	"debug/pe"
	"fmt"
	"io"
	"os"
	"time"
)

const (
	// defenderRetryInitialBackoff is the initial backoff interval when retrying
	// transient Windows file-sharing locks held by real-time AV scanners.
	defenderRetryInitialBackoff = 100 * time.Millisecond

	// defenderRetryMaxElapsed bounds total retry wait time (~3s) for transient
	// Windows file-sharing / access-denied locks.
	defenderRetryMaxElapsed = 3 * time.Second
)

// ValidatePEFile opens filePath and verifies that it is a valid Windows PE
// executable targeting expectedArch ("amd64", "arm64", or "386").
func ValidatePEFile(filePath, expectedArch string) error {
	f, err := os.Open(filePath) //nolint:gosec // G304: filePath points to verified extracted executable inside session cache
	if err != nil {
		return fmt.Errorf("opening PE binary %s: %w", filePath, err)
	}
	defer f.Close()
	return ValidatePEHeader(f, expectedArch)
}

// ValidatePEHeader verifies that r begins with a DOS 'MZ' signature and
// contains a valid COFF/PE header matching expectedArch ("amd64", "arm64", or
// "386"). Used on Windows before executing or swapping a staged .exe so
// corrupted downloads or wrong-architecture binaries fail cleanly in Go.
func ValidatePEHeader(r io.ReaderAt, expectedArch string) error {
	var magic [2]byte
	if _, err := r.ReadAt(magic[:], 0); err != nil {
		return fmt.Errorf("reading PE MZ header: %w", err)
	}
	if magic[0] != 'M' || magic[1] != 'Z' {
		return fmt.Errorf("invalid Windows executable: missing MZ header (got %#x %#x)", magic[0], magic[1])
	}

	peFile, err := pe.NewFile(r)
	if err != nil {
		return fmt.Errorf("parsing PE header: %w", err)
	}
	defer peFile.Close()

	var wantMachine uint16
	switch expectedArch {
	case "amd64":
		wantMachine = pe.IMAGE_FILE_MACHINE_AMD64
	case "arm64":
		wantMachine = pe.IMAGE_FILE_MACHINE_ARM64
	case "386":
		wantMachine = pe.IMAGE_FILE_MACHINE_I386
	case "":
		return nil
	default:
		return fmt.Errorf("unsupported Windows architecture %q", expectedArch)
	}

	if peFile.Machine != wantMachine {
		return fmt.Errorf("PE machine architecture mismatch: got %#x, expected %#x for %s", peFile.Machine, wantMachine, expectedArch)
	}
	return nil
}

// RetryOnSharingViolation executes op and retries with 100ms exponential
// backoff up to defenderRetryMaxElapsed (~3s) whenever isLockErr reports a
// transient file-sharing or access-denied error (for example Windows Defender
// WdFilter.sys scanning a newly closed PE file).
func RetryOnSharingViolation(ctx context.Context, op func() error, isLockErr func(error) bool) error {
	start := time.Now()
	backoff := defenderRetryInitialBackoff

	for {
		err := op()
		if err == nil {
			return nil
		}
		if isLockErr == nil || !isLockErr(err) {
			return err
		}

		elapsed := time.Since(start)
		if elapsed >= defenderRetryMaxElapsed {
			return err
		}
		wait := backoff
		if remaining := defenderRetryMaxElapsed - elapsed; wait > remaining {
			wait = remaining
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}

		backoff *= 2
	}
}
