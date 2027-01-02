// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newProviderTestCtx creates context with writer and logger for provider tests.
func newProviderTestCtx(t testing.TB) context.Context {
	t.Helper()
	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	lgr := logger.GetNoopLogger()
	ctx = logger.WithLogger(ctx, lgr)
	return ctx
}

// ── ProviderOptions.Run error paths ───────────────────────────────────────────

// TestProviderOptions_Run_ProviderNotFound verifies that an unknown provider
// name returns a "not found" error.
func TestProviderOptions_Run_ProviderNotFound(t *testing.T) {
	ctx := newProviderTestCtx(t)

	opts := &ProviderOptions{
		IOStreams:    terminal.NewIOStreams(nil, nil, nil, false),
		CliParams:    settings.NewCliParams(),
		ProviderName: "this-provider-does-not-exist-xyz123",
	}
	opts.Output = "json"

	err := opts.Run(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
}

func TestProviderOptions_Run_ExitCodes(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	t.Run("version pin miss in cache exits InvalidInput", func(t *testing.T) {
		ctx := newProviderTestCtx(t)
		opts := &ProviderOptions{
			IOStreams:     terminal.NewIOStreams(nil, nil, nil, false),
			CliParams:     settings.NewCliParams(),
			ProviderName:  "exec",
			PluginVersion: "99.99.99",
		}
		opts.Output = "json"

		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})

	t.Run("cold-cache official provider fetch failure preserves error and exits CatalogError", func(t *testing.T) {
		unreachSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		t.Cleanup(unreachSrv.Close)
		host := strings.TrimPrefix(unreachSrv.URL, "http://")

		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "offline", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/providers", Insecure: true},
			},
		}
		var errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &errBuf, false)
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		w := writer.New(ioStreams, cliParams)
		ctx := settings.IntoContext(context.Background(), cliParams)
		ctx = writer.WithWriter(ctx, w)
		ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
		ctx = config.WithConfig(ctx, appCfg)
		ctx = official.WithRegistry(ctx, official.NewRegistry())

		opts := &ProviderOptions{
			BinaryName:   "mycli",
			IOStreams:    ioStreams,
			CliParams:    cliParams,
			ProviderName: "hcl",
		}
		opts.Output = "json"

		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "unreachable")
		assert.Contains(t, err.Error(), "mycli plugins install")
		assert.NotContains(t, err.Error(), `provider "hcl" not found`)
	})

	t.Run("invalid signature policy during official provider fetch exits ConfigError", func(t *testing.T) {
		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{
					Mode: "invalid-mode",
				},
			},
		}
		ctx := config.WithConfig(official.WithRegistry(newProviderTestCtx(t), official.NewRegistry()), appCfg)

		opts := &ProviderOptions{
			IOStreams:    terminal.NewIOStreams(nil, nil, nil, false),
			CliParams:    settings.NewCliParams(),
			ProviderName: "hcl",
		}
		opts.Output = "json"

		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
	})

	t.Run("warm cache does not bypass signature policy or enforce mode on official provider", func(t *testing.T) {
		cacheRoot := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cacheRoot)

		// Pre-populate warm plugin cache for "hcl" under mycli's cache directory.
		c := plugin.NewCache(filepath.Join(cacheRoot, "mycli", "plugins"))
		_, err := c.Put("hcl", "1.0.0", plugin.CurrentPlatform(), []byte("not-a-valid-plugin-binary"))
		require.NoError(t, err)

		unreachSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		t.Cleanup(unreachSrv.Close)
		host := strings.TrimPrefix(unreachSrv.URL, "http://")

		// Enforce mode skips unverified cache reads and must NOT fall back to RegisterCachedPlugin.
		enforceCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "offline", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/providers", Insecure: true},
			},
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{
					Mode:              "enforce",
					TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
					TrustedIdentities: []string{"https://github.com/oakwood-commons/*"},
				},
			},
		}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &bytes.Buffer{}, false)
		ctx := settings.IntoContext(context.Background(), cliParams)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
		ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
		ctx = config.WithConfig(ctx, enforceCfg)
		ctx = official.WithRegistry(ctx, official.NewRegistry())

		opts := &ProviderOptions{
			BinaryName:   "mycli",
			IOStreams:    ioStreams,
			CliParams:    cliParams,
			ProviderName: "hcl",
		}
		opts.Output = "json"

		runErr := opts.Run(ctx)
		require.Error(t, runErr)
		assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(runErr))
		assert.Contains(t, runErr.Error(), "unreachable", "must report catalog unreachable rather than spawning unverified cache")
	})

	t.Run("corrupt cached non-official plugin exits CatalogError with and without version pin", func(t *testing.T) {
		cacheRoot := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cacheRoot)

		c := plugin.NewCache(filepath.Join(cacheRoot, settings.CliBinaryName, "plugins"))
		_, err := c.Put("corrupt-cached-prov", "1.0.0", plugin.CurrentPlatform(), []byte("not-an-executable-binary"))
		require.NoError(t, err)

		for _, ver := range []string{"", "1.0.0"} {
			ctx := newProviderTestCtx(t)
			opts := &ProviderOptions{
				IOStreams:     terminal.NewIOStreams(nil, nil, nil, false),
				CliParams:     settings.NewCliParams(),
				ProviderName:  "corrupt-cached-prov",
				PluginVersion: ver,
			}
			opts.Output = "json"

			runErr := opts.Run(ctx)
			require.Error(t, runErr)
			assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(runErr), "PluginVersion=%q", ver)
		}
	})
}

