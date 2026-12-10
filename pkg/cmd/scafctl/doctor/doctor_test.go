// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	doctorcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/doctor"
	"github.com/oakwood-commons/scafctl/pkg/doctor"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/oakwood-commons/scafctl/pkg/update"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandDoctor_HumanJSONStrictAndExitCodes(t *testing.T) {
	t.Parallel()

	stubChecks := []doctor.CheckResult{
		{
			Status:   doctor.StatusPass,
			Category: doctor.CategoryConfig,
			Check:    "config file",
			Message:  "valid configuration loaded",
		},
		{
			Status:   doctor.StatusInfo,
			Category: doctor.CategoryAuth,
			Check:    "not logged in",
			Message:  "entra, github (run 'scafctl auth login <handler>' when needed)",
		},
		{
			Status:      doctor.StatusWarn,
			Category:    doctor.CategoryMCP,
			Check:       "vscode (project)",
			Message:     ".vscode/mcp.json points to outdated binary",
			Remediation: "scafctl mcp init --target vscode --scope project",
		},
	}

	t.Run("default human view prints unboxed grouped checklist with inline remediation and exits 0 on warnings", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: cliParams,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return stubChecks, nil
			},
		}

		err := opts.Run(context.Background())
		require.NoError(t, err)

		out := stdout.String()
		assert.Empty(t, stderr.String(), "default human checklist should write report solely to stdout")
		assert.Contains(t, out, "config\n")
		assert.Contains(t, out, "  ✓ config file")
		assert.Contains(t, out, "valid configuration loaded")
		assert.Contains(t, out, "auth\n")
		assert.Contains(t, out, "  · not logged in")
		assert.Contains(t, out, "mcp\n")
		assert.Contains(t, out, "  ! vscode (project)")
		assert.Contains(t, out, ".vscode/mcp.json points to outdated binary")
		assert.Contains(t, out, "-> scafctl mcp init --target vscode --scope project")
		assert.NotContains(t, out, "│", "default checklist must not emit table borders")
		assert.NotContains(t, out, "Remediation:\n", "default checklist prints inline remediation without a duplicate footer block")
		assert.NotContains(t, out, "[pass]")
		assert.NotContains(t, out, "[warn]")
		assert.NotContains(t, out, "💡")
		assert.NotContains(t, out, " i ")
		assert.Contains(t, out, "1 warning(s), 1 passed, 1 info")
	})

	t.Run("explicit -o table keeps bordered kvx table with untruncated Remediation footer", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: cliParams,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return stubChecks, nil
			},
		}
		opts.Output = "table"
		opts.FormatExplicit = true

		err := opts.Run(context.Background())
		require.NoError(t, err)

		combined := stdout.String() + stderr.String()
		assert.Contains(t, combined, "-- config")
		assert.Contains(t, combined, "-- mcp")
		assert.Contains(t, combined, "Remediation:")
		assert.Contains(t, combined, "  mcp / vscode (project) (warn)")
		assert.Contains(t, combined, "     .vscode/mcp.json points to outdated binary")
		assert.Contains(t, combined, "     -> scafctl mcp init --target vscode --scope project")
		assert.NotContains(t, combined, "[pass]")
		assert.NotContains(t, combined, "[warn]")
	})

	t.Run("--strict exits 0 when only pass and info checks exist", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: params,
			Strict:    true,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return stubChecks[:2], nil
			},
		}

		require.NoError(t, opts.Run(context.Background()))
		assert.Contains(t, stdout.String(), "  ✓ config file")
		assert.Contains(t, stdout.String(), "  · not logged in")
		assert.NotContains(t, stdout.String(), "\x1b[", "--no-color must emit zero ANSI escapes")
		assert.Contains(t, stdout.String(), "1 passed, 1 info (0 warnings, 0 failures)")
	})

	t.Run("--strict exits ValidationFailed on warnings", func(t *testing.T) {
		t.Parallel()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: settings.NewCliParams(),
			Strict:    true,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return stubChecks, nil
			},
		}

		err := opts.Run(context.Background())
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
	})

	t.Run("failure check exits ValidationFailed even with -o json", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: settings.NewCliParams(),
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return []doctor.CheckResult{{
					Status:      doctor.StatusFail,
					Category:    doctor.CategoryConfig,
					Check:       "config file",
					Message:     "syntax error",
					Remediation: "scafctl config validate",
				}}, nil
			},
		}
		opts.Output = "json"
		opts.FormatExplicit = true

		err := opts.Run(context.Background())
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))

		var decoded []doctor.CheckResult
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &decoded))
		require.Len(t, decoded, 1)
		assert.Equal(t, doctor.StatusFail, decoded[0].Status)
		assert.Equal(t, "scafctl config validate", decoded[0].Remediation)
	})

	t.Run("unexpected positional argument hints --category and exits InvalidInput", func(t *testing.T) {
		t.Parallel()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := doctorcmd.CommandDoctor(settings.NewCliParams(), ioStreams, "scafctl")
		cmd.SetArgs([]string{"mcp"})

		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "--category mcp")
	})

	t.Run("unknown or empty --category exits InvalidInput", func(t *testing.T) {
		t.Parallel()
		for _, badVal := range []string{"nonexistent", "", "   "} {
			ioStreams, _, _ := terminal.NewTestIOStreams()
			cmd := doctorcmd.CommandDoctor(settings.NewCliParams(), ioStreams, "scafctl")
			cmd.SetArgs([]string{"--category", badVal})

			err := cmd.Execute()
			require.Error(t, err, "expected error for --category %q", badVal)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		}
	})
}

