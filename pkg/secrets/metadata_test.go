// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/secrets/secretcrypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTagAndParseTags(t *testing.T) {
	t.Parallel()

	t.Run("valid tags", func(t *testing.T) {
		t.Parallel()
		k, v, err := ParseTag("env=prod")
		require.NoError(t, err)
		assert.Equal(t, "env", k)
		assert.Equal(t, "prod", v)

		k, v, err = ParseTag("app.kubernetes.io/name=billing=v2,canary")
		require.NoError(t, err)
		assert.Equal(t, "app.kubernetes.io/name", k)
		assert.Equal(t, "billing=v2,canary", v)

		k, v, err = ParseTag("empty-val=")
		require.NoError(t, err)
		assert.Equal(t, "empty-val", k)
		assert.Empty(t, v)

		tags, err := ParseTags([]string{"env=dev", "team=platform", "env=prod"})
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"env": "prod", "team": "platform"}, tags)

		nilTags, err := ParseTags(nil)
		require.NoError(t, err)
		assert.Nil(t, nilTags)
	})

	t.Run("invalid tags and non-echoing missing-equals guard", func(t *testing.T) {
		t.Parallel()
		// A raw token accidentally passed without '=' must never be echoed in the error message.
		_, _, missingEqErr := ParseTag("accidental-secret-token")
		require.ErrorIs(t, missingEqErr, ErrInvalidMetadata)
		assert.NotContains(t, missingEqErr.Error(), "accidental-secret-token")

		badCases := []string{
			"=no-key",
			"-leading-dash=val",
			".leading-dot=val",
			"/leading-slash=val",
			"bad space=val",
			strings.Repeat("k", MaxTagKeyLength+10) + "=val",
			"key=" + strings.Repeat("v", MaxTagValueLength+1),
			"key=bad\nnewline",
			"key=bad\rcarriage",
			"key=bad\x00nul",
			"key=bad\xc2\x9bc1-escape",
			"key=\xffinvalid-utf8",
			"\xffbadkey=val",
		}
		for _, tc := range badCases {
			_, _, err := ParseTag(tc)
			require.Errorf(t, err, "expected error for %q", tc)
			assert.ErrorIs(t, err, ErrInvalidMetadata)
		}

		tooMany := make([]string, MaxTagsPerSecret+1)
		for i := range tooMany {
			tooMany[i] = fmt.Sprintf("k%d=v", i)
		}
		_, err := ParseTags(tooMany)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidMetadata)
	})
}

func TestValidateMetadata(t *testing.T) {
	t.Parallel()

	require.NoError(t, ValidateMetadata(SecretMetadata{}))
	require.NoError(t, ValidateMetadata(SecretMetadata{
		Description: "Line 1\nLine 2\tTabbed",
		Tags:        map[string]string{"env": "prod"},
	}))

	for _, badDesc := range []string{
		strings.Repeat("a", MaxDescriptionLength+1),
		"bad\x00nul",
		"bad\x7fdel",
		"bad\rcarriage-return",
		"bad\xc2\x9dunicode-c1-osc",
		"bad\xffinvalid-utf8",
	} {
		err := ValidateMetadata(SecretMetadata{Description: badDesc})
		require.ErrorIs(t, err, ErrInvalidMetadata)
	}

	tooMany := make(map[string]string, MaxTagsPerSecret+1)
	for i := range MaxTagsPerSecret + 1 {
		tooMany[fmt.Sprintf("k%d", i)] = "v"
	}
	err := ValidateMetadata(SecretMetadata{Tags: tooMany})
	require.ErrorIs(t, err, ErrInvalidMetadata)
}

func TestApplyMetadataUpdate(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 1, 2, 12, 30, 0, 0, time.UTC)

	desc1 := "Initial description"
	created, err := ApplyMetadataUpdate(SecretMetadata{}, false, MetadataUpdate{
		Description: &desc1,
		Tags:        map[string]string{"env": "dev", "team": "core"},
	}, t1)
	require.NoError(t, err)
	assert.Equal(t, "Initial description", created.Description)
	assert.Equal(t, map[string]string{"env": "dev", "team": "core"}, created.Tags)
	assert.Equal(t, t1, created.CreatedAt)
	assert.Equal(t, t1, created.UpdatedAt)

	// Value-only overwrite (empty MetadataUpdate) preserves CreatedAt, Description, and Tags.
	preserved, err := ApplyMetadataUpdate(created, true, MetadataUpdate{}, t2)
	require.NoError(t, err)
	assert.Equal(t, "Initial description", preserved.Description)
	assert.Equal(t, map[string]string{"env": "dev", "team": "core"}, preserved.Tags)
	assert.Equal(t, t1, preserved.CreatedAt)
	assert.Equal(t, t2, preserved.UpdatedAt)

	// Merge tag without clearing existing tags.
	merged, err := ApplyMetadataUpdate(created, true, MetadataUpdate{
		Tags: map[string]string{"env": "prod", "region": "us-east"},
	}, t2)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod", "team": "core", "region": "us-east"}, merged.Tags)
	assert.Equal(t, map[string]string{"env": "dev", "team": "core"}, created.Tags, "original map must not be mutated")

	// Clear description with "" and clear tags with ClearTags.
	emptyDesc := ""
	cleared, err := ApplyMetadataUpdate(created, true, MetadataUpdate{
		Description: &emptyDesc,
		ClearTags:   true,
	}, t2)
	require.NoError(t, err)
	assert.Empty(t, cleared.Description)
	assert.Nil(t, cleared.Tags)
	assert.Equal(t, t1, cleared.CreatedAt)
	assert.Equal(t, t2, cleared.UpdatedAt)

	// ClearTags + new Tags replaces all tags.
	replaced, err := ApplyMetadataUpdate(created, true, MetadataUpdate{
		ClearTags: true,
		Tags:      map[string]string{"only": "one"},
	}, t2)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"only": "one"}, replaced.Tags)
}