// TestProviderOptions_Run_InvalidOnConflict verifies that an invalid --on-conflict
// value returns an error after finding a valid provider.
func TestProviderOptions_Run_InvalidOnConflict(t *testing.T) {
	ctx := newProviderTestCtx(t)

	opts := &ProviderOptions{
		IOStreams:    terminal.NewIOStreams(nil, nil, nil, false),
		CliParams:    settings.NewCliParams(),
		ProviderName: "message",
		OnConflict:   "not-a-valid-strategy",
		InputParams:  []string{"message=hello"},
	}
	opts.Output = "json"

	err := opts.Run(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --on-conflict value")
}

// TestProviderOptions_Run_MessageProvider verifies the message provider runs successfully.
func TestProviderOptions_Run_MessageProvider(t *testing.T) {
	ctx := newProviderTestCtx(t)

	var out bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &out, &out, false)
	opts := &ProviderOptions{
		IOStreams:    ioStreams,
		CliParams:    settings.NewCliParams(),
		ProviderName: "message",
		InputParams:  []string{"message=hello"},
	}
	opts.Output = "json"

	err := opts.Run(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, out.String(), "message provider should produce output")
}

// ── resolveCapability tests ────────────────────────────────────────────────────

// TestResolveCapability_Default returns first capability when Capability is empty.
func TestResolveCapability_Default(t *testing.T) {
	t.Parallel()

	opts := &ProviderOptions{}
	desc := &provider.Descriptor{
		Name:         "test-provider",
		Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityTransform},
	}

	capability, err := opts.resolveCapability(desc, nil)
	require.NoError(t, err)
	assert.Equal(t, provider.CapabilityFrom, capability)
}

// TestResolveCapability_Explicit requests a specific valid capability.
func TestResolveCapability_Explicit(t *testing.T) {
	t.Parallel()

	opts := &ProviderOptions{
		Capability: "transform",
	}
	desc := &provider.Descriptor{
		Name:         "test-provider",
		Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityTransform},
	}

	capability, err := opts.resolveCapability(desc, nil)
	require.NoError(t, err)
	assert.Equal(t, provider.CapabilityTransform, capability)
}

