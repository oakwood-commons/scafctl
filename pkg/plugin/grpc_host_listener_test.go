// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"os"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// socketEntries lists what is left in dir, which the test dedicates to one
// plugin connection at a time, so anything present is a leftover.
func socketEntries(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name()+"("+e.Type().String()+")")
	}
	return names
}

// A plugin client that is killed right after it starts must leave no callback
// socket behind.
//
// The host serves HostService callbacks to the plugin on a unix socket that
// go-plugin's GRPCBroker.Accept creates. When the broker has already been
// closed, which is what Kill does first, Accept fails and returns WITHOUT
// closing the listener it created, so serving that listener from a goroutine
// that raced Kill left its socket file in the temp directory. The host now
// accepts the listener synchronously while the client is built and closes it
// itself when the client is stopped, so the result no longer depends on timing.
//
// The loop makes the race the test's subject: each iteration starts a client
// and stops it at once, with no call in between that would let the callback
// server finish starting. It runs in process through go-plugin's own test
// connection, so it needs no fixture binary.
func TestGRPCClient_KillRightAfterStartLeavesNoCallbackSocket(t *testing.T) {
	const iterations = 100

	tests := []struct {
		name   string
		plugin func() goplugin.Plugin
		// kill is the host's own cleanup, which runs after go-plugin has
		// closed the broker.
		kill func(dispensed any)
	}{
		{
			name:   "provider client",
			plugin: func() goplugin.Plugin { return &GRPCPlugin{Impl: &MockProviderPlugin{}, HostDeps: hostDepsWithStore()} },
			kill:   func(dispensed any) { (&Client{plugin: dispensed.(ProviderPlugin)}).Kill() },
		},
		{
			name: "auth handler client",
			plugin: func() goplugin.Plugin {
				return &AuthHandlerGRPCPlugin{Impl: &MockAuthHandlerPlugin{}, HostDeps: hostDepsWithStore()}
			},
			kill: func(dispensed any) { (&AuthHandlerClient{plugin: dispensed.(AuthHandlerPlugin)}).Kill() },
		},
	}
	pluginName := map[string]string{"provider client": PluginName, "auth handler client": AuthHandlerPluginName}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := shortTempDir(t)
			t.Setenv("TMPDIR", dir)
			name := pluginName[tt.name]

			for i := range iterations {
				client, _ := goplugin.TestPluginGRPCConn(t, false, map[string]goplugin.Plugin{name: tt.plugin()})
				dispensed, err := client.Dispense(name)
				require.NoError(t, err)

				// Closing the client closes the broker, as Kill does first, and
				// shuts the in-process plugin server down.
				require.NoError(t, client.Close())
				tt.kill(dispensed)

				// The connection's own sockets go away as it shuts down; what
				// outlives that is a leak.
				if !assert.Eventually(t, func() bool { return len(socketEntries(dir)) == 0 },
					3*time.Second, 5*time.Millisecond, "iteration %d", i) {
					t.Fatalf("iteration %d left behind: %v", i, socketEntries(dir))
				}
			}
		})
	}
}

// The callback listener exists as soon as the client does, and stopping the
// client removes it: a client that is never called still cleans up, and
// stopping twice is harmless.
func TestGRPCClient_CallbackListenerExistsFromStartAndIsRemovedOnStop(t *testing.T) {
	dir := shortTempDir(t)
	t.Setenv("TMPDIR", dir)

	plug := &GRPCPlugin{Impl: &MockProviderPlugin{}, HostDeps: hostDepsWithStore()}
	client, _ := goplugin.TestPluginGRPCConn(t, false, map[string]goplugin.Plugin{PluginName: plug})
	withoutCallbacks := len(socketEntries(dir)) // the connection's own server socket

	dispensed, err := client.Dispense(PluginName)
	require.NoError(t, err)
	assert.Len(t, socketEntries(dir), withoutCallbacks+1, "the callback listener is there once the client is built")

	stopper, ok := dispensed.(interface{ StopHostService() })
	require.True(t, ok)
	stopper.StopHostService()
	assert.Len(t, socketEntries(dir), withoutCallbacks, "stopping the client removes the callback socket")
	assert.NotPanics(t, stopper.StopHostService, "stopping twice is safe")

	require.NoError(t, client.Close())
}

// A client built without host dependencies has nothing to call back to: no
// listener is created and stopping it is a no-op.
func TestGRPCClient_NoHostDepsCreatesNoCallbackListener(t *testing.T) {
	dir := shortTempDir(t)
	t.Setenv("TMPDIR", dir)

	plug := &GRPCPlugin{Impl: &MockProviderPlugin{}}
	client, _ := goplugin.TestPluginGRPCConn(t, false, map[string]goplugin.Plugin{PluginName: plug})
	withoutCallbacks := len(socketEntries(dir))

	dispensed, err := client.Dispense(PluginName)
	require.NoError(t, err)
	assert.Len(t, socketEntries(dir), withoutCallbacks, "no host deps means no callback listener")
	assert.Zero(t, dispensed.(*GRPCClient).HostServiceID())
	assert.NotPanics(t, dispensed.(*GRPCClient).StopHostService)

	require.NoError(t, client.Close())
}
