// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitForServerReady polls until a TCP connection succeeds on addr or the
// test deadline expires.
func waitForServerReady(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var d net.Dialer
		d.Timeout = 50 * time.Millisecond
		conn, err := d.DialContext(t.Context(), "tcp", addr)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server did not start listening on %s within timeout", addr)
}

func registerSentinelTool(srv *Server, calls *atomic.Int32) {
	srv.MCPServer().AddTool(
		mcp.NewTool("security_probe", mcp.WithDescription("test probe tool")),
		func(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			calls.Add(1)
			return mcp.NewToolResultText("probe-ok"), nil
		},
	)
}

func toolCallJSONRPCBody(t *testing.T) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "security_probe",
			"arguments": map[string]any{},
			"_meta": map[string]any{
				mcp.MetaKeyProtocolVersion:    mcp.ProtocolVersion20260728,
				mcp.MetaKeyClientInfo:         map[string]any{"name": "security-test", "version": "1.0.0"},
				mcp.MetaKeyClientCapabilities: map[string]any{},
			},
		},
	})
	require.NoError(t, err)
	return body
}

func setStatelessMCPHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set(mcp.HeaderProtocolVersion, mcp.ProtocolVersion20260728)
	req.Header.Set(mcp.HeaderMethod, string(mcp.MethodToolsCall))
	req.Header.Set(mcp.HeaderName, "security_probe")
}

func startLoopbackHTTPServer(t *testing.T, opts ...ServerOption) (baseURL string, calls *atomic.Int32) {
	t.Helper()
	// Derive from context.Background() so LIFO t.Cleanup closes client
	// connections before canceling the server (t.Context() cancels before
	// t.Cleanup runs).
	ctx, cancel := context.WithCancel(context.Background())
	allOpts := append([]ServerOption{
		WithServerLogger(logr.Discard()),
		WithServerRegistry(provider.NewRegistry()),
		WithServerContext(ctx),
	}, opts...)
	srv, err := NewServer(allOpts...)
	require.NoError(t, err)

	calls = &atomic.Int32{}
	registerSentinelTool(srv, calls)

	addr := reserveFreeLoopbackAddr(t)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ServeHTTP(addr)
	}()

	t.Cleanup(func() {
		cancel()
		select {
		case <-errCh:
		case <-time.After(10 * time.Second):
			t.Errorf("ServeHTTP did not shut down cleanly")
		}
		srv.Close()
	})

	waitForServerReady(t, addr)
	return "http://" + addr, calls
}

func startLoopbackSSEServer(t *testing.T, opts ...ServerOption) (baseURL string, calls *atomic.Int32) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	allOpts := append([]ServerOption{
		WithServerLogger(logr.Discard()),
		WithServerRegistry(provider.NewRegistry()),
		WithServerContext(ctx),
	}, opts...)
	srv, err := NewServer(allOpts...)
	require.NoError(t, err)

	calls = &atomic.Int32{}
	registerSentinelTool(srv, calls)

	addr := reserveFreeLoopbackAddr(t)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ServeSSE(addr)
	}()

	t.Cleanup(func() {
		cancel()
		select {
		case <-errCh:
		case <-time.After(10 * time.Second):
			t.Errorf("ServeSSE did not shut down cleanly")
		}
		srv.Close()
	})

	waitForServerReady(t, addr)
	return "http://" + addr, calls
}

// openSSEEndpoint connects to GET /sse, returns the initial endpoint path (for
// example "/message?sessionId=..."), HTTP status code, and a clone of the
// response headers. The stream stays open until test cleanup when status is 200.
func openSSEEndpoint(t *testing.T, baseURL string, headers map[string]string) (endpoint string, statusCode int, respHeaders http.Header) {
	t.Helper()
	sseCtx, sseCancel := context.WithCancel(context.Background())
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	t.Cleanup(func() {
		sseCancel()
		client.CloseIdleConnections()
	})

	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, baseURL+"/sse", nil)
	require.NoError(t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	require.NoError(t, err)
	hdrCopy := resp.Header.Clone()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return "", resp.StatusCode, hdrCopy
	}
	t.Cleanup(func() {
		sseCancel()
		_ = resp.Body.Close()
	})

	reader := bufio.NewReader(resp.Body)
	var eventType, eventData string
	for {
		line, readErr := reader.ReadString('\n')
		require.NoError(t, readErr, "SSE stream should flush initial endpoint event")
		line = strings.TrimRight(line, "\r\n")
		if after, ok := strings.CutPrefix(line, "event:"); ok {
			eventType = strings.TrimSpace(after)
		} else if after, ok := strings.CutPrefix(line, "data:"); ok {
			eventData = strings.TrimSpace(after)
		} else if line == "" && eventData != "" {
			break
		}
	}
	require.Equal(t, "endpoint", eventType)
	require.NotEmpty(t, eventData)
	return eventData, resp.StatusCode, hdrCopy
}

