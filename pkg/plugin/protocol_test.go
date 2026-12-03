// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr/funcr"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/errexplain"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// observedOutput is what a test sees of the user-facing diagnostics the plugin
// package produces: what went to stderr through the writer in the context, and
// what went to the logger.
type observedOutput struct {
	stderr bytes.Buffer

	mu   sync.Mutex
	logs []string
}

// context returns a context that routes diagnostics into o. withWriter attaches
// a writer (as the CLI does); quiet mirrors --quiet; verbosity is the highest
// logger V-level that is recorded.
func (o *observedOutput) context(withWriter, quiet bool, verbosity int) context.Context {
	ctx := context.Background()
	lgr := funcr.New(func(_, args string) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.logs = append(o.logs, args)
	}, funcr.Options{Verbosity: verbosity})
	ctx = logger.WithLogger(ctx, &lgr)
	if withWriter {
		streams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &o.stderr, false)
		ctx = writer.WithWriter(ctx, writer.New(streams, &settings.Run{NoColor: true, IsQuiet: quiet}))
	}
	return ctx
}

func (o *observedOutput) logged() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.logs, "\n")
}

// isolatedPeer is a peer with its own once-per-plugin warning set, so a test
// does not share warning state with any other.
func isolatedPeer(name, path string) pluginPeer {
	return pluginPeer{name: name, path: path, warned: &onceSet{}}
}

func TestCheckProtocolVersion(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		kind     solution.PluginKind
		reported int32
		verdict  protocolVerdict
		reject   bool
	}{
		"provider reporting nothing predates versioning":     {kind: solution.PluginKindProvider, reported: 0, verdict: protocolUnversioned},
		"provider below the minimum is rejected":             {kind: solution.PluginKindProvider, reported: 1, reject: true},
		"provider negative value is rejected":                {kind: solution.PluginKindProvider, reported: -1, reject: true},
		"provider at the minimum is current":                 {kind: solution.PluginKindProvider, reported: 2, verdict: protocolCurrent},
		"provider at the newest is current":                  {kind: solution.PluginKindProvider, reported: 3, verdict: protocolCurrent},
		"provider just above the newest is newer":            {kind: solution.PluginKindProvider, reported: 4, verdict: protocolNewer},
		"provider far above the newest is newer":             {kind: solution.PluginKindProvider, reported: 99, verdict: protocolNewer},
		"provider at the largest value is newer":             {kind: solution.PluginKindProvider, reported: 1<<31 - 1, verdict: protocolNewer},
		"auth handler reporting nothing predates versioning": {kind: solution.PluginKindAuthHandler, reported: 0, verdict: protocolUnversioned},
		"auth handler below the minimum is rejected":         {kind: solution.PluginKindAuthHandler, reported: 1, reject: true},
		"auth handler at the minimum is current":             {kind: solution.PluginKindAuthHandler, reported: 2, verdict: protocolCurrent},
		"auth handler reporting the SDK value is current":    {kind: solution.PluginKindAuthHandler, reported: 3, verdict: protocolCurrent},
		"auth handler above the newest is newer":             {kind: solution.PluginKindAuthHandler, reported: 4, verdict: protocolNewer},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			verdict, perr := checkProtocolVersion(tt.kind, tt.reported)
			if tt.reject {
				require.NotNil(t, perr)
				assert.Equal(t, tt.kind, perr.Kind)
				assert.Equal(t, tt.reported, perr.Reported)
				assert.Equal(t, minProtocolVersion(tt.kind), perr.Min)
				assert.Equal(t, newestProtocolVersion, perr.Newest)
				return
			}
			require.Nil(t, perr)
			assert.Equal(t, tt.verdict, verdict)
		})
	}
}