func TestDoctorDisplaySchemaAndSnapshot(t *testing.T) {
	// Not parallelized: kvx snapshot rendering mutates package-level expression provider state.

	schemaBytes, err := os.ReadFile("doctor_schema.json")
	require.NoError(t, err)

	hints, ds, err := tui.ParseSchemaWithDisplay(schemaBytes)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.List)
	assert.Equal(t, "check", ds.List.TitleField)
	assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)
	assert.Equal(t, "status", hints["status"].Format)

	rows := []doctor.CheckResult{
		{
			Status:      doctor.StatusPass,
			Category:    doctor.CategoryConfig,
			Check:       "config file",
			Message:     "valid configuration loaded",
			Remediation: "",
		},
		{
			Status:      doctor.StatusWarn,
			Category:    doctor.CategoryMCP,
			Check:       "vscode (project)",
			Message:     ".vscode/mcp.json points to missing binary /opt/old/scafctl",
			Remediation: "scafctl mcp init --target vscode --scope project",
		},
	}

	rootObj, err := core.LoadObject(rows)
	require.NoError(t, err)

	for _, width := range []int{60, 80, 120} {
		snapshot, snapErr := kvx.Snapshot(rows,
			kvx.WithAppName("scafctl doctor"),
			kvx.WithDimensions(width, 28),
			kvx.WithNoColor(true),
			kvx.WithDisplaySchemaJSON(schemaBytes),
			kvx.WithSummaryFooter("Doctor complete: 1 warning(s), 1 passed (0 failures)."),
		)
		require.NoError(t, snapErr)
		assert.Contains(t, snapshot, "config file")
		assert.Contains(t, snapshot, "vscode (project)")
		if width >= 110 {
			assert.Contains(t, snapshot, "Details")
		} else {
			assert.NotContains(t, snapshot, "Details")
		}
		for _, ln := range strings.Split(strings.TrimRight(snapshot, "\n"), "\n") {
			assert.LessOrEqual(t, lipgloss.Width(ln), width, "doctor snapshot line exceeds width %d: %q", width, ln)
		}
	}

	tableOut := tui.RenderTable(rootObj, tui.TableOptions{
		AppName:     "scafctl doctor",
		Width:       100,
		NoColor:     true,
		ColumnOrder: []string{"status", "category", "check", "message", "remediation"},
		ColumnHints: map[string]tui.ColumnHint{
			"status":      {DisplayName: "Status", MaxWidth: 6, Priority: 10},
			"category":    {DisplayName: "Category", MaxWidth: 9, Priority: 9},
			"check":       {DisplayName: "Check", MaxWidth: 20, Priority: 8},
			"message":     {DisplayName: "Message", MaxWidth: 26, Priority: 7, Flex: true},
			"remediation": {DisplayName: "Remediation", MaxWidth: 22, Priority: 6},
		},
	})
	assert.Contains(t, tableOut, "Status")
	assert.Contains(t, tableOut, "Remediation")
}

