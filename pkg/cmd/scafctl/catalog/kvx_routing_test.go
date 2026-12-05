// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalogTables_Fit100ColumnsAndWriteIndexDiffClearsListSchema(t *testing.T) {
	t.Parallel()

	t.Run("catalog list fits 100 columns without KV collapse", func(t *testing.T) {
		t.Parallel()
		rows := []ArtifactListItem{
			{
				Name:        "agentic-starter-kit",
				Version:     "1.2.0",
				Tag:         "1.2.0",
				Kind:        "solution",
				DisplayName: "Agentic Starter Kit",
				Category:    "starter",
				Digest:      "sha256:abcdef",
				Catalog:     "official",
			},
		}
		var out bytes.Buffer
		err := kvx.View(rows,
			kvx.WithIO(strings.NewReader(""), &out),
			kvx.WithNoColor(true),
			kvx.WithDimensions(100, 24),
			kvx.WithColumnOrder([]string{"name", "tag", "kind", "displayName", "category", "digest", "catalog"}),
			kvx.WithDisplaySchemaJSON(listSchemaJSON),
			kvx.WithColumnHints(listColumnHints),
		)
		require.NoError(t, err)
		assert.Contains(t, out.String(), "agentic-starter")
		assert.NotContains(t, out.String(), "[0]", "catalog list must not collapse to KV blocks at 100 columns")
	})

	t.Run("writeIndexDiff renders change and previous version without index list schema interference", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		outputOpts := kvx.NewOutputOptions(&terminal.IOStreams{Out: &out})
		outputOpts.Format = kvx.OutputFormatText
		outputOpts.DisplaySchemaJSON = indexSchemaJSON
		outputOpts.ColumnHints = indexColumnHints

		diff := catalog.IndexDiffSummary{
			Total:   1,
			Changed: 1,
			Entries: []catalog.IndexDiffEntry{
				{
					Change:        "version-changed",
					Kind:          catalog.ArtifactKindSolution,
					Name:          "starter-app",
					LatestVersion: "2.0.0",
					PrevVersion:   "1.0.0",
				},
			},
		}
		require.NoError(t, writeIndexDiff(diff, outputOpts))
		assert.Contains(t, out.String(), "version-changed")
		assert.Contains(t, out.String(), "1.0.0")
	})
}

func TestCommandSaveAndLoad_DefaultHumanAndKvxFlags(t *testing.T) {
	xdgData := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgData)

	lgr := logger.Get(0)
	localCat, err := catalog.NewLocalCatalog(*lgr)
	require.NoError(t, err)

	ver := semver.MustParse("1.0.0")
	ref := catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "demo-load-sol",
		Version: ver,
	}
	solContent := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: demo-load-sol\n  version: 1.0.0\nspec: {}\n")
	_, err = localCat.Store(context.Background(), ref, solContent, nil, nil, true)
	require.NoError(t, err)

	archivePath := filepath.Join(t.TempDir(), "demo.tar")

	// Save with -e expression
	var saveOut, saveErr bytes.Buffer
	saveStreams := terminal.NewIOStreams(nil, &saveOut, &saveErr, false)
	cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
	saveCtx := writer.WithWriter(logger.WithLogger(context.Background(), lgr), writer.New(saveStreams, cliParams))
	saveCmd := CommandSave(cliParams, saveStreams, "mycli/catalog")
	saveCmd.SetContext(saveCtx)
	saveCmd.SetArgs([]string{"demo-load-sol@1.0.0", "--output-file", archivePath, "-e", "_.name"})
	require.NoError(t, saveCmd.Execute())
	assert.Equal(t, "demo-load-sol\n", saveOut.String())

	// Load into fresh catalog: default human mode prints 1-line summary
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	var loadHumanOut, loadHumanErr bytes.Buffer
	loadHumanStreams := terminal.NewIOStreams(nil, &loadHumanOut, &loadHumanErr, false)
	loadHumanCtx := writer.WithWriter(logger.WithLogger(context.Background(), lgr), writer.New(loadHumanStreams, cliParams))
	loadHumanCmd := CommandLoad(cliParams, loadHumanStreams, "mycli/catalog")
	loadHumanCmd.SetContext(loadHumanCtx)
	loadHumanCmd.SetArgs([]string{"--input", archivePath})
	require.NoError(t, loadHumanCmd.Execute())
	assert.Contains(t, loadHumanOut.String(), "Loaded demo-load-sol@1.0.0")

	// Load with --force -o json emits clean JSON without human banner
	var loadJSONOut, loadJSONErr bytes.Buffer
	loadJSONStreams := terminal.NewIOStreams(nil, &loadJSONOut, &loadJSONErr, false)
	loadJSONCtx := writer.WithWriter(logger.WithLogger(context.Background(), lgr), writer.New(loadJSONStreams, cliParams))
	loadJSONCmd := CommandLoad(cliParams, loadJSONStreams, "mycli/catalog")
	loadJSONCmd.SetContext(loadJSONCtx)
	loadJSONCmd.SetArgs([]string{"--input", archivePath, "--force", "-o", "json"})
	require.NoError(t, loadJSONCmd.Execute())

	var parsed LoadOutput
	require.NoError(t, json.Unmarshal(loadJSONOut.Bytes(), &parsed))
	assert.Equal(t, "demo-load-sol", parsed.Name)
	assert.Equal(t, "1.0.0", parsed.Version)
}

