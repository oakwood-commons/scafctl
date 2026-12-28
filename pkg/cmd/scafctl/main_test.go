// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/adrg/xdg"
	zkeyring "github.com/zalando/go-keyring"
)

func TestMain(m *testing.M) {
	os.Exit(runIsolatedRootTests(m))
}

func runIsolatedRootTests(m *testing.M) int {
	// Pin Go build and module caches before overriding HOME so helper builds remain warm.
	if os.Getenv("GOCACHE") == "" {
		if out, err := exec.CommandContext(context.Background(), "go", "env", "GOCACHE").Output(); err == nil {
			if v := strings.TrimSpace(string(out)); v != "" {
				_ = os.Setenv("GOCACHE", v)
			}
		}
	}
	if os.Getenv("GOMODCACHE") == "" {
		if out, err := exec.CommandContext(context.Background(), "go", "env", "GOMODCACHE").Output(); err == nil {
			if v := strings.TrimSpace(string(out)); v != "" {
				_ = os.Setenv("GOMODCACHE", v)
			}
		}
	}
	sandboxDir, err := os.MkdirTemp("", "scafctl-cmd-root-test-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating root CLI test sandbox: %v\n", err)
		return 1
	}
	defer os.RemoveAll(sandboxDir)

	homeDir := filepath.Join(sandboxDir, "home")
	dataDir := filepath.Join(sandboxDir, "data")
	cfgDir := filepath.Join(sandboxDir, "config")
	cacheDir := filepath.Join(sandboxDir, "cache")
	stateDir := filepath.Join(sandboxDir, "state")
	for _, dir := range []string{homeDir, dataDir, cfgDir, cacheDir, stateDir} {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			fmt.Fprintf(os.Stderr, "creating sandbox directory %s: %v\n", dir, mkErr)
			return 1
		}
	}

	_ = os.Setenv("HOME", homeDir)
	_ = os.Setenv("USERPROFILE", homeDir)
	_ = os.Setenv("XDG_DATA_HOME", dataDir)
	_ = os.Setenv("XDG_CONFIG_HOME", cfgDir)
	_ = os.Setenv("XDG_CACHE_HOME", cacheDir)
	_ = os.Setenv("XDG_STATE_HOME", stateDir)
	_ = os.Setenv("SCAFCTL_SECRET_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	_ = os.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/scafctl-test-no-dbus")
	_ = os.Unsetenv("SCAFCTL_SECRETS_DIR")
	_ = os.Unsetenv("SCAFCTL_REQUIRE_SECURE_KEYRING")

	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	defer zkeyring.MockRestore()
	xdg.Reload()

	return m.Run()
}