func TestRootOptions_EmbedderDoctorChecksAndBinaryName(t *testing.T) {
	cfgDir := t.TempDir()
	dataDir := t.TempDir()
	cacheDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	t.Setenv("XDG_DATA_HOME", dataDir)
	t.Setenv("XDG_CACHE_HOME", cacheDir)

	cfgPath := filepath.Join(cfgDir, "mycli", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o700))
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, stdout, _ := terminal.NewTestIOStreams()
	rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
		BinaryName:  "mycli",
		ConfigPath:  cfgPath,
		IOStreams:   ioStreams,
		SecretStore: secrets.NewMockStore(),
		DoctorChecks: []doctor.Check{
			{
				Name:     "acme-gateway",
				Category: "platform",
				Run: func(_ context.Context, opts doctor.RunOptions) []doctor.CheckResult {
					return []doctor.CheckResult{{
						Status:      doctor.StatusWarn,
						Message:     "gateway token missing",
						Remediation: opts.BinaryName + " auth login gateway",
					}}
				},
			},
		},
	})
	defer cleanup()

	doctorSubCmd, _, findErr := rootCmd.Find([]string{"doctor"})
	require.NoError(t, findErr)
	assert.Empty(t, doctorSubCmd.GroupID, "doctor must be a Lane 3 ungrouped command next to version, update, and options")
	assert.Contains(t, doctorSubCmd.Aliases, "diagnose")

	rootCmd.SetArgs([]string{"diagnose", "--offline", "--category", "cli,platform", "-o", "json"})
	require.NoError(t, rootCmd.Execute())

	var multiResults []doctor.CheckResult
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &multiResults))
	var sawCLI, sawPlatform bool
	for _, r := range multiResults {
		if r.Category == doctor.CategoryCLI {
			sawCLI = true
		}
		if r.Category == "platform" {
			sawPlatform = true
		}
	}
	assert.True(t, sawCLI)
	assert.True(t, sawPlatform)
	stdout.Reset()

	rootCmd.SetArgs([]string{"doctor", "--offline", "--category", "cli", "--category", "platform", "-o", "json"})
	require.NoError(t, rootCmd.Execute())
	var repeatedResults []doctor.CheckResult
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &repeatedResults))
	assert.Len(t, repeatedResults, len(multiResults))
	stdout.Reset()

	rootCmd.SetArgs([]string{"doctor", "--offline", "--category", "platform", "-o", "json"})
	require.NoError(t, rootCmd.Execute())

	var results []doctor.CheckResult
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &results))
	require.Len(t, results, 1)
	assert.Equal(t, doctor.StatusWarn, results[0].Status)
	assert.Equal(t, "platform", results[0].Category)
	assert.Equal(t, "acme-gateway", results[0].Check)
	assert.Equal(t, "mycli auth login gateway", results[0].Remediation)

	// Cached-auth startup discovery must not create local catalog or cache directories.
	_, catStatErr := os.Stat(filepath.Join(dataDir, "mycli", "catalog"))
	assert.True(t, os.IsNotExist(catStatErr), "doctor startup must not create XDG_DATA_HOME/mycli/catalog")
	_, cacheStatErr := os.Stat(filepath.Join(cacheDir, "mycli"))
	assert.True(t, os.IsNotExist(cacheStatErr), "doctor startup must not create XDG_CACHE_HOME/mycli")

	// Nil ctx and nil IOStreams safety on (*Options).Run
	nilOpts := &doctorcmd.Options{
		DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
			return []doctor.CheckResult{{Status: doctor.StatusPass, Category: doctor.CategoryCLI, Check: "ok", Message: "ok"}}, nil
		},
	}
	nilOpts.FormatExplicit = true
	require.NoError(t, nilOpts.Run(nil)) //nolint:staticcheck // intentionally testing nil context guard
}

