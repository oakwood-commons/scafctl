// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"errors"
	"fmt"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// Acquisition is the result of EnsureAndAcquire. Deps is index-aligned with
// the input deps (same length and order): provider deps a version-aware pool
// loaded have Version pinned to the exact acquired version, and every other dep
// is copied unchanged. Callers route execution-time lookups through Deps so a
// "latest" or range dependency is never re-resolved to a different version than
// the one this acquisition holds a reference on.
//
// Release must be called when the caller is done (typically via defer); it is
// nil-safe and further calls are no-ops.
type Acquisition struct {
	// Deps are the acquired dependencies, index-aligned with the input.
	Deps []solution.PluginDependency

	release func()
	once    sync.Once
}

// ErrInvalidAcquisition reports that a pool's EnsureAndAcquire returned no
// error but an Acquisition that violates its contract (nil, or Deps not
// index-aligned with the requested deps).
var ErrInvalidAcquisition = errors.New("pool returned an invalid acquisition")

// CheckAcquisition verifies that acq honors the EnsureAndAcquire contract for
// a request of want deps: it must be non-nil and its Deps must have exactly
// want entries. Callers check the result before indexing Deps so a broken
// pool implementation fails with an error instead of a panic.
func CheckAcquisition(acq *Acquisition, want int) error {
	if acq == nil {
		return fmt.Errorf("%w: nil acquisition (want %d deps)", ErrInvalidAcquisition, want)
	}
	if len(acq.Deps) != want {
		return fmt.Errorf("%w: got %d deps, want %d", ErrInvalidAcquisition, len(acq.Deps), want)
	}
	return nil
}

// NewAcquisition returns an Acquisition carrying deps whose Release invokes
// release at most once. A nil release is valid (Release becomes a no-op).
func NewAcquisition(deps []solution.PluginDependency, release func()) *Acquisition {
	return &Acquisition{Deps: deps, release: release}
}

// Release drops every reference taken by the acquisition. It is idempotent
// and safe to call on a nil *Acquisition.
func (a *Acquisition) Release() {
	if a == nil {
		return
	}
	a.once.Do(func() {
		if a.release != nil {
			a.release()
		}
	})
}
