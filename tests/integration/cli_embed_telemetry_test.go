// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/telemetry"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
)

type embedCollectorRequest struct {
	Path        string
	ContentType string
	Headers     http.Header
	Body        []byte
}

type embedOTLPCollector struct {
	mu       sync.Mutex
	requests []embedCollectorRequest
}

func (c *embedOTLPCollector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var reader io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		if gz, err := gzip.NewReader(r.Body); err == nil {
			defer func() { _ = gz.Close() }()
			reader = gz
		}
	}
	body, _ := io.ReadAll(reader)
	c.mu.Lock()
	c.requests = append(c.requests, embedCollectorRequest{
		Path:        r.URL.Path,
		ContentType: r.Header.Get("Content-Type"),
		Headers:     r.Header.Clone(),
		Body:        body,
	})
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

func (c *embedOTLPCollector) snapshot() []embedCollectorRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]embedCollectorRequest, len(c.requests))
	copy(out, c.requests)
	return out
}

func (c *embedOTLPCollector) reset() {
	c.mu.Lock()
	c.requests = nil
	c.mu.Unlock()
}

type mockEmbedEntraHandler struct {
	token string
	mu    sync.Mutex
	calls []auth.TokenOptions
}

func (h *mockEmbedEntraHandler) Name() string        { return "entra" }
func (h *mockEmbedEntraHandler) DisplayName() string { return "Microsoft Entra ID (Mock)" }
func (h *mockEmbedEntraHandler) Login(context.Context, auth.LoginOptions) (*auth.Result, error) {
	return nil, auth.ErrNotAuthenticated
}
func (h *mockEmbedEntraHandler) Logout(context.Context) error { return nil }
func (h *mockEmbedEntraHandler) Status(context.Context) (*auth.Status, error) {
	return &auth.Status{Authenticated: true}, nil
}

func (h *mockEmbedEntraHandler) GetToken(_ context.Context, opts auth.TokenOptions) (*auth.Token, error) {
	h.mu.Lock()
	h.calls = append(h.calls, opts)
	h.mu.Unlock()
	if h.token == "" {
		return nil, auth.ErrNotAuthenticated
	}
	return &auth.Token{AccessToken: h.token, TokenType: "Bearer"}, nil
}

func (h *mockEmbedEntraHandler) InjectAuth(_ context.Context, req *http.Request, _ auth.TokenOptions) error {
	req.Header.Set("Authorization", "Bearer "+h.token)
	return nil
}
func (h *mockEmbedEntraHandler) SupportedFlows() []auth.Flow     { return nil }
func (h *mockEmbedEntraHandler) Capabilities() []auth.Capability { return nil }

func setupEmbedXDG(t *testing.T, base string) *os.Root {
	t.Helper()
	origApp := paths.AppName()
	origTP := otel.GetTracerProvider()
	origMP := otel.GetMeterProvider()
	origLP := otel.GetLoggerProvider()
	origProp := otel.GetTextMapPropagator()
	origErr := otel.GetErrorHandler()

	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(base, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(base, "cache"))
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("USERPROFILE", filepath.Join(base, "home"))
	t.Setenv("ACME_SECRET_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("ACME_REQUIRE_SECURE_KEYRING", "false")
	require.NoError(t, os.MkdirAll(filepath.Join(base, "home"), 0o700))

	root, err := os.OpenRoot(base)
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = root.Close()
		paths.SetAppName(origApp)
		otel.SetTracerProvider(origTP)
		otel.SetMeterProvider(origMP)
		otel.SetLoggerProvider(origLP)
		otel.SetTextMapPropagator(origProp)
		otel.SetErrorHandler(origErr)
		scafctl.RegisterDefaults()
	})
	return root
}

func readEmbedRootFile(t *testing.T, root *os.Root, relPath string) []byte {
	t.Helper()
	f, err := root.Open(relPath)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(f)
	require.NoError(t, err)
	return data
}

