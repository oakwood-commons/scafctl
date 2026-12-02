// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package endpoints

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/api"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// testProvider is a minimal provider for endpoint test registration.
type testProvider struct {
	desc *provider.Descriptor
}

func (tp *testProvider) Descriptor() *provider.Descriptor { return tp.desc }
func (tp *testProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{}, nil
}

// newRegistryWithProvider creates a provider registry with a single test provider.
func newRegistryWithProvider(t *testing.T, name string) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	p := &testProvider{
		desc: &provider.Descriptor{
			Name:         name,
			DisplayName:  name,
			Description:  "A test provider for unit tests",
			APIVersion:   "v1",
			Version:      semver.MustParse("1.2.3"),
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Category:     "test",
			Schema:       schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{"input": schemahelper.StringProp("Input")}),
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{"output": schemahelper.StringProp("Output")}),
			},
		},
	}
	require.NoError(t, reg.Register(p))
	return reg
}

func TestRegisterProviderEndpoints_ListEmpty(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers")
	require.Equal(t, http.StatusOK, resp.Code)
	// When registry is nil, returns empty response
	assert.Contains(t, resp.Body.String(), "items")
}

func TestRegisterProviderEndpoints_DetailNotFound(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers/nonexistent")
	assert.Equal(t, http.StatusNotFound, resp.Code)
}

func TestRegisterProviderEndpoints_SchemaNotFound(t *testing.T) {
	_, testAPI := humatest.New(t)
	hctx := newTestHandlerContext(t)
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers/nonexistent/schema")
	assert.Equal(t, http.StatusNotFound, resp.Code)
}

func BenchmarkProviderListEndpoint(b *testing.B) {
	_, testAPI := humatest.New(b)
	var shutting int32
	hctx := &api.HandlerContext{
		Config:         &config.Config{},
		IsShuttingDown: &shutting,
		StartTime:      time.Now(),
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")
	for b.Loop() {
		testAPI.Get("/v1/providers")
	}
}

func TestBuildProviderList(t *testing.T) {
	reg := newRegistryWithProvider(t, "test-provider")
	items := buildProviderList(reg)
	require.Len(t, items, 1)
	assert.Equal(t, "test-provider", items[0].Name)
	assert.Equal(t, "1.2.3", items[0].Version)
	assert.Equal(t, []string{"from"}, items[0].Capabilities)
	assert.Equal(t, "test", items[0].Category)
}

func TestCapabilityStrings_NonEmpty(t *testing.T) {
	caps := []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction}
	result := capabilityStrings(caps)
	assert.Equal(t, []string{"from", "action"}, result)
}

func TestCapabilityStrings_Empty(t *testing.T) {
	result := capabilityStrings(nil)
	assert.Nil(t, result)

	result = capabilityStrings([]provider.Capability{})
	assert.Nil(t, result)
}

func TestVersionString_NonNil(t *testing.T) {
	v := semver.MustParse("2.3.4")
	assert.Equal(t, "2.3.4", versionString(v))
}

func TestVersionString_Nil(t *testing.T) {
	assert.Equal(t, "", versionString(nil))
}

func TestRegisterProviderEndpoints_WithRegistry(t *testing.T) {
	_, testAPI := humatest.New(t)
	var shutting int32
	reg := newRegistryWithProvider(t, "my-provider")
	hctx := &api.HandlerContext{
		Config:           &config.Config{},
		IsShuttingDown:   &shutting,
		StartTime:        time.Now(),
		ProviderRegistry: reg,
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	// List returns the registered provider.
	resp := testAPI.Get("/v1/providers")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), "my-provider")

	// Get detail by name.
	resp = testAPI.Get("/v1/providers/my-provider")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), "my-provider")

	// Get schema by name.
	resp = testAPI.Get("/v1/providers/my-provider/schema")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), "my-provider")
}

