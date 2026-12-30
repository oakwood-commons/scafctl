// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kvx

import (
	"bytes"
	"context"
	"os"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckPromptGate(t *testing.T) {
	t.Run("rejects non-TTY streams when no hooks bypass", func(t *testing.T) {
		t.Setenv("CI", "")
		t.Setenv("GITHUB_ACTIONS", "")
		t.Setenv("TERM", "xterm-256color")

		ioStreams, _, _ := terminal.NewTestIOStreams()
		err := CheckPromptGate(t.Context(), PromptGateOptions{
			IOStreams: ioStreams,
			CliParams: settings.NewCliParams(),
		})
		require.ErrorIs(t, err, ErrNonInteractive)
		assert.False(t, CanPrompt(t.Context(), PromptGateOptions{
			IOStreams: ioStreams,
			CliParams: settings.NewCliParams(),
		}))
	})

	t.Run("rejects os.DevNull as non-TTY input", func(t *testing.T) {
		devNull, err := os.Open(os.DevNull)
		require.NoError(t, err)
		t.Cleanup(func() { _ = devNull.Close() })
		assert.False(t, IsInputTerminal(devNull))
	})

	t.Run("enforces all non-interactive flags even when BypassTTY hook is active", func(t *testing.T) {
		ctx := WithPromptHooks(t.Context(), &PromptHooks{BypassTTY: true})
		ioStreams, _, _ := terminal.NewTestIOStreams()

		// Baseline with BypassTTY passes.
		require.NoError(t, CheckPromptGate(ctx, PromptGateOptions{
			IOStreams: ioStreams,
			CliParams: settings.NewCliParams(),
		}))

		cases := []struct {
			name    string
			ctx     context.Context
			opts    PromptGateOptions
			wantErr error
			errSub  string
		}{
			{
				name: "opts NoInput",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams: ioStreams,
					CliParams: settings.NewCliParams(),
					NoInput:   true,
				},
				wantErr: ErrNonInteractive,
				errSub:  "--no-input",
			},
			{
				name: "CliParams NoInput",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams: ioStreams,
					CliParams: &settings.Run{NoInput: true},
				},
				wantErr: ErrNonInteractive,
				errSub:  "--no-input",
			},
			{
				name: "FromAPI",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams: ioStreams,
					CliParams: &settings.Run{EntryPointSettings: settings.EntryPointSettings{FromAPI: true}},
				},
				wantErr: ErrNonInteractive,
				errSub:  "API",
			},
			{
				name: "IsQuiet",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams: ioStreams,
					CliParams: &settings.Run{IsQuiet: true},
				},
				wantErr: ErrNonInteractive,
				errSub:  "--quiet",
			},
			{
				name: "StdinConsumed",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams:     ioStreams,
					CliParams:     settings.NewCliParams(),
					StdinConsumed: true,
				},
				wantErr: ErrNonInteractive,
				errSub:  "stdin",
			},
			{
				name: "JSON output format",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams:    ioStreams,
					CliParams:    settings.NewCliParams(),
					OutputFormat: OutputFormatJSON,
				},
				wantErr: ErrNonInteractive,
				errSub:  "non-interactive",
			},
			{
				name: "YAML output format",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams:    ioStreams,
					CliParams:    settings.NewCliParams(),
					OutputFormat: OutputFormatYAML,
				},
				wantErr: ErrNonInteractive,
				errSub:  "non-interactive",
			},
			{
				name: "quiet output format",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams:    ioStreams,
					CliParams:    settings.NewCliParams(),
					OutputFormat: OutputFormatQuiet,
				},
				wantErr: ErrNonInteractive,
				errSub:  "non-interactive",
			},
			{
				name: "test output format",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams:    ioStreams,
					CliParams:    settings.NewCliParams(),
					OutputFormat: OutputFormatTest,
				},
				wantErr: ErrNonInteractive,
				errSub:  "non-interactive",
			},
			{
				name: "text output format",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams:    ioStreams,
					CliParams:    settings.NewCliParams(),
					OutputFormat: OutputFormatText,
				},
				wantErr: ErrNonInteractive,
				errSub:  "non-interactive",
			},
			{
				name: "tree output format",
				ctx:  ctx,
				opts: PromptGateOptions{
					IOStreams:    ioStreams,
					CliParams:    settings.NewCliParams(),
					OutputFormat: OutputFormatTree,
				},
				wantErr: ErrNonInteractive,
				errSub:  "non-interactive",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				err := CheckPromptGate(tc.ctx, tc.opts)
				require.ErrorIs(t, err, tc.wantErr)
				assert.Contains(t, err.Error(), tc.errSub)
			})
		}

		// Canceled context fails with context.Canceled.
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		err := CheckPromptGate(canceledCtx, PromptGateOptions{
			IOStreams: ioStreams,
			CliParams: settings.NewCliParams(),
		})
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("detects CI and TERM=dumb", func(t *testing.T) {
		ioStreams, _, _ := terminal.NewTestIOStreams()
		t.Setenv("CI", "true")
		assert.True(t, IsCIEnv())
		err := CheckPromptGate(t.Context(), PromptGateOptions{IOStreams: ioStreams})
		require.ErrorIs(t, err, ErrNonInteractive)
		assert.Contains(t, err.Error(), "CI")

		t.Setenv("CI", "false")
		t.Setenv("GITHUB_ACTIONS", "true")
		assert.True(t, IsCIEnv())

		t.Setenv("GITHUB_ACTIONS", "")
		assert.False(t, IsCIEnv())
		t.Setenv("TERM", "dumb")
		err = CheckPromptGate(t.Context(), PromptGateOptions{IOStreams: ioStreams})
		require.ErrorIs(t, err, ErrNonInteractive)
		assert.Contains(t, err.Error(), "TERM=dumb")
	})
}

