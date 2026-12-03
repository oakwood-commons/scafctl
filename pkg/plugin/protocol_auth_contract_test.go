// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package plugin

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests run the host against real auth handler plugin processes. The
// refusing plugin (testdata/authrefuse) reports the protocol version a test
// names, which the SDK's own plugins cannot, so every way of loading an auth
// handler plugin can be checked against a plugin the host refuses: that it is
// refused with the right error, that nothing it registered is kept, and that no
// process or socket directory is left behind.

const (
	refusingAuthHandler = "refuse-auth"
	healthyAuthHandler  = "test-auth"

	authVersionEnv = "SCAFCTL_TEST_AUTHREFUSE_VERSION"
	authPIDFileEnv = "SCAFCTL_TEST_AUTHREFUSE_PIDFILE"

	authProcessTimeout = 10 * time.Second
)

var (
	refusingAuthPluginOnce sync.Once
	refusingAuthPluginPath string
	refusingAuthPluginErr  error
)

// buildFixtureBinary compiles the Go program in dir into the file binary.
func buildFixtureBinary(dir, binary string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("building %s: %w\n%s", dir, err, out)
	}
	return nil
}

// buildRefusingAuthHandlerPlugin compiles testdata/authrefuse once and returns
// the path of the binary.
func buildRefusingAuthHandlerPlugin(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping auth handler plugin test in short mode (requires go build)")
	}
	refusingAuthPluginOnce.Do(func() {
		dir, err := os.MkdirTemp("", "scafctl-test-authrefuse-*")
		if err != nil {
			refusingAuthPluginErr = err
			return
		}
		refusingAuthPluginPath = filepath.Join(dir, "scafctl-plugin-test-authrefuse")
		refusingAuthPluginErr = buildFixtureBinary(filepath.Join("testdata", "authrefuse"), refusingAuthPluginPath)
	})
	require.NoError(t, refusingAuthPluginErr)
	return refusingAuthPluginPath
}

// authFixtureRun is the environment one test gives its plugin processes.
type authFixtureRun struct {
	// sockets is the directory the host creates plugin socket directories in.
	// A test that has stopped every plugin finds it empty.
	sockets string

	pidFile string
}

// newAuthFixtureRun points the temp directory of the plugin processes this test
// starts at a directory of its own, and has the refusing plugin report version
// when it is not empty. It cannot be used from a parallel test.
func newAuthFixtureRun(t *testing.T, version string) *authFixtureRun {
	t.Helper()
	// The directory has a short name: a unix socket path has a length limit that
	// a directory named after the test would exceed.
	sockets, err := os.MkdirTemp("", "authrun-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(sockets) })
	run := &authFixtureRun{sockets: sockets, pidFile: filepath.Join(t.TempDir(), "pids")}
	t.Setenv("TMPDIR", run.sockets)
	// An ambient socket directory would take the sockets out of this test's
	// reach. The variable is removed, not emptied: go-plugin appends the host's
	// environment to the plugin's, so an empty value would win over the
	// directory the host makes.
	t.Setenv(goplugin.EnvUnixSocketDir, "")
	require.NoError(t, os.Unsetenv(goplugin.EnvUnixSocketDir))
	t.Setenv(authPIDFileEnv, run.pidFile)
	if version != "" {
		t.Setenv(authVersionEnv, version)
	}
	return run
}

// pids returns the ids of the refusing plugin processes started so far.
func (r *authFixtureRun) pids() []int {
	data, err := os.ReadFile(r.pidFile)
	if err != nil {
		return nil
	}
	var pids []int
	for _, field := range strings.Fields(string(data)) {
		if pid, convErr := strconv.Atoi(field); convErr == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

// requireClean fails unless every refusing plugin process has exited and no
// socket directory is left.
func (r *authFixtureRun) requireClean(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, pid := range r.pids() {
			if err := syscall.Kill(pid, 0); err == nil {
				return false
			}
		}
		entries, err := os.ReadDir(r.sockets)
		return err == nil && len(entries) == 0
	}, authProcessTimeout, 20*time.Millisecond, "a plugin process or socket directory is left behind")
}

// linkedAuthPlugin returns a path of its own for the plugin binary, so that the
// once-per-process warning about the plugin is not shared with other tests.
func linkedAuthPlugin(t *testing.T, binary string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "linked-"+strings.NewReplacer("/", "-", " ", "-").Replace(t.Name()))
	require.NoError(t, os.Symlink(binary, path))
	return path
}