func TestProtocolVersionBounds(t *testing.T) {
	t.Parallel()

	// The minimum is the oldest version any SDK has reported; it was never 1.
	assert.Equal(t, int32(2), MinProviderProtocolVersion)
	// The auth minimum follows the auth constant rather than a number of its own.
	assert.Equal(t, AuthHandlerPluginProtocolVersion, MinAuthHandlerProtocolVersion)
	assert.Equal(t, int32(2), MinAuthHandlerProtocolVersion)
	// Every SDK server replies with the provider constant, auth handlers
	// included, so that is what "current" means for both kinds.
	assert.Equal(t, int32(3), newestProtocolVersion)
	assert.GreaterOrEqual(t, newestProtocolVersion, PluginProtocolVersion)
	assert.GreaterOrEqual(t, newestProtocolVersion, AuthHandlerPluginProtocolVersion)
	assert.LessOrEqual(t, MinProviderProtocolVersion, newestProtocolVersion)
	assert.LessOrEqual(t, MinAuthHandlerProtocolVersion, newestProtocolVersion)
}

func TestProtocolVersionError_Error(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err  ProtocolVersionError
		want []string
	}{
		"names the plugin, both versions and the fix": {
			err: ProtocolVersionError{Plugin: "echo", Path: "/plugins/echo", Kind: solution.PluginKindProvider, Reported: 1, Min: 2, Newest: 3},
			want: []string{
				`protocol version 1 reported by plugin "echo" (/plugins/echo) is not supported`,
				"provider plugins must report version 2 or later",
				"this application implements version 3",
				"upgrade the plugin by rebuilding it with a newer scafctl-plugin-sdk",
			},
		},
		"auth handler": {
			err:  ProtocolVersionError{Plugin: "entra", Path: "/p/entra", Kind: solution.PluginKindAuthHandler, Reported: 1, Min: 2, Newest: 3},
			want: []string{`plugin "entra" (/p/entra)`, "auth handler plugins must report version 2 or later"},
		},
		"name only": {
			err:  ProtocolVersionError{Plugin: "echo", Kind: solution.PluginKindProvider, Reported: 1, Min: 2, Newest: 3},
			want: []string{`reported by plugin "echo" is not supported`},
		},
		"path only": {
			err:  ProtocolVersionError{Path: "/p/echo", Kind: solution.PluginKindProvider, Reported: 1, Min: 2, Newest: 3},
			want: []string{"reported by plugin (/p/echo) is not supported"},
		},
		"unknown plugin": {
			err:  ProtocolVersionError{Kind: solution.PluginKindProvider, Reported: -4, Min: 2, Newest: 3},
			want: []string{"protocol version -4 reported by the plugin is not supported"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, fragment := range tt.want {
				assert.Contains(t, tt.err.Error(), fragment)
			}
		})
	}
}

func TestHandshakeVersionError_Error(t *testing.T) {
	t.Parallel()

	err := &HandshakeVersionError{Plugin: "echo", Path: "/plugins/echo", Kind: solution.PluginKindProvider, Reported: 99, Expected: 1}
	msg := err.Error()
	assert.Contains(t, msg, `handshake version 99 announced by plugin "echo" (/plugins/echo)`)
	assert.Contains(t, msg, "does not match the version 1 this application requires of provider plugins")
	assert.Contains(t, msg, "rebuild the plugin with a scafctl-plugin-sdk release that matches this application")

	auth := &HandshakeVersionError{Plugin: "entra", Kind: solution.PluginKindAuthHandler, Reported: 1, Expected: 2}
	assert.Contains(t, auth.Error(), "requires of auth handler plugins")
}

