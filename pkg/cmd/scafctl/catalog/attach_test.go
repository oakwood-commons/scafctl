// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandAttach_Structure(t *testing.T) {
	t.Parallel()

	ioStreams := &terminal.IOStreams{}
	cliParams := &settings.Run{BinaryName: "scafctl"}
	cmd := CommandAttach(cliParams, ioStreams, "")

	assert.Equal(t, "attach <name@version>", cmd.Use)
	assert.Contains(t, cmd.Short, "Attach")

	// Required flags
	fileFlag := cmd.Flags().Lookup("file")
	require.NotNil(t, fileFlag)

	typeFlag := cmd.Flags().Lookup("type")
	require.NotNil(t, typeFlag)

	catalogFlag := cmd.Flags().Lookup("catalog")
	require.NotNil(t, catalogFlag)

	insecureFlag := cmd.Flags().Lookup("insecure")
	require.NotNil(t, insecureFlag)

	kindFlag := cmd.Flags().Lookup("kind")
	require.NotNil(t, kindFlag)
	assert.Equal(t, "k", kindFlag.Shorthand)

	embedderCmd := CommandAttach(&settings.Run{BinaryName: "mycli"}, ioStreams, "mycli/catalog")
	assert.Contains(t, embedderCmd.Long, "mycli catalog attach")
	assert.NotContains(t, embedderCmd.Long, "scafctl catalog attach")
}

func TestCommandAttach_RequiresFileAndType(t *testing.T) {
	t.Parallel()

	ioStreams := &terminal.IOStreams{}
	cliParams := &settings.Run{BinaryName: "scafctl"}
	cmd := CommandAttach(cliParams, ioStreams, "")

	// file and type should be required
	for _, name := range []string{"file", "type"} {
		f := cmd.Flags().Lookup(name)
		require.NotNil(t, f)
		// Cobra marks required flags with an annotation
		ann := f.Annotations
		if ann != nil {
			_, ok := ann["cobra_annotation_bash_completion_one_required_flag"]
			assert.True(t, ok, "flag %q should be marked required", name)
		}
	}
}

func TestCommandAttach_ExactArgs(t *testing.T) {
	t.Parallel()

	ioStreams := &terminal.IOStreams{}
	cliParams := &settings.Run{BinaryName: "scafctl"}
	cmd := CommandAttach(cliParams, ioStreams, "")

	// Should require exactly 1 arg
	cmd.SetArgs([]string{})
	err := cmd.Execute()
	assert.Error(t, err)
}

