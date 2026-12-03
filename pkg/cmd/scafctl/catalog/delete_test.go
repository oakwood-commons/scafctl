// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandDelete(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")

	require.NotNil(t, cmd)
	assert.Equal(t, "delete <reference>", cmd.Use)
	assert.Contains(t, cmd.Aliases, "rm")
	assert.Contains(t, cmd.Aliases, "remove")
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
}

func TestCommandDelete_Flags(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")

	flagTests := []struct {
		name      string
		shorthand string
	}{
		{"all", ""},
		{"yes", "y"},
	}

	for _, tt := range flagTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := cmd.Flags().Lookup(tt.name)
			require.NotNil(t, f, "flag %q should exist", tt.name)
			assert.Equal(t, tt.shorthand, f.Shorthand)
		})
	}
	assert.Nil(t, cmd.Flags().Lookup("force"), "--force must be removed from catalog delete")
}

func TestCommandDelete_PersistentFlags(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")

	for _, name := range []string{"dry-run", "insecure"} {
		flag := cmd.PersistentFlags().Lookup(name)
		require.NotNil(t, flag, "persistent flag %q should exist", name)
	}
}

// Root delete registers --catalog, --kind, and --origin on local Flags() (never
// PersistentFlags()) so kind subcommands do not collide on shorthands.
func TestCommandDelete_RootAndKindFlagSplit(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")

	rootCat := cmd.Flags().Lookup("catalog")
	require.NotNil(t, rootCat)
	assert.Equal(t, "c", rootCat.Shorthand)
	rootKind := cmd.Flags().Lookup("kind")
	require.NotNil(t, rootKind)
	assert.Equal(t, "k", rootKind.Shorthand)
	assert.NotNil(t, cmd.Flags().Lookup("origin"))
	assert.Nil(t, cmd.PersistentFlags().Lookup("catalog"))
	assert.Nil(t, cmd.PersistentFlags().Lookup("kind"))
	assert.NotNil(t, cmd.PersistentFlags().Lookup("dry-run"))
	assert.NotNil(t, cmd.PersistentFlags().Lookup("insecure"))

	sub, _, err := cmd.Find([]string{"solution"})
	require.NoError(t, err)
	assert.NotNil(t, sub.Flags().Lookup("catalog"))
	assert.NotNil(t, sub.Flags().Lookup("origin"))
	assert.NotNil(t, sub.InheritedFlags().Lookup("dry-run"))
	assert.NotNil(t, sub.InheritedFlags().Lookup("insecure"))
	assert.Nil(t, sub.Flags().Lookup("force"))
	assert.Nil(t, sub.Flags().Lookup("yes"))
	assert.Nil(t, sub.Flags().Lookup("all"))
	c := sub.Flags().ShorthandLookup("c")
	require.NotNil(t, c, "shorthand -c should exist on kind commands")
	assert.Equal(t, "catalog", c.Name)
}

func TestCommandDelete_RequiresExactlyOneArg(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	ctx, out := newCapturingCtx(t)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requires exactly 1 argument")
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	// The entry point does not print errors carrying an exit code.
	assert.Contains(t, out.String(), "requires exactly 1 argument")
}

