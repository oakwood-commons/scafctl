// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execprovider

import (
	"context"
	"os"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/shellexec"
)

// Ops abstracts shell execution and host environment access for testing.
type Ops interface {
	Run(ctx context.Context, opts *shellexec.RunOptions) (*shellexec.RunResult, error)
	Environ() []string
}

// DefaultExecOps executes commands via pkg/shellexec and reads process env via os.Environ.
type DefaultExecOps struct{}

// Run executes opts via shellexec.RunWithContext.
func (DefaultExecOps) Run(ctx context.Context, opts *shellexec.RunOptions) (*shellexec.RunResult, error) {
	return shellexec.RunWithContext(ctx, opts)
}

// Environ returns the process environment in KEY=VALUE form.
func (DefaultExecOps) Environ() []string {
	return os.Environ()
}

// MockExecOps implements Ops for concurrency-safe deterministic unit tests.
type MockExecOps struct {
	mu        sync.RWMutex
	RunFn     func(ctx context.Context, opts *shellexec.RunOptions) (*shellexec.RunResult, error)
	EnvironFn func() []string
	Env       []string
}

// Run delegates to RunFn or returns a zero-exit result when RunFn is nil.
func (m *MockExecOps) Run(ctx context.Context, opts *shellexec.RunOptions) (*shellexec.RunResult, error) {
	m.mu.RLock()
	fn := m.RunFn
	m.mu.RUnlock()
	if fn != nil {
		return fn(ctx, opts)
	}
	shell := shellexec.ShellAuto
	if opts != nil && opts.Shell != "" {
		shell = opts.Shell
	}
	return &shellexec.RunResult{ExitCode: 0, Shell: shell}, nil
}

// Environ delegates to EnvironFn, returns a clone of Env, or returns nil.
func (m *MockExecOps) Environ() []string {
	m.mu.RLock()
	fn := m.EnvironFn
	env := append([]string(nil), m.Env...)
	m.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return env
}

var (
	_ Ops = DefaultExecOps{}
	_ Ops = (*MockExecOps)(nil)
)