func TestRegisterProviderEndpoints_WithRegistryFilter(t *testing.T) {
	_, testAPI := humatest.New(t)
	var shutting int32
	reg := newRegistryWithProvider(t, "filter-provider")
	hctx := &api.HandlerContext{
		Config:           &config.Config{},
		IsShuttingDown:   &shutting,
		StartTime:        time.Now(),
		ProviderRegistry: reg,
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	// "true" is a valid CEL boolean literal that returns all items.
	resp := testAPI.Get("/v1/providers?filter=true")
	require.Equal(t, http.StatusOK, resp.Code)
	assert.Contains(t, resp.Body.String(), "filter-provider")
}

func TestRegisterProviderEndpoints_FilterInvalid(t *testing.T) {
	_, testAPI := humatest.New(t)
	var shutting int32
	reg := newRegistryWithProvider(t, "prov")
	hctx := &api.HandlerContext{
		Config:           &config.Config{},
		IsShuttingDown:   &shutting,
		StartTime:        time.Now(),
		ProviderRegistry: reg,
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers?filter=!!invalid!!")
	assert.Equal(t, http.StatusBadRequest, resp.Code)
}

func BenchmarkBuildProviderList(b *testing.B) {
	reg := provider.NewRegistry()
	p := &testProvider{
		desc: &provider.Descriptor{
			Name:         "bench-provider",
			DisplayName:  "bench-provider",
			Description:  "Provider used in benchmarks only",
			APIVersion:   "v1",
			Version:      semver.MustParse("1.0.0"),
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Category:     "bench",
			Schema:       schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{}),
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{}),
			},
		},
	}
	_ = reg.Register(p)
	for b.Loop() {
		buildProviderList(reg)
	}
}