// TestResolveCapability_ExplicitNotSupported requests a capability the provider lacks.
func TestResolveCapability_ExplicitNotSupported(t *testing.T) {
	t.Parallel()

	opts := &ProviderOptions{
		Capability: "action",
	}
	desc := &provider.Descriptor{
		Name:         "test-provider",
		Capabilities: []provider.Capability{provider.CapabilityFrom}, // no action
	}

	_, err := opts.resolveCapability(desc, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not support capability")
}

// TestResolveCapability_Invalid requests a completely invalid capability name.
func TestResolveCapability_Invalid(t *testing.T) {
	t.Parallel()

	opts := &ProviderOptions{
		Capability: "not-a-real-capability",
	}
	desc := &provider.Descriptor{
		Name:         "test-provider",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}

	_, err := opts.resolveCapability(desc, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid capability")
}

// TestResolveCapability_NoCapabilities errors when no capabilities are declared.
func TestResolveCapability_NoCapabilities(t *testing.T) {
	t.Parallel()

	opts := &ProviderOptions{}
	desc := &provider.Descriptor{
		Name:         "test-provider",
		Capabilities: nil, // empty
	}

	_, err := opts.resolveCapability(desc, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "declares no capabilities")
}

// TestResolveCapability_WriteOpAutoEscalates verifies auto-escalation to action
// when the operation is a write operation and the provider supports action.
func TestResolveCapability_WriteOpAutoEscalates(t *testing.T) {
	t.Parallel()

	opts := &ProviderOptions{}
	desc := &provider.Descriptor{
		Name:            "test-provider",
		Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		WriteOperations: []string{"create_issue", "delete_issue"},
	}
	inputs := map[string]any{"operation": "create_issue"}

	capability, err := opts.resolveCapability(desc, inputs)
	require.NoError(t, err)
	assert.Equal(t, provider.CapabilityAction, capability)
}

// TestResolveCapability_WriteOpNoActionCap falls through to default when
// provider does not support the action capability.
func TestResolveCapability_WriteOpNoActionCap(t *testing.T) {
	t.Parallel()

	opts := &ProviderOptions{}
	desc := &provider.Descriptor{
		Name:            "test-provider",
		Capabilities:    []provider.Capability{provider.CapabilityFrom},
		WriteOperations: []string{"create_issue"},
	}
	inputs := map[string]any{"operation": "create_issue"}

	capability, err := opts.resolveCapability(desc, inputs)
	require.NoError(t, err)
	assert.Equal(t, provider.CapabilityFrom, capability, "should fall back to first capability")
}

// TestResolveCapability_ReadOpNoEscalation verifies no escalation for read ops.
func TestResolveCapability_ReadOpNoEscalation(t *testing.T) {
	t.Parallel()

	opts := &ProviderOptions{}
	desc := &provider.Descriptor{
		Name:            "test-provider",
		Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		WriteOperations: []string{"create_issue"},
	}
	inputs := map[string]any{"operation": "list_issues"}

	capability, err := opts.resolveCapability(desc, inputs)
	require.NoError(t, err)
	assert.Equal(t, provider.CapabilityFrom, capability, "read ops should not escalate")
}

// ── Benchmarks ────────────────────────────────────────────────────────────────

// ── redactSensitiveFields tests ───────────────────────────────────────────────

func TestProviderOptions_redactSensitiveFields(t *testing.T) {
	t.Parallel()

	t.Run("redacts_matching_fields", func(t *testing.T) {
		t.Parallel()
		opts := &ProviderOptions{}
		output := map[string]any{
			"data": map[string]any{
				"password": "secret123",
				"token":    "abc-xyz",
				"name":     "visible",
			},
		}
		opts.redactSensitiveFields(output, []string{"password", "token"})
		data := output["data"].(map[string]any)
		assert.Equal(t, "[REDACTED]", data["password"])
		assert.Equal(t, "[REDACTED]", data["token"])
		assert.Equal(t, "visible", data["name"])
	})

	t.Run("no_data_key_is_noop", func(t *testing.T) {
		t.Parallel()
		opts := &ProviderOptions{}
		output := map[string]any{
			"status": "ok",
		}
		opts.redactSensitiveFields(output, []string{"password"})
		assert.Equal(t, "ok", output["status"])
	})

	t.Run("data_not_map_is_noop", func(t *testing.T) {
		t.Parallel()
		opts := &ProviderOptions{}
		output := map[string]any{
			"data": "just-a-string",
		}
		opts.redactSensitiveFields(output, []string{"password"})
		assert.Equal(t, "just-a-string", output["data"])
	})

	t.Run("missing_sensitive_field_is_noop", func(t *testing.T) {
		t.Parallel()
		opts := &ProviderOptions{}
		output := map[string]any{
			"data": map[string]any{
				"name": "test",
			},
		}
		opts.redactSensitiveFields(output, []string{"nonexistent"})
		data := output["data"].(map[string]any)
		assert.Equal(t, "test", data["name"])
	})

	t.Run("empty_sensitive_list_is_noop", func(t *testing.T) {
		t.Parallel()
		opts := &ProviderOptions{}
		output := map[string]any{
			"data": map[string]any{
				"password": "secret",
			},
		}
		opts.redactSensitiveFields(output, nil)
		data := output["data"].(map[string]any)
		assert.Equal(t, "secret", data["password"])
	})
}

// ── Benchmarks ────────────────────────────────────────────────────────────────

func BenchmarkResolveCapability_Default(b *testing.B) {
	opts := &ProviderOptions{}
	desc := &provider.Descriptor{
		Name:         "bench-provider",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = opts.resolveCapability(desc, nil)
	}
}

func BenchmarkProviderOptions_Run_NotFound(b *testing.B) {
	ctx := newProviderTestCtx(b)
	opts := &ProviderOptions{
		IOStreams:    terminal.NewIOStreams(nil, nil, nil, false),
		CliParams:    settings.NewCliParams(),
		ProviderName: "nonexistent-provider-xyz",
	}
	opts.Output = "json"
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = opts.Run(ctx)
	}
}

// ── parseProviderInputs tests ─────────────────────────────────────────────────

func TestParseProviderInputs_Simple(t *testing.T) {
	t.Parallel()
	ctx := newProviderTestCtx(t)
	desc := &provider.Descriptor{Name: "test"}

	opts := &ProviderOptions{
		InputParams: []string{"key=value"},
	}
	inputs, err := opts.parseProviderInputs(ctx, desc)
	require.NoError(t, err)
	assert.Equal(t, "value", inputs["key"])
}

func TestParseProviderInputs_InvalidDynamicArgs(t *testing.T) {
	t.Parallel()
	ctx := newProviderTestCtx(t)
	desc := &provider.Descriptor{Name: "test"}

	opts := &ProviderOptions{
		DynamicArgs: []string{"=no-key"},
	}
	_, err := opts.parseProviderInputs(ctx, desc)
	require.Error(t, err)
}

func TestParseProviderInputs_SchemaValidation(t *testing.T) {
	t.Parallel()
	ctx := newProviderTestCtx(t)

	desc := &provider.Descriptor{
		Name: "test",
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"allowed": {Type: "string"},
			},
		},
	}

	opts := &ProviderOptions{
		InputParams: []string{"typo=value"},
	}
	_, err := opts.parseProviderInputs(ctx, desc)
	require.Error(t, err)
}

