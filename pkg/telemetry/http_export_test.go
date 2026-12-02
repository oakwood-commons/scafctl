// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/bridges/otellogr"
	"go.opentelemetry.io/otel"
	otellog "go.opentelemetry.io/otel/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

func saveRestoreOTelGlobals(t *testing.T) {
	t.Helper()
	origTP := otel.GetTracerProvider()
	origMP := otel.GetMeterProvider()
	origLP := otel.GetLoggerProvider()
	origProp := otel.GetTextMapPropagator()
	origErr := otel.GetErrorHandler()
	t.Cleanup(func() {
		otel.SetTracerProvider(origTP)
		otel.SetMeterProvider(origMP)
		otel.SetLoggerProvider(origLP)
		otel.SetTextMapPropagator(origProp)
		otel.SetErrorHandler(origErr)
	})
}

type capturedOTLPRequest struct {
	Path        string
	ContentType string
	Headers     http.Header
	Body        []byte
}

type mockCollector struct {
	mu       sync.Mutex
	requests []capturedOTLPRequest
}

func (c *mockCollector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var reader io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(r.Body)
		if err == nil {
			defer func() { _ = gz.Close() }()
			reader = gz
		}
	}
	body, _ := io.ReadAll(reader)
	c.mu.Lock()
	c.requests = append(c.requests, capturedOTLPRequest{
		Path:        r.URL.Path,
		ContentType: r.Header.Get("Content-Type"),
		Headers:     r.Header.Clone(),
		Body:        body,
	})
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

func (c *mockCollector) snapshot() []capturedOTLPRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]capturedOTLPRequest, len(c.requests))
	copy(out, c.requests)
	return out
}

func certPEMFromServer(srv *httptest.Server) string {
	return string(pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: srv.Certificate().Raw,
	}))
}

type stubAuthHandler struct {
	name     string
	token    string
	err      error
	mu       sync.Mutex
	opts     []auth.TokenOptions
	profiles []string
}

func (h *stubAuthHandler) Name() string        { return h.name }
func (h *stubAuthHandler) DisplayName() string { return h.name }
func (h *stubAuthHandler) Login(context.Context, auth.LoginOptions) (*auth.Result, error) {
	return nil, auth.ErrNotAuthenticated
}
func (h *stubAuthHandler) Logout(context.Context) error { return nil }
func (h *stubAuthHandler) Status(context.Context) (*auth.Status, error) {
	return &auth.Status{Authenticated: h.err == nil}, nil
}

func (h *stubAuthHandler) GetToken(ctx context.Context, opts auth.TokenOptions) (*auth.Token, error) {
	h.mu.Lock()
	h.opts = append(h.opts, opts)
	h.profiles = append(h.profiles, auth.ProfileFromContext(ctx))
	h.mu.Unlock()
	if h.err != nil {
		return nil, h.err
	}
	return &auth.Token{AccessToken: h.token, TokenType: "Bearer"}, nil
}

