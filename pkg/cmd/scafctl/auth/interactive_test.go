// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	authpkg "github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandSwitch_InteractivePicker(t *testing.T) {
	t.Run("picks profile on TTY and writes activeProfile to config", func(t *testing.T) {
		tmpDir := t.TempDir()
		configPath := filepath.Join(tmpDir, "config.yaml")
		require.NoError(t, os.WriteFile(configPath, []byte("auth:\n  github:\n    activeProfile: work\n    profiles:\n      work: {}\n      personal: {}\n"), 0o600))

		ctx, buf := newTestContext(t)
		registry := authpkg.NewRegistry()
		require.NoError(t, registry.Register(authpkg.NewMockHandler("github")))
		ctx = authpkg.WithRegistry(ctx, registry)
		ctx = appconfig.WithConfig(ctx, &appconfig.Config{
			Auth: appconfig.GlobalAuthConfig{
				GitHub: &appconfig.GitHubAuthConfig{
					ActiveProfile: "work",
					Profiles: map[string]*appconfig.GitHubProfileConfig{
						"work":     {},
						"personal": {},
					},
				},
			},
		})

		var seenOpts []tui.SelectOption
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			SelectOne: func(_ context.Context, _ string, options []tui.SelectOption, _ ...tui.PromptOption) (string, error) {
				seenOpts = options
				return "personal", nil
			},
		})

		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, buf, buf, false)
		cmd := CommandSwitch(cliParams, ioStreams, "scafctl/auth")
		cmd.Root().PersistentFlags().String("config", configPath, "")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"github"})

		require.NoError(t, cmd.Execute())
		require.Len(t, seenOpts, 3)
		assert.Contains(t, buf.String(), `Switched github to profile "personal"`)

		data, err := os.ReadFile(configPath)
		require.NoError(t, err)
		assert.Contains(t, string(data), "activeProfile: personal")
	})

	t.Run("cancel returns Interrupted and --no-input falls back to static list", func(t *testing.T) {
		ctx, buf := newTestContext(t)
		registry := authpkg.NewRegistry()
		require.NoError(t, registry.Register(authpkg.NewMockHandler("github")))
		ctx = authpkg.WithRegistry(ctx, registry)
		ctx = appconfig.WithConfig(ctx, &appconfig.Config{
			Auth: appconfig.GlobalAuthConfig{
				GitHub: &appconfig.GitHubAuthConfig{
					ActiveProfile: "work",
					Profiles: map[string]*appconfig.GitHubProfileConfig{
						"work": {},
					},
				},
			},
		})
		ctxCancel := skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			SelectOne: func(_ context.Context, _ string, _ []tui.SelectOption, _ ...tui.PromptOption) (string, error) {
				return "", skvx.ErrCancelled
			},
		})

		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, buf, buf, false)
		cmd := CommandSwitch(cliParams, ioStreams, "scafctl/auth")
		cmd.SetContext(ctxCancel)
		cmd.SetArgs([]string{"github"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(err))

		// With --no-input, falls back to listing profiles without prompting.
		buf.Reset()
		noInputParams := settings.NewCliParams()
		noInputParams.NoInput = true
		cmdList := CommandSwitch(noInputParams, ioStreams, "scafctl/auth")
		cmdList.SetContext(ctxCancel)
		cmdList.SetArgs([]string{"github"})
		require.NoError(t, cmdList.Execute())
		assert.Contains(t, buf.String(), "Profiles for github")
	})
}

func TestCommandOAuth2Add_InteractiveWizard(t *testing.T) {
	t.Parallel()

	t.Run("-i runs form wizard and persists custom OAuth2 handler", func(t *testing.T) {
		t.Parallel()
		configPath := filepath.Join(t.TempDir(), "config.yaml")
		store := secrets.NewMockStore()
		officialReg := authofficial.NewRegistry()
		ctx := authofficial.WithRegistry(secrets.WithStore(t.Context(), store), officialReg)

		var previewResult any
		var badSubmitErr error
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts skvx.FormRunOptions) (*tui.FormResult, error) {
				assert.Equal(t, "mycli auth oauth2 add", opts.AppName)
				vals := map[string]any{
					"name":          "wizard-idp",
					"display-name":  "Wizard IDP",
					"default-flow":  "interactive",
					"client-id":     "wiz-client",
					"authorize-url": "https://idp.example.com/oauth2/authorize",
					"token-url":     "https://idp.example.com/oauth2/token",
					"scopes":        "openid,profile",
				}
				var pErr error
				previewResult, pErr = opts.OnFormPreview(vals)
				require.NoError(t, pErr)

				// Bare literal client secret must be rejected inline by OnFormSubmit.
				badSubmitErr = opts.OnFormSubmit(tui.FormResult{
					Submitted: true,
					Values: map[string]any{
						"name":          "wizard-idp",
						"default-flow":  "client_credentials",
						"client-id":     "wiz-client",
						"token-url":     "https://idp.example.com/oauth2/token",
						"client-secret": "raw-plaintext-secret",
					},
				})

				return &tui.FormResult{
					Submitted: true,
					Values:    vals,
				}, nil
			},
		})

		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		stdout, _, err := executeOAuth2RootCmd(t, ctx, cliParams, configPath, "", "add", "-i")
		require.NoError(t, err)
		require.Error(t, badSubmitErr)
		assert.NotNil(t, previewResult)
		assert.Contains(t, stdout, `Added custom OAuth2 handler "wizard-idp"`)

		raw, readErr := os.ReadFile(configPath)
		require.NoError(t, readErr)
		assert.Contains(t, string(raw), "wizard-idp")
		assert.Contains(t, string(raw), "https://idp.example.com/oauth2/authorize")
	})

	t.Run("-i rejects non-TTY, --client-secret-stdin, and handles cancel", func(t *testing.T) {
		t.Parallel()
		configPath := filepath.Join(t.TempDir(), "config.yaml")
		store := secrets.NewMockStore()
		ctx := authofficial.WithRegistry(secrets.WithStore(t.Context(), store), authofficial.NewRegistry())
		cliParams := settings.NewCliParams()

		// Non-TTY fails with InvalidInput.
		_, _, err := executeOAuth2RootCmd(t, ctx, cliParams, configPath, "", "add", "-i")
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

		// Conflicting --client-secret-stdin fails with InvalidInput.
		ctxTTY := skvx.WithPromptHooks(ctx, &skvx.PromptHooks{BypassTTY: true})
		_, _, err = executeOAuth2RootCmd(t, ctxTTY, cliParams, configPath, "", "add", "-i", "--client-secret-stdin")
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

		// Cancel returns Interrupted.
		ctxCancel := skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, _ skvx.FormRunOptions) (*tui.FormResult, error) {
				return &tui.FormResult{Submitted: false}, nil
			},
		})
		_, _, err = executeOAuth2RootCmd(t, ctxCancel, cliParams, configPath, "", "add", "-i")
		require.Error(t, err)
		assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(err))
	})
}
