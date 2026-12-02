// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package settings

import (
	"context"
	"os"
	"slices"
	"strings"
)

type contextKey string

const (
	settingsContextKey         contextKey = "settings"
	mockedResolversKey         contextKey = "mocked_resolvers_file"
	functionalTestReplayCtxKey contextKey = "functional_test_replay"

	// FunctionalTestEnvSuffix is appended to SafeEnvPrefix(binaryName) to mark
	// subprocess executions spawned by the functional test runner.
	FunctionalTestEnvSuffix = "_FUNCTIONAL_TEST"
)

// IntoContext stores a Settings object in the context
func IntoContext(ctx context.Context, s *Run) context.Context {
	return context.WithValue(ctx, settingsContextKey, s)
}

// FromContext retrieves a Settings object from the context
func FromContext(ctx context.Context) (*Run, bool) {
	val := ctx.Value(settingsContextKey)
	s, ok := val.(*Run)
	return s, ok
}

// BinaryNameFromContext returns the configured binary name from context.
// Returns CliBinaryName when settings are absent or BinaryName is empty.
func BinaryNameFromContext(ctx context.Context) string {
	if ctx == nil {
		return CliBinaryName
	}
	if s, ok := FromContext(ctx); ok && s != nil && s.BinaryName != "" {
		return s.BinaryName
	}
	return CliBinaryName
}

// CommandPrefixFromContext returns a copy of the subcommand mount prefix stored
// on ctx (for example []string{"workflow"} when mounted as "acme workflow").
// Returns nil when Root() is unmounted or settings are absent.
func CommandPrefixFromContext(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	if s, ok := FromContext(ctx); ok && s != nil && len(s.CommandPrefix) > 0 {
		return slices.Clone(s.CommandPrefix)
	}
	return nil
}

// InvocationPrefix formats the human/CLI command prefix combining binaryName
// and optional subcommand mount segments (e.g., "acme" or "acme workflow").
func InvocationPrefix(binaryName string, commandPrefix []string) string {
	bin := strings.TrimSpace(binaryName)
	if bin == "" {
		bin = CliBinaryName
	}
	if len(commandPrefix) == 0 {
		return bin
	}
	parts := []string{bin}
	for _, seg := range commandPrefix {
		if t := strings.TrimSpace(seg); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " ")
}

// InvocationPrefixFromContext returns the full CLI invocation prefix from ctx
// (e.g., "scafctl", "acme", or "acme workflow").
func InvocationPrefixFromContext(ctx context.Context) string {
	return InvocationPrefix(BinaryNameFromContext(ctx), CommandPrefixFromContext(ctx))
}

// WithMockedResolversFile stores the path to a mocked resolvers JSON file in the context.
// Used by the test runner to pass mock data to in-process command execution without
// relying on process-global environment variables.
func WithMockedResolversFile(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, mockedResolversKey, path)
}

// MockedResolversFileFromContext returns the mocked resolvers file path from
// context, if set. Returns empty string and false when not present.
func MockedResolversFileFromContext(ctx context.Context) (string, bool) {
	val, ok := ctx.Value(mockedResolversKey).(string)
	return val, ok && val != ""
}

// WithFunctionalTestReplay marks ctx as an in-process functional test replay
// execution so structured outputs apply the same sensitivity masking as test
// generation without mutating process-global environment variables.
func WithFunctionalTestReplay(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, functionalTestReplayCtxKey, true)
}

// IsFunctionalTestReplay reports whether the current execution is running under
// the functional test runner, checking ctx first and then the binary-scoped
// environment variable set for subprocess test runs.
func IsFunctionalTestReplay(ctx context.Context) bool {
	return IsFunctionalTestReplayForBinary(ctx, BinaryNameFromContext(ctx))
}

// IsFunctionalTestReplayForBinary reports whether the current execution is
// running under the functional test runner for the given binary name.
func IsFunctionalTestReplayForBinary(ctx context.Context, binaryName string) bool {
	if ctx != nil {
		if v, ok := ctx.Value(functionalTestReplayCtxKey).(bool); ok && v {
			return true
		}
	}
	if binaryName == "" {
		binaryName = BinaryNameFromContext(ctx)
	}
	return os.Getenv(SafeEnvPrefix(binaryName)+FunctionalTestEnvSuffix) == "1"
}
