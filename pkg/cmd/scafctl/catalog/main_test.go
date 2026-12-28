// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/adrg/xdg"
	zkeyring "github.com/zalando/go-keyring"
)

func TestMain(m *testing.M) {
	os.Exit(runIsolatedCatalogCLITests(m))
}

func runIsolatedCatalogCLITests(m *testing.M) int {
	sandboxDir, err := os.MkdirTemp("", "scafctl-cmd-catalog-test-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating catalog CLI test sandbox: %v\n", err)
		return 1
	}
	defer os.RemoveAll(sandboxDir)

	homeDir := filepath.Join(sandboxDir, "home")
	kcDir := filepath.Join(homeDir, "Library", "Keychains")
	dataDir := filepath.Join(sandboxDir, "data")
	cfgDir := filepath.Join(sandboxDir, "config")
	cacheDir := filepath.Join(sandboxDir, "cache")
	stateDir := filepath.Join(sandboxDir, "state")
	for _, dir := range []string{kcDir, dataDir, cfgDir, cacheDir, stateDir} {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			fmt.Fprintf(os.Stderr, "creating sandbox directory %s: %v\n", dir, mkErr)
			return 1
		}
	}
	if writeErr := os.WriteFile(filepath.Join(kcDir, "login.keychain-db"), []byte{}, 0o600); writeErr != nil {
		fmt.Fprintf(os.Stderr, "creating sandbox keychain marker: %v\n", writeErr)
		return 1
	}

	_ = os.Setenv("HOME", homeDir)
	_ = os.Setenv("USERPROFILE", homeDir)
	_ = os.Setenv("XDG_DATA_HOME", dataDir)
	_ = os.Setenv("XDG_CONFIG_HOME", cfgDir)
	_ = os.Setenv("XDG_CACHE_HOME", cacheDir)
	_ = os.Setenv("XDG_STATE_HOME", stateDir)
	_ = os.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/scafctl-test-no-dbus")
	_ = os.Unsetenv("SCAFCTL_SECRET_KEY")
	_ = os.Unsetenv("SCAFCTL_SECRETS_DIR")
	_ = os.Unsetenv("SCAFCTL_REQUIRE_SECURE_KEYRING")

	zkeyring.MockInit()
	defer zkeyring.MockRestore()
	xdg.Reload()

	return m.Run()
}
