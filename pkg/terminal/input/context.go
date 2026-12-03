// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package input

import "context"

type contextKey struct{}

// WithInput returns a new context with the Input attached.
// When ctx is cancelable and i has no bound context yet, i is bound to ctx.
func WithInput(ctx context.Context, i *Input) context.Context {
	if i != nil && i.ctx == nil && ctx != nil && ctx.Done() != nil {
		i.ctx = ctx
	}
	return context.WithValue(ctx, contextKey{}, i)
}

// FromContext retrieves the Input from the context.
// Returns nil if no Input is present. When ctx is cancelable, binds i to ctx
// so signal cancellation and derived deadlines propagate to interactive reads.
func FromContext(ctx context.Context) *Input {
	if ctx == nil {
		return nil
	}
	i, _ := ctx.Value(contextKey{}).(*Input)
	if i != nil && ctx.Done() != nil {
		i.ctx = ctx
	}
	return i
}
