// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package schema

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const testSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: service-template
  displayName: Service Template
  version: 1.0.0
  description: Scaffold and deploy a backend service
spec:
  resolvers:
    appName:
      type: string
      displayName: Application Name
      description: Lowercase service slug
      example: orders-api
      resolve:
        with:
          - provider: parameter
            inputs:
              key: appName
      validate:
        with:
          - provider: validation
            inputs:
              match: "^[a-z][a-z0-9-]{2,62}$"
    environment:
      type: string
      description: Deployment environment
      resolve:
        with:
          - provider: parameter
            inputs:
              key: environment
              default: dev
      validate:
        with:
          - provider: validation
            inputs:
              expression: '__self in ["dev", "staging", "prod"]'
    apiSecret:
      type: string
      sensitive: true
      description: Registry secret token
      resolve:
        with:
          - provider: parameter
            inputs:
              key: apiSecret
    deployCluster:
      type: string
      description: Explicit cluster target
      resolve:
        with:
          - provider: parameter
            inputs:
              key: deployCluster
              default: cluster-a
    internalDebug:
      type: bool
      internal: true
      description: Enable internal diagnostics
      resolve:
        with:
          - provider: parameter
            inputs:
              key: internalDebug
              default: false
  workflow:
    actions:
      scaffold:
        description: Render starter files
        provider: message
        inputs:
          message:
            expr: "_.appName + ':' + _.environment + ':' + _.apiSecret + ':' + string(_.internalDebug)"
      deploy:
        alias: d
        description: Deploy workload to cluster
        explicit: true
        provider: message
        inputs:
          message:
            expr: "_.deployCluster"
`

func TestCommandSchema_MetadataAndEmbedderBinaryName(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		binaryName    string
		commandPrefix []string
		wantPrefix    string
	}{
		{name: "default scafctl", binaryName: "", wantPrefix: "scafctl"},
		{name: "custom binary mycli", binaryName: "mycli", wantPrefix: "mycli"},
		{name: "custom binary containing scafctl", binaryName: "myscafctl", wantPrefix: "myscafctl"},
		{name: "subcommand-mounted embedder", binaryName: "acme", commandPrefix: []string{"platform", "ops"}, wantPrefix: "acme platform ops"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cliParams := settings.NewCliParams()
			cliParams.BinaryName = tc.binaryName
			cliParams.CommandPrefix = tc.commandPrefix
			ioStreams, _, _ := terminal.NewTestIOStreams()

			cmd := CommandSchema(cliParams, ioStreams, "get")
			require.NotNil(t, cmd)
			assert.Equal(t, "schema [name[@version] | .]", cmd.Use)
			assert.Contains(t, cmd.Aliases, "schemas")
			assert.True(t, cmd.SilenceUsage)
			assert.Contains(t, cmd.Example, tc.wantPrefix+" get schema -f ./solution.yaml -o json")
			assert.Contains(t, cmd.Long, tc.wantPrefix+" get schema")

			if tc.binaryName != "" && !strings.Contains(tc.binaryName, "scafctl") {
				assert.NotContains(t, cmd.Use, "scafctl")
				assert.NotContains(t, cmd.Short, "scafctl")
				assert.NotContains(t, cmd.Long, "scafctl")
				assert.NotContains(t, cmd.Example, "scafctl")
			}
		})
	}
}

func TestCommandSchema_ExecutionModes(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(testSolutionYAML), 0o600))

	overridePath := filepath.Join(dir, "overrides.yaml")
	require.NoError(t, os.WriteFile(overridePath, []byte(`
ui:order:
  - appName
  - environment
  - apiSecret
properties:
  environment:
    ui:widget: radio
    ui:props:
      inline: true
  apiSecret:
    ui:description: Paste token from secret manager
