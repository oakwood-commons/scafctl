// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetProvider_CardAndInteractiveForm(t *testing.T) {
	var out, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	// Static detail card rendering via -o card.
	cmd := CommandProvider(cliParams, ioStreams, "get")
	cmd.SetArgs([]string{"static", "-o", "card"})
	cmd.SetContext(ctx)
	require.NoError(t, cmd.Execute())
	assert.Contains(t, out.String(), "static")
	assert.Contains(t, out.String(), "╭")

	// Interactive mode on non-TTY fails cleanly (both bare -i form and -o card -i).
	out.Reset()
	errBuf.Reset()
	cmdI := CommandProvider(cliParams, ioStreams, "get")
	cmdI.SetArgs([]string{"static", "-i"})
	cmdI.SetContext(ctx)
	err := cmdI.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "interactive mode requires a terminal")

	out.Reset()
	errBuf.Reset()
	cmdCardI := CommandProvider(cliParams, ioStreams, "get")
	cmdCardI.SetArgs([]string{"static", "-o", "card", "-i"})
	cmdCardI.SetContext(ctx)
	err = cmdCardI.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "interactive mode requires a terminal")
}

func TestProviderSchemas_SplitPreviewFormAndWindowSizeResize(t *testing.T) {
	_, listDS, err := tui.ParseSchemaWithDisplay(providerSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, listDS)
	require.NotNil(t, listDS.List)
	assert.Equal(t, tui.SplitPreviewAuto, listDS.List.SplitPreview)

	_, cardDS, err := tui.ParseSchemaWithDisplay(providerDetailSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, cardDS)
	require.NotNil(t, cardDS.Detail)

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	p, ok := reg.Get("static")
	require.True(t, ok)

	schemaJSON, initial, err := provdetail.BuildProviderFormSchema(p.Descriptor(), "mycli", "")
	require.NoError(t, err)

	wideSnap, err := kvx.FormSnapshot(initial, schemaJSON, kvx.WithDimensions(120, 28), kvx.WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "mycli run provider static")

	narrowSnap, err := kvx.FormSnapshot(initial, schemaJSON, kvx.WithDimensions(64, 20), kvx.WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "static")

	var sawResize atomic.Bool
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	_, err = kvx.RunForm(initial, schemaJSON,
		kvx.WithNoColor(true),
		kvx.WithDimensions(90, 24),
		kvx.WithProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(pr),
			tea.WithWindowSize(90, 24),
			tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
				if _, ok := msg.(tea.WindowSizeMsg); ok && sawResize.CompareAndSwap(false, true) {
					go func() {
						_, _ = pw.Write([]byte{0x1b})
						_ = pw.Close()
					}()
				}
				return msg
			}),
		),
	)
	require.NoError(t, err)
	assert.True(t, sawResize.Load(), "expected WindowSizeMsg on interactive provider form")
}