// ── logVerboseExecution tests ─────────────────────────────────────────────────

func TestLogVerboseExecution_WithInputsAndDryRun(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := settings.NewCliParams()
	cliParams.Verbose = true
	w := writer.New(ioStreams, cliParams)

	opts := &ProviderOptions{DryRun: true}
	opts.logVerboseExecution(w, provider.CapabilityFrom, map[string]any{"url": "x"})

	output := buf.String()
	assert.Contains(t, output, "from")
	assert.Contains(t, output, "url")
	assert.Contains(t, output, "dry-run")
}

func TestLogVerboseExecution_NilWriter(t *testing.T) {
	t.Parallel()
	opts := &ProviderOptions{}
	// Should not panic with nil writer
	opts.logVerboseExecution(nil, provider.CapabilityFrom, nil)
}

// ── configureExecutionContext tests ───────────────────────────────────────────

func TestConfigureExecutionContext_InvalidConflictStrategy(t *testing.T) {
	t.Parallel()
	ctx := newProviderTestCtx(t)

	opts := &ProviderOptions{
		IOStreams:  terminal.NewIOStreams(nil, nil, nil, false),
		CliParams:  settings.NewCliParams(),
		OnConflict: "invalid-strategy",
	}
	_, err := opts.configureExecutionContext(ctx, provider.CapabilityAction)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --on-conflict")
}

func TestConfigureExecutionContext_JsonOutputRedirects(t *testing.T) {
	t.Parallel()

	var outBuf, errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &ProviderOptions{
		IOStreams: ioStreams,
		CliParams: cliParams,
	}
	opts.Output = "json"

	newCtx, err := opts.configureExecutionContext(ctx, provider.CapabilityFrom)
	require.NoError(t, err)
	// The IOStreams should be set in context (verify it doesn't panic)
	assert.NotNil(t, newCtx)
}

func TestConfigureExecutionContext_OutputDir(t *testing.T) {
	t.Parallel()
	ctx := newProviderTestCtx(t)

	opts := &ProviderOptions{
		IOStreams: terminal.NewIOStreams(nil, nil, nil, false),
		CliParams: settings.NewCliParams(),
		OutputDir: t.TempDir(),
	}

	newCtx, err := opts.configureExecutionContext(ctx, provider.CapabilityAction)
	require.NoError(t, err)
	assert.NotNil(t, newCtx)
}

func TestConfigureExecutionContext_BackupEnabled(t *testing.T) {
	t.Parallel()
	ctx := newProviderTestCtx(t)

	opts := &ProviderOptions{
		IOStreams: terminal.NewIOStreams(nil, nil, nil, false),
		CliParams: settings.NewCliParams(),
		Backup:    true,
	}

	newCtx, err := opts.configureExecutionContext(ctx, provider.CapabilityFrom)
	require.NoError(t, err)
	assert.NotNil(t, newCtx)
}

// -- Verified fetcher convergence & auto-install tests ------------------------

var (
	runTestProviderOnce  sync.Once
	runTestProviderBytes []byte
	runTestProviderErr   error
)

func buildRunTestProviderBinary(t *testing.T) []byte {
	t.Helper()
	runTestProviderOnce.Do(func() {
		binName := "scafctl-run-test-provider"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		tmpDir, err := os.MkdirTemp("", "scafctl-run-prov-*")
		if err != nil {
			runTestProviderErr = err
			return
		}
		defer os.RemoveAll(tmpDir)
		binPath := filepath.Join(tmpDir, binName)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, ".")
		cmd.Dir = filepath.Join("..", "..", "..", "plugin", "testdata", "provider")
		if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
			runTestProviderErr = fmt.Errorf("building test provider binary: %w\n%s", buildErr, out)
			return
		}
		runTestProviderBytes, runTestProviderErr = os.ReadFile(binPath)
	})
	require.NoError(t, runTestProviderErr)
	require.NotEmpty(t, runTestProviderBytes)
	return runTestProviderBytes
}

type miniOCIRegistry struct {
	mu        sync.RWMutex
	blobs     map[string][]byte
	manifests map[string][]byte
	tags      map[string]map[string]string
	tamperGet bool
}

func newMiniOCIRegistry() *miniOCIRegistry {
	return &miniOCIRegistry{
		blobs:     make(map[string][]byte),
		manifests: make(map[string][]byte),
		tags:      make(map[string]map[string]string),
	}
}

