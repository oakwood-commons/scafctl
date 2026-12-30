// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/duration"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"gopkg.in/yaml.v3"
)

type credTestProvider struct {
	mu             sync.Mutex
	receivedInputs []map[string]any
	streamChunks   []string
	failWithSecret bool
}

func (p *credTestProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "cred-exec",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityAction},
	}
}

func (p *credTestProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	m, _ := input.(map[string]any)
	p.mu.Lock()
	p.receivedInputs = append(p.receivedInputs, m)
	p.mu.Unlock()

	if streams, ok := provider.IOStreamsFromContext(ctx); ok && streams != nil && streams.Out != nil {
		for _, chunk := range p.streamChunks {
			_, _ = streams.Out.Write([]byte(chunk))
		}
	}

	envMap, _ := m["env"].(map[string]any)
	tok, _ := envMap["GH_TOKEN"].(string)
	if p.failWithSecret {
		return nil, fmt.Errorf("command failed with Authorization: Bearer %s", tok)
	}

	return &provider.Output{
		Data: map[string]any{
			"stdout": "published with " + tok,
		},
		Warnings: []string{"used token " + tok},
		Metadata: map[string]any{"header": "Bearer " + tok},
		Streamed: len(p.streamChunks) > 0,
	}, nil
}

type credTestRegistry struct {
	providers map[string]provider.Provider
}

func (r *credTestRegistry) Get(name string) (provider.Provider, bool) {
	p, ok := r.providers[name]
	return p, ok
}

func (r *credTestRegistry) Has(name string) bool {
	_, ok := r.providers[name]
	return ok
}

type rotatingCredResolver struct {
	mu      sync.Mutex
	secrets map[string]string
	tokens  map[string]string
	calls   int
}

func (r *rotatingCredResolver) ResolveSecret(_ context.Context, name string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return r.secrets[name], nil
}

func (r *rotatingCredResolver) ResolveToken(_ context.Context, req spec.TokenRef) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return r.tokens[req.Handler], nil
}