func TestPromptWrappers_HookDispatchAndGate(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	gate := PromptGateOptions{IOStreams: ioStreams, CliParams: settings.NewCliParams()}

	ctx := WithPromptHooks(t.Context(), &PromptHooks{
		BypassTTY: true,
		RunForm: func(_ context.Context, opts FormRunOptions) (*tui.FormResult, error) {
			return &tui.FormResult{
				Submitted: true,
				Target:    opts.AppName,
				Values:    map[string]any{"env": "prod"},
			}, nil
		},
		Confirm: func(_ context.Context, _ string, _ ...tui.PromptOption) (bool, error) {
			return true, nil
		},
		PromptSecret: func(_ context.Context, _ string, _ ...tui.PromptOption) (string, error) {
			return "top-secret", nil
		},
		PromptText: func(_ context.Context, _ string, _ ...tui.PromptOption) (string, error) {
			return "hello", nil
		},
		SelectOne: func(_ context.Context, _ string, options []tui.SelectOption, _ ...tui.PromptOption) (string, error) {
			return options[0].Value, nil
		},
	})

	res, err := RunPromptForm(ctx, FormRunOptions{Gate: gate, AppName: "demo"})
	require.NoError(t, err)
	assert.True(t, res.Submitted)
	assert.Equal(t, "prod", res.Values["env"])

	ok, err := Confirm(ctx, "Proceed?", gate)
	require.NoError(t, err)
	assert.True(t, ok)

	sec, err := PromptSecret(ctx, "Token", gate)
	require.NoError(t, err)
	assert.Equal(t, "top-secret", sec)

	txt, err := PromptText(ctx, "Name", gate)
	require.NoError(t, err)
	assert.Equal(t, "hello", txt)

	sel, err := SelectOne(ctx, "Pick", []tui.SelectOption{{Label: "One", Value: "1"}}, gate)
	require.NoError(t, err)
	assert.Equal(t, "1", sel)

	// Gate blocks even with hooks when --no-input is set.
	blockedGate := gate
	blockedGate.NoInput = true
	_, err = RunPromptForm(ctx, FormRunOptions{Gate: blockedGate})
	require.ErrorIs(t, err, ErrNonInteractive)
	_, err = Confirm(ctx, "Proceed?", blockedGate)
	require.ErrorIs(t, err, ErrNonInteractive)
	_, err = PromptSecret(ctx, "Token", blockedGate)
	require.ErrorIs(t, err, ErrNonInteractive)
	_, err = PromptText(ctx, "Name", blockedGate)
	require.ErrorIs(t, err, ErrNonInteractive)
	_, err = SelectOne(ctx, "Pick", []tui.SelectOption{{Value: "1"}}, blockedGate)
	require.ErrorIs(t, err, ErrNonInteractive)
}