func (r *miniOCIRegistry) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		switch {
		case path == "/v2/":
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(path, "/tags/list"):
			repo := strings.TrimSuffix(strings.TrimPrefix(path, "/v2/"), "/tags/list")
			r.mu.RLock()
			repoTags, ok := r.tags[repo]
			list := make([]string, 0, len(repoTags))
			for k := range repoTags {
				list = append(list, k)
			}
			r.mu.RUnlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			sort.Strings(list)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"name": repo, "tags": list})
		case strings.Contains(path, "/referrers/"):
			w.Header().Set("Content-Type", ocispec.MediaTypeImageIndex)
			_ = json.NewEncoder(w).Encode(ocispec.Index{MediaType: ocispec.MediaTypeImageIndex})
		case strings.Contains(path, "/manifests/"):
			idx := strings.LastIndex(path, "/manifests/")
			repo := strings.TrimPrefix(path[:idx], "/v2/")
			ref := path[idx+len("/manifests/"):]
			switch req.Method {
			case http.MethodHead, http.MethodGet:
				r.mu.RLock()
				dgst := ref
				if repoTags, ok := r.tags[repo]; ok {
					if mapped, found := repoTags[ref]; found {
						dgst = mapped
					}
				}
				data, ok := r.manifests[repo+":"+dgst]
				r.mu.RUnlock()
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				var probe struct {
					MediaType string `json:"mediaType"`
				}
				_ = json.Unmarshal(data, &probe)
				if probe.MediaType == "" {
					probe.MediaType = ocispec.MediaTypeImageManifest
				}
				w.Header().Set("Content-Type", probe.MediaType)
				w.Header().Set("Docker-Content-Digest", dgst)
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
				if req.Method == http.MethodGet {
					_, _ = w.Write(data)
				}
			case http.MethodPut:
				data, _ := io.ReadAll(req.Body)
				dgst := digest.FromBytes(data).String()
				r.mu.Lock()
				r.manifests[repo+":"+dgst] = data
				if r.tags[repo] == nil {
					r.tags[repo] = make(map[string]string)
				}
				if !strings.HasPrefix(ref, "sha256:") {
					r.tags[repo][ref] = dgst
				}
				r.mu.Unlock()
				w.Header().Set("Docker-Content-Digest", dgst)
				w.WriteHeader(http.StatusCreated)
			}
		case strings.Contains(path, "/blobs/uploads/") && req.Method == http.MethodPost:
			repo := strings.TrimSuffix(strings.TrimPrefix(path, "/v2/"), "/blobs/uploads/")
			w.Header().Set("Location", fmt.Sprintf("/v2/%s/blobs/uploads/u1", repo))
			w.WriteHeader(http.StatusAccepted)
		case strings.Contains(path, "/blobs/uploads/") && req.Method == http.MethodPut:
			dgst := req.URL.Query().Get("digest")
			data, _ := io.ReadAll(req.Body)
			r.mu.Lock()
			r.blobs[dgst] = data
			r.mu.Unlock()
			w.Header().Set("Docker-Content-Digest", dgst)
			w.WriteHeader(http.StatusCreated)
		case strings.Contains(path, "/blobs/"):
			idx := strings.LastIndex(path, "/blobs/")
			dgst := path[idx+len("/blobs/"):]
			r.mu.RLock()
			data, ok := r.blobs[dgst]
			tamper := r.tamperGet
			r.mu.RUnlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if tamper && req.Method == http.MethodGet && len(data) > 64 {
				corrupted := append([]byte(nil), data...)
				corrupted[0] ^= 0xff
				data = corrupted
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			w.Header().Set("Docker-Content-Digest", dgst)
			if req.Method == http.MethodGet {
				_, _ = w.Write(data)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func publishTestPluginToRegistry(t *testing.T, host, repo, name, ver string, binBytes []byte) {
	t.Helper()
	stagingCat, err := catalog.NewLocalCatalogAt(t.TempDir(), logr.Discard())
	require.NoError(t, err)

	ref := catalog.Reference{
		Kind:    catalog.ArtifactKindProvider,
		Name:    name,
		Version: semver.MustParse(ver),
	}
	_, err = stagingCat.StoreMultiPlatform(
		context.Background(),
		ref,
		[]catalog.PlatformBinary{{Platform: plugin.CurrentPlatform(), Data: binBytes}},
		catalog.NewAnnotationBuilder().Build(),
		true,
	)
	require.NoError(t, err)

	remoteCat, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Name:       "publish",
		Registry:   host,
		Repository: repo,
		Insecure:   true,
		Logger:     logr.Discard(),
	})
	require.NoError(t, err)
	_, err = remoteCat.CopyFromLocal(context.Background(), ref, stagingCat, catalog.CopyOptions{})
	require.NoError(t, err)
}

