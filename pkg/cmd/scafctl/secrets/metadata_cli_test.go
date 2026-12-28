// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/adrg/xdg"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/secrets/secretcrypto"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
	"gopkg.in/yaml.v3"
)

// storeOnlyStub implements secrets.Store WITHOUT implementing secrets.MetadataStore
// to verify embedders providing a custom RootOptions.SecretStore remain compatible.
type storeOnlyStub struct {
	data map[string][]byte
}

func newStoreOnlyStub() *storeOnlyStub {
	return &storeOnlyStub{data: make(map[string][]byte)}
}

func (s *storeOnlyStub) Get(_ context.Context, name string) ([]byte, error) {
	v, ok := s.data[name]
	if !ok {
		return nil, secrets.ErrNotFound
	}
	return append([]byte(nil), v...), nil
}

func (s *storeOnlyStub) Set(_ context.Context, name string, value []byte) error {
	s.data[name] = append([]byte(nil), value...)
	return nil
}

func (s *storeOnlyStub) Delete(_ context.Context, name string) error {
	delete(s.data, name)
	return nil
}

func (s *storeOnlyStub) List(_ context.Context) ([]string, error) {
	names := make([]string, 0, len(s.data))
	for k := range s.data {
		names = append(names, k)
	}
	return names, nil
}

func (s *storeOnlyStub) Exists(_ context.Context, name string) (bool, error) {
	_, ok := s.data[name]
	return ok, nil
}

func (s *storeOnlyStub) Rotate(_ context.Context) error { return nil }
func (s *storeOnlyStub) KeyringBackend() string         { return "custom" }