func TestStore_MetadataLifecycle(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()
	kr := NewMockKeyring()

	st, err := New(WithSecretsDir(tmpDir), WithKeyring(kr))
	require.NoError(t, err)
	ms, ok := st.(MetadataStore)
	require.True(t, ok, "*store must implement MetadataStore")

	// Setting metadata for a non-existent secret fails with ErrNotFound and does not create metadata.json.
	err = ms.SetMetadata(ctx, "missing", SecretMetadata{Description: "nope"})
	require.ErrorIs(t, err, ErrNotFound)
	assert.NoFileExists(t, filepath.Join(tmpDir, metadataFileName))

	// Invalid secret name returns ErrInvalidName.
	_, err = ms.GetMetadata(ctx, ".bad")
	require.ErrorIs(t, err, ErrInvalidName)
	err = ms.SetMetadata(ctx, ".bad", SecretMetadata{})
	require.ErrorIs(t, err, ErrInvalidName)

	// Store secret without metadata: GetMetadata returns ErrNotFound; Delete works without metadata.json.
	require.NoError(t, st.Set(ctx, "bare-secret", []byte("v0")))
	_, err = ms.GetMetadata(ctx, "bare-secret")
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, st.Delete(ctx, "bare-secret"))

	// Seed a pre-existing default-umask metadata.json via os.Create to verify atomic overwrite tightens permissions to 0600.
	metaPath := filepath.Join(tmpDir, metadataFileName)
	require.NoError(t, st.Set(ctx, "api-key", []byte("secret-value")))
	seedFile, createErr := os.Create(metaPath) //nolint:gosec // test temp path inside t.TempDir()
	require.NoError(t, createErr)
	_, writeErr := seedFile.WriteString(`{"version":1,"secrets":{}}`)
	require.NoError(t, writeErr)
	require.NoError(t, seedFile.Close())

	t1 := time.Date(2026, 2, 1, 8, 0, 0, 0, time.UTC)
	require.NoError(t, ms.SetMetadata(ctx, "api-key", SecretMetadata{
		Description: "Primary API key",
		Tags:        map[string]string{"env": "prod"},
		CreatedAt:   t1,
		UpdatedAt:   t1,
	}))

	require.FileExists(t, metaPath)
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(metaPath)
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	// Ensure secret value is never written into metadata.json.
	rawMetaBytes, err := os.ReadFile(metaPath)
	require.NoError(t, err)
	assert.NotContains(t, string(rawMetaBytes), "secret-value")
	assert.Contains(t, string(rawMetaBytes), "Primary API key")

	got, err := ms.GetMetadata(ctx, "api-key")
	require.NoError(t, err)
	assert.Equal(t, "Primary API key", got.Description)
	assert.Equal(t, map[string]string{"env": "prod"}, got.Tags)
	assert.Equal(t, t1, got.CreatedAt)
	assert.Equal(t, t1, got.UpdatedAt)

	// Direct Store.Set overwrite on an existing secret advances UpdatedAt while preserving Description/Tags/CreatedAt.
	require.NoError(t, st.Set(ctx, "api-key", []byte("secret-value-v2")))
	afterDirectSet, err := ms.GetMetadata(ctx, "api-key")
	require.NoError(t, err)
	assert.Equal(t, "Primary API key", afterDirectSet.Description)
	assert.Equal(t, t1, afterDirectSet.CreatedAt)
	assert.True(t, afterDirectSet.UpdatedAt.After(t1))

	// Mutating returned Tags map must not mutate stored metadata.
	afterDirectSet.Tags["env"] = "mutated"
	gotAgain, err := ms.GetMetadata(ctx, "api-key")
	require.NoError(t, err)
	assert.Equal(t, "prod", gotAgain.Tags["env"])

	// Rotate preserves metadata untouched.
	require.NoError(t, st.Rotate(ctx))
	afterRotate, err := ms.GetMetadata(ctx, "api-key")
	require.NoError(t, err)
	assert.Equal(t, gotAgain, afterRotate)

	// Stale metadata entry whose .enc file was removed externally is hidden on read AND pruned if re-created via Store.Set.
	require.NoError(t, st.Set(ctx, "ephemeral", []byte("v")))
	require.NoError(t, ms.SetMetadata(ctx, "ephemeral", SecretMetadata{Description: "stale-ghost"}))
	require.NoError(t, os.Remove(filepath.Join(tmpDir, "ephemeral.enc")))

	_, err = ms.GetMetadata(ctx, "ephemeral")
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, st.Set(ctx, "ephemeral", []byte("fresh-v")))
	_, err = ms.GetMetadata(ctx, "ephemeral")
	require.ErrorIs(t, err, ErrNotFound, "re-creating a secret after external .enc removal must not resurrect ghost metadata")
	require.NoError(t, st.Delete(ctx, "ephemeral"))

	// Corrupted .enc auto-deletion during Get also prunes metadata.
	require.NoError(t, st.Set(ctx, "corrupt-me", []byte("good")))
	require.NoError(t, ms.SetMetadata(ctx, "corrupt-me", SecretMetadata{Description: "corrupt desc"}))
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "corrupt-me.enc"), []byte("bad-bytes"), 0o600))
	_, err = st.Get(ctx, "corrupt-me")
	require.ErrorIs(t, err, ErrCorrupted)
	allAfterCorrupt, err := ms.ListMetadata(ctx)
	require.NoError(t, err)
	assert.NotContains(t, allAfterCorrupt, "corrupt-me")

	// Deleting the last remaining secret prunes metadata and removes empty metadata.json.
	require.NoError(t, st.Delete(ctx, "api-key"))
	assert.NoFileExists(t, metaPath)

	// Orphan cleanup (deleteAllSecrets) removes metadata.json alongside .enc files,
	// EXCEPT when requireSecureKeyring=true refuses fallback BEFORE deleting anything.
	require.NoError(t, st.Set(ctx, "orphan", []byte("val")))
	require.NoError(t, ms.SetMetadata(ctx, "orphan", SecretMetadata{Description: "orphan meta"}))
	require.FileExists(t, metaPath)

	unavailOSChain := newChainKeyring(
		keyringEntry{keyring: &unavailableKeyringStub{}, backend: KeyringBackendOS},
		keyringEntry{keyring: newFileKeyringForService(t.TempDir(), "scafctl"), backend: KeyringBackendFile},
	)
	_, err = New(WithSecretsDir(tmpDir), WithKeyring(unavailOSChain), WithOrphanCleanup(true), WithRequireSecureKeyring(true))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requireSecureKeyring")
	assert.FileExists(t, filepath.Join(tmpDir, "orphan.enc"), "requireSecureKeyring refusal must not delete .enc files")
	assert.FileExists(t, metaPath, "requireSecureKeyring refusal must not delete metadata.json")

	freshKeyring := NewMockKeyring()
	_, err = New(WithSecretsDir(tmpDir), WithKeyring(freshKeyring), WithOrphanCleanup(true))
	require.NoError(t, err)
	assert.NoFileExists(t, metaPath)
}