func TestParseStrictOrigin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		raw           string
		wantOK        bool
		wantCanonical string
		wantHost      string
	}{
		{
			name:          "http localhost with port",
			raw:           "http://localhost:3000",
			wantOK:        true,
			wantCanonical: "http://localhost:3000",
			wantHost:      "localhost",
		},
		{
			name:          "https mixed case host normalized",
			raw:           "HTTPS://App.Example.COM:8443",
			wantOK:        true,
			wantCanonical: "https://app.example.com:8443",
			wantHost:      "app.example.com",
		},
		{
			name:          "https explicit default port 443 normalized",
			raw:           "https://app.example.com:443",
			wantOK:        true,
			wantCanonical: "https://app.example.com",
			wantHost:      "app.example.com",
		},
		{
			name:          "http explicit default port 80 normalized",
			raw:           "http://app.example.com:80",
			wantOK:        true,
			wantCanonical: "http://app.example.com",
			wantHost:      "app.example.com",
		},
		{
			name:          "ipv4 loopback",
			raw:           "http://127.0.0.1:8080",
			wantOK:        true,
			wantCanonical: "http://127.0.0.1:8080",
			wantHost:      "127.0.0.1",
		},
		{
			name:          "ipv6 loopback with port",
			raw:           "http://[::1]:3000",
			wantOK:        true,
			wantCanonical: "http://[::1]:3000",
			wantHost:      "::1",
		},
		{
			name:          "ipv6 loopback without port",
			raw:           "http://[::1]",
			wantOK:        true,
			wantCanonical: "http://[::1]",
			wantHost:      "::1",
		},
		{name: "opaque null lowercase", raw: "null", wantOK: false},
		{name: "opaque null uppercase", raw: "NULL", wantOK: false},
		{name: "opaque null mixed", raw: "Null", wantOK: false},
		{name: "empty", raw: "", wantOK: false},
		{name: "wildcard", raw: "*", wantOK: false},
		{name: "path present", raw: "http://localhost:3000/mcp", wantOK: false},
		{name: "trailing slash", raw: "http://localhost:3000/", wantOK: false},
		{name: "query present", raw: "http://localhost:3000?a=1", wantOK: false},
		{name: "empty query present", raw: "http://localhost:3000?", wantOK: false},
		{name: "fragment present", raw: "http://localhost:3000#frag", wantOK: false},
		{name: "userinfo present", raw: "http://user:pass@localhost:3000", wantOK: false},
		{name: "non-http scheme ftp", raw: "ftp://localhost:21", wantOK: false},
		{name: "javascript scheme", raw: "javascript:alert(1)", wantOK: false},
		{name: "file scheme", raw: "file://", wantOK: false},
		{name: "leading whitespace", raw: " http://localhost:3000", wantOK: false},
		{name: "trailing whitespace", raw: "http://localhost:3000 ", wantOK: false},
		{name: "invalid port zero", raw: "http://localhost:0", wantOK: false},
		{name: "invalid port leading zero", raw: "http://localhost:08080", wantOK: false},
		{name: "invalid port out of range", raw: "http://localhost:70000", wantOK: false},
		{name: "invalid port non-numeric", raw: "http://localhost:abc", wantOK: false},
		{name: "empty port", raw: "http://localhost:", wantOK: false},
		{name: "ipv6 zone rejected", raw: "http://[::1%25lo0]:3000", wantOK: false},
		{name: "triple slash rejected", raw: "http:///localhost:3000", wantOK: false},
		{name: "unbracketed ipv6 rejected", raw: "http://::1", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := parseStrictOrigin(tt.raw)
			assert.Equal(t, tt.wantOK, ok)
			if tt.wantOK {
				assert.Equal(t, tt.wantCanonical, got.canonical)
				assert.Equal(t, tt.wantHost, got.host)
			}
		})
	}
}

func TestIsLoopbackHostHeader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		host string
		want bool
	}{
		{name: "localhost", host: "localhost", want: true},
		{name: "localhost with port", host: "localhost:8080", want: true},
		{name: "uppercase localhost", host: "LOCALHOST:8080", want: true},
		{name: "127.0.0.1", host: "127.0.0.1", want: true},
		{name: "127.0.0.1 with port", host: "127.0.0.1:8080", want: true},
		{name: "ipv6 loopback", host: "[::1]", want: true},
		{name: "ipv6 loopback with port", host: "[::1]:8080", want: true},
		{name: "evil domain", host: "evil.com:8080", want: false},
		{name: "localhost prefix spoof", host: "localhost.evil.com:8080", want: false},
		{name: "localhost suffix spoof", host: "evil.localhost:8080", want: false},
		{name: "non-loopback ip", host: "192.0.2.1:8080", want: false},
		{name: "wildcard 0.0.0.0", host: "0.0.0.0:8080", want: false},
		{name: "userinfo spoof", host: "evil.com@127.0.0.1:8080", want: false},
		{name: "empty host", host: "", want: false},
		{name: "empty port", host: "127.0.0.1:", want: false},
		{name: "invalid port", host: "127.0.0.1:99999", want: false},
		{name: "unbracketed ipv6", host: "::1", want: false},
		{name: "ipv4-mapped ipv6 rejected", host: "[::ffff:127.0.0.1]:8080", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, isLoopbackHostHeader(tt.host))
		})
	}
}