// The error explainer matches the text of these errors, so a change to either
// the wording or the pattern must be made to both.
func TestProtocolErrors_AreExplainedByTheErrorExplainer(t *testing.T) {
	t.Parallel()

	t.Run("a protocol version rejection", func(t *testing.T) {
		t.Parallel()
		err := fmt.Errorf("registering fetched plugins: %w", isolatedPeer("echo", "/plugins/echo").verifyProtocol(context.Background(), solution.PluginKindProvider, 1))

		exp := errexplain.Explain(err.Error())

		assert.Equal(t, "plugin_protocol", exp.Category)
		assert.Contains(t, exp.Summary, `Plugin "echo" (/plugins/echo) reports protocol version 1`)
		assert.Contains(t, exp.RootCause, "must report protocol version 2 or later")
		assert.Contains(t, exp.RootCause, "implements version 3")
	})

	t.Run("an auth handler rejection", func(t *testing.T) {
		t.Parallel()
		err := isolatedPeer("entra", "/plugins/entra").verifyProtocol(context.Background(), solution.PluginKindAuthHandler, 1)

		exp := errexplain.Explain(err.Error())

		assert.Equal(t, "plugin_protocol", exp.Category)
		assert.Contains(t, exp.RootCause, "Auth handler plugins must report protocol version 2")
	})

	t.Run("a handshake version mismatch", func(t *testing.T) {
		t.Parallel()
		err := connectError("/plugins/echo", pluginConfig{handshake: HandshakeConfig, pluginName: PluginName},
			errors.New("incompatible API version with plugin. Plugin version: 99, Client versions: [1]"))

		exp := errexplain.Explain(fmt.Errorf("loading plugin echo from /plugins/echo: %w", err).Error())

		assert.Equal(t, "plugin_handshake", exp.Category)
		assert.Contains(t, exp.Summary, `Plugin "echo" (/plugins/echo) speaks handshake version 99`)
		assert.Contains(t, exp.Summary, "requires version 1 of provider plugins")
	})

	t.Run("a plugin whose path has parentheses", func(t *testing.T) {
		t.Parallel()
		err := isolatedPeer("echo", "/Applications/My Tools (x86)/echo").verifyProtocol(context.Background(), solution.PluginKindProvider, 1)

		exp := errexplain.Explain(err.Error())

		assert.Equal(t, "plugin_protocol", exp.Category)
		assert.Contains(t, exp.Summary, "/Applications/My Tools (x86)/echo")
	})
}

func TestPluginKindOf(t *testing.T) {
	t.Parallel()

	assert.Equal(t, solution.PluginKindProvider, pluginKindOf(PluginName))
	assert.Equal(t, solution.PluginKindAuthHandler, pluginKindOf(AuthHandlerPluginName))
	assert.Equal(t, solution.PluginKindProvider, pluginKindOf("anything-else"))
}

func TestPluginPeer_VerifyProtocol_Rejection(t *testing.T) {
	t.Parallel()

	peer := isolatedPeer("echo", "/plugins/echo")
	err := peer.verifyProtocol(context.Background(), solution.PluginKindProvider, 1)
	require.Error(t, err)

	var perr *ProtocolVersionError
	require.ErrorAs(t, err, &perr)
	assert.Equal(t, "echo", perr.Plugin)
	assert.Equal(t, "/plugins/echo", perr.Path)
	assert.Equal(t, int32(1), perr.Reported)
	assert.Equal(t, int32(2), perr.Min)
	assert.Equal(t, int32(3), perr.Newest)

	stage, ok := ErrorStage(err)
	require.True(t, ok, "a rejection reads as a handshake failure")
	assert.Equal(t, StageHandshake, stage)
	assert.True(t, isProtocolRejection(err))
	assert.True(t, isProtocolRejection(fmt.Errorf("wrapped: %w", err)))
	assert.False(t, isProtocolRejection(errors.New("unrelated")))
	assert.False(t, isProtocolRejection(nil))
}

func TestPluginPeer_VerifyProtocol_Accepted(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		kind     solution.PluginKind
		reported int32
	}{
		"provider at the minimum":     {solution.PluginKindProvider, 2},
		"provider current":            {solution.PluginKindProvider, 3},
		"auth handler at the minimum": {solution.PluginKindAuthHandler, 2},
		"auth handler current":        {solution.PluginKindAuthHandler, 3},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out observedOutput
			ctx := out.context(true, false, 2)

			require.NoError(t, isolatedPeer("p", "/p").verifyProtocol(ctx, tt.kind, tt.reported))

			assert.Empty(t, out.stderr.String(), "a supported plugin is not warned about")
			assert.Empty(t, out.logged(), "and nothing is logged about it")
		})
	}
}

