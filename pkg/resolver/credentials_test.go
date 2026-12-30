// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package resolver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr/funcr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/celprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/debugprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/gotmplprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/secretprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type stubCredResolver struct {
	secrets map[string]string
	tokens  map[string]string
}

func (s *stubCredResolver) ResolveSecret(_ context.Context, name string) (string, error) {
	return s.secrets[name], nil
}

func (s *stubCredResolver) ResolveToken(_ context.Context, req spec.TokenRef) (string, error) {
	return s.tokens[req.Handler], nil
}

func TestResolverCredentials_SensitiveVsNonSensitiveScrubbing(t *testing.T) {
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(staticprovider.New()))
	require.NoError(t, reg.Register(celprovider.NewCelProvider()))

	var sensitiveRes, derivedNonSensitive, directNonSensitive Resolver
	require.NoError(t, yaml.Unmarshal([]byte(`
name: rawToken
sensitive: true
resolve:
  with:
    - provider: static
      inputs:
        value:
          tkn: github
transform:
  with:
    - provider: cel
      inputs:
        expression: "'Bearer ' + __self"
`), &sensitiveRes))

	require.NoError(t, yaml.Unmarshal([]byte(`
name: accidentalEcho
sensitive: false
resolve:
  with:
    - provider: cel
      inputs:
        expression: "'header=' + _.rawToken"
`), &derivedNonSensitive))

	require.NoError(t, yaml.Unmarshal([]byte(`
name: directUnmarked
sensitive: false
resolve:
  with:
    - provider: static
      inputs:
        value:
          scrt: npm-token
`), &directNonSensitive))

	ctx := spec.WithCredentialResolver(context.Background(), &stubCredResolver{
		secrets: map[string]string{"npm-token": "npm_secret_token_4444"},
		tokens:  map[string]string{"github": "gho_secret_token_5555"},
	})

	exec := NewExecutor(reg)
	outCtx, err := exec.Execute(ctx, []*Resolver{&sensitiveRes, &derivedNonSensitive, &directNonSensitive}, nil)
	require.NoError(t, err)

	rctx, ok := FromContext(outCtx)
	require.True(t, ok)

	// sensitive: true resolver retains full unredacted derived value in memory for downstream consumers.
	rawRes, ok := rctx.GetResult("rawToken")
	require.True(t, ok)
	assert.Equal(t, "Bearer gho_secret_token_5555", rawRes.Value)

	// Downstream non-sensitive resolver echoing the derived secret has it scrubbed!
	echoRes, ok := rctx.GetResult("accidentalEcho")
	require.True(t, ok)
	assert.Equal(t, "header=[REDACTED]", echoRes.Value)

	// Non-sensitive resolver reading scrt: directly has its output scrubbed!
	directRes, ok := rctx.GetResult("directUnmarked")
	require.True(t, ok)
	assert.Equal(t, "[REDACTED]", directRes.Value)
}

func TestResolverCredentials_PartialEmissionAndValidationErrorsScrubbed(t *testing.T) {
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(staticprovider.New()))

	var badCoercion Resolver
	require.NoError(t, yaml.Unmarshal([]byte(`
name: badCoerce
type: int
sensitive: false
resolve:
  with:
    - provider: static
      inputs:
        value:
          scrt: secret-non-int
`), &badCoercion))

	ctx := spec.WithCredentialResolver(context.Background(), &stubCredResolver{
		secrets: map[string]string{"secret-non-int": "not_an_int_secret_999"},
	})

	exec := NewExecutor(reg)
	outCtx, err := exec.Execute(ctx, []*Resolver{&badCoercion}, nil)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "not_an_int_secret_999")

	rctx, ok := FromContext(outCtx)
	require.True(t, ok)
	res, ok := rctx.GetResult("badCoerce")
	require.True(t, ok)
	assert.Equal(t, "[REDACTED]", res.Value)
	if res.Error != nil {
		assert.NotContains(t, res.Error.Error(), "not_an_int_secret_999")
	}
}

func TestResolverCredentials_DebugProviderFallbackStreamsScrubbed(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "false")

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(debugprovider.NewDebugProvider()))

	var stdoutRes, stderrRes Resolver
	require.NoError(t, yaml.Unmarshal([]byte(`
name: debugOut
resolve:
  with:
    - provider: debug
      inputs:
        destination: stdout
        label:
          scrt: fallback-secret
`), &stdoutRes))
	require.NoError(t, yaml.Unmarshal([]byte(`
name: debugErr
resolve:
  with:
    - provider: debug
      inputs:
        destination: stderr
        label:
          tkn: github
`), &stderrRes))

	var fbOut, fbErr bytes.Buffer
	ctx := spec.WithCredentialResolver(context.Background(), &stubCredResolver{
		secrets: map[string]string{"fallback-secret": "scrt_fallback_out_112233"},
		tokens:  map[string]string{"github": "gho_fallback_err_445566"},
	})
	ctx = provider.WithFallbackWriters(ctx, &fbOut, &fbErr)

	// Case 1: No IOStreams in context at all.
	_, err := NewExecutor(reg).Execute(ctx, []*Resolver{&stdoutRes, &stderrRes}, nil)
	require.NoError(t, err)
	assert.Contains(t, fbOut.String(), "[REDACTED]")
	assert.NotContains(t, fbOut.String(), "scrt_fallback_out_112233")
	assert.Contains(t, fbErr.String(), "[REDACTED]")
	assert.NotContains(t, fbErr.String(), "gho_fallback_err_445566")

	// Case 2: IOStreams present with nil individual destinations.
	fbOut.Reset()
	fbErr.Reset()
	ctxPartial := provider.WithIOStreams(ctx, &provider.IOStreams{Out: nil, ErrOut: nil})
	_, err = NewExecutor(reg).Execute(ctxPartial, []*Resolver{&stdoutRes, &stderrRes}, nil)
	require.NoError(t, err)
	assert.NotContains(t, fbOut.String(), "scrt_fallback_out_112233")
	assert.NotContains(t, fbErr.String(), "gho_fallback_err_445566")
}

type fakeHTTPProvider struct {
	response any
}