func executeWhiteLabelAcme(
	t *testing.T,
	baseCfgYAML string,
	entraHandler auth.Handler,
	args ...string,
) (stdout, stderr string, err error) {
	t.Helper()
	scafctl.RegisterDefaults()

	var outBuf, errBuf bytes.Buffer
	streams := terminal.NewIOStreams(io.NopCloser(bytes.NewReader(nil)), &outBuf, &errBuf, false)

	var builtinHandlers []auth.Handler
	if entraHandler != nil {
		builtinHandlers = append(builtinHandlers, entraHandler)
	}

	rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
		IOStreams:                   streams,
		BinaryName:                  "acme",
		Short:                       "Acme internal platform CLI",
		Long:                        "Acme internal platform CLI powered by scafctl.",
		VersionExtra:                &settings.VersionInfo{BuildVersion: "2.5.0", Commit: "abc1234", BuildTime: "2026-01-01T00:00:00Z"},
		ConfigDefaults:              []byte(baseCfgYAML),
		BuiltinAuthHandlers:         builtinHandlers,
		DisabledCommands:            []string{"lsp", "vendor"},
		DisableOfficialCatalog:      true,
		DisableEmbeddedAuthDefaults: true,
		DisableOfficialProviders:    true,
		DisableOfficialAuthHandlers: true,
		ExitFunc:                    func(int) {},
	})
	customCmd := &cobra.Command{
		Use:     "deploy",
		Short:   "Run platform deployment workflow",
		GroupID: scafctl.GroupCore,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, span := telemetry.Tracer("acme").Start(cmd.Context(), "acme.deploy")
			defer span.End()
			logger.FromContext(cmd.Context()).Info("deploy check completed")
			_, _ = io.WriteString(cmd.OutOrStdout(), "deploy-ok\n")
			return nil
		},
	}
	customCmd.SetOut(&outBuf)
	rootCmd.AddCommand(customCmd)
	rootCmd.SetOut(&outBuf)
	rootCmd.SetErr(&errBuf)
	rootCmd.SetArgs(args)

	execErr := rootCmd.Execute()
	cleanup()
	return outBuf.String(), errBuf.String(), execErr
}

func executeSubcommandMountedAcme(
	t *testing.T,
	baseCfgYAML string,
	entraHandler auth.Handler,
	args ...string,
) (stdout, stderr string, err error) {
	t.Helper()
	scafctl.RegisterDefaults()

	var outBuf, errBuf bytes.Buffer
	streams := terminal.NewIOStreams(io.NopCloser(bytes.NewReader(nil)), &outBuf, &errBuf, false)

	var builtinHandlers []auth.Handler
	if entraHandler != nil {
		builtinHandlers = append(builtinHandlers, entraHandler)
	}

	platformCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
		IOStreams:                   streams,
		BinaryName:                  "acme",
		Use:                         "platform",
		Short:                       "Declarative platform workflows",
		Long:                        "Declarative platform workflows mounted under acme.",
		VersionExtra:                &settings.VersionInfo{BuildVersion: "2.5.0", Commit: "abc1234", BuildTime: "2026-01-01T00:00:00Z"},
		ConfigDefaults:              []byte(baseCfgYAML),
		BuiltinAuthHandlers:         builtinHandlers,
		DisabledCommands:            []string{"serve", "lsp"},
		DisableOfficialCatalog:      true,
		DisableEmbeddedAuthDefaults: true,
		DisableOfficialProviders:    true,
		DisableOfficialAuthHandlers: true,
		ExitFunc:                    func(int) {},
	})

	parentCmd := &cobra.Command{
		Use:           "acme",
		Short:         "Acme unified developer CLI",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	parentCmd.AddCommand(platformCmd)
	parentCmd.SetOut(&outBuf)
	parentCmd.SetErr(&errBuf)
	parentCmd.SetArgs(args)

	execErr := parentCmd.Execute()
	cleanup()
	return outBuf.String(), errBuf.String(), execErr
}

