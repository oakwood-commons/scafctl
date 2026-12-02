// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/auth/diagnose"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/update"
)

func BenchmarkRun_Offline(b *testing.B) {
	workDir := b.TempDir()
	homeDir := b.TempDir()
	cacheDir := b.TempDir()
	b.Setenv("XDG_CONFIG_HOME", b.TempDir())
	b.Setenv("XDG_DATA_HOME", b.TempDir())
	b.Setenv("XDG_CACHE_HOME", cacheDir)

	ctx := config.WithConfig(context.Background(), &config.Config{})
	opts := Options{
		BinaryName:     "scafctl",
		WorkDir:        workDir,
		HomeDir:        homeDir,
		PluginCacheDir: cacheDir,
		Offline:        true,
		InspectExecutable: func(_ string) (update.ExecutableInfo, error) {
			return update.ExecutableInfo{
				ExecPath:     "/usr/local/bin/scafctl",
				ResolvedPath: "/usr/local/bin/scafctl",
				TargetDir:    "/usr/local/bin",
			}, nil
		},
		SecretsStoreCheck: func(_ string, _ bool) diagnose.Check {
			return diagnose.Check{
				Category: "secrets",
				Name:     "secrets store",
				Status:   diagnose.StatusOK,
				Message:  "ok",
			}
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, err := Run(ctx, opts)
		if err != nil {
			b.Fatal(err)
		}
	}
}
