// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package shellexec

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecHandlers_NonWindowsReturnsNil(t *testing.T) {
	embedderCtx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: "mycli"})
	appNameCtx := paths.WithAppName(context.Background(), "appcli")

	tests := []struct {
		name    string
		ctx     context.Context
		envKey  string
		envVal  string
		environ []string
	}{
		{
			name: "default context and environment",
			ctx:  context.Background(),
		},
		{
			name:   "process env coreutils enabled ignored on non-windows",
			ctx:    context.Background(),
			envKey: "SCAFCTL_CORE_UTILS",
			envVal: "true",
		},
		{
			name:    "run options env coreutils enabled ignored on non-windows",
			ctx:     context.Background(),
			environ: []string{"SCAFCTL_CORE_UTILS=1"},
		},
		{
			name:    "embedder binary context returns nil",
			ctx:     embedderCtx,
			envKey:  "MYCLI_CORE_UTILS",
			envVal:  "1",
			environ: []string{"MYCLI_CORE_UTILS=true"},
		},
		{
			name:    "paths.WithAppName context returns nil",
			ctx:     appNameCtx,
			envKey:  "APPCLI_CORE_UTILS",
			envVal:  "1",
			environ: []string{"APPCLI_CORE_UTILS=true"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.envKey != "" {
				t.Setenv(tt.envKey, tt.envVal)
			}
			assert.Nil(t, execHandlers(tt.ctx, tt.environ))
		})
	}
}

func TestCmdScafctl_Dependencies_CoreutilsGatedToWindows(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found in PATH")
	}

	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)

	withGoEnv := func(extraEnv ...string) []string {
		env := append(slices.Clone(os.Environ()), "GOWORK=off", "CGO_ENABLED=0")
		return append(env, extraEnv...)
	}

	listDeps := func(t *testing.T, extraEnv ...string) []string {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), goBin, "list", "-deps", "./cmd/scafctl")
		cmd.Dir = repoRoot
		cmd.Env = withGoEnv(extraEnv...)

		out, runErr := cmd.CombinedOutput()
		require.NoError(t, runErr, "go list -deps ./cmd/scafctl failed: %s", string(out))
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}

	t.Run("non_windows_excludes_uroot_and_coreutils", func(t *testing.T) {
		deps := listDeps(t)
		assert.Contains(t, deps, "github.com/oakwood-commons/scafctl/pkg/shellexec",
			"cmd/scafctl should transitively depend on pkg/shellexec")

		var forbidden []string
		for _, dep := range deps {
			if dep == "mvdan.cc/sh/moreinterp/coreutils" || strings.HasPrefix(dep, "github.com/u-root/u-root") {
				forbidden = append(forbidden, dep)
			}
		}
		assert.Empty(t, forbidden, "non-Windows cmd/scafctl build must not depend on u-root or moreinterp/coreutils")
	})

	t.Run("windows_includes_coreutils", func(t *testing.T) {
		deps := listDeps(t, "GOOS=windows", "GOARCH=amd64")
		assert.Contains(t, deps, "mvdan.cc/sh/moreinterp/coreutils",
			"Windows cmd/scafctl build must include moreinterp/coreutils")

		hasURoot := false
		for _, dep := range deps {
			if strings.HasPrefix(dep, "github.com/u-root/u-root/") {
				hasURoot = true
				break
			}
		}
		assert.True(t, hasURoot, "Windows cmd/scafctl build must include u-root coreutils packages")
	})

	t.Run("windows_shellexec_tests_compile", func(t *testing.T) {
		outBin := filepath.Join(t.TempDir(), "shellexec.test.exe")
		cmd := exec.CommandContext(context.Background(), goBin, "test", "-c", "-o", outBin, "./pkg/shellexec")
		cmd.Dir = repoRoot
		cmd.Env = withGoEnv("GOOS=windows", "GOARCH=amd64")

		out, runErr := cmd.CombinedOutput()
		require.NoError(t, runErr, "GOOS=windows go test -c ./pkg/shellexec failed: %s", string(out))
	})
}