func TestCommandAttach_KvxOutputFlagsParity(t *testing.T) {
	t.Parallel()

	manifestDoc := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[{"mediaType":"application/octet-stream","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}]}`
	manifestDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifestDoc)))

	srv := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2" || r.URL.Path == "/v2/":
			rw.WriteHeader(http.StatusOK)
		case r.URL.Path == "/v2/org/solutions/my-sol/manifests/1.0.0" ||
			r.URL.Path == "/v2/org/solutions/my-sol/manifests/"+manifestDigest:
			rw.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			rw.Header().Set("Docker-Content-Digest", manifestDigest)
			rw.Header().Set("Content-Length", fmt.Sprintf("%d", len(manifestDoc)))
			_, _ = rw.Write([]byte(manifestDoc))
		case strings.HasSuffix(r.URL.Path, "/blobs/uploads/") && r.Method == http.MethodPost:
			rw.Header().Set("Location", r.URL.Path+"u1")
			rw.WriteHeader(http.StatusAccepted)
		case strings.Contains(r.URL.Path, "/blobs/uploads/") && r.Method == http.MethodPut:
			rw.Header().Set("Docker-Content-Digest", r.URL.Query().Get("digest"))
			rw.WriteHeader(http.StatusCreated)
		case strings.Contains(r.URL.Path, "/blobs/sha256:") && r.Method == http.MethodHead:
			http.NotFound(rw, r)
		case strings.Contains(r.URL.Path, "/manifests/") && r.Method == http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			rw.Header().Set("Docker-Content-Digest", fmt.Sprintf("sha256:%x", sha256.Sum256(body)))
			rw.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(rw, r)
		}
	}))
	t.Cleanup(srv.Close)

	sbomFile := filepath.Join(t.TempDir(), "sbom.json")
	require.NoError(t, os.WriteFile(sbomFile, []byte(`{"spdxVersion":"SPDX-2.3"}`), 0o600))

	host := strings.TrimPrefix(srv.URL, "https://")
	remoteRef := host + "/org/solutions/my-sol@1.0.0"

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
	lgr := logger.Get(0)
	ctx := writer.WithWriter(logger.WithLogger(context.Background(), lgr), writer.New(ioStreams, cliParams))

	cmd := CommandAttach(cliParams, ioStreams, "mycli/catalog")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{
		remoteRef,
		"--file", sbomFile,
		"--type", "application/spdx+json",
		"--insecure",
		"-o", "json",
	})
	require.NoError(t, cmd.Execute())

	var got AttachOutput
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got), "stdout must be pure JSON: %s", stdout.String())
	assert.Equal(t, "my-sol", got.Name)
	assert.Equal(t, "1.0.0", got.Version)
	assert.Equal(t, "application/spdx+json", got.ArtifactType)
	assert.Contains(t, stderr.String(), "Attaching application/spdx+json")
}

func TestIndexDiffDisplaySchema_SnapshotListAndDetail(t *testing.T) {
	t.Parallel()

	items := []IndexDiffItem{
		{Change: "added", Kind: "solution", Name: "starter-app", LatestVersion: "1.2.0"},
		{Change: "updated", Kind: "provider", Name: "http-ext", LatestVersion: "2.0.0", PrevVersion: "1.9.0"},
	}

	listSnap, err := kvx.Snapshot(items,
		kvx.WithNoColor(true),
		kvx.WithDimensions(90, 24),
		kvx.WithDisplaySchemaJSON(indexDiffSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, listSnap, "starter-app")
	assert.Contains(t, listSnap, "http-ext")

	detailSnap, err := kvx.Snapshot(items,
		kvx.WithNoColor(true),
		kvx.WithDimensions(90, 24),
		kvx.WithDisplaySchemaJSON(indexDiffSchemaJSON),
		kvx.WithExpression("_[1]"),
	)
	require.NoError(t, err)
	assert.Contains(t, detailSnap, "http-ext")
	assert.Contains(t, detailSnap, "2.0.0")
	assert.Contains(t, detailSnap, "1.9.0")
}