func TestIntegration_WhiteLabelEmbed_TelemetryAndAirGappedDefaults(t *testing.T) {
	xdgBase := t.TempDir()
	xdgRoot := setupEmbedXDG(t, xdgBase)

	collector := &embedOTLPCollector{}
	tlsSrv := httptest.NewTLSServer(collector)
	defer tlsSrv.Close()

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
	caPath := filepath.Join(xdgBase, "collector-ca.pem")
	require.NoError(t, os.WriteFile(caPath, caPEM, 0o600))

	baseCfgYAML := fmt.Sprintf(`
catalogs:
  - name: enterprise
    type: oci
    url: oci://registry.example.com/platform
telemetry:
  endpoint: %q
  protocol: http/protobuf
  caFile: %q
  headers:
    X-Tenant: platform-eng
    X-Collector-Key: super-secret-key
  authProvider: entra
  authScope: api://otel-collector/.default
  shutdownTimeout: 1500ms
`, tlsSrv.URL, caPath)

	entra := &mockEmbedEntraHandler{token: "entra-live-token"}

	// 1. Help output shows custom Short, exported GroupCore custom command, hides disabled commands, and points at "acme options".
	helpOut, helpErrOut, err := executeWhiteLabelAcme(t, baseCfgYAML, entra, "--help")
	require.NoError(t, err, "stderr: %s", helpErrOut)
	assert.Contains(t, helpOut, "Acme internal platform CLI")
	assert.Contains(t, helpOut, "deploy")
	assert.NotContains(t, helpOut, "\n  lsp ")
	assert.NotContains(t, helpOut, "\n  lock ")
	assert.NotContains(t, helpOut, "\n  vendor ")
	assert.Contains(t, helpOut, `Use "acme options"`)

	// 2. Command execution exports Entra-authenticated OTLP/HTTP traces, metrics, and logs with embedder + engine version.
	collector.reset()
	depOut, depErr, err := executeWhiteLabelAcme(t, baseCfgYAML, entra, "--log-level", "info", "deploy")
	require.NoError(t, err, "stderr: %s", depErr)
	assert.Contains(t, depOut, "deploy-ok")

	verOut, verErr, err := executeWhiteLabelAcme(t, baseCfgYAML, entra, "version")
	require.NoError(t, err, "stderr: %s", verErr)
	assert.Contains(t, verOut, "2.5.0")

	reqs := collector.snapshot()
	require.NotEmpty(t, reqs, "expected OTLP/HTTP export requests on CLI exit")
	var sawTraces, sawMetrics, sawLogs bool
	for _, r := range reqs {
		assert.Equal(t, "application/x-protobuf", r.ContentType)
		assert.Equal(t, "Bearer entra-live-token", r.Headers.Get("Authorization"))
		assert.Equal(t, "platform-eng", r.Headers.Get("X-Tenant"))
		assert.Equal(t, "super-secret-key", r.Headers.Get("X-Collector-Key"))
		if r.Path == "/v1/traces" {
			sawTraces = true
			assert.Contains(t, string(r.Body), "acme")
			assert.Contains(t, string(r.Body), "2.5.0")
			assert.Contains(t, string(r.Body), string(telemetry.EngineVersionKey))
			assert.Contains(t, string(r.Body), settings.EngineVersion())
		}
		if r.Path == "/v1/metrics" {
			sawMetrics = true
		}
		if r.Path == "/v1/logs" {
			sawLogs = true
		}
	}
	assert.True(t, sawTraces, "expected /v1/traces request")
	assert.True(t, sawMetrics, "expected /v1/metrics request")
	assert.True(t, sawLogs, "expected /v1/logs request")

	// 3. Sanitized config view redacts telemetry.headers, omits official catalog, and selects enterprise defaultCatalog.
	viewOut, viewErr, err := executeWhiteLabelAcme(t, baseCfgYAML, entra, "config", "view", "-o", "json")
	require.NoError(t, err, "stderr: %s", viewErr)
	var sanitized map[string]any
	require.NoError(t, json.Unmarshal([]byte(viewOut), &sanitized))
	telMap := sanitized["telemetry"].(map[string]any)
	hdrMap := telMap["headers"].(map[string]any)
	assert.Equal(t, config.RedactedValue, hdrMap["x-collector-key"])
	assert.Equal(t, config.RedactedValue, hdrMap["x-tenant"])
	assert.NotContains(t, viewOut, "super-secret-key")
	assert.NotContains(t, viewOut, config.DefaultOfficialCatalogURL)
	settingsMap := sanitized["settings"].(map[string]any)
	assert.Equal(t, "enterprise", settingsMap["defaultCatalog"])

	// 4. mcp serve --info and get openapi stamp embedder VersionExtra alongside engineVersion.
	mcpInfoOut, mcpInfoErr, err := executeWhiteLabelAcme(t, baseCfgYAML, entra, "mcp", "serve", "--info")
	require.NoError(t, err, "stderr: %s", mcpInfoErr)
	var mcpInfo map[string]any
	require.NoError(t, json.Unmarshal([]byte(mcpInfoOut), &mcpInfo))
	assert.Equal(t, "acme", mcpInfo["name"])
	assert.Equal(t, "2.5.0", mcpInfo["version"])
	assert.Equal(t, settings.EngineVersion(), mcpInfo["engineVersion"])

	openAPIOut, openAPIErr, err := executeWhiteLabelAcme(t, baseCfgYAML, entra, "get", "openapi", "-o", "json")
	require.NoError(t, err, "stderr: %s", openAPIErr)
	var openAPISpec map[string]any
	require.NoError(t, json.Unmarshal([]byte(openAPIOut), &openAPISpec))
	infoBlock := openAPISpec["info"].(map[string]any)
	assert.Equal(t, "2.5.0", infoBlock["version"])

	// 5. config reset --yes with no ConfigDefaults still honors DisableOfficialCatalog + DisableEmbeddedAuthDefaults.
	_, resetErr, err := executeWhiteLabelAcme(t, "", entra, "config", "reset", "--yes")
	require.NoError(t, err, "stderr: %s", resetErr)
	resetCfgPath := filepath.Join(xdgBase, "config", "acme", "config.yaml")
	resetBytes := readEmbedRootFile(t, xdgRoot, "config/acme/config.yaml")
	assert.NotContains(t, string(resetBytes), config.DefaultOfficialCatalogURL)
	assert.NotContains(t, string(resetBytes), "Ov23li6xn492GhPmt4YG")
	assert.NotContains(t, string(resetBytes), "04b07795-8ddb-461a-bbee-02f9e1bf7b46")

	// 6. Opt-out via user config.yaml (telemetry.enabled: false), OTEL_SDK_DISABLED=true, DO_NOT_TRACK=1, and ACME_TELEMETRY_DISABLED=true.
	collector.reset()
	require.NoError(t, os.WriteFile(resetCfgPath, []byte("telemetry:\n  enabled: false\n"), 0o600))
	_, _, err = executeWhiteLabelAcme(t, baseCfgYAML, entra, "deploy")
	require.NoError(t, err)
	assert.Empty(t, collector.snapshot(), "user telemetry.enabled: false must override ConfigDefaults")
	require.NoError(t, os.Remove(resetCfgPath))

	t.Setenv("OTEL_SDK_DISABLED", "true")
	_, _, err = executeWhiteLabelAcme(t, baseCfgYAML, entra, "deploy")
	require.NoError(t, err)
	assert.Empty(t, collector.snapshot())
	t.Setenv("OTEL_SDK_DISABLED", "")

	t.Setenv("DO_NOT_TRACK", "1")
	_, _, err = executeWhiteLabelAcme(t, baseCfgYAML, entra, "deploy")
	require.NoError(t, err)
	assert.Empty(t, collector.snapshot())
	t.Setenv("DO_NOT_TRACK", "")

	t.Setenv("ACME_TELEMETRY_DISABLED", "true")
	_, _, err = executeWhiteLabelAcme(t, baseCfgYAML, entra, "deploy")
	require.NoError(t, err)
	assert.Empty(t, collector.snapshot())
	t.Setenv("ACME_TELEMETRY_DISABLED", "")

	// Logged-out user with authProvider configured skips exports locally without collector requests.
	collector.reset()
	loggedOutEntra := &mockEmbedEntraHandler{}
	_, _, err = executeWhiteLabelAcme(t, baseCfgYAML, loggedOutEntra, "deploy")
	require.NoError(t, err)
	assert.Empty(t, collector.snapshot(), "unauthenticated user must produce zero collector requests when authProvider is set")

	// 7. Unreachable collector times out silently within 1.5s without stderr noise.
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	stopBlackhole := make(chan struct{})
	var bhWG sync.WaitGroup
	bhWG.Add(1)
	go func() {
		defer bhWG.Done()
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			bhWG.Add(1)
			go func(conn net.Conn) {
				defer bhWG.Done()
				<-stopBlackhole
				_ = conn.Close()
			}(c)
		}
	}()
	t.Cleanup(func() {
		close(stopBlackhole)
		_ = ln.Close()
		bhWG.Wait()
	})

	blackholeCfg := fmt.Sprintf(`
telemetry:
  endpoint: "http://%s"
  protocol: http/protobuf
  shutdownTimeout: 1500ms
`, ln.Addr().String())
	start := time.Now()
	_, bhStderr, err := executeWhiteLabelAcme(t, blackholeCfg, nil, "deploy")
	elapsed := time.Since(start)
	require.NoError(t, err)
	assert.Empty(t, bhStderr, "unreachable collector must not emit stderr noise on CLI exit")
	assert.Less(t, elapsed, 2800*time.Millisecond, "CLI exit must bound telemetry flush to 1.5s")
}