func authResult(name, path string) FetchResult {
	return FetchResult{Name: name, Kind: solution.PluginKindAuthHandler, Path: path}
}

func TestProtocolContract_AuthHandlerVersionMatrix(t *testing.T) {
	binary := buildRefusingAuthHandlerPlugin(t)

	tests := map[string]struct {
		version  string
		refused  bool
		warned   bool
		reported int32
	}{
		"reports a negative version": {version: "-1", refused: true, reported: -1},
		"reports 1":                  {version: "1", refused: true, reported: 1},
		"reports no version":         {version: "0", warned: true},
		"reports 2":                  {version: "2"},
		"reports 3":                  {version: "3"},
		"reports 4":                  {version: "4"},
		"reports 99":                 {version: "99"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			run := newAuthFixtureRun(t, tt.version)
			reg := auth.NewRegistry()
			var out observedOutput

			clients, err := RegisterFetchedAuthHandlerPlugins(out.context(true, false, 0), reg,
				[]FetchResult{authResult(refusingAuthHandler, linkedAuthPlugin(t, binary))}, &ProviderConfig{BinaryName: "cli"})

			if tt.refused {
				var perr *ProtocolVersionError
				require.ErrorAs(t, err, &perr)
				assert.Equal(t, solution.PluginKindAuthHandler, perr.Kind)
				assert.Equal(t, tt.reported, perr.Reported)
				assert.Equal(t, MinAuthHandlerProtocolVersion, perr.Min)
				stage, ok := ErrorStage(err)
				require.True(t, ok)
				assert.Equal(t, StageHandshake, stage)
				assert.Nil(t, clients)
				assert.False(t, reg.Has(refusingAuthHandler), "nothing is left registered against a stopped plugin")
				require.NotEmpty(t, run.pids(), "the plugin was started")
				run.requireClean(t)
				return
			}

			require.NoError(t, err)
			require.Len(t, clients, 1)
			assert.True(t, reg.Has(refusingAuthHandler))
			assert.Equal(t, tt.warned, strings.Contains(out.stderr.String(), "predates plugin protocol versioning"), "stderr: %q", out.stderr.String())
			KillAllAuthHandlers(clients)
			run.requireClean(t)
		})
	}
}

func TestProtocolContract_AuthHandlerFailedFetchStopsEveryPluginItStarted(t *testing.T) {
	refusing := buildRefusingAuthHandlerPlugin(t)
	healthy := buildTestAuthHandlerPlugin(t)

	t.Run("a refused plugin takes the plugins started before it with it", func(t *testing.T) {
		run := newAuthFixtureRun(t, "1")
		reg := auth.NewRegistry()

		clients, err := RegisterFetchedAuthHandlerPlugins(context.Background(), reg,
			[]FetchResult{authResult(healthyAuthHandler, healthy), authResult(refusingAuthHandler, refusing)}, &ProviderConfig{BinaryName: "cli"})

		var perr *ProtocolVersionError
		require.ErrorAs(t, err, &perr)
		assert.Nil(t, clients)
		assert.False(t, reg.Has(healthyAuthHandler), "the healthy plugin's handler is taken back with the call")
		assert.False(t, reg.Has(refusingAuthHandler))
		run.requireClean(t)
	})

	t.Run("a plugin that cannot start does the same", func(t *testing.T) {
		run := newAuthFixtureRun(t, "")
		reg := auth.NewRegistry()
		notAPlugin := filepath.Join(t.TempDir(), "not-a-plugin")
		require.NoError(t, os.WriteFile(notAPlugin, []byte("#!/bin/sh\nexit 0\n"), 0o700)) //nolint:gosec // an executable stub is the point of the test

		clients, err := RegisterFetchedAuthHandlerPlugins(context.Background(), reg,
			[]FetchResult{authResult(healthyAuthHandler, healthy), authResult("broken", notAPlugin)}, &ProviderConfig{BinaryName: "cli"})

		require.Error(t, err)
		stage, ok := ErrorStage(err)
		require.True(t, ok)
		assert.Equal(t, StageSpawn, stage)
		assert.Nil(t, clients)
		assert.False(t, reg.Has(healthyAuthHandler), "the healthy plugin's handler is taken back with the call")
		run.requireClean(t)
	})
}

