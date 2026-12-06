// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogoutAll_ConfirmationSafety(t *testing.T) {
	t.Run("--all without --yes fails on non-TTY and preserves credentials", func(t *testing.T) {
		ctx := newCatalogTestCtx(t)
		store := catalog.NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
		require.NoError(t, store.SetCredential("ghcr.io", "user", "pass", ""))

		w := writerFromCtx(ctx)
		err := logoutAll(ctx, w, store, &LogoutOptions{
			All:       true,
			CliParams: settings.NewCliParams(),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "pass --yes (-y) to confirm")

		cred, getErr := store.GetCredential("ghcr.io")
		require.NoError(t, getErr)
		assert.NotNil(t, cred, "credentials must remain intact when unconfirmed")
	})

	t.Run("--all interactive no cancels cleanly without deleting", func(t *testing.T) {
		ctx := skvx.WithPromptHooks(newCatalogTestCtx(t), &skvx.PromptHooks{
			BypassTTY: true,
			Confirm: func(_ context.Context, _ string, _ ...tui.PromptOption) (bool, error) {
				return false, nil
			},
		})
		store := catalog.NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
		require.NoError(t, store.SetCredential("ghcr.io", "user", "pass", ""))

		w := writerFromCtx(ctx)
		require.NoError(t, logoutAll(ctx, w, store, &LogoutOptions{
			All:       true,
			CliParams: settings.NewCliParams(),
		}))

		cred, getErr := store.GetCredential("ghcr.io")
		require.NoError(t, getErr)
		assert.NotNil(t, cred)
	})

	t.Run("--all interactive yes deletes credentials", func(t *testing.T) {
		ctx := skvx.WithPromptHooks(newCatalogTestCtx(t), &skvx.PromptHooks{
			BypassTTY: true,
			Confirm: func(_ context.Context, _ string, _ ...tui.PromptOption) (bool, error) {
				return true, nil
			},
		})
		store := catalog.NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
		require.NoError(t, store.SetCredential("ghcr.io", "user", "pass", ""))

		w := writerFromCtx(ctx)
		require.NoError(t, logoutAll(ctx, w, store, &LogoutOptions{
			All:       true,
			CliParams: settings.NewCliParams(),
		}))

		creds, listErr := store.ListCredentials()
		require.NoError(t, listErr)
		assert.Empty(t, creds)
	})

	t.Run("--yes flag binds -y shorthand", func(t *testing.T) {
		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cmd := CommandLogout(cliParams, ioStreams, "scafctl/catalog")
		f := cmd.Flags().Lookup("yes")
		require.NotNil(t, f)
		assert.Equal(t, "y", f.Shorthand)
	})
}
