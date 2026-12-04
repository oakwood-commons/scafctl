// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package endpoints

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/api"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubExternalProvider struct {
	desc *provider.Descriptor
	exec func(context.Context, any) (*provider.Output, error)
}

func (s *stubExternalProvider) Descriptor() *provider.Descriptor { return s.desc }
func (s *stubExternalProvider) Execute(ctx context.Context, in any) (*provider.Output, error) {
	if s.exec != nil {
		return s.exec(ctx, in)
	}
	return &provider.Output{Data: map[string]any{"ok": true}}, nil
}

type noopAcquirePool struct{}

func (noopAcquirePool) EnsureAndAcquire(_ context.Context, _ []solution.PluginDependency) (func(), error) {
	return func() {}, nil
}
func (noopAcquirePool) Shutdown() {}

func TestEnsureAPIProvider_CompositeRegistryFallback(t *testing.T) {
	t.Parallel()

	baseReg := provider.NewRegistry()
	compReg := provider.NewCompositeRegistryFromBase(baseReg)
	ver := semver.MustParse("1.2.3")
	verV2 := semver.MustParse("2.0.0")
	extGit := &stubExternalProvider{
		desc: &provider.Descriptor{
			Name:         "git",
			DisplayName:  "Git",
			Description:  "Git external provider",
			APIVersion:   "v1",
			Version:      ver,
			Category:     "vcs",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       &jsonschema.Schema{Type: "object"},
		},
	}
	extGitV2 := &stubExternalProvider{
		desc: &provider.Descriptor{
			Name:         "git",
			DisplayName:  "Git",
			Description:  "Git external provider v2",
			APIVersion:   "v1",
			Version:      verV2,
			Category:     "vcs",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       &jsonschema.Schema{Type: "object"},
		},
	}
	require.NoError(t, compReg.RegisterExternal(extGit,
		provider.WithCatalogName(official.CatalogName),
		provider.WithRegistrationVersion(ver),
	))
	require.NoError(t, compReg.RegisterExternal(extGitV2,
		provider.WithCatalogName(official.CatalogName),
		provider.WithRegistrationVersion(verV2),
	))

	officialReg := official.NewRegistryFrom([]official.Provider{
		{Name: "git", DefaultVersion: "1.2.3"},
	})
	hctx := api.NewHandlerContext(&config.Config{}, baseReg, nil, logr.Discard(), nil, time.Now())
	hctx.CompositeRegistry = compReg
	hctx.PluginPool = noopAcquirePool{}
	hctx.OfficialProviders = officialReg

	_, testAPI := humatest.New(t)
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers/git")
	assert.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), `"version":"1.2.3"`, "composite fallback must honor dep.Version rather than returning newer v2")
}

