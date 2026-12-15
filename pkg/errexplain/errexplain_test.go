// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package errexplain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExplain_ExecutionError(t *testing.T) {
	exp := Explain(`resolver "myApi" failed in resolve phase (step 0, provider http): connection refused`)
	assert.Equal(t, "resolver_execution", exp.Category)
	assert.Contains(t, exp.Summary, "myApi")
	assert.Contains(t, exp.Summary, "resolve")
	assert.Contains(t, exp.RootCause, "connection refused")
	// HTTP-specific suggestions
	assert.True(t, len(exp.Suggestions) > 3)
}

func TestExplain_TypeCoercion(t *testing.T) {
	exp := Explain(`resolver "age": type coercion from string to int failed after resolve phase: cannot parse "abc"`)
	assert.Equal(t, "type_coercion", exp.Category)
	assert.Contains(t, exp.Summary, "string")
	assert.Contains(t, exp.Summary, "int")
}

func TestExplain_ValidationFailed(t *testing.T) {
	exp := Explain(`resolver "email" validation failed: must be a valid email`)
	assert.Equal(t, "validation", exp.Category)
	assert.Contains(t, exp.RootCause, "must be a valid email")
}

func TestExplain_CircularDependency(t *testing.T) {
	exp := Explain(`circular dependency detected: a → b → a`)
	assert.Equal(t, "dependency", exp.Category)
	assert.Contains(t, exp.RootCause, "a → b → a")
}

func TestExplain_CELUndeclaredRef(t *testing.T) {
	exp := Explain(`undeclared reference to 'foo'`)
	assert.Equal(t, "cel_expression", exp.Category)
	assert.Contains(t, exp.Summary, "foo")
}

func TestExplain_StateRefStateDependent(t *testing.T) {
	exp := Explain(`state.enabled references state-dependent resolver(s) [saved]: those resolvers read state (or depend on one that does), so they cannot run before state is loaded (circular dependency)`)
	assert.Equal(t, "state", exp.Category)
	assert.Contains(t, exp.Summary, "state.enabled")
	assert.Contains(t, exp.RootCause, "saved")
	assert.NotEmpty(t, exp.Suggestions)
}

func TestExplain_StateRefUnknown(t *testing.T) {
	exp := Explain(`state.load.inputs.path references unknown resolver(s) [typo]: no such resolver is defined in the solution`)
	assert.Equal(t, "state", exp.Category)
	assert.Contains(t, exp.Summary, "state.load.inputs.path")
	assert.Contains(t, exp.RootCause, "typo")
	assert.NotEmpty(t, exp.Suggestions)
}

func TestExplain_StateSchemaVersionUnsupported(t *testing.T) {
	exp := Explain(`state load: unsupported state schema version: file version 4 is newer than supported version 3; upgrade scafctl`)
	assert.Equal(t, "state", exp.Category)
	assert.Contains(t, exp.Summary, "4")
	assert.Contains(t, exp.Summary, "3")
	assert.Contains(t, exp.RootCause, "newer version of scafctl")
	assert.NotEmpty(t, exp.Suggestions)
	assert.Contains(t, exp.Suggestions[0], "Upgrade scafctl")
}

func TestExplain_StateSchemaVersionIncompatible(t *testing.T) {
	exp := Explain(`state load: incompatible state schema version: file version 1 is older than the minimum supported version 2; delete the state file and recreate it`)
	assert.Equal(t, "state", exp.Category)
	assert.Contains(t, exp.Summary, "1")
	assert.Contains(t, exp.Summary, "2")
	assert.Contains(t, exp.RootCause, "breaking change")
	assert.NotEmpty(t, exp.Suggestions)
	assert.Contains(t, exp.Suggestions[0], "Delete the state file")
}

func TestExplain_CELNoOverload(t *testing.T) {
	exp := Explain(`found no matching overload for 'size'`)
	assert.Equal(t, "cel_expression", exp.Category)
	assert.Contains(t, exp.Summary, "size")
}

func TestExplain_NoSuchKey(t *testing.T) {
	exp := Explain(`no such key: statusCode`)
	assert.Equal(t, "data_access", exp.Category)
	assert.Contains(t, exp.Summary, "statusCode")
}

func TestExplain_NoSuchKey_HTTPHint(t *testing.T) {
	exp := Explain(`http provider: no such key: data`)
	assert.Equal(t, "data_access", exp.Category)
	// Should include HTTP-specific suggestion
	found := false
	for _, s := range exp.Suggestions {
		if s == "HTTP provider returns {statusCode, body, headers} - access response fields via body.<field>" {
			found = true
		}
	}
	assert.True(t, found, "should include HTTP-specific suggestion")
}

func TestExplain_PhaseTimeout(t *testing.T) {
	exp := Explain(`phase 2 timed out with 3 resolvers still waiting`)
	assert.Equal(t, "timeout", exp.Category)
	assert.Contains(t, exp.Summary, "Phase 2")
}

func TestExplain_ValueSize(t *testing.T) {
	exp := Explain(`resolver "bigData" value size 10485760 bytes exceeds maximum 1048576 bytes`)
	assert.Equal(t, "value_size", exp.Category)
	assert.Contains(t, exp.Summary, "bigData")
}

func TestExplain_ForEachType(t *testing.T) {
	exp := Explain(`resolver "items" transform step 1: forEach requires array input, got string`)
	assert.Equal(t, "type_mismatch", exp.Category)
	assert.Contains(t, exp.Summary, "items")
}

func TestExplain_AggregatedExecution(t *testing.T) {
	exp := Explain(`3 resolver(s) failed`)
	assert.Equal(t, "multiple_failures", exp.Category)
	assert.Contains(t, exp.Summary, "3")
}