`), 0o600))

	t.Run("default -o auto emits valid YAML schema", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSchema(cliParams, ioStreams, "scafctl/get")
		cmd.SetArgs([]string{"-f", solPath})
		require.NoError(t, cmd.Execute())

		var parsed map[string]any
		require.NoError(t, yaml.Unmarshal(out.Bytes(), &parsed))
		assert.Equal(t, "https://json-schema.org/draft/2020-12/schema", parsed["$schema"])
		assert.Equal(t, "Service Template", parsed["title"])
		assert.Equal(t, []any{"apiSecret", "appName"}, parsed["required"])

		props := parsed["properties"].(map[string]any)
		assert.Contains(t, props, "appName")
		assert.Contains(t, props, "environment")
		assert.Contains(t, props, "apiSecret")
		assert.NotContains(t, props, "deployCluster")
		assert.NotContains(t, props, "internalDebug")
	})

	t.Run("-o json with --action alias and --override-file", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSchema(cliParams, ioStreams, "scafctl/get")
		cmd.SetArgs([]string{"-f", solPath, "--override-file", overridePath, "-o", "json"})
		require.NoError(t, cmd.Execute())

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
		assert.Equal(t, []any{"appName", "environment", "apiSecret"}, parsed["ui:order"])
		props := parsed["properties"].(map[string]any)
		envProp := props["environment"].(map[string]any)
		assert.Equal(t, "radio", envProp["ui:widget"])
		secProp := props["apiSecret"].(map[string]any)
		assert.Equal(t, "password", secProp["format"])
		assert.Equal(t, true, secProp["writeOnly"])
		assert.Equal(t, "Paste token from secret manager", secProp["ui:description"])

		// Action-scoped via -a d
		ioStreams2, out2, _ := terminal.NewTestIOStreams()
		cmd2 := CommandSchema(cliParams, ioStreams2, "scafctl/get")
		cmd2.SetArgs([]string{"-f", solPath, "-a", "d", "-o", "json"})
		require.NoError(t, cmd2.Execute())

		var deployParsed map[string]any
		require.NoError(t, json.Unmarshal(out2.Bytes(), &deployParsed))
		deployProps := deployParsed["properties"].(map[string]any)
		assert.Len(t, deployProps, 1)
		assert.Contains(t, deployProps, "deployCluster")
	})

	t.Run("--all includes internal and explicit parameters", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSchema(cliParams, ioStreams, "scafctl/get")
		cmd.SetArgs([]string{"-f", solPath, "--all", "-o", "json"})
		require.NoError(t, cmd.Execute())

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
		props := parsed["properties"].(map[string]any)
		assert.Contains(t, props, "internalDebug")
		assert.Contains(t, props, "deployCluster")
	})

	t.Run("scalar and scalar-slice -e projections emit bare plain text", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSchema(cliParams, ioStreams, "scafctl/get")
		cmd.SetArgs([]string{"-f", solPath, "-e", "_.properties.apiSecret.format"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, "password\n", out.String())

		ioStreamsSlice, outSlice, _ := terminal.NewTestIOStreams()
		cmdSlice := CommandSchema(cliParams, ioStreamsSlice, "scafctl/get")
		cmdSlice.SetArgs([]string{"-f", solPath, "-e", "_.required"})
		require.NoError(t, cmdSlice.Execute())
		assert.Equal(t, "apiSecret\nappName\n", outSlice.String())

		ioStreamsMap, outMap, _ := terminal.NewTestIOStreams()
		cmdMap := CommandSchema(cliParams, ioStreamsMap, "scafctl/get")
		cmdMap.SetArgs([]string{"-f", solPath, "-e", "_.properties.environment"})
		require.NoError(t, cmdMap.Execute())
		var subMap map[string]any
		require.NoError(t, yaml.Unmarshal(outMap.Bytes(), &subMap))
		assert.Equal(t, "dev", subMap["default"])

		// Non-scalar array projections render as structured YAML on stdout and JSON in *.json files.
		ioStreamsObjArr, outObjArr, _ := terminal.NewTestIOStreams()
		cmdObjArr := CommandSchema(cliParams, ioStreamsObjArr, "scafctl/get")
		cmdObjArr.SetArgs([]string{"-f", solPath, "-e", "[_.properties.environment, _.properties.apiSecret]"})
		require.NoError(t, cmdObjArr.Execute())
		var yamlArr []map[string]any
		require.NoError(t, yaml.Unmarshal(outObjArr.Bytes(), &yamlArr))
		require.Len(t, yamlArr, 2)
		assert.Equal(t, "dev", yamlArr[0]["default"])
		assert.Equal(t, "password", yamlArr[1]["format"])

		arrOutPath := filepath.Join(t.TempDir(), "projected-array.json")
		ioStreamsArrFile, _, _ := terminal.NewTestIOStreams()
		cmdArrFile := CommandSchema(cliParams, ioStreamsArrFile, "scafctl/get")
		cmdArrFile.SetArgs([]string{"-f", solPath, "-e", "[_.properties.environment, _.properties.apiSecret]", "--output-file", arrOutPath})
		require.NoError(t, cmdArrFile.Execute())
		arrFileBytes, rErr := os.ReadFile(arrOutPath)
		require.NoError(t, rErr)
		var jsonArr []map[string]any
		require.NoError(t, json.Unmarshal(arrFileBytes, &jsonArr))
		require.Len(t, jsonArr, 2)
		assert.Equal(t, "dev", jsonArr[0]["default"])
		assert.Equal(t, true, jsonArr[1]["writeOnly"])
	})

	t.Run("stdin -f - and -o quiet", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		inBuf := io.NopCloser(strings.NewReader(testSolutionYAML))
		var outBuf, errBuf bytes.Buffer
		ioStreams := &terminal.IOStreams{In: inBuf, Out: &outBuf, ErrOut: &errBuf}

		cmd := CommandSchema(cliParams, ioStreams, "scafctl/get")
		cmd.SetArgs([]string{"-f", "-", "-o", "json"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), `"Service Template"`)

		ioQuiet, outQuiet, _ := terminal.NewTestIOStreams()
		cmdQuiet := CommandSchema(cliParams, ioQuiet, "scafctl/get")
		cmdQuiet.SetArgs([]string{"-f", solPath, "-o", "quiet"})
		require.NoError(t, cmdQuiet.Execute())
		assert.Empty(t, outQuiet.String())
	})

	t.Run("positional directory target resolves --output-file against caller working dir", func(t *testing.T) {
		t.Parallel()
		callerDir := t.TempDir()
		ctx := provider.WithWorkingDirectory(context.Background(), callerDir)

		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		cmd := CommandSchema(cliParams, ioStreams, "scafctl/get")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{dir, "--output-file", "exported.json"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "Schema written to exported.json")

		writtenPath := filepath.Join(callerDir, "exported.json")
		info, err := os.Stat(writtenPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

		raw, err := os.ReadFile(writtenPath)
		require.NoError(t, err)
		var parsed map[string]any
		require.NoError(t, json.Unmarshal(raw, &parsed))
		assert.Equal(t, "Service Template", parsed["title"])

		// Overwriting an existing 0400 read-only file via atomic rename resets mode to 0600 and writes valid JSON.
		require.NoError(t, os.Chmod(writtenPath, 0o400))
		ioStreamsSub, _, _ := terminal.NewTestIOStreams()
		cmdSub := CommandSchema(cliParams, ioStreamsSub, "scafctl/get")
		cmdSub.SetContext(ctx)
		cmdSub.SetArgs([]string{dir, "-e", "_.properties.environment", "--output-file", "exported.json"})
		require.NoError(t, cmdSub.Execute())

		infoAfter, err := os.Stat(writtenPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), infoAfter.Mode().Perm())

		subRaw, err := os.ReadFile(writtenPath)
		require.NoError(t, err)
		var subParsed map[string]any
		require.NoError(t, json.Unmarshal(subRaw, &subParsed))
		assert.Equal(t, "dev", subParsed["default"])
	})

	t.Run("bare invocation shows help in empty dir and auto-discovers in solution dir", func(t *testing.T) {
		t.Parallel()
		emptyDir := t.TempDir()
		emptyCtx := provider.WithWorkingDirectory(context.Background(), emptyDir)

		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()
		cmd := CommandSchema(cliParams, ioStreams, "scafctl/get")
		cmd.SetContext(emptyCtx)
		cmd.SetOut(out)
		cmd.SetArgs([]string{})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "Generate a JSON Schema")

		// Auto-discover when solution.yaml is present in working directory.
		solCtx := provider.WithWorkingDirectory(context.Background(), dir)
		ioStreams2, out2, _ := terminal.NewTestIOStreams()
		cmd2 := CommandSchema(cliParams, ioStreams2, "scafctl/get")
		cmd2.SetContext(solCtx)
		cmd2.SetArgs([]string{})
		require.NoError(t, cmd2.Execute())
		assert.Contains(t, out2.String(), "Service Template")

		// Non-bare invocation (-o json) in empty dir errors with FileNotFound.
		ioStreams3, _, _ := terminal.NewTestIOStreams()
		cmd3 := CommandSchema(cliParams, ioStreams3, "scafctl/get")
		cmd3.SetContext(emptyCtx)
		cmd3.SetArgs([]string{"-o", "json"})
		err := cmd3.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
	})

	t.Run("--action auto-discovers actions.yaml when no solution.yaml exists", func(t *testing.T) {
		t.Parallel()
		actDir := t.TempDir()
		actionsYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: repo-actions
  version: 1.0.0
spec:
  resolvers:
    targetEnv:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: targetEnv
              default: staging
  workflow:
    actions:
      lint:
        explicit: true
        description: Run lint checks
        provider: message
        inputs:
          message:
            expr: "_.targetEnv"
`
		require.NoError(t, os.WriteFile(filepath.Join(actDir, "actions.yaml"), []byte(actionsYAML), 0o600))

		actCtx := provider.WithWorkingDirectory(context.Background(), actDir)
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()
		cmd := CommandSchema(cliParams, ioStreams, "scafctl/get")
		cmd.SetContext(actCtx)
		cmd.SetArgs([]string{"--action", "lint", "-o", "json"})
		require.NoError(t, cmd.Execute())

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
		props := parsed["properties"].(map[string]any)
		assert.Contains(t, props, "targetEnv")
	})
}

