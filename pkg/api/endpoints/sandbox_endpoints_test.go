// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package endpoints

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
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
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/execprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/gitprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/identityprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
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

func (noopAcquirePool) EnsureAndAcquire(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
	return plugin.NewAcquisition(deps, nil), nil
}
func (noopAcquirePool) Shutdown() {}

func TestEnsureAPIProvider_CompositeRegistryFallback(t *testing.T) {
	t.Parallel()

	baseReg := provider.NewRegistry()
	compReg := provider.NewCompositeRegistryFromBase(baseReg)
	ver := semver.MustParse("1.2.3")
	verV2 := semver.MustParse("2.0.0")
	extHCL := &stubExternalProvider{
		desc: &provider.Descriptor{
			Name:         "hcl",
			DisplayName:  "HCL",
			Description:  "HCL external provider",
			APIVersion:   "v1",
			Version:      ver,
			Category:     "vcs",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       &jsonschema.Schema{Type: "object"},
		},
	}
	extHCLV2 := &stubExternalProvider{
		desc: &provider.Descriptor{
			Name:         "hcl",
			DisplayName:  "HCL",
			Description:  "HCL external provider v2",
			APIVersion:   "v1",
			Version:      verV2,
			Category:     "vcs",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       &jsonschema.Schema{Type: "object"},
		},
	}
	require.NoError(t, compReg.RegisterExternal(extHCL,
		provider.WithCatalogName(official.CatalogName),
		provider.WithRegistrationVersion(ver),
	))
	require.NoError(t, compReg.RegisterExternal(extHCLV2,
		provider.WithCatalogName(official.CatalogName),
		provider.WithRegistrationVersion(verV2),
	))

	officialReg := official.NewRegistryFrom([]official.Provider{
		{Name: "hcl", DefaultVersion: "1.2.3"},
	})
	hctx := api.NewHandlerContext(&config.Config{}, baseReg, nil, logr.Discard(), nil, time.Now())
	hctx.CompositeRegistry = compReg
	hctx.PluginPool = noopAcquirePool{}
	hctx.OfficialProviders = officialReg

	_, testAPI := humatest.New(t)
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers/hcl")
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

type mapSubSolutionLoader struct {
	solutions map[string]*solution.Solution
}

func (m mapSubSolutionLoader) Get(_ context.Context, path string) (*solution.Solution, error) {
	sol, ok := m.solutions[path]
	if !ok {
		return nil, fmt.Errorf("sub-solution %q not found", path)
	}
	return sol, nil
}

func TestEmbeddedServer_NestedSolutionEnforcesDenyPolicy(t *testing.T) {
	t.Parallel()

	var execExecuted bool
	execProv := &countingExecProvider{called: &execExecuted}

	var childExecSol solution.Solution
	require.NoError(t, childExecSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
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
`)))

	var parentSol solution.Solution
	require.NoError(t, parentSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-calls-child
  version: 1.0.0
spec:
  resolvers:
    nested:
      resolve:
        with:
          - provider: solution
            inputs:
              source: https://example.com/child.yaml
`)))

	// Embedder wires a raw child registry containing exec directly onto
	// SolutionProvider, while the parent solution only references "solution".
	rawChildReg := provider.NewRegistry()
	require.NoError(t, rawChildReg.Register(execProv))

	solProv := solutionprovider.New(
		solutionprovider.WithRegistry(rawChildReg),
		solutionprovider.WithLoader(mapSubSolutionLoader{
			solutions: map[string]*solution.Solution{
				"https://example.com/child.yaml": &childExecSol,
			},
		}),
	)

	baseReg := provider.NewRegistry()
	require.NoError(t, baseReg.Register(solProv))
	compReg := provider.NewCompositeRegistryFromBase(baseReg)

	srv, err := api.NewServer(
		api.WithServerConfig(&config.Config{
			APIServer: config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
		}),
		api.WithServerRegistry(baseReg),
		api.WithServerCompositeRegistry(compReg),
		api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: &parentSol}}).factory()),
	)
	require.NoError(t, err)
	apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
	require.NoError(t, err)
	srv.SetAPIRouter(apiRouter)
	srv.InitAPI()
	RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
	ts := httptest.NewServer(srv.Router())
	t.Cleanup(ts.Close)

	payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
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
		var childSol solution.Solution
		require.NoError(t, childSol.UnmarshalFromBytes([]byte(fmt.Sprintf(`apiVersion: scafctl.io/v1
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
`, envVarName))))

		var parentSol solution.Solution
		require.NoError(t, parentSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-env
  version: 1.0.0
spec:
  resolvers:
    nested:
      resolve:
        with:
          - provider: solution
            inputs:
              source: https://example.com/child-env.yaml
`)))

		// Base registry contains ONLY "solution"; external "env" lives in the
		// composite external tier and is NOT referenced by the parent solution.
		solProv := solutionprovider.New(
			solutionprovider.WithLoader(mapSubSolutionLoader{
				solutions: map[string]*solution.Solution{
					"https://example.com/child-env.yaml": &childSol,
				},
			}),
		)
		baseReg := provider.NewRegistry()
		require.NoError(t, baseReg.Register(solProv))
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
			api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: &parentSol}}).factory()),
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
	payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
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
		runPayload, _ := json.Marshal(map[string]any{
			"path":      "https://example.com/parent.yaml",
			"outputDir": "link/sub",
		})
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

type mockPooledHCLPlugin struct {
	onExec func(ctx context.Context)
}

func (m *mockPooledHCLPlugin) GetProviders(_ context.Context) ([]string, error) {
	return []string{"hcl"}, nil
}

func (m *mockPooledHCLPlugin) GetProviderDescriptor(_ context.Context, name string) (*provider.Descriptor, error) {
	return &provider.Descriptor{
		Name:         name,
		DisplayName:  "HCL",
		Description:  "Mock pooled hcl provider",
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

func (m *mockPooledHCLPlugin) ConfigureProvider(_ context.Context, _ string, _ plugin.ProviderConfig) error {
	return nil
}

func (m *mockPooledHCLPlugin) ExecuteProvider(ctx context.Context, _ string, _ map[string]any) (*provider.Output, error) {
	if m.onExec != nil {
		m.onExec(ctx)
	}
	return &provider.Output{Data: map[string]any{"branch": "main"}}, nil
}

func (m *mockPooledHCLPlugin) ExecuteProviderStream(_ context.Context, _ string, _ map[string]any, _ func(plugin.StreamChunk)) error {
	return plugin.ErrStreamingNotSupported
}

func (m *mockPooledHCLPlugin) DescribeWhatIf(_ context.Context, name string, _ map[string]any) (string, error) {
	return "Would execute " + name, nil
}

func (m *mockPooledHCLPlugin) ExtractDependencies(_ context.Context, _ string, _ map[string]any) ([]string, error) {
	return nil, nil
}

func (m *mockPooledHCLPlugin) StopProvider(_ context.Context, _ string) error {
	return nil
}

type recordingCatalogFetcher struct {
	called *atomic.Int32
}

func (r *recordingCatalogFetcher) ResolvePlugin(_ context.Context, _ string, _ catalog.ArtifactKind, _ string, _ ...catalog.Option) (catalog.ArtifactInfo, error) {
	r.called.Add(1)
	return catalog.ArtifactInfo{}, errors.New("simulated catalog fetch")
}

func (r *recordingCatalogFetcher) FetchPlugin(_ context.Context, _ string, _ catalog.ArtifactKind, _, _ string, _ ...catalog.Option) ([]byte, catalog.ArtifactInfo, error) {
	r.called.Add(1)
	return nil, catalog.ArtifactInfo{}, errors.New("simulated catalog fetch")
}

func (r *recordingCatalogFetcher) ResolveContentDigest(_ context.Context, _ string, _ catalog.ArtifactKind, _, _, _ string, _ ...catalog.Option) (catalog.ContentDigestInfo, error) {
	return catalog.ContentDigestInfo{}, errors.New("simulated catalog fetch")
}

type mismatchedCatalogFetcher struct {
	optsCount *atomic.Int32
	fetched   *atomic.Int32
}

func (m *mismatchedCatalogFetcher) ResolvePlugin(_ context.Context, name string, kind catalog.ArtifactKind, _ string, opts ...catalog.Option) (catalog.ArtifactInfo, error) {
	m.optsCount.Store(int32(len(opts)))
	return catalog.ArtifactInfo{
		Reference: catalog.Reference{Name: name, Kind: kind, Version: semver.MustParse("1.0.0")},
		Catalog:   "untrusted-mirror",
	}, nil
}

func (m *mismatchedCatalogFetcher) FetchPlugin(_ context.Context, name string, kind catalog.ArtifactKind, _, _ string, _ ...catalog.Option) ([]byte, catalog.ArtifactInfo, error) {
	m.fetched.Add(1)
	return []byte("not-a-valid-binary"), catalog.ArtifactInfo{
		Reference: catalog.Reference{Name: name, Kind: kind, Version: semver.MustParse("1.0.0")},
		Catalog:   "untrusted-mirror",
	}, nil
}

func (m *mismatchedCatalogFetcher) ResolveContentDigest(_ context.Context, name string, kind catalog.ArtifactKind, _, _, _ string, _ ...catalog.Option) (catalog.ContentDigestInfo, error) {
	return catalog.ContentDigestInfo{
		Reference: catalog.Reference{Name: name, Kind: kind, Version: semver.MustParse("1.0.0")},
		Catalog:   "untrusted-mirror",
	}, nil
}

type staticBinCatalogFetcher struct{}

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

func TestNestedSolution_AcquiresServerPoolAndEnforcesCatalogAllowlist(t *testing.T) {
	t.Parallel()

	newChildAndParent := func(t *testing.T) (*solution.Solution, *solution.Solution) {
		t.Helper()
		var childHCLSol solution.Solution
		require.NoError(t, childHCLSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-hcl
  version: 1.0.0
spec:
  resolvers:
    repo:
      resolve:
        with:
          - provider: hcl
            inputs: {}
`)))

		var parentSol solution.Solution
		require.NoError(t, parentSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-only-solution
  version: 1.0.0
spec:
  resolvers:
    nested:
      resolve:
        with:
          - provider: solution
            inputs:
              source: https://example.com/child-hcl.yaml
`)))
		return &childHCLSol, &parentSol
	}

	officialReg := official.NewRegistryFrom([]official.Provider{
		{Name: "hcl", DefaultVersion: "1.0.0", Capabilities: []string{"from"}},
	})

	t.Run("acquires previously lazy-loaded unpinned plugin in server pool during child execution", func(t *testing.T) {
		t.Parallel()
		childHCLSol, parentSol := newChildAndParent(t)

		cacheDir := t.TempDir()
		cache := plugin.NewCache(cacheDir)
		platform := plugin.CurrentPlatform()
		_, err := cache.Put(plugin.PluginCacheKey("hcl", solution.PluginKindProvider), "1.0.0", platform, []byte("bin"))
		require.NoError(t, err)
		fetcher := plugin.NewFetcher(plugin.FetcherConfig{
			CatalogFetcher: staticBinCatalogFetcher{},
			Cache:          cache,
			Platform:       platform,
			Logger:         logr.Discard(),
		})

		baseReg := provider.NewRegistry()
		solProv := solutionprovider.New(
			solutionprovider.WithLoader(mapSubSolutionLoader{
				solutions: map[string]*solution.Solution{
					"https://example.com/child-hcl.yaml": childHCLSol,
				},
			}),
		)
		require.NoError(t, baseReg.Register(solProv))

		var pool *plugin.Pool
		var activeDuringExec atomic.Int32
		var evictedMidExec atomic.Bool
		pool = plugin.NewPool(
			t.Context(),
			fetcher,
			baseReg,
			logr.Discard(),
			plugin.WithIdleTimeout(0),
			plugin.WithClientSpawner(func(_ string, _ ...plugin.ClientOption) (*plugin.Client, error) {
				impl := &mockPooledHCLPlugin{
					onExec: func(_ context.Context) {
						activeDuringExec.Store(int32(pool.Stats().Active))
						evictedMidExec.Store(pool.EvictIfIdle("hcl"))
					},
				}
				return plugin.NewClientFromPlugin(impl, "hcl"), nil
			}),
		)
		t.Cleanup(pool.Shutdown)

		// Pre-populate hcl as an UNPINNED lazy-loaded entry (refCount drops back to 0).
		require.NoError(t, pool.Ensure(t.Context(), []solution.PluginDependency{
			{Name: "hcl", Kind: solution.PluginKindProvider, Version: "1.0.0"},
		}))
		require.Equal(t, 0, pool.Stats().Active)
		require.Equal(t, 1, pool.Stats().Idle)

		compReg := provider.NewCompositeRegistryFromBase(baseReg)
		srv, err := api.NewServer(
			api.WithServerConfig(&config.Config{
				APIServer: config.APIServerConfig{
					APIVersion: settings.DefaultAPIVersion,
					Plugins:    config.APIPluginConfig{AllowExternal: true},
				},
			}),
			api.WithServerRegistry(baseReg),
			api.WithServerCompositeRegistry(compReg),
			api.WithServerPluginPool(pool),
			api.WithServerOfficialProviders(officialReg),
			api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: parentSol}}).factory()),
		)
		require.NoError(t, err)
		apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
		require.NoError(t, err)
		srv.SetAPIRouter(apiRouter)
		srv.InitAPI()
		RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
		ts := httptest.NewServer(srv.Router())
		t.Cleanup(ts.Close)

		payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		var body bytes.Buffer
		_, _ = body.ReadFrom(resp.Body)
		_ = resp.Body.Close()

		require.Equal(t, http.StatusOK, resp.StatusCode, body.String())
		assert.Equal(t, int32(1), activeDuringExec.Load(), "child execution must hold an active reference in server pool")
		assert.False(t, evictedMidExec.Load(), "idle eviction must not evict acquired child plugin mid-execution")
		assert.Equal(t, 0, pool.Stats().Active, "reference must be released once child execution completes")
		assert.True(t, pool.EvictIfIdle("hcl"), "unpinned plugin should be evictable after request completes")
	})

	t.Run("honors catalog-qualified allowedPlugins on lazy-loaded child plugins", func(t *testing.T) {
		t.Parallel()

		runWithAllowlist := func(t *testing.T, allowed []string) (int, int32) {
			t.Helper()
			childHCLSol, parentSol := newChildAndParent(t)
			cacheDir := t.TempDir()
			cache := plugin.NewCache(cacheDir)
			platform := plugin.CurrentPlatform()
			_, err := cache.Put(plugin.PluginCacheKey("hcl", solution.PluginKindProvider), "1.0.0", platform, []byte("bin"))
			require.NoError(t, err)
			fetcher := plugin.NewFetcher(plugin.FetcherConfig{
				CatalogFetcher: staticBinCatalogFetcher{},
				Cache:          cache,
				Platform:       platform,
				Logger:         logr.Discard(),
			})

			baseReg := provider.NewRegistry()
			solProv := solutionprovider.New(
				solutionprovider.WithLoader(mapSubSolutionLoader{
					solutions: map[string]*solution.Solution{
						"https://example.com/child-hcl.yaml": childHCLSol,
					},
				}),
			)
			require.NoError(t, baseReg.Register(solProv))

			var spawns atomic.Int32
			pool := plugin.NewPool(
				t.Context(),
				fetcher,
				baseReg,
				logr.Discard(),
				plugin.WithIdleTimeout(0),
				plugin.WithAllowedPlugins(allowed),
				plugin.WithClientSpawner(func(_ string, _ ...plugin.ClientOption) (*plugin.Client, error) {
					spawns.Add(1)
					return plugin.NewClientFromPlugin(&mockPooledHCLPlugin{}, "hcl"), nil
				}),
			)
			t.Cleanup(pool.Shutdown)

			compReg := provider.NewCompositeRegistryFromBase(baseReg)
			srv, err := api.NewServer(
				api.WithServerConfig(&config.Config{
					APIServer: config.APIServerConfig{
						APIVersion: settings.DefaultAPIVersion,
						Plugins: config.APIPluginConfig{
							AllowExternal:  true,
							AllowedPlugins: allowed,
						},
					},
				}),
				api.WithServerRegistry(baseReg),
				api.WithServerCompositeRegistry(compReg),
				api.WithServerPluginPool(pool),
				api.WithServerOfficialProviders(officialReg),
				api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: parentSol}}).factory()),
			)
			require.NoError(t, err)
			apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
			require.NoError(t, err)
			srv.SetAPIRouter(apiRouter)
			srv.InitAPI()
			RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
			ts := httptest.NewServer(srv.Router())
			t.Cleanup(ts.Close)

			payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			return resp.StatusCode, spawns.Load()
		}

		codeExact, spawnsExact := runWithAllowlist(t, []string{"official/hcl"})
		assert.Equal(t, http.StatusOK, codeExact)
		assert.Equal(t, int32(1), spawnsExact)

		codeWildcard, spawnsWildcard := runWithAllowlist(t, []string{"official/*"})
		assert.Equal(t, http.StatusOK, codeWildcard)
		assert.Equal(t, int32(1), spawnsWildcard)

		codeBlocked, spawnsBlocked := runWithAllowlist(t, []string{"official/sleep"})
		assert.Equal(t, http.StatusInternalServerError, codeBlocked)
		assert.Equal(t, int32(0), spawnsBlocked)
	})
}

func TestNestedSolution_PreservesEmbeddedInstanceRegistryAndFetcher(t *testing.T) {
	t.Parallel()

	t.Run("preserves permitted providers in WithRegistry while denying exec", func(t *testing.T) {
		t.Parallel()

		staticProv := &stubExternalProvider{
			desc: &provider.Descriptor{
				Name:         "static",
				DisplayName:  "Static",
				Description:  "Test static provider registered only on SolutionProvider",
				APIVersion:   "v1",
				Version:      semver.MustParse("1.0.0"),
				Category:     "data",
				Capabilities: []provider.Capability{provider.CapabilityFrom},
				Schema:       &jsonschema.Schema{Type: "object"},
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityFrom: schemahelper.AnyProp("Static output"),
				},
			},
			exec: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{"greeting": "from-child-reg"}}, nil
			},
		}

		var childStaticSol solution.Solution
		require.NoError(t, childStaticSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-static
  version: 1.0.0
spec:
  resolvers:
    msg:
      resolve:
        with:
          - provider: static
            inputs: {}
`)))

		var parentSol solution.Solution
		require.NoError(t, parentSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-static
  version: 1.0.0
spec:
  resolvers:
    nested:
      resolve:
        with:
          - provider: solution
            inputs:
              source: https://example.com/child-static.yaml
`)))

		execCalled := false
		rawChildReg := provider.NewRegistry()
		require.NoError(t, rawChildReg.Register(staticProv))
		require.NoError(t, rawChildReg.Register(&countingExecProvider{called: &execCalled}))

		solProv := solutionprovider.New(
			solutionprovider.WithRegistry(rawChildReg),
			solutionprovider.WithLoader(mapSubSolutionLoader{
				solutions: map[string]*solution.Solution{
					"https://example.com/child-static.yaml": &childStaticSol,
				},
			}),
		)

		// Server baseReg contains ONLY "solution" (NOT "static").
		baseReg := provider.NewRegistry()
		require.NoError(t, baseReg.Register(solProv))
		compReg := provider.NewCompositeRegistryFromBase(baseReg)

		srv, err := api.NewServer(
			api.WithServerConfig(&config.Config{
				APIServer: config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
			}),
			api.WithServerRegistry(baseReg),
			api.WithServerCompositeRegistry(compReg),
			api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: &parentSol}}).factory()),
		)
		require.NoError(t, err)
		apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
		require.NoError(t, err)
		srv.SetAPIRouter(apiRouter)
		srv.InitAPI()
		RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
		ts := httptest.NewServer(srv.Router())
		t.Cleanup(ts.Close)

		payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		var body bytes.Buffer
		_, _ = body.ReadFrom(resp.Body)
		_ = resp.Body.Close()

		require.Equal(t, http.StatusOK, resp.StatusCode, body.String())
		assert.Contains(t, body.String(), "from-child-reg")
		assert.False(t, execCalled)
	})

	t.Run("does not bypass instance-configured WithPluginFetcher while gating external policy", func(t *testing.T) {
		t.Parallel()

		var childHCLSol solution.Solution
		require.NoError(t, childHCLSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-hcl-fetcher
  version: 1.0.0
spec:
  resolvers:
    repo:
      resolve:
        with:
          - provider: hcl
            inputs: {}
`)))

		var parentSol solution.Solution
		require.NoError(t, parentSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-hcl-fetcher
  version: 1.0.0
spec:
  resolvers:
    nested:
      resolve:
        with:
          - provider: solution
            inputs:
              source: https://example.com/child-hcl-fetcher.yaml
`)))

		runWithConfig := func(t *testing.T, allowExternal bool, allowed []string) int32 {
			t.Helper()
			var calls atomic.Int32
			instanceFetcher := plugin.NewFetcher(plugin.FetcherConfig{
				CatalogFetcher: &recordingCatalogFetcher{called: &calls},
				Cache:          plugin.NewCache(t.TempDir()),
				Platform:       plugin.CurrentPlatform(),
				NoCache:        true,
				Logger:         logr.Discard(),
			})
			solProv := solutionprovider.New(
				solutionprovider.WithRegistry(provider.NewRegistry()),
				solutionprovider.WithOfficialProviders(official.NewRegistryFrom([]official.Provider{
					{Name: "hcl", DefaultVersion: "1.0.0", Capabilities: []string{"from"}},
				})),
				solutionprovider.WithPluginFetcher(instanceFetcher),
				solutionprovider.WithLoader(mapSubSolutionLoader{
					solutions: map[string]*solution.Solution{
						"https://example.com/child-hcl-fetcher.yaml": &childHCLSol,
					},
				}),
			)
			baseReg := provider.NewRegistry()
			require.NoError(t, baseReg.Register(solProv))
			compReg := provider.NewCompositeRegistryFromBase(baseReg)

			srv, err := api.NewServer(
				api.WithServerConfig(&config.Config{
					APIServer: config.APIServerConfig{
						APIVersion: settings.DefaultAPIVersion,
						Plugins: config.APIPluginConfig{
							AllowExternal:  allowExternal,
							AllowedPlugins: allowed,
						},
					},
				}),
				api.WithServerRegistry(baseReg),
				api.WithServerCompositeRegistry(compReg),
				api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: &parentSol}}).factory()),
			)
			require.NoError(t, err)
			apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
			require.NoError(t, err)
			srv.SetAPIRouter(apiRouter)
			srv.InitAPI()
			RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
			ts := httptest.NewServer(srv.Router())
			t.Cleanup(ts.Close)

			payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			return calls.Load()
		}

		// Permitted: embedded instanceFetcher is invoked (not clobbered by a nil server fetcher).
		assert.Greater(t, runWithConfig(t, true, []string{"official/hcl"}), int32(0))
		// Disallowed when allowExternal=false: gated before invoking instanceFetcher.
		assert.Equal(t, int32(0), runWithConfig(t, false, nil))
		// Disallowed when excluded by catalog-qualified allowlist: gated before invoking instanceFetcher.
		assert.Equal(t, int32(0), runWithConfig(t, true, []string{"official/sleep"}))
	})

	t.Run("enforces AllowedCatalogs, rejects unsanitized child pools, preserves distinct child providers, and acquires VersionPool entries", func(t *testing.T) {
		t.Parallel()

		newParentAndChild := func(t *testing.T) (*solution.Solution, *solution.Solution) {
			t.Helper()
			var childSol solution.Solution
			require.NoError(t, childSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-vp
  version: 1.0.0
spec:
  resolvers:
    repo:
      resolve:
        with:
          - provider: hcl
            inputs: {}
`)))
			var parentSol solution.Solution
			require.NoError(t, parentSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-vp
  version: 1.0.0
spec:
  resolvers:
    nested:
      resolve:
        with:
          - provider: solution
            inputs:
              source: https://example.com/child-vp.yaml
`)))
			return &parentSol, &childSol
		}

		// 1. AllowedCatalogs blocks official/git on embedded WithPluginFetcher when only "trusted" catalog is allowed.
		{
			parentSol, childSol := newParentAndChild(t)
			var calls atomic.Int32
			instanceFetcher := plugin.NewFetcher(plugin.FetcherConfig{
				CatalogFetcher: &recordingCatalogFetcher{called: &calls},
				Cache:          plugin.NewCache(t.TempDir()),
				Platform:       plugin.CurrentPlatform(),
				NoCache:        true,
				Logger:         logr.Discard(),
			})
			solProv := solutionprovider.New(
				solutionprovider.WithRegistry(provider.NewRegistry()),
				solutionprovider.WithOfficialProviders(official.NewRegistry()),
				solutionprovider.WithPluginFetcher(instanceFetcher),
				solutionprovider.WithLoader(mapSubSolutionLoader{
					solutions: map[string]*solution.Solution{"https://example.com/child-vp.yaml": childSol},
				}),
			)
			baseReg := provider.NewRegistry()
			require.NoError(t, baseReg.Register(solProv))
			srv, err := api.NewServer(
				api.WithServerConfig(&config.Config{
					APIServer: config.APIServerConfig{
						APIVersion: settings.DefaultAPIVersion,
						Plugins: config.APIPluginConfig{
							AllowExternal:   true,
							AllowedCatalogs: []string{"trusted"},
						},
					},
				}),
				api.WithServerRegistry(baseReg),
				api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(baseReg)),
				api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: parentSol}}).factory()),
			)
			require.NoError(t, err)
			apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
			require.NoError(t, err)
			srv.SetAPIRouter(apiRouter)
			srv.InitAPI()
			RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
			ts := httptest.NewServer(srv.Router())
			t.Cleanup(ts.Close)

			payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
			assert.Equal(t, int32(0), calls.Load(), "disallowed catalog must be rejected before invoking embedded fetcher")
		}

		// 2. Embedded WithPluginPool with SanitizeEnv=false is rejected in runmode.API.
		{
			parentSol, childSol := newParentAndChild(t)
			childReg := provider.NewRegistry()
			unsanitizedPool := plugin.NewPool(t.Context(), nil, childReg, logr.Discard(), plugin.WithIdleTimeout(0), plugin.WithSanitizeEnv(false))
			t.Cleanup(unsanitizedPool.Shutdown)
			solProv := solutionprovider.New(
				solutionprovider.WithRegistry(childReg),
				solutionprovider.WithOfficialProviders(official.NewRegistry()),
				solutionprovider.WithPluginPool(unsanitizedPool),
				solutionprovider.WithLoader(mapSubSolutionLoader{
					solutions: map[string]*solution.Solution{"https://example.com/child-vp.yaml": childSol},
				}),
			)
			baseReg := provider.NewRegistry()
			require.NoError(t, baseReg.Register(solProv))
			srv, err := api.NewServer(
				api.WithServerConfig(&config.Config{
					APIServer: config.APIServerConfig{
						APIVersion: settings.DefaultAPIVersion,
						Plugins:    config.APIPluginConfig{AllowExternal: true},
					},
				}),
				api.WithServerRegistry(baseReg),
				api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(baseReg)),
				api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: parentSol}}).factory()),
			)
			require.NoError(t, err)
			apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
			require.NoError(t, err)
			srv.SetAPIRouter(apiRouter)
			srv.InitAPI()
			RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
			ts := httptest.NewServer(srv.Router())
			t.Cleanup(ts.Close)

			payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		}

		// 3. VersionPool-backed server resolves official child dependency (empty Catalog on ToPluginDependency)
		// AND preserves a distinct same-named WithRegistry child provider without overwriting it.
		{
			parentSol, childSol := newParentAndChild(t)
			ver := semver.MustParse("1.0.0")
			serverHCL := &stubExternalProvider{
				desc: &provider.Descriptor{
					Name:         "hcl",
					DisplayName:  "ServerHCL",
					Description:  "Server-pooled hcl",
					APIVersion:   "v1",
					Version:      ver,
					Category:     "scm",
					Capabilities: []provider.Capability{provider.CapabilityFrom},
					Schema:       &jsonschema.Schema{Type: "object"},
					OutputSchemas: map[provider.Capability]*jsonschema.Schema{
						provider.CapabilityFrom: schemahelper.AnyProp("HCL output"),
					},
				},
				exec: func(_ context.Context, _ any) (*provider.Output, error) {
					return &provider.Output{Data: map[string]any{"origin": "server-versionpool"}}, nil
				},
			}

			baseReg := provider.NewRegistry()
			solProv := solutionprovider.New(
				solutionprovider.WithLoader(mapSubSolutionLoader{
					solutions: map[string]*solution.Solution{"https://example.com/child-vp.yaml": childSol},
				}),
			)
			require.NoError(t, baseReg.Register(solProv))
			compReg := provider.NewCompositeRegistryFromBase(baseReg)
			require.NoError(t, compReg.RegisterExternal(serverHCL,
				provider.WithCatalogName(official.CatalogName),
				provider.WithRegistrationVersion(ver),
			))

			vp := plugin.NewVersionPool(t.Context(), nil, compReg, plugin.WithVersionPoolDisableExternal(true))
			t.Cleanup(vp.Shutdown)
			vp.Adopt(
				identity.NewPluginIdentity("hcl", official.CatalogName),
				ver,
				plugin.NewClientFromPlugin(&mockPooledHCLPlugin{}, "hcl"),
				solution.PluginDependency{Name: "hcl", Catalog: official.CatalogName, Kind: solution.PluginKindProvider},
				[]string{"hcl"},
			)

			srv, err := api.NewServer(
				api.WithServerConfig(&config.Config{
					APIServer: config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
				}),
				api.WithServerRegistry(baseReg),
				api.WithServerCompositeRegistry(compReg),
				api.WithServerPluginPool(vp),
				api.WithServerOfficialProviders(official.NewRegistry()),
				api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: parentSol}}).factory()),
			)
			require.NoError(t, err)
			apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
			require.NoError(t, err)
			srv.SetAPIRouter(apiRouter)
			srv.InitAPI()
			RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
			ts := httptest.NewServer(srv.Router())
			t.Cleanup(ts.Close)

			payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			var body bytes.Buffer
			_, _ = body.ReadFrom(resp.Body)
			_ = resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode, body.String())
			assert.Contains(t, body.String(), "server-versionpool")

			// Distinct same-named child WithRegistry provider must not be overwritten by server pool's hcl.
			parentSol2, childSol2 := newParentAndChild(t)
			distinctChildHCL := &stubExternalProvider{
				desc: serverHCL.desc,
				exec: func(_ context.Context, _ any) (*provider.Output, error) {
					return &provider.Output{Data: map[string]any{"origin": "distinct-child-reg"}}, nil
				},
			}
			distinctReg := provider.NewRegistry()
			require.NoError(t, distinctReg.Register(distinctChildHCL))
			baseReg2 := provider.NewRegistry()
			require.NoError(t, baseReg2.Register(solutionprovider.New(
				solutionprovider.WithRegistry(distinctReg),
				solutionprovider.WithLoader(mapSubSolutionLoader{
					solutions: map[string]*solution.Solution{"https://example.com/child-vp.yaml": childSol2},
				}),
			)))
			compReg2 := provider.NewCompositeRegistryFromBase(baseReg2)
			require.NoError(t, compReg2.RegisterExternal(serverHCL,
				provider.WithCatalogName(official.CatalogName),
				provider.WithRegistrationVersion(ver),
			))
			srv2, err := api.NewServer(
				api.WithServerConfig(&config.Config{
					APIServer: config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
				}),
				api.WithServerRegistry(baseReg2),
				api.WithServerCompositeRegistry(compReg2),
				api.WithServerPluginPool(vp),
				api.WithServerOfficialProviders(official.NewRegistry()),
				api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: parentSol2}}).factory()),
			)
			require.NoError(t, err)
			apiRouter2, err := api.SetupMiddleware(t.Context(), srv2.Router(), &srv2.Config().APIServer, logr.Discard())
			require.NoError(t, err)
			srv2.SetAPIRouter(apiRouter2)
			srv2.InitAPI()
			RegisterAll(srv2.API(), srv2.Router(), srv2.HandlerCtx())
			ts2 := httptest.NewServer(srv2.Router())
			t.Cleanup(ts2.Close)

			req2, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts2.URL+"/v1/solutions/render", bytes.NewReader(payload))
			require.NoError(t, err)
			req2.Header.Set("Content-Type", "application/json")
			resp2, err := http.DefaultClient.Do(req2)
			require.NoError(t, err)
			var body2 bytes.Buffer
			_, _ = body2.ReadFrom(resp2.Body)
			_ = resp2.Body.Close()
			require.Equal(t, http.StatusOK, resp2.StatusCode, body2.String())
			assert.Contains(t, body2.String(), "distinct-child-reg")
		}

		// 4. Unrestricted instance fetcher receives catalog-bound dependency and rejects mismatched catalog provenance before spawn.
		{
			parentSol, childSol := newParentAndChild(t)
			var optsCount, fetched atomic.Int32
			instanceFetcher := plugin.NewFetcher(plugin.FetcherConfig{
				CatalogFetcher: &mismatchedCatalogFetcher{optsCount: &optsCount, fetched: &fetched},
				Cache:          plugin.NewCache(t.TempDir()),
				Platform:       plugin.CurrentPlatform(),
				NoCache:        true,
				Logger:         logr.Discard(),
			})
			solProv := solutionprovider.New(
				solutionprovider.WithRegistry(provider.NewRegistry()),
				solutionprovider.WithOfficialProviders(official.NewRegistry()),
				solutionprovider.WithPluginFetcher(instanceFetcher),
				solutionprovider.WithLoader(mapSubSolutionLoader{
					solutions: map[string]*solution.Solution{"https://example.com/child-vp.yaml": childSol},
				}),
			)
			baseReg := provider.NewRegistry()
			require.NoError(t, baseReg.Register(solProv))
			srv, err := api.NewServer(
				api.WithServerConfig(&config.Config{
					APIServer: config.APIServerConfig{
						APIVersion: settings.DefaultAPIVersion,
						Plugins: config.APIPluginConfig{
							AllowExternal:   true,
							AllowedCatalogs: []string{"official"},
							AllowedPlugins:  []string{"official/hcl"},
						},
					},
				}),
				api.WithServerRegistry(baseReg),
				api.WithServerCompositeRegistry(provider.NewCompositeRegistryFromBase(baseReg)),
				api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: parentSol}}).factory()),
			)
			require.NoError(t, err)
			apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
			require.NoError(t, err)
			srv.SetAPIRouter(apiRouter)
			srv.InitAPI()
			RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
			ts := httptest.NewServer(srv.Router())
			t.Cleanup(ts.Close)

			payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
			assert.Greater(t, optsCount.Load(), int32(0), "catalog-bound dependency must pass catalog.WithCatalog('official') to fetcher")
			assert.Equal(t, int32(1), fetched.Load())
		}

		// 5. ServerPool eviction/respawn between lookup and acquire refreshes workReg to execute the replacement instance.
		{
			parentSol, childSol := newParentAndChild(t)
			ver := semver.MustParse("1.0.0")
			staleCalled := false
			freshCalled := false
			staleHCL := &stubExternalProvider{
				desc: &provider.Descriptor{
					Name:         "hcl",
					DisplayName:  "StaleHCL",
					Description:  "Pre-eviction pooled hcl",
					APIVersion:   "v1",
					Version:      ver,
					Category:     "scm",
					Capabilities: []provider.Capability{provider.CapabilityFrom},
					Schema:       &jsonschema.Schema{Type: "object"},
					OutputSchemas: map[provider.Capability]*jsonschema.Schema{
						provider.CapabilityFrom: schemahelper.AnyProp("HCL output"),
					},
				},
				exec: func(_ context.Context, _ any) (*provider.Output, error) {
					staleCalled = true
					return nil, errors.New("executed stale wrapper")
				},
			}
			freshHCL := &stubExternalProvider{
				desc: staleHCL.desc,
				exec: func(_ context.Context, _ any) (*provider.Output, error) {
					freshCalled = true
					return &provider.Output{Data: map[string]any{"origin": "refreshed-wrapper"}}, nil
				},
			}

			childReg := provider.NewRegistry()
			require.NoError(t, childReg.Register(staleHCL))
			baseReg := provider.NewRegistry()
			require.NoError(t, baseReg.Register(solutionprovider.New(
				solutionprovider.WithRegistry(childReg),
				solutionprovider.WithLoader(mapSubSolutionLoader{
					solutions: map[string]*solution.Solution{"https://example.com/child-vp.yaml": childSol},
				}),
			)))
			compReg := provider.NewCompositeRegistryFromBase(baseReg)
			require.NoError(t, compReg.RegisterExternal(staleHCL,
				provider.WithCatalogName(official.CatalogName),
				provider.WithRegistrationVersion(ver),
			))

			swapPool := &replacingAcquirePool{
				owned:   staleHCL,
				dep:     solution.PluginDependency{Name: "hcl", Catalog: official.CatalogName, Kind: solution.PluginKindProvider, Version: "1.0.0"},
				compReg: compReg,
				ver:     ver,
				fresh:   freshHCL,
			}
			srv, err := api.NewServer(
				api.WithServerConfig(&config.Config{
					APIServer: config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
				}),
				api.WithServerRegistry(baseReg),
				api.WithServerCompositeRegistry(compReg),
				api.WithServerPluginPool(swapPool),
				api.WithServerOfficialProviders(official.NewRegistry()),
				api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: parentSol}}).factory()),
			)
			require.NoError(t, err)
			apiRouter, err := api.SetupMiddleware(t.Context(), srv.Router(), &srv.Config().APIServer, logr.Discard())
			require.NoError(t, err)
			srv.SetAPIRouter(apiRouter)
			srv.InitAPI()
			RegisterAll(srv.API(), srv.Router(), srv.HandlerCtx())
			ts := httptest.NewServer(srv.Router())
			t.Cleanup(ts.Close)

			payload, _ := json.Marshal(map[string]any{"path": "https://example.com/parent.yaml"})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/solutions/render", bytes.NewReader(payload))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			var body bytes.Buffer
			_, _ = body.ReadFrom(resp.Body)
			_ = resp.Body.Close()

			require.Equal(t, http.StatusOK, resp.StatusCode, body.String())
			assert.False(t, staleCalled, "stale pre-eviction wrapper must not be executed")
			assert.True(t, freshCalled, "replacement wrapper registered during EnsureAndAcquire must be executed")
			assert.Contains(t, body.String(), "refreshed-wrapper")
		}

		// 6. Embedded pluginPool backed by a separate poolReg (distinct from childReg) refreshes evicted pooled wrappers from poolReg while preserving non-pooled childReg providers.
		{
			var childSol solution.Solution
			require.NoError(t, childSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-separate-pool-reg
  version: 1.0.0
spec:
  resolvers:
    repo:
      resolve:
        with:
          - provider: hcl
            inputs: {}
    extra:
      resolve:
        with:
          - provider: static
            inputs: {}
`)))

			cacheDir := t.TempDir()
			cache := plugin.NewCache(cacheDir)
			platform := plugin.CurrentPlatform()
			fetcher := plugin.NewFetcher(plugin.FetcherConfig{
				CatalogFetcher: staticBinCatalogFetcher{},
				Cache:          cache,
				Platform:       platform,
				NoCache:        true,
				Logger:         logr.Discard(),
			})

			poolReg := provider.NewRegistry(provider.WithAllowOverwrite(true))
			var gen atomic.Int32
			childPool := plugin.NewPool(
				t.Context(),
				fetcher,
				poolReg,
				logr.Discard(),
				plugin.WithIdleTimeout(0),
				plugin.WithClientSpawner(func(_ string, _ ...plugin.ClientOption) (*plugin.Client, error) {
					n := gen.Add(1)
					return plugin.NewClientFromPlugin(&genHCLPlugin{gen: n}, "hcl"), nil
				}),
			)
			t.Cleanup(childPool.Shutdown)

			require.NoError(t, childPool.Ensure(t.Context(), []solution.PluginDependency{
				{Name: "hcl", Kind: solution.PluginKindProvider, Version: "1.0.0"},
			}))
			gen1Wrapper, ok := poolReg.Get("hcl")
			require.True(t, ok)

			// Separate childReg holds a copy of gen1Wrapper AND a distinct static provider.
			childReg := provider.NewRegistry()
			require.NoError(t, childReg.Register(gen1Wrapper))
			require.NoError(t, childReg.Register(&stubExternalProvider{
				desc: &provider.Descriptor{
					Name:         "static",
					DisplayName:  "Static",
					Description:  "Distinct child static",
					APIVersion:   "v1",
					Version:      semver.MustParse("1.0.0"),
					Category:     "data",
					Capabilities: []provider.Capability{provider.CapabilityFrom},
					Schema:       &jsonschema.Schema{Type: "object"},
					OutputSchemas: map[provider.Capability]*jsonschema.Schema{
						provider.CapabilityFrom: schemahelper.AnyProp("Static output"),
					},
				},
				exec: func(_ context.Context, _ any) (*provider.Output, error) {
					return &provider.Output{Data: map[string]any{"keep": "distinct-static"}}, nil
				},
			}))

			// Simulate eviction + respawn in poolReg while childReg still holds stale gen1Wrapper:
			// evict on CheckDependency right after ownership lookup, before EnsureAndAcquire runs!
			solProv := solutionprovider.New(
				solutionprovider.WithRegistry(childReg),
				solutionprovider.WithOfficialProviders(official.NewRegistryFrom([]official.Provider{
					{Name: "hcl", DefaultVersion: "1.0.0", Capabilities: []string{"from"}},
				})),
				solutionprovider.WithPluginPool(childPool),
				solutionprovider.WithLoader(mapSubSolutionLoader{
					solutions: map[string]*solution.Solution{"https://example.com/child-sep.yaml": &childSol},
				}),
			)
			ctx := runmode.WithMode(t.Context(), runmode.API)
			ctx = solutionprovider.WithChildRuntimePolicy(ctx, &solutionprovider.ChildRuntimePolicy{
				CheckDependency: func(_ solution.PluginDependency, _ bool) error {
					childPool.EvictIfIdle("hcl")
					return nil
				},
				FilterAndWrap: func(p provider.Provider) (provider.Provider, error) {
					return plugin.WrapAPISandboxedProvider(p), nil
				},
			})
			out, execErr := solProv.Execute(ctx, map[string]any{"source": "https://example.com/child-sep.yaml"})
			require.NoError(t, execErr)
			rawJSON, _ := json.Marshal(out.Data)
			assert.Contains(t, string(rawJSON), `"gen":2`, "must execute refreshed gen-2 wrapper from poolReg, not stale gen-1 wrapper from childReg")
			assert.Contains(t, string(rawJSON), "distinct-static")
		}
	})
}