func TestDoctor_WhereFiltersSummaryAndTreeSkipsRemediationProse(t *testing.T) {
	t.Parallel()

	sampleResults := []doctor.CheckResult{
		{Status: doctor.StatusPass, Category: doctor.CategoryCLI, Check: "version", Message: "1.0.0"},
		{Status: doctor.StatusWarn, Category: doctor.CategoryMCP, Check: "vscode", Message: "stale binary", Remediation: "scafctl mcp init --target vscode"},
	}

	t.Run("where filter updates displayed summary footer", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: cliParams,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return sampleResults, nil
			},
		}
		opts.Where = `_.category == "cli"`
		require.NoError(t, opts.Run(ctx))
		rendered := stdout.String()
		assert.Contains(t, rendered, "all 1 check(s) passed")
		assert.NotContains(t, rendered, "vscode")
	})

	t.Run("tree format does not append human remediation prose", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: cliParams,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return sampleResults, nil
			},
		}
		opts.Output = "tree"
		opts.FormatExplicit = true
		require.NoError(t, opts.Run(ctx))
		assert.NotContains(t, stdout.String(), "Remediation:\n")
	})

	t.Run("expression projection preserves remediation column and strict warnings write stderr diagnostic", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: cliParams,
			Strict:    true,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return sampleResults, nil
			},
		}
		opts.Expression = `_.map(r, {"remediation": r.remediation})`
		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
		assert.Contains(t, stdout.String(), "scafctl mcp init --target vscode")
		assert.Contains(t, stderr.String(), "reported warnings (--strict)")
	})

	t.Run("global quiet suppresses default human output while retaining strict error and structured output", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := &settings.Run{BinaryName: "scafctl", NoColor: true, IsQuiet: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: cliParams,
			Strict:    true,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return sampleResults, nil
			},
		}
		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Empty(t, stdout.String(), "global --quiet must suppress default human doctor table")
		assert.Contains(t, stderr.String(), "reported warnings (--strict)")

		stdout.Reset()
		stderr.Reset()
		opts.Strict = false
		opts.Output = "json"
		opts.FormatExplicit = true
		require.NoError(t, opts.Run(ctx))
		assert.Contains(t, stdout.String(), `"version"`, "explicit structured output must still render under --quiet")
	})
}