func TestRenderFormSnapshot_ResizeDimensions(t *testing.T) {
	schema := []byte(`{
	  "type": "object",
	  "required": ["env"],
	  "x-kvx-form": {
	    "title": "Sample Form",
	    "commandPrefix": "scafctl run solution",
	    "argStyle": "positional-kv"
	  },
	  "properties": {
	    "env": { "type": "string", "title": "Environment", "enum": ["dev", "prod"] },
	    "token": { "type": "string", "title": "Token", "format": "password", "writeOnly": true }
	  }
	}`)

	for _, dims := range [][2]int{{120, 30}, {80, 24}, {48, 14}, {36, 10}} {
		snap, err := RenderFormSnapshot(
			map[string]any{"env": "dev", "token": "super-secret"},
			schema,
			tui.Config{
				AppName: "scafctl test",
				Width:   dims[0],
				Height:  dims[1],
				NoColor: true,
			},
		)
		require.NoError(t, err)
		assert.Contains(t, snap, "Sample Form")
		assert.NotContains(t, snap, "super-secret", "secret value must remain masked at %dx%d", dims[0], dims[1])

		// Also verify tui.RunForm with explicit WindowSizeMsg via tea.WithWindowSize.
		runCfg := tui.DefaultConfig()
		runCfg.Width = dims[0]
		runCfg.Height = dims[1]
		runCfg.NoColor = true
		runCfg.StartKeys = []string{"<Ctrl+s>"}
		res, runErr := tui.RunForm(
			map[string]any{"env": "prod", "token": "super-secret"},
			schema,
			runCfg,
			tea.WithoutRenderer(),
			tea.WithInput(bytes.NewReader(nil)),
			tea.WithWindowSize(dims[0], dims[1]),
		)
		require.NoError(t, runErr)
		require.NotNil(t, res)
		assert.True(t, res.Submitted)
		assert.NotContains(t, res.Command, "super-secret")
	}

	_, err := RenderFormSnapshot(nil, []byte(`{"type":"object","properties":{}}`), tui.Config{NoColor: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "x-kvx-form is required")

	t.Run("ShellDialect propagates to FormRunOptions and RenderFormSnapshot", func(t *testing.T) {
		freeFormSchema := []byte(`{
		  "type": "object",
		  "required": ["env"],
		  "x-kvx-form": {
		    "title": "Sample Form",
		    "commandPrefix": "scafctl run solution",
		    "argStyle": "positional-kv"
		  },
		  "properties": {
		    "env": { "type": "string", "title": "Environment" },
		    "token": { "type": "string", "title": "Token", "format": "password", "writeOnly": true }
		  }
		}`)

		for _, tc := range []struct {
			name    string
			dialect ShellDialect
			val     string
			wantCmd string
		}{
			{
				name:    "posix_spaced_apostrophe",
				dialect: ShellDialectPOSIX,
				val:     "my world is 'cool'",
				wantCmd: `scafctl run solution env="my world is 'cool'" token='********'`,
			},
			{
				name:    "powershell_spaced_apostrophe",
				dialect: ShellDialectPowerShell,
				val:     "my world is 'cool'",
				wantCmd: `scafctl run solution "env=my world is 'cool'" token='********'`,
			},
			{
				name:    "posix_dollar_apostrophe",
				dialect: ShellDialectPOSIX,
				val:     "it's $HOME",
				wantCmd: `scafctl run solution env='it'\''s $HOME' token='********'`,
			},
			{
				name:    "powershell_dollar_apostrophe",
				dialect: ShellDialectPowerShell,
				val:     "it's $HOME",
				wantCmd: `scafctl run solution 'env=it''s $HOME' token='********'`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				snap, snapErr := RenderFormSnapshot(
					map[string]any{"env": tc.val, "token": "super-secret"},
					freeFormSchema,
					tui.Config{
						AppName:      "scafctl test",
						Width:        100,
						Height:       28,
						NoColor:      true,
						ShellDialect: tc.dialect,
					},
				)
				require.NoError(t, snapErr)
				assert.Contains(t, snap, "Sample Form")

				runCfg := tui.DefaultConfig()
				runCfg.Width = 100
				runCfg.Height = 28
				runCfg.NoColor = true
				runCfg.ShellDialect = tc.dialect
				runCfg.StartKeys = []string{"<Ctrl+s>"}
				res, runErr := tui.RunForm(
					map[string]any{"env": tc.val, "token": "super-secret"},
					freeFormSchema,
					runCfg,
					tea.WithoutRenderer(),
					tea.WithInput(bytes.NewReader(nil)),
					tea.WithWindowSize(100, 28),
				)
				require.NoError(t, runErr)
				require.NotNil(t, res)
				assert.Equal(t, tc.wantCmd, res.Command)
			})
		}

		var captured FormRunOptions
		hookCtx := WithPromptHooks(t.Context(), &PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts FormRunOptions) (*tui.FormResult, error) {
				captured = opts
				return &tui.FormResult{Submitted: true, Values: opts.InitialValues}, nil
			},
		})
		ioStreams, _, _ := terminal.NewTestIOStreams()
		_, hookErr := RunPromptForm(hookCtx, FormRunOptions{
			Gate:         PromptGateOptions{IOStreams: ioStreams, CliParams: settings.NewCliParams()},
			SchemaJSON:   freeFormSchema,
			ShellDialect: ShellDialectPowerShell,
		})
		require.NoError(t, hookErr)
		assert.Equal(t, ShellDialectPowerShell, captured.ShellDialect)
	})

	t.Run("unset FormRunOptions.ShellDialect preserves schema shellDialect", func(t *testing.T) {
		schemaWithDialect := func(dialect ShellDialect) []byte {
			return []byte(`{
			  "type": "object",
			  "required": ["env"],
			  "x-kvx-form": {
			    "title": "Sample Form",
			    "commandPrefix": "scafctl run solution",
			    "argStyle": "positional-kv",
			    "shellDialect": "` + string(dialect) + `"
			  },
			  "properties": {
			    "env": { "type": "string", "title": "Environment" }
			  }
			}`)
		}

		for _, tc := range []struct {
			name          string
			schemaDialect ShellDialect
			optDialect    ShellDialect
			wantCmd       string
		}{
			{
				name:          "unset option honors schema powershell",
				schemaDialect: ShellDialectPowerShell,
				optDialect:    "",
				wantCmd:       `scafctl run solution 'env=it''s $HOME'`,
			},
			{
				name:          "unset option honors schema posix",
				schemaDialect: ShellDialectPOSIX,
				optDialect:    "",
				wantCmd:       `scafctl run solution env='it'\''s $HOME'`,
			},
			{
				name:          "explicit option overrides schema dialect",
				schemaDialect: ShellDialectPowerShell,
				optDialect:    ShellDialectPOSIX,
				wantCmd:       `scafctl run solution env='it'\''s $HOME'`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ioStreams, _, _ := terminal.NewTestIOStreams()
				viewOpts := buildPromptFormOptions(t.Context(), FormRunOptions{
					Gate:          PromptGateOptions{IOStreams: ioStreams, CliParams: settings.NewCliParams()},
					InitialValues: map[string]any{"env": "it's $HOME"},
					SchemaJSON:    schemaWithDialect(tc.schemaDialect),
					NoColor:       true,
					Width:         100,
					Height:        28,
					StartKeys:     []string{"<Ctrl+s>"},
					ShellDialect:  tc.optDialect,
				})
				viewOpts = append(viewOpts, WithProgramOptions(
					tea.WithoutRenderer(),
					tea.WithInput(bytes.NewReader(nil)),
					tea.WithWindowSize(100, 28),
				))
				res, runErr := RunForm(
					map[string]any{"env": "it's $HOME"},
					schemaWithDialect(tc.schemaDialect),
					viewOpts...,
				)
				require.NoError(t, runErr)
				require.NotNil(t, res)
				assert.True(t, res.Submitted)
				assert.Equal(t, tc.wantCmd, res.Command)
			})
		}
	})
}

func BenchmarkCheckPromptGate(b *testing.B) {
	ctx := WithPromptHooks(context.Background(), &PromptHooks{BypassTTY: true})
	ioStreams, _, _ := terminal.NewTestIOStreams()
	opts := PromptGateOptions{
		IOStreams:    ioStreams,
		CliParams:    settings.NewCliParams(),
		OutputFormat: OutputFormatAuto,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = CheckPromptGate(ctx, opts)
	}
}