func (p *fakeHTTPProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "http",
		DisplayName:  "HTTP",
		Description:  "Mock HTTP provider for credential tests",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"url": {Type: "string"},
				"headers": {
					Type:                 "object",
					AdditionalProperties: &jsonschema.Schema{Type: "string"},
				},
			},
		},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: {Type: "object"},
		},
	}
}

func (p *fakeHTTPProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: p.response}, nil
}

func TestResolverCredentials_RuntimeWarningAndPublicHTTPNonRedaction(t *testing.T) {
	t.Parallel()

	t.Run("unmarked static, cel, and go-template resolvers emit one warning and redact including short or encoded secrets", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(celprovider.NewCelProvider()))
		require.NoError(t, reg.Register(gotmplprovider.NewGoTemplateProvider()))

		var unmarkedStatic, unmarkedShortStatic, unmarkedTmpl, markedSensitive Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: apiKey
type: string
resolve:
  with:
    - provider: static
      inputs:
        value:
          scrt: api-key
transform:
  with:
    - provider: cel
      inputs:
        expression: "'Bearer ' + __self"
`), &unmarkedStatic))

		require.NoError(t, yaml.Unmarshal([]byte(`
name: shortPinUnmarked
resolve:
  with:
    - provider: static
      inputs:
        value:
          scrt: short-pin
`), &unmarkedShortStatic))

		require.NoError(t, yaml.Unmarshal([]byte(`
name: encodedSecret
resolve:
  with:
    - provider: go-template
      inputs:
        name: encoded
        template: '{{ printf "%x" .tok }}'
        data:
          tok:
            tkn: github
`), &unmarkedTmpl))

		require.NoError(t, yaml.Unmarshal([]byte(`
name: validSensitivePin
type: int
sensitive: true
resolve:
  with:
    - provider: static
      inputs:
        value:
          scrt: short-pin
`), &markedSensitive))

		var outBuf, errBuf bytes.Buffer
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = settings.IntoContext(ctx, &settings.Run{BinaryName: "mycli"})
		ctx = spec.WithCredentialResolver(ctx, &stubCredResolver{
			secrets: map[string]string{
				"api-key":   "live_secret_api_key_9999",
				"short-pin": "84",
			},
			tokens: map[string]string{
				"github": "gho_live_secret_token_8888",
			},
		})
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: &outBuf, ErrOut: &errBuf})

		outCtx, err := NewExecutor(reg).Execute(ctx, []*Resolver{
			&unmarkedStatic,
			&unmarkedShortStatic,
			&unmarkedTmpl,
			&markedSensitive,
		}, nil)
		require.NoError(t, err)

		rctx, ok := FromContext(outCtx)
		require.True(t, ok)

		apiRes, ok := rctx.GetResult("apiKey")
		require.True(t, ok)
		assert.Equal(t, "Bearer [REDACTED]", apiRes.Value)
		assert.True(t, apiRes.CredentialBacked)

		shortRes, ok := rctx.GetResult("shortPinUnmarked")
		require.True(t, ok)
		assert.Equal(t, "[REDACTED]", shortRes.Value)
		assert.True(t, shortRes.CredentialBacked)

		encRes, ok := rctx.GetResult("encodedSecret")
		require.True(t, ok)
		assert.Equal(t, "[REDACTED]", encRes.Value)
		assert.True(t, encRes.CredentialBacked)

		sensRes, ok := rctx.GetResult("validSensitivePin")
		require.True(t, ok)
		assert.Equal(t, 84, sensRes.Value)
		assert.True(t, sensRes.CredentialBacked)

		stderrStr := errBuf.String()
		assert.Empty(t, outBuf.String(), "warnings must go to stderr, never stdout")
		assert.NotContains(t, stderrStr, "live_secret_api_key_9999")
		assert.NotContains(t, stderrStr, "gho_live_secret_token_8888")
		assert.NotContains(t, stderrStr, "84")
		assert.NotContains(t, stderrStr, "scafctl", "embedder-safe warning must not hardcode binary name")
		assert.Equal(t, 1, strings.Count(stderrStr, `resolver "apiKey"`), "must warn exactly once per unmarked resolver")
		assert.Equal(t, 1, strings.Count(stderrStr, `resolver "shortPinUnmarked"`))
		assert.Equal(t, 1, strings.Count(stderrStr, `resolver "encodedSecret"`))
		assert.NotContains(t, stderrStr, "validSensitivePin")
		assert.Contains(t, stderrStr, "spec.resolvers.apiKey")
	})

	t.Run("http resolver using tkn header to fetch public JSON keeps CredentialBacked false and emits zero warning", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&fakeHTTPProvider{
			response: map[string]any{
				"version": "1.2.3",
				"status":  "ok",
			},
		}))
		require.NoError(t, reg.Register(celprovider.NewCelProvider()))

		var httpRes Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: releaseVersion
type: string
resolve:
  with:
    - provider: http
      inputs:
        url: https://api.example.com/releases/latest
        headers:
          Authorization:
            tkn: github
transform:
  with:
    - provider: cel
      inputs:
        expression: "__self.version"
`), &httpRes))

		var outBuf, errBuf bytes.Buffer
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = spec.WithCredentialResolver(ctx, &stubCredResolver{
			tokens: map[string]string{"github": "gho_public_fetch_token_123456"},
		})
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: &outBuf, ErrOut: &errBuf})

		outCtx, err := NewExecutor(reg).Execute(ctx, []*Resolver{&httpRes}, nil)
		require.NoError(t, err)

		rctx, ok := FromContext(outCtx)
		require.True(t, ok)

		res, ok := rctx.GetResult("releaseVersion")
		require.True(t, ok)
		assert.Equal(t, "1.2.3", res.Value)
		assert.False(t, res.CredentialBacked, "public HTTP response containing no tracked secret must not be marked CredentialBacked")
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String(), "must not emit false-positive redaction warning when HTTP output contains no secret")
	})

	t.Run("http resolver echoing tracked credential in response scrubs secret, sets CredentialBacked, and warns", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&fakeHTTPProvider{
			response: map[string]any{
				"echoAuth": "Bearer gho_echoed_token_777777",
				"version":  "1.2.3",
			},
		}))

		var echoHTTP Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: debugEndpoint