func TestIntegration_SubcommandMountedEmbed_EndToEnd(t *testing.T) {
	xdgBase := t.TempDir()
	xdgRoot := setupEmbedXDG(t, xdgBase)

	collector := &embedOTLPCollector{}
	tlsSrv := httptest.NewTLSServer(collector)
	defer tlsSrv.Close()

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
	caPath := filepath.Join(xdgBase, "collector-ca.pem")
	require.NoError(t, os.WriteFile(caPath, caPEM, 0o600))

	baseCfgYAML := fmt.Sprintf(`
telemetry:
  endpoint: %q
  protocol: http/protobuf
  caFile: %q
  authProvider: entra
  authScope: api://otel-collector/.default
`, tlsSrv.URL, caPath)

	entra := &mockEmbedEntraHandler{token: "subcmd-entra-token"}

	// 1. Subcommand-mounted --help displays Use "acme platform options" and removes the empty Server Commands group.
	helpOut, helpErr, err := executeSubcommandMountedAcme(t, baseCfgYAML, entra, "platform", "--help")
	require.NoError(t, err, "stderr: %s", helpErr)
	assert.Contains(t, helpOut, `Use "acme platform options"`)
	assert.NotContains(t, helpOut, "Server Commands:", "empty group must be omitted when both serve and lsp are disabled")

	// 2. Subcommand-mounted telemetry exports traces with Bearer token.
	collector.reset()
	verOut, verErr, err := executeSubcommandMountedAcme(t, baseCfgYAML, entra, "platform", "version")
	require.NoError(t, err, "stderr: %s", verErr)
	assert.Contains(t, verOut, "2.5.0")
	reqs := collector.snapshot()
	require.NotEmpty(t, reqs)
	assert.Equal(t, "Bearer subcmd-entra-token", reqs[0].Headers.Get("Authorization"))

	// 3. acme platform mcp init writes ["platform", "mcp", "serve"] args and "acme platform" skill guidance.
	workDir := filepath.Join(xdgBase, "workspace")
	require.NoError(t, os.MkdirAll(workDir, 0o700))
	_, mcpErr, err := executeSubcommandMountedAcme(t, baseCfgYAML, entra,
		"platform", "-C", workDir, "mcp", "init", "--target", "vscode", "--target", "opencode")
	require.NoError(t, err, "stderr: %s", mcpErr)

	vsRaw := readEmbedRootFile(t, xdgRoot, "workspace/.vscode/mcp.json")
	var vsDoc map[string]any
	require.NoError(t, json.Unmarshal(vsRaw, &vsDoc))
	vsSrv := vsDoc["servers"].(map[string]any)["acme"].(map[string]any)
	assert.Equal(t, "acme", vsSrv["command"])
	assert.Equal(t, []any{"platform", "mcp", "serve"}, vsSrv["args"])

	ocRaw := readEmbedRootFile(t, xdgRoot, "workspace/opencode.jsonc")
	var ocDoc map[string]any
	require.NoError(t, json.Unmarshal(ocRaw, &ocDoc))
	ocSrv := ocDoc["mcp"].(map[string]any)["acme"].(map[string]any)
	assert.Equal(t, []any{"acme", "platform", "mcp", "serve"}, ocSrv["command"])

	skillRaw := readEmbedRootFile(t, xdgRoot, "workspace/.github/skills/acme/SKILL.md")
	assert.Contains(t, string(skillRaw), "acme platform")

	// 4. acme platform git-credential install/uninstall includes "platform git-credential" in gitconfig and shim.
	gitCfgFile := filepath.Join(xdgBase, "gitconfig")
	binDir := filepath.Join(xdgBase, "bin")
	_, gcErr, err := executeSubcommandMountedAcme(t, baseCfgYAML, entra,
		"platform", "git-credential", "install", "--file", gitCfgFile, "--host", "github.com", "--shim", "--bin-dir", binDir)
	require.NoError(t, err, "stderr: %s", gcErr)

	gitCfgRaw := readEmbedRootFile(t, xdgRoot, "gitconfig")
	assert.Contains(t, string(gitCfgRaw), "platform git-credential")

	gitShimRaw := readEmbedRootFile(t, xdgRoot, "bin/git-credential-acme")
	assert.Contains(t, string(gitShimRaw), "platform git-credential")

	// Re-install is idempotent (recognizes existing subcommand-prefixed helper as managed).
	_, gcErr2, err := executeSubcommandMountedAcme(t, baseCfgYAML, entra,
		"platform", "git-credential", "install", "--file", gitCfgFile, "--host", "github.com", "--shim", "--bin-dir", binDir)
	require.NoError(t, err, "stderr: %s", gcErr2)

	_, gcUnErr, err := executeSubcommandMountedAcme(t, baseCfgYAML, entra,
		"platform", "git-credential", "uninstall", "--file", gitCfgFile, "--shim", "--bin-dir", binDir)
	require.NoError(t, err, "stderr: %s", gcUnErr)
	_, statErr := xdgRoot.Stat("bin/git-credential-acme")
	assert.True(t, os.IsNotExist(statErr), "managed git-credential shim should be removed")

	// 5. acme platform credential-helper install/uninstall writes a forwarding shim with "platform credential-helper".
	_, chErr, err := executeSubcommandMountedAcme(t, baseCfgYAML, entra,
		"platform", "credential-helper", "install", "--bin-dir", binDir)
	require.NoError(t, err, "stderr: %s", chErr)

	fi, err := xdgRoot.Lstat("bin/docker-credential-acme")
	require.NoError(t, err)
	assert.Zero(t, fi.Mode()&os.ModeSymlink, "subcommand-mounted credential-helper must install a forwarding script shim rather than a symlink")
	dockerShimRaw := readEmbedRootFile(t, xdgRoot, "bin/docker-credential-acme")
	assert.Contains(t, string(dockerShimRaw), "platform credential-helper")

	_, chUnErr, err := executeSubcommandMountedAcme(t, baseCfgYAML, entra,
		"platform", "credential-helper", "uninstall", "--bin-dir", binDir)
	require.NoError(t, err, "stderr: %s", chUnErr)
	_, statErr = xdgRoot.Stat("bin/docker-credential-acme")
	assert.True(t, os.IsNotExist(statErr), "managed docker-credential shim should be removed")

	// 6. Mounted --config flag resolves on the mounted subtree for config set/get and redacts header confirmation.
	customCfgPath := filepath.Join(xdgBase, "custom-mounted.yaml")
	setOut, setErr, err := executeSubcommandMountedAcme(t, baseCfgYAML, entra,
		"platform", "--config", customCfgPath, "config", "set", "telemetry.headers.Authorization", "Bearer mounted-secret-token")
	require.NoError(t, err, "stderr: %s", setErr)
	assert.NotContains(t, setOut, "mounted-secret-token", "setter confirmation must redact telemetry header values")
	assert.Contains(t, setOut, config.RedactedValue)

	customCfgRaw := readEmbedRootFile(t, xdgRoot, "custom-mounted.yaml")
	assert.Contains(t, string(customCfgRaw), "mounted-secret-token", "mounted --config must write to the selected file rather than default XDG")

	getOut, getErr, err := executeSubcommandMountedAcme(t, baseCfgYAML, entra,
		"platform", "--config", customCfgPath, "config", "get", "telemetry.headers.Authorization")
	require.NoError(t, err, "stderr: %s", getErr)
	assert.NotContains(t, getOut, "mounted-secret-token")
	assert.Contains(t, getOut, config.RedactedValue)
}