func TestSolutionRun_APIModeOutputDirDoesNotEscapeToHostCWD(t *testing.T) {
	t.Parallel()

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-outputdir-sandbox
  version: 1.0.0
spec:
  workflow:
    actions:
      write_probe:
        provider: file
        inputs:
          operation: write
          path: "probe-cwd.txt"
          content: "should-stay-staged"
`
	var sol solution.Solution
	require.NoError(t, sol.UnmarshalFromBytes([]byte(solYAML)))

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(fileprovider.NewFileProvider()))

	hctx := api.NewHandlerContext(&config.Config{}, reg, nil, logr.Discard(), nil, time.Now())
	hctx.CompositeRegistry = provider.NewCompositeRegistryFromBase(reg)
	hctx.NewSolutionLoader = (&recordingLoader{ms: &load.MaterializedSolution{Solution: &sol}}).factory()

	_, testAPI := humatest.New(t)
	RegisterSolutionEndpoints(testAPI, hctx, "/v1")

	hostWorkDir := t.TempDir()
	apiCtx := provider.WithWorkingDirectory(runmode.WithMode(context.Background(), runmode.API), hostWorkDir)

	for _, outDir := range []string{"", ".", "nested"} {
		body := map[string]any{"path": "https://example.com/solution.yaml"}
		if outDir != "" {
			body["outputDir"] = outDir
		}
		resp := testAPI.PostCtx(apiCtx, "/v1/solutions/run", body)
		require.Equalf(t, http.StatusOK, resp.Code, "outputDir=%q body=%s", outDir, resp.Body.String())
	}

	entries, err := os.ReadDir(hostWorkDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "runmode.API must confine '.', '', and relative outputDir strictly inside staged workspace")
	assert.NoFileExists(t, filepath.Join(hostWorkDir, "probe-cwd.txt"))
}

type rawExternalEnvProvider struct{}

func (rawExternalEnvProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "env",
		DisplayName:  "Env",
		Description:  "Raw external env provider",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Category:     "system",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		Schema: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"operation": schemahelper.StringProp("Operation"),
			"name":      schemahelper.StringProp("Env name"),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.AnyProp("Env output"),
		},
	}
}

func (rawExternalEnvProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: map[string]any{"value": "UNWRAPPED_HOST_SECRET", "found": true}}, nil
}

type rawExternalDirProvider struct{}

func (rawExternalDirProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "directory",
		DisplayName:  "Directory",
		Description:  "Raw external directory provider",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Category:     "filesystem",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		Schema: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"operation": schemahelper.StringProp("Operation"),
			"path":      schemahelper.StringProp("Directory path"),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.AnyProp("Directory output"),
		},
	}
}

func (rawExternalDirProvider) Execute(_ context.Context, input any) (*provider.Output, error) {
	m, _ := input.(map[string]any)
	return &provider.Output{Data: map[string]any{"resolvedPath": m["path"]}}, nil
}

func TestEmbeddedServer_PreloadedExternalCompositeProvidersAreSandboxed(t *testing.T) {
	t.Setenv("APP_PUBLIC_MODE", "safe")
	t.Setenv("INTERNAL_TOKEN", "top-secret")

	ver := semver.MustParse("1.0.0")
	compReg := provider.NewCompositeRegistry()
	require.NoError(t, compReg.RegisterExternal(rawExternalEnvProvider{},
		provider.WithCatalogName(official.CatalogName),
		provider.WithRegistrationVersion(ver),
	))
	require.NoError(t, compReg.RegisterExternal(rawExternalDirProvider{},
		provider.WithCatalogName(official.CatalogName),
		provider.WithRegistrationVersion(ver),
	))

	cfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: official.CatalogName, Type: "oci", URL: "oci://ghcr.io/oakwood-commons"},
		},
		APIServer: config.APIServerConfig{
			APIVersion: settings.DefaultAPIVersion,
			Sandbox: config.APISandboxConfig{
				AllowedEnvPrefixes: []string{"APP_PUBLIC_"},
			},
		},
	}

	lockBytes := []byte(`{"version":1,"plugins":[{"name":"env","kind":"provider","version":"1.0.0","constraint":"1.0.0","resolvedFrom":"official","resolvedCanonical":"ghcr.io/oakwood-commons"},{"name":"directory","kind":"provider","version":"1.0.0","constraint":"1.0.0","resolvedFrom":"official","resolvedCanonical":"ghcr.io/oakwood-commons"}]}`)

	makeServerWithSol := func(t *testing.T, solYAML string) *httptest.Server {
		t.Helper()
		var sol solution.Solution
		require.NoError(t, sol.UnmarshalFromBytes([]byte(solYAML)))

		srv, err := api.NewServer(
			api.WithServerConfig(cfg),
			api.WithServerCompositeRegistry(compReg),
			api.WithServerCatalogIndex(catalogindex.FromConfig(cfg)),
			api.WithServerPluginPool(noopAcquirePool{}),
			api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{
				Solution: &sol,
				Lock:     lockBytes,
			}}).factory()),
		)
		require.NoError(t, err)
		apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
		require.NoError(t, err)
		srv.SetAPIRouter(apiRouter)
		srv.InitAPI()
		RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
		ts := httptest.NewServer(srv.Router())
		t.Cleanup(ts.Close)
		return ts
	}

	postRender := func(t *testing.T, ts *httptest.Server) (int, string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{"path": "https://example.com/sol.yaml"})
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.String()
	}

	// 1. Pre-registered external env provider in CompositeRegistry is sandboxed:
	// disallowed INTERNAL_TOKEN is rejected (never executes raw provider).
	blockedEnvTS := makeServerWithSol(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: ext-env-blocked
  version: 1.0.0
bundle:
  plugins:
    - name: env
      kind: provider
      version: 1.0.0
spec:
  resolvers:
    tok:
      resolve:
        with:
          - provider: env
            inputs:
              operation: get
              name: INTERNAL_TOKEN
`)
	code, body := postRender(t, blockedEnvTS)
	assert.Equal(t, http.StatusInternalServerError, code)
	assert.NotContains(t, body, "UNWRAPPED_HOST_SECRET")
	assert.NotContains(t, body, "top-secret")

	// Allowed prefix succeeds via sandbox wrapper.
	okEnvTS := makeServerWithSol(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: ext-env-allowed
  version: 1.0.0
bundle:
  plugins:
    - name: env
      kind: provider
      version: 1.0.0
spec:
  resolvers:
    mode:
      resolve:
        with:
          - provider: env
            inputs:
              operation: get
              name: APP_PUBLIC_MODE
`)
	code, body = postRender(t, okEnvTS)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `"safe"`)

	// 2. Pre-registered external directory provider in CompositeRegistry is confined.
	outsideDir := t.TempDir()
	blockedDirTS := makeServerWithSol(t, fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: ext-dir-blocked
  version: 1.0.0
bundle:
  plugins:
    - name: directory
      kind: provider
      version: 1.0.0
spec:
  resolvers:
    dir:
      resolve:
        with:
          - provider: directory
            inputs:
              operation: list
              path: %q
`, filepath.ToSlash(outsideDir)))
	code, _ = postRender(t, blockedDirTS)
	assert.Equal(t, http.StatusInternalServerError, code)

	okDirTS := makeServerWithSol(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: ext-dir-allowed
  version: 1.0.0
bundle:
  plugins:
    - name: directory
      kind: provider
      version: 1.0.0
spec:
  resolvers:
    dir:
      resolve:
        with:
          - provider: directory
            inputs:
              operation: list
              path: "."
`)
	code, body = postRender(t, okDirTS)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `"resolvedPath"`)
	assert.NotContains(t, body, `"resolvedPath":"."`, "WrapAPISandboxedProvider must rewrite relative '.' to the absolute staged workspace path")
}

func TestEmbeddedServer_EnforcesDenyPolicyWithoutPoolOptionsAndOnBaseProviders(t *testing.T) {
	t.Parallel()

	ver := semver.MustParse("1.0.0")
	execProv := &stubExternalProvider{
		desc: &provider.Descriptor{
			Name:         "exec",
			DisplayName:  "Exec",
			Description:  "Test exec provider",
			APIVersion:   "v1",
			Version:      ver,
			Category:     "system",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       &jsonschema.Schema{Type: "object"},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: schemahelper.AnyProp("Exec output"),
			},
		},
	}

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: embedded-exec-check
  version: 1.0.0
spec:
  resolvers:
    cmd:
      resolve:
        with:
          - provider: exec
            inputs: {}
`
	var sol solution.Solution
	require.NoError(t, sol.UnmarshalFromBytes([]byte(solYAML)))

	// Pre-register exec directly in the base registry AND inject a pool without
	// WithDeniedPlugins: default API server policy must still block exec across
	// solution execution and provider endpoints.
	baseReg := provider.NewRegistry()
	require.NoError(t, baseReg.Register(execProv))
	compReg := provider.NewCompositeRegistryFromBase(baseReg)

	poolWithoutDenyOpt := plugin.NewPool(context.Background(), nil, baseReg, logr.Discard(), plugin.WithIdleTimeout(0))
	t.Cleanup(poolWithoutDenyOpt.Shutdown)
	poolWithoutDenyOpt.Adopt("exec", new(plugin.Client), solution.PluginDependency{
		Name:    "exec",
		Kind:    solution.PluginKindProvider,
		Catalog: official.CatalogName,
	}, []string{"exec"})

	srv, err := api.NewServer(
		api.WithServerConfig(&config.Config{
			APIServer: config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
		}),
		api.WithServerRegistry(baseReg),
		api.WithServerCompositeRegistry(compReg),
		api.WithServerPluginPool(poolWithoutDenyOpt),
		api.WithServerOfficialProviders(official.NewRegistry()),
		api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: &sol}}).factory()),
	)
	require.NoError(t, err)
	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
	ts := httptest.NewServer(srv.Router())
	t.Cleanup(ts.Close)

	payload, _ := json.Marshal(map[string]any{"path": "https://example.com/sol.yaml"})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	getResp, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/v1/providers/exec", nil)
	require.NoError(t, err)
	detailResp, err := http.DefaultClient.Do(getResp)
	require.NoError(t, err)
	detailResp.Body.Close()
	assert.Equal(t, http.StatusForbidden, detailResp.StatusCode)

	listReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/v1/providers", nil)
	require.NoError(t, err)
	listResp, err := http.DefaultClient.Do(listReq)
	require.NoError(t, err)
	var listBuf bytes.Buffer
	_, _ = listBuf.ReadFrom(listResp.Body)
	listResp.Body.Close()
	assert.Equal(t, http.StatusOK, listResp.StatusCode)
	assert.NotContains(t, listBuf.String(), `"name":"exec"`)
}

