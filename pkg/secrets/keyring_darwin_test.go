// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package secrets

import (
	"context"
	"testing"
)

func stubDarwinDefaultKeychainForTest(t *testing.T, keychainPath string) {
	t.Helper()
	orig := defaultDarwinKeychainOps.defaultKeychain
	defaultDarwinKeychainOps.defaultKeychain = func(context.Context) ([]byte, error) {
		return []byte("    \"" + keychainPath + "\"\n"), nil
	}
	t.Cleanup(func() {
		defaultDarwinKeychainOps.defaultKeychain = orig
	})
}