resolve:
  with:
    - provider: http
      inputs:
        url: https://api.example.com/echo
        headers:
          Authorization:
            tkn: github
`), &echoHTTP))

		var errBuf bytes.Buffer
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = spec.WithCredentialResolver(ctx, &stubCredResolver{
			tokens: map[string]string{"github": "gho_echoed_token_777777"},
		})
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: io.Discard, ErrOut: &errBuf})

		outCtx, err := NewExecutor(reg).Execute(ctx, []*Resolver{&echoHTTP}, nil)
		require.NoError(t, err)

		rctx, ok := FromContext(outCtx)
		require.True(t, ok)
		res, ok := rctx.GetResult("debugEndpoint")
		require.True(t, ok)
		assert.True(t, res.CredentialBacked)
		assert.Equal(t, map[string]any{
			"echoAuth": "Bearer [REDACTED]",
			"version":  "1.2.3",
		}, res.Value)
		assert.Contains(t, errBuf.String(), `resolver "debugEndpoint"`)
		assert.NotContains(t, errBuf.String(), "gho_echoed_token_777777")
	})

	t.Run("placeholder credential resolver suppresses warning and tolerates int coercion on http input credentials", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&fakeHTTPProvider{response: "not-an-int-placeholder"}))
		require.NoError(t, reg.Register(staticprovider.New()))

		var httpIntRes, staticPlaceholderRes Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: buildNumber
type: int
resolve:
  with:
    - provider: http
      inputs:
        url: https://api.example.com/build
        headers:
          Authorization:
            tkn: github
`), &httpIntRes))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: previewUnmarked
resolve:
  with:
    - provider: static
      inputs:
        value:
          scrt: api-key
`), &staticPlaceholderRes))

		var errBuf bytes.Buffer
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: io.Discard, ErrOut: &errBuf})

		outCtx, err := NewExecutor(reg).Execute(ctx, []*Resolver{&httpIntRes, &staticPlaceholderRes}, nil)
		require.NoError(t, err)
		assert.Empty(t, errBuf.String(), "dry-run/preview placeholder resolver must not emit runtime stderr warnings")

		rctx, ok := FromContext(outCtx)
		require.True(t, ok)
		prevRes, ok := rctx.GetResult("previewUnmarked")
		require.True(t, ok)
		assert.Equal(t, "[REDACTED]", prevRes.Value)
		assert.True(t, prevRes.CredentialBacked)
	})

	t.Run("dedup spec.calls, fallback chains, transform failure partial emission, and seeded shaper provenance", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(celprovider.NewCelProvider()))

		calls := map[string]*spec.Call{
			"dedupShortSecret": {
				Provider: "static",
				Dedup:    true,
				Inputs: map[string]*spec.ValueRef{
					"value": {Secret: new("short-pin")},
				},
			},
		}

		var unmarkedDedup1, unmarkedDedup2, sensDedup, fallbackOK, transformFailShaper Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: zCallUnmarked
resolve:
  with:
    - call: dedupShortSecret
`), &unmarkedDedup1))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: aCallUnmarked
dependsOn:
  - zCallUnmarked
resolve:
  with:
    - call: dedupShortSecret
`), &unmarkedDedup2))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: sensCallPin
type: int
sensitive: true
dependsOn:
  - aCallUnmarked
resolve:
  with:
    - call: dedupShortSecret
`), &sensDedup))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: fallbackLiteral
resolve:
  with:
    - provider: cel
      inputs:
        expression: "1 / 0"
        unusedCred:
          scrt: short-pin
    - provider: static
      inputs:
        value: safe-fallback
`), &fallbackOK))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: failingTransformShortPin
resolve:
  with:
    - provider: static
      inputs:
        value:
          scrt: short-pin
transform:
  with:
    - provider: cel
      inputs:
        expression: "1 / 0"
`), &transformFailShaper))

		var errBuf bytes.Buffer
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = spec.WithCredentialResolver(ctx, &stubCredResolver{
			secrets: map[string]string{"short-pin": "84"},
		})
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: io.Discard, ErrOut: &errBuf})

		exec := NewExecutor(reg, WithCalls(calls), WithValidateAll(true))
		outCtx, err := exec.Execute(ctx, []*Resolver{
			&unmarkedDedup1,
			&unmarkedDedup2,
			&sensDedup,
			&fallbackOK,
			&transformFailShaper,
		}, nil)
		require.Error(t, err)

		rctx, ok := FromContext(outCtx)
		require.True(t, ok)

		zRes, ok := rctx.GetResult("zCallUnmarked")
		require.True(t, ok)
		assert.Equal(t, "[REDACTED]", zRes.Value)
		assert.True(t, zRes.CredentialBacked)

		aRes, ok := rctx.GetResult("aCallUnmarked")
		require.True(t, ok)
		assert.Equal(t, "[REDACTED]", aRes.Value)
		assert.True(t, aRes.CredentialBacked)

		sRes, ok := rctx.GetResult("sensCallPin")
		require.True(t, ok)
		assert.Equal(t, 84, sRes.Value)
		assert.True(t, sRes.CredentialBacked)

		fbRes, ok := rctx.GetResult("fallbackLiteral")
		require.True(t, ok)
		assert.Equal(t, "safe-fallback", fbRes.Value)
		assert.False(t, fbRes.CredentialBacked)
		assert.NotContains(t, errBuf.String(), "fallbackLiteral")

		tfRes, ok := rctx.GetResult("failingTransformShortPin")
		require.True(t, ok)
		assert.Equal(t, "[REDACTED]", tfRes.Value)
		assert.True(t, tfRes.CredentialBacked)
		assert.Contains(t, errBuf.String(), `resolver "failingTransformShortPin"`)

		// Seeded sensitive credential-backed result forwarded by unmarked shaper is scrubbed and warned.
		var preloadSens, echoPreload Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: preloadPin
sensitive: true
resolve:
  with:
    - provider: static
      inputs:
        value:
          scrt: short-pin