func TestPluginPeer_VerifyProtocol_NewerIsAcceptedAndNotedAtDebugLevel(t *testing.T) {
	t.Parallel()

	for _, reported := range []int32{4, 99} {
		t.Run(fmt.Sprintf("reports %d", reported), func(t *testing.T) {
			t.Parallel()
			var out observedOutput
			ctx := out.context(true, false, 1)

			require.NoError(t, isolatedPeer("echo", "/plugins/echo").verifyProtocol(ctx, solution.PluginKindProvider, reported))

			assert.Empty(t, out.stderr.String(), "a newer plugin is not a user-visible event")
			logged := out.logged()
			assert.Contains(t, logged, "newer protocol version")
			assert.Contains(t, logged, fmt.Sprintf(`"reported"=%d`, reported))
			assert.Contains(t, logged, `"newest"=3`)
		})
	}

	t.Run("not logged below debug level", func(t *testing.T) {
		t.Parallel()
		var out observedOutput
		ctx := out.context(true, false, 0)
		require.NoError(t, isolatedPeer("echo", "/plugins/echo").verifyProtocol(ctx, solution.PluginKindProvider, 4))
		assert.Empty(t, out.logged())
		assert.Empty(t, out.stderr.String())
	})
}

func TestPluginPeer_VerifyProtocol_UnversionedWarnsOncePerPlugin(t *testing.T) {
	t.Parallel()

	t.Run("one warning however often the plugin is configured", func(t *testing.T) {
		t.Parallel()
		var out observedOutput
		ctx := out.context(true, false, 0)
		peer := isolatedPeer("old", "/plugins/old")

		for range 5 {
			require.NoError(t, peer.verifyProtocol(ctx, solution.PluginKindProvider, 0))
		}

		warning := out.stderr.String()
		assert.Equal(t, 1, strings.Count(warning, "predates plugin protocol versioning"), "got: %q", warning)
		assert.Contains(t, warning, `plugin "old" (/plugins/old)`)
		assert.Contains(t, warning, "did not report a protocol version")
		assert.Contains(t, warning, "a future major release will reject it")
		assert.Contains(t, warning, "rebuild it with a newer scafctl-plugin-sdk")
	})

	t.Run("each plugin is warned about once", func(t *testing.T) {
		t.Parallel()
		var out observedOutput
		ctx := out.context(true, false, 0)
		set := &onceSet{}
		first := pluginPeer{name: "one", path: "/plugins/one", warned: set}
		second := pluginPeer{name: "two", path: "/plugins/two", warned: set}

		require.NoError(t, first.verifyProtocol(ctx, solution.PluginKindProvider, 0))
		require.NoError(t, second.verifyProtocol(ctx, solution.PluginKindProvider, 0))
		require.NoError(t, first.verifyProtocol(ctx, solution.PluginKindProvider, 0))
		require.NoError(t, second.verifyProtocol(ctx, solution.PluginKindProvider, 0))

		warning := out.stderr.String()
		assert.Equal(t, 2, strings.Count(warning, "predates plugin protocol versioning"), "got: %q", warning)
		assert.Contains(t, warning, "/plugins/one")
		assert.Contains(t, warning, "/plugins/two")
	})

	t.Run("a plugin that is both kinds is warned about once for each", func(t *testing.T) {
		t.Parallel()
		var out observedOutput
		ctx := out.context(true, false, 0)
		peer := isolatedPeer("both", "/plugins/both")

		require.NoError(t, peer.verifyProtocol(ctx, solution.PluginKindProvider, 0))
		require.NoError(t, peer.verifyProtocol(ctx, solution.PluginKindAuthHandler, 0))

		assert.Equal(t, 2, strings.Count(out.stderr.String(), "predates plugin protocol versioning"))
	})

	t.Run("concurrent configures still warn once", func(t *testing.T) {
		t.Parallel()
		var out observedOutput
		ctx := out.context(true, false, 0)
		peer := isolatedPeer("old", "/plugins/old")

		var wg sync.WaitGroup
		for range 32 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = peer.verifyProtocol(ctx, solution.PluginKindProvider, 0)
			}()
		}
		wg.Wait()

		assert.Equal(t, 1, strings.Count(out.stderr.String(), "predates plugin protocol versioning"))
	})

	t.Run("the process-wide set is used unless a peer brings its own", func(t *testing.T) {
		t.Parallel()
		peer := pluginPeer{name: "old", path: filepath.Join(t.TempDir(), "old")}
		assert.Same(t, &processWarnings, peer.warnings())
		assert.NotSame(t, &processWarnings, isolatedPeer("x", "/x").warnings())

		var out observedOutput
		ctx := out.context(true, false, 0)
		require.NoError(t, peer.verifyProtocol(ctx, solution.PluginKindProvider, 0))
		require.NoError(t, peer.verifyProtocol(ctx, solution.PluginKindProvider, 0))
		assert.Equal(t, 1, strings.Count(out.stderr.String(), "predates plugin protocol versioning"))
	})
}