func (h *stubAuthHandler) InjectAuth(_ context.Context, req *http.Request, _ auth.TokenOptions) error {
	if h.err != nil {
		return h.err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	return nil
}
func (h *stubAuthHandler) SupportedFlows() []auth.Flow     { return nil }
func (h *stubAuthHandler) Capabilities() []auth.Capability { return nil }

func TestSetup_HTTPProtobuf_TLS_AuthAndResourceAttributes(t *testing.T) {
	saveRestoreOTelGlobals(t)
	collector := &mockCollector{}
	tlsSrv := httptest.NewTLSServer(collector)
	defer tlsSrv.Close()

	caPEM := certPEMFromServer(tlsSrv)
	caDir := filepath.Join(t.TempDir(), "real-certs")
	require.NoError(t, os.MkdirAll(caDir, 0o700))
	realCAFile := filepath.Join(caDir, "collector-ca.pem")
	require.NoError(t, os.WriteFile(realCAFile, []byte(caPEM), 0o600))
	// Exercise symlinked CA bundle resolution (e.g. /etc/pki/... or K8s Secret mounts).
	symlinkCA := filepath.Join(t.TempDir(), "linked-ca.pem")
	require.NoError(t, os.Symlink(realCAFile, symlinkCA))

	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "X-Env-Header=from%20env,X-Shared=env-wins")
	// Set an ambient http:// env endpoint to prove explicit https:// ExporterEndpoint never downgrades to plaintext.
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:4318")

	holder := NewTokenHolder()

	ctx := context.Background()
	shutdown, err := Setup(ctx, Options{
		ServiceName:      "acme",
		ServiceVersion:   "2.4.0",
		EngineVersion:    "0.19.1",
		ExporterEndpoint: tlsSrv.URL + "/ingest",
		Protocol:         ProtocolHTTPProtobuf,
		CAFile:           symlinkCA,
		Headers: map[string]string{
			"X-Config-Header": "from-config",
			"X-Shared":        "config-loses",
		},
		TokenHolder: holder,
	})
	require.NoError(t, err)

	// Bind profile-qualified auth supplier ("entra@work") lazily after Setup.
	authReg := auth.NewRegistry()
	entraStub := &stubAuthHandler{name: "entra", token: "entra-jwt-token"}
	require.NoError(t, authReg.Register(entraStub))
	holder.Set(NewAuthRegistryTokenSupplier(ctx, authReg, "entra@work", "api://otel-collector/.default"))

	// Emit trace span.
	_, span := otel.Tracer("test-tracer").Start(ctx, "embed-operation")
	span.End()

	// Emit metric data point.
	counter, err := otel.Meter("test-meter").Int64Counter("acme.invocations")
	require.NoError(t, err)
	counter.Add(ctx, 1)

	// Emit log record through otellogr bridge bound to the active LoggerProvider
	// (avoids logger.GetWithOptions process-wide sync.Once under -shuffle=on).
	lgr := logr.New(otellogr.NewLogSink("acme", otellogr.WithLoggerProvider(otel.GetLoggerProvider())))
	lgr.Info("hello otlp http")

	shutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, shutdown(shutCtx))

	reqs := collector.snapshot()
	require.NotEmpty(t, reqs)

	seenPaths := make(map[string]capturedOTLPRequest, 3)
	for _, r := range reqs {
		seenPaths[r.Path] = r
		assert.Equal(t, "application/x-protobuf", r.ContentType)
		assert.Equal(t, "Bearer entra-jwt-token", r.Headers.Get("Authorization"))
		assert.Equal(t, "from-config", r.Headers.Get("X-Config-Header"))
		assert.Equal(t, "from env", r.Headers.Get("X-Env-Header"))
		assert.Equal(t, "env-wins", r.Headers.Get("X-Shared"))
		assert.NotEmpty(t, r.Body)
	}

	traceReq, hasTraces := seenPaths["/ingest/v1/traces"]
	require.True(t, hasTraces, "expected /ingest/v1/traces request")
	assert.Contains(t, string(traceReq.Body), "acme")
	assert.Contains(t, string(traceReq.Body), "2.4.0")
	assert.Contains(t, string(traceReq.Body), string(EngineVersionKey))
	assert.Contains(t, string(traceReq.Body), "0.19.1")

	_, hasMetrics := seenPaths["/ingest/v1/metrics"]
	assert.True(t, hasMetrics, "expected /ingest/v1/metrics request")

	_, hasLogs := seenPaths["/ingest/v1/logs"]
	assert.True(t, hasLogs, "expected /ingest/v1/logs request")

	entraStub.mu.Lock()
	require.NotEmpty(t, entraStub.opts)
	assert.Equal(t, "api://otel-collector/.default", entraStub.opts[0].Scope)
	assert.Equal(t, "work", entraStub.profiles[0])
	entraStub.mu.Unlock()
}