type genHCLPlugin struct {
	gen int32
}

func (g *genHCLPlugin) GetProviders(_ context.Context) ([]string, error) {
	return []string{"hcl"}, nil
}

func (g *genHCLPlugin) GetProviderDescriptor(_ context.Context, name string) (*provider.Descriptor, error) {
	return (&mockPooledHCLPlugin{}).GetProviderDescriptor(context.Background(), name)
}

func (g *genHCLPlugin) ConfigureProvider(_ context.Context, _ string, _ plugin.ProviderConfig) error {
	return nil
}

func (g *genHCLPlugin) ExecuteProvider(_ context.Context, _ string, _ map[string]any) (*provider.Output, error) {
	return &provider.Output{Data: map[string]any{"gen": g.gen}}, nil
}

func (g *genHCLPlugin) ExecuteProviderStream(_ context.Context, _ string, _ map[string]any, _ func(plugin.StreamChunk)) error {
	return plugin.ErrStreamingNotSupported
}

func (g *genHCLPlugin) DescribeWhatIf(_ context.Context, name string, _ map[string]any) (string, error) {
	return "Would execute " + name, nil
}

func (g *genHCLPlugin) ExtractDependencies(_ context.Context, _ string, _ map[string]any) ([]string, error) {
	return nil, nil
}