// The client that is refused stops the plugin itself, so a caller that does not
// look at the error leaves nothing running.
func TestProtocolContract_AuthHandlerClientStopsARefusedPluginByItself(t *testing.T) {
	binary := buildRefusingAuthHandlerPlugin(t)
	run := newAuthFixtureRun(t, "1")
	client, err := NewAuthHandlerClient(binary)
	require.NoError(t, err)
	t.Cleanup(client.Kill)

	err = client.ConfigureAuthHandler(context.Background(), refusingAuthHandler, ProviderConfig{BinaryName: "cli"})

	var perr *ProtocolVersionError
	require.ErrorAs(t, err, &perr)
	run.requireClean(t)
}

func TestProtocolContract_LazyAuthHandlerIsRefusedOnFirstUse(t *testing.T) {
	binary := buildRefusingAuthHandlerPlugin(t)
	run := newAuthFixtureRun(t, "1")
	lazy := NewLazyAuthHandlerWrapper(LazyAuthHandlerConfig{
		Name:      refusingAuthHandler,
		BinPath:   linkedAuthPlugin(t, binary),
		PluginCfg: &ProviderConfig{BinaryName: "cli"},
	})

	_, err := lazy.Status(context.Background())

	var perr *ProtocolVersionError
	require.ErrorAs(t, err, &perr)
	assert.Equal(t, int32(1), perr.Reported)
	assert.Contains(t, err.Error(), "starting auth handler plugin "+refusingAuthHandler)
	assert.False(t, lazy.IsInitialized(), "a refused plugin is not kept")
	require.NotEmpty(t, run.pids(), "the plugin was started")
	run.requireClean(t)
}

func TestProtocolContract_ScopedAuthHandlerRegistrationSkipsARefusedPlugin(t *testing.T) {
	refusing := buildRefusingAuthHandlerPlugin(t)
	healthy := buildTestAuthHandlerPlugin(t)
	run := newAuthFixtureRun(t, "1")

	dir := t.TempDir()
	for name, binary := range map[string]string{"scafctl-plugin-good": healthy, "scafctl-plugin-refuse": refusing} {
		data, err := os.ReadFile(binary)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o700)) //nolint:gosec // an executable plugin is the point of the test
	}
	reg := auth.NewRegistry()
	var out observedOutput

	clients, err := RegisterScopedAuthHandlerPlugins(out.context(true, false, 0), reg, []string{dir},
		func() *ProviderConfig { return &ProviderConfig{BinaryName: "cli"} })

	var perr *ProtocolVersionError
	require.ErrorAs(t, err, &perr, "the plugin that is refused is reported to the caller")
	assert.Equal(t, int32(1), perr.Reported)
	require.Len(t, clients, 1, "the other plugin loads as before")
	assert.Equal(t, filepath.Join(dir, "scafctl-plugin-good"), clients[0].Path())
	assert.True(t, reg.Has(healthyAuthHandler))
	assert.False(t, reg.Has(refusingAuthHandler))

	KillAllAuthHandlers(clients)
	require.NotEmpty(t, run.pids(), "the refusing plugin was started")
	run.requireClean(t)
}

func TestDiscoverAuthHandlers_SkipsWhatItCannotLoad(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "not-a-plugin"), []byte("#!/bin/sh\nexit 0\n"), 0o700)) //nolint:gosec // an executable stub is the point of the test

	t.Run("with the context of the caller", func(t *testing.T) {
		var out observedOutput

		clients, err := DiscoverAuthHandlersContext(out.context(true, false, 0), []string{dir})

		require.NoError(t, err)
		assert.Empty(t, clients)
		assert.Contains(t, out.stderr.String(), "skipping plugin "+filepath.Join(dir, "not-a-plugin"))
	})

	t.Run("without one", func(t *testing.T) {
		clients, err := DiscoverAuthHandlers([]string{dir})

		require.NoError(t, err)
		assert.Empty(t, clients)
	})
}
