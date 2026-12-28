// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"bytes"
	"context"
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
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	solutionpkg "github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const interactiveTestSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: pipeline-demo
  displayName: Pipeline Demo
  version: 1.0.0
  description: Demonstrates phased DAG and interactive parameter form
spec:
  resolvers:
    env:
      type: string
      description: Target environment
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: dev
    apiToken:
      type: string
      sensitive: true
      description: Secret token
      resolve:
        with:
          - provider: parameter
            inputs:
              key: apiToken
  workflow:
    actions:
      lint:
        description: Lint sources
        provider: message
        inputs:
          message: "linting"
      test:
        description: Run tests
        provider: message
        inputs:
          message: "testing"
      deploy:
        description: Deploy app
        dependsOn: [lint, test]
        provider: message
        inputs:
          message: "deploying to {{ .env }}"
`

func TestGetSolution_GraphOutputAndNoWorkflowFallback(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(interactiveTestSolutionYAML), 0o600))

	var out, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}

	cmd := CommandSolution(cliParams, ioStreams, "get")
	cmd.SetArgs([]string{"-f", solFile, "-o", "graph"})
	cmd.SetContext(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)))

	require.NoError(t, cmd.Execute())
	got := out.String()
	assert.Contains(t, got, "Action Phase 1")
	assert.Contains(t, got, "Action Phase 2")
	assert.Contains(t, got, "lint")
	assert.Contains(t, got, "test")
	assert.Contains(t, got, "deploy")

	// No-workflow solution emits clean message instead of erroring.
	noWfFile := filepath.Join(dir, "nowf.yaml")
	require.NoError(t, os.WriteFile(noWfFile, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: no-wf
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`), 0o600))

	out.Reset()
	errBuf.Reset()
	cmdNoWf := CommandSolution(cliParams, ioStreams, "get")
	cmdNoWf.SetArgs([]string{"-f", noWfFile, "-o", "graph"})
	cmdNoWf.SetContext(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)))
	require.NoError(t, cmdNoWf.Execute())
	assert.Empty(t, out.String())
	assert.Contains(t, errBuf.String(), "No workflow actions defined.")
}