func TestPluginPeer_VerifyProtocol_WarningRouting(t *testing.T) {
	t.Parallel()

	t.Run("with a writer: stderr, and the log only at debug level", func(t *testing.T) {
		t.Parallel()
		var out observedOutput
		ctx := out.context(true, false, 0)
		require.NoError(t, isolatedPeer("old", "/p/old").verifyProtocol(ctx, solution.PluginKindProvider, 0))
		assert.Contains(t, out.stderr.String(), "predates plugin protocol versioning")
		assert.Empty(t, out.logged(), "the same warning is not printed twice at the default log level")

		var verbose observedOutput
		ctx = verbose.context(true, false, 1)
		require.NoError(t, isolatedPeer("old", "/p/old").verifyProtocol(ctx, solution.PluginKindProvider, 0))
		assert.Contains(t, verbose.logged(), "WARNING: ")
		assert.Contains(t, verbose.logged(), "predates plugin protocol versioning")
	})

	t.Run("without a writer: the log at the default level", func(t *testing.T) {
		t.Parallel()
		var out observedOutput
		ctx := out.context(false, false, 0)
		require.NoError(t, isolatedPeer("old", "/p/old").verifyProtocol(ctx, solution.PluginKindProvider, 0))
		assert.Empty(t, out.stderr.String())
		assert.Contains(t, out.logged(), "WARNING: ")
		assert.Contains(t, out.logged(), "predates plugin protocol versioning")
		assert.Contains(t, out.logged(), `"plugin"="old"`)
	})

	t.Run("quiet: nothing on stderr", func(t *testing.T) {
		t.Parallel()
		var out observedOutput
		ctx := out.context(true, true, 0)
		require.NoError(t, isolatedPeer("old", "/p/old").verifyProtocol(ctx, solution.PluginKindProvider, 0))
		assert.Empty(t, out.stderr.String())
	})

	t.Run("a bare context does not panic", func(t *testing.T) {
		t.Parallel()
		assert.NotPanics(t, func() {
			_ = isolatedPeer("old", "/p/old").verifyProtocol(context.Background(), solution.PluginKindProvider, 0)
		})
	})
}

// TestGRPCClient_ConfigureProvider_ProtocolContract drives the provider
// Configure path with every answer a plugin can give.
func TestGRPCClient_ConfigureProvider_ProtocolContract(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		resp        *proto.ConfigureProviderResponse
		rpcErr      error
		wantErr     string // substring of the error; empty means success
		wantReject  bool
		wantWarning bool
	}{
		"reports the current version":        {resp: &proto.ConfigureProviderResponse{ProtocolVersion: 3}},
		"reports the oldest supported":       {resp: &proto.ConfigureProviderResponse{ProtocolVersion: 2}},
		"reports a newer version":            {resp: &proto.ConfigureProviderResponse{ProtocolVersion: 4}},
		"reports a much newer version":       {resp: &proto.ConfigureProviderResponse{ProtocolVersion: 99}},
		"reports version 1":                  {resp: &proto.ConfigureProviderResponse{ProtocolVersion: 1}, wantErr: "protocol version 1", wantReject: true},
		"reports a negative version":         {resp: &proto.ConfigureProviderResponse{ProtocolVersion: -7}, wantErr: "protocol version -7", wantReject: true},
		"reports no version":                 {resp: &proto.ConfigureProviderResponse{}, wantWarning: true},
		"does not implement configure":       {rpcErr: status.Error(codes.Unimplemented, "nope"), wantWarning: true},
		"fails to configure, no version":     {resp: &proto.ConfigureProviderResponse{Error: "bad settings"}, wantErr: "configure provider failed: bad settings"},
		"fails to configure, version 3":      {resp: &proto.ConfigureProviderResponse{Error: "bad settings", ProtocolVersion: 3}, wantErr: "configure provider failed: bad settings"},
		"fails to configure and is old":      {resp: &proto.ConfigureProviderResponse{Error: "bad settings", ProtocolVersion: 1}, wantErr: "protocol version 1", wantReject: true},
		"transport failure is not a verdict": {rpcErr: status.Error(codes.Internal, "boom"), wantErr: "boom"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mock := &mockPluginServiceClient{configureProviderResp: tt.resp, configureProviderErr: tt.rpcErr}
			client := &GRPCClient{client: mock, peer: isolatedPeer("echo", "/plugins/echo")}
			var out observedOutput

			err := client.ConfigureProvider(out.context(true, false, 0), "echo", ProviderConfig{})

			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			}
			assert.Equal(t, tt.wantReject, isProtocolRejection(err))
			if tt.wantReject {
				stage, ok := ErrorStage(err)
				require.True(t, ok)
				assert.Equal(t, StageHandshake, stage)
				assert.Contains(t, err.Error(), `plugin "echo" (/plugins/echo)`)
			}
			assert.Equal(t, tt.wantWarning, strings.Contains(out.stderr.String(), "predates plugin protocol versioning"),
				"stderr: %q", out.stderr.String())
		})
	}
}

