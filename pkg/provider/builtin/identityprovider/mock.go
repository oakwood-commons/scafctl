// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package identityprovider

import (
	"context"
	"sync"
	"time"
)

// TokenInfo holds sanitized token metadata returned by Ops.GetToken.
// AccessToken is used internally for JWT claim parsing and redaction tracking
// and must never be returned in provider output, warnings, or errors.
type TokenInfo struct {
	AccessToken string
	TokenType   string
	ExpiresAt   time.Time
	Scope       string
}

// Ops abstracts authentication operations for testability.
type Ops interface {
	GetIdentity(ctx context.Context, handler, scope string) (*Claims, error)
	ListHandlers(ctx context.Context) (handlers []string, defaultHandler string, err error)
	GetToken(ctx context.Context, handler, scope string, minValidFor time.Duration, forceRefresh bool) (*TokenInfo, error)
	GetGroups(ctx context.Context, handler string) ([]string, error)
}

// MockIdentityOps implements Ops for concurrency-safe deterministic unit tests.
type MockIdentityOps struct {
	mu             sync.RWMutex
	GetIdentityFn  func(ctx context.Context, handler, scope string) (*Claims, error)
	ListHandlersFn func(ctx context.Context) ([]string, string, error)
	GetTokenFn     func(ctx context.Context, handler, scope string, minValidFor time.Duration, forceRefresh bool) (*TokenInfo, error)
	GetGroupsFn    func(ctx context.Context, handler string) ([]string, error)
}

// GetIdentity delegates to GetIdentityFn if configured.
func (m *MockIdentityOps) GetIdentity(ctx context.Context, handler, scope string) (*Claims, error) {
	m.mu.RLock()
	fn := m.GetIdentityFn
	m.mu.RUnlock()
	if fn != nil {
		return fn(ctx, handler, scope)
	}
	return nil, nil
}

// ListHandlers delegates to ListHandlersFn if configured.
func (m *MockIdentityOps) ListHandlers(ctx context.Context) ([]string, string, error) {
	m.mu.RLock()
	fn := m.ListHandlersFn
	m.mu.RUnlock()
	if fn != nil {
		return fn(ctx)
	}
	return nil, "", nil
}

// GetToken delegates to GetTokenFn if configured.
func (m *MockIdentityOps) GetToken(ctx context.Context, handler, scope string, minValidFor time.Duration, forceRefresh bool) (*TokenInfo, error) {
	m.mu.RLock()
	fn := m.GetTokenFn
	m.mu.RUnlock()
	if fn != nil {
		return fn(ctx, handler, scope, minValidFor, forceRefresh)
	}
	return &TokenInfo{}, nil
}

// GetGroups delegates to GetGroupsFn if configured.
func (m *MockIdentityOps) GetGroups(ctx context.Context, handler string) ([]string, error) {
	m.mu.RLock()
	fn := m.GetGroupsFn
	m.mu.RUnlock()
	if fn != nil {
		return fn(ctx, handler)
	}
	return nil, nil
}

var _ Ops = (*MockIdentityOps)(nil)