func TestIsLoopbackListenAddr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		addr    string
		want    bool
		wantErr bool
	}{
		{name: "ipv4 loopback", addr: "127.0.0.1:8080", want: true},
		{name: "localhost", addr: "localhost:8080", want: true},
		{name: "ipv6 loopback", addr: "[::1]:8080", want: true},
		{name: "empty host", addr: ":8080", want: false},
		{name: "ipv4 wildcard", addr: "0.0.0.0:8080", want: false},
		{name: "ipv6 wildcard", addr: "[::]:8080", want: false},
		{name: "routable ip", addr: "192.0.2.1:8080", want: false},
		{name: "hostname", addr: "mcp.example.com:8080", want: false},
		{name: "missing port", addr: "127.0.0.1", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := isLoopbackListenAddr(tt.addr)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNewServer_WithAllowedOriginsValidation(t *testing.T) {
	t.Parallel()

	invalidOrigins := []string{"*", "null", "https://app.example.com/path", "http://user@localhost:3000", "ftp://example.com", ""}
	for _, raw := range invalidOrigins {
		t.Run("rejects_"+raw, func(t *testing.T) {
			t.Parallel()
			_, err := NewServer(
				WithServerLogger(logr.Discard()),
				WithAllowedOrigins([]string{raw}),
			)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid allowed origin")
		})
	}

	t.Run("accepts valid origins", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(
			WithServerLogger(logr.Discard()),
			WithAllowedOrigins([]string{"https://app.example.com", "http://localhost:3000"}),
		)
		require.NoError(t, err)
		defer srv.Close()
		assert.Contains(t, srv.allowedOrigins, "https://app.example.com")
		assert.Contains(t, srv.allowedOrigins, "http://localhost:3000")
	})
}

func TestServeHTTP_OriginAndHostSecurity(t *testing.T) {
	baseURL, calls := startLoopbackHTTPServer(t)
	body := toolCallJSONRPCBody(t)

	t.Run("cross-origin text/plain simple POST rejected with 403 and tool not invoked", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("Origin", "https://evil.com")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Equal(t, int32(0), calls.Load(), "tool must not execute on rejected cross-origin request")
	})

	t.Run("Origin null rejected with 403", func(t *testing.T) {
		for _, nullVal := range []string{"null", "NULL", "Null"} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp", bytes.NewReader(body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", nullVal)

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()

			assert.Equal(t, http.StatusForbidden, resp.StatusCode, "Origin: %s should be rejected", nullVal)
		}
		assert.Equal(t, int32(0), calls.Load())
	})

	t.Run("Host DNS-rebinding rejected with 403 on loopback", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp", bytes.NewReader(body))
		require.NoError(t, err)
		req.Host = "evil.com:8080"
		req.Header.Set("Content-Type", "application/json")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.Equal(t, int32(0), calls.Load())
	})

	t.Run("missing Origin allowed and tool invoked", func(t *testing.T) {
		before := calls.Load()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp", bytes.NewReader(body))
		require.NoError(t, err)
		setStatelessMCPHeaders(req)

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Equal(t, before+1, calls.Load())
	})

	t.Run("loopback Origin allowed on loopback bind without wildcard CORS", func(t *testing.T) {
		for _, origin := range []string{"http://localhost:3000", "http://127.0.0.1:9000", "http://[::1]:3000"} {
			before := calls.Load()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp", bytes.NewReader(body))
			require.NoError(t, err)
			setStatelessMCPHeaders(req)
			req.Header.Set("Origin", origin)

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode, "loopback origin %s should be allowed", origin)
			assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"), "should not emit wildcard CORS by default")
			assert.Equal(t, before+1, calls.Load())
		}
	})

	t.Run("non-endpoint path returns 404", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/", nil)
		require.NoError(t, err)

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	})
}

func TestServeSSE_OriginCORSFlusherAndHostSecurity(t *testing.T) {
	baseURL, calls := startLoopbackSSEServer(t)
	body := toolCallJSONRPCBody(t)

	// Open a legitimate SSE stream (missing Origin) and verify:
	// 1. Access-Control-Allow-Origin: * is NOT emitted.
	// 2. The initial endpoint event flushes immediately (http.Flusher preserved).
	endpoint, sseStatus, sseHeaders := openSSEEndpoint(t, baseURL, nil)
	assert.Equal(t, http.StatusOK, sseStatus)
	assert.Empty(t, sseHeaders.Get("Access-Control-Allow-Origin"), "ServeSSE must not emit Access-Control-Allow-Origin: * by default")

	messageURL := endpoint
	if strings.HasPrefix(endpoint, "/") {
		messageURL = baseURL + endpoint
	}

	t.Run("cross-origin GET /sse rejected with 403", func(t *testing.T) {
		_, status, hdr := openSSEEndpoint(t, baseURL, map[string]string{"Origin": "https://evil.com"})
		assert.Equal(t, http.StatusForbidden, status)
		assert.Empty(t, hdr.Get("Access-Control-Allow-Origin"))
	})

	t.Run("Origin null on GET /sse rejected with 403", func(t *testing.T) {
		_, status, _ := openSSEEndpoint(t, baseURL, map[string]string{"Origin": "null"})
		assert.Equal(t, http.StatusForbidden, status)
	})

	t.Run("cross-origin text/plain simple POST to /message rejected with 403 and tool not invoked", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, messageURL, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("Origin", "https://evil.com")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.Equal(t, int32(0), calls.Load(), "tool must not execute on rejected SSE message POST")
	})

	t.Run("Host DNS-rebinding rejected with 403 on loopback SSE", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/sse", nil)
		require.NoError(t, err)
		req.Host = "evil.com:8080"

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	})

	t.Run("loopback Origin allowed on GET /sse without wildcard CORS", func(t *testing.T) {
		ep, status, hdr := openSSEEndpoint(t, baseURL, map[string]string{"Origin": "http://localhost:3000"})
		assert.Equal(t, http.StatusOK, status)
		assert.NotEmpty(t, ep)
		assert.Empty(t, hdr.Get("Access-Control-Allow-Origin"))
	})

	t.Run("missing Origin POST /message invokes tool cleanly", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, messageURL, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusAccepted, resp.StatusCode)
		assert.Eventually(t, func() bool {
			return calls.Load() == 1
		}, 2*time.Second, 10*time.Millisecond)
	})
}