type unavailableKeyringStub struct{}

func (u *unavailableKeyringStub) Get(_, _ string) (string, error) { return "", ErrKeyringUnavailable }
func (u *unavailableKeyringStub) Set(_, _, _ string) error        { return ErrKeyringUnavailable }
func (u *unavailableKeyringStub) Delete(_, _ string) error        { return nil }

func TestStore_MetadataConcurrency(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := New(WithSecretsDir(tmpDir), WithKeyring(NewMockKeyring()))
	require.NoError(t, err)
	ms := st.(MetadataStore)

	const workers = 10
	for i := range workers {
		name := fmt.Sprintf("secret-%d", i)
		require.NoError(t, st.Set(ctx, name, []byte("value")))
	}

	errCh := make(chan error, workers*4)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("secret-%d", idx)
			if err := st.Set(ctx, name, []byte(fmt.Sprintf("val-%d", idx))); err != nil {
				errCh <- err
				return
			}
			if _, err := st.Get(ctx, name); err != nil {
				errCh <- err
				return
			}
			if err := ms.SetMetadata(ctx, name, SecretMetadata{
				Description: fmt.Sprintf("desc-%d", idx),
				Tags:        map[string]string{"worker": fmt.Sprintf("%d", idx)},
			}); err != nil {
				errCh <- err
				return
			}
			if _, err := ms.GetMetadata(ctx, name); err != nil {
				errCh <- err
				return
			}
			if _, err := ms.ListMetadata(ctx); err != nil {
				errCh <- err
				return
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for workerErr := range errCh {
		require.NoError(t, workerErr)
	}

	listed, err := ms.ListMetadata(ctx)
	require.NoError(t, err)
	assert.Len(t, listed, workers)
}

type bareExternalStore struct{}

func (bareExternalStore) Get(context.Context, string) ([]byte, error)  { return nil, ErrNotFound }
func (bareExternalStore) Set(context.Context, string, []byte) error    { return nil }
func (bareExternalStore) Delete(context.Context, string) error         { return nil }
func (bareExternalStore) List(context.Context) ([]string, error)       { return nil, nil }
func (bareExternalStore) Exists(context.Context, string) (bool, error) { return false, nil }
func (bareExternalStore) Rotate(context.Context) error                 { return nil }
func (bareExternalStore) KeyringBackend() string                       { return "custom" }

func TestReadOnlyStoreAndListMetadataReadOnly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("missing directory returns empty map without creating files", func(t *testing.T) {
		t.Parallel()
		nonExistent := filepath.Join(t.TempDir(), "does-not-exist")
		meta, err := ListMetadataReadOnly(ctx, WithSecretsDir(nonExistent))
		require.NoError(t, err)
		assert.Empty(t, meta)
		assert.NoDirExists(t, nonExistent)
	})

	t.Run("non-directory secrets path returns error", func(t *testing.T) {
		t.Parallel()
		filePath := filepath.Join(t.TempDir(), "regular-file")
		require.NoError(t, os.WriteFile(filePath, []byte("x"), 0o600))
		_, err := ListMetadataReadOnly(ctx, WithSecretsDir(filePath))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a directory")
	})

	t.Run("corrupted, unsupported-version, directory, or symlink metadata.json returns error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "k.enc"), []byte("cipher"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, metadataFileName), []byte("{corrupt"), 0o600))
		_, err := ListMetadataReadOnly(ctx, WithSecretsDir(dir))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "parsing secrets metadata file")

		// Unsupported schema version (version 2 and version 0).
		for _, badVer := range []string{`{"version":2,"secrets":{}}`, `{"secrets":{}}`} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, metadataFileName), []byte(badVer), 0o600))
			_, err = ListMetadataReadOnly(ctx, WithSecretsDir(dir))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "unsupported secrets metadata version")
		}

		// Directory at metadata.json.
		dir2 := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir2, metadataFileName), 0o700))
		_, err = ListMetadataReadOnly(ctx, WithSecretsDir(dir2))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a regular file")

		// Symlink at metadata.json (non-Windows).
		if runtime.GOOS != "windows" {
			dir3 := t.TempDir()
			outside := filepath.Join(t.TempDir(), "target.json")
			require.NoError(t, os.WriteFile(outside, []byte(`{"version":1,"secrets":{}}`), 0o600))
			require.NoError(t, os.Symlink(outside, filepath.Join(dir3, metadataFileName)))
			_, err = ListMetadataReadOnly(ctx, WithSecretsDir(dir3))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "not a regular file")
		}
	})

	t.Run("ReadOnlyView preserves MetadataStore capability check and enforces ErrReadOnlyStore", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		kr := NewMockKeyring()
		rwStore, err := New(WithSecretsDir(dir), WithKeyring(kr))
		require.NoError(t, err)
		require.NoError(t, rwStore.Set(ctx, "k1", []byte("v1")))
		require.NoError(t, rwStore.(MetadataStore).SetMetadata(ctx, "k1", SecretMetadata{Description: "hello"}))

		roOpened, err := New(WithSecretsDir(dir), WithKeyring(kr), WithReadOnly(true))
		require.NoError(t, err)
		roOpenedMS := roOpened.(MetadataStore)
		err = roOpenedMS.SetMetadata(ctx, "k1", SecretMetadata{Description: "blocked"})
		require.ErrorIs(t, err, ErrReadOnlyStore)
		got, err := roOpenedMS.GetMetadata(ctx, "k1")
		require.NoError(t, err)
		assert.Equal(t, "hello", got.Description)

		roView := ReadOnlyView(rwStore).(MetadataStore)
		require.ErrorIs(t, roView.SetMetadata(ctx, "k1", SecretMetadata{}), ErrReadOnlyStore)
		listed, err := roView.ListMetadata(ctx)
		require.NoError(t, err)
		assert.Contains(t, listed, "k1")

		// ReadOnlyView wrapping MockStore implements MetadataStore.
		mock := NewMockStore()
		mock.Data["m1"] = []byte("v")
		require.NoError(t, mock.SetMetadata(ctx, "m1", SecretMetadata{Description: "mock-desc"}))
		roMock, hasMeta := ReadOnlyView(mock).(MetadataStore)
		require.True(t, hasMeta)
		gotMock, err := roMock.GetMetadata(ctx, "m1")
		require.NoError(t, err)
		assert.Equal(t, "mock-desc", gotMock.Description)

		// ReadOnlyView wrapping a custom Store without MetadataStore does NOT claim MetadataStore.
		roBare := ReadOnlyView(bareExternalStore{})
		_, bareHasMeta := roBare.(MetadataStore)
		assert.False(t, bareHasMeta, "ReadOnlyView must not mask absence of MetadataStore on custom embedder Store")

		// Cancelled context returns context.Canceled.
		cancelCtx, cancel := context.WithCancel(ctx)
		cancel()
		_, err = ListMetadataReadOnly(cancelCtx, WithSecretsDir(dir))
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorIs(t, roView.SetMetadata(cancelCtx, "k1", SecretMetadata{}), context.Canceled)
	})
}