func TestExplain_Unknown(t *testing.T) {
	exp := Explain(`some completely unknown error message`)
	assert.Equal(t, "unknown", exp.Category)
	assert.Equal(t, "some completely unknown error message", exp.RootCause)
	assert.NotEmpty(t, exp.Suggestions)
}

func TestExplain_CELProvider(t *testing.T) {
	exp := Explain(`resolver "calc" failed in transform phase (step 1, provider cel): type mismatch`)
	assert.Equal(t, "resolver_execution", exp.Category)
	// CEL-specific suggestions
	found := false
	for _, s := range exp.Suggestions {
		if s == "Use evaluate_cel to test the expression independently" {
			found = true
		}
	}
	assert.True(t, found, "should include CEL-specific suggestion")
}

func TestExplain_DirectoryNotFound(t *testing.T) {
	exp := Explain(`directory "/tmp/static" does not exist: stat /tmp/static: no such file or directory`)
	assert.Equal(t, "path_resolution", exp.Category)
	assert.Contains(t, exp.Summary, "/tmp/static")
	assert.Contains(t, exp.Suggestions[0], "catalog pull")
}

func TestExplain_DirectoryNotFound_CatalogContext(t *testing.T) {
	exp := Explain(`catalog: directory "static" does not exist: stat static: no such file or directory`)
	assert.Equal(t, "path_resolution", exp.Category)
	assert.Contains(t, exp.RootCause, "loaded from a catalog without a bundle")
}

func TestExplain_StateMissingParams(t *testing.T) {
	exp := Explain(`state configuration requires parameters [project, env] that were not supplied: state: resolve load inputs: failed to execute template`)
	assert.Equal(t, "state_configuration", exp.Category)
	assert.Contains(t, exp.Summary, "project, env")
	assert.Contains(t, exp.Suggestions[0], "-r project=<value>")
	assert.Contains(t, exp.Suggestions[0], "-r env=<value>")
	assert.Contains(t, exp.RootCause, "__params")
}

func TestExplain_PluginProtocolVersion(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		errText  string
		wantName string
		wantMin  string
	}{
		"provider with a path": {
			errText:  `registering fetched plugins: echo: configure: protocol version 1 reported by plugin "echo" (/cache/plugins/echo/1.0.0/echo) is not supported: provider plugins must report version 2 or later (this application implements version 3); upgrade the plugin by rebuilding it with a newer scafctl-plugin-sdk`,
			wantName: `Plugin "echo" (/cache/plugins/echo/1.0.0/echo) reports protocol version 1`,
			wantMin:  "2",
		},
		"auth handler": {
			errText:  `protocol version 1 reported by plugin "entra" (/p/entra) is not supported: auth handler plugins must report version 2 or later (this application implements version 3); upgrade the plugin by rebuilding it with a newer scafctl-plugin-sdk`,
			wantName: `Plugin "entra" (/p/entra) reports protocol version 1`,
			wantMin:  "2",
		},
		"a plugin whose name is unknown": {
			errText:  `protocol version -4 reported by the plugin is not supported: provider plugins must report version 2 or later (this application implements version 3); upgrade the plugin by rebuilding it with a newer scafctl-plugin-sdk`,
			wantName: "The plugin reports protocol version -4",
			wantMin:  "2",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			exp := Explain(tt.errText)

			assert.Equal(t, "plugin_protocol", exp.Category)
			assert.Contains(t, exp.Summary, tt.wantName, "the summary names the plugin, its path and the version it reports")
			assert.Contains(t, exp.RootCause, "must report protocol version "+tt.wantMin+" or later")
			assert.Contains(t, exp.RootCause, "implements version 3", "both sides' versions are named")
			require.NotEmpty(t, exp.Suggestions)
			assert.Contains(t, exp.Suggestions[0], "Rebuild the plugin with a newer scafctl-plugin-sdk", "the first suggestion is how to fix it")
		})
	}
}

func TestExplain_PluginHandshakeVersion(t *testing.T) {
	t.Parallel()

	exp := Explain(`registering fetched plugins: loading plugin echo from /cache/echo: handshake version 99 announced by plugin "echo" (/cache/echo) does not match the version 1 this application requires of provider plugins; the plugin and this application are from incompatible plugin generations, so rebuild the plugin with a scafctl-plugin-sdk release that matches this application, or use the release of this application that the plugin was built for`)

	assert.Equal(t, "plugin_handshake", exp.Category)
	assert.Contains(t, exp.Summary, `Plugin "echo" (/cache/echo) speaks handshake version 99`)
	assert.Contains(t, exp.Summary, "requires version 1 of provider plugins", "both sides' versions are named")
	assert.Contains(t, exp.RootCause, "different plugin generation")
	require.NotEmpty(t, exp.Suggestions)
	assert.Contains(t, exp.Suggestions[0], "Rebuild the plugin with a scafctl-plugin-sdk release that matches this application")
	assert.Contains(t, exp.Suggestions[1], "upgrade the application instead")

	auth := Explain(`handshake version 1 announced by the plugin does not match the version 2 this application requires of auth handler plugins`)
	assert.Equal(t, "plugin_handshake", auth.Category)
	assert.Contains(t, auth.Summary, "requires version 2 of auth handler plugins")
}

func TestExplain_UpperFirst(t *testing.T) {
	t.Parallel()

	assert.Empty(t, upperFirst(""))
	assert.Equal(t, "Plugin", upperFirst("plugin"))
	assert.Equal(t, "Already", upperFirst("Already"))
}

func BenchmarkExplain(b *testing.B) {
	errors := []string{
		`resolver "api" failed in resolve phase (step 0, provider http): connection refused`,
		`circular dependency detected: a → b → a`,
		`undeclared reference to 'foo'`,
		`some unknown error`,
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Explain(errors[i%len(errors)])
	}
}