func TestActionCredentials_DeferralRedactionAndFingerprints(t *testing.T) {
	workflowYAML := `
actions:
  publish:
    provider: cred-exec
    sources:
      - "src.txt"
    inputs:
      command: npm publish
      env:
        NPM_TOKEN:
          scrt: npm-token
        GH_TOKEN:
          tkn: github
`
	var wf Workflow
	require.NoError(t, yaml.Unmarshal([]byte(workflowYAML), &wf))

	// 1. BuildGraph + Render must NOT touch CredentialResolver or serialize secrets.
	graph, err := BuildGraph(context.Background(), &wf, map[string]any{}, nil)
	require.NoError(t, err)
	ea := graph.Actions["publish"]
	require.NotNil(t, ea)
	require.Contains(t, ea.DeferredInputs, "env")
	assert.Equal(t, "scrt:npm-token, tkn:github", ea.DeferredInputs["env"].Summary())

	rendered, err := Render(graph, &RenderOptions{Format: "json", PrettyPrint: true})
	require.NoError(t, err)
	assert.Contains(t, string(rendered), "scrt:npm-token, tkn:github")

	// 2. Runtime execution: provider gets raw secrets, while stream chunks,
	// ActionResult.Inputs, ActionResult.Results, and fingerprints get [REDACTED]!
	tmpDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "src.txt"), []byte("v1"), 0o600))

	credProv := &credTestProvider{
		streamChunks: []string{
			"echoing ghp_live_secret_",
			"token_111 and npm_secret_",
			"val_222!\n",
		},
	}
	reg := &credTestRegistry{providers: map[string]provider.Provider{"cred-exec": credProv}}

	credRes := &rotatingCredResolver{
		secrets: map[string]string{"npm-token": "npm_secret_val_222"},
		tokens:  map[string]string{"github": "ghp_live_secret_token_111"},
	}

	t.Setenv("GITHUB_ACTIONS", "true")
	var outBuf, errBuf bytes.Buffer
	ctx := spec.WithCredentialResolver(context.Background(), credRes)
	ctx = provider.WithIOStreams(ctx, &provider.IOStreams{Out: &outBuf, ErrOut: &errBuf})

	stateData := state.NewData()
	fpChecker := fingerprint.NewChecker(stateData)

	exec := NewExecutor(
		WithRegistry(reg),
		WithCwd(tmpDir),
		WithFingerprintChecker(fpChecker),
	)
	res, err := exec.Execute(ctx, &wf)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, res.FinalStatus)

	// Provider received the real unredacted credentials.
	require.Len(t, credProv.receivedInputs, 1)
	gotEnv, _ := credProv.receivedInputs[0]["env"].(map[string]any)
	assert.Equal(t, "npm_secret_val_222", gotEnv["NPM_TOKEN"])
	assert.Equal(t, "ghp_live_secret_token_111", gotEnv["GH_TOKEN"])

	// GitHub Actions ::add-mask:: emitted before stream, and split stream chunks redacted!
	streamOut := outBuf.String()
	assert.Contains(t, streamOut, "::add-mask::ghp_live_secret_token_111\n")
	assert.Contains(t, streamOut, "::add-mask::npm_secret_val_222\n")
	assert.Contains(t, streamOut, "echoing [REDACTED] and [REDACTED]!\n")

	// ActionResult.Inputs and Results are scrubbed.
	actRes := res.Actions["publish"]
	require.NotNil(t, actRes)
	recordedEnv, _ := actRes.Inputs["env"].(map[string]any)
	assert.Equal(t, "[REDACTED]", recordedEnv["NPM_TOKEN"])
	assert.Equal(t, "[REDACTED]", recordedEnv["GH_TOKEN"])
	recordedResults, _ := actRes.Results.(map[string]any)
	assert.Equal(t, "published with [REDACTED]", recordedResults["stdout"])

	// 3. Second run with a ROTATED JWT token (different iat/exp) still hits fingerprint up-to-date!
	credRes.tokens["github"] = "ghp_rotated_jwt_token_999"
	exec2 := NewExecutor(
		WithRegistry(reg),
		WithCwd(tmpDir),
		WithFingerprintChecker(fingerprint.NewChecker(stateData)),
	)
	ctx2 := spec.WithCredentialResolver(context.Background(), credRes)
	ctx2 = redact.WithTracker(ctx2, redact.NewTracker())
	res2, err := exec2.Execute(ctx2, &wf)
	require.NoError(t, err)
	assert.Equal(t, StatusSkipped, res2.Actions["publish"].Status)
	assert.Equal(t, SkipReasonUpToDate, res2.Actions["publish"].SkipReason)
}

func TestActionCredentials_ErrorScrubbingAndForEach(t *testing.T) {
	workflowYAML := `
actions:
  deploy:
    provider: cred-exec
    forEach:
      in: ["east", "west"]
      item: region
    inputs:
      env:
        REGION:
          expr: region
        GH_TOKEN:
          tkn: github
`
	var wf Workflow
	require.NoError(t, yaml.Unmarshal([]byte(workflowYAML), &wf))

	credProv := &credTestProvider{failWithSecret: true}
	reg := &credTestRegistry{providers: map[string]provider.Provider{"cred-exec": credProv}}
	credRes := &rotatingCredResolver{
		tokens: map[string]string{"github": "ghp_failing_secret_777"},
	}

	ctx := spec.WithCredentialResolver(context.Background(), credRes)
	exec := NewExecutor(WithRegistry(reg))
	res, err := exec.Execute(ctx, &wf)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "ghp_failing_secret_777")
	assert.Contains(t, err.Error(), "[REDACTED]")
	for _, ar := range res.Actions {
		assert.NotContains(t, ar.Error, "ghp_failing_secret_777")
	}
}

