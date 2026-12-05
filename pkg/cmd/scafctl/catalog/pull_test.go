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
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	catalogpkg "github.com/oakwood-commons/scafctl/pkg/catalog"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandPull(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandPull(cliParams, ioStreams, "scafctl/catalog")

	require.NotNil(t, cmd)
	assert.Equal(t, "pull <reference>", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)

	embedderParams := settings.NewCliParams()
	embedderParams.BinaryName = "mycli"
	embedderCmd := CommandPull(embedderParams, ioStreams, "mycli/catalog")
	assert.Contains(t, embedderCmd.Long, "mycli catalog pull")
	assert.NotContains(t, embedderCmd.Long, "scafctl catalog pull")
}

func TestCommandPull_Flags(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandPull(cliParams, ioStreams, "scafctl/catalog")

	flagTests := []struct {
		name     string
		defValue string
	}{
		{"as", ""},
		{"force", "false"},
		{"dry-run", "false"},
		{"insecure", "false"},
		{"no-cache", "false"},
	}

	for _, tt := range flagTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := cmd.Flag(tt.name)
			require.NotNil(t, f, "flag %q should exist", tt.name)
			assert.Equal(t, tt.defValue, f.DefValue, "flag %q default value", tt.name)
		})
	}
}

func TestCommandPull_ForceFlagShorthand(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandPull(cliParams, ioStreams, "scafctl/catalog")

	force := cmd.PersistentFlags().Lookup("force")
	require.NotNil(t, force, "flag --force should exist")
	assert.Empty(t, force.Shorthand, "--force must not bind -f")
	assert.Nil(t, cmd.PersistentFlags().ShorthandLookup("f"), "shorthand -f must not be bound on catalog pull")
}

func TestCommandPull_RequiresExactlyOneArg(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandPull(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "accepts 1 arg(s)")
}

