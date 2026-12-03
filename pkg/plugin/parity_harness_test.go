// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdkplugin "github.com/oakwood-commons/scafctl-plugin-sdk/plugin"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin/internal/providerplugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// The parity harness runs one provider in two forms and compares them.
//
//   - Built-in: the provider is called directly.
//   - Plugin: the same provider is served by the SDK's own gRPC server (the
//     server every external plugin binary runs) behind an in-memory
//     connection, and reached through the host's real GRPCClient, Client and
//     ProviderWrapper. Every request and response therefore crosses the real
//     wire conversion in both directions.
//
// NewClientFromPlugin is deliberately not used with the in-process adapter:
// that would skip serialization and make every comparison pass vacuously.

const (
	// parityBufSize is the in-memory connection buffer.
	parityBufSize = 1 << 20

	// parityMaxRecvMsgSize matches the receive limit the SDK sets on its
	// plugin server.
	parityMaxRecvMsgSize = 64 << 20
)

// parityServeOverWire serves the adapter through the SDK gRPC server, the server every
// external plugin binary runs, and returns the host-side GRPCClient connected to
// it over bufconn.
func parityServeOverWire(t testing.TB, adapter *providerplugin.Adapter) *GRPCClient {
	t.Helper()
	return parityServeWith(t, func(srv *grpc.Server) {
		proto.RegisterPluginServiceServer(srv, &sdkplugin.GRPCServer{Impl: adapter})
	})
}

// parityServeWith registers a plugin service on a fresh gRPC server and returns the
// host-side GRPCClient connected to it over bufconn.
func parityServeWith(t testing.TB, register func(*grpc.Server)) *GRPCClient {
	t.Helper()

	lis := bufconn.Listen(parityBufSize)
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(parityMaxRecvMsgSize))
	register(srv)
	go func() { _ = srv.Serve(lis) }()

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = conn.Close()
		srv.Stop()
		_ = lis.Close()
	})

	// HostDeps is nil, so the broker is never touched.
	raw, err := (&GRPCPlugin{}).GRPCClient(context.Background(), nil, conn)
	require.NoError(t, err)
	client, ok := raw.(*GRPCClient)
	require.True(t, ok, "GRPCClient returned %T", raw)
	return client
}

// newParityWrapper serves p as a plugin and returns the host's wrapper for it,
// the same object the provider registry holds for an external provider.
func newParityWrapper(t testing.TB, p provider.Provider) *ProviderWrapper {
	t.Helper()

	name := p.Descriptor().Name
	client := NewClientFromPlugin(parityServeOverWire(t, providerplugin.New(p)), name)
	w, err := NewProviderWrapper(client, name)
	require.NoError(t, err)
	return w
}

// parityCanonicalize renders v in the one form both sides of a parity comparison are
// compared in: v marshaled to JSON and decoded back with numbers kept as their
// literal text.
//
// What this hides, and only this: the Go type of a value that JSON cannot
// distinguish. int, int64 and an integral float64 all become the same number;
// []string and []any become the same array; a struct, a map[string]string and
// a map[string]any become the same object. What it keeps: every key and
// element, nil versus empty (null versus [] and {}), string content, and the
// exact digits of every number, so precision lost on the wire still shows.
func parityCanonicalize(t testing.TB, v any) any {
	t.Helper()

	raw, err := json.Marshal(v)
	require.NoError(t, err)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out any
	require.NoError(t, dec.Decode(&out))
	return out
}

// parityErrorText returns the text of err without the "<provider>: " prefix
// that the host adds when a plugin error does not already carry it, so a
// built-in error and its plugin counterpart compare equal whether or not the
// provider prefixed its own message. The remainder is compared verbatim.
func parityErrorText(name string, err error) string {
	if err == nil {
		return ""
	}
	return strings.TrimPrefix(err.Error(), name+": ")
}

// parityResult is one form's answer to a single Execute call.
type parityResult struct {
	out *provider.Output
	err error
}

// parityTerminal is what a form wrote to the terminal streams of its context.
type parityTerminal struct {
	stdout string
	stderr string
}