func TestActionCredentials_FingerprintInvalidatesOnReferenceOrTokenOptionChange(t *testing.T) {
	tmpDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "src.txt"), []byte("v1"), 0o600))

	credProv := &credTestProvider{}
	reg := &credTestRegistry{providers: map[string]provider.Provider{"cred-exec": credProv}}
	credRes := &rotatingCredResolver{
		secrets: map[string]string{
			"staging-key":    "scrt_staging_bytes_111",
			"production-key": "scrt_production_bytes_222",
		},
		tokens: map[string]string{"github": "ghp_token_v1"},
	}

	stateData := state.NewData()

	runWithYAML := func(wfYAML string) *ExecutionResult {
		var wf Workflow
		require.NoError(t, yaml.Unmarshal([]byte(wfYAML), &wf))
		ctx := spec.WithCredentialResolver(context.Background(), credRes)
		ctx = redact.WithTracker(ctx, redact.NewTracker())
		exec := NewExecutor(
			WithRegistry(reg),
			WithCwd(tmpDir),
			WithFingerprintChecker(fingerprint.NewChecker(stateData)),
		)
		res, err := exec.Execute(ctx, &wf)
		require.NoError(t, err)
		return res
	}

	baseYAML := `
actions:
  publish:
    provider: cred-exec
    sources:
      - "src.txt"
    inputs:
      env:
        API_KEY:
          scrt: staging-key
        GH_TOKEN:
          tkn:
            handler: github
            scope: read:packages
`
	res1 := runWithYAML(baseYAML)
	assert.Equal(t, StatusSucceeded, res1.Actions["publish"].Status)

	// Identical credential references with rotated token bytes still skip as up-to-date.
	credRes.tokens["github"] = "ghp_token_v2_rotated"
	res2 := runWithYAML(baseYAML)
	assert.Equal(t, StatusSkipped, res2.Actions["publish"].Status)

	// Changing scrt: staging-key -> scrt: production-key must invalidate fingerprint and re-run.
	prodKeyYAML := `
actions:
  publish:
    provider: cred-exec
    sources:
      - "src.txt"
    inputs:
      env:
        API_KEY:
          scrt: production-key
        GH_TOKEN:
          tkn:
            handler: github
            scope: read:packages
`
	res3 := runWithYAML(prodKeyYAML)
	assert.Equal(t, StatusSucceeded, res3.Actions["publish"].Status)

	// Changing tkn.scope must also invalidate fingerprint and re-run.
	writeScopeYAML := `
actions:
  publish:
    provider: cred-exec
    sources:
      - "src.txt"
    inputs:
      env:
        API_KEY:
          scrt: production-key
        GH_TOKEN:
          tkn:
            handler: github
            scope: write:packages
`
	res4 := runWithYAML(writeScopeYAML)
	assert.Equal(t, StatusSucceeded, res4.Actions["publish"].Status)
}

func TestActionCredentials_ResultSchemaValidatesRawDataAndScrubsDiagnostics(t *testing.T) {
	reg := &credTestRegistry{providers: map[string]provider.Provider{"cred-exec": &credTestProvider{}}}
	const longToken = "ghp_valid_twenty_plus_chars_secret_token"
	credRes := &rotatingCredResolver{
		tokens: map[string]string{"github": longToken},
	}

	minLen := 25
	validWF := &Workflow{
		Actions: map[string]*Action{
			"mint": {
				Provider: "cred-exec",
				Inputs: map[string]*spec.ValueRef{
					"env": {
						Literal: map[string]any{
							"GH_TOKEN": map[string]any{"tkn": "github"},
						},
					},
				},
				ResultSchema: &jsonschema.Schema{
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"stdout": {
							Type:      "string",
							MinLength: &minLen,
						},
					},
					Required: []string{"stdout"},
				},
			},
		},
	}

	ctx := spec.WithCredentialResolver(context.Background(), credRes)
	exec := NewExecutor(WithRegistry(reg))
	res, err := exec.Execute(ctx, validWF)
	require.NoError(t, err)
	assert.Equal(t, StatusSucceeded, res.Actions["mint"].Status)
	published, _ := res.Actions["mint"].Results.(map[string]any)
	assert.Equal(t, "published with [REDACTED]", published["stdout"])

	// When ResultSchema rejects the raw output (e.g. enum mismatch echoing value),
	// the failure is reported and any echoed credential bytes are scrubbed.
	invalidWF := &Workflow{
		Actions: map[string]*Action{
			"mint_bad": {
				Provider: "cred-exec",
				Inputs: map[string]*spec.ValueRef{
					"env": {
						Literal: map[string]any{
							"GH_TOKEN": map[string]any{"tkn": "github"},
						},
					},
				},
				ResultSchema: &jsonschema.Schema{
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"stdout": {
							Type: "string",
							Enum: []any{"expected-constant"},
						},
					},
				},
			},
		},
	}

	ctxBad := spec.WithCredentialResolver(context.Background(), credRes)
	resBad, errBad := NewExecutor(WithRegistry(reg)).Execute(ctxBad, invalidWF)
	require.Error(t, errBad)
	assert.NotContains(t, errBad.Error(), longToken)
	assert.NotContains(t, resBad.Actions["mint_bad"].Error, longToken)
}