func TestProviderInteractive_PreviewCapabilityPolicyAndExecute(t *testing.T) {
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	p, ok := reg.Get("static")
	require.True(t, ok)

	var out, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &Options{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		CliParams:  cliParams,
	}

	// Write-operation capability escalation to CapabilityAction.
	multiDesc := &provider.Descriptor{
		Name:            "demo",
		Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		WriteOperations: []string{"create_item"},
		Operations: []provider.OperationDescriptor{
			{Name: "get_item", Capabilities: []provider.Capability{provider.CapabilityFrom}},
			{Name: "create_item", IsWrite: true, Capabilities: []provider.Capability{provider.CapabilityAction}},
		},
	}
	capRead, err := provider.ResolveCapabilityForInputs(multiDesc, "", map[string]any{"operation": "get_item"}, "")
	require.NoError(t, err)
	assert.Equal(t, provider.CapabilityFrom, capRead)

	capWrite, err := provider.ResolveCapabilityForInputs(multiDesc, "", map[string]any{"operation": "create_item"}, "")
	require.NoError(t, err)
	assert.Equal(t, provider.CapabilityAction, capWrite)

	// Preview callback masks writeOnly secret fields.
	formCfg := &kvx.FormDisplayConfig{
		Fields: []kvx.FormFieldSchema{
			{Name: "value", Type: "string"},
			{Name: "token", Type: "string", WriteOnly: true, Format: "password"},
		},
	}
	previewFn := buildProviderPreviewFunc(ctx, p.Descriptor(), formCfg, "")
	previewRaw, err := previewFn(map[string]any{"value": "hello", "token": "raw-secret"})
	require.NoError(t, err)
	previewMap, ok := previewRaw.(map[string]any)
	require.True(t, ok)
	inputsMap, ok := previewMap["inputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "hello", inputsMap["value"])
	assert.Equal(t, kvx.MaskedSecretPlaceholder, inputsMap["token"])

	// Execute submitted provider via provider.Execute.
	require.NoError(t, opts.executeSubmittedProvider(ctx, w, p.Descriptor(), p, formCfg, &kvx.FormResult{
		Submitted: true,
		Values:    map[string]any{"value": "hello-world"},
	}))
	assert.Contains(t, out.String(), "hello-world")

	// Uncached provider (prov == nil) prints built command.
	out.Reset()
	require.NoError(t, opts.executeSubmittedProvider(ctx, w, p.Descriptor(), nil, formCfg, &kvx.FormResult{
		Submitted: true,
		Command:   "mycli run provider static value=hello",
	}))
	assert.Contains(t, out.String(), "mycli run provider static value=hello")

	// Runtime provider policy denial blocks interactive execution with ConfigError.
	deniedCtx := config.WithConfig(ctx, &config.Config{
		Providers: config.ProvidersPolicyConfig{Denied: []string{"static"}},
	})
	err = opts.executeSubmittedProvider(deniedCtx, w, p.Descriptor(), p, formCfg, &kvx.FormResult{
		Submitted: true,
		Values:    map[string]any{"value": "blocked"},
	})
	require.Error(t, err)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
}

type echoSecretProvider struct {
	desc       *provider.Descriptor
	failWith   func(inputs map[string]any) error
	streamText func(inputs map[string]any) string
	gotInputs  map[string]any
}

func (p *echoSecretProvider) Descriptor() *provider.Descriptor { return p.desc }

func (p *echoSecretProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	m, _ := input.(map[string]any)
	p.gotInputs = m
	if p.streamText != nil {
		if streams, ok := provider.IOStreamsFromContext(ctx); ok && streams != nil && streams.Out != nil {
			_, _ = fmt.Fprint(streams.Out, p.streamText(m))
		}
	}
	if p.failWith != nil {
		return nil, p.failWith(m)
	}
	return &provider.Output{Data: map[string]any{
		"pin":     m["pin"],
		"code":    m["code"],
		"headers": m["headers"],
		"summary": fmt.Sprintf("pin=%v code=%v", m["pin"], m["code"]),
	}}, nil
}

func TestProviderInteractive_ShortNumericRedactionStructuredDecodeAndPluginLifecycle(t *testing.T) {
	desc := &provider.Descriptor{
		Name:            "echo-sec",
		Version:         semver.MustParse("1.0.0"),
		Capabilities:    []provider.Capability{provider.CapabilityFrom},
		SensitiveFields: []string{"pin", "code"},
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"pin":     {Type: "integer"},
				"code":    {Type: "string"},
				"headers": {Type: "object"},
			},
		},
	}

	var out, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &Options{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		CliParams:  cliParams,
	}

	// Short string ("ab") and numeric (42) secrets are redacted across results and streams,
	// and JSON object inputs are decoded before execution.
	prov := &echoSecretProvider{
		desc: desc,
		streamText: func(m map[string]any) string {
			return fmt.Sprintf("stream pin=%v code=%v\n", m["pin"], m["code"])
		},
	}
	require.NoError(t, opts.executeSubmittedProvider(ctx, w, desc, prov, nil, &kvx.FormResult{
		Submitted: true,
		Values: map[string]any{
			"pin":     42,
			"code":    "ab",
			"headers": `{"X-Trace":"ok"}`,
		},
	}))
	assert.Equal(t, map[string]any{"X-Trace": "ok"}, prov.gotInputs["headers"])
	assert.NotContains(t, out.String(), "42")
	assert.NotContains(t, out.String(), "code=ab")
	assert.Contains(t, out.String(), "[REDACTED]")

	// Short/numeric secrets are also redacted from provider execution errors.
	out.Reset()
	errBuf.Reset()
	errProv := &echoSecretProvider{
		desc: desc,
		failWith: func(m map[string]any) error {
			return fmt.Errorf("rejected pin=%v code=%v", m["pin"], m["code"])
		},
	}
	execErr := opts.executeSubmittedProvider(ctx, w, desc, errProv, nil, &kvx.FormResult{
		Submitted: true,
		Values:    map[string]any{"pin": 42, "code": "ab"},
	})
	require.Error(t, execErr)
	assert.NotContains(t, execErr.Error(), "42")
	assert.NotContains(t, execErr.Error(), "code=ab")
	assert.Contains(t, execErr.Error(), "[REDACTED]")

	// Overlapping context secret ("9876") and sensitive numeric input (987654):
	// execution-time error redaction must scrub the full "987654" without exposing "54".
	out.Reset()
	errBuf.Reset()
	overlapTracker := redact.NewTracker()
	overlapTracker.Track("9876")
	overlapCtx := redact.WithTracker(ctx, overlapTracker)
	overlapErrProv := &echoSecretProvider{
		desc: desc,
		failWith: func(m map[string]any) error {
			return fmt.Errorf("pin=%v", m["pin"])
		},
	}
	overlapErr := opts.executeSubmittedProvider(overlapCtx, w, desc, overlapErrProv, nil, &kvx.FormResult{
		Submitted: true,
		Values:    map[string]any{"pin": 987654},
	})
	require.Error(t, overlapErr)
	assert.NotContains(t, overlapErr.Error(), "987654")
	assert.NotContains(t, overlapErr.Error(), "[REDACTED]54")
	assert.Contains(t, overlapErr.Error(), "pin=[REDACTED]")

	// Invalid JSON for object property fails cleanly with InvalidInput.
	badErr := opts.executeSubmittedProvider(ctx, w, desc, prov, nil, &kvx.FormResult{
		Submitted: true,
		Values:    map[string]any{"headers": "{not-json"},
	})
	require.Error(t, badErr)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(badErr))

	// Live plugin resolution seam invokes cleanup on exit and surfaces policy errors.
	var cleaned atomic.Bool
	optsPlugin := &Options{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		registry:   provider.NewRegistry(),
		resolvePluginProvider: func(_ context.Context, name string) (provider.Provider, func(), error) {
			assert.Equal(t, "echo-sec", name)
			return prov, func() { cleaned.Store(true) }, nil
		},
	}
	// Non-TTY RunForm fails after resolving; deferred cleanup must still run.
	launchErr := optsPlugin.launchInteractiveProviderForm(ctx, desc)
	require.Error(t, launchErr)
	assert.True(t, cleaned.Load(), "plugin client cleanup must run after interactive lifecycle")

	optsDenied := &Options{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		registry:   provider.NewRegistry(),
		resolvePluginProvider: func(_ context.Context, _ string) (provider.Provider, func(), error) {
			return nil, nil, fmt.Errorf("blocked: %w", plugin.ErrPluginDenied)
		},
	}
	deniedErr := optsDenied.launchInteractiveProviderForm(ctx, desc)
	require.Error(t, deniedErr)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(deniedErr))
	assert.True(t, errors.Is(deniedErr, plugin.ErrPluginDenied))
}

func TestProviderInteractive_SolutionProviderReceivesRuntimeDependencies(t *testing.T) {
	dir := t.TempDir()
	childFile := filepath.Join(dir, "child.yaml")
	require.NoError(t, os.WriteFile(childFile, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-sub
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello-from-sub
`), 0o600))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	solProv, ok := reg.Get(solutionprovider.ProviderName)
	require.True(t, ok)

	var out, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &Options{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		registry:   reg,
	}

	require.NoError(t, opts.executeSubmittedProvider(ctx, w, solProv.Descriptor(), solProv, nil, &kvx.FormResult{
		Submitted: true,
		Values:    map[string]any{"source": childFile},
	}))
	assert.Contains(t, out.String(), "hello-from-sub")
}
