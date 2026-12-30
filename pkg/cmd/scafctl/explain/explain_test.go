// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package explain

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/schema"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandExplain(t *testing.T) {
	t.Run("creates schema-only explain command with no instance subcommands", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{
			Out:    outBuf,
			ErrOut: errBuf,
		}
		cliParams := &settings.Run{}

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")

		assert.Equal(t, "explain <kind>[.field.path]", cmd.Use)
		assert.Contains(t, cmd.Aliases, "exp")
		assert.NotEmpty(t, cmd.Short)
		assert.NotEmpty(t, cmd.Long)

		// explain is schema-of-a-kind only; instance views live under 'get'
		// (e.g. 'get solution').
		assert.Empty(t, cmd.Commands())
	})

	t.Run("explain with no args shows help instead of erroring", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{
			Out:    outBuf,
			ErrOut: errBuf,
		}
		cliParams := &settings.Run{}

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetErr(errBuf)
		cmd.SetArgs([]string{})

		err := cmd.Execute()
		require.NoError(t, err)
		// Help output includes the usage line and available kinds.
		assert.Contains(t, outBuf.String(), "explain <kind>")
	})

	t.Run("explain shows provider schema", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{
			Out:    outBuf,
			ErrOut: errBuf,
		}
		cliParams := &settings.Run{}

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetErr(errBuf)
		cmd.SetArgs([]string{"provider"})

		err := cmd.Execute()
		require.NoError(t, err)

		output := outBuf.String()
		assert.Contains(t, output, "Descriptor")
		assert.Contains(t, output, "provider")
		assert.Contains(t, output, "Fields")
	})

	t.Run("explain -o json emits structured kind schema", func(t *testing.T) {
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetErr(errBuf)
		cmd.SetArgs([]string{"action", "-o", "json"})

		require.NoError(t, cmd.Execute())

		var got map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, "action", got["kind"])
		assert.NotEmpty(t, got["fields"])
	})

	t.Run("explain action.retry -e emits bare scalar slice lines without borders", func(t *testing.T) {
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetErr(errBuf)
		cmd.SetArgs([]string{"action.retry", "-e", "_.fields.map(f, f.name)"})

		require.NoError(t, cmd.Execute())

		lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
		assert.NotEmpty(t, lines)
		assert.Contains(t, lines, "maxAttempts")
		assert.NotContains(t, outBuf.String(), "┌")
		assert.NotContains(t, outBuf.String(), "│")
	})

	t.Run("explain positional space-separated field path and -w filter", func(t *testing.T) {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetArgs([]string{"action", "retry", "-o", "json"})

		require.NoError(t, cmd.Execute())
		var got map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, "retry", got["name"])

		outBuf.Reset()
		cmd2 := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd2.SetOut(outBuf)
		cmd2.SetArgs([]string{"action", "-w", "_.name == 'provider'", "-o", "json"})
		require.NoError(t, cmd2.Execute())
		var filtered map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &filtered))
		fields, ok := filtered["fields"].([]any)
		require.True(t, ok)
		require.Len(t, fields, 1)
		assert.Equal(t, "provider", fields[0].(map[string]any)["name"])
	})

	t.Run("explain -o quiet suppresses stdout and custom BinaryName replaces scafctl", func(t *testing.T) {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"

		cmd := CommandExplain(cliParams, ioStreams, "mycli")
		assert.Contains(t, cmd.Long, "mycli explain")
		assert.NotContains(t, cmd.Long, "scafctl")

		cmd.SetOut(outBuf)
		cmd.SetArgs([]string{"action", "-o", "quiet"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, outBuf.String())
	})

	t.Run("auto mode where filter preserves nested fields and expression projection does not hide goName", func(t *testing.T) {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetArgs([]string{"action", "-w", "has(_.fields)"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "retry")

		outBuf.Reset()
		cmd2 := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd2.SetOut(outBuf)
		cmd2.SetArgs([]string{"action", "-e", `{"goName": "visible"}`})
		require.NoError(t, cmd2.Execute())
		assert.Contains(t, outBuf.String(), "goName")
		assert.Contains(t, outBuf.String(), "visible")
	})

	t.Run("global quiet suppresses default human card while preserving structured output", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.IsQuiet = true

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(&outBuf)
		cmd.SetArgs([]string{"action"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, outBuf.String(), "global --quiet must suppress default human explain card")

		cmdJSON := CommandExplain(cliParams, ioStreams, "scafctl")
		cmdJSON.SetOut(&outBuf)
		cmdJSON.SetArgs([]string{"action", "-o", "json"})
		require.NoError(t, cmdJSON.Execute())
		assert.Contains(t, outBuf.String(), `"Action"`, "explicit -o json must still render under --quiet")
	})

	t.Run("explain provider and solution instance redirect hints honor BinaryName", func(t *testing.T) {
		cases := []struct {
			name       string
			binaryName string
			cmdPrefix  []string
			args       []string
			wantHint   string
			wantNoHint bool
			quiet      bool
			wantNoScaf bool
		}{
			{
				name:       "default explain provider http",
				args:       []string{"provider", "http"},
				wantHint:   "To inspect a specific provider, run: scafctl get provider http",
				wantNoScaf: false,
			},
			{
				name:       "default explain solution foo",
				args:       []string{"solution", "foo"},
				wantHint:   "To inspect a specific solution, run: scafctl get solution foo",
				wantNoScaf: false,
			},
			{
				name:       "embedder mycli explain provider http",
				binaryName: "mycli",
				args:       []string{"provider", "http"},
				wantHint:   "To inspect a specific provider, run: mycli get provider http",
				wantNoScaf: true,
			},
			{
				name:       "embedder mycli explain solution my app quotes argument",
				binaryName: "mycli",
				args:       []string{"solution", "my app"},
				wantHint:   `To inspect a specific solution, run: mycli get solution "my app"`,
				wantNoScaf: true,
			},
			{
				name:       "mounted subcommand prefix",
				binaryName: "acme",
				cmdPrefix:  []string{"platform"},
				args:       []string{"provider", "http"},
				wantHint:   "To inspect a specific provider, run: acme platform get provider http",
				wantNoScaf: true,
			},
			{
				name:       "dotted second arg omits instance redirect hint",
				args:       []string{"provider", "schema.bad"},
				wantNoHint: true,
			},
			{
				name:       "dotted first arg omits instance redirect hint",
				args:       []string{"provider.http"},
				wantNoHint: true,
			},
			{
				name:       "three args omits instance redirect hint",
				args:       []string{"solution", "metadata", "bad"},
				wantNoHint: true,
			},
			{
				name:       "non-provider non-solution kind omits instance redirect hint",
				args:       []string{"action", "foo"},
				wantNoHint: true,
			},
			{
				name:       "quiet mode suppresses subline redirect hint",
				args:       []string{"provider", "http"},
				quiet:      true,
				wantNoHint: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
				cliParams := settings.NewCliParams()
				if tc.binaryName != "" {
					cliParams.BinaryName = tc.binaryName
				}
				cliParams.CommandPrefix = tc.cmdPrefix
				cliParams.IsQuiet = tc.quiet

				cmd := CommandExplain(cliParams, ioStreams, tc.binaryName)
				cmd.SetOut(outBuf)
				cmd.SetErr(errBuf)
				cmd.SetArgs(tc.args)

				err := cmd.Execute()
				require.Error(t, err)
				assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
				assert.Empty(t, outBuf.String())
				if tc.wantNoHint {
					assert.NotContains(t, errBuf.String(), "To inspect a specific")
				} else {
					assert.Contains(t, errBuf.String(), tc.wantHint)
				}
				if tc.wantNoScaf {
					assert.NotContains(t, errBuf.String(), settings.CliBinaryName)
				}
			})
		}
	})
}

