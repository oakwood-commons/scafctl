// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package shellexec

import (
	"context"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"mvdan.cc/sh/moreinterp/coreutils"
	"mvdan.cc/sh/v3/interp"
)

const coreUtilsEnvSuffix = "_CORE_UTILS"

// execHandlers returns the chain of ExecHandler middleware for the embedded shell.
// On Windows, Go-native coreutils are enabled by default unless disabled via
// <BINARY>_CORE_UTILS (for example, SCAFCTL_CORE_UTILS=false).
func execHandlers(ctx context.Context, environ []string) []func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	if !coreUtilsEnabled(ctx, environ) {
		return nil
	}
	return []func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc{coreutils.ExecHandler}
}

func resolveBinaryName(ctx context.Context) string {
	if ctx != nil {
		if s, ok := settings.FromContext(ctx); ok && s != nil && strings.TrimSpace(s.BinaryName) != "" {
			return settings.SanitizeBinaryName(strings.TrimSpace(s.BinaryName))
		}
	}
	return settings.SanitizeBinaryName(strings.TrimSpace(paths.AppNameFromContext(ctx)))
}

func coreUtilsEnabled(ctx context.Context, environ []string) bool {
	envKey := settings.SafeEnvPrefix(resolveBinaryName(ctx)) + coreUtilsEnvSuffix
	for i := len(environ) - 1; i >= 0; i-- {
		if k, val, ok := strings.Cut(environ[i], "="); ok && strings.EqualFold(k, envKey) {
			if v, err := strconv.ParseBool(strings.TrimSpace(val)); err == nil {
				return v
			}
			return true
		}
	}
	if v, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(envKey))); err == nil {
		return v
	}
	return true
}

func openPlatformFile(ctx context.Context, path string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return interp.DefaultOpenHandler()(ctx, path, flag, perm)
}
