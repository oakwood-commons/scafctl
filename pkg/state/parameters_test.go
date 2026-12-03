// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// paramResolver builds a resolver that reads parameters through the parameter
// provider with the given inputs.
func paramResolver(name string, sensitive bool, inputs map[string]*spec.ValueRef) *resolver.Resolver {
	return &resolver.Resolver{
		Name:      name,
		Sensitive: sensitive,
		Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{
			{Provider: "parameter", Inputs: inputs},
		}},
	}
}

var (
	dynamicKeyExpr = celexp.Expression("_.name")
	flagResolver   = "flag"
)

func keyInput(name string) map[string]*spec.ValueRef {
	return map[string]*spec.ValueRef{"key": literalValueRef(name)}
}

func TestSensitiveParameters(t *testing.T) {
	t.Parallel()

	credentialBacked := func(names ...string) *resolver.Context {
		rctx := resolver.NewContext()
		for _, name := range names {
			rctx.SetResult(name, &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, CredentialBacked: true})
		}
		return rctx
	}

	tests := map[string]struct {
		resolvers []*resolver.Resolver
		rctx      *resolver.Context
		wantKeys  []string
		wantAll   bool
	}{
		"nothing sensitive": {
			resolvers: []*resolver.Resolver{paramResolver("env", false, keyInput("env"))},
		},
		"sensitive resolver by key": {
			resolvers: []*resolver.Resolver{
				paramResolver("token", true, keyInput("token")),
				paramResolver("env", false, keyInput("env")),
			},
			wantKeys: []string{"token"},
		},
		"credential-backed result marks its parameters": {
			resolvers: []*resolver.Resolver{
				paramResolver("apiKey", false, keyInput("api-key")),
				paramResolver("env", false, keyInput("env")),
			},
			rctx:     credentialBacked("apiKey"),
			wantKeys: []string{"api-key"},
		},
		"alias list": {
			resolvers: []*resolver.Resolver{paramResolver("token", true, map[string]*spec.ValueRef{
				"keys": literalValueRef([]any{"token", "t", 7}),
			})},
			wantKeys: []string{"token", "t"},
		},
		"typed alias list": {
			resolvers: []*resolver.Resolver{paramResolver("token", true, map[string]*spec.ValueRef{
				"keys": literalValueRef([]string{"token", "t"}),
			})},
			wantKeys: []string{"token", "t"},
		},
		"all parameters": {
			resolvers: []*resolver.Resolver{paramResolver("everything", true, map[string]*spec.ValueRef{
				"all": literalValueRef(true),
			})},
			wantAll: true,
		},
		"all false reads nothing extra": {
			resolvers: []*resolver.Resolver{paramResolver("some", true, map[string]*spec.ValueRef{
				"all": literalValueRef(false), "key": literalValueRef("only"),
			})},
			wantKeys: []string{"only"},
		},
		"dynamic key cannot be resolved statically": {
			resolvers: []*resolver.Resolver{paramResolver("dyn", true, map[string]*spec.ValueRef{
				"key": {Expr: &dynamicKeyExpr},
			})},
			wantAll: true,
		},
		"dynamic all cannot be resolved statically": {
			resolvers: []*resolver.Resolver{paramResolver("dyn", true, map[string]*spec.ValueRef{
				"all": {Resolver: &flagResolver},
			})},
			wantAll: true,
		},
		"a sensitive resolver invoking a call may read any parameter": {
			resolvers: []*resolver.Resolver{{
				Name: "viaCall", Sensitive: true,
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{CallRef: spec.CallRef{Call: "fetch-token"}}}},
			}},
			wantAll: true,
		},
		"a sensitive resolver using another provider reads no parameters": {
			resolvers: []*resolver.Resolver{{
				Name: "static", Sensitive: true,
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static", Inputs: keyInput("token")}}},
			}},
		},
		"resolvers without a resolve phase or nil are skipped": {
			resolvers: []*resolver.Resolver{nil, {Name: "noresolve", Sensitive: true}},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scope := sensitiveParameters(tt.resolvers, tt.rctx)
			assert.Equal(t, tt.wantAll, scope.all)
			got := make([]string, 0, len(scope.keys))
			for key := range scope.keys {
				got = append(got, key)
			}
			assert.ElementsMatch(t, tt.wantKeys, got)
			assert.Equal(t, !tt.wantAll && len(tt.wantKeys) == 0, scope.empty())
		})
	}
}