func TestServeSSE_ExplicitAllowedOriginsEmitsSpecificCORS(t *testing.T) {
	baseURL, _ := startLoopbackSSEServer(t, WithAllowedOrigins([]string{"https://app.example.com"}))

	t.Run("explicitly allowed origin receives matching ACAO header", func(t *testing.T) {
		ep, status, hdr := openSSEEndpoint(t, baseURL, map[string]string{"Origin": "https://app.example.com"})
		assert.Equal(t, http.StatusOK, status)
		assert.NotEmpty(t, ep)
		assert.Equal(t, "https://app.example.com", hdr.Get("Access-Control-Allow-Origin"))
		assert.Contains(t, hdr.Values("Vary"), "Origin")
	})

	t.Run("custom allowlist overrides default loopback origin allowance", func(t *testing.T) {
		_, status, hdr := openSSEEndpoint(t, baseURL, map[string]string{"Origin": "http://localhost:3000"})
		assert.Equal(t, http.StatusForbidden, status)
		assert.Empty(t, hdr.Get("Access-Control-Allow-Origin"))
	})
}

func TestServe_NonLoopbackBindGuard(t *testing.T) {
	t.Parallel()

	nonLoopbackAddrs := []string{
		"0.0.0.0:8080",
		":8080",
		"[::]:8080",
		"192.0.2.1:8080",
	}

	for _, addr := range nonLoopbackAddrs {
		t.Run("ServeHTTP_rejects_"+addr+"_without_auth", func(t *testing.T) {
			t.Parallel()
			srv, err := NewServer(WithServerLogger(logr.Discard()))
			require.NoError(t, err)
			defer srv.Close()

			err = srv.ServeHTTP(addr)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrNonLoopbackBindRequiresAuth)
		})

		t.Run("ServeSSE_rejects_"+addr+"_without_auth", func(t *testing.T) {
			t.Parallel()
			srv, err := NewServer(WithServerLogger(logr.Discard()))
			require.NoError(t, err)
			defer srv.Close()

			err = srv.ServeSSE(addr)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrNonLoopbackBindRequiresAuth)
		})
	}

	t.Run("whitespace-only token does not satisfy non-loopback guard", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(
			WithServerLogger(logr.Discard()),
			WithHTTPAuthToken("   \t\n  "),
		)
		require.NoError(t, err)
		defer srv.Close()

		assert.ErrorIs(t, srv.ServeHTTP("0.0.0.0:8080"), ErrNonLoopbackBindRequiresAuth)
		assert.ErrorIs(t, srv.ServeSSE(":8080"), ErrNonLoopbackBindRequiresAuth)
	})

	t.Run("nil middleware does not satisfy non-loopback guard", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(
			WithServerLogger(logr.Discard()),
			WithHTTPAuthMiddleware(nil),
		)
		require.NoError(t, err)
		defer srv.Close()

		assert.ErrorIs(t, srv.ServeHTTP("0.0.0.0:8080"), ErrNonLoopbackBindRequiresAuth)
	})

	t.Run("invalid listen address rejected before bind", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerLogger(logr.Discard()))
		require.NoError(t, err)
		defer srv.Close()

		assert.ErrorContains(t, srv.ServeHTTP("not-a-host-port"), "invalid listen address")
		assert.ErrorContains(t, srv.ServeSSE("not-a-host-port"), "invalid listen address")
	})
}

func reserveFreeAllInterfacesAddr(t *testing.T) (bindAddr, connectAddr string) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp4", "0.0.0.0:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(ln.Addr().String())
	require.NoError(t, err)
	require.NoError(t, ln.Close())
	return "0.0.0.0:" + port, "127.0.0.1:" + port
}