func TestSecretsMetadataCLI_SetListDeleteExportImportGet(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	t.Cleanup(zkeyring.MockRestore)

	dataHome := t.TempDir()
	t.Cleanup(func() { xdg.Reload() })
	t.Setenv("HOME", dataHome)
	t.Setenv("USERPROFILE", dataHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CONFIG_HOME", dataHome)
	t.Setenv("MYCLI_SECRETS_DIR", "")
	t.Setenv("MYCLI_SECRET_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")
	xdg.Reload()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	execCmd := func(args ...string) (string, string, error) {
		t.Helper()
		streams, outBuf, errBuf, ctx := newTestCommandContext(t, cliParams)
		cmd := CommandSecrets(cliParams, streams, "mycli")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return outBuf.String(), errBuf.String(), err
	}

	// 1. Metadata-only update on a missing secret fails with InvalidInput.
	_, _, err := execCmd("set", "api-token", "--description", "Missing value")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	// Invalid --tag fails with InvalidInput before creating secret.
	_, _, err = execCmd("set", "api-token", "s3cr3t-v1", "--tag", "invalid-tag")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	// 2. Create secret with --description and repeatable --tag.
	out, _, err := execCmd(
		"set", "api-token", "s3cr3t-v1",
		"--description", "Production API token",
		"--tag", "env=prod",
		"--tag", "team=platform",
	)
	require.NoError(t, err)
	assert.Contains(t, out, "Created secret 'api-token'")

	secretsDir := filepath.Join(dataHome, "mycli", "secrets")
	metaPath := filepath.Join(secretsDir, "metadata.json")
	require.FileExists(t, metaPath)
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(metaPath)
		require.NoError(t, statErr)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	// Pin CreatedAt in metadata.json to an earlier timestamp so we can deterministically verify UpdatedAt advances while CreatedAt stays fixed.
	pinnedCreated := time.Date(2026, 1, 15, 9, 0, 0, 0, time.UTC)
	st, err := secrets.New(secrets.WithBinaryName("mycli"))
	require.NoError(t, err)
	ms := st.(secrets.MetadataStore)
	require.NoError(t, ms.SetMetadata(context.Background(), "api-token", secrets.SecretMetadata{
		Description: "Production API token",
		Tags:        map[string]string{"env": "prod", "team": "platform"},
		CreatedAt:   pinnedCreated,
		UpdatedAt:   pinnedCreated,
	}))

	// 3. Value-only --overwrite preserves CreatedAt, Description, and Tags while advancing UpdatedAt.
	out, _, err = execCmd("set", "api-token", "s3cr3t-v2", "--overwrite")
	require.NoError(t, err)
	assert.Contains(t, out, "Updated secret 'api-token'")

	// 4. `secrets get` output remains completely unchanged (raw, -o json, -o yaml).
	rawGet, _, err := execCmd("get", "api-token", "--no-newline")
	require.NoError(t, err)
	assert.Equal(t, "s3cr3t-v2", rawGet)

	jsonGet, _, err := execCmd("get", "api-token", "-o", "json")
	require.NoError(t, err)
	var getMap map[string]any
	require.NoError(t, json.Unmarshal([]byte(jsonGet), &getMap))
	assert.Equal(t, map[string]any{"name": "api-token", "value": "s3cr3t-v2"}, getMap)

	// 5. Keyring-free `secrets list` works even when MYCLI_SECRET_KEY is unset and MYCLI_REQUIRE_SECURE_KEYRING=true!
	t.Setenv("MYCLI_SECRET_KEY", "")
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "true")

	listJSON, listErr, err := execCmd("list", "-o", "json")
	require.NoError(t, err, "stderr: %s", listErr)
	assert.NotContains(t, listJSON, "s3cr3t-v2")
	var items []secrets.SecretListItem
	require.NoError(t, json.Unmarshal([]byte(listJSON), &items))
	require.Len(t, items, 1)
	assert.Equal(t, "api-token", items[0].Name)
	assert.Equal(t, "user", items[0].Type)
	assert.Equal(t, "Production API token", items[0].Description)
	assert.Equal(t, map[string]string{"env": "prod", "team": "platform"}, items[0].Tags)
	assert.Equal(t, "2026-01-15T09:00:00Z", items[0].CreatedAt)
	assert.NotEqual(t, "2026-01-15T09:00:00Z", items[0].UpdatedAt)

	// Restore key for subsequent write commands.
	t.Setenv("MYCLI_SECRET_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

	// 6. Metadata-only update on existing secret (no value argument, no --overwrite) preserves encrypted value!
	out, _, err = execCmd("set", "api-token", "-d", "Rotated prod token", "-t", "rotated=true")
	require.NoError(t, err)
	assert.Contains(t, out, "Updated metadata for secret 'api-token'")

	rawAfterMetaOnly, _, err := execCmd("get", "api-token", "--no-newline")
	require.NoError(t, err)
	assert.Equal(t, "s3cr3t-v2", rawAfterMetaOnly)

	// Add a second secret for --tag and -w filtering tests.
	_, _, err = execCmd("set", "staging-token", "stg-val", "-d", "Staging token", "-t", "env=staging", "-t", "team=platform")
	require.NoError(t, err)

	// CEL -w/--where tag & description filtering through the shared kvx output pipeline.
	tagFilteredOut, _, err := execCmd("list", "-w", `has(_.tags) && "env" in _.tags && _.tags["env"] == "prod" && "rotated" in _.tags && _.tags["rotated"] == "true"`, "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(tagFilteredOut), &items))
	require.Len(t, items, 1)
	assert.Equal(t, "api-token", items[0].Name)
	assert.Equal(t, "Rotated prod token", items[0].Description)
	assert.Equal(t, map[string]string{"env": "prod", "team": "platform", "rotated": "true"}, items[0].Tags)

	celOut, _, err := execCmd("list", "-w", `_.description == "Staging token"`, "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(celOut), &items))
	require.Len(t, items, 1)
	assert.Equal(t, "staging-token", items[0].Name)

	// Non-matching -w filter emits [] on stdout in JSON mode.
	noMatchJSON, noMatchErr, err := execCmd("list", "-w", `has(_.tags) && "env" in _.tags && _.tags["env"] == "nonexistent"`, "-o", "json")
	require.NoError(t, err)
	assert.Empty(t, noMatchErr)
	require.NoError(t, json.Unmarshal([]byte(noMatchJSON), &items))
	assert.Empty(t, items)

	// Bespoke --tag flag is not exposed on secrets list (use -w/--where per AGENTS.md).
	_, _, err = execCmd("list", "--tag", "env=prod")
	require.Error(t, err)

	// Clear description with --description "" and clear tags with --clear-tags.
	_, _, err = execCmd("set", "staging-token", "--description", "", "--clear-tags")
	require.NoError(t, err)
	stgJSON, _, err := execCmd("list", "-w", `_.name == "staging-token"`, "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(stgJSON), &items))
	require.Len(t, items, 1)
	assert.Empty(t, items[0].Description)
	assert.Empty(t, items[0].Tags)

	// 7. Export and Import round-trip metadata (YAML and encrypted) and preserve scafctl-secrets-v1 compatibility.
	exportPath := filepath.Join(t.TempDir(), "backup.yaml")
	_, _, err = execCmd("export", "--output-file", exportPath, "--yes")
	require.NoError(t, err)

	rawExport, err := os.ReadFile(exportPath)
	require.NoError(t, err)
	var exportedDoc secretcrypto.ExportFormat
	require.NoError(t, yaml.Unmarshal(rawExport, &exportedDoc))
	assert.Equal(t, secretcrypto.ExportVersion, exportedDoc.Version)

	// Encrypted export round-trip with metadata.
	encBytes, err := secrets.Export(&exportedDoc, secrets.ExportOptions{
		Format:   "json",
		Encrypt:  true,
		Password: "backup-password",
	})
	require.NoError(t, err)
	encPath := filepath.Join(t.TempDir(), "backup.enc")
	require.NoError(t, os.WriteFile(encPath, encBytes, 0o600))

	// Delete both secrets and verify metadata.json is cleaned up.
	_, _, err = execCmd("delete", "api-token", "-y")
	require.NoError(t, err)
	_, _, err = execCmd("delete", "staging-token", "-y")
	require.NoError(t, err)
	assert.NoFileExists(t, metaPath)

	// Re-import from encrypted backup via runImport password callback and verify metadata + values round-tripped.
	_, impOut, _, impCtx := newTestCommandContext(t, cliParams)
	require.NoError(t, runImport(impCtx, cliParams, importRunOptions{
		inputFile: encPath,
		readPassword: func(context.Context) (string, error) {
			return "backup-password", nil
		},
	}))
	assert.Contains(t, impOut.String(), "Import complete")

	items = nil
	reimportedJSON, _, err := execCmd("list", "-w", `has(_.tags) && "env" in _.tags && _.tags["env"] == "prod"`, "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(reimportedJSON), &items))
	require.Len(t, items, 1)
	assert.Equal(t, "api-token", items[0].Name)
	assert.Equal(t, "Rotated prod token", items[0].Description)
	assert.Equal(t, "2026-01-15T09:00:00Z", items[0].CreatedAt)

	// Legacy scafctl-secrets-v1 import --overwrite (without createdAt/metadata fields) preserves existing CreatedAt.
	legacyYAML := "version: \"scafctl-secrets-v1\"\nexported_at: \"2026-02-01T00:00:00Z\"\nsecrets:\n  - name: api-token\n    value: legacy-restored-val\n"
	legacyPath := filepath.Join(t.TempDir(), "legacy-v1.yaml")
	require.NoError(t, os.WriteFile(legacyPath, []byte(legacyYAML), 0o600))
	_, _, err = execCmd("import", "-f", legacyPath, "--overwrite")
	require.NoError(t, err)

	items = nil
	afterLegacyJSON, _, err := execCmd("list", "-w", `_.name == "api-token"`, "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(afterLegacyJSON), &items))
	require.Len(t, items, 1)
	assert.Equal(t, "2026-01-15T09:00:00Z", items[0].CreatedAt)
	assert.Empty(t, items[0].Description)
	assert.Empty(t, items[0].Tags)
}

func TestSecretsMetadataCLI_CustomEmbedderStoreCompatibility(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	customStore := newStoreOnlyStub()

	streams, outBuf, _, ctx := newTestCommandContext(t, cliParams)
	ctx = secrets.WithStore(ctx, customStore)

	// Setting a secret without metadata flags succeeds on a custom Store that does not implement MetadataStore.
	setCmd := CommandSecrets(cliParams, streams, "mycli")
	setCmd.SetContext(ctx)
	setCmd.SetArgs([]string{"set", "svc-token", "tok-val"})
	require.NoError(t, setCmd.Execute())
	assert.Equal(t, []byte("tok-val"), customStore.data["svc-token"])

	// Listing succeeds and returns items without metadata.
	outBuf.Reset()
	listCmd := CommandSecrets(cliParams, streams, "mycli")
	listCmd.SetContext(ctx)
	listCmd.SetArgs([]string{"list", "-o", "json"})
	require.NoError(t, listCmd.Execute())
	var items []secrets.SecretListItem
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &items))
	assert.Equal(t, []secrets.SecretListItem{{Name: "svc-token", Type: "user"}}, items)

	// Passing explicit metadata flags against a custom Store without MetadataStore fails before mutating store.
	metaSetCmd := CommandSecrets(cliParams, streams, "mycli")
	metaSetCmd.SetContext(ctx)
	metaSetCmd.SetArgs([]string{"set", "new-secret", "val", "--description", "unsupported"})
	err := metaSetCmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
	assert.NotContains(t, customStore.data, "new-secret")

	// Metadata-only update on existing secret in custom Store also fails cleanly with ConfigError.
	metaOnlyCmd := CommandSecrets(cliParams, streams, "mycli")
	metaOnlyCmd.SetContext(ctx)
	metaOnlyCmd.SetArgs([]string{"set", "svc-token", "--description", "unsupported"})
	err = metaOnlyCmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
}

func TestSecretsListSchemaAndTableSnapshotsWithMetadata(t *testing.T) {
	// Not parallel: kvx/pkg/tui.RenderSnapshot mutates global keybindings state.
	hints, ds, err := tui.ParseSchemaWithDisplay(secretsListSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	assert.Equal(t, "name", ds.List.TitleField)
	assert.Equal(t, "description", ds.List.SubtitleField)
	assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)
	assert.Equal(t, "relative-time", hints["createdAt"].Format)
	assert.Equal(t, "relative-time", hints["updatedAt"].Format)

	items := []secrets.SecretListItem{
		{
			Name:        "api-token",
			Type:        "user",
			Description: "Production API token for external service integration",
			Tags:        map[string]string{"env": "prod", "team": "platform"},
			CreatedAt:   "2026-01-15T09:00:00Z",
			UpdatedAt:   "2026-02-01T14:30:00Z",
		},
		{
			Name: "mycli.auth.token",
			Type: "internal",
		},
	}
	root, err := core.LoadObject(items)
	require.NoError(t, err)

	for _, width := range []int{80, 100, 120} {
		snap := tui.RenderSnapshot(root, tui.Config{
			AppName:       "mycli secrets list",
			Width:         width,
			Height:        24,
			NoColor:       true,
			DisplaySchema: ds,
		})
		assert.Contains(t, snap, "api-token")
		assert.Contains(t, snap, "Production API token")
		if width >= 110 {
			assert.Contains(t, snap, "Created At", "wide split preview must render right detail pane")
			assert.Contains(t, snap, "ago", "relative-time format must render human delta in split preview")
		} else {
			assert.NotContains(t, snap, "Created At", "narrow view must not render right detail pane inline")
		}
	}

	// Verify non-interactive piped output over heterogeneous rows (metadata + tags + bare internal secret)
	// renders columnar table rows rather than collapsing to raw JSON cells.
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	cliParams.NoColor = true
	mockStore := secrets.NewMockStore()
	mockStore.Data["api-token"] = []byte("v1")
	mockStore.Data["mycli.auth.token"] = []byte("v2")
	require.NoError(t, mockStore.SetMetadata(context.Background(), "api-token", secrets.SecretMetadata{
		Description: "Production API token",
		Tags:        map[string]string{"env": "prod"},
	}))

	streams, outBuf, _, ctx := newTestCommandContext(t, cliParams)
	ctx = secrets.WithStore(ctx, mockStore)
	pipedListCmd := CommandList(cliParams, streams, "mycli/secrets")
	pipedListCmd.SetContext(ctx)
	pipedListCmd.SetArgs([]string{"--all"})
	require.NoError(t, pipedListCmd.Execute())
	assert.Contains(t, outBuf.String(), "api-token")
	assert.Contains(t, outBuf.String(), "Production API token")
	assert.Contains(t, outBuf.String(), "mycli.auth.token")
	assert.NotContains(t, outBuf.String(), `{"createdAt":`)

	// Verify relaxed name cap (48) avoids premature truncation of long secret names
	// and primary column is marked required with consistent Title Case headers.
	assert.True(t, secretsListColumnHints["name"].Required)
	assert.GreaterOrEqual(t, secretsListColumnHints["name"].MaxWidth, 45)
	assert.Equal(t, "Updated", secretsListColumnHints["updatedAt"].DisplayName)
	longName := "production-primary-database-read-token"
	longRows := []secrets.SecretListItem{{Name: longName, Type: "user", Description: "DB token", UpdatedAt: "2026-02-01T14:30:00Z"}}
	var wideOut bytes.Buffer
	require.NoError(t, kvx.View(longRows,
		kvx.WithIO(nil, &wideOut),
		kvx.WithNoColor(true),
		kvx.WithDimensions(120, 24),
		kvx.WithDisplaySchemaJSON(secretsListSchemaJSON),
		kvx.WithColumnOrder([]string{"name", "type", "description", "updatedAt"}),
		kvx.WithColumnHints(secretsListColumnHints),
		kvx.WithColumnarMode(tui.ColumnarModeAlways),
	))
	assert.Contains(t, wideOut.String(), longName)
	assert.Contains(t, wideOut.String(), "Updated")
}

type partialFailMetadataStore struct {
	*secrets.MockStore
	failOnName string
}

func (p *partialFailMetadataStore) SetMetadata(ctx context.Context, name string, meta secrets.SecretMetadata) error {
	if name == p.failOnName {
		return errors.New("simulated metadata write failure")
	}
	return p.MockStore.SetMetadata(ctx, name, meta)
}

func TestSecretsImport_MetadataFailureReturnsNonZeroExit(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	t.Run("all-failed metadata persistence rolls back new secret and returns nonzero exit code", func(t *testing.T) {
		t.Parallel()
		mockStore := secrets.NewMockStore()
		mockStore.SetMetadataErr = errors.New("disk full")

		streams, outBuf, errBuf, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, mockStore)

		inPath := filepath.Join(t.TempDir(), "single.yaml")
		payload := "version: \"1\"\nsecrets:\n  - name: new-secret\n    value: top-secret\n    description: Prod key\n"
		require.NoError(t, os.WriteFile(inPath, []byte(payload), 0o600))

		cmd := CommandImport(cliParams, streams, "mycli/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", inPath})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
		assert.NotContains(t, mockStore.Data, "new-secret", "newly created secret must be rolled back on metadata failure")
		assert.NotContains(t, outBuf.String(), "Import complete:")
		assert.Contains(t, errBuf.String(), "failed to import 1 secret(s)")
	})

	t.Run("partial metadata failure preserves succeeded secrets, rolls back failed new secret, and exits nonzero", func(t *testing.T) {
		t.Parallel()
		baseStore := secrets.NewMockStore()
		store := &partialFailMetadataStore{MockStore: baseStore, failOnName: "bad-meta"}

		streams, outBuf, errBuf, ctx := newTestCommandContext(t, cliParams)
		ctx = secrets.WithStore(ctx, store)

		inPath := filepath.Join(t.TempDir(), "partial.yaml")
		payload := "version: \"1\"\nsecrets:\n  - name: good-meta\n    value: v1\n    description: Kept\n  - name: bad-meta\n    value: v2\n    description: Rolled back\n"
		require.NoError(t, os.WriteFile(inPath, []byte(payload), 0o600))

		cmd := CommandImport(cliParams, streams, "mycli/secrets")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", inPath})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
		assert.Equal(t, []byte("v1"), baseStore.Data["good-meta"])
		assert.NotContains(t, baseStore.Data, "bad-meta")
		assert.Contains(t, outBuf.String(), "Created: 1")
		assert.Contains(t, errBuf.String(), "Failed: 1")
		assert.Contains(t, errBuf.String(), "failed to import 1 secret(s)")
	})
}

func TestParseTagFilters_ConflictingDuplicateKeysFail(t *testing.T) {
	t.Parallel()

	_, err := secrets.ParseTagFilters([]string{"env=prod", "env=dev"})
	require.Error(t, err)
	assert.ErrorIs(t, err, secrets.ErrInvalidMetadata)
	assert.Contains(t, err.Error(), `conflicting filter values for tag "env"`)

	parsed, err := secrets.ParseTagFilters([]string{"env=prod", "env=prod"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"env": "prod"}, parsed)
}