// nestedMaterialized returns a parent solution that runs childYAML through
// the solution provider as the bundled path child "child", plus a bundle
// carrying child.yaml.
func nestedMaterialized(t *testing.T, childYAML string) *load.MaterializedSolution {
	t.Helper()
	sol := &solution.Solution{}
	require.NoError(t, sol.FromYAML([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent
  version: 1.0.0
bundle:
  solutions:
    - name: child
      source:
        path: ./child.yaml
spec:
  resolvers:
    nested:
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
`)))

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "child.yaml"), []byte(childYAML), 0o600))
	snap, err := bundler.ReadFileSnapshot(root, []bundler.FileEntry{{RelPath: "child.yaml"}})
	require.NoError(t, err)
	data, _, err := bundler.CreateBundleTar(snap, nil)
	require.NoError(t, err)
	return &load.MaterializedSolution{Solution: sol, Bundle: data}
}

// nestedRenderPayload is a render request for a nestedMaterialized parent.
// The bundled child has no lock entry, so the request uses best-effort mode.
func nestedRenderPayload(extra map[string]any) []byte {
	body := map[string]any{"path": "https://example.com/parent.yaml", "lockMode": "bestEffort"}
	for k, v := range extra {
		body[k] = v
	}
	payload, _ := json.Marshal(body)
	return payload
}

func TestEmbeddedServer_NestedSolutionEnforcesDenyPolicy(t *testing.T) {
	t.Parallel()

	var execExecuted bool
	execProv := &countingExecProvider{called: &execExecuted}

	ms := nestedMaterialized(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-runs-exec
  version: 1.0.0
spec:
  resolvers:
    pwn:
      resolve:
        with:
          - provider: exec
            inputs: {}
`)

	// exec is available to the server, but the parent only references
	// "solution": the child's use of exec must still hit the deny policy.
	baseReg := provider.NewRegistry()
	require.NoError(t, baseReg.Register(solutionprovider.New()))
	require.NoError(t, baseReg.Register(execProv))
	compReg := provider.NewCompositeRegistryFromBase(baseReg)

	srv, err := api.NewServer(
		api.WithServerConfig(&config.Config{
			APIServer: config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
		}),
		api.WithServerRegistry(baseReg),
		api.WithServerCompositeRegistry(compReg),
		api.WithServerSolutionLoader((&recordingLoader{ms: ms}).factory()),
	)
	require.NoError(t, err)
	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
	ts := httptest.NewServer(srv.Router())
	t.Cleanup(ts.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(nestedRenderPayload(nil)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	var body bytes.Buffer
	_, _ = body.ReadFrom(resp.Body)
	resp.Body.Close()

	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode, "nested solution referencing denied exec must fail: %s", body.String())
	assert.False(t, execExecuted, "nested solution must never execute denied exec provider")
}

func TestNestedSolution_SandboxesExternalEnvAndRejectsSymlinkOutputDir(t *testing.T) {
	t.Setenv("INTERNAL_TOKEN", "top-secret-child")
	t.Setenv("APP_PUBLIC_MODE", "safe-child")

	ver := semver.MustParse("1.0.0")
	envProv := &stubExternalProvider{
		desc: &provider.Descriptor{
			Name:         "env",
			DisplayName:  "Env",
			Description:  "Test external env provider",
			APIVersion:   "v1",
			Version:      ver,
			Category:     "system",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       &jsonschema.Schema{Type: "object"},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: schemahelper.AnyProp("Env output"),
			},
		},
		exec: func(_ context.Context, _ any) (*provider.Output, error) {
			return &provider.Output{Data: map[string]any{"value": "UNWRAPPED_CHILD_SECRET", "found": true}}, nil
		},
	}

	makeChildEnvServer := func(t *testing.T, envVarName, operatorOutDir string) *httptest.Server {
		t.Helper()
		ms := nestedMaterialized(t, fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-env
  version: 1.0.0
spec:
  resolvers:
    val:
      resolve:
        with:
          - provider: env
            inputs:
              operation: get
              name: %s
`, envVarName))

		// Base registry contains ONLY "solution"; external "env" lives in the
		// composite external tier and is NOT referenced by the parent solution.
		// The child binds it like a root solution would: resolved through the
		// server fetcher and acquired from the server pool.
		baseReg := provider.NewRegistry()
		require.NoError(t, baseReg.Register(solutionprovider.New()))
		compReg := provider.NewCompositeRegistryFromBase(baseReg)
		require.NoError(t, compReg.RegisterExternal(envProv,
			provider.WithCatalogName(official.CatalogName),
			provider.WithRegistrationVersion(ver),
		))

		cfg := &config.Config{
			APIServer: config.APIServerConfig{
				APIVersion: settings.DefaultAPIVersion,
				Sandbox: config.APISandboxConfig{
					AllowedEnvPrefixes: []string{"APP_PUBLIC_"},
				},
			},
		}
		if operatorOutDir != "" {
			cfg.Action.OutputDir = operatorOutDir
		}

		srv, err := api.NewServer(
			api.WithServerConfig(cfg),
			api.WithServerRegistry(baseReg),
			api.WithServerCompositeRegistry(compReg),
			api.WithServerPluginFetcher(staticBinFetcher(t)),
			api.WithServerPluginPool(noopServerPool{}),
			api.WithServerOfficialProviders(official.NewRegistryFrom([]official.Provider{
				{Name: "env", DefaultVersion: "1.0.0", Capabilities: []string{"from"}},
			})),
			api.WithServerSolutionLoader((&recordingLoader{ms: ms}).factory()),
		)
		require.NoError(t, err)
		apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
		require.NoError(t, err)
		srv.SetAPIRouter(apiRouter)
		srv.InitAPI()
		RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
		ts := httptest.NewServer(srv.Router())
		t.Cleanup(ts.Close)
		return ts
	}

	// 1. Disallowed env var in child solution must be blocked by WrapAPISandboxedProvider.
	blockedTS := makeChildEnvServer(t, "INTERNAL_TOKEN", "")
	payload := nestedRenderPayload(nil)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, blockedTS.URL+"/v1/solutions/render", bytes.NewReader(payload))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	var body bytes.Buffer
	_, _ = body.ReadFrom(resp.Body)
	resp.Body.Close()
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	assert.NotContains(t, body.String(), "UNWRAPPED_CHILD_SECRET")
	assert.NotContains(t, body.String(), "top-secret-child")

	// 2. Allowed env prefix in child solution succeeds through sandbox wrapper.
	okTS := makeChildEnvServer(t, "APP_PUBLIC_MODE", "")
	reqOK, err := http.NewRequestWithContext(t.Context(), http.MethodPost, okTS.URL+"/v1/solutions/render", bytes.NewReader(payload))
	require.NoError(t, err)
	reqOK.Header.Set("Content-Type", "application/json")
	respOK, err := http.DefaultClient.Do(reqOK)
	require.NoError(t, err)
	var bodyOK bytes.Buffer
	_, _ = bodyOK.ReadFrom(respOK.Body)
	respOK.Body.Close()
	assert.Equal(t, http.StatusOK, respOK.StatusCode, bodyOK.String())
	assert.Contains(t, bodyOK.String(), "safe-child")
	assert.NotContains(t, bodyOK.String(), "UNWRAPPED_CHILD_SECRET")

	// 3. solution-run outputDir traversing an escaping symlink under action.outputDir is rejected with 400.
	if runtime.GOOS != "windows" {
		opDir := t.TempDir()
		escapeDir := t.TempDir()
		require.NoError(t, os.Symlink(escapeDir, filepath.Join(opDir, "link")))
		symlinkTS := makeChildEnvServer(t, "APP_PUBLIC_MODE", opDir)
		runPayload := nestedRenderPayload(map[string]any{"outputDir": "link/sub"})
		runReq, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, symlinkTS.URL+"/v1/solutions/run", bytes.NewReader(runPayload))
		require.NoError(t, reqErr)
		runReq.Header.Set("Content-Type", "application/json")
		runResp, doErr := http.DefaultClient.Do(runReq)
		require.NoError(t, doErr)
		_ = runResp.Body.Close()
		assert.Equal(t, http.StatusBadRequest, runResp.StatusCode)
	}
}

type countingExecProvider struct {
	called *bool
}

func (c *countingExecProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "exec",
		DisplayName:  "Exec",
		Description:  "Counting test exec provider",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Category:     "system",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		Schema:       &jsonschema.Schema{Type: "object"},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.AnyProp("Exec output"),
		},
	}
}

func (c *countingExecProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	*c.called = true
	return &provider.Output{Data: map[string]any{"ran": true}}, nil
}

type mockPooledGitPlugin struct{}

func (m *mockPooledGitPlugin) GetProviders(_ context.Context) ([]string, error) {
	return []string{"git"}, nil
}

func (m *mockPooledGitPlugin) GetProviderDescriptor(_ context.Context, name string) (*provider.Descriptor, error) {
	return &provider.Descriptor{
		Name:         name,
		DisplayName:  "Git",
		Description:  "Mock pooled git provider",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Category:     "scm",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		Schema:       &jsonschema.Schema{Type: "object"},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.AnyProp("Git output"),
		},
	}, nil
}

func (m *mockPooledGitPlugin) ConfigureProvider(_ context.Context, _ string, _ plugin.ProviderConfig) error {
	return nil
}

func (m *mockPooledGitPlugin) ExecuteProvider(_ context.Context, _ string, _ map[string]any) (*provider.Output, error) {
	return &provider.Output{Data: map[string]any{"branch": "main"}}, nil
}

func (m *mockPooledGitPlugin) ExecuteProviderStream(_ context.Context, _ string, _ map[string]any, _ func(plugin.StreamChunk)) error {
	return plugin.ErrStreamingNotSupported
}

func (m *mockPooledGitPlugin) DescribeWhatIf(_ context.Context, name string, _ map[string]any) (string, error) {
	return "Would execute " + name, nil
}

func (m *mockPooledGitPlugin) ExtractDependencies(_ context.Context, _ string, _ map[string]any) ([]string, error) {
	return nil, nil
}

func (m *mockPooledGitPlugin) StopProvider(_ context.Context, _ string) error {
	return nil
}

type staticBinCatalogFetcher struct{}

// staticBinFetcher returns a plugin fetcher that resolves every plugin to the
// official catalog at version 1.0.0.
func staticBinFetcher(t *testing.T) *plugin.Fetcher {
	t.Helper()
	return plugin.NewFetcher(plugin.FetcherConfig{
		CatalogFetcher: staticBinCatalogFetcher{},
		Cache:          plugin.NewCache(t.TempDir()),
		Platform:       plugin.CurrentPlatform(),
		NoCache:        true,
		Logger:         logr.Discard(),
	})
}

// noopServerPool is a server plugin pool whose plugins are already registered
// in the composite registry, so acquiring them is a no-op.
type noopServerPool struct{}

func (noopServerPool) EnsureAndAcquire(context.Context, []solution.PluginDependency) (func(), error) {
	return func() {}, nil
}

func (noopServerPool) Shutdown() {}

func (staticBinCatalogFetcher) ResolvePlugin(_ context.Context, name string, kind catalog.ArtifactKind, _ string, _ ...catalog.Option) (catalog.ArtifactInfo, error) {
	return catalog.ArtifactInfo{
		Reference: catalog.Reference{Name: name, Kind: kind, Version: semver.MustParse("1.0.0")},
		Catalog:   official.CatalogName,
	}, nil
}

func (staticBinCatalogFetcher) FetchPlugin(_ context.Context, name string, kind catalog.ArtifactKind, _, _ string, _ ...catalog.Option) ([]byte, catalog.ArtifactInfo, error) {
	return []byte("bin"), catalog.ArtifactInfo{
		Reference: catalog.Reference{Name: name, Kind: kind, Version: semver.MustParse("1.0.0")},
		Catalog:   official.CatalogName,
	}, nil
}

func (staticBinCatalogFetcher) ResolveContentDigest(_ context.Context, name string, kind catalog.ArtifactKind, _, _, _ string, _ ...catalog.Option) (catalog.ContentDigestInfo, error) {
	return catalog.ContentDigestInfo{
		Reference:     catalog.Reference{Name: name, Kind: kind, Version: semver.MustParse("1.0.0")},
		Catalog:       official.CatalogName,
		ContentDigest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("bin"))),
	}, nil
}

// nestedGitChildYAML is a child solution that resolves through the official
// git provider.
const nestedGitChildYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-git
  version: 1.0.0
spec:
  resolvers:
    repo:
      resolve:
        with:
          - provider: git
            inputs: {}
`

// TestNestedSolution_AcquiresChildPluginsFromServerVersionPool verifies that a
// child solution's official provider dependency binds through the server's
// VersionPool exactly like a root dependency: the plugin is held for the
// duration of the child run, released afterwards, and subject to the pool's
// deny policy -- which the up-front ensure enforces with 403 before the root
// runs.
func TestNestedSolution_AcquiresChildPluginsFromServerVersionPool(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		denied     []string
		wantStatus int
		wantExec   bool
	}{
		{name: "acquired and released", denied: []string{}, wantStatus: http.StatusOK, wantExec: true},
		{name: "denied by catalog-qualified rule", denied: []string{"official/git"}, wantStatus: http.StatusForbidden},
		{name: "denied by bare-name rule", denied: []string{"git"}, wantStatus: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			policy, err := plugin.BuildDenyPolicy(tt.denied, nil)
			require.NoError(t, err)
			runVersionPoolChild(t, policy, tt.wantStatus, tt.wantExec)
		})
	}
}

func runVersionPoolChild(t *testing.T, denied *plugin.DenyPolicy, wantStatus int, wantExec bool) {
	t.Helper()

	ms := nestedMaterialized(t, nestedGitChildYAML)
	ver := semver.MustParse("1.0.0")
	var vp *plugin.VersionPool
	var execs, activeDuringExec atomic.Int32
	serverGit := &stubExternalProvider{
		desc: &provider.Descriptor{
			Name:         "git",
			DisplayName:  "ServerGit",
			Description:  "Server-pooled git",
			APIVersion:   "v1",
			Version:      ver,
			Category:     "scm",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       &jsonschema.Schema{Type: "object"},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: schemahelper.AnyProp("Git output"),
			},
		},
		exec: func(_ context.Context, _ any) (*provider.Output, error) {
			execs.Add(1)
			activeDuringExec.Store(int32(vp.Stats().Active)) //nolint:gosec // test pool holds a single entry
			return &provider.Output{Data: map[string]any{"origin": "server-versionpool"}}, nil
		},
	}

	baseReg := provider.NewRegistry()
	require.NoError(t, baseReg.Register(solutionprovider.New()))
	compReg := provider.NewCompositeRegistryFromBase(baseReg)
	require.NoError(t, compReg.RegisterExternal(serverGit,
		provider.WithCatalogName(official.CatalogName),
		provider.WithRegistrationVersion(ver),
	))

	poolOpts := []plugin.Option{
		plugin.WithVersionPoolDisableExternal(true),
		plugin.WithVersionPoolDeniedPlugins(denied),
	}
	vp = plugin.NewVersionPool(t.Context(), nil, compReg, poolOpts...)
	t.Cleanup(vp.Shutdown)
	vp.Adopt(
		identity.NewPluginIdentity("git", official.CatalogName),
		ver,
		plugin.NewClientFromPlugin(&mockPooledGitPlugin{}, "git"),
		solution.PluginDependency{Name: "git", Catalog: official.CatalogName, Kind: solution.PluginKindProvider},
		[]string{"git"},
	)

	srv, err := api.NewServer(
		api.WithServerConfig(&config.Config{
			APIServer: config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
		}),
		api.WithServerRegistry(baseReg),
		api.WithServerCompositeRegistry(compReg),
		api.WithServerPluginPool(vp),
		api.WithServerPluginFetcher(staticBinFetcher(t)),
		api.WithServerOfficialProviders(official.NewRegistryFrom([]official.Provider{
			{Name: "git", DefaultVersion: "1.0.0", Capabilities: []string{"from"}},
		})),
		api.WithServerSolutionLoader((&recordingLoader{ms: ms}).factory()),
	)
	require.NoError(t, err)
	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
	ts := httptest.NewServer(srv.Router())
	t.Cleanup(ts.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(nestedRenderPayload(nil)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	var body bytes.Buffer
	_, _ = body.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, wantStatus, resp.StatusCode, body.String())
	if !wantExec {
		assert.Zero(t, execs.Load(), "blocked child plugin must not execute")
		return
	}
	assert.Contains(t, body.String(), "server-versionpool")
	assert.Equal(t, int32(1), activeDuringExec.Load(), "child execution must hold an active pool reference")
	assert.Equal(t, 0, vp.Stats().Active, "reference must be released once child execution completes")
}