func TestServeHTTP_NonLoopbackWithBearerToken(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	srv, err := NewServer(
		WithServerLogger(logr.Discard()),
		WithServerRegistry(provider.NewRegistry()),
		WithServerContext(ctx),
		WithHTTPAuthToken("super-secret-token"),
	)
	require.NoError(t, err)

	calls := &atomic.Int32{}
	registerSentinelTool(srv, calls)

	bindAddr, connectAddr := reserveFreeAllInterfacesAddr(t)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ServeHTTP(bindAddr)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-errCh:
		case <-time.After(10 * time.Second):
			t.Errorf("ServeHTTP did not shut down cleanly")
		}
		srv.Close()
	})

	waitForServerReady(t, connectAddr)
	baseURL := "http://" + connectAddr
	body := toolCallJSONRPCBody(t)

	t.Run("missing Authorization returns 401 with WWW-Authenticate Bearer", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, "Bearer", resp.Header.Get("WWW-Authenticate"))
		assert.Equal(t, int32(0), calls.Load())
	})

	t.Run("wrong Bearer token returns 401", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer wrong-token")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, "Bearer", resp.Header.Get("WWW-Authenticate"))
		assert.Equal(t, int32(0), calls.Load())
	})

	t.Run("token in query param is never accepted", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp?token=super-secret-token&access_token=super-secret-token", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, int32(0), calls.Load())
	})

	t.Run("valid Bearer token returns 200 and invokes tool", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp", bytes.NewReader(body))
		require.NoError(t, err)
		setStatelessMCPHeaders(req)
		req.Header.Set("Authorization", "Bearer super-secret-token")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, int32(1), calls.Load())
	})

	t.Run("non-loopback bind rejects unconfigured browser Origin even if loopback", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/mcp", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer super-secret-token")
		req.Header.Set("Origin", "http://localhost:3000")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.Equal(t, int32(1), calls.Load())
	})
}

func TestServeSSE_NonLoopbackWithCustomAuthMiddleware(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	customAuth := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Custom-Auth") != "allow" {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}

	srv, err := NewServer(
		WithServerLogger(logr.Discard()),
		WithServerRegistry(provider.NewRegistry()),
		WithServerContext(ctx),
		WithHTTPAuthMiddleware(customAuth),
	)
	require.NoError(t, err)

	bindAddr, connectAddr := reserveFreeAllInterfacesAddr(t)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ServeSSE(bindAddr)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-errCh:
		case <-time.After(10 * time.Second):
			t.Errorf("ServeSSE did not shut down cleanly")
		}
		srv.Close()
	})

	waitForServerReady(t, connectAddr)
	baseURL := "http://" + connectAddr

	_, deniedStatus, _ := openSSEEndpoint(t, baseURL, nil)
	assert.Equal(t, http.StatusUnauthorized, deniedStatus)

	ep, allowedStatus, allowedHeaders := openSSEEndpoint(t, baseURL, map[string]string{"X-Custom-Auth": "allow"})
	assert.Equal(t, http.StatusOK, allowedStatus)
	assert.NotEmpty(t, ep)
	assert.Empty(t, allowedHeaders.Get("Access-Control-Allow-Origin"))
}

func TestHandler_EnforcesOriginAuthAndPreflight(t *testing.T) {
	srv, err := NewServer(
		WithServerLogger(logr.Discard()),
		WithServerRegistry(provider.NewRegistry()),
		WithHTTPAuthToken("handler-token"),
		WithAllowedOrigins([]string{"https://app.example.com"}),
	)
	require.NoError(t, err)
	defer srv.Close()

	calls := &atomic.Int32{}
	registerSentinelTool(srv, calls)

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	body := toolCallJSONRPCBody(t)

	t.Run("rejects disallowed Origin with 403 before auth", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("Origin", "https://evil.com")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.Equal(t, int32(0), calls.Load())
	})

	t.Run("rejects multiple Origin headers with 403", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8080/mcp", bytes.NewReader(body))
		req.Header.Add("Origin", "https://app.example.com")
		req.Header.Add("Origin", "https://evil.com")
		req.Header.Set("Authorization", "Bearer handler-token")

		srv.Handler().ServeHTTP(rec, req)
		assert.Equal(t, http.StatusForbidden, rec.Code)
	})

	t.Run("rejects multiple Authorization headers with 401", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8080/mcp", bytes.NewReader(body))
		req.Header.Add("Authorization", "Bearer handler-token")
		req.Header.Add("Authorization", "Bearer other-token")

		srv.Handler().ServeHTTP(rec, req)
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Equal(t, "Bearer", rec.Header().Get("WWW-Authenticate"))
	})

	t.Run("rejects Host DNS-rebinding on loopback httptest server", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL, bytes.NewReader(body))
		require.NoError(t, err)
		req.Host = "evil.com:8080"
		req.Header.Set("Authorization", "Bearer handler-token")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	})

	t.Run("allows CORS preflight for explicitly allowed origin without auth", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodOptions, ts.URL, nil)
		require.NoError(t, err)
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Access-Control-Request-Method", http.MethodPost)

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		assert.Equal(t, "https://app.example.com", resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Headers"), "Authorization")
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Headers"), "Mcp-Protocol-Version")
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Headers"), "Mcp-Method")
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Headers"), "Mcp-Name")
		assert.Contains(t, resp.Header.Get("Access-Control-Allow-Methods"), "POST")
	})

	t.Run("requires Bearer token on actual request from allowed origin", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://app.example.com")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		assert.Equal(t, "Bearer", resp.Header.Get("WWW-Authenticate"))
		assert.Equal(t, "https://app.example.com", resp.Header.Get("Access-Control-Allow-Origin"))
	})

	t.Run("succeeds with allowed origin and valid Bearer token", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL, bytes.NewReader(body))
		require.NoError(t, err)
		setStatelessMCPHeaders(req)
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Authorization", "Bearer handler-token")

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "https://app.example.com", resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Equal(t, int32(1), calls.Load())
	})
}