func TestSetup_HTTPProtobuf_HonorsHTTPSProxyAndInlineCACert(t *testing.T) {
	collector := &mockCollector{}

	// Build a custom TLS server whose certificate covers "otel.example.test"
	// (a non-loopback hostname so RFC/Go httpproxy rules route through HTTPS_PROXY).
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(42),
		Subject:               pkix.Name{CommonName: "otel.example.test"},
		DNSNames:              []string{"otel.example.test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	require.NoError(t, err)
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))

	tlsSrv := httptest.NewUnstartedServer(collector)
	tlsSrv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  priv,
		}},
		MinVersion: tls.VersionTLS12,
	}
	tlsSrv.StartTLS()
	defer tlsSrv.Close()

	var connectHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "expected CONNECT", http.StatusMethodNotAllowed)
			return
		}
		connectHits.Add(1)
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		upConn, dialErr := dialer.DialContext(r.Context(), "tcp", tlsSrv.Listener.Addr().String())
		if dialErr != nil {
			http.Error(w, dialErr.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upConn.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		clientConn, _, hjErr := hj.Hijack()
		if hjErr != nil {
			_ = upConn.Close()
			return
		}
		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() {
			_, _ = io.Copy(upConn, clientConn)
			_ = upConn.Close()
		}()
		go func() {
			_, _ = io.Copy(clientConn, upConn)
			_ = clientConn.Close()
		}()
	}))
	defer proxySrv.Close()

	t.Setenv("HTTPS_PROXY", proxySrv.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	ctx := context.Background()
	shutdown, err := Setup(ctx, Options{
		ServiceName:      "acme-proxied",
		ExporterEndpoint: "https://otel.example.test:8443",
		Protocol:         ProtocolHTTPProtobuf,
		CACert:           caPEM,
	})
	require.NoError(t, err)

	_, span := otel.Tracer("proxy-test").Start(ctx, "proxied-span")
	span.End()

	shutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, shutdown(shutCtx))

	assert.GreaterOrEqual(t, connectHits.Load(), int32(1), "OTLP HTTP export must tunnel through HTTPS_PROXY")
	assert.NotEmpty(t, collector.snapshot())
}

func TestNewAuthRegistryTokenSupplier_NonInteractiveAndNoFallbackDownload(t *testing.T) {
	t.Parallel()

	var fallbackCalls atomic.Int32
	reg := auth.NewRegistry()
	reg.SetFallbackResolver(func(_ context.Context, name string) (auth.Handler, error) {
		fallbackCalls.Add(1)
		return &stubAuthHandler{name: name, token: "should-never-fetch"}, nil
	})

	// Missing handler must NOT trigger remote FallbackResolver downloads.
	missingSupplier := NewAuthRegistryTokenSupplier(context.Background(), reg, "entra", "api://otel/.default")
	holder := NewTokenHolder()
	holder.Set(missingSupplier)
	assert.Empty(t, holder.Token(context.Background()))
	assert.Equal(t, int32(0), fallbackCalls.Load(), "telemetry token lookup must never trigger cold-start plugin download")

	// Unauthenticated handler returns empty token without error.
	unauth := &stubAuthHandler{name: "github", err: auth.ErrNotAuthenticated}
	require.NoError(t, reg.Register(unauth))
	holder.Set(NewAuthRegistryTokenSupplier(context.Background(), reg, "github", ""))
	assert.Empty(t, holder.Token(context.Background()))
}

func TestSetup_OptOutDisablesExport(t *testing.T) {
	collector := &mockCollector{}
	srv := httptest.NewServer(collector)
	defer srv.Close()

	disabledBool := false
	cases := []struct {
		name    string
		env     map[string]string
		enabled *bool
		prefix  string
	}{
		{
			name:    "telemetry.enabled false",
			enabled: &disabledBool,
			prefix:  "ACME",
		},
		{
			name:   "OTEL_SDK_DISABLED=true",
			env:    map[string]string{"OTEL_SDK_DISABLED": "true"},
			prefix: "ACME",
		},
		{
			name:   "DO_NOT_TRACK=1",
			env:    map[string]string{"DO_NOT_TRACK": "1"},
			prefix: "ACME",
		},
		{
			name:   "ACME_TELEMETRY_DISABLED=true",
			env:    map[string]string{"ACME_TELEMETRY_DISABLED": "true"},
			prefix: "ACME",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			ctx := context.Background()
			shutdown, err := Setup(ctx, Options{
				ServiceName:      "acme",
				ExporterEndpoint: srv.URL,
				Protocol:         ProtocolHTTPProtobuf,
				ExporterInsecure: true,
				Enabled:          tc.enabled,
				EnvPrefix:        tc.prefix,
			})
			require.NoError(t, err)
			_, span := otel.Tracer("optout").Start(ctx, "ignored-span")
			span.End()
			shutCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			require.NoError(t, shutdown(shutCtx))
			assert.Empty(t, collector.snapshot(), "opt-out must suppress all OTLP traffic")
		})
	}

	t.Run("DO_NOT_TRACK=0 and false do not disable", func(t *testing.T) {
		t.Setenv("DO_NOT_TRACK", "0")
		assert.False(t, IsDisabled(nil, "ACME"))
		t.Setenv("DO_NOT_TRACK", "false")
		assert.False(t, IsDisabled(nil, "ACME"))
	})
}

