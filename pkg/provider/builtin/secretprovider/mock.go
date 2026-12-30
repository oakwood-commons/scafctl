// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secretprovider

import (
	"context"
	"sort"
	"sync"
)

// MockSecretOps implements Ops for concurrency-safe deterministic unit tests.
type MockSecretOps struct {
	mu      sync.RWMutex
	Secrets map[string]string
	GetErr  error
	ListErr error
}

// GetSecret looks up name in the mock map.
func (m *MockSecretOps) GetSecret(_ context.Context, name string) (string, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.GetErr != nil {
		return "", false, m.GetErr
	}
	val, ok := m.Secrets[name]
	return val, ok, nil
}

// ListSecrets returns sorted keys from the mock map.
func (m *MockSecretOps) ListSecrets(_ context.Context) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.ListErr != nil {
		return nil, m.ListErr
	}
	names := make([]string, 0, len(m.Secrets))
	for name := range m.Secrets {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}