func (g *genHCLPlugin) StopProvider(_ context.Context, _ string) error {
	return nil
}

type replacingAcquirePool struct {
	owned   provider.Provider
	dep     solution.PluginDependency
	compReg *provider.CompositeRegistry
	ver     *semver.Version
	fresh   provider.Provider
}

func (r *replacingAcquirePool) OwnsProviderInstance(p provider.Provider) (solution.PluginDependency, bool) {
	if plugin.UnwrapAPISandboxedProvider(p) == plugin.UnwrapAPISandboxedProvider(r.owned) {
		return r.dep, true
	}
	return solution.PluginDependency{}, false
}

func (r *replacingAcquirePool) RequiresCatalogBinding() bool { return true }

func (r *replacingAcquirePool) EnsureAndAcquire(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
	_ = r.compReg.UnregisterExternal("hcl", r.ver, provider.WithCatalogName(official.CatalogName))
	if err := r.compReg.RegisterExternal(r.fresh,
		provider.WithCatalogName(official.CatalogName),
		provider.WithRegistrationVersion(r.ver),
	); err != nil {
		return nil, err
	}
	return plugin.NewAcquisition(deps, nil), nil
}

func (r *replacingAcquirePool) Shutdown() {}

func TestSolutionRun_APIModeGitProviderSandboxed(t *testing.T) {
	t.Parallel()

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(gitprovider.New()))

	outsideDir := t.TempDir()

	makeAPI := func(t *testing.T, solYAML string) humatest.TestAPI {
		t.Helper()
		var sol solution.Solution
		require.NoError(t, sol.UnmarshalFromBytes([]byte(solYAML)))
		hctx := api.NewHandlerContext(&config.Config{}, reg, nil, logr.Discard(), nil, time.Now())
		hctx.CompositeRegistry = provider.NewCompositeRegistryFromBase(reg)
		hctx.NewSolutionLoader = (&recordingLoader{ms: &load.MaterializedSolution{Solution: &sol}}).factory()
		_, testAPI := humatest.New(t)
		RegisterSolutionEndpoints(testAPI, hctx, "/v1")
		return testAPI
	}

	// 1. Dry-run inside staged sandbox succeeds via /v1/solutions/dryrun.
	okAPI := makeAPI(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-git-dryrun
  version: 1.0.0
spec:
  resolvers:
    info:
      resolve:
        with:
          - provider: git
            inputs:
              operation: status
              path: .
`)
	apiCtx := provider.WithWorkingDirectory(runmode.WithMode(context.Background(), runmode.API), outsideDir)
	okResp := okAPI.PostCtx(apiCtx, "/v1/solutions/dryrun", map[string]any{
		"path": "https://example.com/solution.yaml",
	})
	require.Equal(t, http.StatusOK, okResp.Code, okResp.Body.String())

	// 2. Escaping path in API mode is rejected by sandbox containment.
	escapeAPI := makeAPI(t, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-git-escape
  version: 1.0.0
spec:
  resolvers:
    info:
      resolve:
        with:
          - provider: git
            inputs:
              operation: status
              path: ../outside
`)
	escResp := escapeAPI.PostCtx(apiCtx, "/v1/solutions/run", map[string]any{
		"path": "https://example.com/solution.yaml",
	})
	assert.NotEqual(t, http.StatusOK, escResp.Code)
	assert.Contains(t, escResp.Body.String(), "resolver execution failed")

	// 3. Cloning from a host path outside the staged sandbox is rejected.
	cloneEscapeAPI := makeAPI(t, fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-git-clone-escape
  version: 1.0.0
spec:
  workflow:
    actions:
      cloned:
        provider: git
        inputs:
          operation: clone
          repository: %q
          path: cloned
`, outsideDir))
	cloneResp := cloneEscapeAPI.PostCtx(apiCtx, "/v1/solutions/run", map[string]any{
		"path": "https://example.com/solution.yaml",
	})
	assert.Equal(t, http.StatusInternalServerError, cloneResp.Code)
	assert.Contains(t, cloneResp.Body.String(), "action execution failed")
}

func TestAPI_BuiltinExecDefaultDeniedAndOptInSandbox(t *testing.T) {
	t.Setenv("SECRET_HOST_ENV", "should-be-stripped")
	t.Setenv("APP_PUBLIC_ENV", "visible-to-sandbox")

	solExecYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-builtin-exec-test
  version: 1.0.0
spec:
  resolvers:
    env_check:
      resolve:
        with:
          - provider: exec
            inputs:
              command: "pwd && echo SECRET=${SECRET_HOST_ENV:-unset} PUBLIC=${APP_PUBLIC_ENV:-unset}"
`
	var execSol solution.Solution
	require.NoError(t, execSol.UnmarshalFromBytes([]byte(solExecYAML)))

	makeTestServer := func(t *testing.T, cfg *config.Config, sol *solution.Solution) *httptest.Server {
		t.Helper()
		baseReg := provider.NewRegistry()
		require.NoError(t, baseReg.Register(execprovider.New()))
		require.NoError(t, baseReg.Register(identityprovider.New()))
		compReg := provider.NewCompositeRegistryFromBase(baseReg)

		srv, err := api.NewServer(
			api.WithServerConfig(cfg),
			api.WithServerRegistry(baseReg),
			api.WithServerCompositeRegistry(compReg),
			api.WithServerOfficialProviders(official.NewRegistry()),
			api.WithServerSolutionLoader((&recordingLoader{ms: &load.MaterializedSolution{Solution: sol}}).factory()),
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

	t.Run("default config denies builtin exec on providers and solution endpoints", func(t *testing.T) {
		ts := makeTestServer(t, &config.Config{
			APIServer: config.APIServerConfig{APIVersion: settings.DefaultAPIVersion},
		}, &execSol)

		listResp, err := http.Get(ts.URL + "/v1/providers") //nolint:noctx // test helper
		require.NoError(t, err)
		var listBuf bytes.Buffer
		_, _ = listBuf.ReadFrom(listResp.Body)
		listResp.Body.Close()
		assert.Equal(t, http.StatusOK, listResp.StatusCode)
		assert.NotContains(t, listBuf.String(), `"name":"exec"`)
		assert.Contains(t, listBuf.String(), `"name":"identity"`)

		detailResp, err := http.Get(ts.URL + "/v1/providers/exec") //nolint:noctx // test helper
		require.NoError(t, err)
		detailResp.Body.Close()
		assert.Equal(t, http.StatusForbidden, detailResp.StatusCode)

		schemaResp, err := http.Get(ts.URL + "/v1/providers/exec/schema") //nolint:noctx // test helper
		require.NoError(t, err)
		schemaResp.Body.Close()
		assert.Equal(t, http.StatusForbidden, schemaResp.StatusCode)

		idResp, err := http.Get(ts.URL + "/v1/providers/identity") //nolint:noctx // test helper
		require.NoError(t, err)
		idResp.Body.Close()
		assert.Equal(t, http.StatusOK, idResp.StatusCode)

		for _, ep := range []string{"/v1/solutions/run", "/v1/solutions/render", "/v1/solutions/dryrun"} {
			payload, _ := json.Marshal(map[string]any{"path": "https://example.com/exec.yaml"})
			resp, err := http.Post(ts.URL+ep, "application/json", bytes.NewReader(payload)) //nolint:noctx // test helper
			require.NoError(t, err)
			resp.Body.Close()
			assert.Equal(t, http.StatusForbidden, resp.StatusCode, "endpoint %s must deny exec by default", ep)
		}
	})

	t.Run("legacy official/identity denylist entry blocks builtin identity", func(t *testing.T) {
		ts := makeTestServer(t, &config.Config{
			APIServer: config.APIServerConfig{
				APIVersion: settings.DefaultAPIVersion,
				Plugins: config.APIPluginConfig{
					DeniedPlugins: []string{"official/identity", "official/exec"},
				},
			},
		}, &execSol)

		idResp, err := http.Get(ts.URL + "/v1/providers/identity") //nolint:noctx // test helper
		require.NoError(t, err)
		idResp.Body.Close()
		assert.Equal(t, http.StatusForbidden, idResp.StatusCode)
	})

	t.Run("cross-qualifier deniedPlugins takes precedence over allowedPlugins", func(t *testing.T) {
		cases := []struct {
			name    string
			denied  []string
			allowed []string
		}{
			{
				name:    "official/exec denies builtin/exec and bare exec allowlist",
				denied:  []string{"official/exec"},
				allowed: []string{"builtin/exec", "exec"},
			},
			{
				name:    "builtin/exec denies official/exec and bare exec allowlist",
				denied:  []string{"builtin/exec"},
				allowed: []string{"official/exec", "exec"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ts := makeTestServer(t, &config.Config{
					APIServer: config.APIServerConfig{
						APIVersion: settings.DefaultAPIVersion,
						Plugins: config.APIPluginConfig{
							DeniedPlugins:  tc.denied,
							AllowedPlugins: tc.allowed,
						},
					},
				}, &execSol)

				detailResp, err := http.Get(ts.URL + "/v1/providers/exec") //nolint:noctx // test helper
				require.NoError(t, err)
				detailResp.Body.Close()
				assert.Equal(t, http.StatusForbidden, detailResp.StatusCode)

				payload, _ := json.Marshal(map[string]any{"path": "https://example.com/exec.yaml"})
				runResp, err := http.Post(ts.URL+"/v1/solutions/run", "application/json", bytes.NewReader(payload)) //nolint:noctx // test helper
				require.NoError(t, err)
				runResp.Body.Close()
				assert.Equal(t, http.StatusForbidden, runResp.StatusCode)
			})
		}
	})

	for _, allowed := range [][]string{{"exec"}, {"builtin/exec"}, {"official/exec"}} {
		t.Run("opt-in allowedPlugins="+allowed[0]+" permits sandboxed exec", func(t *testing.T) {
			ts := makeTestServer(t, &config.Config{
				APIServer: config.APIServerConfig{
					APIVersion: settings.DefaultAPIVersion,
					Plugins: config.APIPluginConfig{
						AllowedPlugins: allowed,
					},
					Sandbox: config.APISandboxConfig{
						AllowedEnvPrefixes: []string{"APP_PUBLIC_"},
					},
				},
			}, &execSol)

			detailResp, err := http.Get(ts.URL + "/v1/providers/exec") //nolint:noctx // test helper
			require.NoError(t, err)
			detailResp.Body.Close()
			assert.Equal(t, http.StatusOK, detailResp.StatusCode)

			payload, _ := json.Marshal(map[string]any{"path": "https://example.com/exec.yaml"})
			resp, err := http.Post(ts.URL+"/v1/solutions/run", "application/json", bytes.NewReader(payload)) //nolint:noctx // test helper
			require.NoError(t, err)
			var body bytes.Buffer
			_, _ = body.ReadFrom(resp.Body)
			resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode, body.String())
			assert.Contains(t, body.String(), "SECRET=unset")
			assert.Contains(t, body.String(), "PUBLIC=visible-to-sandbox")
			assert.NotContains(t, body.String(), "should-be-stripped")
		})
	}

	t.Run("opted-in exec still rejects escaping workingDir", func(t *testing.T) {
		var escapeSol solution.Solution
		require.NoError(t, escapeSol.UnmarshalFromBytes([]byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: api-exec-escape
  version: 1.0.0
spec:
  resolvers:
    pwn:
      resolve:
        with:
          - provider: exec
            inputs:
              command: pwd
              workingDir: "../outside"
`)))
		ts := makeTestServer(t, &config.Config{
			APIServer: config.APIServerConfig{
				APIVersion: settings.DefaultAPIVersion,
				Plugins: config.APIPluginConfig{
					AllowedPlugins: []string{"builtin/exec"},
				},
			},
		}, &escapeSol)

		payload, _ := json.Marshal(map[string]any{"path": "https://example.com/escape.yaml"})
		resp, err := http.Post(ts.URL+"/v1/solutions/run", "application/json", bytes.NewReader(payload)) //nolint:noctx // test helper
		require.NoError(t, err)
		var body bytes.Buffer
		_, _ = body.ReadFrom(resp.Body)
		resp.Body.Close()
		assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
		assert.Contains(t, body.String(), "resolver execution failed")
	})
}