func TestActionCredentials_NestedDeferredDependenciesAndCallArgs(t *testing.T) {
	workflowYAML := `
actions:
  build:
    provider: cred-exec
    inputs:
      env:
        LITERAL_LOOKALIKE: "__actions.nonexistent.results.val"
  publish:
    provider: cred-exec
    inputs:
      env:
        GH_TOKEN:
          tkn: github
        TAG:
          expr: __actions.build.results.stdout
        TMPL_TAG:
          tmpl: "{{ .__actions.build.results.stdout }}"
        PLAIN_TEXT: "__actions.phantom.results.val"
  audit:
    call: send_audit
    args:
      payload:
        nested:
          tag:
            expr: __actions.publish.results.stdout
          literalIgnored: "__actions.phantom2.results.val"
`
	var wf Workflow
	require.NoError(t, yaml.Unmarshal([]byte(workflowYAML), &wf))

	reg := &credTestRegistry{providers: map[string]provider.Provider{"cred-exec": &credTestProvider{}}}
	require.NoError(t, ValidateWorkflow(&wf, reg))

	graph, err := BuildGraph(context.Background(), &wf, map[string]any{}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"build"}, graph.Actions["publish"].Dependencies)
	assert.Equal(t, []string{"publish"}, graph.Actions["audit"].Dependencies)
	require.Len(t, graph.ExecutionOrder, 3)
	assert.Equal(t, []string{"build"}, graph.ExecutionOrder[0])
	assert.Equal(t, []string{"publish"}, graph.ExecutionOrder[1])
	assert.Equal(t, []string{"audit"}, graph.ExecutionOrder[2])

	// End-to-end execution with reusable call verifies ordering and resolution.
	calls := map[string]*spec.Call{
		"send_audit": {
			Provider: "cred-exec",
			Args: map[string]*spec.ArgDef{
				"payload": {Type: "any"},
			},
			Inputs: map[string]*spec.ValueRef{
				"env": {
					Literal: map[string]any{
						"GH_TOKEN": map[string]any{"tkn": "github"},
					},
				},
			},
		},
	}
	ctx := spec.WithCredentialResolver(context.Background(), &rotatingCredResolver{
		tokens: map[string]string{"github": "ghp_nested_dep_token_555"},
	})
	exec := NewExecutor(WithRegistry(reg), WithCalls(calls))
	res, err := exec.Execute(ctx, &wf)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, res.FinalStatus)

	// Unknown __actions reference inside nested inline {expr: ...} is caught by ValidateWorkflow.
	var brokenWF Workflow
	require.NoError(t, yaml.Unmarshal([]byte(`
actions:
  publish:
    provider: cred-exec
    inputs:
      env:
        GH_TOKEN:
          tkn: github
        TAG:
          expr: __actions.missing_step.results.stdout
`), &brokenWF))
	require.Error(t, ValidateWorkflow(&brokenWF, reg))
}

type capturingTypedActionProvider struct {
	mu       sync.Mutex
	received map[string]map[string]any
}

func (p *capturingTypedActionProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "typed-action",
		DisplayName:  "Typed Action",
		Description:  "Captures raw resolved action inputs including int coercion",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityAction},
		Schema: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"payload": schemahelper.AnyProp("Untrusted map payload"),
			"pin":     schemahelper.IntProp("Coerced int secret"),
			"short":   schemahelper.StringProp("Short <4-byte secret"),
			"sensRef": schemahelper.IntProp("Sensitive resolver int"),
			"env":     schemahelper.AnyProp("Nested env map"),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"ok": schemahelper.BoolProp("ok"),
			}),
		},
	}
}

