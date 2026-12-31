// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package ociprovider

import (
	"context"
	"net/http"
	"sync"
)

// MockOCIOps provides a concurrency-safe mock implementation of Ops for unit tests.
type MockOCIOps struct {
	mu              sync.RWMutex
	Tokens          map[string]string
	TokenErr        error
	RecordedScopes  map[string]string
	CustomTransport http.RoundTripper
}

// NewMockOCIOps creates a new MockOCIOps with initialized maps.
func NewMockOCIOps() *MockOCIOps {
	return &MockOCIOps{
		Tokens:         make(map[string]string),
		RecordedScopes: make(map[string]string),
	}
}

// ResolveAuthToken records the requested scope and returns a mocked token or error.
func (m *MockOCIOps) ResolveAuthToken(_ context.Context, handler, scope string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.RecordedScopes == nil {
		m.RecordedScopes = make(map[string]string)
	}
	m.RecordedScopes[handler] = scope

	if m.TokenErr != nil {
		return "", m.TokenErr
	}
	if tok, ok := m.Tokens[handler]; ok {
		return tok, nil
	}
	return "", errAuthUnavailable
}

// Transport returns the configured custom RoundTripper, if any.
func (m *MockOCIOps) Transport(_ context.Context) http.RoundTripper {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.CustomTransport
}