func TestGetSolution_InteractiveFormPreviewExecutionAndResize(t *testing.T) {
	var sol solutionpkg.Solution
	require.NoError(t, sol.FromYAML([]byte(interactiveTestSolutionYAML)))

	ctx := context.Background()
	usage, err := inspect.BuildUsage(ctx, &sol, "solution.yaml", "mycli")
	require.NoError(t, err)

	schemaJSON, err := formschema.BuildKvxFormSchemaJSON(usage, formschema.KvxFormConfig{})
	require.NoError(t, err)

	_, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Form)

	var out, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
	w := writer.New(ioStreams, cliParams)
	ctx = writer.WithWriter(ctx, w)

	opts := &CmdOptionsVersion{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		BinaryName: "mycli",
	}

	// Preview callback runs side-effect-free dryrun and masks secrets.
	previewFn := opts.buildSolutionPreviewFunc(ctx, &sol, nil, ds.Form)
	previewRaw, err := previewFn(map[string]any{"env": "staging", "apiToken": "super-secret"})
	require.NoError(t, err)
	previewMap, ok := previewRaw.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, previewMap["dryRun"])
	paramsMap, ok := previewMap["parameters"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "staging", paramsMap["env"])
	assert.Equal(t, kvx.MaskedSecretPlaceholder, paramsMap["apiToken"])

	// Denied provider policy is enforced in preview and execution.
	deniedCfg := &config.Config{
		Providers: config.ProvidersPolicyConfig{
			Denied: []string{"message"},
		},
	}
	deniedCtx := config.WithConfig(ctx, deniedCfg)
	err = opts.executeSubmittedSolution(deniedCtx, w, &sol, nil, ds.Form, map[string]any{"env": "prod", "apiToken": "super-secret-value"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "super-secret-value")

	// Snapshots at wide and narrow dimensions + live WindowSizeMsg resize.
	wideSnap, err := kvx.FormSnapshot(nil, schemaJSON, kvx.WithDimensions(120, 28), kvx.WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "Pipeline Demo")

	narrowSnap, err := kvx.FormSnapshot(nil, schemaJSON, kvx.WithDimensions(64, 20), kvx.WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "Pipeline Demo")

	var sawResize atomic.Bool
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	_, err = kvx.RunForm(nil, schemaJSON,
		kvx.WithNoColor(true),
		kvx.WithDimensions(80, 24),
		kvx.WithProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(pr),
			tea.WithWindowSize(80, 24),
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
	assert.True(t, sawResize.Load(), "expected WindowSizeMsg during interactive solution form")

	// Direct execution helper runs the workflow cleanly after TUI exit.
	require.NoError(t, opts.executeSubmittedSolution(ctx, w, &sol, nil, ds.Form, map[string]any{"env": "prod", "apiToken": "tok"}))
	assert.Contains(t, out.String(), "completed")

	// Interactive mode on non-TTY fails cleanly (and -a with -i is accepted past flag validation).
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(interactiveTestSolutionYAML), 0o600))
	out.Reset()
	errBuf.Reset()
	cmd := CommandSolution(cliParams, ioStreams, "get")
	cmd.SetArgs([]string{"-f", solFile, "-a", "deploy", "-i"})
	cmd.SetContext(ctx)
	err = cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "interactive mode requires a terminal")

	// Explicit -o quiet takes precedence over -i (does not launch RunForm).
	out.Reset()
	errBuf.Reset()
	cmdQuiet := CommandSolution(cliParams, ioStreams, "get")
	cmdQuiet.SetArgs([]string{"-f", solFile, "-i", "-o", "quiet"})
	cmdQuiet.SetContext(ctx)
	require.NoError(t, cmdQuiet.Execute())
	assert.Empty(t, out.String())
}

func TestSolutionListSchema_SplitPreviewAndWindowSizeResize(t *testing.T) {
	_, ds, err := tui.ParseSchemaWithDisplay(solutionSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.List)
	assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)

	items := []catalogItem{
		{Name: "app-one", Version: "1.0.0", DisplayName: "App One", Description: "First solution", Category: "ci", Kind: "solution", Catalog: "local"},
		{Name: "app-two", Version: "2.0.0", DisplayName: "", Description: "Second solution", Category: "", Kind: "solution", Catalog: "official"},
	}

	wideSnap, err := kvx.Snapshot(items,
		kvx.WithAppName("scafctl get solution"),
		kvx.WithDimensions(130, 28),
		kvx.WithNoColor(true),
		kvx.WithDisplaySchemaJSON(solutionSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "app-one")
	assert.Contains(t, wideSnap, "First solution")

	narrowSnap, err := kvx.Snapshot(items,
		kvx.WithAppName("scafctl get solution"),
		kvx.WithDimensions(70, 24),
		kvx.WithNoColor(true),
		kvx.WithDisplaySchemaJSON(solutionSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "app-one")

	var sawResize atomic.Bool
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	err = kvx.View(items,
		kvx.WithInteractive(true),
		kvx.WithNoColor(true),
		kvx.WithDimensions(130, 28),
		kvx.WithDisplaySchemaJSON(solutionSchemaJSON),
		kvx.WithProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(pr),
			tea.WithWindowSize(130, 28),
			tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
				if _, ok := msg.(tea.WindowSizeMsg); ok && sawResize.CompareAndSwap(false, true) {
					go func() {
						_, _ = pw.Write([]byte("q"))
						_ = pw.Close()
					}()
				}
				return msg
			}),
		),
	)
	require.NoError(t, err)
	assert.True(t, sawResize.Load(), "expected WindowSizeMsg on split-preview solution list")
}

