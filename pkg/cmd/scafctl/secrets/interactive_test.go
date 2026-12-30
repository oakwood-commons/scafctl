// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/secrets/secretcrypto"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandSet_InteractivePromptAndForm(t *testing.T) {
	t.Parallel()

	t.Run("masked TTY prompt stores secret when no value source is given", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		mockStore := secrets.NewMockStore()
		streams, outBuf, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			PromptSecret: func(_ context.Context, label string, _ ...tui.PromptOption) (string, error) {
				assert.Contains(t, label, "db-pass")
				return "masked-secret-value", nil
			},
		})

		cmd := CommandSet(cliParams, streams, "scafctl/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"db-pass"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, []byte("masked-secret-value"), mockStore.Data["db-pass"])
		assert.Contains(t, outBuf.String(), "Created secret 'db-pass'")
	})

	t.Run("metadata-only update on existing secret NEVER prompts even on TTY", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		mockStore := secrets.NewMockStore()
		mockStore.Data["api-token"] = []byte("existing-secret")
		streams, outBuf, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		prompted := false
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			PromptSecret: func(_ context.Context, _ string, _ ...tui.PromptOption) (string, error) {
				prompted = true
				return "should-not-happen", nil
			},
		})

		cmd := CommandSet(cliParams, streams, "scafctl/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"api-token", "--description", "Updated description"})
		require.NoError(t, cmd.Execute())
		assert.False(t, prompted, "metadata-only update must never prompt for secret value")
		assert.Equal(t, []byte("existing-secret"), mockStore.Data["api-token"])
		assert.Contains(t, outBuf.String(), "Updated metadata for secret 'api-token'")
	})

	t.Run("cancelled TTY prompt returns Interrupted without writing", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		mockStore := secrets.NewMockStore()
		streams, _, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			PromptSecret: func(_ context.Context, _ string, _ ...tui.PromptOption) (string, error) {
				return "", skvx.ErrCancelled
			},
		})

		cmd := CommandSet(cliParams, streams, "scafctl/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"aborted-key"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(err))
		assert.NotContains(t, mockStore.Data, "aborted-key")
	})

	t.Run("-i form creates secret with metadata and validates inputs", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		mockStore := secrets.NewMockStore()
		streams, outBuf, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		var validationErr error
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts skvx.FormRunOptions) (*tui.FormResult, error) {
				assert.Equal(t, "mycli secrets set", opts.AppName)
				// Verify OnFormSubmit rejects reserved internal prefix.
				validationErr = opts.OnFormSubmit(tui.FormResult{
					Submitted: true,
					Values:    map[string]any{"name": "mycli.internal", "value": "x"},
				})
				return &tui.FormResult{
					Submitted: true,
					Values: map[string]any{
						"name":        "form-secret",
						"value":       "form-val",
						"description": "Created via form",
						"tags":        "env=dev,owner=cli",
						"overwrite":   false,
					},
				}, nil
			},
		})

		cmd := CommandSet(cliParams, streams, "mycli/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-i"})
		require.NoError(t, cmd.Execute())
		require.Error(t, validationErr)
		assert.Equal(t, []byte("form-val"), mockStore.Data["form-secret"])
		assert.Contains(t, outBuf.String(), "Created secret 'form-secret'")
	})

	t.Run("-i rejects non-TTY and conflicting value sources", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		mockStore := secrets.NewMockStore()
		streams, _, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		// Non-TTY fails with InvalidInput.
		cmdNoTTY := CommandSet(cliParams, streams, "scafctl/secrets")
		cmdNoTTY.SetContext(ctx)
		cmdNoTTY.SetArgs([]string{"-i"})
		err := cmdNoTTY.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

		// Conflicting --value fails with InvalidInput.
		ctxTTY := skvx.WithPromptHooks(ctx, &skvx.PromptHooks{BypassTTY: true})
		cmdConflict := CommandSet(cliParams, streams, "scafctl/secrets")
		cmdConflict.SetContext(ctxTTY)
		cmdConflict.SetArgs([]string{"-i", "foo", "--value", "bar"})
		err = cmdConflict.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})

	t.Run("preserves comma-containing single tag and multiple CLI --tag flags losslessly", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"

		// Single tag with comma round-trips losslessly.
		mockStore1 := secrets.NewMockStore()
		streams1, _, _, ctx1 := newTestCommandContext(t, cliParams)
		ctx1 = secrets.WithStore(ctx1, mockStore1)
		ctx1 = skvx.WithPromptHooks(ctx1, &skvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts skvx.FormRunOptions) (*tui.FormResult, error) {
				assert.Equal(t, "note=a,b", opts.InitialValues["tag"])
				res := &tui.FormResult{
					Submitted: true,
					Values: map[string]any{
						"name":  "comma-tag-secret",
						"value": "s3cr3t",
						"tag":   opts.InitialValues["tag"],
					},
				}
				require.NoError(t, opts.OnFormSubmit(*res))
				return res, nil
			},
		})
		cmd1 := CommandSet(cliParams, streams1, "mycli/secrets")
		cmd1.SetContext(ctx1)
		cmd1.SetArgs([]string{"comma-tag-secret", "--tag", "note=a,b", "-i"})
		require.NoError(t, cmd1.Execute())
		meta1, err := mockStore1.GetMetadata(ctx1, "comma-tag-secret")
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"note": "a,b"}, meta1.Tags)

		// Multiple CLI --tag flags are preserved in commandPrefix and combined with an additional form tag.
		mockStore2 := secrets.NewMockStore()
		streams2, _, _, ctx2 := newTestCommandContext(t, cliParams)
		ctx2 = secrets.WithStore(ctx2, mockStore2)
		ctx2 = skvx.WithPromptHooks(ctx2, &skvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts skvx.FormRunOptions) (*tui.FormResult, error) {
				_, ds, parseErr := tui.ParseSchemaWithDisplay(opts.SchemaJSON)
				require.NoError(t, parseErr)
				require.NotNil(t, ds)
				require.NotNil(t, ds.Form)
				assert.Contains(t, ds.Form.CommandPrefix, `--tag "env=prod" --tag "note=a,b"`)
				_, hasInitTag := opts.InitialValues["tag"]
				assert.False(t, hasInitTag)
				res := &tui.FormResult{
					Submitted: true,
					Values: map[string]any{
						"name":  "multi-tag-secret",
						"value": "s3cr3t",
						"tag":   "team=core",
					},
				}
				require.NoError(t, opts.OnFormSubmit(*res))
				return res, nil
			},
		})
		cmd2 := CommandSet(cliParams, streams2, "mycli/secrets")
		cmd2.SetContext(ctx2)
		cmd2.SetArgs([]string{"multi-tag-secret", "--tag", "env=prod", "--tag", "note=a,b", "-i"})
		require.NoError(t, cmd2.Execute())
		meta2, err := mockStore2.GetMetadata(ctx2, "multi-tag-secret")
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"env": "prod", "note": "a,b", "team": "core"}, meta2.Tags)
	})
}