`), &preloadSens))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: echoPreloadPin
resolve:
  with:
    - provider: static
      inputs:
        value:
          rslvr: preloadPin
`), &echoPreload))

		var pass2Err bytes.Buffer
		pass2Ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		pass2Ctx = provider.WithIOStreams(pass2Ctx, &provider.IOStreams{Out: io.Discard, ErrOut: &pass2Err})

		// Non-sensitive already-scrubbed seed with CredentialBacked=true must not register its public fields as secrets.
		var nonSensSeedDecl, unrelatedPublic, shadowedTmpl Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: scrubbedSeed
resolve:
  with:
    - provider: static
      inputs:
        value: unused
`), &nonSensSeedDecl))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: checkVersion
resolve:
  with:
    - provider: static
      inputs:
        value: "1.2.3"
`), &unrelatedPublic))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: shadowedLocalData
resolve:
  with:
    - provider: go-template
      inputs:
        template: "{{ .preloadPin }}"
        data:
          preloadPin: public-override
`), &shadowedTmpl))
		require.NoError(t, reg.Register(gotmplprovider.NewGoTemplateProvider()))

		pass2Out, pass2ExecErr := NewExecutor(reg, WithSeededResults(map[string]*ExecutionResult{
			"preloadPin": sRes,
			"scrubbedSeed": {
				Value:            map[string]any{"echoAuth": "Bearer [REDACTED]", "version": "1.2.3"},
				CredentialBacked: true,
				Status:           ExecutionStatusSuccess,
			},
		})).Execute(pass2Ctx, []*Resolver{&preloadSens, &echoPreload, &nonSensSeedDecl, &unrelatedPublic, &shadowedTmpl}, nil)
		require.NoError(t, pass2ExecErr)
		pass2RCtx, ok := FromContext(pass2Out)
		require.True(t, ok)
		consumerRes, ok := pass2RCtx.GetResult("echoPreloadPin")
		require.True(t, ok)
		assert.Equal(t, "[REDACTED]", consumerRes.Value)
		assert.True(t, consumerRes.CredentialBacked)
		assert.Contains(t, pass2Err.String(), `resolver "echoPreloadPin"`)

		verRes, ok := pass2RCtx.GetResult("checkVersion")
		require.True(t, ok)
		assert.Equal(t, "1.2.3", verRes.Value)
		assert.False(t, verRes.CredentialBacked)
		assert.NotContains(t, pass2Err.String(), "checkVersion")

		shdRes, ok := pass2RCtx.GetResult("shadowedLocalData")
		require.True(t, ok)
		assert.Equal(t, "public-override", shdRes.Value)
		assert.False(t, shdRes.CredentialBacked)
		assert.NotContains(t, pass2Err.String(), "shadowedLocalData")
	})

	t.Run("forEach onError continue scrubs ForEachIterationResult wrappers in both resolve and transform phases", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(&forEachFailItemHTTPProvider{}))

		var sensItems, resolveFE, transformFE Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: secretItems
sensitive: true
resolve:
  with:
    - provider: static
      inputs:
        value:
          - scrt: tok-ok
          - scrt: tok-fail
`), &sensItems))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: resolveForEachContinue
resolve:
  with:
    - provider: http
      onError: continue
      forEach:
        item: tok
        in:
          rslvr: secretItems
      inputs:
        url:
          expr: "'https://api.example.com/' + tok"
`), &resolveFE))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: transformForEachContinue
resolve:
  with:
    - provider: static
      inputs:
        value:
          - ok
          - fail
transform:
  with:
    - provider: http
      onError: continue
      forEach:
        item: tok
        in:
          rslvr: secretItems
      inputs:
        url:
          expr: "'https://api.example.com/' + tok"
`), &transformFE))

		var errBuf bytes.Buffer
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = spec.WithCredentialResolver(ctx, &stubCredResolver{
			secrets: map[string]string{
				"tok-ok":   "gho_iter_ok_secret_1111",
				"tok-fail": "gho_iter_fail_secret_2222",
			},
		})
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: io.Discard, ErrOut: &errBuf})

		outCtx, err := NewExecutor(reg).Execute(ctx, []*Resolver{&sensItems, &resolveFE, &transformFE}, nil)
		require.NoError(t, err)
		rctx, ok := FromContext(outCtx)
		require.True(t, ok)

		for _, name := range []string{"resolveForEachContinue", "transformForEachContinue"} {
			res, ok := rctx.GetResult(name)
			require.True(t, ok)
			assert.True(t, res.CredentialBacked)
			items, ok := res.Value.([]any)
			require.True(t, ok)
			require.Len(t, items, 2)
			it0, ok := items[0].(ForEachIterationResult)
			require.True(t, ok)
			assert.Equal(t, "[REDACTED]", it0.Item)
			assert.Equal(t, map[string]any{"seen": "[REDACTED]"}, it0.Data)
			it1, ok := items[1].(ForEachIterationResult)
			require.True(t, ok)
			assert.Equal(t, "[REDACTED]", it1.Item)
			assert.NotContains(t, it1.Error, "gho_iter_fail_secret_2222")
			assert.Contains(t, errBuf.String(), `resolver "`+name+`"`)
		}
	})

	t.Run("forEach onError continue scrubs short secrets inside ForEachIterationResult wrappers in resolve and transform phases", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(&forEachShortSecretHTTPProvider{}))

		var sensPins, resolveFE, transformFE Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: secretPins
sensitive: true
resolve:
  with:
    - provider: static
      inputs:
        value:
          - scrt: pin-ok
          - scrt: pin-fail
`), &sensPins))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: resolveShortFE
resolve:
  with:
    - provider: http
      onError: continue
      forEach:
        item: pin
        in:
          rslvr: secretPins
      inputs:
        url:
          expr: "'https://api.example.com/ok/' + pin"
`), &resolveFE))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: transformShortFE
resolve:
  with:
    - provider: static
      inputs:
        value:
          - a
          - b
transform:
  with:
    - provider: http
      onError: continue
      forEach:
        item: pin
        in:
          rslvr: secretPins
      inputs:
        url:
          expr: "'https://api.example.com/ok/' + pin"