// parityHostMode is one way the host can call a provider. It selects which path the
// wrapper takes: the unary call, the streaming call into a terminal, or the
// streaming call into capture buffers.
type parityHostMode struct {
	name string

	// apply shapes ctx for the mode and returns a function that reports what the
	// call wrote to the terminal.
	apply func(ctx context.Context) (context.Context, func() parityTerminal)
}

var (
	// parityModeUnary calls the provider with no terminal and no execution mode, so
	// the wrapper uses the unary RPC.
	parityModeUnary = parityHostMode{name: "unary", apply: func(ctx context.Context) (context.Context, func() parityTerminal) {
		return ctx, func() parityTerminal { return parityTerminal{} }
	}}

	// parityModeStream calls the provider with terminal streams, so the wrapper uses
	// the streaming RPC and writes each chunk to them.
	parityModeStream = parityHostMode{name: "stream", apply: func(ctx context.Context) (context.Context, func() parityTerminal) {
		var out, errOut bytes.Buffer
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: &out, ErrOut: &errOut})
		return ctx, func() parityTerminal { return parityTerminal{stdout: out.String(), stderr: errOut.String()} }
	}}

	// parityModeAction calls the provider as an action without a terminal, so the
	// wrapper uses the streaming RPC and captures the chunks. With no terminal
	// there is no terminal output to compare: whatever the plugin streamed shows
	// up in the output, which is compared.
	parityModeAction = parityHostMode{name: "action", apply: func(ctx context.Context) (context.Context, func() parityTerminal) {
		return provider.WithExecutionMode(ctx, provider.CapabilityAction), func() parityTerminal { return parityTerminal{} }
	}}

	parityHostModes = []parityHostMode{parityModeUnary, parityModeStream, parityModeAction}
)

// parityResetTree empties dir and writes files (relative path to content) into it.
func parityResetTree(t testing.TB, dir string, files map[string]string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		require.NoError(t, os.RemoveAll(filepath.Join(dir, e.Name())))
	}
	for rel, content := range files {
		path := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
}

// paritySnapshotTree returns every regular file under dir as relative path to content.
func paritySnapshotTree(t testing.TB, dir string) map[string]string {
	t.Helper()

	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return relErr
		}
		out[filepath.ToSlash(rel)] = string(content)
		return nil
	}))
	return out
}

// parityRunBoth executes input against the built-in provider and its wrapped plugin
// form with the same context.
func parityRunBoth(ctx context.Context, builtin provider.Provider, wrapped *ProviderWrapper, input any) (want, got parityResult) {
	out, err := builtin.Execute(ctx, input)
	want = parityResult{out: out, err: err}
	out, err = wrapped.Execute(ctx, input)
	got = parityResult{out: out, err: err}
	return want, got
}

// requireParity asserts the two forms agree: both succeed with the same
// canonical output, or both fail with the same provider error text and the same
// exit-code class. It reports whether both failed.
func requireParity(t testing.TB, name string, want, got parityResult) (failed bool) {
	t.Helper()

	require.Equal(t, want.err == nil, got.err == nil,
		"built-in err = %v; plugin err = %v", want.err, got.err)
	assert.Equal(t, parityCanonicalize(t, want.out), parityCanonicalize(t, got.out), "output")
	if want.err == nil {
		return false
	}
	assert.Equal(t, parityErrorText(name, want.err), parityErrorText(name, got.err), "error text")
	assert.Equal(t, exitcode.GetCode(want.err), exitcode.GetCode(got.err), "exit-code class")
	return true
}

// parityWhatIf returns the description a form gives for input, through the same
// Descriptor.DescribeWhatIf call the dry-run report uses.
func parityWhatIf(ctx context.Context, p interface{ Descriptor() *provider.Descriptor }, input any) string {
	return p.Descriptor().DescribeWhatIf(ctx, input)
}

// parityDependencies returns what a form's descriptor extracts from inputs, with an
// absent result normalized to an empty slice. The wire cannot carry the
// difference between the two; see TestParity_PinnedDifferences.
func parityDependencies(p interface{ Descriptor() *provider.Descriptor }, inputs map[string]any) []string {
	extract := p.Descriptor().ExtractDependencies
	if extract == nil {
		return nil
	}
	if deps := extract(inputs); deps != nil {
		return deps
	}
	return []string{}
}
