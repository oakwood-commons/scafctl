// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package sleepprovider

import (
	"context"
	"slices"
	"sync"
	"time"
)

// MockSleepOps records sleep calls without blocking wall-clock time.
type MockSleepOps struct {
	mu        sync.Mutex
	Durations []time.Duration
	Err       error
}

// Sleep records the requested duration and returns Err (if set) or ctx.Err().
func (m *MockSleepOps) Sleep(ctx context.Context, d time.Duration) error {
	m.mu.Lock()
	m.Durations = append(m.Durations, d)
	err := m.Err
	m.mu.Unlock()
	if err != nil {
		return err
	}
	return ctx.Err()
}

// RecordedDurations returns a snapshot of recorded sleep durations.
func (m *MockSleepOps) RecordedDurations() []time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.Durations)
}