`), &transformFE))

		var errBuf bytes.Buffer
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = spec.WithCredentialResolver(ctx, &stubCredResolver{
			secrets: map[string]string{
				"pin-ok":   "123",
				"pin-fail": "456",
			},
		})
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: io.Discard, ErrOut: &errBuf})

		outCtx, err := NewExecutor(reg).Execute(ctx, []*Resolver{&sensPins, &resolveFE, &transformFE}, nil)
		require.NoError(t, err)
		rctx, ok := FromContext(outCtx)
		require.True(t, ok)

		for _, name := range []string{"resolveShortFE", "transformShortFE"} {
			res, ok := rctx.GetResult(name)
			require.True(t, ok)
			assert.True(t, res.CredentialBacked)
			items, ok := res.Value.([]any)
			require.True(t, ok)
			require.Len(t, items, 2)

			it0, ok := items[0].(ForEachIterationResult)
			require.True(t, ok)
			assert.Equal(t, 0, it0.Index)
			assert.Equal(t, redact.RedactedPlaceholder, it0.Item)
			assert.Equal(t, map[string]any{"seen": redact.RedactedPlaceholder}, it0.Data)

			it1, ok := items[1].(ForEachIterationResult)
			require.True(t, ok)
			assert.Equal(t, 1, it1.Index)
			assert.Equal(t, redact.RedactedPlaceholder, it1.Item)
			assert.NotContains(t, it1.Error, "456")
			assert.Contains(t, it1.Error, redact.RedactedPlaceholder)
			assert.Contains(t, errBuf.String(), `resolver "`+name+`"`)
		}
	})
}

type forEachShortSecretHTTPProvider struct{}

func (forEachShortSecretHTTPProvider) Descriptor() *provider.Descriptor {
	return (forEachFailItemHTTPProvider{}).Descriptor()
}

func (forEachShortSecretHTTPProvider) Execute(_ context.Context, input any) (*provider.Output, error) {
	m, _ := input.(map[string]any)
	url, _ := m["url"].(string)
	tail := url[strings.LastIndex(url, "/")+1:]
	if tail == "456" {
		return nil, fmt.Errorf("request rejected for pin %s", tail)
	}
	return &provider.Output{Data: map[string]any{"seen": tail}}, nil
}

type forEachFailItemHTTPProvider struct{}

func (forEachFailItemHTTPProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "http",
		DisplayName:  "HTTP",
		Description:  "Mock HTTP provider for forEach onError continue tests",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityTransform},
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"url": {Type: "string"},
			},
		},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom:      {Type: "object"},
			provider.CapabilityTransform: {Type: "object"},
		},
	}
}

func (forEachFailItemHTTPProvider) Execute(_ context.Context, input any) (*provider.Output, error) {
	m, _ := input.(map[string]any)
	url, _ := m["url"].(string)
	if strings.Contains(url, "fail") {
		return nil, assert.AnError
	}
	return &provider.Output{Data: map[string]any{"seen": url[strings.LastIndex(url, "/")+1:]}}, nil
}

func TestResolverCredentials_SecretProviderShortAndWhitespaceSecrets(t *testing.T) {
	t.Parallel()

	store := secrets.NewMockStore()
	require.NoError(t, store.Set(context.Background(), "short-pin", []byte("123")))
	require.NoError(t, store.Set(context.Background(), "blank-pin", []byte("   ")))

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(secretprovider.New(secretprovider.WithStore(store))))
	require.NoError(t, reg.Register(celprovider.NewCelProvider()))

	resolvers := []*Resolver{
		{
			Name: "unmarked_short",
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: secretprovider.ProviderName,
						Inputs: map[string]*ValueRef{
							"operation": {Literal: "get"},
							"name":      {Literal: "short-pin"},
						},
					},
				},
			},
		},
		{
			Name: "unmarked_blank",
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: secretprovider.ProviderName,
						Inputs: map[string]*ValueRef{
							"operation": {Literal: "get"},
							"name":      {Literal: "blank-pin"},
						},
					},
				},
			},
		},
		{
			Name:      "sensitive_short",
			Sensitive: true,
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: secretprovider.ProviderName,
						Inputs: map[string]*ValueRef{
							"operation": {Literal: "get"},
							"name":      {Literal: "short-pin"},
						},
					},
				},
			},
		},
	}

	var outBuf, errBuf bytes.Buffer
	ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
	ctx = settings.IntoContext(ctx, &settings.Run{BinaryName: "scafctl"})
	ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: &outBuf, ErrOut: &errBuf})

	exec := NewExecutor(reg)
	outCtx, err := exec.Execute(ctx, resolvers, nil)
	require.NoError(t, err)

	rctx, ok := FromContext(outCtx)
	require.True(t, ok)

	shortRes, ok := rctx.GetResult("unmarked_short")
	require.True(t, ok)
	assert.Equal(t, redact.RedactedPlaceholder, shortRes.Value)
	assert.True(t, shortRes.CredentialBacked)

	blankRes, ok := rctx.GetResult("unmarked_blank")
	require.True(t, ok)
	assert.Equal(t, redact.RedactedPlaceholder, blankRes.Value)
	assert.True(t, blankRes.CredentialBacked)

	sensRes, ok := rctx.GetResult("sensitive_short")
	require.True(t, ok)
	assert.Equal(t, "123", sensRes.Value, "sensitive: true resolver must keep raw value in memory")
	assert.True(t, sensRes.CredentialBacked)
	assert.Contains(t, errBuf.String(), "sensitive: true")
}

type failEchoSelfProvider struct{}

func (failEchoSelfProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "fail-echo-self",
		DisplayName:  "FailEchoSelf",
		Description:  "Test transform provider that echoes its path input in an error",
		Category:     "test",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityTransform},
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"path": {Type: "string"},
			},
		},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityTransform: {Type: "string"},
		},
	}
}

func (failEchoSelfProvider) Execute(_ context.Context, input any) (*provider.Output, error) {
	m, _ := input.(map[string]any)
	return nil, &bytesErr{msg: "open " + m["path"].(string) + ": no such file"}
}

type bytesErr struct{ msg string }

func (e *bytesErr) Error() string { return e.msg }

func TestResolverCredentials_TransformErrorMasksEarlierShortSecret(t *testing.T) {
	t.Parallel()

	store := secrets.NewMockStore()
	require.NoError(t, store.Set(context.Background(), "short-pin", []byte("123")))

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(secretprovider.New(secretprovider.WithStore(store))))
	require.NoError(t, reg.Register(failEchoSelfProvider{}))

	var res Resolver
	require.NoError(t, yaml.Unmarshal([]byte(`