func TestGetSolution_ScopedActionInteractiveSkipsUnrelatedRequiredResolvers(t *testing.T) {
	const scopedYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: scoped-demo
  version: 1.0.0
spec:
  resolvers:
    deployTarget:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: deployTarget
      validate:
        with:
          - provider: validation
            inputs:
              expression: "__self != ''"
    unrelatedRequired:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: unrelatedRequired
      validate:
        with:
          - provider: validation
            inputs:
              expression: "__self != ''"
  workflow:
    actions:
      deploy:
        provider: message
        inputs:
          message: "deploy {{ .deployTarget }}"
      other:
        provider: message
        inputs:
          message: "other {{ .unrelatedRequired }}"
`
	var sol solutionpkg.Solution
	require.NoError(t, sol.FromYAML([]byte(scopedYAML)))

	var out, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &CmdOptionsVersion{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		BinaryName: "mycli",
		Action:     "deploy",
	}

	// Only deployTarget is supplied; unrelatedRequired is omitted and must not be executed.
	previewFn := opts.buildSolutionPreviewFunc(ctx, &sol, nil, nil)
	previewRaw, err := previewFn(map[string]any{"deployTarget": "prod"})
	require.NoError(t, err)
	require.NotNil(t, previewRaw)

	require.NoError(t, opts.executeSubmittedSolution(ctx, w, &sol, nil, nil, map[string]any{"deployTarget": "prod"}))
	assert.Contains(t, out.String(), "completed")
}

func TestGetSolution_InteractivePreviewConfigOutputDir(t *testing.T) {
	const previewYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: preview-cfg-out
  version: 1.0.0
spec:
  workflow:
    defaultOutputDir: ./default-out
    actions:
      announce:
        provider: message
        inputs:
          message:
            expr: '"dir=" + __outputDir'
`
	var sol solutionpkg.Solution
	require.NoError(t, sol.FromYAML([]byte(previewYAML)))

	cfgOutDir := filepath.Join(t.TempDir(), "configured-out")
	var out, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = config.WithConfig(ctx, &config.Config{Action: config.ActionConfig{OutputDir: cfgOutDir}})

	opts := &CmdOptionsVersion{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		BinaryName: "mycli",
	}
	reg, regErr := builtin.DefaultRegistry(ctx)
	require.NoError(t, regErr)

	previewFn := opts.buildSolutionPreviewFunc(ctx, &sol, reg, nil)
	previewRaw, err := previewFn(nil)
	require.NoError(t, err)

	previewMap, ok := previewRaw.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, cfgOutDir, previewMap["outputDir"])
}