func TestExplainDisplaySchema_ResizeSnapshots(t *testing.T) {
	// Not parallelized: kvx snapshot rendering mutates package-level expression provider state.

	kindDef, err := schema.GetKind("action")
	require.NoError(t, err)
	data := formatExplainCardData(kindDef.TypeInfo.ToMap(kindDef.Name, defaultStructuredDepth))

	for _, width := range []int{60, 80, 120} {
		snap, err := kvx.Snapshot(data,
			kvx.WithNoColor(true),
			kvx.WithDimensions(width, 26),
			kvx.WithDisplaySchemaJSON(explainSchemaJSON),
		)
		require.NoError(t, err)
		assert.Contains(t, snap, "Action")
		assert.Contains(t, snap, "Fields")
		for _, ln := range strings.Split(strings.TrimRight(snap, "\n"), "\n") {
			assert.LessOrEqual(t, lipgloss.Width(ln), width, "explain snapshot line exceeds width %d: %q", width, ln)
		}
	}
}

func findFieldByName(t *testing.T, node map[string]any, name string) map[string]any {
	t.Helper()
	fields, ok := node["fields"].([]any)
	require.True(t, ok, "expected fields slice on %v", node["name"])
	for _, raw := range fields {
		fm, ok := raw.(map[string]any)
		if ok && fm["name"] == name {
			return fm
		}
	}
	t.Fatalf("field %q not found on %v", name, node["name"])
	return nil
}