func TestSetup_UnreachableCollector_SilentBoundedShutdown(t *testing.T) {
	saveRestoreOTelGlobals(t)
	// Blackhole TCP listener accepts sockets and stalls until closed.
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	done := make(chan struct{})
	var connsMu sync.Mutex
	var conns []net.Conn
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			connsMu.Lock()
			conns = append(conns, c)
			connsMu.Unlock()
			wg.Add(1)
			go func(conn net.Conn) {
				defer wg.Done()
				<-done
				_ = conn.Close()
			}(c)
		}
	}()
	t.Cleanup(func() {
		close(done)
		_ = ln.Close()
		connsMu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		connsMu.Unlock()
		wg.Wait()
	})

	origStderr := os.Stderr
	rPipe, wPipe, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = wPipe
	t.Cleanup(func() {
		os.Stderr = origStderr
		_ = rPipe.Close()
	})

	ctx := context.Background()
	shutdown, err := Setup(ctx, Options{
		ServiceName:      "acme",
		ExporterEndpoint: "http://" + ln.Addr().String(),
		Protocol:         ProtocolHTTPProtobuf,
		Debug:            false,
	})
	require.NoError(t, err)

	_, span := otel.Tracer("blackhole").Start(ctx, "stalled-span")
	span.End()

	start := time.Now()
	shutCtx, cancel := context.WithTimeout(ctx, settings.DefaultOTelShutdownTimeout)
	defer cancel()
	_ = shutdown(shutCtx)
	elapsed := time.Since(start)

	os.Stderr = origStderr
	_ = wPipe.Close()
	var stderrBuf bytes.Buffer
	_, _ = stderrBuf.ReadFrom(rPipe)

	assert.Less(t, elapsed, 2500*time.Millisecond, "shutdown must respect bounded 1.5s timeout")
	assert.Empty(t, stderrBuf.String(), "unreachable collector must produce zero stderr noise when Debug is false")
}