func TestGetSolution_GraphIncludesInferredDepsAndFinallySection(t *testing.T) {
	const graphYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: graph-finally-demo
  version: 1.0.0
spec:
  workflow:
    actions:
      build:
        provider: message
        inputs:
          message: "building"
      deploy:
        provider: message
        inputs:
          message:
            expr: "'deploying ' + string(__actions.build.results)"
    finally:
      cleanup:
        provider: message
        inputs:
          message: "cleaning up"
`
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(graphYAML), 0o600))

	var out, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}

	cmd := CommandSolution(cliParams, ioStreams, "get")
	cmd.SetArgs([]string{"-f", solFile, "-o", "graph"})
	cmd.SetContext(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)))

	require.NoError(t, cmd.Execute())
	got := out.String()
	assert.Contains(t, got, "Action Phase 1")
	assert.Contains(t, got, "Action Phase 2")
	assert.Contains(t, got, "Finally")
	assert.Contains(t, got, "build")
	assert.Contains(t, got, "deploy")
	assert.Contains(t, got, "cleanup")

	// Also verify interactive x-kvx-graph snapshot via solutionGraphSchemaJSON in LR and TD layouts.
	_, ds, err := tui.ParseSchemaWithDisplay(solutionGraphSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Graph)
	assert.Equal(t, "stage", ds.Graph.StageLabelField)
	require.NotNil(t, ds.Detail)
	assert.Equal(t, []string{"sameSectionDeps", "stage"}, ds.Detail.HiddenFields)

	var sol solutionpkg.Solution
	require.NoError(t, sol.FromYAML([]byte(graphYAML)))
	wfGraph := inspect.BuildWorkflowGraph(&sol)

	wideSnap, err := kvx.Snapshot(wfGraph,
		kvx.WithAppName("mycli get solution"),
		kvx.WithDisplaySchemaJSON(solutionGraphSchemaJSON),
		kvx.WithDimensions(180, 28),
		kvx.WithNoColor(true),
	)
	require.NoError(t, err)
	assert.Regexp(t, `Action Phase 1\s+->\s+Action Phase 2\s+->\s+Finally`, wideSnap)
	assert.NotContains(t, wideSnap, "Other")

	narrowSnap, err := kvx.Snapshot(wfGraph,
		kvx.WithAppName("mycli get solution"),
		kvx.WithDisplaySchemaJSON(solutionGraphSchemaJSON),
		kvx.WithDimensions(58, 34),
		kvx.WithNoColor(true),
	)
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "Action Phase 1")
	assert.Contains(t, narrowSnap, "Action Phase 2")
	assert.Contains(t, narrowSnap, "Finally")
	assert.Contains(t, narrowSnap, "▼")
}

type stubStreamFailProvider struct {
	fail bool
}

func (s *stubStreamFailProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         "stub-stream",
		APIVersion:   "v1",
		Description:  "Stub streaming provider for redaction tests",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityAction},
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"line": {Type: "string"},
			},
		},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"success": {Type: "boolean"},
				},
			},
		},
	}
}

func (s *stubStreamFailProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	m, _ := input.(map[string]any)
	line, _ := m["line"].(string)
	if streams, ok := provider.IOStreamsFromContext(ctx); ok && streams != nil && streams.Out != nil {
		_, _ = fmt.Fprintln(streams.Out, line)
	}
	if s.fail {
		return nil, fmt.Errorf("failed line: %s", line)
	}
	return &provider.Output{Data: map[string]any{"success": true}}, nil
}

func TestGetSolution_InteractiveRedactsSensitiveResolverStreamsAndActionErrors(t *testing.T) {
	const sensYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sensitive-resolver-demo
  version: 1.0.0
spec:
  resolvers:
    staticSecret:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: "super-static-secret"
    shortPin:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: "xy"
    numericPin:
      type: int
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: 42
  workflow:
    actions:
      emit:
        provider: stub-stream
        inputs:
          line:
            tmpl: "s={{ .staticSecret }} short={{ .shortPin }} pin={{ .numericPin }}"
`
	var sol solutionpkg.Solution
	require.NoError(t, sol.FromYAML([]byte(sensYAML)))

	runCase := func(t *testing.T, fail bool) (string, error) {
		t.Helper()
		defaultReg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		staticProv, ok := defaultReg.Get("static")
		require.True(t, ok)

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticProv))
		require.NoError(t, reg.Register(&stubStreamFailProvider{fail: fail}))

		var out, errBuf bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		opts := &CmdOptionsVersion{
			IOStreams:  ioStreams,
			CliParams:  cliParams,
			BinaryName: "mycli",
		}
		execErr := opts.executeSubmittedSolution(ctx, w, &sol, reg, nil, map[string]any{})
		return out.String() + "\n" + errBuf.String(), execErr
	}

	// Streaming action output must scrub static, short, and numeric sensitive resolvers.
	streamed, err := runCase(t, false)
	require.NoError(t, err)
	assert.NotContains(t, streamed, "super-static-secret")
	assert.NotContains(t, streamed, "short=xy")
	assert.NotContains(t, streamed, "pin=42")
	assert.Contains(t, streamed, "[REDACTED]")

	// Failing action error and streamed output must scrub all sensitive resolvers.
	failedOut, err := runCase(t, true)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "super-static-secret")
	assert.NotContains(t, err.Error(), "short=xy")
	assert.NotContains(t, err.Error(), "pin=42")
	assert.NotContains(t, failedOut, "super-static-secret")
	assert.NotContains(t, failedOut, "short=xy")
	assert.NotContains(t, failedOut, "pin=42")
}