func TestEnsureAPIProvider_NilPool(t *testing.T) {
	hctx := &api.HandlerContext{
		ProviderRegistry: provider.NewRegistry(),
	}
	_, _, err := ensureAPIProvider(context.Background(), hctx, "exec")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestEnsureAPIProvider_NilOfficialProviders(t *testing.T) {
	reg := provider.NewRegistry()
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	hctx := &api.HandlerContext{
		ProviderRegistry: reg,
		PluginPool:       pool,
	}
	_, _, err := ensureAPIProvider(context.Background(), hctx, "exec")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestEnsureAPIProvider_UnknownProvider(t *testing.T) {
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	hctx := &api.HandlerContext{
		ProviderRegistry:  reg,
		PluginPool:        pool,
		OfficialProviders: officialReg,
	}
	_, _, err := ensureAPIProvider(context.Background(), hctx, "nonexistent-provider")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestEnsureAPIProvider_NoFetcher(t *testing.T) {
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	hctx := &api.HandlerContext{
		ProviderRegistry:  reg,
		PluginPool:        pool,
		OfficialProviders: officialReg,
	}
	_, _, err := ensureAPIProvider(context.Background(), hctx, "exec")
	assert.Error(t, err)
	// Pool returns a Huma error when fetcher is nil
	assert.Contains(t, err.Error(), "exec")
}

func TestEnsureAPIProvider_RegistryMiss(t *testing.T) {
	// EnsureAndAcquire succeeds (provider is already known in pool's registry)
	// but the handler context uses a different registry for lookup.
	poolReg := provider.NewRegistry()
	handlerReg := provider.NewRegistry()
	officialReg := official.NewRegistry()

	// Mark the name as known in the pool's registry so Ensure passes
	poolReg.MarkKnown("exec")

	pool := plugin.NewPool(context.Background(), nil, poolReg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	hctx := &api.HandlerContext{
		ProviderRegistry:  handlerReg, // different registry — lookup misses
		PluginPool:        pool,
		OfficialProviders: officialReg,
	}
	_, _, err := ensureAPIProvider(context.Background(), hctx, "exec")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestGetProvider_AutoResolve_Fallback(t *testing.T) {
	// When pool has no fetcher, get-provider returns the pool error (502)
	_, testAPI := humatest.New(t)
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	var shutting int32
	hctx := &api.HandlerContext{
		Config:            &config.Config{},
		IsShuttingDown:    &shutting,
		StartTime:         time.Now(),
		ProviderRegistry:  reg,
		PluginPool:        pool,
		OfficialProviders: officialReg,
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers/exec")
	assert.Equal(t, http.StatusBadGateway, resp.Code)
}

func TestGetProviderSchema_AutoResolve_Fallback(t *testing.T) {
	// When pool has no fetcher, get-provider-schema returns the pool error (502)
	_, testAPI := humatest.New(t)
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	var shutting int32
	hctx := &api.HandlerContext{
		Config:            &config.Config{},
		IsShuttingDown:    &shutting,
		StartTime:         time.Now(),
		ProviderRegistry:  reg,
		PluginPool:        pool,
		OfficialProviders: officialReg,
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers/exec/schema")
	assert.Equal(t, http.StatusBadGateway, resp.Code)
}

func TestGetProvider_NoPool_Returns404(t *testing.T) {
	// When no pool is configured, unknown providers return 404
	_, testAPI := humatest.New(t)
	reg := provider.NewRegistry()

	var shutting int32
	hctx := &api.HandlerContext{
		Config:           &config.Config{},
		IsShuttingDown:   &shutting,
		StartTime:        time.Now(),
		ProviderRegistry: reg,
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers/exec")
	assert.Equal(t, http.StatusNotFound, resp.Code)
}

func TestEnsureAPIProvider_Success(t *testing.T) {
	// When pool has an adopted entry and the provider is registered in the
	// handler's registry, ensureAPIProvider should return the provider.
	reg := newRegistryWithProvider(t, "exec")
	officialReg := official.NewRegistry()
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	// Adopt a mock client so EnsureAndAcquire succeeds
	dep := solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider}
	pool.Adopt("exec", new(plugin.Client), dep, nil)

	hctx := &api.HandlerContext{
		ProviderRegistry:  reg,
		PluginPool:        pool,
		OfficialProviders: officialReg,
	}
	p, release, err := ensureAPIProvider(context.Background(), hctx, "exec")
	require.NoError(t, err)
	require.NotNil(t, p)
	require.NotNil(t, release)
	assert.Equal(t, "exec", p.Descriptor().Name)
	release()
}

// pinningPool is an api.PluginPool fake whose acquisition pins every dep to a
// fixed version, regardless of the declared constraint, and counts releases.
type pinningPool struct {
	pinVersion string
	// invalid makes EnsureAndAcquire return an acquisition with no deps,
	// violating the index-alignment contract.
	invalid  bool
	gotDeps  []solution.PluginDependency
	releases atomic.Int32
}

func (p *pinningPool) EnsureAndAcquire(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
	p.gotDeps = append(p.gotDeps, deps...)
	if p.invalid {
		return plugin.NewAcquisition(nil, func() { p.releases.Add(1) }), nil
	}
	pinned := make([]solution.PluginDependency, len(deps))
	copy(pinned, deps)
	for i := range pinned {
		pinned[i].Version = p.pinVersion
	}
	return plugin.NewAcquisition(pinned, func() { p.releases.Add(1) }), nil
}

func (p *pinningPool) Shutdown() {}

func newVersionedTestProvider(name, version, inputProp string) *testProvider {
	return &testProvider{
		desc: &provider.Descriptor{
			Name:         name,
			DisplayName:  name,
			Description:  "A versioned test provider for unit tests",
			APIVersion:   "v1",
			Version:      semver.MustParse(version),
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Category:     "test",
			Schema:       schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{inputProp: schemahelper.StringProp("Input")}),
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{"output": schemahelper.StringProp("Output")}),
			},
		},
	}
}

// TestProviderEndpoints_UseAcquiredVersion verifies that when the declared
// dependency is "latest" but the pool acquired v1, detail and schema responses
// come from v1 even though a newer v2 is also registered.
func TestProviderEndpoints_UseAcquiredVersion(t *testing.T) {
	const name = "exec"
	comp := provider.NewCompositeRegistry()
	for _, v := range []struct{ version, prop string }{{"1.0.0", "v1Input"}, {"2.0.0", "v2Input"}} {
		require.NoError(t, comp.RegisterExternal(
			newVersionedTestProvider(name, v.version, v.prop),
			provider.WithCatalogName(official.CatalogName),
			provider.WithRegistrationVersion(semver.MustParse(v.version)),
		))
	}

	pool := &pinningPool{pinVersion: "1.0.0"}
	_, testAPI := humatest.New(t)
	var shutting int32
	hctx := &api.HandlerContext{
		Config:            &config.Config{},
		IsShuttingDown:    &shutting,
		StartTime:         time.Now(),
		ProviderRegistry:  provider.NewRegistry(),
		CompositeRegistry: comp,
		PluginPool:        pool,
		OfficialProviders: official.NewRegistry(),
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers/" + name)
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assert.Contains(t, resp.Body.String(), `"version":"1.0.0"`)
	assert.Contains(t, resp.Body.String(), "v1Input")
	assert.NotContains(t, resp.Body.String(), "v2Input")

	resp = testAPI.Get("/v1/providers/" + name + "/schema")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assert.Contains(t, resp.Body.String(), "v1Input")
	assert.NotContains(t, resp.Body.String(), "v2Input")

	require.Len(t, pool.gotDeps, 2)
	for _, dep := range pool.gotDeps {
		assert.Equal(t, "latest", dep.Version, "endpoint must request the declared constraint")
	}
	assert.Equal(t, int32(2), pool.releases.Load(), "each request must release its acquisition")
}

// TestEnsureAPIProvider_InvalidAcquisition verifies that a pool returning an
// acquisition that is not index-aligned yields a 500 instead of a panic, and
// the acquisition is still released.
func TestEnsureAPIProvider_InvalidAcquisition(t *testing.T) {
	pool := &pinningPool{invalid: true}
	hctx := &api.HandlerContext{
		ProviderRegistry:  provider.NewRegistry(),
		PluginPool:        pool,
		OfficialProviders: official.NewRegistry(),
	}
	p, release, err := ensureAPIProvider(context.Background(), hctx, "exec")
	require.Error(t, err)
	assert.Nil(t, p)
	assert.Nil(t, release)
	var se huma.StatusError
	require.ErrorAs(t, err, &se)
	assert.Equal(t, http.StatusInternalServerError, se.GetStatus())
	assert.Contains(t, err.Error(), plugin.ErrInvalidAcquisition.Error())
	assert.Equal(t, int32(1), pool.releases.Load())
}

func TestGetProvider_AutoResolve_Adopted(t *testing.T) {
	// When pool has an adopted entry but the provider is NOT registered,
	// the detail endpoint should return 404 because EnsureAndAcquire
	// succeeds (entry exists) but the registry lookup in the handler fails.
	_, testAPI := humatest.New(t)
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	// Adopt entry but do NOT register provider — simulates post-spawn
	// where pool entry exists but registry lookup in handler fails.
	dep := solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider}
	pool.Adopt("exec", new(plugin.Client), dep, nil)

	var shutting int32
	hctx := &api.HandlerContext{
		Config:            &config.Config{},
		IsShuttingDown:    &shutting,
		StartTime:         time.Now(),
		ProviderRegistry:  reg,
		PluginPool:        pool,
		OfficialProviders: officialReg,
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	// Provider is not in registry, pool entry is adopted but no provider
	// registered — ensureAPIProvider succeeds (EnsureAndAcquire) but then
	// ProviderRegistry.Get fails, returning 404.
	resp := testAPI.Get("/v1/providers/exec")
	assert.Equal(t, http.StatusNotFound, resp.Code)
}

func TestGetProviderSchema_AutoResolve_Adopted(t *testing.T) {
	// Same as above but for the schema endpoint.
	_, testAPI := humatest.New(t)
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	dep := solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider}
	pool.Adopt("exec", new(plugin.Client), dep, nil)

	var shutting int32
	hctx := &api.HandlerContext{
		Config:            &config.Config{},
		IsShuttingDown:    &shutting,
		StartTime:         time.Now(),
		ProviderRegistry:  reg,
		PluginPool:        pool,
		OfficialProviders: officialReg,
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers/exec/schema")
	assert.Equal(t, http.StatusNotFound, resp.Code)
}

func TestRegisterProviderEndpoints_DetailWithOperations(t *testing.T) {
	t.Parallel()

	_, testAPI := humatest.New(t)
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&testProvider{
		desc: &provider.Descriptor{
			Name:         "ops-provider",
			DisplayName:  "Ops Provider",
			Description:  "Provider with rich operation descriptors",
			APIVersion:   "v1",
			Version:      semver.MustParse("1.5.0"),
			Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
			Operations: []provider.OperationDescriptor{
				{
					Name:         "get_item",
					Description:  "Fetch an item",
					Capabilities: []provider.Capability{provider.CapabilityFrom},
					IsWrite:      false,
					InputSchema:  schemahelper.ObjectSchema([]string{"id"}, map[string]*jsonschema.Schema{"id": schemahelper.StringProp("Item ID")}),
				},
				{
					Name:         "create_item",
					Description:  "Create an item",
					Capabilities: []provider.Capability{provider.CapabilityAction},
					IsWrite:      true,
					InputSchema: &jsonschema.Schema{
						Type:     "object",
						Required: []string{"payload"},
						Properties: map[string]*jsonschema.Schema{
							"payload": {
								Type:     "object",
								Required: []string{"title"},
								Properties: map[string]*jsonschema.Schema{
									"title":       {Type: "string"},
									"snowflakeId": {Type: "integer", Default: []byte(`9007199254740993`)},
								},
							},
						},
					},
					OutputSchema: &jsonschema.Schema{
						Type:                 "object",
						AdditionalProperties: &jsonschema.Schema{Type: "string"},
					},
					Examples: []provider.Example{{Name: "Basic", Description: "Create item", YAML: "operation: create_item\n"}},
				},
			},
			Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
				"operation": schemahelper.StringProp("Operation name"),
			}),
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom:   schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{"item": schemahelper.StringProp("Item")}),
				provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{"success": schemahelper.BoolProp("Success")}),
			},
		},
	}))

	require.NoError(t, reg.Register(&testProvider{
		desc: &provider.Descriptor{
			Name:         "read-only-ops",
			DisplayName:  "Read Only Ops",
			Description:  "Provider whose operations are all reads",
			APIVersion:   "v1",
			Version:      semver.MustParse("1.0.0"),
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Operations: []provider.OperationDescriptor{
				{Name: "get_item", Description: "Read item", Capabilities: []provider.Capability{provider.CapabilityFrom}, IsWrite: false},
			},
			Schema: schemahelper.ObjectSchema([]string{"operation"}, map[string]*jsonschema.Schema{
				"operation": schemahelper.StringProp("Operation name"),
			}),
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{"item": schemahelper.StringProp("Item")}),
			},
		},
	}))

	var shutting int32
	hctx := &api.HandlerContext{
		Config:           &config.Config{},
		IsShuttingDown:   &shutting,
		StartTime:        time.Now(),
		ProviderRegistry: reg,
	}
	RegisterProviderEndpoints(testAPI, hctx, "/v1")

	resp := testAPI.Get("/v1/providers/ops-provider")
	require.Equal(t, http.StatusOK, resp.Code)
	body := resp.Body.String()
	assert.Contains(t, body, `"writeOperations":["create_item"]`)
	assert.Contains(t, body, `"name":"get_item"`)
	assert.Contains(t, body, `"isWrite":false`)
	assert.Contains(t, body, `"name":"create_item"`)
	assert.Contains(t, body, `"isWrite":true`)
	assert.Contains(t, body, `"required":["title"]`)
	assert.Contains(t, body, `"additionalProperties":{"type":"string"}`)
	assert.Contains(t, body, `9007199254740993`)
	assert.NotContains(t, body, `9007199254740992`)

	// All-reads classifier preserves empty non-nil writeOperations: [].
	respReadOnly := testAPI.Get("/v1/providers/read-only-ops")
	require.Equal(t, http.StatusOK, respReadOnly.Code)
	assert.Contains(t, respReadOnly.Body.String(), `"writeOperations":[]`)

	// Verify OpenAPI spec generation succeeds without schema panics.
	assert.NotNil(t, testAPI.OpenAPI())
}