func TestGRPCClient_ConfigureProvider_SendsTheProviderVersion(t *testing.T) {
	t.Parallel()

	mock := &mockPluginServiceClient{configureProviderResp: &proto.ConfigureProviderResponse{ProtocolVersion: 3}}
	client := &GRPCClient{client: mock}
	require.NoError(t, client.ConfigureProvider(context.Background(), "echo", ProviderConfig{}))
	require.NotNil(t, mock.lastConfigureReq)
	assert.Equal(t, int32(3), mock.lastConfigureReq.ProtocolVersion)
	assert.Equal(t, PluginProtocolVersion, mock.lastConfigureReq.ProtocolVersion)
}

// TestAuthHandlerGRPCClient_ConfigureAuthHandler_ProtocolContract drives the
// auth handler Configure path with every answer a plugin can give.
func TestAuthHandlerGRPCClient_ConfigureAuthHandler_ProtocolContract(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		resp        *proto.ConfigureAuthHandlerResponse
		rpcErr      error
		wantErr     string
		wantReject  bool
		wantWarning bool
	}{
		"reports the auth version":           {resp: &proto.ConfigureAuthHandlerResponse{ProtocolVersion: 2}},
		"reports what the SDK reports":       {resp: &proto.ConfigureAuthHandlerResponse{ProtocolVersion: 3}},
		"reports a newer version":            {resp: &proto.ConfigureAuthHandlerResponse{ProtocolVersion: 4}},
		"reports version 1":                  {resp: &proto.ConfigureAuthHandlerResponse{ProtocolVersion: 1}, wantErr: "protocol version 1", wantReject: true},
		"reports no version":                 {resp: &proto.ConfigureAuthHandlerResponse{}, wantWarning: true},
		"does not implement configure":       {rpcErr: status.Error(codes.Unimplemented, "nope"), wantWarning: true},
		"fails to configure, no version":     {resp: &proto.ConfigureAuthHandlerResponse{Error: "rejected"}, wantErr: "configure auth handler failed: rejected"},
		"fails to configure and is old":      {resp: &proto.ConfigureAuthHandlerResponse{Error: "rejected", ProtocolVersion: 1}, wantErr: "protocol version 1", wantReject: true},
		"transport failure is not a verdict": {rpcErr: status.Error(codes.Internal, "boom"), wantErr: "boom"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mock := &mockAuthHandlerServiceClient{configureAuthHandlerResp: tt.resp, configureAuthHandlerErr: tt.rpcErr}
			client := &AuthHandlerGRPCClient{client: mock, peer: isolatedPeer("entra", "/plugins/entra")}
			var out observedOutput

			err := client.ConfigureAuthHandler(out.context(true, false, 0), "entra", ProviderConfig{})

			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			}
			assert.Equal(t, tt.wantReject, isProtocolRejection(err))
			if tt.wantReject {
				var perr *ProtocolVersionError
				require.ErrorAs(t, err, &perr)
				assert.Equal(t, solution.PluginKindAuthHandler, perr.Kind, "an auth handler is held to the auth contract")
				assert.Equal(t, int32(2), perr.Min)
				stage, ok := ErrorStage(err)
				require.True(t, ok)
				assert.Equal(t, StageHandshake, stage)
			}
			assert.Equal(t, tt.wantWarning, strings.Contains(out.stderr.String(), "predates plugin protocol versioning"),
				"stderr: %q", out.stderr.String())
		})
	}
}

