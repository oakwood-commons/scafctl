// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package shellexec

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCoreUtilsEnabled_Windows(t *testing.T) {
	embedderCtx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: "mycli"})
	exePathCtx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: `C:\bin\mycli.exe`})
	appNameCtx := paths.WithAppName(context.Background(), "appcli")

	tests := []struct {
		name    string
		ctx     context.Context
		procEnv map[string]string
		environ []string
		want    bool
	}{
		{
			name: "enabled by default when unset",
			ctx:  context.Background(),
			want: true,
		},
		{
			name:    "disabled via process env false",
			ctx:     context.Background(),
			procEnv: map[string]string{"SCAFCTL_CORE_UTILS": "false"},
			want:    false,
		},
		{
			name:    "disabled via process env with trailing space",
			ctx:     context.Background(),
			procEnv: map[string]string{"SCAFCTL_CORE_UTILS": "false "},
			want:    false,
		},
		{
			name:    "disabled via process env zero",
			ctx:     context.Background(),
			procEnv: map[string]string{"SCAFCTL_CORE_UTILS": "0"},
			want:    false,
		},
		{
			name:    "enabled via process env one",
			ctx:     context.Background(),
			procEnv: map[string]string{"SCAFCTL_CORE_UTILS": "1"},
			want:    true,
		},
		{
			name:    "invalid value defaults to true",
			ctx:     context.Background(),
			procEnv: map[string]string{"SCAFCTL_CORE_UTILS": "not-a-bool"},
			want:    true,
		},
		{
			name:    "environ overrides process env",
			ctx:     context.Background(),
			procEnv: map[string]string{"SCAFCTL_CORE_UTILS": "1"},
			environ: []string{"SCAFCTL_CORE_UTILS=1", "SCAFCTL_CORE_UTILS=0 "},
			want:    false,
		},
		{
			name:    "case insensitive key in environ",
			ctx:     context.Background(),
			environ: []string{"scafctl_core_utils=false"},
			want:    false,
		},
		{
			name:    "embedder binary uses SafeEnvPrefix",
			ctx:     embedderCtx,
			procEnv: map[string]string{"SCAFCTL_CORE_UTILS": "false", "MYCLI_CORE_UTILS": "true"},
			want:    true,
		},
		{
			name:    "embedder binary disabled via MYCLI_CORE_UTILS",
			ctx:     embedderCtx,
			procEnv: map[string]string{"MYCLI_CORE_UTILS": "false"},
			want:    false,
		},
		{
			name:    "windows executable path sanitized before SafeEnvPrefix",
			ctx:     exePathCtx,
			procEnv: map[string]string{"MYCLI_CORE_UTILS": "false"},
			want:    false,
		},
		{
			name:    "paths.WithAppName fallback when settings.Run absent",
			ctx:     appNameCtx,
			procEnv: map[string]string{"APPCLI_CORE_UTILS": "false"},
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SCAFCTL_CORE_UTILS", "")
			t.Setenv("MYCLI_CORE_UTILS", "")
			t.Setenv("APPCLI_CORE_UTILS", "")
			for k, v := range tt.procEnv {
				t.Setenv(k, v)
			}
			got := coreUtilsEnabled(tt.ctx, tt.environ)
			assert.Equal(t, tt.want, got)
			handlers := execHandlers(tt.ctx, tt.environ)
			if tt.want {
				assert.Len(t, handlers, 1)
			} else {
				assert.Nil(t, handlers)
			}
		})
	}
}

func TestRun_WindowsCoreUtils(t *testing.T) {
	t.Run("enabled_by_default_without_host_path", func(t *testing.T) {
		t.Setenv("SCAFCTL_CORE_UTILS", "")
		var stdout bytes.Buffer
		result, err := Run(context.Background(), &RunOptions{
			Command: "cat",
			Shell:   ShellAuto,
			Env:     []string{"PATH=" + t.TempDir()},
			Stdin:   strings.NewReader("windows_coreutils"),
			Stdout:  &stdout,
		})
		require.NoError(t, err)
		assert.Equal(t, 0, result.ExitCode)
		assert.Equal(t, "windows_coreutils", stdout.String())
	})

	t.Run("disabled_via_env_without_host_path", func(t *testing.T) {
		t.Setenv("SCAFCTL_CORE_UTILS", "")
		result, err := Run(context.Background(), &RunOptions{
			Command: "cat",
			Shell:   ShellAuto,
			Env:     []string{"PATH=" + t.TempDir(), "SCAFCTL_CORE_UTILS=false"},
			Stdin:   strings.NewReader("windows_coreutils"),
		})
		if err == nil {
			assert.NotEqual(t, 0, result.ExitCode)
		}
	})
}