func TestCommandPull_InvalidReference(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandPull(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(newCatalogTestCtx(t))
	cmd.SetArgs([]string{"@@@not-a-valid-reference"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.ErrorIs(t, err, catalogpkg.ErrInvalidReference)
}

func TestCommandPull_NoCacheFlag(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandPull(cliParams, ioStreams, "scafctl/catalog")

	f := cmd.Flag("no-cache")
	require.NotNil(t, f, "no-cache flag should exist")
	assert.Equal(t, "false", f.DefValue)
	assert.NotEmpty(t, f.Deprecated, "no-cache flag should be marked deprecated")
}

func TestCommandPull_AsFlag(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandPull(cliParams, ioStreams, "scafctl/catalog")

	f := cmd.Flag("as")
	require.NotNil(t, f, "as flag should exist")
	assert.Equal(t, "", f.DefValue)
}

func TestCommandPull_ShortNameNoCatalog(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandPull(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(newCatalogTestCtx(t))
	// Short name without --catalog and no configured catalogs
	cmd.SetArgs([]string{"my-solution@1.0.0"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no remote catalogs configured")

	// Verify -c and -k are registered on local Flags(), not PersistentFlags()
	assert.NotNil(t, cmd.Flags().ShorthandLookup("c"))
	assert.NotNil(t, cmd.Flags().ShorthandLookup("k"))
	assert.Nil(t, cmd.PersistentFlags().Lookup("catalog"))
	assert.Nil(t, cmd.PersistentFlags().Lookup("kind"))
}

func TestRunPull_ValidatesVersionConstraintBeforeRemoteShape(t *testing.T) {
	t.Parallel()

	ctx := newCatalogTestCtx(t)
	err := runPull(ctx, &PullOptions{
		Reference:         "demo@1.0.0",
		VersionConstraint: "^2.0.0",
	})

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrVersionConstraintConflict)
}

func TestRunPull_RejectsInvalidKind(t *testing.T) {
	t.Parallel()

	ctx := newCatalogTestCtx(t)
	err := runPull(ctx, &PullOptions{
		Reference: "demo",
		Kind:      "not-a-kind",
	})

	require.Error(t, err)
	assert.ErrorIs(t, err, catalogpkg.ErrInvalidReference)
}

func TestRunPull_ValidatesTargetNameFromBuiltKind(t *testing.T) {
	t.Parallel()

	ctx := newCatalogTestCtx(t)
	err := runPull(ctx, &PullOptions{
		Reference:  "ghcr.io/myorg/scafctl/solutions/demo@1.0.0",
		TargetName: "renamed",
	})

	require.Error(t, err)
	var refErr *catalogpkg.InvalidReferenceError
	require.ErrorAs(t, err, &refErr)
	assert.Equal(t, "renamed", refErr.Input)
}

func TestValidate_TargetName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		opts    *PullOptions
		wantErr error
	}{
		{
			name: "versioned target name is allowed",
			opts: &PullOptions{
				Reference:  "demo@1.0.0",
				Kind:       "solution",
				TargetName: "renamed@2.0.0",
			},
		},
		{
			name: "bare target name is rejected",
			opts: &PullOptions{
				Reference:  "demo@1.0.0",
				Kind:       "solution",
				TargetName: "renamed",
			},
			wantErr: catalogpkg.ErrInvalidReference,
		},
		{
			name: "digest target name is rejected",
			opts: &PullOptions{
				Reference:  "demo@1.0.0",
				Kind:       "solution",
				TargetName: "renamed@sha256:abc",
			},
			wantErr: catalogpkg.ErrInvalidReference,
		},
		{
			name: "missing kind is rejected when validating as",
			opts: &PullOptions{
				Reference:  "demo@1.0.0",
				TargetName: "renamed@2.0.0",
			},
			wantErr: catalogpkg.ErrInvalidReference,
		},
		{
			name: "remote reference is rejected for kind subcommands",
			opts: &PullOptions{
				Reference: "ghcr.io/myorg/scafctl/solutions/demo@1.0.0",
				Kind:      "solution",
			},
			wantErr: catalogpkg.ErrInvalidReference,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := Validate(tt.opts)
			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}

			require.Error(t, err)
			assert.ErrorIs(t, err, tt.wantErr)

			var refErr *catalogpkg.InvalidReferenceError
			assert.ErrorAs(t, err, &refErr)
		})
	}
}

func TestWritePullDryRun(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(context.Background(), w)
	ref := catalogpkg.Reference{
		Kind:    catalogpkg.ArtifactKindSolution,
		Name:    "demo",
		Version: semver.MustParse("1.2.3"),
	}

	require.NoError(t, writePullDryRun(ctx, w, &PullOptions{TargetName: "renamed@2.0.0"}, ref, "ghcr.io", "myorg/scafctl"))

	output := outBuf.String() + errBuf.String()
	assert.Contains(t, output, "Would pull demo@1.2.3 from ghcr.io/myorg/scafctl/solutions/demo to local catalog as renamed@2.0.0")
	assert.NotContains(t, output, "[skeleton]")
}

func TestHandlePullCopyError_Exists(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, settings.NewCliParams())
	err := handlePullCopyError(w, &catalogpkg.ArtifactExistsError{
		Reference: catalogpkg.Reference{Name: "demo"},
		Catalog:   catalogpkg.LocalCatalogName,
	})

	require.Error(t, err)
	assert.Contains(t, errBuf.String(), "artifact already exists locally")
	assert.True(t, catalogpkg.IsExists(err))
}

func TestHandlePullCopyError_Generic(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, settings.NewCliParams())
	err := handlePullCopyError(w, assert.AnError)

	require.Error(t, err)
	assert.Contains(t, errBuf.String(), "failed to pull artifact")
	assert.False(t, catalogpkg.IsExists(err))
}