func TestMockStore_Metadata(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	m := NewMockStore()
	m.Data["k1"] = []byte("v1")
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	require.NoError(t, m.SetMetadata(ctx, "k1", SecretMetadata{
		Description: "Mock secret",
		Tags:        map[string]string{"env": "test"},
		CreatedAt:   t0,
		UpdatedAt:   t0,
	}))
	assert.Len(t, m.SetMetadataCalls, 1)

	// Direct Set on existing secret advances UpdatedAt in MockStore too.
	require.NoError(t, m.Set(ctx, "k1", []byte("v2")))
	got, err := m.GetMetadata(ctx, "k1")
	require.NoError(t, err)
	assert.Equal(t, "Mock secret", got.Description)
	assert.Equal(t, t0, got.CreatedAt)
	assert.True(t, got.UpdatedAt.After(t0))

	list, err := m.ListMetadata(ctx)
	require.NoError(t, err)
	assert.Len(t, list, 1)

	// Error injection
	m.GetMetadataErr = errors.New("get-meta-err")
	_, err = m.GetMetadata(ctx, "k1")
	require.EqualError(t, err, "get-meta-err")
	m.GetMetadataErr = nil

	m.SetMetadataErr = errors.New("set-meta-err")
	require.EqualError(t, m.SetMetadata(ctx, "k1", SecretMetadata{}), "set-meta-err")
	m.SetMetadataErr = nil

	m.ListMetadataErr = errors.New("list-meta-err")
	_, err = m.ListMetadata(ctx)
	require.EqualError(t, err, "list-meta-err")
	m.ListMetadataErr = nil

	// Delete prunes metadata; Reset clears everything.
	require.NoError(t, m.Delete(ctx, "k1"))
	_, err = m.GetMetadata(ctx, "k1")
	require.ErrorIs(t, err, ErrNotFound)

	m.Reset()
	assert.Empty(t, m.Metadata)
	assert.Empty(t, m.SetMetadataCalls)
	assert.Empty(t, m.GetMetadataCalls)
	assert.Zero(t, m.ListMetadataCalls)
}