func TestRedactCovered(t *testing.T) {
	t.Parallel()

	params := map[string]any{"token": "hunter2", "env": "prod", "nested": map[string]any{"a": "b"}}
	mask := any(redact.RedactedPlaceholder)

	t.Run("masks only the parameters sensitive resolvers read", func(t *testing.T) {
		t.Parallel()
		scope := sensitiveParameters([]*resolver.Resolver{
			paramResolver("token", true, keyInput("token")),
			paramResolver("env", false, keyInput("env")),
		}, nil)
		got := redactCovered(scope, params, mask)
		assert.Equal(t, map[string]any{"token": redact.RedactedPlaceholder, "env": "prod", "nested": map[string]any{"a": "b"}}, got)
		assert.Equal(t, "hunter2", params["token"], "the caller's map must not be modified")
	})

	t.Run("masks everything when a sensitive resolver reads all", func(t *testing.T) {
		t.Parallel()
		scope := sensitiveParameters([]*resolver.Resolver{
			paramResolver("all", true, map[string]*spec.ValueRef{"all": literalValueRef(true)}),
		}, nil)
		got := redactCovered(scope, params, mask)
		for name, value := range got {
			assert.Equal(t, redact.RedactedPlaceholder, value, name)
		}
		assert.Len(t, got, len(params))
	})

	t.Run("returns the same map when nothing is sensitive", func(t *testing.T) {
		t.Parallel()
		scope := sensitiveParameters([]*resolver.Resolver{paramResolver("env", false, keyInput("env"))}, nil)
		assert.Equal(t, params, redactCovered(scope, params, mask))
	})

	t.Run("empty parameters stay empty", func(t *testing.T) {
		t.Parallel()
		scope := sensitiveParameters([]*resolver.Resolver{paramResolver("t", true, keyInput("t"))}, nil)
		assert.Empty(t, redactCovered(scope, nil, mask))
	})

	t.Run("string valued parameters are masked the same way", func(t *testing.T) {
		t.Parallel()
		scope := sensitiveParameters([]*resolver.Resolver{paramResolver("token", true, keyInput("token"))}, nil)
		got := redactCovered(scope, map[string]string{"token": "hunter2", "env": "prod"}, redact.RedactedPlaceholder)
		assert.Equal(t, map[string]string{"token": redact.RedactedPlaceholder, "env": "prod"}, got)
	})
}

func TestWithoutRedactedParameters(t *testing.T) {
	t.Parallel()

	saved := map[string]any{"env": "prod", "token": redact.RedactedPlaceholder}
	assert.Equal(t, map[string]any{"env": "prod"}, withoutRedactedParameters(saved))
	assert.Equal(t, redact.RedactedPlaceholder, saved["token"], "the loaded document is not modified")

	clean := map[string]any{"env": "prod"}
	assert.Equal(t, clean, withoutRedactedParameters(clean))
	assert.Empty(t, withoutRedactedParameters(nil))
}

// assertNoSecretWritten fails when the secret appears anywhere in a document
// the backend was asked to save.
func assertNoSecretWritten(t *testing.T, backend *mockBackendProvider, secret string) {
	t.Helper()
	for _, call := range backend.saveCalls {
		raw, err := json.Marshal(call["data"])
		require.NoError(t, err)
		assert.NotContains(t, string(raw), secret)
	}
}