func TestSecuredHTTPHandler_AuthAndContextEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("nil-returning custom auth middleware fails closed with 500", func(t *testing.T) {
		t.Parallel()
		var nextCalled atomic.Bool
		srv, err := NewServer(
			WithServerLogger(logr.Discard()),
			WithHTTPAuthMiddleware(func(_ http.Handler) http.Handler { return nil }),
		)
		require.NoError(t, err)
		defer srv.Close()

		h := srv.wrapHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			nextCalled.Store(true)
			w.WriteHeader(http.StatusOK)
		}), nil, httpSecurityMode{isLoopback: false})

		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://192.0.2.1:8080/mcp", nil)
		h.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.False(t, nextCalled.Load(), "must not fall through to unauthenticated handler")
	})

	t.Run("combined bearer token and custom auth middleware enforces both and bypasses on preflight", func(t *testing.T) {
		t.Parallel()
		var customCalls atomic.Int32
		customAuth := func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				customCalls.Add(1)
				if r.Header.Get("X-Tenant") != "ok" {
					http.Error(w, "Forbidden tenant", http.StatusForbidden)
					return
				}
				next.ServeHTTP(w, r)
			})
		}
		srv, err := NewServer(
			WithServerLogger(logr.Discard()),
			WithHTTPAuthToken("combo-token"),
			WithHTTPAuthMiddleware(customAuth),
			WithAllowedOrigins([]string{"https://app.example.com"}),
		)
		require.NoError(t, err)
		defer srv.Close()

		h := srv.wrapHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), nil, httpSecurityMode{isLoopback: true})

		// Preflight succeeds without calling custom auth.
		preRec := httptest.NewRecorder()
		preReq := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "http://127.0.0.1:8080/mcp", nil)
		preReq.Header.Set("Origin", "https://app.example.com")
		preReq.Header.Set("Access-Control-Request-Method", http.MethodPost)
		preReq.Header.Set("Access-Control-Request-Headers", "Mcp-Protocol-Version, Authorization")
		h.ServeHTTP(preRec, preReq)
		assert.Equal(t, http.StatusNoContent, preRec.Code)
		assert.Equal(t, int32(0), customCalls.Load())

		// Non-Bearer scheme rejected with 401 before custom auth.
		basicRec := httptest.NewRecorder()
		basicReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8080/mcp", nil)
		basicReq.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
		h.ServeHTTP(basicRec, basicReq)
		assert.Equal(t, http.StatusUnauthorized, basicRec.Code)
		assert.Equal(t, int32(0), customCalls.Load())

		// Lowercase bearer scheme accepted, custom auth still enforced.
		noTenantRec := httptest.NewRecorder()
		noTenantReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8080/mcp", nil)
		noTenantReq.Header.Set("Authorization", "bearer combo-token")
		h.ServeHTTP(noTenantRec, noTenantReq)
		assert.Equal(t, http.StatusForbidden, noTenantRec.Code)
		assert.Equal(t, int32(1), customCalls.Load())

		// Both bearer token and custom auth satisfied -> 200.
		okRec := httptest.NewRecorder()
		okReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8080/mcp", nil)
		okReq.Header.Set("Authorization", "bearer combo-token")
		okReq.Header.Set("X-Tenant", "ok")
		h.ServeHTTP(okRec, okReq)
		assert.Equal(t, http.StatusOK, okRec.Code)
		assert.Equal(t, int32(2), customCalls.Load())
	})

	t.Run("Handler connection-derived loopback policy distinguishes absent vs non-loopback LocalAddr", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerLogger(logr.Discard()))
		require.NoError(t, err)
		defer srv.Close()

		h := srv.wrapHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), nil, httpSecurityMode{detectLoopbackFromConn: true})

		// Absent LocalAddrContextKey falls back to allowing loopback Origin.
		recAbsent := httptest.NewRecorder()
		reqAbsent := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://example.com/mcp", nil)
		reqAbsent.Header.Set("Origin", "http://localhost:3000")
		h.ServeHTTP(recAbsent, reqAbsent)
		assert.Equal(t, http.StatusOK, recAbsent.Code)

		// Non-loopback LocalAddrContextKey rejects loopback Origin when no allowlist is configured.
		recNonLoopback := httptest.NewRecorder()
		nonLoopbackCtx := context.WithValue(t.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 8080})
		reqNonLoopback := httptest.NewRequestWithContext(nonLoopbackCtx, http.MethodPost, "http://192.0.2.10:8080/mcp", nil)
		reqNonLoopback.Header.Set("Origin", "http://localhost:3000")
		h.ServeHTTP(recNonLoopback, reqNonLoopback)
		assert.Equal(t, http.StatusForbidden, recNonLoopback.Code)
	})

	t.Run("explicit default ports in WithAllowedOrigins match browser origins without default ports", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(
			WithServerLogger(logr.Discard()),
			WithAllowedOrigins([]string{"https://app.example.com:443", "http://plain.example.com:80"}),
		)
		require.NoError(t, err)
		defer srv.Close()

		h := srv.wrapHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), nil, httpSecurityMode{isLoopback: true})

		for _, origin := range []string{"https://app.example.com", "https://app.example.com:443", "http://plain.example.com", "http://plain.example.com:80"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8080/mcp", nil)
			req.Header.Set("Origin", origin)
			h.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusOK, rec.Code, "origin %s should match normalized allowlist", origin)
			assert.Equal(t, origin, rec.Header().Get("Access-Control-Allow-Origin"))
		}
	})

	t.Run("WithCORSAllowedHeaders advertises custom auth headers in preflight and rejects invalid names", func(t *testing.T) {
		t.Parallel()
		_, err := NewServer(
			WithServerLogger(logr.Discard()),
			WithCORSAllowedHeaders([]string{"X-Bad Header"}),
		)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid CORS allowed header")

		srv, err := NewServer(
			WithServerLogger(logr.Discard()),
			WithAllowedOrigins([]string{"https://app.example.com"}),
			WithCORSAllowedHeaders([]string{"X-Custom-Auth", "X-Tenant", "authorization"}),
		)
		require.NoError(t, err)
		defer srv.Close()

		h := srv.wrapHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), nil, httpSecurityMode{isLoopback: true})

		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "http://127.0.0.1:8080/mcp", nil)
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Access-Control-Request-Method", http.MethodPost)
		req.Header.Set("Access-Control-Request-Headers", "X-Custom-Auth, X-Tenant")
		h.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusNoContent, rec.Code)
		allowHdrs := rec.Header().Get("Access-Control-Allow-Headers")
		assert.Contains(t, allowHdrs, "X-Custom-Auth")
		assert.Contains(t, allowHdrs, "X-Tenant")
		assert.Contains(t, allowHdrs, "Authorization")
		assert.Contains(t, allowHdrs, "Mcp-Protocol-Version")
	})
}