func (p *capturingTypedActionProvider) Execute(_ context.Context, input any) (*provider.Output, error) {
	m, _ := input.(map[string]any)
	p.mu.Lock()
	if p.received == nil {
		p.received = make(map[string]map[string]any)
	}
	cp := make(map[string]any, len(m))
	for k, v := range m {
		cp[k] = v
	}
	p.received["last"] = cp
	p.mu.Unlock()
	return &provider.Output{Data: map[string]any{"ok": true}}, nil
}

func TestActionCredentials_SecondOrderInjectionBlockedAndShortSensitiveInputsMasked(t *testing.T) {
	t.Parallel()

	credRes := &rotatingCredResolver{
		secrets: map[string]string{
			"host-secret": "TOP_SECRET_DO_NOT_EXFILTRATE",
			"pin-secret":  "42",
			"tiny-secret": "ab",
			"bad-int":     "xy",
		},
		tokens: map[string]string{
			"github": "ghp_DO_NOT_MINT_SECOND_ORDER",
		},
	}
	ctx := spec.WithCredentialResolver(context.Background(), credRes)

	untrustedResolverOutput := map[string]any{
		"scrt": "host-secret",
	}
	nestedUntrusted := map[string]any{
		"injectedSecret": map[string]any{"scrt": "host-secret"},
		"injectedToken":  map[string]any{"tkn": "github"},
		"injectedExpr":   map[string]any{"expr": "1 + 1"},
		"multiKey":       map[string]any{"rslvr": "foo", "extra": "bar"},
	}

	var wf Workflow
	require.NoError(t, yaml.Unmarshal([]byte(`
actions:
  step_one:
    provider: typed-action
    inputs:
      payload:
        rslvr: untrustedMap
      pin:
        scrt: pin-secret
      short:
        scrt: tiny-secret
      sensRef:
        rslvr: sensitivePin
      env:
        NESTED_UNTRUSTED:
          rslvr: nestedUntrusted
        SHORT_ENV:
          scrt: tiny-secret
        VISIBLE: "keep-me"
`), &wf))

	capProv := &capturingTypedActionProvider{}
	reg := &credTestRegistry{providers: map[string]provider.Provider{"typed-action": capProv}}

	resolverData := map[string]any{
		"untrustedMap":    untrustedResolverOutput,
		"nestedUntrusted": nestedUntrusted,
		"sensitivePin":    7,
	}

	exec := NewExecutor(
		WithRegistry(reg),
		WithResolverData(resolverData),
		WithSensitiveResolvers(map[string]bool{"sensitivePin": true}),
	)
	res, err := exec.Execute(ctx, &wf)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, res.FinalStatus)

	// Provider received inert untrusted maps WITHOUT second-order evaluation, plus real coerced secrets!
	got := capProv.received["last"]
	assert.Equal(t, untrustedResolverOutput, got["payload"])
	assert.Equal(t, 42, got["pin"])
	assert.Equal(t, "ab", got["short"])
	assert.Equal(t, 7, got["sensRef"])
	gotEnv := got["env"].(map[string]any)
	assert.Equal(t, nestedUntrusted, gotEnv["NESTED_UNTRUSTED"])
	assert.Equal(t, "ab", gotEnv["SHORT_ENV"])
	assert.Equal(t, "keep-me", gotEnv["VISIBLE"])

	// ActionResult.Inputs structurally masked coerced int and <4-byte secrets and sensitive resolvers!
	actInputs := res.Actions["step_one"].Inputs
	assert.Equal(t, redact.RedactedPlaceholder, actInputs["pin"])
	assert.Equal(t, redact.RedactedPlaceholder, actInputs["short"])
	assert.Equal(t, redact.RedactedPlaceholder, actInputs["sensRef"])
	maskedEnv := actInputs["env"].(map[string]any)
	assert.Equal(t, redact.RedactedPlaceholder, maskedEnv["SHORT_ENV"])
	assert.Equal(t, "keep-me", maskedEnv["VISIBLE"])

	// Short <4-byte secret failing int coercion in action mode masks the coercion error!
	var badCoerceWF Workflow
	require.NoError(t, yaml.Unmarshal([]byte(`
actions:
  bad_pin:
    provider: typed-action
    inputs:
      pin:
        scrt: bad-int
`), &badCoerceWF))
	badRes, badErr := NewExecutor(WithRegistry(reg)).Execute(ctx, &badCoerceWF)
	require.Error(t, badErr)
	assert.NotContains(t, badErr.Error(), "xy")
	assert.NotContains(t, badRes.Actions["bad_pin"].Error, "xy")

	// RedactGraphInputs masks sensitive materialized inputs for render/preview graphs!
	var renderWF Workflow
	require.NoError(t, yaml.Unmarshal([]byte(`
actions:
  preview_act:
    provider: typed-action
    inputs:
      sensRef:
        rslvr: sensitivePin
      env:
        PIN_EXPR:
          expr: "string(_.sensitivePin)"
        PUBLIC: "ok"
`), &renderWF))
	graph, gErr := BuildGraph(context.Background(), &renderWF, resolverData, nil)
	require.NoError(t, gErr)
	RedactGraphInputs(graph, redact.NewTracker(), map[string]bool{"sensitivePin": true})
	assert.Equal(t, redact.RedactedPlaceholder, graph.Actions["preview_act"].MaterializedInputs["sensRef"])
	renderEnv := graph.Actions["preview_act"].MaterializedInputs["env"].(map[string]any)
	assert.Equal(t, redact.RedactedPlaceholder, renderEnv["PIN_EXPR"])
	assert.Equal(t, "ok", renderEnv["PUBLIC"])

	// RedactGraphInputs also masks ForEachMetadata.Item (including actions with NO materialized
	// inputs) and inputs referencing __item / item alias when forEach.in is sensitive or tracked!
	var forEachWF Workflow
	require.NoError(t, yaml.Unmarshal([]byte(`
actions:
  no_inputs_loop:
    forEach:
      in:
        rslvr: sensitivePinList
    provider: typed-action
  aliased_loop:
    forEach:
      in:
        rslvr: sensitivePinList
      item: pinVal
    provider: typed-action
    inputs:
      env:
        PIN_STR:
          expr: "string(pinVal)"
  tracked_loop:
    forEach:
      in:
        - "host=tracked_secret_host_1234"
    provider: typed-action
`), &forEachWF))
	loopGraph, loopErr := BuildGraph(context.Background(), &forEachWF, map[string]any{
		"sensitivePinList": []any{94, 95},
	}, nil)
	require.NoError(t, loopErr)
	loopTracker := redact.NewTracker()
	loopTracker.Track("tracked_secret_host_1234")
	RedactGraphInputs(loopGraph, loopTracker, map[string]bool{"sensitivePinList": true})

	assert.Equal(t, redact.RedactedPlaceholder, loopGraph.Actions["no_inputs_loop[0]"].ForEachMetadata.Item)
	assert.Equal(t, redact.RedactedPlaceholder, loopGraph.Actions["no_inputs_loop[1]"].ForEachMetadata.Item)
	assert.Equal(t, redact.RedactedPlaceholder, loopGraph.Actions["aliased_loop[0]"].ForEachMetadata.Item)
	aliasedEnv := loopGraph.Actions["aliased_loop[0]"].MaterializedInputs["env"].(map[string]any)
	assert.Equal(t, redact.RedactedPlaceholder, aliasedEnv["PIN_STR"])
	assert.Equal(t, "host=[REDACTED]", loopGraph.Actions["tracked_loop[0]"].ForEachMetadata.Item)
}