name: leaked_transform
resolve:
  with:
    - provider: secret
      inputs:
        operation: get
        name: short-pin
transform:
  with:
    - provider: fail-echo-self
      inputs:
        path:
          expr: __self
`), &res))

	var outBuf, errBuf bytes.Buffer
	ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
	ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: &outBuf, ErrOut: &errBuf})

	outCtx, err := NewExecutor(reg).Execute(ctx, []*Resolver{&res}, nil)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "123")
	assert.Contains(t, err.Error(), redact.RedactedPlaceholder)

	rctx, ok := FromContext(outCtx)
	require.True(t, ok)
	execRes, ok := rctx.GetResult("leaked_transform")
	require.True(t, ok)
	require.NotEmpty(t, execRes.FailedAttempts)
	assert.NotContains(t, execRes.FailedAttempts[0].Error, "123")
	assert.Contains(t, execRes.FailedAttempts[0].Error, redact.RedactedPlaceholder)
}

func TestResolverCredentials_DebugTransformMasksEarlierShortSecret(t *testing.T) {
	t.Parallel()

	store := secrets.NewMockStore()
	require.NoError(t, store.Set(context.Background(), "short-pin", []byte("123")))

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(secretprovider.New(secretprovider.WithStore(store))))
	require.NoError(t, reg.Register(debugprovider.NewDebugProvider()))

	var res Resolver
	require.NoError(t, yaml.Unmarshal([]byte(`
name: debug_pin
resolve:
  with:
    - provider: secret
      inputs:
        operation: get
        name: short-pin
transform:
  with:
    - provider: debug
      inputs:
        destination: stdout
        expression: __self
`), &res))

	var outBuf, errBuf bytes.Buffer
	ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
	ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: &outBuf, ErrOut: &errBuf})

	_, err := NewExecutor(reg).Execute(ctx, []*Resolver{&res}, nil)
	require.NoError(t, err)
	assert.NotContains(t, outBuf.String(), "123")
	assert.Contains(t, outBuf.String(), redact.RedactedPlaceholder)
}

func TestResolverCredentials_DependentDebugResolverMasksShortSecret(t *testing.T) {
	t.Parallel()

	store := secrets.NewMockStore()
	require.NoError(t, store.Set(context.Background(), "short-pin", []byte("123")))

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(secretprovider.New(secretprovider.WithStore(store))))
	require.NoError(t, reg.Register(debugprovider.NewDebugProvider()))

	var pinRes, dbgRes Resolver
	require.NoError(t, yaml.Unmarshal([]byte(`
name: pin
sensitive: true
resolve:
  with:
    - provider: secret
      inputs:
        operation: get
        name: short-pin
`), &pinRes))
	require.NoError(t, yaml.Unmarshal([]byte(`
name: dbg
resolve:
  with:
    - provider: debug
      inputs:
        destination: stdout
        expression: _.pin
`), &dbgRes))

	var outBuf, errBuf bytes.Buffer
	ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
	ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: &outBuf, ErrOut: &errBuf})

	outCtx, err := NewExecutor(reg).Execute(ctx, []*Resolver{&pinRes, &dbgRes}, nil)
	require.NoError(t, err)
	assert.NotContains(t, outBuf.String(), "123")
	assert.Contains(t, outBuf.String(), redact.RedactedPlaceholder)

	rctx, ok := FromContext(outCtx)
	require.True(t, ok)
	pinOut, ok := rctx.GetResult("pin")
	require.True(t, ok)
	assert.Equal(t, "123", pinOut.Value)
	dbgOut, ok := rctx.GetResult("dbg")
	require.True(t, ok)
	dbgMap, ok := dbgOut.Value.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, redact.RedactedPlaceholder, dbgMap["result"])
	assert.Equal(t, `"`+redact.RedactedPlaceholder+`"`, dbgMap["output"])
	assert.True(t, dbgOut.CredentialBacked)
}

func TestResolverCredentials_DedupCallReplaysShortSecretSensitivity(t *testing.T) {
	t.Parallel()

	store := secrets.NewMockStore()
	require.NoError(t, store.Set(context.Background(), "short-pin", []byte("123")))

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(secretprovider.New(secretprovider.WithStore(store))))

	var callDef spec.Call
	require.NoError(t, yaml.Unmarshal([]byte(`
provider: secret
dedup: true
args:
  secretName:
    type: string
    required: true
inputs:
  operation: get
  name:
    expr: _.args.secretName
`), &callDef))

	var firstRes, secondRes Resolver
	require.NoError(t, yaml.Unmarshal([]byte(`
name: first_unmarked
resolve:
  with:
    - call: readSecret
      args:
        secretName: short-pin
`), &firstRes))
	require.NoError(t, yaml.Unmarshal([]byte(`
name: second_unmarked
dependsOn:
  - first_unmarked
resolve:
  with:
    - call: readSecret
      args:
        secretName: short-pin
