// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package secrets

import (
	"context"
	"os"
	"os/exec"
)

func defaultDarwinKeychainOps() darwinKeychainOps {
	return darwinKeychainOps{
		homeDir: os.UserHomeDir,
		stat:    os.Lstat,
		defaultKeychain: func(ctx context.Context) ([]byte, error) {
			return exec.CommandContext(ctx, darwinSecurityBin, "default-keychain", "-d", "user").CombinedOutput()
		},
	}
}

func defaultOSKeyringPreflight(op string) error {
	return checkDarwinKeychainAvailable(op, defaultDarwinKeychainOps())
}