func TestExecutor_DisplayValues_ShortSensitiveResolverStreams(t *testing.T) {
	t.Parallel()

	streamReg := newExecMockRegistry()
	streamReg.register(&execMockProvider{
		name: "stream-debug",
		execute: func(ctx context.Context, input any) (*provider.Output, error) {
			in, _ := input.(map[string]any)
			streams, ok := provider.IOStreamsFromContext(ctx)
			if ok && streams != nil && streams.Out != nil {
				_, _ = fmt.Fprintf(streams.Out, "%v\n", in["name"])
			}
			if ok && streams != nil && streams.ErrOut != nil {
				_, _ = fmt.Fprintf(streams.ErrOut, "err=%v\n", in["name"])
			}
			return &provider.Output{Data: map[string]any{"msg": in["name"]}, Streamed: true}, nil
		},
	})
	streamReg.register(&execMockProvider{
		name: "buffered-shell",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			in, _ := input.(map[string]any)
			return &provider.Output{
				Data: map[string]any{
					"stdout": fmt.Sprintf("pin=%v\n", in["name"]),
					"stderr": fmt.Sprintf("err=%v\n", in["name"]),
				},
			}, nil
		},
	})

	t.Run("masks exact short sensitive resolver values in live and buffered action streams", func(t *testing.T) {
		t.Parallel()

		var outBuf, errBuf bytes.Buffer
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		exec := NewExecutor(
			WithRegistry(streamReg),
			WithResolverData(map[string]any{"pin": "123", "numPin": 456}),
			WithSensitiveResolvers(map[string]bool{"pin": true, "numPin": true}),
			WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
		)

		var wf Workflow
		require.NoError(t, yaml.Unmarshal([]byte(`
actions:
  live:
    provider: stream-debug
    inputs:
      name:
        expr: "_.pin + ':' + string(_.numPin)"
  buffered:
    provider: buffered-shell
    dependsOn:
      - live
    inputs:
      name:
        rslvr: pin
`), &wf))

		res, err := exec.Execute(ctx, &wf)
		require.NoError(t, err)
		assert.Equal(t, ExecutionSucceeded, res.FinalStatus)

		assert.NotContains(t, outBuf.String(), "123")
		assert.NotContains(t, outBuf.String(), "456")
		assert.NotContains(t, errBuf.String(), "123")
		assert.NotContains(t, errBuf.String(), "456")
		assert.Contains(t, outBuf.String(), "[REDACTED]:[REDACTED]")
		assert.Contains(t, outBuf.String(), "pin=[REDACTED]")
		assert.Contains(t, errBuf.String(), "err=[REDACTED]")
	})

	t.Run("explicit empty WithDisplayValues honors reveal mode", func(t *testing.T) {
		t.Parallel()

		var outBuf, errBuf bytes.Buffer
		ctx := WithDisplayValues(redact.WithSuppressGitHubActionsMasks(context.Background()), nil)
		exec := NewExecutor(
			WithRegistry(streamReg),
			WithResolverData(map[string]any{"pin": "123"}),
			WithSensitiveResolvers(map[string]bool{"pin": true}),
			WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
		)

		var wf Workflow
		require.NoError(t, yaml.Unmarshal([]byte(`
actions:
  live:
    provider: stream-debug
    inputs:
      name:
        rslvr: pin
`), &wf))

		res, err := exec.Execute(ctx, &wf)
		require.NoError(t, err)
		assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
		assert.Equal(t, "123\n", outBuf.String())
		assert.Equal(t, "err=123\n", errBuf.String())
	})

	t.Run("extracts DisplayValueSource leaves in fallback and explicit WithDisplayValues", func(t *testing.T) {
		t.Parallel()

		sourceWrapper := structDisplayValueSource{vals: []any{map[string]any{"pin": "123"}, "789"}}
		for _, useExplicit := range []bool{false, true} {
			var outBuf, errBuf bytes.Buffer
			ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
			if useExplicit {
				ctx = WithDisplayValues(ctx, []any{[]any{sourceWrapper}})
			}
			exec := NewExecutor(
				WithRegistry(streamReg),
				WithResolverData(map[string]any{"iterResults": []any{sourceWrapper}}),
				WithSensitiveResolvers(map[string]bool{"iterResults": true}),
				WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
			)

			var wf Workflow
			require.NoError(t, yaml.Unmarshal([]byte(`
actions:
  live:
    provider: stream-debug
    inputs:
      name: "123:789"
  buffered:
    provider: buffered-shell
    dependsOn:
      - live
    inputs:
      name: "123"
`), &wf))

			res, err := exec.Execute(ctx, &wf)
			require.NoError(t, err)
			assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
			assert.NotContains(t, outBuf.String(), "123")
			assert.NotContains(t, outBuf.String(), "789")
			assert.NotContains(t, errBuf.String(), "123")
			assert.Contains(t, outBuf.String(), "[REDACTED]:[REDACTED]")
			assert.Contains(t, outBuf.String(), "pin=[REDACTED]")
		}
	})
}