func TestFilterSecretItemsByTagsAndImportValidation(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	items := ListSecretItemsWithMetadata(
		[]string{"b", "a", "mycli.auth.token"},
		map[string]SecretMetadata{
			"a": {
				Description: "Alpha",
				Tags:        map[string]string{"env": "prod", "team": "core"},
				CreatedAt:   ts,
				UpdatedAt:   ts,
			},
			"b": {
				Description: "Beta",
				Tags:        map[string]string{"env": "prod", "team": "edge"},
			},
		},
		false,
		"mycli",
	)
	require.Len(t, items, 2)
	assert.Equal(t, "a", items[0].Name)
	assert.Equal(t, "2026-03-01T00:00:00Z", items[0].CreatedAt)

	matched := FilterSecretItemsByTags(items, map[string]string{"env": "prod", "team": "core"})
	require.Len(t, matched, 1)
	assert.Equal(t, "a", matched[0].Name)

	none := FilterSecretItemsByTags(items, map[string]string{"env": "staging"})
	require.NotNil(t, none)
	assert.Empty(t, none)

	emptyInput := FilterSecretItemsByTags(nil, nil)
	require.NotNil(t, emptyInput)
	assert.Empty(t, emptyInput)

	// Export/Import round-trip with metadata and rejection of invalid metadata.
	exportDoc := &secretcrypto.ExportFormat{
		Version:    secretcrypto.ExportVersion,
		ExportedAt: "2026-03-01T00:00:00Z",
		Secrets: []secretcrypto.ExportedSecret{
			{
				Name:        "a",
				Value:       "val-a",
				Description: "Alpha",
				Tags:        map[string]string{"env": "prod"},
				CreatedAt:   &ts,
				UpdatedAt:   &ts,
			},
		},
	}
	rawJSON, err := Export(exportDoc, ExportOptions{Format: "json"})
	require.NoError(t, err)
	imported, err := Import(rawJSON, ImportOptions{})
	require.NoError(t, err)
	require.Len(t, imported.Secrets, 1)
	assert.Equal(t, "Alpha", imported.Secrets[0].Description)
	assert.Equal(t, map[string]string{"env": "prod"}, imported.Secrets[0].Tags)
	require.NotNil(t, imported.Secrets[0].CreatedAt)
	assert.True(t, ts.Equal(*imported.Secrets[0].CreatedAt))

	badPayload, err := json.Marshal(secretcrypto.ExportFormat{
		Version: secretcrypto.ExportVersion,
		Secrets: []secretcrypto.ExportedSecret{
			{
				Name:  "a",
				Value: "v",
				Tags:  map[string]string{"bad space": "v"},
			},
		},
	})
	require.NoError(t, err)
	_, err = Import(badPayload, ImportOptions{})
	require.ErrorIs(t, err, ErrInvalidMetadata)
}

