// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gitprovider

import (
	"context"
	"io"
)

// MockGitOps is a test double for Ops that falls back to DefaultGitOps when a
// hook function is nil.
type MockGitOps struct {
	EnvironFunc     func() []string
	LookupEnvFunc   func(key string) (string, bool)
	UserHomeDirFunc func() (string, error)
	TempDirFunc     func() string
	RunGitFunc      func(ctx context.Context, workDir string, args, env []string, stdin io.Reader) (stdout, stderr []byte, err error)
	GitVersionFunc  func(ctx context.Context) (string, error)
}

// Environ returns the mocked environment slice or DefaultGitOps{}.Environ().
func (m *MockGitOps) Environ() []string {
	if m.EnvironFunc != nil {
		return m.EnvironFunc()
	}
	return (DefaultGitOps{}).Environ()
}

// LookupEnv returns the mocked environment variable or DefaultGitOps{}.LookupEnv(key).
func (m *MockGitOps) LookupEnv(key string) (string, bool) {
	if m.LookupEnvFunc != nil {
		return m.LookupEnvFunc(key)
	}
	return (DefaultGitOps{}).LookupEnv(key)
}

// UserHomeDir returns the mocked user home directory or DefaultGitOps{}.UserHomeDir().
func (m *MockGitOps) UserHomeDir() (string, error) {
	if m.UserHomeDirFunc != nil {
		return m.UserHomeDirFunc()
	}
	return (DefaultGitOps{}).UserHomeDir()
}

// TempDir returns the mocked temp directory or DefaultGitOps{}.TempDir().
func (m *MockGitOps) TempDir() string {
	if m.TempDirFunc != nil {
		return m.TempDirFunc()
	}
	return (DefaultGitOps{}).TempDir()
}

// RunGit invokes the mocked git runner or DefaultGitOps{}.RunGit.
func (m *MockGitOps) RunGit(ctx context.Context, workDir string, args, env []string, stdin io.Reader) (stdout, stderr []byte, err error) {
	if m.RunGitFunc != nil {
		return m.RunGitFunc(ctx, workDir, args, env, stdin)
	}
	return (DefaultGitOps{}).RunGit(ctx, workDir, args, env, stdin)
}

// GitVersion returns the mocked git version output or DefaultGitOps{}.GitVersion.
func (m *MockGitOps) GitVersion(ctx context.Context) (string, error) {
	if m.GitVersionFunc != nil {
		return m.GitVersionFunc(ctx)
	}
	return (DefaultGitOps{}).GitVersion(ctx)
}