`), &secondRes))

	var outBuf, errBuf bytes.Buffer
	ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
	ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: &outBuf, ErrOut: &errBuf})

	outCtx, err := NewExecutor(reg, WithCalls(map[string]*spec.Call{"readSecret": &callDef})).
		Execute(ctx, []*Resolver{&firstRes, &secondRes}, nil)
	require.NoError(t, err)

	rctx, ok := FromContext(outCtx)
	require.True(t, ok)

	r1, ok := rctx.GetResult("first_unmarked")
	require.True(t, ok)
	assert.Equal(t, redact.RedactedPlaceholder, r1.Value)
	assert.True(t, r1.CredentialBacked)

	r2, ok := rctx.GetResult("second_unmarked")
	require.True(t, ok)
	assert.Equal(t, redact.RedactedPlaceholder, r2.Value)
	assert.True(t, r2.CredentialBacked)
}

func TestResolverCredentials_DeferredValidationAndForEachLogRedaction(t *testing.T) {
	t.Parallel()

	t.Run("deferred validation debug stream masks owning and referenced short secrets", func(t *testing.T) {
		t.Parallel()

		store := secrets.NewMockStore()
		require.NoError(t, store.Set(context.Background(), "short-pin", []byte("123")))

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(secretprovider.New(secretprovider.WithStore(store))))
		require.NoError(t, reg.Register(debugprovider.NewDebugProvider()))

		var pinRes, refRes Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: pin
sensitive: true
resolve:
  with:
    - provider: secret
      inputs:
        operation: get
        name: short-pin
validate:
  with:
    - provider: debug
      inputs:
        format: json
        destination: stdout
        expression: "_.pin + ':' + _.refVal"
`), &pinRes))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: refVal
sensitive: true
resolve:
  with:
    - provider: static
      inputs:
        value: "456"
`), &refRes))

		var outBuf, errBuf bytes.Buffer
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: &outBuf, ErrOut: &errBuf})

		_, err := NewExecutor(reg).Execute(ctx, []*Resolver{&pinRes, &refRes}, nil)
		require.NoError(t, err)
		assert.NotContains(t, outBuf.String(), "123")
		assert.NotContains(t, outBuf.String(), "456")
		assert.Contains(t, outBuf.String(), redact.RedactedPlaceholder+":"+redact.RedactedPlaceholder)
	})

	t.Run("dependent forEach iteration verbose logs scrub short secrets", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(&forEachShortSecretHTTPProvider{}))

		var sensPins, resolveDepFE, transformDepFE Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: pins
sensitive: true
resolve:
  with:
    - provider: static
      inputs:
        value:
          - "123"
          - "456"
`), &sensPins))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: depResolveFE
resolve:
  with:
    - provider: http
      onError: continue
      forEach:
        item: p
        in:
          rslvr: pins
      inputs:
        url:
          expr: "'https://api.example.com/ok/' + p"
`), &resolveDepFE))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: depTransformFE
resolve:
  with:
    - provider: static
      inputs:
        value:
          - "x"
transform:
  with:
    - provider: http
      onError: continue
      forEach:
        item: p
        in:
          rslvr: pins
      inputs:
        url:
          expr: "'https://api.example.com/ok/' + p"
`), &transformDepFE))

		var logMu sync.Mutex
		var logBuf bytes.Buffer
		verboseLgr := funcr.New(func(prefix, args string) {
			logMu.Lock()
			defer logMu.Unlock()
			logBuf.WriteString(prefix)
			logBuf.WriteByte(' ')
			logBuf.WriteString(args)
			logBuf.WriteByte('\n')
		}, funcr.Options{Verbosity: 2})

		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		ctx = logger.WithLogger(ctx, &verboseLgr)
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: io.Discard, ErrOut: io.Discard})

		_, err := NewExecutor(reg).Execute(ctx, []*Resolver{&sensPins, &resolveDepFE, &transformDepFE}, nil)
		require.NoError(t, err)
		assert.Contains(t, logBuf.String(), "forEach iteration failed")
		assert.NotContains(t, logBuf.String(), "456")
		assert.Contains(t, logBuf.String(), redact.RedactedPlaceholder)
	})

	t.Run("deferred phase and rule when errors scrub referenced short secrets", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(debugprovider.NewDebugProvider()))

		var pinRes, phaseWhenRes, ruleWhenRes Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: pin
sensitive: true
resolve:
  with:
    - provider: static
      inputs:
        value: "123"
`), &pinRes))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: phaseWhenTarget
resolve:
  with:
    - provider: static
      inputs:
        value: "ok"
validate:
  when:
    expr: "has(_.pin) && _[_.pin] == true"
  with:
    - provider: debug
      inputs:
        format: json
        expression: __self
`), &phaseWhenRes))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: ruleWhenTarget
resolve:
  with:
    - provider: static
      inputs:
        value: "ok"
validate:
  with:
    - provider: debug
      when:
        expr: "has(_.pin) && _[_.pin] == true"
      inputs:
        format: json
        expression: __self
`), &ruleWhenRes))

		for _, target := range []*Resolver{&phaseWhenRes, &ruleWhenRes} {
			_, err := NewExecutor(reg).Execute(redact.WithSuppressGitHubActionsMasks(context.Background()), []*Resolver{&pinRes, target}, nil)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "123")
			assert.Contains(t, err.Error(), redact.RedactedPlaceholder)
		}
	})
}

func TestResolverCredentials_DedupInheritedMaskAndContinueOnErrorRecovery(t *testing.T) {
	t.Parallel()

	t.Run("dedup static call preserves inherited sensitive mask for non-dependent caller", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))

		var callDef spec.Call
		require.NoError(t, yaml.Unmarshal([]byte(`
provider: static
dedup: true
args:
  val:
    type: string
    required: true
inputs:
  value:
    expr: _.args.val
`), &callDef))

		var sensPin, firstCaller, secondCaller Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: pin
sensitive: true
resolve:
  with:
    - provider: static
      inputs:
        value: "123"
`), &sensPin))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: first_caller
dependsOn:
  - pin
resolve:
  with:
    - call: echoStatic
      args:
        val:
          rslvr: pin