func TestPrepareExplainRender_InteractiveAndFormatModes(t *testing.T) {
	t.Parallel()

	solKind, err := schema.GetKind("solution")
	require.NoError(t, err)
	actKind, err := schema.GetKind("action")
	require.NoError(t, err)

	newOpts := func(output string, interactive, recursive bool, expr string) *SchemaOptions {
		ioStreams, _, _ := terminal.NewTestIOStreams()
		return &SchemaOptions{
			IOStreams: ioStreams,
			CliParams: settings.NewCliParams(),
			KvxOutputFlags: flags.KvxOutputFlags{
				Output:      output,
				Interactive: interactive,
				Expression:  expr,
			},
			Recursive: recursive,
		}
	}

	t.Run("plain -i loads full recursive depth and keeps drillable card schema", func(t *testing.T) {
		t.Parallel()
		opts := newOpts("auto", true, false, "")
		kvxOpts, data, err := opts.prepareExplainRender(context.Background(), solKind, nil)
		require.NoError(t, err)
		assert.Equal(t, explainSchemaJSON, kvxOpts.DisplaySchemaJSON)

		specField := findFieldByName(t, data, "spec")
		assert.NotContains(t, specField, "required", "optional child field should omit false required flag")
		assert.NotContains(t, specField, "deprecated", "non-deprecated child field should omit false deprecated flag")

		workflowField := findFieldByName(t, specField, "workflow")
		actionsField := findFieldByName(t, workflowField, "actions")
		retryField := findFieldByName(t, actionsField, "retry")
		assert.NotEmpty(t, retryField["fields"], "plain -i must load full nested fields through spec -> workflow -> actions -> retry")

		// Verify required child field preserves bool required for layout:schema AND sets requiredLabel for drilled-in inline header.
		metaField := findFieldByName(t, data, "metadata")
		if req, ok := metaField["required"].(bool); ok && req {
			assert.Equal(t, "required", metaField["requiredLabel"])
		}

		// Verify deprecated child field on action preserves bool deprecated, sets deprecatedLabel, and folds replacement hint.
		_, actData, err := opts.prepareExplainRender(context.Background(), actKind, nil)
		require.NoError(t, err)
		onErrorField := findFieldByName(t, actData, "onError")
		assert.Equal(t, true, onErrorField["deprecated"])
		assert.Equal(t, "DEPRECATED", onErrorField["deprecatedLabel"])
		assert.Contains(t, onErrorField["description"], "(use continueOnError)")
	})

	t.Run("-i -o tree and -i -o table bypass card schema and formatting while keeping full recursive depth", func(t *testing.T) {
		t.Parallel()
		for _, format := range []string{"tree", "table"} {
			t.Run(format, func(t *testing.T) {
				t.Parallel()
				opts := newOpts(format, true, false, "")
				kvxOpts, data, err := opts.prepareExplainRender(context.Background(), solKind, nil)
				require.NoError(t, err)
				assert.Empty(t, kvxOpts.DisplaySchemaJSON)

				specField := findFieldByName(t, data, "spec")
				assert.Contains(t, specField, "required", "raw unformatted data preserves boolean required field")
				assert.NotContains(t, specField, "requiredLabel")

				workflowField := findFieldByName(t, specField, "workflow")
				actionsField := findFieldByName(t, workflowField, "actions")
				retryField := findFieldByName(t, actionsField, "retry")
				assert.NotEmpty(t, retryField["fields"])
			})
		}
	})

	t.Run("-i -o card keeps card schema and full recursive depth", func(t *testing.T) {
		t.Parallel()
		opts := newOpts("card", true, false, "")
		kvxOpts, data, err := opts.prepareExplainRender(context.Background(), solKind, nil)
		require.NoError(t, err)
		assert.Equal(t, explainSchemaJSON, kvxOpts.DisplaySchemaJSON)

		specField := findFieldByName(t, data, "spec")
		workflowField := findFieldByName(t, specField, "workflow")
		assert.NotEmpty(t, workflowField["fields"])
	})

	t.Run("-i with -e bypasses card schema and formatting while keeping full recursive depth", func(t *testing.T) {
		t.Parallel()
		opts := newOpts("auto", true, false, "_.fields")
		kvxOpts, data, err := opts.prepareExplainRender(context.Background(), solKind, nil)
		require.NoError(t, err)
		assert.Empty(t, kvxOpts.DisplaySchemaJSON)

		specField := findFieldByName(t, data, "spec")
		workflowField := findFieldByName(t, specField, "workflow")
		assert.NotEmpty(t, workflowField["fields"])
		assert.Contains(t, specField, "required")
	})

	t.Run("non-interactive default stays depth-1 card and -R expands recursively", func(t *testing.T) {
		t.Parallel()
		optsDefault := newOpts("auto", false, false, "")
		kvxOpts, data, err := optsDefault.prepareExplainRender(context.Background(), solKind, nil)
		require.NoError(t, err)
		assert.Equal(t, explainSchemaJSON, kvxOpts.DisplaySchemaJSON)
		specDefault := findFieldByName(t, data, "spec")
		assert.NotContains(t, specDefault, "fields", "non-interactive default card must remain depth 1")

		optsRec := newOpts("auto", false, true, "")
		kvxOptsRec, dataRec, err := optsRec.prepareExplainRender(context.Background(), solKind, nil)
		require.NoError(t, err)
		assert.Equal(t, explainSchemaJSON, kvxOptsRec.DisplaySchemaJSON)
		specRec := findFieldByName(t, dataRec, "spec")
		workflowRec := findFieldByName(t, specRec, "workflow")
		assert.NotEmpty(t, workflowRec["fields"], "non-interactive -R must expand nested fields")
	})

	t.Run("non-interactive -o json bypasses card schema and uses default structured depth", func(t *testing.T) {
		t.Parallel()
		opts := newOpts("json", false, false, "")
		kvxOpts, data, err := opts.prepareExplainRender(context.Background(), solKind, nil)
		require.NoError(t, err)
		assert.Empty(t, kvxOpts.DisplaySchemaJSON)
		specField := findFieldByName(t, data, "spec")
		assert.Contains(t, specField, "fields", "default structured depth includes immediate nested fields")
		assert.Contains(t, specField, "required")
	})

	t.Run("interactive non-TTY fails with ErrNonInteractive", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetErr(errBuf)
		cmd.SetArgs([]string{"solution", "-i"})

		err := cmd.Execute()
		require.Error(t, err)
		require.ErrorIs(t, err, kvx.ErrNonInteractive)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
	})
}