func TestProviderOptions_Run_VersionPinnedAndThirdPartyFetcherConvergence(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping provider plugin integration test in short mode")
	}
	binBytes := buildRunTestProviderBinary(t)

	ociReg := newMiniOCIRegistry()
	srv := httptest.NewTLSServer(ociReg.handler())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "https://")

	// Publish two versions of an official provider ("hcl") and a third-party
	// provider ("acme-echo") to the OCI registry.
	publishTestPluginToRegistry(t, host, "official-cat", "hcl", "0.4.0", binBytes)
	publishTestPluginToRegistry(t, host, "official-cat", "hcl", "0.5.0", binBytes)
	publishTestPluginToRegistry(t, host, "third-party-cat", "acme-echo", "1.2.0", binBytes)

	t.Run("version-pinned official provider auto-fetches missing version and isolates mycli cache", func(t *testing.T) {
		dataHome := t.TempDir()
		cacheHome := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("XDG_CACHE_HOME", cacheHome)

		appCfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: config.CatalogNameOfficial, Type: config.CatalogTypeOCI, URL: "oci://" + host + "/official-cat", Insecure: true},
			},
		}
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.Verbose = true

		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
		ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
		ctx = config.WithConfig(ctx, appCfg)
		ctx = official.WithRegistry(ctx, official.NewRegistry())

		// Pre-populate 0.4.0 in mycli's cache, then request 0.5.0 via --plugin-version:
		// must skip 0.4.0 and auto-fetch 0.5.0 from the catalog.
		mycliCache := plugin.NewCache(filepath.Join(cacheHome, "mycli", "plugins"))
		_, err := mycliCache.Put("hcl", "0.4.0", plugin.CurrentPlatform(), binBytes)
		require.NoError(t, err)

		cmd := CommandProvider(cliParams, ioStreams, "mycli/run")
		cmd.SetArgs([]string{"hcl", "--plugin-version", "0.5.0", "message=pinned"})
		require.NoError(t, cmd.ExecuteContext(ctx))

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed))
		data, _ := parsed["data"].(map[string]any)
		assert.Equal(t, "pinned", data["echo"])
		assert.Equal(t, "0.5.0", data["version"])

		// Verify 0.5.0 was cached under mycli/plugins and warm-cache run works.
		_, has050 := mycliCache.Get("hcl", "0.5.0", plugin.CurrentPlatform(), "")
		assert.False(t, has050, "catalog-fetched binary should be stored under registry-hash subdir, not flat")
		cachedList, err := mycliCache.List()
		require.NoError(t, err)
		require.GreaterOrEqual(t, len(cachedList), 2)

		outBuf.Reset()
		errBuf.Reset()
		opts := &ProviderOptions{
			BinaryName:    "mycli",
			IOStreams:     ioStreams,
			CliParams:     cliParams,
			ProviderName:  "hcl",
			PluginVersion: "0.5.0",
			InputParams:   []string{"message=pinned"},
		}
		opts.Output = "json"
		require.NoError(t, opts.Run(ctx))
		assert.Contains(t, errBuf.String(), "from local plugin cache")
	})

	t.Run("third-party catalog provider auto-fetches unversioned and pinned, verifies digest, and enforces signature policy", func(t *testing.T) {
		dataHome := t.TempDir()
		cacheHome := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("XDG_CACHE_HOME", cacheHome)

		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "acme", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/third-party-cat", Insecure: true},
			},
		}
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := settings.NewCliParams()
		cliParams.Verbose = true

		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
		ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
		ctx = config.WithConfig(ctx, appCfg)
		ctx = official.WithRegistry(ctx, official.NewRegistry())

		// Unversioned third-party lookup auto-resolves latest (1.2.0) from catalog "acme".
		opts := &ProviderOptions{
			IOStreams:    ioStreams,
			CliParams:    cliParams,
			ProviderName: "acme-echo",
			InputParams:  []string{"message=third-party"},
		}
		opts.Output = "json"
		require.NoError(t, opts.Run(ctx))
		assert.Contains(t, errBuf.String(), `from catalog "acme"`)

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed))
		data, _ := parsed["data"].(map[string]any)
		assert.Equal(t, "third-party", data["echo"])
		assert.Equal(t, "acme-echo", data["provider"])
		assert.Equal(t, "1.2.0", data["version"])

		// Even with a warm cache, enforce signature policy must re-verify and
		// reject an unsigned artifact instead of executing the cached binary.
		enforceCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "acme", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/third-party-cat", Insecure: true},
			},
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{
					Mode:              "enforce",
					TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
					TrustedIdentities: []string{"https://github.com/example/*"},
				},
			},
		}
		enforceCtx := config.WithConfig(ctx, enforceCfg)
		opts.PluginVersion = "1.2.0"
		enfErr := opts.Run(enforceCtx)
		require.Error(t, enfErr)
		assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(enfErr))
	})

	t.Run("tampered catalog binary fails closed on digest verification", func(t *testing.T) {
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		t.Setenv("XDG_CACHE_HOME", t.TempDir())

		ociReg.mu.Lock()
		ociReg.tamperGet = true
		ociReg.mu.Unlock()
		t.Cleanup(func() {
			ociReg.mu.Lock()
			ociReg.tamperGet = false
			ociReg.mu.Unlock()
		})

		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "acme", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/third-party-cat", Insecure: true},
			},
		}
		ctx := config.WithConfig(official.WithRegistry(newProviderTestCtx(t), official.NewRegistry()), appCfg)
		opts := &ProviderOptions{
			IOStreams:     terminal.NewIOStreams(nil, nil, nil, false),
			CliParams:     settings.NewCliParams(),
			ProviderName:  "acme-echo",
			PluginVersion: "1.2.0",
		}
		opts.Output = "json"

		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mismatched digest")
		assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(err))
	})

	t.Run("unsigned locally built plugin runs without signing errors under default policy and dynamic help works", func(t *testing.T) {
		dataHome := t.TempDir()
		cacheHome := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("XDG_CACHE_HOME", cacheHome)

		localCat, err := catalog.NewLocalCatalogAt(filepath.Join(dataHome, settings.CliBinaryName, "catalog"), logr.Discard())
		require.NoError(t, err)

		ref := catalog.Reference{
			Kind:    catalog.ArtifactKindProvider,
			Name:    "unsigned-local",
			Version: semver.MustParse("0.3.0"),
		}
		_, err = localCat.StoreMultiPlatform(
			context.Background(),
			ref,
			[]catalog.PlatformBinary{{Platform: plugin.CurrentPlatform(), Data: binBytes}},
			catalog.NewAnnotationBuilder().Build(),
			true,
		)
		require.NoError(t, err)

		var outBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &bytes.Buffer{}, false)
		cliParams := settings.NewCliParams()
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
		ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
		ctx = official.WithRegistry(ctx, official.NewRegistry())

		cmd := CommandProvider(cliParams, ioStreams, "scafctl/run")
		cmd.SetArgs([]string{"unsigned-local@0.3.0", "message=local-dev"})
		require.NoError(t, cmd.ExecuteContext(ctx))
		assert.Contains(t, outBuf.String(), "local-dev")

		// Dynamic --help on name@version resolves through the verified fetcher and prints schema inputs.
		var helpBuf bytes.Buffer
		helpCmd := CommandProvider(cliParams, ioStreams, "scafctl/run")
		helpCmd.SetOut(&helpBuf)
		helpCmd.SetArgs([]string{"unsigned-local@0.3.0", "--help"})
		require.NoError(t, helpCmd.ExecuteContext(ctx))
		assert.Contains(t, helpBuf.String(), "Test message input")

		// Dynamic --help loads config.yaml when PersistentPreRun is skipped and
		// refuses to execute unsigned/cached plugins under enforce mode.
		cfgHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		mycliCfgDir := filepath.Join(cfgHome, "mycli")
		require.NoError(t, os.MkdirAll(mycliCfgDir, 0o700))
		enforceYAML := []byte("settings:\n  disableOfficialCatalog: true\nplugins:\n  signatures:\n    mode: enforce\n    trustedIssuers:\n      - https://token.actions.githubusercontent.com\n    trustedIdentities:\n      - https://github.com/example/*\n")
		require.NoError(t, os.WriteFile(filepath.Join(mycliCfgDir, "config.yaml"), enforceYAML, 0o600))

		mycliCache := plugin.NewCache(filepath.Join(cacheHome, "mycli", "plugins"))
		_, err = mycliCache.Put("cached-help-prov", "1.0.0", plugin.CurrentPlatform(), binBytes)
		require.NoError(t, err)

		mycliParams := settings.NewCliParams()
		mycliParams.BinaryName = "mycli"
		var enfHelpBuf bytes.Buffer
		enfHelpCmd := CommandProvider(mycliParams, ioStreams, "mycli/run")
		enfHelpCmd.SetOut(&enfHelpBuf)
		enfHelpCmd.SetArgs([]string{"cached-help-prov", "--help"})
		// Bare context simulates Cobra HelpFunc running before PersistentPreRun.
		require.NoError(t, enfHelpCmd.ExecuteContext(context.Background()))
		assert.NotContains(t, enfHelpBuf.String(), "Test message input", "enforce config.yaml must prevent unverified plugin execution during --help")
	})

	t.Run("warm remote catalog cache hit verifies digest and rejects tampered cached binary", func(t *testing.T) {
		dataHome := t.TempDir()
		cacheHome := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("XDG_CACHE_HOME", cacheHome)

		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "acme", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/third-party-cat", Insecure: true},
			},
		}
		warnCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: appCfg.Catalogs,
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{
					Mode:              "warn",
					TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
					TrustedIdentities: []string{"https://github.com/example/*"},
				},
			},
		}

		var outBuf, errBuf bytes.Buffer
		cliParams := settings.NewCliParams()
		cliParams.Verbose = true
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)

		baseCtx := redact.WithSuppressGitHubActionsMasks(context.Background())
		baseCtx = settings.IntoContext(baseCtx, cliParams)
		baseCtx = writer.WithWriter(baseCtx, writer.New(ioStreams, cliParams))
		baseCtx = logger.WithLogger(baseCtx, logger.GetNoopLogger())
		baseCtx = official.WithRegistry(baseCtx, official.NewRegistry())
		defaultCtx := config.WithConfig(baseCtx, appCfg)
		warnCtx := config.WithConfig(baseCtx, warnCfg)

		newOpts := func() *ProviderOptions {
			o := &ProviderOptions{
				IOStreams:     ioStreams,
				CliParams:     cliParams,
				ProviderName:  "acme-echo",
				PluginVersion: "1.2.0",
				InputParams:   []string{"message=warm-check"},
			}
			o.Output = "json"
			return o
		}

		// Cold run populates the remote-catalog plugin cache.
		require.NoError(t, newOpts().Run(defaultCtx))

		// Untampered warm cache hits validate against catalog digest metadata and succeed
		// under both default and warn policies.
		outBuf.Reset()
		errBuf.Reset()
		require.NoError(t, newOpts().Run(defaultCtx))
		assert.Contains(t, errBuf.String(), "from local plugin cache")

		outBuf.Reset()
		errBuf.Reset()
		require.NoError(t, newOpts().Run(warnCtx))
		assert.Contains(t, errBuf.String(), "from local plugin cache")

		// Replace the cached binary on a fresh inode with executable permissions
		// preserved so asynchronous kernel write-lock release on the just-exited
		// plugin process cannot fail with ETXTBSY.
		cacheStore := plugin.NewCache(filepath.Join(cacheHome, settings.CliBinaryName, "plugins"))
		entries, err := cacheStore.List()
		require.NoError(t, err)
		require.Len(t, entries, 1)

		corrupted := append([]byte(nil), binBytes...)
		corrupted[len(corrupted)-1] ^= 0xff
		replacedPath, err := cacheStore.Put(
			entries[0].Name,
			entries[0].Version,
			entries[0].Platform,
			corrupted,
			plugin.WithRegistryHash(entries[0].RegistryHash),
		)
		require.NoError(t, err)
		require.Equal(t, entries[0].Path, replacedPath)

		// Tampered warm cache hit fails closed before registration under default and warn policies.
		tamperErr := newOpts().Run(defaultCtx)
		require.Error(t, tamperErr)
		assert.Contains(t, tamperErr.Error(), "digest mismatch")
		assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(tamperErr))

		warnTamperErr := newOpts().Run(warnCtx)
		require.Error(t, warnTamperErr)
		assert.Contains(t, warnTamperErr.Error(), "digest mismatch")
		assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(warnTamperErr))

		// Dynamic --help also rejects the tampered cached binary instead of starting it.
		var tamperedHelpBuf bytes.Buffer
		tamperedHelpCmd := CommandProvider(cliParams, ioStreams, "scafctl/run")
		tamperedHelpCmd.SetOut(&tamperedHelpBuf)
		tamperedHelpCmd.SetArgs([]string{"acme-echo@1.2.0", "--help"})
		require.NoError(t, tamperedHelpCmd.ExecuteContext(defaultCtx))
		assert.NotContains(t, tamperedHelpBuf.String(), "Test message input")
	})

	t.Run("--plugin-dir loaded provider supports semver constraints in --plugin-version", func(t *testing.T) {
		cachedBinPath, err := plugin.NewCache(t.TempDir()).Put("dir-prov", "1.0.0", plugin.CurrentPlatform(), binBytes)
		require.NoError(t, err)
		pluginDir := filepath.Dir(cachedBinPath)

		var outBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &bytes.Buffer{}, false)
		cliParams := settings.NewCliParams()
		ctx := redact.WithSuppressGitHubActionsMasks(newProviderTestCtx(t))

		opts := &ProviderOptions{
			IOStreams:     ioStreams,
			CliParams:     cliParams,
			ProviderName:  "dir-prov",
			PluginDirs:    []string{pluginDir},
			PluginVersion: "^1.0.0",
			InputParams:   []string{"message=from-dir"},
		}
		opts.Output = "json"
		require.NoError(t, opts.Run(ctx))
		assert.Contains(t, outBuf.String(), "from-dir")

		// Non-matching constraint exits InvalidInput.
		opts.PluginVersion = "^2.0.0"
		err = opts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})
}