func TestCommandPull_ShortReferenceChainAndDryRun(t *testing.T) {
	t.Parallel()

	manifestDoc := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/json","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2},"layers":[{"mediaType":"application/octet-stream","digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a","size":2}]}`
	manifestDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifestDoc)))

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2", "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/org/providers/exec/tags/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"org/providers/exec","tags":["0.4.0","0.5.0"]}`))
		case "/v2/org/providers/exec/manifests/0.4.0", "/v2/org/providers/exec/manifests/0.5.0", "/v2/org/providers/exec/manifests/" + manifestDigest:
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", manifestDigest)
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(manifestDoc)))
			_, _ = w.Write([]byte(manifestDoc))
		case "/v2/org/solutions/multi/tags/list", "/v2/org/providers/multi/tags/list":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"multi","tags":["1.0.0"]}`))
		case "/v2/org/solutions/multi/manifests/1.0.0", "/v2/org/providers/multi/manifests/1.0.0",
			"/v2/org/solutions/multi/manifests/" + manifestDigest, "/v2/org/providers/multi/manifests/" + manifestDigest,
			"/v2/org/kindless-app/manifests/1.0.0", "/v2/org/kindless-app/manifests/" + manifestDigest:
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
		Settings: appconfig.Settings{DefaultCatalog: "dead-default"},
		Catalogs: []appconfig.CatalogConfig{
			{Name: "dead-default", Type: appconfig.CatalogTypeOCI, URL: "oci://127.0.0.1:1/dead", Insecure: true},
			{Name: appconfig.CatalogNameOfficial, Type: appconfig.CatalogTypeOCI, URL: "oci://" + host + "/org", Insecure: true},
		},
	}

	execPull := func(args ...string) (string, error) {
		t.Helper()
		var buf bytes.Buffer
		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
		w := writer.New(ioStreams, cliParams)
		lgr := logr.Discard()
		ctx := appconfig.WithConfig(logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr), cfg)

		cmd := CommandPull(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return buf.String(), err
	}

	// Short-ref pull across fallback chain resolves latest provider version in dry-run.
	outChain, err := execPull("exec", "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, outChain, "Would pull exec@0.5.0")
	assert.Contains(t, outChain, "/org/providers/exec")

	// Explicit -c with --version constraint resolves constrained version.
	outExplicit, err := execPull("exec", "-c", "official", "--version", "<0.5.0", "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, outExplicit, "Would pull exec@0.4.0")

	// Ambiguous dual-kind artifact fails closed without --kind, then succeeds with -k provider.
	outAmb, err := execPull("multi", "--dry-run")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, outAmb, "matches multiple kinds (solution, provider)")

	outDisamb, err := execPull("multi", "-k", "provider", "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, outDisamb, "/org/providers/multi")

	// Constraint mismatch when versions exist reports constraint mismatch instead of generic not-found (both kindless and single-kind).
	outNoConstraintMatch, errNoMatch := execPull("exec", "--version", ">=9.0.0", "--dry-run")
	require.Error(t, errNoMatch)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(errNoMatch))
	assert.Contains(t, outNoConstraintMatch, `no versions of "exec" match constraint ">=9.0.0"`)

	outSingleKindNoMatch, errSingleNoMatch := execPull("exec", "-k", "provider", "-c", "official", "--version", ">=9.0.0", "--dry-run")
	require.Error(t, errSingleNoMatch)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(errSingleNoMatch))
	assert.Contains(t, outSingleKindNoMatch, `no versions of "exec" match constraint ">=9.0.0"`)

	// Docker-style kindless full remote reference falls back cleanly without /<plural-kind>/ prefix.
	outKindlessRemote, errKindless := execPull(host+"/org/kindless-app@1.0.0", "--dry-run")
	require.NoError(t, errKindless)
	assert.Contains(t, outKindlessRemote, "Would pull kindless-app@1.0.0")

	// Missing artifact across chain returns FileNotFound.
	_, errMissing := execPull("nonexistent-xyz", "--dry-run")
	require.Error(t, errMissing)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(errMissing))
}

func BenchmarkCommandPull(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandPull(cliParams, ioStreams, "scafctl/catalog")
	}
}