// TestManagerSave_RedactsSensitiveParameters proves the value passed with -r
// for a sensitive (or credential-backed) parameter never reaches the document
// handed to the save target, in the full and the intent projection.
func TestManagerSave_RedactsSensitiveParameters(t *testing.T) {
	t.Parallel()

	solMeta := SolutionMeta{Name: "app", Version: "1.0.0"}
	newMgr := func(t *testing.T) (*Manager, *mockBackendProvider, *mockBackendProvider) {
		t.Helper()
		full, intent := &mockBackendProvider{}, &mockBackendProvider{}
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(namedMockBackend("mock-full", full)))
		require.NoError(t, reg.Register(namedMockBackend("mock-intent", intent)))
		cfg := &Config{
			Load: &LoadConfig{Provider: "mock-full", Inputs: map[string]*spec.ValueRef{"path": literalValueRef("state.json")}},
			Save: []SaveTarget{
				{Extends: ExtendsLoad},
				{Provider: "mock-intent", Format: FormatIntent, Inputs: map[string]*spec.ValueRef{"path": literalValueRef("intent.json")}},
			},
		}
		return NewManager(cfg, reg, settings.RuntimeProvenance{}), full, intent
	}
	savedParams := func(t *testing.T, backend *mockBackendProvider) map[string]any {
		t.Helper()
		require.Len(t, backend.saveCalls, 1)
		data, ok := backend.saveCalls[0]["data"].(map[string]any)
		require.True(t, ok)
		params, ok := data["parameters"].(map[string]any)
		require.True(t, ok)
		return params
	}

	savedCommandParameters := func(t *testing.T, backend *mockBackendProvider) map[string]any {
		t.Helper()
		require.Len(t, backend.saveCalls, 1)
		data, ok := backend.saveCalls[0]["data"].(map[string]any)
		require.True(t, ok)
		command, ok := data["command"].(map[string]any)
		require.True(t, ok)
		params, ok := command["parameters"].(map[string]any)
		require.True(t, ok)
		return params
	}

	t.Run("a sensitive resolver's parameter is masked in every projection", func(t *testing.T) {
		t.Parallel()
		mgr, full, intent := newMgr(t)
		params := map[string]any{"token": "hunter2-secret", "env": "prod"}
		resolvers := []*resolver.Resolver{
			paramResolver("token", true, keyInput("token")),
			paramResolver("env", false, keyInput("env")),
		}
		sd := NewData()

		_, err := mgr.Save(context.Background(), sd, resolver.NewContext(), resolvers, params, nil, solMeta, nil)
		require.NoError(t, err)

		for name, backend := range map[string]*mockBackendProvider{"full": full, "intent": intent} {
			got := savedParams(t, backend)
			assert.Equal(t, redact.RedactedPlaceholder, got["token"], name)
			assert.Equal(t, "prod", got["env"], name)
			assertNoSecretWritten(t, backend, "hunter2-secret")
		}
		assert.Equal(t, "hunter2-secret", params["token"], "the run's own parameters stay intact")
	})

	t.Run("a credential-backed resolver's parameter is masked", func(t *testing.T) {
		t.Parallel()
		mgr, full, _ := newMgr(t)
		rctx := resolver.NewContext()
		rctx.SetResult("apiKey", &resolver.ExecutionResult{Status: resolver.ExecutionStatusSuccess, CredentialBacked: true})
		resolvers := []*resolver.Resolver{paramResolver("apiKey", false, keyInput("api-key"))}

		_, err := mgr.Save(context.Background(), NewData(), rctx, resolvers,
			map[string]any{"api-key": "k-123456"}, nil, solMeta, nil)
		require.NoError(t, err)
		assert.Equal(t, redact.RedactedPlaceholder, savedParams(t, full)["api-key"])
	})

	t.Run("the invocation record of the full document is masked too", func(t *testing.T) {
		t.Parallel()
		mgr, full, _ := newMgr(t)
		cli := map[string]string{"token": "hunter2-secret", "env": "prod"}
		sd := NewData()
		sd.Command = CommandInfo{Subcommand: "run solution", Parameters: cli}

		_, err := mgr.Save(context.Background(), sd, resolver.NewContext(),
			[]*resolver.Resolver{paramResolver("token", true, keyInput("token"))},
			map[string]any{"token": "hunter2-secret", "env": "prod"}, nil, solMeta, nil)
		require.NoError(t, err)

		assert.Equal(t, map[string]any{"token": redact.RedactedPlaceholder, "env": "prod"}, savedCommandParameters(t, full))
		assertNoSecretWritten(t, full, "hunter2-secret")
		assert.Equal(t, "hunter2-secret", cli["token"], "the caller's invocation map keeps its values")
	})

	t.Run("parameters of ordinary resolvers are saved as before", func(t *testing.T) {
		t.Parallel()
		mgr, full, _ := newMgr(t)
		_, err := mgr.Save(context.Background(), NewData(), resolver.NewContext(),
			[]*resolver.Resolver{paramResolver("env", false, keyInput("env"))},
			map[string]any{"env": "prod"}, nil, solMeta, nil)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"env": "prod"}, savedParams(t, full))
	})
}