func TestCommandAttach_MissingVersion(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandAttach(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(newCatalogTestCtx(t))
	cmd.SetArgs([]string{"my-solution", "--file", "sbom.json", "--type", "application/spdx+json"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "version required")
}

func TestCommandAttach_FileFlagShorthand(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandAttach(cliParams, ioStreams, "scafctl/catalog")

	f := cmd.Flags().ShorthandLookup("f")
	require.NotNil(t, f, "shorthand -f should exist")
	assert.Equal(t, "file", f.Name)
}

func TestCommandAttach_TypeFlagShorthand(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandAttach(cliParams, ioStreams, "scafctl/catalog")

	f := cmd.Flags().ShorthandLookup("t")
	require.NotNil(t, f, "shorthand -t should exist")
	assert.Equal(t, "type", f.Name)
}

func TestCommandAttach_CatalogFlagShorthand(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandAttach(cliParams, ioStreams, "scafctl/catalog")

	f := cmd.Flags().ShorthandLookup("c")
	require.NotNil(t, f, "shorthand -c should exist")
	assert.Equal(t, "catalog", f.Name)
}

func TestCommandAttach_FileNotFound(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandAttach(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(newCatalogTestCtx(t))
	cmd.SetArgs([]string{"my-solution@1.0.0", "--file", "/nonexistent/file.json", "--type", "application/spdx+json", "--catalog", "ghcr.io/myorg"})

	err := cmd.Execute()
	require.Error(t, err)
}

func TestCommandAttach_KindAutoResolutionAndAmbiguity(t *testing.T) {
	t.Parallel()

	manifestDoc := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[{"mediaType":"application/octet-stream","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}]}`
	manifestDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifestDoc)))

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2" || r.URL.Path == "/v2/":
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/v2/org/providers/my-prov/manifests/1.0.0" ||
			r.URL.Path == "/v2/org/providers/my-prov/manifests/"+manifestDigest ||
			r.URL.Path == "/v2/org/solutions/shared/manifests/1.0.0" ||
			r.URL.Path == "/v2/org/solutions/shared/manifests/"+manifestDigest ||
			r.URL.Path == "/v2/org/providers/shared/manifests/1.0.0" ||
			r.URL.Path == "/v2/org/providers/shared/manifests/"+manifestDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", manifestDigest)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(manifestDoc)))
			_, _ = w.Write([]byte(manifestDoc))
		case strings.HasSuffix(r.URL.Path, "/blobs/uploads/") && r.Method == http.MethodPost:
			w.Header().Set("Location", r.URL.Path+"u1")
			w.WriteHeader(http.StatusAccepted)
		case strings.Contains(r.URL.Path, "/blobs/uploads/") && r.Method == http.MethodPut:
			w.Header().Set("Docker-Content-Digest", r.URL.Query().Get("digest"))
			w.WriteHeader(http.StatusCreated)
		case strings.Contains(r.URL.Path, "/blobs/sha256:") && r.Method == http.MethodHead:
			http.NotFound(w, r)
		case strings.Contains(r.URL.Path, "/manifests/") && r.Method == http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Docker-Content-Digest", fmt.Sprintf("sha256:%x", sha256.Sum256(body)))
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	sbomFile := filepath.Join(t.TempDir(), "sbom.spdx.json")
	require.NoError(t, os.WriteFile(sbomFile, []byte(`{"spdxVersion":"SPDX-2.3"}`), 0o600))

	host := strings.TrimPrefix(srv.URL, "https://")
	cfg := &appconfig.Config{
		Settings: appconfig.Settings{DefaultCatalog: "test-remote", DisableOfficialCatalog: true},
		Catalogs: []appconfig.CatalogConfig{
			{Name: "test-remote", Type: appconfig.CatalogTypeOCI, URL: "oci://" + host + "/org", Insecure: true},
		},
	}

	execAttach := func(args ...string) (string, error) {
		t.Helper()
		var buf bytes.Buffer
		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
		w := writer.New(ioStreams, cliParams)
		lgr := logr.Discard()
		ctx := appconfig.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr), cfg)

		cmd := CommandAttach(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		execErr := cmd.Execute()
		return buf.String(), execErr
	}

	// Auto-resolves provider kind when -k is omitted.
	outOK, err := execAttach("my-prov@1.0.0", "-f", sbomFile, "-t", "application/spdx+json", "-c", "test-remote")
	require.NoError(t, err)
	assert.Contains(t, outOK, "Attached application/spdx+json")

	// Ambiguous dual-kind fails closed without -k.
	outAmb, err := execAttach("shared@1.0.0", "-f", sbomFile, "-t", "application/spdx+json", "-c", "test-remote")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, outAmb, "matches multiple kinds (solution, provider)")

	// Missing artifact returns FileNotFound.
	_, errNotFound := execAttach("missing@1.0.0", "-f", sbomFile, "-t", "application/spdx+json", "-c", "test-remote")
	require.Error(t, errNotFound)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(errNotFound))

	// Remote reference conflicting with --kind returns InvalidInput.
	_, errConflict := execAttach(host+"/org/providers/my-prov@1.0.0", "-k", "solution", "-f", sbomFile, "-t", "application/spdx+json")
	require.Error(t, errConflict)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(errConflict))

	// Omitted -c must honor default catalog's insecure=false even when a sibling catalog on the same host has insecure=true.
	mixedCfg := &appconfig.Config{
		Settings: appconfig.Settings{DefaultCatalog: "prod-default", DisableOfficialCatalog: true},
		Catalogs: []appconfig.CatalogConfig{
			{Name: "dev-sibling", Type: appconfig.CatalogTypeOCI, URL: "oci://" + host + "/dev", Insecure: true},
			{Name: "prod-default", Type: appconfig.CatalogTypeOCI, URL: "oci://" + host + "/org", Insecure: false},
		},
	}
	var mixedBuf bytes.Buffer
	mixedIO := terminal.NewIOStreams(nil, &mixedBuf, &mixedBuf, false)
	mixedW := writer.New(mixedIO, settings.NewCliParams())
	lgr := logr.Discard()
	mixedCtx := appconfig.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), mixedW), &lgr), mixedCfg)
	cmdOmittedCat := CommandAttach(settings.NewCliParams(), mixedIO, "scafctl/catalog")
	cmdOmittedCat.SetContext(mixedCtx)
	cmdOmittedCat.SetArgs([]string{"my-prov@1.0.0", "-f", sbomFile, "-t", "application/spdx+json"})
	errTLS := cmdOmittedCat.Execute()
	require.Error(t, errTLS)
	assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(errTLS))
	assert.Contains(t, mixedBuf.String(), "certificate")
}

func BenchmarkCommandAttach(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandAttach(cliParams, ioStreams, "scafctl/catalog")
	}
}