func TestServeHTTP_ProtectedResourceMetadataRoute(t *testing.T) {
	t.Parallel()

	t.Run("serves OAuth protected resource metadata under security guards when configured", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		srv, err := NewServer(
			WithServerLogger(logr.Discard()),
			WithServerRegistry(provider.NewRegistry()),
			WithServerContext(ctx),
		)
		require.NoError(t, err)

		var toolCalls atomic.Int32
		registerSentinelTool(srv, &toolCalls)

		addr := reserveFreeLoopbackAddr(t)
		errCh := make(chan error, 1)
		go func() {
			errCh <- srv.ServeHTTP(addr, server.WithProtectedResourceMetadata(server.ProtectedResourceMetadataConfig{
				Resource:             "https://mcp.example.com/mcp",
				AuthorizationServers: []string{"https://auth.example.com"},
			}))
		}()
		t.Cleanup(func() {
			cancel()
			select {
			case <-errCh:
			case <-time.After(10 * time.Second):
				t.Errorf("ServeHTTP did not shut down cleanly")
			}
			srv.Close()
		})
		waitForServerReady(t, addr)

		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		t.Cleanup(client.CloseIdleConnections)

		metaURL := "http://" + addr + server.ProtectedResourceMetadataPath("https://mcp.example.com/mcp")

		// Legitimate GET returns 200 JSON without wildcard ACAO.
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, metaURL, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		bodyBytes, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.NoError(t, readErr)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Empty(t, resp.Header.Get("Access-Control-Allow-Origin"))
		assert.Contains(t, string(bodyBytes), "https://auth.example.com")

		// Disallowed Origin is still blocked with 403 on the metadata route.
		badReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, metaURL, nil)
		require.NoError(t, err)
		badReq.Header.Set("Origin", "https://evil.com")
		badResp, err := client.Do(badReq)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, badResp.Body)
		_ = badResp.Body.Close()
		assert.Equal(t, http.StatusForbidden, badResp.StatusCode)

		// Unmatched subpath under well-known returns 404.
		missReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+server.WellKnownProtectedResourcePath+"/other", nil)
		require.NoError(t, err)
		missResp, err := client.Do(missReq)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, missResp.Body)
		_ = missResp.Body.Close()
		assert.Equal(t, http.StatusNotFound, missResp.StatusCode)
	})

	t.Run("metadata remains public when bearer and custom auth are enabled while /mcp requires credentials", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		var customAuthCalls atomic.Int32
		customAuth := func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				customAuthCalls.Add(1)
				if r.Header.Get("X-Tenant") != "ok" {
					http.Error(w, "Forbidden tenant", http.StatusForbidden)
					return
				}
				next.ServeHTTP(w, r)
			})
		}
		srv, err := NewServer(
			WithServerLogger(logr.Discard()),
			WithServerRegistry(provider.NewRegistry()),
			WithServerContext(ctx),
			WithHTTPAuthToken("oauth-discovery-token"),
			WithHTTPAuthMiddleware(customAuth),
		)
		require.NoError(t, err)

		var toolCalls atomic.Int32
		registerSentinelTool(srv, &toolCalls)

		addr := reserveFreeLoopbackAddr(t)
		errCh := make(chan error, 1)
		go func() {
			errCh <- srv.ServeHTTP(addr, server.WithProtectedResourceMetadata(server.ProtectedResourceMetadataConfig{
				Resource:             "https://mcp.example.com/mcp",
				AuthorizationServers: []string{"https://auth.example.com"},
			}))
		}()
		t.Cleanup(func() {
			cancel()
			select {
			case <-errCh:
			case <-time.After(10 * time.Second):
				t.Errorf("ServeHTTP did not shut down cleanly")
			}
			srv.Close()
		})
		waitForServerReady(t, addr)

		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		t.Cleanup(client.CloseIdleConnections)

		metaURL := "http://" + addr + server.ProtectedResourceMetadataPath("https://mcp.example.com/mcp")

		// Unauthenticated GET to metadata returns 200 without invoking auth middleware.
		metaReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, metaURL, nil)
		require.NoError(t, err)
		metaResp, err := client.Do(metaReq)
		require.NoError(t, err)
		bodyBytes, readErr := io.ReadAll(metaResp.Body)
		_ = metaResp.Body.Close()
		require.NoError(t, readErr)
		assert.Equal(t, http.StatusOK, metaResp.StatusCode)
		assert.Contains(t, string(bodyBytes), "https://auth.example.com")
		assert.Equal(t, int32(0), customAuthCalls.Load())

		// Disallowed Origin on metadata is still rejected with 403.
		badOriginReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, metaURL, nil)
		require.NoError(t, err)
		badOriginReq.Header.Set("Origin", "https://evil.com")
		badOriginResp, err := client.Do(badOriginReq)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, badOriginResp.Body)
		_ = badOriginResp.Body.Close()
		assert.Equal(t, http.StatusForbidden, badOriginResp.StatusCode)

		// Unauthenticated POST to /mcp still returns 401.
		mcpReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/mcp", bytes.NewReader(toolCallJSONRPCBody(t)))
		require.NoError(t, err)
		setStatelessMCPHeaders(mcpReq)
		mcpResp, err := client.Do(mcpReq)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, mcpResp.Body)
		_ = mcpResp.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, mcpResp.StatusCode)
		assert.Equal(t, "Bearer", mcpResp.Header.Get("WWW-Authenticate"))

		// Authenticated POST to /mcp with both credentials passes auth.
		authReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/mcp", bytes.NewReader(toolCallJSONRPCBody(t)))
		require.NoError(t, err)
		setStatelessMCPHeaders(authReq)
		authReq.Header.Set("Authorization", "Bearer oauth-discovery-token")
		authReq.Header.Set("X-Tenant", "ok")
		authResp, err := client.Do(authReq)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, authResp.Body)
		_ = authResp.Body.Close()
		assert.Equal(t, http.StatusOK, authResp.StatusCode)
		assert.Equal(t, int32(1), customAuthCalls.Load())
	})

	t.Run("returns 404 on well-known metadata path when not configured", func(t *testing.T) {
		t.Parallel()
		baseURL, _ := startLoopbackHTTPServer(t)
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		t.Cleanup(client.CloseIdleConnections)

		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
			req, err := http.NewRequestWithContext(t.Context(), method, baseURL+server.WellKnownProtectedResourcePath, nil)
			require.NoError(t, err)
			resp, err := client.Do(req)
			require.NoError(t, err)
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusNotFound, resp.StatusCode, "method %s should return 404 when metadata is unconfigured", method)
		}
	})
}