func TestCommandDelete_ShortReferenceTargetsLocalCatalogAndFailsClosedOnAmbiguousKind(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataDir)

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	ctx, out := newCapturingCtx(t)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"my-solution@1.0.0"})

	// Missing in local catalog returns FileNotFound without touching any remote.
	err := cmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
	assert.Contains(t, out.String(), "not found in local catalog")

	// Seed dual-kind "github@1.0.0" in local catalog and verify root delete fails closed without --kind.
	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	seedLocal(t, localCat, catalog.ArtifactKindProvider, "github", "1.0.0", "")
	seedLocal(t, localCat, catalog.ArtifactKindAuthHandler, "github", "1.0.0", "")

	cmdAmb := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	ctxAmb, outAmb := newCapturingCtx(t)
	cmdAmb.SetContext(ctxAmb)
	cmdAmb.SetArgs([]string{"github@1.0.0"})
	errAmb := cmdAmb.Execute()
	require.Error(t, errAmb)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(errAmb))
	assert.Contains(t, outAmb.String(), "matches multiple kinds (provider, auth-handler) in local catalog; specify --kind")

	// Passing -k provider deletes only provider/github@1.0.0 from local catalog.
	cmdDisamb := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	ctxDisamb, outDisamb := newCapturingCtx(t)
	cmdDisamb.SetContext(ctxDisamb)
	cmdDisamb.SetArgs([]string{"github@1.0.0", "-k", "provider"})
	require.NoError(t, cmdDisamb.Execute())
	assert.Contains(t, outDisamb.String(), "Deleted github@1.0.0 from local catalog")
}

func TestCommandDelete_RemoteReferenceVersionRequired(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(newCatalogTestCtx(t))
	cmd.SetArgs([]string{"ghcr.io/myorg/scafctl/solutions/my-solution"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "version required")
}

func TestCommandDelete_RemoteReferenceDryRun(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(newCatalogTestCtx(t))
	cmd.SetArgs([]string{"ghcr.io/myorg/scafctl/solutions/my-solution@1.0.0", "--dry-run"})

	require.NoError(t, cmd.Execute())
}

func TestCommandDelete_CustomBinaryName(t *testing.T) {
	t.Parallel()

	custom := settings.NewCliParams()
	custom.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(custom, ioStreams, "mycli/catalog")

	assert.Contains(t, cmd.Long, "mycli catalog delete")
	assert.NotContains(t, cmd.Long, "scafctl catalog delete")
}

func TestBuildDeleteRemoteReference(t *testing.T) {
	t.Parallel()

	build, err := buildDeleteRemoteReference(newCatalogTestCtx(t), &DeleteOptions{
		Reference: "ghcr.io/myorg/scafctl/solutions/my-solution@1.0.0",
	})

	require.NoError(t, err)
	assert.Equal(t, "my-solution", build.Reference.Name)
	assert.Equal(t, "ghcr.io", build.Registry)
	assert.NotEmpty(t, build.Repository)
	assert.Equal(t, catalog.SourceAny, build.Source.Kind)
}

func TestBuildDeleteRemoteReference_Invalid(t *testing.T) {
	t.Parallel()

	_, err := buildDeleteRemoteReference(newCatalogTestCtx(t), &DeleteOptions{Reference: "not a reference"})

	require.Error(t, err)
}

func TestCommandDelete_ValidationFailureExitCode(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(newCatalogTestCtx(t))
	cmd.SetArgs([]string{"my-solution"})

	err := cmd.Execute()

	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
}

func TestCommandDelete_AllFlag(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(newCatalogTestCtx(t))
	cmd.SetArgs([]string{"--all", "--yes"})

	err := cmd.Execute()
	require.NoError(t, err)

	// Without --yes on non-TTY, --all fails even when --quiet is set.
	quietParams := settings.NewCliParams()
	quietParams.IsQuiet = true
	quietStreams, _, errBuf := terminal.NewTestIOStreams()
	quietCmd := CommandDelete(quietParams, quietStreams, "scafctl/catalog")
	w := writer.New(quietStreams, quietParams)
	lgr := logr.Discard()
	quietCmd.SetContext(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr))
	quietCmd.SetArgs([]string{"--all"})
	quietErr := quietCmd.Execute()
	require.Error(t, quietErr)
	assert.Contains(t, errBuf.String(), "pass --yes (-y) to confirm")
}

func TestCommandDelete_AllWithArgs(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	ctx, out := newCapturingCtx(t)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"--all", "my-solution@1.0.0"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--all cannot be used with positional arguments")
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, out.String(), "--all cannot be used with positional arguments")
}

