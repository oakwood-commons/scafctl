// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"encoding/json"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateRulesSchemas_ValidAndParse(t *testing.T) {
	t.Parallel()

	assert.True(t, json.Valid(validateRulesSchemaJSON))
	hintsR, dsR, errR := tui.ParseSchemaWithDisplay(validateRulesSchemaJSON)
	require.NoError(t, errR)
	assert.NotNil(t, hintsR)
	require.NotNil(t, dsR)
	require.NotNil(t, dsR.List)
	assert.Equal(t, tui.SplitPreviewAuto, dsR.List.SplitPreview)
	assert.Equal(t, "status", hintsR["severity"].Format)
	require.NotNil(t, dsR.Detail)
	assert.Equal(t, tui.DisplayLayoutCode, dsR.Detail.Sections[len(dsR.Detail.Sections)-1].Layout)

	assert.True(t, json.Valid(validateExplainSchemaJSON))
	hintsE, dsE, errE := tui.ParseSchemaWithDisplay(validateExplainSchemaJSON)
	require.NoError(t, errE)
	assert.NotNil(t, hintsE)
	require.NotNil(t, dsE)
	assert.Equal(t, "status", hintsE["severity"].Format)
	require.NotNil(t, dsE.Detail)
	assert.Equal(t, tui.DisplayLayoutCode, dsE.Detail.Sections[len(dsE.Detail.Sections)-1].Layout)
}

func TestCommandValidateRules_ZeroAndOneArg(t *testing.T) {
	t.Parallel()

	t.Run("metadata, aliases, and embedder help", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		ioStreams, _, _ := terminal.NewTestIOStreams()

		cmd := CommandValidateRules(cliParams, ioStreams, "mycli/validate")
		assert.Equal(t, "rules [rule-name]", cmd.Use)
		assert.Equal(t, []string{"rule", "r"}, cmd.Aliases)
		assert.Contains(t, cmd.Long, "mycli validate rules")
		assert.NotContains(t, cmd.Long, "scafctl validate")
		assert.NotNil(t, cmd.Flags().Lookup("severity"))
		assert.NotNil(t, cmd.Flags().Lookup("category"))
		assert.NotNil(t, cmd.ValidArgsFunction)
	})

	t.Run("0 args lists rules and filters by severity/category", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()

		cmd := CommandValidateRules(cliParams, ioStreams, "scafctl/validate")
		cmd.SetArgs([]string{"--severity", "error", "-o", "json"})
		require.NoError(t, cmd.Execute())

		var rules []pkglint.RuleMeta
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &rules))
		assert.NotEmpty(t, rules)
		for _, r := range rules {
			assert.Equal(t, "error", r.Severity)
		}
	})

	t.Run("0 args empty filter emits empty JSON array or stderr notice", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()

		ioJSON, outJSON, _ := terminal.NewTestIOStreams()
		cmdJSON := CommandValidateRules(cliParams, ioJSON, "scafctl/validate")
		cmdJSON.SetArgs([]string{"--severity", "nonexistent", "-o", "json"})
		require.NoError(t, cmdJSON.Execute())
		var empty []pkglint.RuleMeta
		require.NoError(t, json.Unmarshal(outJSON.Bytes(), &empty))
		assert.Empty(t, empty)

		ioHuman, outHuman, errHuman := terminal.NewTestIOStreams()
		cmdHuman := CommandValidateRules(cliParams, ioHuman, "scafctl/validate")
		cmdHuman.SetArgs([]string{"--severity", "nonexistent"})
		require.NoError(t, cmdHuman.Execute())
		assert.Empty(t, outHuman.String())
		assert.Contains(t, errHuman.String(), "No rules match")
	})

	t.Run("1 arg explains rule detail and works via singular alias", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()

		parent := CommandValidate(cliParams, ioStreams, "scafctl")
		parent.SetArgs([]string{"rule", "hyphenated-name", "-o", "json"})
		require.NoError(t, parent.Execute())

		var rule pkglint.RuleMeta
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &rule))
		assert.Equal(t, "hyphenated-name", rule.Rule)
		assert.True(t, rule.Fixable)
	})

	t.Run("1 arg unknown rule returns InvalidInput with embedder hint", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		ioStreams, _, errBuf := terminal.NewTestIOStreams()

		cmd := CommandValidateRules(cliParams, ioStreams, "mycli/validate")
		cmd.SetArgs([]string{"does-not-exist"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "mycli validate rules")
		assert.Contains(t, errBuf.String(), "does-not-exist")
	})

	t.Run("non-interactive detail uses DisplaySchemaJSON for x-kvx-detail card rendering", func(t *testing.T) {
		t.Parallel()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		opts := &RulesOptions{
			BinaryName:     "scafctl",
			IOStreams:      ioStreams,
			CliParams:      testCliParams(),
			KvxOutputFlags: flags.KvxOutputFlags{Output: "auto"},
		}
		outputOpts := opts.NonInteractiveDetailOutputOptions(testContext(ioStreams))
		assert.Equal(t, validateExplainSchemaJSON, outputOpts.DisplaySchemaJSON)
		assert.Empty(t, outputOpts.SchemaJSON)

		// Render a real rule with prose why/fix fields and verify full unwrapped card sections.
		outIO, outBuf, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		cmd := CommandValidateRules(params, outIO, "scafctl/validate")
		cmd.SetArgs([]string{"missing-description"})
		require.NoError(t, cmd.Execute())
		got := outBuf.String()
		assert.Contains(t, got, "missing-description")
		assert.Contains(t, got, "Description")
		assert.Contains(t, got, "Why")
		assert.Contains(t, got, "How to Fix")
		assert.NotContains(t, got, "KEY")
	})

	t.Run("where filter on fixable works in table output", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()

		cmd := CommandValidateRules(cliParams, ioStreams, "scafctl/validate")
		cmd.SetArgs([]string{"-w", "_.fixable == true"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "hyphenated-name")
		assert.NotContains(t, outBuf.String(), "empty-solution")
	})
}

func BenchmarkCommandValidateRules(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandValidateRules(cliParams, ioStreams, "scafctl/validate")
	}
}