func TestTransportValidationEnvFallbacksAndGRPC(t *testing.T) {
	saveRestoreOTelGlobals(t)

	t.Run("OTEL_EXPORTER_OTLP_PROTOCOL and OTEL_EXPORTER_OTLP_CERTIFICATE env fallbacks and explicit Authorization override", func(t *testing.T) {
		collector := &mockCollector{}
		tlsSrv := httptest.NewTLSServer(collector)
		defer tlsSrv.Close()

		caFile := filepath.Join(t.TempDir(), "env-ca.pem")
		require.NoError(t, os.WriteFile(caFile, []byte(certPEMFromServer(tlsSrv)), 0o600))
		t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", ProtocolHTTPProtobuf)
		t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", caFile)
		t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer%20explicit-env-token")
		t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "5000")

		holder := NewTokenHolder()
		holder.Set(func(context.Context) (string, error) {
			return "dynamic-holder-token-must-not-override", nil
		})

		ctx := context.Background()
		shutdown, err := Setup(ctx, Options{
			ServiceName:      "acme",
			ExporterEndpoint: tlsSrv.URL,
			TokenHolder:      holder,
			SamplerType:      "traceidratio",
			SamplerArg:       1.0,
		})
		require.NoError(t, err)

		_, span := otel.Tracer("env-test").Start(ctx, "env-span")
		span.End()

		shutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		require.NoError(t, shutdown(shutCtx))

		reqs := collector.snapshot()
		require.NotEmpty(t, reqs)
		assert.Equal(t, "Bearer explicit-env-token", reqs[0].Headers.Get("Authorization"))
	})

	t.Run("NormalizeEndpoint and ParseHeadersEnv never echo raw secrets on error", func(t *testing.T) {
		_, err := NormalizeEndpoint("https://admin:super-secret-pass@otel.example.com", false)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "super-secret-pass")

		_, err = NormalizeEndpoint("ftp://otel.example.com", false)
		require.Error(t, err)

		_, err = NormalizeEndpoint("otel.example.com/v1/traces", false)
		require.Error(t, err)

		_, err = ParseHeadersEnv("Bearer raw-jwt-secret-without-equals")
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "raw-jwt-secret-without-equals")

		_, err = ParseHeadersEnv("Authorization=%ZZraw-secret-val")
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "raw-secret-val")
	})

	t.Run("Debug ErrorWriter serializes concurrent OTel error callbacks safely and gRPC builds with TLS + credentials", func(t *testing.T) {
		var errBuf bytes.Buffer
		caSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer caSrv.Close()

		holder := NewTokenHolder()
		holder.Set(func(context.Context) (string, error) {
			return "grpc-bearer-tok", nil
		})

		creds := &grpcBearerCreds{holder: holder, insecure: false}
		assert.True(t, creds.RequireTransportSecurity())
		md, mdErr := creds.GetRequestMetadata(context.Background())
		require.NoError(t, mdErr)
		assert.Equal(t, "Bearer grpc-bearer-tok", md["authorization"])

		ctx := context.Background()
		shutdown, err := Setup(ctx, Options{
			ServiceName:      "acme-grpc",
			ExporterEndpoint: "127.0.0.1:1",
			Protocol:         ProtocolGRPC,
			CACert:           certPEMFromServer(caSrv),
			Headers:          map[string]string{"x-org": "acme"},
			TokenHolder:      holder,
			Debug:            true,
			ErrorWriter:      &errBuf,
		})
		require.NoError(t, err)

		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				otel.Handle(assert.AnError)
			}()
		}
		wg.Wait()
		assert.Contains(t, errBuf.String(), "telemetry:")

		shutCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_ = shutdown(shutCtx)
	})

	t.Run("refuses HTTP redirect and non-HTTPS scheme when insecure is false", func(t *testing.T) {
		var redirectedHits atomic.Int32
		evilTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			redirectedHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer evilTarget.Close()

		redirectCollector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, evilTarget.URL, http.StatusFound)
		}))
		defer redirectCollector.Close()

		holder := NewTokenHolder()
		holder.Set(func(context.Context) (string, error) { return "secret-bearer", nil })

		ctx := context.Background()
		shutdown, err := Setup(ctx, Options{
			ServiceName:      "acme",
			ExporterEndpoint: redirectCollector.URL,
			Protocol:         ProtocolHTTPProtobuf,
			CACert:           certPEMFromServer(redirectCollector),
			TokenHolder:      holder,
		})
		require.NoError(t, err)

		_, span := otel.Tracer("redirect-test").Start(ctx, "span")
		span.End()

		shutCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_ = shutdown(shutCtx)
		assert.Equal(t, int32(0), redirectedHits.Load(), "OTLP HTTP client must never follow redirects")
	})

	t.Run("missing cached authProvider token short-circuits HTTP and gRPC exports without collector traffic", func(t *testing.T) {
		collector := &mockCollector{}
		tlsSrv := httptest.NewTLSServer(collector)
		defer tlsSrv.Close()

		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(&stubAuthHandler{name: "entra", err: auth.ErrNotAuthenticated}))

		httpHolder := NewTokenHolder()
		httpHolder.Set(NewAuthRegistryTokenSupplier(context.Background(), reg, "entra", "api://otel/.default"))

		var httpErrBuf bytes.Buffer
		ctx := context.Background()
		shutdownHTTP, err := Setup(ctx, Options{
			ServiceName:      "acme",
			ExporterEndpoint: tlsSrv.URL,
			Protocol:         ProtocolHTTPProtobuf,
			CACert:           certPEMFromServer(tlsSrv),
			TokenHolder:      httpHolder,
			Debug:            true,
			ErrorWriter:      &httpErrBuf,
		})
		require.NoError(t, err)

		_, span := otel.Tracer("unauth-http").Start(ctx, "span")
		span.End()
		counter, err := otel.Meter("unauth-http").Int64Counter("acme.unauth")
		require.NoError(t, err)
		counter.Add(ctx, 1)
		lgr := logr.New(otellogr.NewLogSink("acme", otellogr.WithLoggerProvider(otel.GetLoggerProvider())))
		lgr.Info("unauth log")

		shutCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		require.NoError(t, shutdownHTTP(shutCtx))
		assert.Empty(t, collector.snapshot(), "unauthenticated HTTP export must be skipped locally without collector requests")
		assert.Empty(t, httpErrBuf.String(), "skipping export when logged out must not emit debug errors")

		// Direct transport and gRPC credential calls also fail closed when unauthenticated.
		unauthCreds := &grpcBearerCreds{holder: httpHolder, insecure: false}
		_, mdErr := unauthCreds.GetRequestMetadata(context.Background())
		require.Error(t, mdErr)
		assert.Equal(t, codes.Unauthenticated, status.Code(mdErr))

		// gRPC exporter also skips dial/export when no cached token is available.
		var lc net.ListenConfig
		grpcLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		var grpcAccepts atomic.Int32
		doneGRPC := make(chan struct{})
		go func() {
			defer close(doneGRPC)
			for {
				c, aErr := grpcLn.Accept()
				if aErr != nil {
					return
				}
				grpcAccepts.Add(1)
				_ = c.Close()
			}
		}()
		t.Cleanup(func() {
			_ = grpcLn.Close()
			<-doneGRPC
		})

		grpcHolder := NewTokenHolder()
		grpcHolder.Set(NewAuthRegistryTokenSupplier(context.Background(), reg, "entra", "api://otel/.default"))
		shutdownGRPC, err := Setup(ctx, Options{
			ServiceName:      "acme-grpc",
			ExporterEndpoint: grpcLn.Addr().String(),
			Protocol:         ProtocolGRPC,
			ExporterInsecure: true,
			TokenHolder:      grpcHolder,
		})
		require.NoError(t, err)
		_, gSpan := otel.Tracer("unauth-grpc").Start(ctx, "span")
		gSpan.End()

		gShutCtx, gCancel := context.WithTimeout(ctx, 2*time.Second)
		defer gCancel()
		require.NoError(t, shutdownGRPC(gShutCtx))
		assert.Equal(t, int32(0), grpcAccepts.Load(), "unauthenticated gRPC export must skip collector connections")
	})

	t.Run("delayed protobuf response body completes without premature request context cancellation", func(t *testing.T) {
		var exportsCompleted atomic.Int32
		delayedSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			time.Sleep(60 * time.Millisecond)
			// Field 1 (partial_success), wire type 2 (bytes), length 0 -> valid Export*ServiceResponse protobuf.
			_, _ = w.Write([]byte{0x0a, 0x00})
			exportsCompleted.Add(1)
		}))
		defer delayedSrv.Close()

		var errBuf bytes.Buffer
		ctx := context.Background()
		shutdown, err := Setup(ctx, Options{
			ServiceName:      "acme-delayed",
			ExporterEndpoint: delayedSrv.URL,
			Protocol:         ProtocolHTTPProtobuf,
			CACert:           certPEMFromServer(delayedSrv),
			Debug:            true,
			ErrorWriter:      &errBuf,
		})
		require.NoError(t, err)

		_, span := otel.Tracer("delayed-resp").Start(ctx, "delayed-span")
		span.End()

		shutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		require.NoError(t, shutdown(shutCtx))
		assert.GreaterOrEqual(t, exportsCompleted.Load(), int32(1))
		assert.Empty(t, errBuf.String(), "delayed collector response body must read cleanly without context canceled error")
	})

	t.Run("ambient OTEL_EXPORTER_OTLP_INSECURE never downgrades explicit HTTPS or explicit false across HTTP and gRPC and preserves escaped base paths", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")

		epHTTPS, err := NormalizeEndpoint("https://otel.example.com/tenant%3Fblue/", false)
		require.NoError(t, err)
		assert.False(t, epHTTPS.Insecure)
		assert.Equal(t, "/tenant%3Fblue", epHTTPS.BasePath)

		epExplicitFalse, err := normalizeEndpoint("otel.example.com:4317", false, true)
		require.NoError(t, err)
		assert.False(t, epExplicitFalse.Insecure)

		epBareAmbient, err := normalizeEndpoint("otel.example.com:4317", false, false)
		require.NoError(t, err)
		assert.True(t, epBareAmbient.Insecure)

		var mu sync.Mutex
		escapedPaths := make(map[string]bool, 3)
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.NotNil(t, r.TLS, "HTTP export must stay encrypted over TLS")
			assert.Empty(t, r.URL.RawQuery, "escaped base path must not split into query string")
			assert.Equal(t, "Bearer tls-secret", r.Header.Get("Authorization"))
			mu.Lock()
			escapedPaths[r.URL.EscapedPath()] = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/x-protobuf")
			_, _ = w.Write([]byte{0x0a, 0x00})
		}))
		defer tlsSrv.Close()
		caPEM := certPEMFromServer(tlsSrv)

		ctx := context.Background()
		shutdownHTTP, err := Setup(ctx, Options{
			ServiceName:      "acme-tls-http",
			ExporterEndpoint: tlsSrv.URL + "/tenant%3Fblue/",
			Protocol:         ProtocolHTTPProtobuf,
			CACert:           caPEM,
			Headers:          map[string]string{"Authorization": "Bearer tls-secret"},
		})
		require.NoError(t, err)

		_, span := otel.Tracer("esc-tracer").Start(ctx, "esc-span")
		span.End()
		counter, err := otel.Meter("esc-meter").Int64Counter("acme.esc.count")
		require.NoError(t, err)
		counter.Add(ctx, 1)
		otel.GetLoggerProvider().Logger("esc-logger").Emit(ctx, otellog.Record{})

		shutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		require.NoError(t, shutdownHTTP(shutCtx))

		mu.Lock()
		assert.True(t, escapedPaths["/tenant%3Fblue/v1/traces"], "traces must preserve escaped base path")
		assert.True(t, escapedPaths["/tenant%3Fblue/v1/logs"], "logs must preserve escaped base path")
		assert.True(t, escapedPaths["/tenant%3Fblue/v1/metrics"], "metrics must preserve escaped base path")
		mu.Unlock()

		// Verify gRPC also negotiates TLS (both via https:// and via bare host:port + ExporterInsecureSet=true)
		// even when OTEL_EXPORTER_OTLP_INSECURE=true is set in the environment.
		srvTLS := tlsSrv.TLS.Clone()
		srvTLS.NextProtos = []string{"h2"}
		tlsLn, err := tls.Listen("tcp", "127.0.0.1:0", srvTLS)
		require.NoError(t, err)
		var grpcTLSHandshakes atomic.Int32
		doneTLS := make(chan struct{})
		go func() {
			defer close(doneTLS)
			for {
				conn, aErr := tlsLn.Accept()
				if aErr != nil {
					return
				}
				go func(c net.Conn) {
					defer func() { _ = c.Close() }()
					if tc, ok := c.(*tls.Conn); ok {
						_ = tc.SetDeadline(time.Now().Add(2 * time.Second))
						if tc.HandshakeContext(context.Background()) == nil {
							grpcTLSHandshakes.Add(1)
						}
					}
				}(conn)
			}
		}()
		t.Cleanup(func() {
			_ = tlsLn.Close()
			<-doneTLS
		})

		for _, gOpts := range []Options{
			{
				ServiceName:      "acme-grpc-https",
				ExporterEndpoint: "https://" + tlsLn.Addr().String(),
				Protocol:         ProtocolGRPC,
				CACert:           caPEM,
			},
			{
				ServiceName:         "acme-grpc-explicit-false",
				ExporterEndpoint:    tlsLn.Addr().String(),
				Protocol:            ProtocolGRPC,
				ExporterInsecure:    false,
				ExporterInsecureSet: true,
				CACert:              caPEM,
			},
		} {
			sh, sErr := Setup(ctx, gOpts)
			require.NoError(t, sErr)
			_, gs := otel.Tracer("grpc-tls").Start(ctx, "span")
			gs.End()
			gCtx, gCancel := context.WithTimeout(ctx, 800*time.Millisecond)
			_ = sh(gCtx)
			gCancel()
		}
		assert.GreaterOrEqual(t, grpcTLSHandshakes.Load(), int32(2), "both https:// and explicit false gRPC setups must negotiate TLS")
	})
}

func BenchmarkNormalizeEndpoint(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = NormalizeEndpoint("https://otel.example.com:8443/collector", false)
	}
}

func BenchmarkParseHeadersEnv(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = ParseHeadersEnv("X-Tenant=platform,Authorization=Bearer%20tok")
	}
}

func BenchmarkIsDisabled(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = IsDisabled(nil, "ACME")
	}
}