// TestManagerCheckpoint_RedactsSensitiveInvocation proves the interim
// checkpoint write, which leaves the saved parameter set as loaded, still
// masks the -r values of the current invocation.
func TestManagerCheckpoint_RedactsSensitiveInvocation(t *testing.T) {
	t.Parallel()

	backend := &mockBackendProvider{}
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(backend))
	cfg := &Config{
		Save: []SaveTarget{{
			Provider: "mock-state", Checkpoint: true,
			Inputs: map[string]*spec.ValueRef{"path": literalValueRef("state.json")},
		}},
	}
	mgr := NewManager(cfg, reg, settings.RuntimeProvenance{})

	sd := NewData()
	sd.Command = CommandInfo{Subcommand: "run solution", Parameters: map[string]string{"token": "hunter2-secret", "env": "prod"}}

	err := mgr.Checkpoint(context.Background(), sd, resolver.NewContext(),
		[]*resolver.Resolver{paramResolver("token", true, keyInput("token"))},
		map[string]any{"token": "hunter2-secret", "env": "prod"}, nil, SolutionMeta{Name: "app", Version: "1.0.0"}, nil)
	require.NoError(t, err)

	require.Len(t, backend.saveCalls, 1)
	data, ok := backend.saveCalls[0]["data"].(map[string]any)
	require.True(t, ok)
	command, ok := data["command"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"token": redact.RedactedPlaceholder, "env": "prod"}, command["parameters"])
	assertNoSecretWritten(t, backend, "hunter2-secret")
}

// TestManagerLoad_DoesNotReplayMaskedParameters proves a parameter that was
// persisted masked is treated as not supplied on the next run, and that the
// value passed again on the command line wins.
func TestManagerLoad_DoesNotReplayMaskedParameters(t *testing.T) {
	t.Parallel()

	saved := NewData()
	saved.Parameters["env"] = "prod"
	saved.Parameters["token"] = redact.RedactedPlaceholder
	backend := &mockBackendProvider{loadData: saved}
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(backend))
	cfg := &Config{
		Load: &LoadConfig{Provider: "mock-state", Inputs: map[string]*spec.ValueRef{"path": literalValueRef("state.json")}},
	}
	mgr := NewManager(cfg, reg, settings.RuntimeProvenance{})

	result, err := mgr.Load(context.Background(), nil, CommandInfo{})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"env": "prod"}, result.MergedParams, "the masked value must not be replayed as the parameter")
	assert.Equal(t, redact.RedactedPlaceholder, result.Data.Parameters["token"], "the loaded document keeps what was persisted")

	result, err = mgr.Load(context.Background(), map[string]any{"token": "fresh-secret"}, CommandInfo{})
	require.NoError(t, err)
	assert.Equal(t, "fresh-secret", result.MergedParams["token"], "a value passed again wins")
	assert.Equal(t, "prod", result.MergedParams["env"])
}