func TestCommandSchema_ErrorPaths(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(testSolutionYAML), 0o600))

	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantSub  string
	}{
		{
			name:     "-f with catalog bare name rejected",
			args:     []string{"-f", "my-app"},
			wantCode: exitcode.InvalidInput,
			wantSub:  "scafctl get schema my-app",
		},
		{
			name:     "-f and positional arg rejected",
			args:     []string{"-f", solPath, "my-app"},
			wantCode: exitcode.InvalidInput,
			wantSub:  "cannot use both",
		},
		{
			name:     "positional directory with --catalog rejected",
			args:     []string{dir, "--catalog", "official"},
			wantCode: exitcode.InvalidInput,
			wantSub:  "--catalog cannot be used with local directory target",
		},
		{
			name:     "invalid -o format rejected",
			args:     []string{"-f", solPath, "-o", "xml"},
			wantCode: exitcode.GeneralError,
			wantSub:  "invalid output format",
		},
		{
			name:     "invalid CEL -e expression rejected",
			args:     []string{"-f", solPath, "-e", "_.nonexistent + 1"},
			wantCode: exitcode.GeneralError,
			wantSub:  "expression evaluation failed",
		},
		{
			name:     "unwritable --output-file returns GeneralError",
			args:     []string{"-f", solPath, "--output-file", filepath.Join(dir, "missing-subdir", "out.yaml")},
			wantCode: exitcode.GeneralError,
			wantSub:  "writing schema to",
		},
		{
			name:     "positional local file rejected",
			args:     []string{"./solution.yaml"},
			wantCode: exitcode.InvalidInput,
			wantSub:  "-f ./solution.yaml",
		},
		{
			name:     "--output-file with -i rejected",
			args:     []string{"-f", solPath, "--output-file", filepath.Join(dir, "x.json"), "-i"},
			wantCode: exitcode.InvalidInput,
			wantSub:  "cannot use --output-file with -i/--interactive",
		},
		{
			name:     "--output-file with -o quiet rejected",
			args:     []string{"-f", solPath, "--output-file", filepath.Join(dir, "x.json"), "-o", "quiet"},
			wantCode: exitcode.InvalidInput,
			wantSub:  "cannot use --output-file with -o quiet",
		},
		{
			name:     "missing override file returns FileNotFound",
			args:     []string{"-f", solPath, "--override-file", filepath.Join(dir, "missing.yaml")},
			wantCode: exitcode.FileNotFound,
			wantSub:  "override file",
		},
		{
			name:     "unknown action returns InvalidInput",
			args:     []string{"-f", solPath, "--action", "does-not-exist"},
			wantCode: exitcode.InvalidInput,
			wantSub:  "not found in workflow",
		},
		{
			name:     "interactive without TTY returns InvalidInput",
			args:     []string{"-f", solPath, "-i"},
			wantCode: exitcode.InvalidInput,
			wantSub:  "interactive mode requires a terminal",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cliParams := settings.NewCliParams()
			ioStreams, _, errOut := terminal.NewTestIOStreams()
			cmd := CommandSchema(cliParams, ioStreams, "scafctl/get")
			cmd.SetArgs(tc.args)

			err := cmd.Execute()
			require.Error(t, err)
			assert.Equal(t, tc.wantCode, exitcode.GetCode(err))
			assert.Contains(t, errOut.String()+err.Error(), tc.wantSub)
		})
	}
}