func TestExplainDisplaySchema_InteractiveDrilldownSnapshot(t *testing.T) {
	// Not parallelized: kvx snapshot rendering mutates package-level expression provider state.

	solKind, err := schema.GetKind("solution")
	require.NoError(t, err)

	ioStreams, _, _ := terminal.NewTestIOStreams()
	opts := &SchemaOptions{
		IOStreams: ioStreams,
		CliParams: settings.NewCliParams(),
		KvxOutputFlags: flags.KvxOutputFlags{
			Output:      "auto",
			Interactive: true,
		},
	}
	kvxOpts, data, err := opts.prepareExplainRender(context.Background(), solKind, nil)
	require.NoError(t, err)
	require.Equal(t, explainSchemaJSON, kvxOpts.DisplaySchemaJSON)

	// Exercise kvx v0.20.0 native target selection and recursive card drill-down
	// from the root Solution card: filter to "spec", press Enter to drill in,
	// then verify clean child card rendering and Esc pop back to root.
	drilledSnap, err := kvx.Snapshot(data,
		kvx.WithNoColor(true),
		kvx.WithDimensions(100, 28),
		kvx.WithDisplaySchemaJSON(kvxOpts.DisplaySchemaJSON),
		kvx.WithStartKeys([]string{"fspec<Enter><Enter>"}),
	)
	require.NoError(t, err)
	assert.Contains(t, drilledSnap, "spec")
	assert.Contains(t, drilledSnap, "struct · Spec")
	assert.Contains(t, drilledSnap, "resolvers")
	assert.NotContains(t, drilledSnap, "false · false")

	backSnap, err := kvx.Snapshot(data,
		kvx.WithNoColor(true),
		kvx.WithDimensions(100, 28),
		kvx.WithDisplaySchemaJSON(kvxOpts.DisplaySchemaJSON),
		kvx.WithStartKeys([]string{"fspec<Enter><Enter><Esc>"}),
	)
	require.NoError(t, err)
	assert.Contains(t, backSnap, "Solution")

	// Render nested workflow and deprecated onError child cards directly as well.
	specField := findFieldByName(t, data, "spec")
	workflowField := findFieldByName(t, specField, "workflow")
	workflowSnap, err := kvx.Snapshot(workflowField,
		kvx.WithNoColor(true),
		kvx.WithDimensions(100, 28),
		kvx.WithDisplaySchemaJSON(explainSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, workflowSnap, "workflow")
	assert.Contains(t, workflowSnap, "actions")
	assert.NotContains(t, workflowSnap, "false · false")

	actKind, err := schema.GetKind("action")
	require.NoError(t, err)
	_, actData, err := opts.prepareExplainRender(context.Background(), actKind, nil)
	require.NoError(t, err)
	onErrorField := findFieldByName(t, actData, "onError")
	onErrorSnap, err := kvx.Snapshot(onErrorField,
		kvx.WithNoColor(true),
		kvx.WithDimensions(100, 24),
		kvx.WithDisplaySchemaJSON(explainSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, onErrorSnap, "DEPRECATED")
	assert.Contains(t, onErrorSnap, "continueOnError")
}