func TestCommandDelete_AllWithOrigin(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	ctx, out := newCapturingCtx(t)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"--all", "--origin", "built", "--yes"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, out.String(), "--all cannot be used with --origin")
}

func TestRunDeleteAll_EmptyCatalog(t *testing.T) {
	// Set XDG_DATA_HOME to a temp dir so NewLocalCatalog creates an empty catalog
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	ctx := newCatalogTestCtx(t)

	err := runDeleteAll(ctx, &DeleteOptions{Yes: true, CliParams: settings.NewCliParams()})
	require.NoError(t, err)
}

func TestRunDeleteAll_DryRun(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	ctx := newCatalogTestCtx(t)

	err := runDeleteAll(ctx, &DeleteOptions{DryRun: true, Yes: true, CliParams: settings.NewCliParams()})
	require.NoError(t, err)
}

func TestCommandDelete_ExplicitRemoteCatalogAndAmbiguity(t *testing.T) {
	t.Parallel()

	manifestDoc := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[{"mediaType":"application/octet-stream","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}]}`
	manifestDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifestDoc)))
	var deleteCount atomic.Int32

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleteCount.Add(1)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		switch r.URL.Path {
		case "/v2", "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/org/providers/my-prov/manifests/1.0.0",
			"/v2/org/providers/my-prov/manifests/" + manifestDigest,
			"/v2/org/solutions/shared/manifests/1.0.0",
			"/v2/org/solutions/shared/manifests/" + manifestDigest,
			"/v2/org/providers/shared/manifests/1.0.0",
			"/v2/org/providers/shared/manifests/" + manifestDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", manifestDigest)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(manifestDoc)))
			_, _ = w.Write([]byte(manifestDoc))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	host := strings.TrimPrefix(srv.URL, "https://")
	cfg := &appconfig.Config{
		Catalogs: []appconfig.CatalogConfig{
			{Name: "test-remote", Type: appconfig.CatalogTypeOCI, URL: "oci://" + host + "/org", Insecure: true},
		},
	}

	execDelete := func(args ...string) (string, error) {
		t.Helper()
		var buf bytes.Buffer
		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
		w := writer.New(ioStreams, cliParams)
		lgr := logr.Discard()
		ctx := appconfig.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr), cfg)

		cmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		execErr := cmd.Execute()
		return buf.String(), execErr
	}

	// Dry-run resolves provider kind on remote without issuing HTTP DELETE.
	outDry, err := execDelete("my-prov@1.0.0", "-c", "test-remote", "--dry-run")
	require.NoError(t, err)
	assert.Equal(t, int32(0), deleteCount.Load())
	assert.Contains(t, outDry, "Would delete my-prov@1.0.0")

	// Ambiguous dual-kind on remote fails closed with zero HTTP DELETE calls.
	outAmb, err := execDelete("shared@1.0.0", "-c", "test-remote")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Equal(t, int32(0), deleteCount.Load())
	assert.Contains(t, outAmb, "matches multiple kinds (solution, provider)")

	// Missing remote artifact returns FileNotFound.
	_, errMissing := execDelete("missing@1.0.0", "-c", "test-remote")
	require.Error(t, errMissing)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(errMissing))

	// Real delete with explicit -c deletes from remote registry.
	outDel, err := execDelete("my-prov@1.0.0", "-c", "test-remote")
	require.NoError(t, err)
	assert.GreaterOrEqual(t, deleteCount.Load(), int32(1))
	assert.Contains(t, outDel, "Deleted my-prov@1.0.0 from remote registry")
}

func BenchmarkLooksLikeRemoteReference(b *testing.B) {
	refs := []string{
		"my-solution@1.0.0",
		"ghcr.io/myorg/scafctl/solutions/my-solution@1.0.0",
		"localhost:5000/solutions/my-solution",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, ref := range refs {
			looksLikeRemoteReference(ref)
		}
	}
}

func BenchmarkCommandDelete(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandDelete(cliParams, ioStreams, "scafctl/catalog")
	}
}