func TestCommandImport_PasswordStdinAndInteractivePrompt(t *testing.T) {
	t.Parallel()

	// Build an encrypted export fixture.
	exportDoc := &secretcrypto.ExportFormat{
		Version: secretcrypto.ExportVersion,
		Secrets: []secretcrypto.ExportedSecret{
			{Name: "token-a", Value: "alpha-secret"},
		},
	}
	encBytes, err := secrets.Export(exportDoc, secrets.ExportOptions{
		Format:   "yaml",
		Encrypt:  true,
		Password: " pass-with-space ",
	})
	require.NoError(t, err)
	encFile := filepath.Join(t.TempDir(), "secrets.enc")
	require.NoError(t, os.WriteFile(encFile, encBytes, 0o600))

	t.Run("--password-stdin decrypts non-interactively and trims only trailing newline", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.NoInput = true
		dstStore := secrets.NewMockStore()
		streams, outBuf, _, ctx := newTestCommandContext(t, cliParams)
		streams.In = io.NopCloser(strings.NewReader(" pass-with-space \r\n"))
		ctx = secrets.WithStore(ctx, dstStore)

		cmd := CommandImport(cliParams, streams, "scafctl/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{encFile, "--password-stdin"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, []byte("alpha-secret"), dstStore.Data["token-a"])
		assert.Contains(t, outBuf.String(), "Import complete")
	})

	t.Run("--password-stdin rejects empty stdin", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		dstStore := secrets.NewMockStore()
		streams, _, _, ctx := newTestCommandContext(t, cliParams)
		streams.In = io.NopCloser(strings.NewReader("\n"))
		ctx = secrets.WithStore(ctx, dstStore)

		cmd := CommandImport(cliParams, streams, "scafctl/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{encFile, "--password-stdin"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})

	t.Run("interactive TTY prompt decrypts encrypted export", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		dstStore := secrets.NewMockStore()
		streams, _, _, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, dstStore)
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			PromptSecret: func(_ context.Context, _ string, _ ...tui.PromptOption) (string, error) {
				return " pass-with-space ", nil
			},
		})

		cmd := CommandImport(cliParams, streams, "scafctl/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{encFile})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, []byte("alpha-secret"), dstStore.Data["token-a"])
	})
}