`), &firstCaller))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: second_caller
dependsOn:
  - first_caller
resolve:
  with:
    - call: echoStatic
      args:
        val: "123"
`), &secondCaller))

		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		outCtx, err := NewExecutor(reg, WithCalls(map[string]*spec.Call{"echoStatic": &callDef})).
			Execute(ctx, []*Resolver{&sensPin, &firstCaller, &secondCaller}, nil)
		require.NoError(t, err)

		rctx, ok := FromContext(outCtx)
		require.True(t, ok)

		r2, ok := rctx.GetResult("second_caller")
		require.True(t, ok)
		assert.Equal(t, redact.RedactedPlaceholder, r2.Value)
		assert.True(t, r2.CredentialBacked)
	})

	t.Run("same-resolver and forEach continueOnError inspect raw short PIN errors to recover", func(t *testing.T) {
		t.Parallel()

		store := secrets.NewMockStore()
		require.NoError(t, store.Set(context.Background(), "short-pin", []byte("123")))

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(secretprovider.New(secretprovider.WithStore(store))))
		require.NoError(t, reg.Register(failEchoSelfProvider{}))

		var sameRes, forEachRes Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: same_resolver_recover
sensitive: true
resolve:
  with:
    - provider: secret
      inputs:
        operation: get
        name: short-pin
transform:
  with:
    - provider: fail-echo-self
      continueOnError:
        expr: '__error.contains("123")'
      inputs:
        path:
          expr: __self
    - provider: static
      inputs:
        value: recovered-same
`), &sameRes))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: foreach_recover
sensitive: true
resolve:
  with:
    - provider: secret
      inputs:
        operation: get
        name: short-pin
transform:
  with:
    - provider: fail-echo-self
      continueOnError:
        expr: '__error.contains("123")'
      forEach:
        item: p
        in:
          - "__self"
      inputs:
        path: "123"
    - provider: static
      inputs:
        value: recovered-foreach
`), &forEachRes))

		outCtx, err := NewExecutor(reg).Execute(redact.WithSuppressGitHubActionsMasks(context.Background()), []*Resolver{&sameRes, &forEachRes}, nil)
		require.NoError(t, err)
		rctx, ok := FromContext(outCtx)
		require.True(t, ok)

		sr, ok := rctx.GetResult("same_resolver_recover")
		require.True(t, ok)
		assert.Equal(t, "recovered-same", sr.Value)

		fr, ok := rctx.GetResult("foreach_recover")
		require.True(t, ok)
		assert.Equal(t, "recovered-foreach", fr.Value)
	})

	t.Run("sequential distinct dedup calls do not exponentially grow sensitivity masks", func(t *testing.T) {
		t.Parallel()

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))

		var callDef spec.Call
		require.NoError(t, yaml.Unmarshal([]byte(`
provider: static
dedup: true
args:
  item:
    type: string
    required: true
inputs:
  value:
    expr: _.args.item
`), &callDef))

		items := make([]any, 20)
		for i := range items {
			items[i] = fmt.Sprintf("k%02d", i)
		}

		var sensPin, loopRes, followRes Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: pin
sensitive: true
resolve:
  with:
    - provider: static
      inputs:
        value: "123"
`), &sensPin))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: loop_dedup
sensitive: true
dependsOn:
  - pin
resolve:
  with:
    - call: echoItem
      forEach:
        item: it
        in:
          - "k00"
          - "k01"
          - "k02"
          - "k03"
          - "k04"
          - "k05"
          - "k06"
          - "k07"
          - "k08"
          - "k09"
          - "k10"
          - "k11"
          - "k12"
          - "k13"
          - "k14"
          - "k15"
          - "k16"
          - "k17"
          - "k18"
          - "k19"
      args:
        item:
          expr: "it + '-' + _.pin"
`), &loopRes))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: non_dep_follower
dependsOn:
  - loop_dedup
resolve:
  with:
    - call: echoItem
      args:
        item: "k00-123"
`), &followRes))

		cs := &resolverCredState{}
		cs.seedSensitiveDependencyValues([]any{"123"})
		for _, it := range items {
			cs.seedSensitiveDependencyValues([]any{it, "123"})
		}
		_, snap := cs.sensitiveOutputSnapshot()
		assert.Len(t, snap, 21)

		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		outCtx, err := NewExecutor(reg, WithCalls(map[string]*spec.Call{"echoItem": &callDef})).
			Execute(ctx, []*Resolver{&sensPin, &loopRes, &followRes}, nil)
		require.NoError(t, err)

		rctx, ok := FromContext(outCtx)
		require.True(t, ok)
		fr, ok := rctx.GetResult("non_dep_follower")
		require.True(t, ok)
		assert.Equal(t, redact.RedactedPlaceholder, fr.Value)
		assert.True(t, fr.CredentialBacked)
	})

	t.Run("comparable wrapper types holding unhashable interface values do not panic", func(t *testing.T) {
		t.Parallel()

		iterA := ForEachIterationResult{Index: 0, Item: "a", Data: map[string]any{"pin": "123"}}
		iterB := ForEachIterationResult{Index: 1, Item: "b", Data: map[string]any{"pin": "456"}}
		arrA := [2]any{"prefix", []string{"123"}}
		arrB := [2]any{"prefix", []string{"456"}}

		cs := &resolverCredState{}
		require.NotPanics(t, func() {
			cs.seedSensitiveDependencyValues([]any{iterA, iterA, arrA, arrA, iterB, arrB})
			cs.recordSensitiveOutput([]any{iterA, arrA})
		})
		_, snap := cs.sensitiveOutputSnapshot()
		assert.Len(t, snap, 4)

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))

		var sensLoop, follower Resolver
		require.NoError(t, yaml.Unmarshal([]byte(`
name: sens_foreach_maps
sensitive: true
resolve:
  with:
    - provider: static
      forEach:
        item: it
        onError: continue
        in:
          - "alpha"
          - "beta"
      inputs:
        value:
          expr: '{"item": it, "secret": "secret-val"}'
`), &sensLoop))
		require.NoError(t, yaml.Unmarshal([]byte(`
name: sens_foreach_follower
dependsOn:
  - sens_foreach_maps
resolve:
  with:
    - provider: static
      inputs:
        value:
          rslvr: sens_foreach_maps
`), &follower))

		outCtx, err := NewExecutor(reg).Execute(redact.WithSuppressGitHubActionsMasks(context.Background()), []*Resolver{&sensLoop, &follower}, nil)
		require.NoError(t, err)
		rctx, ok := FromContext(outCtx)
		require.True(t, ok)
		res, ok := rctx.GetResult("sens_foreach_follower")
		require.True(t, ok)
		assert.True(t, res.CredentialBacked)
	})
}