func TestDoctor_ProblemsFlagAndUpgradedRemediation(t *testing.T) {
	t.Parallel()

	mixedResults := []doctor.CheckResult{
		{Status: doctor.StatusPass, Category: doctor.CategoryCLI, Check: "cli binary", Message: "scafctl 1.0.0 at /usr/local/bin/scafctl"},
		{Status: doctor.StatusInfo, Category: doctor.CategoryAuth, Check: "not logged in", Message: "github"},
		{Status: doctor.StatusWarn, Category: doctor.CategoryMCP, Check: "vscode (project)", Message: "stale binary path /opt/very/long/path/to/scafctl", Remediation: "scafctl mcp init --target vscode --scope project"},
		{Status: doctor.StatusFail, Category: doctor.CategoryConfig, Check: "config file", Message: "unparseable YAML without remediation command"},
	}

	t.Run("--problems shows only warn and fail rows inline in default checklist and preserves full untruncated messages", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: params,
			Problems:  true,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return mixedResults, nil
			},
		}

		err := opts.Run(context.Background())
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))

		out := stdout.String()
		assert.NotContains(t, out, "cli binary")
		assert.NotContains(t, out, "not logged in")
		assert.Contains(t, out, "mcp\n")
		assert.Contains(t, out, "  ! vscode (project)  stale binary path /opt/very/long/path/to/scafctl")
		assert.Contains(t, out, "                      -> scafctl mcp init --target vscode --scope project")
		assert.Contains(t, out, "config\n")
		assert.Contains(t, out, "  ✗ config file       unparseable YAML without remediation command")
		assert.NotContains(t, out, "Remediation:\n")
		assert.NotContains(t, out, "│")
		assert.NotContains(t, out, "[warn]")
		assert.NotContains(t, out, "[fail]")
		assert.Contains(t, stderr.String(), "1 diagnostic check(s) failed")
	})

	t.Run("--problems with -o table renders Remediation block for warn and fail rows including empty Remediation", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: params,
			Problems:  true,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return mixedResults, nil
			},
		}
		opts.Output = "table"
		opts.FormatExplicit = true

		err := opts.Run(context.Background())
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))

		out := stdout.String()
		assert.Contains(t, out, "Remediation:")
		assert.Contains(t, out, "  mcp / vscode (project) (warn)")
		assert.Contains(t, out, "     stale binary path /opt/very/long/path/to/scafctl")
		assert.Contains(t, out, "     -> scafctl mcp init --target vscode --scope project")
		assert.Contains(t, out, "  config / config file (fail)")
		assert.Contains(t, out, "     unparseable YAML without remediation command")
		assert.NotContains(t, out, "[warn]")
		assert.NotContains(t, out, "[fail]")
		assert.Contains(t, stderr.String(), "1 diagnostic check(s) failed")
	})

	t.Run("--problems composes before --where and preserves full summary exit code", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: params,
			Problems:  true,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return mixedResults, nil
			},
		}
		opts.Where = `_.category == "mcp"`
		opts.Output = "json"
		opts.FormatExplicit = true

		err := opts.Run(context.Background())
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))

		var decoded []doctor.CheckResult
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &decoded))
		require.Len(t, decoded, 1)
		assert.Equal(t, "vscode (project)", decoded[0].Check)
	})

	t.Run("--problems with zero problems renders Successf in human mode and [] in structured output", func(t *testing.T) {
		t.Parallel()
		healthy := mixedResults[:2]

		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: params,
			Problems:  true,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return healthy, nil
			},
		}
		require.NoError(t, opts.Run(context.Background()))
		assert.Contains(t, stdout.String(), "No problems found (1 passed, 1 info).")

		jsonStreams, jsonOut, _ := terminal.NewTestIOStreams()
		jsonOpts := &doctorcmd.Options{
			IOStreams: jsonStreams,
			CliParams: params,
			Problems:  true,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return healthy, nil
			},
		}
		jsonOpts.Output = "json"
		jsonOpts.FormatExplicit = true
		require.NoError(t, jsonOpts.Run(context.Background()))
		assert.JSONEq(t, "[]", jsonOut.String())
	})

	t.Run("CommandDoctor functional options wire CustomChecks and UpdateConfig", func(t *testing.T) {
		t.Parallel()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := doctorcmd.CommandDoctor(
			settings.NewCliParams(),
			ioStreams,
			"mycli",
			doctorcmd.WithCustomChecks(doctor.Check{Name: "vpn", Category: "net"}),
			doctorcmd.WithUpdateConfig(&update.Config{BinaryName: "mycli", CurrentVersion: "1.0.0"}),
		)
		assert.Contains(t, cmd.Long, "net")
		assert.NotNil(t, cmd.Flags().Lookup("problems"))
	})

	t.Run("checklist handles empty category, empty/multiline messages, multiline remediation, and wide/long check names without trailing spaces", func(t *testing.T) {
		t.Parallel()
		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		longCheck := "very-long-custom-check-name-exceeding-32-cells"
		opts := &doctorcmd.Options{
			IOStreams: ioStreams,
			CliParams: params,
			DomainRunner: func(_ context.Context, _ doctor.Options) ([]doctor.CheckResult, error) {
				return []doctor.CheckResult{
					{
						Status:   doctor.StatusPass,
						Category: "",
						Check:    "空",
						Message:  "",
					},
					{
						Status:      doctor.StatusWarn,
						Category:    doctor.CategoryCLI,
						Check:       longCheck,
						Message:     "line one\n\nline two",
						Remediation: "step one\nstep two",
					},
				}, nil
			},
		}

		require.NoError(t, opts.Run(context.Background()))
		out := stdout.String()
		assert.Contains(t, out, "custom\n  ✓ 空\n")
		assert.Contains(t, out, "  ! "+longCheck+"  line one\n")
		assert.Contains(t, out, "\n"+strings.Repeat(" ", lipgloss.Width(longCheck)+6)+"line two\n")
		assert.Contains(t, out, "\n"+strings.Repeat(" ", lipgloss.Width(longCheck)+6)+"-> step one\n")
		assert.Contains(t, out, "\n"+strings.Repeat(" ", lipgloss.Width(longCheck)+9)+"step two\n")
		for _, ln := range strings.Split(out, "\n") {
			assert.Equal(t, strings.TrimRight(ln, " \t"), ln, "unexpected trailing whitespace in line %q", ln)
		}
	})
}