type nonFlushingResponseWriter struct {
	hdr    http.Header
	status int
	buf    bytes.Buffer
}

func (n *nonFlushingResponseWriter) Header() http.Header         { return n.hdr }
func (n *nonFlushingResponseWriter) WriteHeader(code int)        { n.status = code }
func (n *nonFlushingResponseWriter) Write(p []byte) (int, error) { return n.buf.Write(p) }

func TestCORSSanitizingResponseWriter_PreservesFlusherAndUnwrap(t *testing.T) {
	t.Parallel()

	t.Run("flushing writer preserves http.Flusher and strips wildcard", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		w := wrapCORSSanitizingWriter(rec, "")

		flusher, ok := w.(http.Flusher)
		require.True(t, ok, "must preserve http.Flusher")
		assert.NotNil(t, http.NewResponseController(w))

		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, err := io.WriteString(w, "event: ping\n\n")
		require.NoError(t, err)
		flusher.Flush()

		assert.True(t, rec.Flushed)
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
	})

	t.Run("non-flushing writer does not falsely advertise http.Flusher", func(t *testing.T) {
		t.Parallel()
		nf := &nonFlushingResponseWriter{hdr: make(http.Header)}
		w := wrapCORSSanitizingWriter(nf, "https://app.example.com")

		_, ok := w.(http.Flusher)
		assert.False(t, ok)

		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusOK)
		assert.Equal(t, "https://app.example.com", nf.hdr.Get("Access-Control-Allow-Origin"))
	})
}

func BenchmarkParseStrictOrigin(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = parseStrictOrigin("https://app.example.com:8443")
	}
}

func BenchmarkSecuredHTTPHandler_AllowedRequest(b *testing.B) {
	srv, err := NewServer(
		WithServerLogger(logr.Discard()),
		WithHTTPAuthToken("bench-secret-token"),
		WithAllowedOrigins([]string{"https://app.example.com"}),
	)
	require.NoError(b, err)
	defer srv.Close()

	h := srv.wrapHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), nil, httpSecurityMode{isLoopback: true})

	req := httptest.NewRequestWithContext(b.Context(), http.MethodPost, "http://127.0.0.1:8080/mcp", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Authorization", "Bearer bench-secret-token")

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	}
}