func TestAuthHandlerGRPCClient_ConfigureAuthHandler_SendsTheAuthVersion(t *testing.T) {
	t.Parallel()

	mock := &mockAuthHandlerServiceClient{configureAuthHandlerResp: &proto.ConfigureAuthHandlerResponse{ProtocolVersion: 3}}
	client := &AuthHandlerGRPCClient{client: mock}
	require.NoError(t, client.ConfigureAuthHandler(context.Background(), "entra", ProviderConfig{}))

	require.NotNil(t, mock.lastConfigureReq)
	assert.Equal(t, int32(2), mock.lastConfigureReq.ProtocolVersion, "the host sends the auth handler version, not the provider one")
	assert.Equal(t, AuthHandlerPluginProtocolVersion, mock.lastConfigureReq.ProtocolVersion)
	assert.NotEqual(t, PluginProtocolVersion, mock.lastConfigureReq.ProtocolVersion)
}

func TestConnectError(t *testing.T) {
	t.Parallel()

	providerCfg := pluginConfig{handshake: HandshakeConfig, pluginName: PluginName}
	authCfg := pluginConfig{handshake: AuthHandlerHandshakeConfig, pluginName: AuthHandlerPluginName}
	mismatch := func(version, versions string) error {
		return fmt.Errorf("incompatible API version with plugin. Plugin version: %s, Client versions: %s", version, versions)
	}

	t.Run("a provider handshake mismatch names both sides", func(t *testing.T) {
		t.Parallel()
		err := connectError("/plugins/echo", providerCfg, mismatch("99", "[1]"))

		var herr *HandshakeVersionError
		require.ErrorAs(t, err, &herr)
		assert.Equal(t, "echo", herr.Plugin)
		assert.Equal(t, "/plugins/echo", herr.Path)
		assert.Equal(t, solution.PluginKindProvider, herr.Kind)
		assert.Equal(t, uint(99), herr.Reported)
		assert.Equal(t, uint(1), herr.Expected)
		stage, ok := ErrorStage(err)
		require.True(t, ok)
		assert.Equal(t, StageHandshake, stage, "a handshake mismatch is not a spawn failure")
	})

	t.Run("an auth handler handshake mismatch is held to the auth handshake", func(t *testing.T) {
		t.Parallel()
		err := connectError("/plugins/entra", authCfg, mismatch("1", "[2]"))

		var herr *HandshakeVersionError
		require.ErrorAs(t, err, &herr)
		assert.Equal(t, solution.PluginKindAuthHandler, herr.Kind)
		assert.Equal(t, uint(1), herr.Reported)
		assert.Equal(t, uint(2), herr.Expected)
		assert.Contains(t, err.Error(), `handshake version 1 announced by plugin "entra" (/plugins/entra) does not match the version 2 this application requires of auth handler plugins`)
	})

	t.Run("anything else keeps its generic wording and is classified by the caller", func(t *testing.T) {
		t.Parallel()
		cause := errors.New("plugin exited before we could connect")
		err := connectError("/plugins/echo", providerCfg, cause)

		require.ErrorIs(t, err, cause)
		assert.Contains(t, err.Error(), "failed to connect to plugin")
		var herr *HandshakeVersionError
		assert.False(t, errors.As(err, &herr))
		_, tagged := ErrorStage(err)
		assert.False(t, tagged)
	})

	t.Run("an unparseable version is not claimed as a mismatch", func(t *testing.T) {
		t.Parallel()
		err := connectError("/plugins/echo", providerCfg, mismatch("99999999999999999999999999", "[1]"))
		var herr *HandshakeVersionError
		assert.False(t, errors.As(err, &herr))
		assert.Contains(t, err.Error(), "failed to connect to plugin")
	})
}