func TestParseTagFilters(t *testing.T) {
	t.Parallel()

	// ParseTags retains last-value-wins semantics for metadata updates.
	updated, err := ParseTags([]string{"env=prod", "env=dev", "team=core"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "dev", "team": "core"}, updated)

	// ParseTagFilters rejects conflicting duplicate keys.
	_, err = ParseTagFilters([]string{"env=prod", "env=dev"})
	require.ErrorIs(t, err, ErrInvalidMetadata)
	assert.Contains(t, err.Error(), `conflicting filter values for tag "env"`)

	// ParseTagFilters accepts identical duplicate predicates idempotently.
	filtered, err := ParseTagFilters([]string{"env=prod", "env=prod", "team=core"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod", "team": "core"}, filtered)

	empty, err := ParseTagFilters(nil)
	require.NoError(t, err)
	assert.Nil(t, empty)
}

func TestSeparateStoreInstances_ConcurrentMetadataAndFileLock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmpDir := t.TempDir()
	sharedKR := NewMockKeyring()

	// Seed master key once so independent Store instances share the same directory and key.
	seedStore, err := New(WithSecretsDir(tmpDir), WithKeyring(sharedKR))
	require.NoError(t, err)
	require.NotNil(t, seedStore)

	// Exercise kernel-level file lock contention across two separate file descriptors.
	root, err := os.OpenRoot(tmpDir)
	require.NoError(t, err)
	f1, err := root.OpenFile(metadataLockFileName, os.O_CREATE|os.O_RDWR, filePermissions)
	require.NoError(t, err)
	f2, err := root.OpenFile(metadataLockFileName, os.O_CREATE|os.O_RDWR, filePermissions)
	require.NoError(t, err)
	require.NoError(t, root.Close())

	require.NoError(t, tryLockDirFile(f1))
	require.ErrorIs(t, tryLockDirFile(f2), errDirLockBusy)

	shortCtx, cancel := context.WithTimeout(ctx, 15*time.Millisecond)
	_, _, lockErr := lockDirOnDisk(shortCtx, tmpDir)
	cancel()
	require.ErrorIs(t, lockErr, context.DeadlineExceeded)

	require.NoError(t, unlockDirFile(f1))
	require.NoError(t, f1.Close())
	require.NoError(t, f2.Close())

	// Concurrent Set, SetMetadata, timestamp-sync Set, and Delete across independent Store instances.
	const (
		keptWorkers    = 16
		deletedWorkers = 6
		totalWorkers   = keptWorkers + deletedWorkers
	)
	var wg sync.WaitGroup
	errCh := make(chan error, totalWorkers)

	for i := range totalWorkers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			inst, initErr := New(WithSecretsDir(tmpDir), WithKeyring(sharedKR))
			if initErr != nil {
				errCh <- initErr
				return
			}
			ms := inst.(MetadataStore)
			name := fmt.Sprintf("proc-secret-%02d", idx)
			if err := inst.Set(ctx, name, []byte("v1")); err != nil {
				errCh <- err
				return
			}
			if err := ms.SetMetadata(ctx, name, SecretMetadata{
				Description: fmt.Sprintf("Desc %02d", idx),
				Tags:        map[string]string{"worker": fmt.Sprintf("%02d", idx)},
			}); err != nil {
				errCh <- err
				return
			}
			// Trigger syncMetadataOnSecretWrite from a second independent Store instance.
			inst2, initErr := New(WithSecretsDir(tmpDir), WithKeyring(sharedKR))
			if initErr != nil {
				errCh <- initErr
				return
			}
			if err := inst2.Set(ctx, name, []byte("v2")); err != nil {
				errCh <- err
				return
			}
			if idx >= keptWorkers {
				if err := inst2.Delete(ctx, name); err != nil {
					errCh <- err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for workerErr := range errCh {
		require.NoError(t, workerErr)
	}

	verifyStore, err := New(WithSecretsDir(tmpDir), WithKeyring(sharedKR), WithReadOnly(true))
	require.NoError(t, err)
	listed, err := verifyStore.(MetadataStore).ListMetadata(ctx)
	require.NoError(t, err)
	require.Len(t, listed, keptWorkers, "concurrent updates across separate Store instances must not drop metadata entries")

	for i := range keptWorkers {
		name := fmt.Sprintf("proc-secret-%02d", i)
		meta, ok := listed[name]
		require.True(t, ok, "missing metadata for %s", name)
		assert.Equal(t, fmt.Sprintf("Desc %02d", i), meta.Description)
		assert.Equal(t, fmt.Sprintf("%02d", i), meta.Tags["worker"])
	}
	for i := keptWorkers; i < totalWorkers; i++ {
		assert.NotContains(t, listed, fmt.Sprintf("proc-secret-%02d", i))
	}
}

type countingKeyring struct {
	mu       sync.Mutex
	getCalls int
	setCalls int
	onGet    func()
	inner    Keyring
}

func (c *countingKeyring) Get(service, user string) (string, error) {
	c.mu.Lock()
	c.getCalls++
	hook := c.onGet
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
	return c.inner.Get(service, user)
}

func (c *countingKeyring) Set(service, user, password string) error {
	c.mu.Lock()
	c.setCalls++
	c.mu.Unlock()
	return c.inner.Set(service, user, password)
}

func (c *countingKeyring) Delete(service, user string) error {
	return c.inner.Delete(service, user)
}

func (c *countingKeyring) counts() (gets, sets int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.getCalls, c.setCalls
}

func TestLazyStore_DefersKeyringAndOrphanCleanup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("discovery and missing-secret lookups never create dirs, touch keyring, or delete orphans", func(t *testing.T) {
		t.Parallel()

		// Non-existent directory stays untouched on read-only discovery and missing Get.
		missingDir := filepath.Join(t.TempDir(), "never-created")
		ckMissing := &countingKeyring{inner: NewMockKeyring()}
		lazyMissing := NewLazy(WithSecretsDir(missingDir), WithKeyring(ckMissing), WithOrphanCleanup(true))
		names, err := lazyMissing.List(ctx)
		require.NoError(t, err)
		assert.Empty(t, names)
		metaMap, err := lazyMissing.(MetadataStore).ListMetadata(ctx)
		require.NoError(t, err)
		assert.Empty(t, metaMap)
		exists, err := lazyMissing.Exists(ctx, "nope")
		require.NoError(t, err)
		assert.False(t, exists)
		_, err = lazyMissing.Get(ctx, "nope")
		require.ErrorIs(t, err, ErrNotFound)
		assert.NoDirExists(t, missingDir)
		gets, sets := ckMissing.counts()
		assert.Zero(t, gets)
		assert.Zero(t, sets)

		// Seed encrypted secret + metadata with an empty keyring (simulating lost master key with fallback allowed).
		orphanDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(orphanDir, "orphan-secret.enc"), []byte("ciphertext"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(orphanDir, metadataFileName), []byte(`{
  "version": 1,
  "secrets": {
    "orphan-secret": {
      "description": "Orphaned production secret",
      "tags": {"env": "prod"}
    }
  }
}`), 0o600))

		ck := &countingKeyring{inner: NewMockKeyring()}
		lazy := NewLazy(
			WithSecretsDir(orphanDir),
			WithKeyring(ck),
			WithOrphanCleanup(true),
		)
		ms := lazy.(MetadataStore)

		names, err = lazy.List(ctx)
		require.NoError(t, err)
		assert.Equal(t, []string{"orphan-secret"}, names)

		metaMap, err = ms.ListMetadata(ctx)
		require.NoError(t, err)
		require.Contains(t, metaMap, "orphan-secret")
		assert.Equal(t, "Orphaned production secret", metaMap["orphan-secret"].Description)

		gotMeta, err := ms.GetMetadata(ctx, "orphan-secret")
		require.NoError(t, err)
		assert.Equal(t, "Orphaned production secret", gotMeta.Description)

		// Lookup of a non-existent secret name still avoids keyring init and orphan cleanup.
		_, err = lazy.Get(ctx, "other-missing")
		require.ErrorIs(t, err, ErrNotFound)

		gets, sets = ck.counts()
		assert.Zero(t, gets, "discovery and missing-secret lookups must not access keyring")
		assert.Zero(t, sets, "discovery and missing-secret lookups must not generate master key")
		assert.FileExists(t, filepath.Join(orphanDir, "orphan-secret.enc"))
		assert.FileExists(t, filepath.Join(orphanDir, metadataFileName))

		// ReadOnlyView over lazyStore reports ErrOrphanedSecrets without deleting existing files.
		roView := ReadOnlyView(lazy)
		_, err = roView.Get(ctx, "orphan-secret")
		require.ErrorIs(t, err, ErrOrphanedSecrets)
		assert.FileExists(t, filepath.Join(orphanDir, "orphan-secret.enc"))
		assert.FileExists(t, filepath.Join(orphanDir, metadataFileName))

		// Enforcing requireSecureKeyring is preserved when lazyStore initializes on encrypted access.
		secureDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(secureDir, "sec.enc"), []byte("ciphertext"), 0o600))
		insecureFallbackChain := newChainKeyring(
			keyringEntry{keyring: &unavailableKeyringStub{}, backend: KeyringBackendOS},
			keyringEntry{keyring: newFileKeyringForService(t.TempDir(), "scafctl"), backend: KeyringBackendFile},
		)
		secureLazy := NewLazy(
			WithSecretsDir(secureDir),
			WithKeyring(insecureFallbackChain),
			WithRequireSecureKeyring(true),
			WithOrphanCleanup(true),
		)
		assert.True(t, SatisfiesSecureKeyring(secureLazy, true))
		_, err = secureLazy.Get(ctx, "sec")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "requireSecureKeyring")
		assert.FileExists(t, filepath.Join(secureDir, "sec.enc"))

		// Mutating or decrypting an active secret initializes the underlying store cleanly.
		liveDir := t.TempDir()
		liveKR := &countingKeyring{inner: NewMockKeyring()}
		liveLazy := NewLazy(WithSecretsDir(liveDir), WithKeyring(liveKR))
		require.NoError(t, liveLazy.Set(ctx, "api-key", []byte("live-val")))
		require.NoError(t, liveLazy.(MetadataStore).SetMetadata(ctx, "api-key", SecretMetadata{Description: "Live"}))
		raw, err := liveLazy.Get(ctx, "api-key")
		require.NoError(t, err)
		assert.Equal(t, []byte("live-val"), raw)
		gets, sets = liveKR.counts()
		assert.GreaterOrEqual(t, gets, 1)
		assert.Equal(t, 1, sets)
	})

	t.Run("honors request deadline when directory lock is held during lazy initialization and recovers once released", func(t *testing.T) {
		t.Parallel()

		lockedDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(lockedDir, "existing.enc"), []byte("ciphertext"), 0o600))

		root, err := os.OpenRoot(lockedDir)
		require.NoError(t, err)
		externalLockFile, err := root.OpenFile(metadataLockFileName, os.O_CREATE|os.O_RDWR, filePermissions)
		require.NoError(t, err)
		require.NoError(t, root.Close())
		require.NoError(t, tryLockDirFile(externalLockFile))
		defer func() { _ = externalLockFile.Close() }()

		enteredInit := make(chan struct{})
		var signalOnce sync.Once
		hookKR := &countingKeyring{
			inner: NewMockKeyring(),
			onGet: func() {
				signalOnce.Do(func() { close(enteredInit) })
			},
		}
		lazy := NewLazy(
			WithSecretsDir(lockedDir),
			WithKeyring(hookKR),
			WithOrphanCleanup(true),
		)

		// First encrypted operation respects its deadline when .metadata-sync is held externally.
		shortCtx, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
		_, getErr := lazy.Get(shortCtx, "existing")
		cancel()
		require.ErrorIs(t, getErr, context.DeadlineExceeded)
		assert.FileExists(t, filepath.Join(lockedDir, "existing.enc"))

		// Concurrent second waiter cancels on its own deadline while the first caller still holds initSem.
		enteredSecondInit := make(chan struct{})
		var secondOnce sync.Once
		hookKR.mu.Lock()
		hookKR.onGet = func() {
			secondOnce.Do(func() { close(enteredSecondInit) })
		}
		hookKR.mu.Unlock()

		doneFirst := make(chan error, 1)
		firstCtx, firstCancel := context.WithCancel(ctx)
		defer firstCancel()
		go func() {
			doneFirst <- lazy.Set(firstCtx, "k1", []byte("v1"))
		}()
		<-enteredSecondInit

		tinyCtx, tinyCancel := context.WithTimeout(ctx, 15*time.Millisecond)
		secondErr := lazy.Set(tinyCtx, "k2", []byte("v2"))
		tinyCancel()
		require.ErrorIs(t, secondErr, context.DeadlineExceeded)

		firstCancel()
		require.ErrorIs(t, <-doneFirst, context.Canceled)

		// Once the external lock is released, subsequent lazy initialization succeeds immediately.
		require.NoError(t, unlockDirFile(externalLockFile))
		require.NoError(t, lazy.Set(ctx, "recovered", []byte("fresh-val")))
		got, err := lazy.Get(ctx, "recovered")
		require.NoError(t, err)
		assert.Equal(t, []byte("fresh-val"), got)
	})
}

func BenchmarkMetadataOperations(b *testing.B) {
	ctx := context.Background()
	tmpDir := b.TempDir()
	st, err := New(WithSecretsDir(tmpDir), WithKeyring(NewMockKeyring()))
	if err != nil {
		b.Fatal(err)
	}
	ms := st.(MetadataStore)
	if err := st.Set(ctx, "bench-secret", []byte("secret-val")); err != nil {
		b.Fatal(err)
	}
	meta := SecretMetadata{
		Description: "Benchmark secret description",
		Tags:        map[string]string{"env": "prod", "team": "platform"},
	}
	if err := ms.SetMetadata(ctx, "bench-secret", meta); err != nil {
		b.Fatal(err)
	}

	b.Run("ListMetadataReadOnly", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_, _ = ListMetadataReadOnly(ctx, WithSecretsDir(tmpDir))
		}
	})

	items := ListSecretItemsWithMetadata([]string{"bench-secret"}, map[string]SecretMetadata{"bench-secret": meta}, false, "")
	reqTags := map[string]string{"env": "prod"}
	b.Run("FilterSecretItemsByTags", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = FilterSecretItemsByTags(items, reqTags)
		}
	})
}