type structDisplayValueSource struct {
	vals []any
}

func (s structDisplayValueSource) DisplayValues() []any {
	return s.vals
}

func TestActionCredentials_RetryUntilAndErrorConditionShortSecretRedaction(t *testing.T) {
	spanRecorder := tracetest.NewSpanRecorder()
	prevTP := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spanRecorder))
	otel.SetTracerProvider(tp)
	defer func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
	}()

	errReg := newExecMockRegistry()
	var attemptsMu sync.Mutex
	attemptCounts := make(map[string]int)
	errReg.register(&execMockProvider{
		name: "pin-failer",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			in, _ := input.(map[string]any)
			name, _ := in["name"].(string)
			attemptsMu.Lock()
			attemptCounts[name]++
			attempt := attemptCounts[name]
			attemptsMu.Unlock()
			return nil, fmt.Errorf("open %s failed attempt %d", name, attempt)
		},
	})

	ctx := redact.WithSuppressGitHubActionsMasks(context.Background())

	// Failing retry.until retains exact short-PIN masks for errors and telemetry spans.
	oneMilli := duration.New(time.Millisecond)
	untilExpr := celexp.Expression(`false`)
	retryUntilExec := NewExecutor(
		WithRegistry(errReg),
		WithResolverData(map[string]any{"pin": "123"}),
		WithSensitiveResolvers(map[string]bool{"pin": true}),
	)
	resUntil, errUntil := retryUntilExec.Execute(ctx, &Workflow{
		Actions: map[string]*Action{
			"untilAction": {
				Provider: "pin-failer",
				Inputs:   map[string]*spec.ValueRef{"name": {Literal: "until-123"}},
				Retry: &RetryConfig{
					MaxAttempts:  2,
					Backoff:      BackoffFixed,
					InitialDelay: &oneMilli,
					Until:        &untilExpr,
				},
			},
		},
	})
	require.Error(t, errUntil)
	assert.NotContains(t, errUntil.Error(), "123")
	assert.Contains(t, errUntil.Error(), redact.RedactedPlaceholder)
	assert.NotContains(t, resUntil.Actions["untilAction"].Error, "123")
	for _, sp := range spanRecorder.Ended() {
		assert.NotContains(t, sp.Status().Description, "123")
		for _, attr := range sp.Attributes() {
			assert.NotContains(t, fmt.Sprint(attr.Value.AsInterface()), "123")
		}
		for _, ev := range sp.Events() {
			for _, attr := range ev.Attributes {
				assert.NotContains(t, fmt.Sprint(attr.Value.AsInterface()), "123")
			}
		}
	}

	// retryIf and continueOnError inspect the raw error text containing the short PIN
	// while persisted ActionResult errors stay masked.
	condReg := newExecMockRegistry()
	var condCount int
	condReg.register(&execMockProvider{
		name: "pin-cond",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			condCount++
			return nil, errors.New("missing resource 123")
		},
	})

	retryIfExpr := celexp.Expression(`__error.message.contains(_.pin)`)
	contExpr := celexp.Expression(`__error.message.contains(_.pin)`)
	condExec := NewExecutor(
		WithRegistry(condReg),
		WithResolverData(map[string]any{"pin": "123"}),
		WithSensitiveResolvers(map[string]bool{"pin": true}),
	)
	resCond, errCond := condExec.Execute(ctx, &Workflow{
		Actions: map[string]*Action{
			"recoverable": {
				Provider:        "pin-cond",
				ContinueOnError: &spec.Condition{Expr: &contExpr},
				Retry: &RetryConfig{
					MaxAttempts:  2,
					Backoff:      BackoffFixed,
					InitialDelay: &oneMilli,
					RetryIf:      &retryIfExpr,
				},
			},
		},
	})
	require.NoError(t, errCond)
	assert.Equal(t, 2, condCount)
	assert.Equal(t, ExecutionPartialSuccess, resCond.FinalStatus)
	assert.NotContains(t, resCond.Actions["recoverable"].Error, "123")
	assert.Contains(t, resCond.Actions["recoverable"].Error, redact.RedactedPlaceholder)
}