func TestGetSolution_InteractiveStateLifecycle(t *testing.T) {
	t.Parallel()

	const statefulYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: interactive-state-demo
  version: 1.0.0
state:
  enabled: true
  load:
    provider: file
    inputs:
      path: state.json
  save:
    - extends: load
spec:
  resolvers:
    region:
      type: string
      immutable: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
              default: us-east1
    persistedRegion:
      type: string
      resolve:
        with:
          - provider: state
            inputs:
              operation: get
              key: region
              default: unset
  workflow:
    actions:
      writeMarker:
        provider: file
        inputs:
          operation: write
          path: marker.txt
          content:
            tmpl: "region={{ .region }} prev={{ .persistedRegion }}"
`
	var sol solutionpkg.Solution
	require.NoError(t, sol.FromYAML([]byte(statefulYAML)))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	workDir := t.TempDir()
	stateFile := filepath.Join(workDir, "state.json")
	markerFile := filepath.Join(workDir, "marker.txt")

	type interactiveEnv struct {
		opts   *CmdOptionsVersion
		w      *writer.Writer
		ctx    context.Context
		out    *bytes.Buffer
		errBuf *bytes.Buffer
	}
	newEnv := func() interactiveEnv {
		var out, errBuf bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)
		ctx = provider.WithInvokingDirectory(ctx, workDir)
		opts := &CmdOptionsVersion{
			IOStreams:  ioStreams,
			CliParams:  cliParams,
			BinaryName: "mycli",
		}
		return interactiveEnv{opts: opts, w: w, ctx: ctx, out: &out, errBuf: &errBuf}
	}

	// 1. Preview on fresh state must NOT save state.json or write marker.txt.
	env := newEnv()
	previewFn := env.opts.buildSolutionPreviewFunc(env.ctx, &sol, reg, nil)
	previewRaw, err := previewFn(map[string]any{"region": "us-east1"})
	require.NoError(t, err)
	require.NotNil(t, previewRaw)
	_, statErr := os.Stat(stateFile)
	assert.True(t, os.IsNotExist(statErr), "preview must never create or save state")
	_, markerStatErr := os.Stat(markerFile)
	assert.True(t, os.IsNotExist(markerStatErr), "preview must never execute actions")

	// 2. First submit runs action and persists state.json (with immutable lock for region).
	env = newEnv()
	require.NoError(t, env.opts.executeSubmittedSolution(env.ctx, env.w, &sol, reg, nil, map[string]any{"region": "us-east1"}))
	assert.Contains(t, env.out.String(), "completed")

	markerBytes, err := os.ReadFile(markerFile)
	require.NoError(t, err)
	assert.Equal(t, "region=us-east1 prev=unset", string(markerBytes))

	savedBefore, err := os.ReadFile(stateFile)
	require.NoError(t, err)
	assert.Contains(t, string(savedBefore), "us-east1")

	// 3. Preview after save loads persisted state (state provider serves "us-east1")
	// and does NOT modify state.json.
	env = newEnv()
	previewFn2 := env.opts.buildSolutionPreviewFunc(env.ctx, &sol, reg, nil)
	previewRaw2, err := previewFn2(map[string]any{"region": "us-east1"})
	require.NoError(t, err)
	previewMap, ok := previewRaw2.(map[string]any)
	require.True(t, ok)
	actionPlan, ok := previewMap["actionPlan"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, actionPlan)
	savedAfterPreview, err := os.ReadFile(stateFile)
	require.NoError(t, err)
	assert.Equal(t, string(savedBefore), string(savedAfterPreview), "preview must not modify persisted state")

	// 4. Submit with drifted immutable value MUST fail verification BEFORE the side-effecting
	// action runs, leaving marker.txt untouched and state.json intact.
	require.NoError(t, os.Remove(markerFile))
	env = newEnv()
	driftErr := env.opts.executeSubmittedSolution(env.ctx, env.w, &sol, reg, nil, map[string]any{"region": "eu-west1"})
	require.Error(t, driftErr)
	assert.Contains(t, driftErr.Error(), "region")
	assert.Contains(t, env.errBuf.String(), "region")
	_, markerStatErr = os.Stat(markerFile)
	assert.True(t, os.IsNotExist(markerStatErr), "immutable drift must block side-effecting actions")

	// 5. Submit with matching immutable value succeeds and state provider sees persisted value.
	env = newEnv()
	require.NoError(t, env.opts.executeSubmittedSolution(env.ctx, env.w, &sol, reg, nil, map[string]any{"region": "us-east1"}))
	assert.Contains(t, env.out.String(), "completed")
	markerBytes, err = os.ReadFile(markerFile)
	require.NoError(t, err)
	assert.Equal(t, "region=us-east1 prev=us-east1", string(markerBytes))

	// 6. Resolver-only solution with state: preview never saves; submit verifies immutables & saves.
	const resolverOnlyStatefulYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-only-state-demo
  version: 1.0.0
state:
  enabled: true
  load:
    provider: file
    inputs:
      path: resolver-state.json
  save:
    - extends: load
spec:
  resolvers:
    env:
      type: string
      immutable: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: staging
    prevEnv:
      type: string
      resolve:
        with:
          - provider: state
            inputs:
              operation: get
              key: env
              default: none
`
	var resOnlySol solutionpkg.Solution
	require.NoError(t, resOnlySol.FromYAML([]byte(resolverOnlyStatefulYAML)))
	resStateFile := filepath.Join(workDir, "resolver-state.json")

	env = newEnv()
	resPreview := env.opts.buildSolutionPreviewFunc(env.ctx, &resOnlySol, reg, nil)
	_, err = resPreview(map[string]any{"env": "staging"})
	require.NoError(t, err)
	_, statErr = os.Stat(resStateFile)
	assert.True(t, os.IsNotExist(statErr), "resolver-only preview must not save state")

	env = newEnv()
	require.NoError(t, env.opts.executeSubmittedSolution(env.ctx, env.w, &resOnlySol, reg, nil, map[string]any{"env": "staging"}))
	assert.Contains(t, env.out.String(), "staging")
	_, err = os.Stat(resStateFile)
	require.NoError(t, err, "resolver-only submit must persist state")

	env = newEnv()
	driftResErr := env.opts.executeSubmittedSolution(env.ctx, env.w, &resOnlySol, reg, nil, map[string]any{"env": "prod"})
	require.Error(t, driftResErr)
	assert.Contains(t, driftResErr.Error(), "env")
}

func TestBuildSolutionPreviewFunc_ResolvesRelativeConfigOutputDirAgainstWorkDir(t *testing.T) {
	callerDir := t.TempDir()
	bundleDir := t.TempDir()
	t.Chdir(bundleDir)

	var sol solutionpkg.Solution
	require.NoError(t, sol.FromYAML([]byte(interactiveTestSolutionYAML)))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	var out, errBuf bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
	cliParams := settings.NewCliParams()
	opts := &CmdOptionsVersion{IOStreams: ioStreams, CliParams: cliParams}

	cfg := &config.Config{
		Action: config.ActionConfig{
			OutputDir: "rel-out",
		},
	}
	ctx := config.WithConfig(context.Background(), cfg)
	ctx = provider.WithInvokingDirectory(ctx, callerDir)

	previewFn := opts.buildSolutionPreviewFunc(ctx, &sol, reg, nil)
	reportAny, err := previewFn(map[string]any{"env": "prod", "apiToken": "tok"})
	require.NoError(t, err)
	reportMap, ok := reportAny.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, filepath.Join(callerDir, "rel-out"), reportMap["outputDir"])
}