func BenchmarkCommandSchema(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandSchema(cliParams, ioStreams, "scafctl/get")
	}
}

func TestCommandSchema_ActionsDiscoveryAndParentWalk(t *testing.T) {
	rawRoot := t.TempDir()
	rootDir, err := filepath.EvalSymlinks(rawRoot)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
	subDir := filepath.Join(rootDir, "pkg", "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o750))

	const actionsOnlyYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: schema-tasks
  version: 1.0.0
spec:
  resolvers:
    taskParam:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: taskParam
  workflow:
    actions:
      verify:
        provider: message
        inputs:
          message:
            rslvr: taskParam
`
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "actions.yaml"), []byte(actionsOnlyYAML), 0o600))

	t.Chdir(subDir)
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true

	// Plain get schema from subDir walks up to ../../actions.yaml and prints Using notice.
	io1, out1, err1 := terminal.NewTestIOStreams()
	cmd1 := CommandSchema(cliParams, io1, "scafctl/get")
	cmd1.SetArgs([]string{"-o", "json"})
	require.NoError(t, cmd1.Execute())
	assert.Contains(t, out1.String(), "taskParam")
	assert.Contains(t, err1.String(), "Using ../../actions.yaml")

	// When solution.yaml also exists at rootDir, get schema --action from subDir still walks up to actions.yaml.
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "solution.yaml"), []byte(testSolutionYAML), 0o600))
	io2, out2, err2 := terminal.NewTestIOStreams()
	cmd2 := CommandSchema(cliParams, io2, "scafctl/get")
	cmd2.SetArgs([]string{"--action", "verify", "-o", "json"})
	require.NoError(t, cmd2.Execute())
	assert.Contains(t, out2.String(), "taskParam")
	assert.Empty(t, err2.String())

	// Positional directory target formats Using notice relative to caller CWD.
	nestedDir := filepath.Join(subDir, "nested")
	require.NoError(t, os.MkdirAll(nestedDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(nestedDir, "actions.yaml"), []byte(actionsOnlyYAML), 0o600))
	io3, out3, err3 := terminal.NewTestIOStreams()
	cmd3 := CommandSchema(cliParams, io3, "scafctl/get")
	cmd3.SetArgs([]string{"./nested", "-o", "json"})
	require.NoError(t, cmd3.Execute())
	assert.Contains(t, out3.String(), "taskParam")
	assert.Contains(t, err3.String(), "Using nested/actions.yaml")

	// Bare get schema with only an unrelated actions.yaml surfaces the skip error instead of help.
	foreignRoot, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(foreignRoot, ".git"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(foreignRoot, "actions.yaml"), []byte("apiVersion: example.io/v1\nkind: Custom\n"), 0o600))
	t.Chdir(foreignRoot)
	io4, _, err4 := terminal.NewTestIOStreams()
	cmd4 := CommandSchema(cliParams, io4, "scafctl/get")
	cmd4.SetArgs([]string{})
	execErr := cmd4.Execute()
	require.Error(t, execErr)
	assert.Contains(t, err4.String(), "skipped actions.yaml (not a scafctl file)")
}