func TestDiscoverExecutables_WarnsAboutWhatItSkips(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"good", "broken", "incompatible", "old"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o700)) //nolint:gosec // test fixture files
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "not-executable"), []byte("x"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "subdir"), 0o700))

	rejection := withStage(StageHandshake, &ProtocolVersionError{
		Plugin: "old", Path: filepath.Join(dir, "old"), Kind: solution.PluginKindProvider, Reported: 1, Min: 2, Newest: 3,
	})
	handshake := withStage(StageHandshake, &HandshakeVersionError{
		Plugin: "incompatible", Path: filepath.Join(dir, "incompatible"), Kind: solution.PluginKindProvider, Reported: 99, Expected: 1,
	})
	var started []string
	newClient := func(path string) (string, error) {
		switch filepath.Base(path) {
		case "broken":
			return "", fmt.Errorf("failed to connect to plugin: %w", errors.New("plugin exited before we could connect"))
		case "incompatible":
			return "", handshake
		case "old":
			return "", rejection
		}
		started = append(started, filepath.Base(path))
		return path, nil
	}

	var out observedOutput
	found, err := discoverExecutables(out.context(true, false, 0), []string{dir, filepath.Join(dir, "missing")}, newClient)
	require.NoError(t, err, "a plugin that cannot be loaded never fails discovery")

	assert.Equal(t, []string{"good"}, started)
	assert.Equal(t, []string{filepath.Join(dir, "good")}, found, "only the loadable plugin loads")

	warnings := out.stderr.String()
	assert.Contains(t, warnings, "skipping plugin "+filepath.Join(dir, "broken")+": failed to connect to plugin: plugin exited before we could connect")
	assert.Contains(t, warnings, "plugin skipped: handshake version 99 announced by plugin \"incompatible\"")
	assert.Contains(t, warnings, "plugin skipped: protocol version 1 reported by plugin \"old\"")
	assert.Equal(t, 3, strings.Count(warnings, "\n"), "one warning per skipped plugin, none for non-executable files or directories: %q", warnings)
	assert.NotContains(t, warnings, "not-executable")
	assert.NotContains(t, warnings, "subdir")
}

func TestWarnSkippedPlugin_UnwrapsAVersionErrorFromTheCallThatFoundIt(t *testing.T) {
	t.Parallel()

	rejection := withStage(StageHandshake, &ProtocolVersionError{
		Plugin: "old", Path: "/plugins/old", Kind: solution.PluginKindProvider, Reported: 1, Min: 2, Newest: 3,
	})
	var out observedOutput

	warnSkippedPlugin(out.context(true, false, 0), "/plugins/old", fmt.Errorf("old-provider: configure: %w", rejection))

	warning := out.stderr.String()
	assert.Contains(t, warning, "plugin skipped: protocol version 1 reported by plugin \"old\" (/plugins/old)")
	assert.NotContains(t, warning, "old-provider: configure:")
}

func BenchmarkCheckProtocolVersion(b *testing.B) {
	reported := []int32{0, 1, 2, PluginProtocolVersion, PluginProtocolVersion + 1}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, version := range reported {
			_, _ = checkProtocolVersion(solution.PluginKindProvider, version)
		}
	}
}

func BenchmarkPluginPeer_VerifyProtocol_Accepted(b *testing.B) {
	peer := isolatedPeer("bench", "/plugins/bench")
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := peer.verifyProtocol(ctx, solution.PluginKindProvider, PluginProtocolVersion); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkConnectError_HandshakeMismatch(b *testing.B) {
	cfg := pluginConfig{handshake: HandshakeConfig, pluginName: PluginName}
	cause := errors.New("incompatible API version with plugin. Plugin version: 99, Client versions: [1]")

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = connectError("/plugins/bench", cfg, cause)
	}
}
