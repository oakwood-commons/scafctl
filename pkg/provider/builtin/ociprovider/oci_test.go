// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package ociprovider

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupRegistry(t *testing.T) (*httptest.Server, *OCIProvider) {
	t.Helper()
	reg := registry.New()
	srv := httptest.NewServer(reg)
	t.Cleanup(srv.Close)
	return srv, New()
}

func pushRandomImage(t *testing.T, srv *httptest.Server, repoTag string) {
	t.Helper()
	ref, err := name.ParseReference(fmt.Sprintf("%s/%s", srv.Listener.Addr().String(), repoTag))
	require.NoError(t, err)

	img, err := random.Image(256, 1)
	require.NoError(t, err)

	require.NoError(t, remote.Write(ref, img))
}

func pushRandomImageWithPlatform(t *testing.T, srv *httptest.Server, repoTag, arch string) {
	t.Helper()
	ref, err := name.ParseReference(fmt.Sprintf("%s/%s", srv.Listener.Addr().String(), repoTag))
	require.NoError(t, err)

	img, err := random.Image(256, 1)
	require.NoError(t, err)

	cfg, err := img.ConfigFile()
	require.NoError(t, err)
	cfg.OS = "linux"
	cfg.Architecture = arch
	img, err = mutate.ConfigFile(img, cfg)
	require.NoError(t, err)

	require.NoError(t, remote.Write(ref, img))
}

func createAndPushMultiArchIndex(t *testing.T, refStr string) {
	t.Helper()
	amd64Img, err := random.Image(256, 1)
	require.NoError(t, err)
	amd64CF, err := amd64Img.ConfigFile()
	require.NoError(t, err)
	amd64CF = amd64CF.DeepCopy()
	amd64CF.OS = "linux"
	amd64CF.Architecture = "amd64"
	amd64CF.Config.Env = []string{"ARCH=amd64"}
	amd64Img, err = mutate.ConfigFile(amd64Img, amd64CF)
	require.NoError(t, err)

	arm64Img, err := random.Image(256, 1)
	require.NoError(t, err)
	arm64CF, err := arm64Img.ConfigFile()
	require.NoError(t, err)
	arm64CF = arm64CF.DeepCopy()
	arm64CF.OS = "linux"
	arm64CF.Architecture = "arm64"
	arm64CF.Config.Env = []string{"ARCH=arm64"}
	arm64Img, err = mutate.ConfigFile(arm64Img, arm64CF)
	require.NoError(t, err)

	idx := mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{
			Add: amd64Img,
			Descriptor: v1.Descriptor{
				Platform: &v1.Platform{OS: "linux", Architecture: "amd64"},
			},
		},
		mutate.IndexAddendum{
			Add: arm64Img,
			Descriptor: v1.Descriptor{
				Platform: &v1.Platform{OS: "linux", Architecture: "arm64"},
			},
		},
	)
	idx = mutate.IndexMediaType(idx, types.OCIImageIndex)

	ref, err := name.ParseReference(refStr)
	require.NoError(t, err)
	require.NoError(t, remote.WriteIndex(ref, idx))
}

func openOutputTar(t *testing.T, path string) v1.Image {
	t.Helper()
	img, err := tarball.ImageFromPath(path, nil)
	require.NoError(t, err)
	return img
}

func createTestTar(t *testing.T, tarPath, filePath string) {
	t.Helper()
	f, err := os.Create(tarPath)
	require.NoError(t, err)
	defer f.Close()

	tw := tar.NewWriter(f)
	content := []byte("hello from layer\n")
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name: filePath,
		Size: int64(len(content)),
		Mode: 0o644,
	}))
	_, err = tw.Write(content)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
}

func readLastLayerHeader(t *testing.T, outputPath string) *tar.Header {
	t.Helper()
	img := openOutputTar(t, outputPath)
	layers, err := img.Layers()
	require.NoError(t, err)
	require.NotEmpty(t, layers)

	rc, err := layers[len(layers)-1].Uncompressed()
	require.NoError(t, err)
	defer rc.Close()

	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		if hdr.Typeflag == tar.TypeReg {
			return hdr
		}
	}
	t.Fatal("expected regular file entry in last layer")
	return nil
}

func TestDescriptor_AndContract(t *testing.T) {
	p := New()
	desc := p.Descriptor()
	require.NotNil(t, desc)
	assert.Equal(t, ProviderName, desc.Name)
	assert.Equal(t, "OCI Image Provider", desc.DisplayName)
	assert.NotEmpty(t, desc.Description)
	assert.NotNil(t, desc.Schema)
	assert.Equal(t, []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction}, desc.Capabilities)
	assert.Contains(t, desc.SensitiveFields, "password")
	assert.True(t, p.UsesDynamicHostCredentials())
	for _, capName := range desc.Capabilities {
		assert.Contains(t, desc.OutputSchemas, capName, "OutputSchemas must include capability %s", capName)
	}
	require.NoError(t, provider.ValidateDescriptor(desc))
}

func TestExecute_ValidationAndErrors(t *testing.T) {
	p := New()
	ctx := context.Background()

	t.Run("non-map input", func(t *testing.T) {
		_, err := p.Execute(ctx, "bad")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expected map[string]any")
	})

	t.Run("nil input", func(t *testing.T) {
		_, err := p.Execute(ctx, nil)
		require.Error(t, err)
	})

	t.Run("missing operation", func(t *testing.T) {
		_, err := p.Execute(ctx, map[string]any{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "operation")
	})

	t.Run("unknown operation", func(t *testing.T) {
		_, err := p.Execute(ctx, map[string]any{"operation": "bogus"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unknown operation")
	})

	t.Run("missing required fields per operation", func(t *testing.T) {
		cases := []struct {
			op    string
			input map[string]any
			want  string
		}{
			{OpDigest, map[string]any{"operation": OpDigest}, "ref"},
			{OpManifest, map[string]any{"operation": OpManifest}, "ref"},
			{OpLs, map[string]any{"operation": OpLs}, "repository"},
			{OpCatalog, map[string]any{"operation": OpCatalog}, "registry"},
			{OpPull, map[string]any{"operation": OpPull, "ref": "r"}, "path"},
			{OpPush, map[string]any{"operation": OpPush, "ref": "r"}, "path"},
			{OpCopy, map[string]any{"operation": OpCopy, "src": "a"}, "dst"},
			{OpAppend, map[string]any{"operation": OpAppend, "ref": "r"}, "layers"},
			{OpMutate, map[string]any{"operation": OpMutate, "ref": "r"}, "mutate requires at least one of:"},
			{OpConfig, map[string]any{"operation": OpConfig}, "ref"},
			{OpTag, map[string]any{"operation": OpTag, "ref": "r"}, "tag"},
			{OpValidate, map[string]any{"operation": OpValidate}, "ref"},
			{OpBlob, map[string]any{"operation": OpBlob, "ref": "r"}, "digest"},
			{OpExport, map[string]any{"operation": OpExport, "ref": "r"}, "path"},
			{OpRebase, map[string]any{"operation": OpRebase, "ref": "r"}, "old_base"},
			{OpRebase, map[string]any{"operation": OpRebase, "ref": "r", "old_base": "o"}, "new_base"},
			{OpIndex, map[string]any{"operation": OpIndex, "ref": "r"}, "manifests"},
		}
		for _, tc := range cases {
			_, err := p.Execute(ctx, tc.input)
			require.Error(t, err, "op %s", tc.op)
			assert.Contains(t, err.Error(), tc.want, "op %s", tc.op)
		}
	})
}

func TestExecute_SecretRedaction(t *testing.T) {
	tracker := redact.NewTracker()
	ctx := redact.WithTracker(context.Background(), tracker)
	p := New(WithSettings(Settings{
		Registry: "registry.invalid:5000",
		Username: "user",
		Password: "super-secret-password-value",
	}))

	_, err := p.Execute(ctx, map[string]any{
		"operation": OpDigest,
		"ref":       "registry.invalid:5000/ns/app:v1",
	})
	require.Error(t, err)
	assert.Equal(t, "[REDACTED]", tracker.RedactString("super-secret-password-value"))
}

func TestExecute_DryRunAndWhatIf(t *testing.T) {
	p := New()
	desc := p.Descriptor()

	tests := []struct {
		name  string
		input map[string]any
		want  string
	}{
		{"digest", map[string]any{"operation": OpDigest, "ref": "ghcr.io/org/app:v1"}, "Would get digest for ghcr.io/org/app:v1"},
		{"manifest", map[string]any{"operation": OpManifest, "ref": "ghcr.io/org/app:v1"}, "Would get manifest for ghcr.io/org/app:v1"},
		{"ls", map[string]any{"operation": OpLs, "repository": "ghcr.io/org/app"}, "Would list tags in ghcr.io/org/app"},
		{"catalog", map[string]any{"operation": OpCatalog, "registry": "ghcr.io"}, "Would list repositories in ghcr.io"},
		{"pull", map[string]any{"operation": OpPull, "ref": "ghcr.io/org/app:v1", "path": "out.tar"}, "Would pull ghcr.io/org/app:v1 to out.tar"},
		{"push", map[string]any{"operation": OpPush, "ref": "ghcr.io/org/app:v1", "path": "in.tar"}, "Would push ghcr.io/org/app:v1 from in.tar"},
		{"push-artifact", map[string]any{"operation": OpPushArtifact, "ref": "ghcr.io/org/art:v1", "artifact_type": "application/vnd.example", "artifact_layers": []any{map[string]any{"path": "a.txt", "media_type": "text/plain"}}}, "Would push OCI 1.1 artifact to ghcr.io/org/art:v1 (artifactType application/vnd.example, 1 raw layer(s))"},
		{"copy", map[string]any{"operation": OpCopy, "src": "a.io/x:1", "dst": "b.io/x:1", "skipIfExists": true, "preserveReferrers": true}, "Would copy a.io/x:1 to b.io/x:1 (full content, blobs first), skipping if destination digest already matches, preserving referrers/signatures"},
		{"append without dst", map[string]any{"operation": OpAppend, "ref": "ghcr.io/org/app:v1", "layer_root": "app"}, "Would append layer(s) to ghcr.io/org/app:v1 (layer_root: app)"},
		{"append with output", map[string]any{"operation": OpAppend, "ref": "ghcr.io/org/app:v1", "output": "out.tar"}, "Would append layer(s) to ghcr.io/org/app:v1 -> out.tar"},
		{"mutate with dst", map[string]any{"operation": OpMutate, "ref": "ghcr.io/org/app:v1", "dst": "ghcr.io/org/app:v2", "layers": []any{"a.tar"}}, "Would mutate (append 1 layer(s)) ghcr.io/org/app:v1 -> ghcr.io/org/app:v2"},
		{"mutate with output", map[string]any{"operation": OpMutate, "ref": "ghcr.io/org/app:v1", "output": "dist/image.tar"}, "Would mutate ghcr.io/org/app:v1 -> dist/image.tar"},
		{"config", map[string]any{"operation": OpConfig, "ref": "ghcr.io/org/app:v1"}, "Would get config for ghcr.io/org/app:v1"},
		{"tag", map[string]any{"operation": OpTag, "ref": "ghcr.io/org/app:v1", "tag": "v2"}, "Would tag ghcr.io/org/app:v1 as v2"},
		{"index", map[string]any{"operation": OpIndex, "ref": "ghcr.io/org/app:v1", "manifests": []any{map[string]any{"ref": "a"}, map[string]any{"ref": "b"}}}, "Would create multi-arch index ghcr.io/org/app:v1 with 2 manifest(s)"},
		{"validate", map[string]any{"operation": OpValidate, "ref": "ghcr.io/org/app:v1"}, "Would validate image integrity for ghcr.io/org/app:v1"},
		{"blob", map[string]any{"operation": OpBlob, "ref": "ghcr.io/org/app:v1", "digest": "sha256:abc"}, "Would read blob sha256:abc from ghcr.io/org/app:v1"},
		{"export", map[string]any{"operation": OpExport, "ref": "ghcr.io/org/app:v1", "path": "fs.tar"}, "Would export filesystem of ghcr.io/org/app:v1 to fs.tar"},
		{"flatten", map[string]any{"operation": OpFlatten, "ref": "ghcr.io/org/app:v1"}, "Would flatten ghcr.io/org/app:v1 into a single layer"},
		{"rebase", map[string]any{"operation": OpRebase, "ref": "ghcr.io/org/app:v1", "old_base": "b:1", "new_base": "b:2"}, "Would rebase ghcr.io/org/app:v1 from b:1 onto b:2"},
		{"delete", map[string]any{"operation": OpDelete, "ref": "ghcr.io/org/app:v1"}, "Would delete ghcr.io/org/app:v1 from registry"},
	}

	for _, tt := range tests {
		t.Run("whatif_"+tt.name, func(t *testing.T) {
			msg, err := desc.WhatIf(context.Background(), tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.want, msg)
		})
	}

	t.Run("whatif mutate with tag but no dst", func(t *testing.T) {
		msg, err := desc.WhatIf(context.Background(), map[string]any{
			"operation": OpMutate,
			"ref":       "ghcr.io/org/app:v1",
			"tag":       "v2",
		})
		require.NoError(t, err)
		assert.Contains(t, msg, "use \"dst\" instead")
	})

	t.Run("dry run executes without network", func(t *testing.T) {
		ctx := provider.WithDryRun(context.Background(), true)
		out, err := p.Execute(ctx, map[string]any{
			"operation": OpPush,
			"ref":       "registry.invalid:5000/ns/app:v1",
			"path":      "image.tar",
		})
		require.NoError(t, err)
		assert.Equal(t, true, out.Metadata["dryRun"])
		assert.Contains(t, out.Metadata["whatIf"], "Would push")
		data := out.Data.(map[string]any)
		assert.Equal(t, true, data["success"])
	})

	t.Run("dry run rejects unknown op", func(t *testing.T) {
		ctx := provider.WithDryRun(context.Background(), true)
		_, err := p.Execute(ctx, map[string]any{"operation": "nope"})
		require.Error(t, err)
	})
}

func TestDigestManifestLsCatalog(t *testing.T) {
	srv, p := setupRegistry(t)
	pushRandomImage(t, srv, "org1/app:v1")
	pushRandomImage(t, srv, "org1/app:v2")
	pushRandomImage(t, srv, "org2/other:latest")

	ctx := context.Background()
	host := srv.Listener.Addr().String()

	digOut, err := p.Execute(ctx, map[string]any{"operation": OpDigest, "ref": host + "/org1/app:v1"})
	require.NoError(t, err)
	digData := digOut.Data.(map[string]any)
	assert.True(t, strings.HasPrefix(digData["digest"].(string), "sha256:"))
	assert.Greater(t, digData["size"].(int64), int64(0))

	manOut, err := p.Execute(ctx, map[string]any{"operation": OpManifest, "ref": host + "/org1/app:v1"})
	require.NoError(t, err)
	assert.Contains(t, manOut.Data.(map[string]any)["manifest"], "layers")

	lsOut, err := p.Execute(ctx, map[string]any{"operation": OpLs, "repository": host + "/org1/app"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"v1", "v2"}, lsOut.Data.(map[string]any)["tags"])

	catOut, err := p.Execute(ctx, map[string]any{"operation": OpCatalog, "registry": host})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(catOut.Data.(map[string]any)["repositories"].([]string)), 2)
}

func TestPullPushDelete(t *testing.T) {
	srv, p := setupRegistry(t)
	pushRandomImage(t, srv, "org/app:v1")

	ctx := context.Background()
	host := srv.Listener.Addr().String()
	tarPath := filepath.Join(t.TempDir(), "pulled.tar")

	pullOut, err := p.Execute(ctx, map[string]any{
		"operation": OpPull,
		"ref":       host + "/org/app:v1",
		"path":      tarPath,
	})
	require.NoError(t, err)
	assert.Equal(t, tarPath, pullOut.Data.(map[string]any)["path"])
	assert.FileExists(t, tarPath)

	pushOut, err := p.Execute(ctx, map[string]any{
		"operation": OpPush,
		"ref":       host + "/org/repush:v2",
		"path":      tarPath,
	})
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(pushOut.Data.(map[string]any)["digest"].(string), "sha256:"))

	delOut, err := p.Execute(ctx, map[string]any{
		"operation": OpDelete,
		"ref":       host + "/org/repush:v2",
	})
	require.NoError(t, err)
	assert.Equal(t, true, delOut.Data.(map[string]any)["success"])
}

func TestAppendAndMutate_RemoteAndTarball(t *testing.T) {
	srv, p := setupRegistry(t)
	pushRandomImage(t, srv, "org/app:v1")

	ctx := context.Background()
	host := srv.Listener.Addr().String()
	tmpDir := t.TempDir()
	tarFile := filepath.Join(tmpDir, "layer.tar")
	createTestTar(t, tarFile, "etc/hello.txt")

	t.Run("append remote layer and directory", func(t *testing.T) {
		dirLayer := filepath.Join(tmpDir, "dirlayer")
		require.NoError(t, os.MkdirAll(filepath.Join(dirLayer, "sub"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dirLayer, "sub", "data.txt"), []byte("dir"), 0o600))

		out, err := p.Execute(ctx, map[string]any{
			"operation": OpAppend,
			"ref":       host + "/org/app:v1",
			"dst":       host + "/org/app:v1-appended",
			"layers":    []any{tarFile, dirLayer},
		})
		require.NoError(t, err)
		assert.Equal(t, host+"/org/app:v1-appended", out.Data.(map[string]any)["ref"])
	})

	t.Run("append from scratch to output tarball with layer_root and layer_mode", func(t *testing.T) {
		rawFile := filepath.Join(tmpDir, "server")
		require.NoError(t, os.WriteFile(rawFile, []byte("bin"), 0o600))
		outTar := filepath.Join(tmpDir, "scratch-append.tar")

		out, err := p.Execute(ctx, map[string]any{
			"operation":  OpAppend,
			"ref":        "scratch",
			"dst":        "ghcr.io/example/app-server:v1",
			"layers":     []any{rawFile},
			"layer_root": "/usr/local/bin",
			"layer_mode": "0755",
			"output":     outTar,
		})
		require.NoError(t, err)
		assert.Equal(t, outTar, out.Data.(map[string]any)["path"])

		hdr := readLastLayerHeader(t, outTar)
		assert.Equal(t, "usr/local/bin/server", hdr.Name)
		assert.Equal(t, int64(0o755), hdr.Mode)
	})

	t.Run("mutate from scratch with convenience inputs and annotations to tarball", func(t *testing.T) {
		rawFile := filepath.Join(tmpDir, "app-server")
		require.NoError(t, os.WriteFile(rawFile, []byte("bin"), 0o600))
		outTar := filepath.Join(tmpDir, "mutated.tar")

		_, err := p.Execute(ctx, map[string]any{
			"operation":     OpMutate,
			"ref":           "scratch",
			"dst":           "ghcr.io/example/app-server:v2",
			"layers":        []any{rawFile},
			"layer_root":    "app",
			"layer_mode":    0o750,
			"entrypoint":    "/app/app-server",
			"cmd":           []any{"--serve"},
			"env":           map[string]any{"PORT": "8080"},
			"labels":        "org.example.app=server",
			"exposed_ports": []any{"8080/tcp"},
			"set_platform":  "linux/arm64",
			"annotations":   map[string]any{"org.opencontainers.image.title": "app-server"},
			"output":        outTar,
		})
		require.NoError(t, err)

		img := openOutputTar(t, outTar)
		cfg, err := img.ConfigFile()
		require.NoError(t, err)
		assert.Equal(t, []string{"/app/app-server"}, cfg.Config.Entrypoint)
		assert.Equal(t, []string{"--serve"}, cfg.Config.Cmd)
		assert.Contains(t, cfg.Config.Env, "PORT=8080")
		assert.Equal(t, "server", cfg.Config.Labels["org.example.app"])
		assert.Contains(t, cfg.Config.ExposedPorts, "8080/tcp")
		assert.Equal(t, "linux", cfg.OS)
		assert.Equal(t, "arm64", cfg.Architecture)

		hdr := readLastLayerHeader(t, outTar)
		assert.Equal(t, "app/app-server", hdr.Name)
		assert.Equal(t, int64(0o750), hdr.Mode)
	})

	t.Run("mutate resets inherited user and workdir when passed empty string", func(t *testing.T) {
		rawFile := filepath.Join(tmpDir, "reset-app")
		require.NoError(t, os.WriteFile(rawFile, []byte("bin"), 0o600))
		baseTar := filepath.Join(tmpDir, "with-user-workdir.tar")
		_, err := p.Execute(ctx, map[string]any{
			"operation": OpMutate,
			"ref":       "scratch",
			"dst":       host + "/org/resetbase:v1",
			"layers":    []any{rawFile},
			"user":      "1001",
			"workdir":   "/app",
		})
		require.NoError(t, err)

		_, err = p.Execute(ctx, map[string]any{
			"operation": OpMutate,
			"ref":       host + "/org/resetbase:v1",
			"user":      "",
			"workdir":   "",
			"output":    baseTar,
		})
		require.NoError(t, err)

		img := openOutputTar(t, baseTar)
		cfg, err := img.ConfigFile()
		require.NoError(t, err)
		assert.Empty(t, cfg.Config.User)
		assert.Empty(t, cfg.Config.WorkingDir)
	})

	t.Run("mutate preserves explicit zero layer_mode", func(t *testing.T) {
		rawFile := filepath.Join(tmpDir, "zero-mode.bin")
		require.NoError(t, os.WriteFile(rawFile, []byte("bin"), 0o600))
		zeroTar := filepath.Join(tmpDir, "zero-mode.tar")

		_, err := p.Execute(ctx, map[string]any{
			"operation":  OpAppend,
			"ref":        "scratch",
			"dst":        "ghcr.io/example/zero-mode:v1",
			"layers":     []any{rawFile},
			"layer_mode": "0000",
			"output":     zeroTar,
		})
		require.NoError(t, err)

		hdr := readLastLayerHeader(t, zeroTar)
		assert.Equal(t, int64(0), hdr.Mode)
	})

	t.Run("mutate remote with tag without dst returns helpful error", func(t *testing.T) {
		_, err := p.Execute(ctx, map[string]any{
			"operation": OpMutate,
			"ref":       host + "/org/app:v1",
			"tag":       "v2",
			"user":      "1000",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "dst")
	})

	t.Run("scratch without dst or output fails", func(t *testing.T) {
		_, err := p.Execute(ctx, map[string]any{
			"operation": OpAppend,
			"ref":       "scratch",
			"layers":    []any{tarFile},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "dst")
	})
}

func TestConfigTagValidateBlobExportFlattenRebaseIndex(t *testing.T) {
	srv, p := setupRegistry(t)
	ctx := context.Background()
	host := srv.Listener.Addr().String()

	pushRandomImageWithPlatform(t, srv, "org/base:v1", "amd64")
	pushRandomImageWithPlatform(t, srv, "org/base:v2", "amd64")
	pushRandomImageWithPlatform(t, srv, "org/app-amd64:v1", "amd64")
	pushRandomImageWithPlatform(t, srv, "org/app-arm64:v1", "arm64")

	// Multi-arch index creation and config/validate on multi-arch index.
	indexRef := host + "/org/app:multi"
	idxOut, err := p.Execute(ctx, map[string]any{
		"operation": OpIndex,
		"ref":       indexRef,
		"manifests": []any{
			map[string]any{"ref": host + "/org/app-amd64:v1"},
			map[string]any{"ref": host + "/org/app-arm64:v1", "platform": "linux/arm64"},
		},
	})
	require.NoError(t, err)
	idxData := idxOut.Data.(map[string]any)
	assert.Equal(t, true, idxData["success"])
	assert.True(t, strings.HasPrefix(idxData["digest"].(string), "sha256:"))

	cfgOut, err := p.Execute(ctx, map[string]any{
		"operation": OpConfig,
		"ref":       indexRef,
	})
	require.NoError(t, err)
	assert.Contains(t, cfgOut.Data.(map[string]any)["config"].(string), "amd64")

	singleCfgOut, err := p.Execute(ctx, map[string]any{
		"operation": OpConfig,
		"ref":       host + "/org/app-amd64:v1",
	})
	require.NoError(t, err)
	assert.Contains(t, singleCfgOut.Data.(map[string]any)["config"].(string), "amd64")

	valOut, err := p.Execute(ctx, map[string]any{
		"operation": OpValidate,
		"ref":       indexRef,
	})
	require.NoError(t, err)
	assert.Equal(t, true, valOut.Data.(map[string]any)["success"])

	singleValOut, err := p.Execute(ctx, map[string]any{
		"operation": OpValidate,
		"ref":       host + "/org/app-amd64:v1",
	})
	require.NoError(t, err)
	assert.Equal(t, true, singleValOut.Data.(map[string]any)["success"])
	assert.Equal(t, 1, singleValOut.Data.(map[string]any)["layerCount"])

	// Tag.
	tagOut, err := p.Execute(ctx, map[string]any{
		"operation": OpTag,
		"ref":       host + "/org/app-amd64:v1",
		"tag":       "v1-alias",
	})
	require.NoError(t, err)
	assert.Equal(t, host+"/org/app-amd64:v1", tagOut.Data.(map[string]any)["ref"])
	assert.Equal(t, host+"/org/app-amd64:v1-alias", tagOut.Data.(map[string]any)["tag"])

	// Blob read metadata and write to file.
	parsedRef, err := name.ParseReference(host + "/org/app-amd64:v1")
	require.NoError(t, err)
	img, err := remote.Image(parsedRef)
	require.NoError(t, err)
	layers, err := img.Layers()
	require.NoError(t, err)
	blobDigest, err := layers[0].Digest()
	require.NoError(t, err)

	blobOut, err := p.Execute(ctx, map[string]any{
		"operation": OpBlob,
		"ref":       host + "/org/app-amd64:v1",
		"digest":    blobDigest.String(),
	})
	require.NoError(t, err)
	assert.Equal(t, true, blobOut.Data.(map[string]any)["success"])
	assert.Greater(t, blobOut.Data.(map[string]any)["size"].(int64), int64(0))

	blobFile := filepath.Join(t.TempDir(), "blob.bin")
	actionCtx := provider.WithExecutionMode(ctx, provider.CapabilityAction)
	_, err = p.Execute(actionCtx, map[string]any{
		"operation": OpBlob,
		"ref":       host + "/org/app-amd64:v1",
		"digest":    blobDigest.String(),
		"path":      blobFile,
	})
	require.NoError(t, err)
	assert.FileExists(t, blobFile)

	// Export.
	exportFile := filepath.Join(t.TempDir(), "fs.tar")
	expOut, err := p.Execute(ctx, map[string]any{
		"operation": OpExport,
		"ref":       host + "/org/app-amd64:v1",
		"path":      exportFile,
	})
	require.NoError(t, err)
	assert.Greater(t, expOut.Data.(map[string]any)["size"].(int64), int64(0))
	assert.FileExists(t, exportFile)

	// Flatten.
	flatOut, err := p.Execute(ctx, map[string]any{
		"operation": OpFlatten,
		"ref":       host + "/org/app-amd64:v1",
		"dst":       host + "/org/app-amd64:flat",
	})
	require.NoError(t, err)
	assert.Equal(t, host+"/org/app-amd64:flat", flatOut.Data.(map[string]any)["ref"])
	flatRef, err := name.ParseReference(host + "/org/app-amd64:flat")
	require.NoError(t, err)
	flatImg, err := remote.Image(flatRef)
	require.NoError(t, err)
	flatLayers, err := flatImg.Layers()
	require.NoError(t, err)
	assert.Len(t, flatLayers, 1)

	// Rebase: append a layer onto base:v1 then rebase onto base:v2.
	layerTar := filepath.Join(t.TempDir(), "top.tar")
	createTestTar(t, layerTar, "app/top.txt")
	_, err = p.Execute(ctx, map[string]any{
		"operation": OpAppend,
		"ref":       host + "/org/base:v1",
		"dst":       host + "/org/derived:v1",
		"layers":    []any{layerTar},
	})
	require.NoError(t, err)

	rebaseOut, err := p.Execute(ctx, map[string]any{
		"operation": OpRebase,
		"ref":       host + "/org/derived:v1",
		"old_base":  host + "/org/base:v1",
		"new_base":  host + "/org/base:v2",
		"dst":       host + "/org/derived:v2",
	})
	require.NoError(t, err)
	assert.Equal(t, host+"/org/derived:v2", rebaseOut.Data.(map[string]any)["ref"])
}

func TestConfigAndValidate_MultiArchIndexDirect(t *testing.T) {
	srv, p := setupRegistry(t)
	host := srv.Listener.Addr().String()
	refStr := host + "/org/multi:latest"
	createAndPushMultiArchIndex(t, refStr)

	ctx := context.Background()
	out, err := p.Execute(ctx, map[string]any{
		"operation": OpConfig,
		"ref":       refStr,
	})
	require.NoError(t, err)
	assert.Contains(t, out.Data.(map[string]any)["config"].(string), "arm64")

	valOut, err := p.Execute(ctx, map[string]any{
		"operation": OpValidate,
		"ref":       refStr,
	})
	require.NoError(t, err)
	assert.Equal(t, true, valOut.Data.(map[string]any)["success"])
}

func TestHelpers_Unit(t *testing.T) {
	t.Run("ConfigureSettings", func(t *testing.T) {
		p := New()
		p.ConfigureSettings("mycli", map[string]json.RawMessage{
			"registry": json.RawMessage(`"ghcr.io"`),
			"insecure": json.RawMessage(`true`),
		})
		assert.Equal(t, "mycli", p.settings.BinaryName)
		assert.Equal(t, "ghcr.io", p.settings.Registry)
		assert.True(t, p.settings.Insecure)
	})

	t.Run("parsePlatform", func(t *testing.T) {
		plat, err := parsePlatform("linux/arm/v7")
		require.NoError(t, err)
		assert.Equal(t, "linux", plat.OS)
		assert.Equal(t, "arm", plat.Architecture)
		assert.Equal(t, "v7", plat.Variant)

		for _, bad := range []string{"linux", "/amd64", "linux/", "linux/arm/"} {
			_, err := parsePlatform(bad)
			require.Error(t, err)
		}
	})

	t.Run("parseLayerMode", func(t *testing.T) {
		cases := []struct {
			name    string
			in      map[string]any
			want    os.FileMode
			wantSet bool
			err     bool
		}{
			{"absent", map[string]any{}, 0, false, false},
			{"empty", map[string]any{"layer_mode": ""}, 0, false, false},
			{"explicit zero string", map[string]any{"layer_mode": "0000"}, 0, true, false},
			{"explicit zero int", map[string]any{"layer_mode": 0}, 0, true, false},
			{"octal string", map[string]any{"layer_mode": "0755"}, 0o755, true, false},
			{"decimal string", map[string]any{"layer_mode": "493"}, 493, true, false},
			{"int", map[string]any{"layer_mode": 0o640}, 0o640, true, false},
			{"float64", map[string]any{"layer_mode": float64(420)}, 420, true, false},
			{"int64", map[string]any{"layer_mode": int64(420)}, 420, true, false},
			{"uint", map[string]any{"layer_mode": uint(420)}, 420, true, false},
			{"non-int float", map[string]any{"layer_mode": 1.5}, 0, false, true},
			{"negative", map[string]any{"layer_mode": -1}, 0, false, true},
			{"out of range", map[string]any{"layer_mode": 0o10000}, 0, false, true},
			{"bad string", map[string]any{"layer_mode": "abc"}, 0, false, true},
			{"bad type", map[string]any{"layer_mode": true}, 0, false, true},
		}
		for _, tc := range cases {
			got, err := parseLayerMode(tc.in)
			if tc.err {
				assert.Error(t, err, tc.name)
			} else {
				require.NoError(t, err, tc.name)
				if !tc.wantSet {
					assert.Nil(t, got, tc.name)
				} else {
					require.NotNil(t, got, tc.name)
					assert.Equal(t, tc.want, *got, tc.name)
				}
			}
		}
	})

	t.Run("coerceEnv and coerceStringMap", func(t *testing.T) {
		envList, err := coerceEnv("A=1, B=2")
		require.NoError(t, err)
		assert.Equal(t, []string{"A=1", "B=2"}, envList)

		commaEnv, err := coerceEnv("A=1, B=2, C=3")
		require.NoError(t, err)
		assert.Equal(t, []string{"A=1", "B=2", "C=3"}, commaEnv)

		_, err = coerceEnv(123)
		assert.Error(t, err)

		m, err := coerceStringMap("k1=v1,k2=v2")
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"k1": "v1", "k2": "v2"}, m)

		_, err = coerceStringMap("invalid")
		assert.Error(t, err)
	})

	t.Run("isUnsupported", func(t *testing.T) {
		assert.False(t, isUnsupported(nil))
		assert.True(t, isUnsupported(errors.New("registry UNSUPPORTED")))
		assert.True(t, isUnsupported(&transport.Error{
			Errors: []transport.Diagnostic{{Code: transport.UnsupportedErrorCode}},
		}))
	})

	t.Run("tar helpers and output tarball edge cases", func(t *testing.T) {
		tmpDir := t.TempDir()
		raw := filepath.Join(tmpDir, "file.txt")
		require.NoError(t, os.WriteFile(raw, []byte("hello"), 0o600))
		assert.False(t, isTarFile(raw))

		tarPath := filepath.Join(tmpDir, "a.tar")
		createTestTar(t, tarPath, "dir/hello.txt")
		assert.True(t, isTarFile(tarPath))

		var buf bytes.Buffer
		require.NoError(t, rewriteTarPrefix(&buf, tarPath, "opt/app"))

		tgzPath := filepath.Join(tmpDir, "a.tar.gz")
		var tgzBuf bytes.Buffer
		gzw := gzip.NewWriter(&tgzBuf)
		tw := tar.NewWriter(gzw)
		payload := []byte("hello-tar-gz")
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: "dir/hello.txt", Size: int64(len(payload)), Mode: 0o600}))
		_, err := tw.Write(payload)
		require.NoError(t, err)
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: "dir/second.txt", Size: 2, Mode: 0o600}))
		_, err = tw.Write([]byte("hi"))
		require.NoError(t, err)
		require.NoError(t, tw.Close())
		require.NoError(t, gzw.Close())
		require.NoError(t, os.WriteFile(tgzPath, tgzBuf.Bytes(), 0o600))

		buf.Reset()
		require.NoError(t, rewriteTarPrefix(&buf, tgzPath, "opt/app"))

		buf.Reset()
		err = rewriteTarTargetWithLimits(&buf, localTarget{absPath: tgzPath}, "opt/app", nil, 5, 10)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "rewrite limit")

		buf.Reset()
		err = rewriteTarTargetWithLimits(&buf, localTarget{absPath: tgzPath}, "opt/app", nil, 1024, 1)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "maximum entry count")

		_, err = readFileInRoot(tmpDir, "file.txt", 2)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds maximum size")

		img, err := random.Image(64, 1)
		require.NoError(t, err)
		sz, err := totalImageSize(img)
		require.NoError(t, err)
		assert.Greater(t, sz, int64(0))

		digOut := filepath.Join(tmpDir, "dig.tar")
		out, err := writeOutputTarball(Settings{}, img, "ghcr.io/org/app@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", digOut)
		require.NoError(t, err)
		assert.FileExists(t, out.Data.(map[string]any)["path"].(string))

		badOut, err := writeOutputTarball(Settings{}, img, "INVALID:::REF", digOut)
		require.NoError(t, err)
		assert.FileExists(t, badOut.Data.(map[string]any)["path"].(string))

		_, err = parseReference(Settings{}, "ghcr.io/org/app:1+build")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "tags cannot contain '+'")
	})
}

func TestAPISandbox_PathsAndBlobWriteMode(t *testing.T) {
	srv, p := setupRegistry(t)
	pushRandomImage(t, srv, "org/app:v1")
	host := srv.Listener.Addr().String()

	sandboxDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	require.NoError(t, os.WriteFile(outsideFile, []byte("secret"), 0o600))

	require.NoError(t, os.WriteFile(filepath.Join(sandboxDir, "layer.txt"), []byte("sandboxed"), 0o600))
	require.NoError(t, os.Symlink(outsideFile, filepath.Join(sandboxDir, "escape-link")))

	allowPrivate := true
	apiNoDirCtx := runmode.WithMode(context.Background(), runmode.API)
	apiCtx := config.WithConfig(
		provider.WithExecutionMode(
			provider.WithOutputDirectory(
				provider.WithWorkingDirectory(apiNoDirCtx, sandboxDir),
				sandboxDir,
			),
			provider.CapabilityAction,
		),
		&config.Config{
			HTTPClient: config.HTTPClientConfig{AllowPrivateIPs: &allowPrivate},
		},
	)

	t.Run("blocks loopback registry by default in API mode via SSRF policy", func(t *testing.T) {
		_, err := p.Execute(apiNoDirCtx, map[string]any{
			"operation": OpDigest,
			"ref":       host + "/org/app:v1",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "blocked by SSRF policy")
	})

	t.Run("rejects local path when API sandbox dir is absent before network I/O", func(t *testing.T) {
		_, err := p.Execute(apiNoDirCtx, map[string]any{
			"operation": OpPull,
			"ref":       "127.0.0.1:1/org/app:v1",
			"path":      "out.tar",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "workspace")
	})

	t.Run("rejects traversal, outside absolute path, and symlink escape across operations", func(t *testing.T) {
		cases := []map[string]any{
			{"operation": OpPull, "ref": host + "/org/app:v1", "path": "../escape.tar"},
			{"operation": OpExport, "ref": host + "/org/app:v1", "path": filepath.Join(outsideDir, "exp.tar")},
			{"operation": OpPush, "ref": host + "/org/app:v2", "path": "escape-link"},
			{"operation": OpAppend, "ref": "scratch", "dst": host + "/org/app:v2", "layers": []any{"escape-link"}},
			{"operation": OpMutate, "ref": "scratch", "dst": host + "/org/app:v2", "output": "../out.tar", "env": []any{"A=B"}},
			{"operation": OpPushArtifact, "ref": host + "/org/art:v1", "artifact_type": "application/vnd.test", "artifact_layers": []any{map[string]any{"path": "../secret.txt", "media_type": "text/plain"}}},
			{"operation": OpPushArtifact, "ref": host + "/org/art:v1", "artifact_type": "application/vnd.test", "config_path": "escape-link", "artifact_layers": []any{map[string]any{"path": "layer.txt", "media_type": "text/plain"}}},
		}
		for _, in := range cases {
			_, err := p.Execute(apiCtx, in)
			require.Error(t, err, "expected sandbox rejection for %v", in["operation"])
		}
	})

	t.Run("dry-run validates API sandbox paths", func(t *testing.T) {
		dryAPICtx := provider.WithDryRun(apiCtx, true)
		_, err := p.Execute(dryAPICtx, map[string]any{
			"operation": OpPull,
			"ref":       host + "/org/app:v1",
			"path":      "../escape.tar",
		})
		require.Error(t, err)

		_, err = p.Execute(dryAPICtx, map[string]any{
			"operation": OpBlob,
			"ref":       host + "/org/app:v1",
			"digest":    "sha256:abc",
			"path":      "../blob.bin",
		})
		require.Error(t, err)
	})

	t.Run("blob path write rejected outside CapabilityAction", func(t *testing.T) {
		fromCtx := provider.WithExecutionMode(apiCtx, provider.CapabilityFrom)
		_, err := p.Execute(fromCtx, map[string]any{
			"operation": OpBlob,
			"ref":       host + "/org/app:v1",
			"digest":    "sha256:0123",
			"path":      "blob.bin",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"from"`)

		// Without path, CapabilityFrom is permitted.
		parsedRef, err := name.ParseReference(host + "/org/app:v1")
		require.NoError(t, err)
		img, err := remote.Image(parsedRef)
		require.NoError(t, err)
		layers, err := img.Layers()
		require.NoError(t, err)
		dgst, err := layers[0].Digest()
		require.NoError(t, err)

		out, err := p.Execute(fromCtx, map[string]any{
			"operation": OpBlob,
			"ref":       host + "/org/app:v1",
			"digest":    dgst.String(),
		})
		require.NoError(t, err)
		assert.Greater(t, out.Data.(map[string]any)["size"].(int64), int64(0))
	})

	t.Run("confined sandbox pull, append, and export succeed", func(t *testing.T) {
		_, err := p.Execute(apiCtx, map[string]any{
			"operation": OpPull,
			"ref":       host + "/org/app:v1",
			"path":      "pulled.tar",
		})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(sandboxDir, "pulled.tar"))

		_, err = p.Execute(apiCtx, map[string]any{
			"operation": OpAppend,
			"ref":       "scratch",
			"dst":       "example.com/org/app:v1",
			"layers":    []any{"layer.txt"},
			"output":    "appended.tar",
		})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(sandboxDir, "appended.tar"))

		_, err = p.Execute(apiCtx, map[string]any{
			"operation": OpExport,
			"ref":       host + "/org/app:v1",
			"path":      "fs.tar",
		})
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(sandboxDir, "fs.tar"))
	})
}

func TestAPISandbox_AuthIsolationAndAllowlist(t *testing.T) {
	innerReg := registry.New()
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "valid-user" || pass != "valid-secret" {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		innerReg.ServeHTTP(w, r)
	}))
	defer authSrv.Close()

	p := New()
	regHost := strings.TrimPrefix(authSrv.URL, "http://")
	seedProvider := New(WithSettings(Settings{
		Registry: regHost,
		Username: "valid-user",
		Password: "valid-secret",
	}))
	seedLayer := filepath.Join(t.TempDir(), "seed.txt")
	require.NoError(t, os.WriteFile(seedLayer, []byte("seed"), 0o600))
	_, err := seedProvider.Execute(context.Background(), map[string]any{
		"operation": OpAppend,
		"ref":       "scratch",
		"dst":       regHost + "/org/private:v1",
		"layers":    []any{seedLayer},
	})
	require.NoError(t, err)

	// Configure ambient Docker + scafctl registries.json with valid-user:valid-secret.
	// In runmode.API without explicit settings or auth.Registry, ambient creds MUST be ignored.
	tmpHome := t.TempDir()
	creds := base64.StdEncoding.EncodeToString([]byte("valid-user:valid-secret"))
	dcBytes, err := json.Marshal(dockerConfig{Auths: map[string]dockerAuth{regHost: {Auth: creds}}})
	require.NoError(t, err)
	dockerDir := filepath.Join(tmpHome, ".docker")
	require.NoError(t, os.MkdirAll(dockerDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dockerDir, "config.json"), dcBytes, 0o600))

	scafctlDir := filepath.Join(tmpHome, "scafctl")
	require.NoError(t, os.MkdirAll(scafctlDir, 0o750))
	rcBytes, err := json.Marshal(registriesConfig{
		Registries: map[string]registryEntry{
			regHost: {Username: "valid-user", Password: "valid-secret"},
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(scafctlDir, "registries.json"), rcBytes, 0o600))

	t.Setenv("HOME", tmpHome)
	t.Setenv("XDG_CONFIG_HOME", tmpHome)
	t.Setenv("DOCKER_CONFIG", dockerDir)

	allowPrivate := true
	apiCtx := config.WithConfig(runmode.WithMode(context.Background(), runmode.API), &config.Config{
		HTTPClient: config.HTTPClientConfig{AllowPrivateIPs: &allowPrivate},
	})

	t.Run("ambient host docker/registries creds are blocked in API mode", func(t *testing.T) {
		_, err := p.Execute(apiCtx, map[string]any{
			"operation": OpDigest,
			"ref":       regHost + "/org/private:v1",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "authentication required (401)")
	})

	t.Run("explicit auth handler via auth.Registry works in API mode", func(t *testing.T) {
		authReg := auth.NewRegistry()
		mh := auth.NewMockHandler("corp-reg")
		mh.GetTokenResult = &auth.Token{AccessToken: "valid-secret"}
		require.NoError(t, authReg.Register(&usernameAuthHandler{
			MockHandler:    mh,
			staticUsername: "valid-user",
		}))
		cfgCtx := config.WithConfig(auth.WithRegistry(apiCtx, authReg), &config.Config{
			HTTPClient: config.HTTPClientConfig{AllowPrivateIPs: &allowPrivate},
			Auth: config.GlobalAuthConfig{
				CustomOAuth2: []config.CustomOAuth2Config{
					{Name: "corp-reg", Registry: regHost},
				},
			},
		})
		tracker := redact.NewTracker()
		cfgCtx = redact.WithTracker(cfgCtx, tracker)

		out, err := p.Execute(cfgCtx, map[string]any{
			"operation": OpDigest,
			"ref":       regHost + "/org/private:v1",
		})
		require.NoError(t, err)
		assert.Equal(t, true, out.Data.(map[string]any)["success"])
		assert.Equal(t, "[REDACTED]", tracker.RedactString("valid-secret"))
	})

	t.Run("AllowedUpstreamHosts blocks unapproved registry in API mode", func(t *testing.T) {
		restrictedCtx := config.WithConfig(apiCtx, &config.Config{
			APIServer: config.APIServerConfig{
				Sandbox: config.APISandboxConfig{
					AllowedUpstreamHosts: []string{"approved.example.com"},
				},
			},
		})
		_, err := p.Execute(restrictedCtx, map[string]any{
			"operation": OpDigest,
			"ref":       regHost + "/org/private:v1",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is not in apiServer.sandbox.allowedUpstreamHosts")
	})
}

func TestTarRewrite_LayerModeAndSymlinks(t *testing.T) {
	tmpDir := t.TempDir()
	tarPath := filepath.Join(tmpDir, "archive.tar")

	var rawBuf bytes.Buffer
	tw := tar.NewWriter(&rawBuf)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "bin",
		Typeflag: tar.TypeDir,
		Mode:     0o750,
	}))
	payload := []byte("#!/bin/sh\n")
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "bin/tool",
		Typeflag: tar.TypeReg,
		Size:     int64(len(payload)),
		Mode:     0o644,
	}))
	_, err := tw.Write(payload)
	require.NoError(t, err)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "bin/abs-link",
		Typeflag: tar.TypeSymlink,
		Linkname: "/lib/tool",
		Mode:     0o777,
	}))
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "bin/root-link",
		Typeflag: tar.TypeSymlink,
		Linkname: "/",
		Mode:     0o777,
	}))
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "root-abs-link",
		Typeflag: tar.TypeSymlink,
		Linkname: "/lib/tool",
		Mode:     0o777,
	}))
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "bin/rel-link",
		Typeflag: tar.TypeSymlink,
		Linkname: "../share/data",
		Mode:     0o777,
	}))
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "bin/escape-link",
		Typeflag: tar.TypeSymlink,
		Linkname: "../../etc/passwd",
		Mode:     0o777,
	}))
	require.NoError(t, tw.Close())
	require.NoError(t, os.WriteFile(tarPath, rawBuf.Bytes(), 0o600))

	p := New()
	ctx := context.Background()

	t.Run("layer_mode overrides archived regular file without layer_root", func(t *testing.T) {
		outTar := filepath.Join(tmpDir, "mode-only.tar")
		_, err := p.Execute(ctx, map[string]any{
			"operation":  OpAppend,
			"ref":        "scratch",
			"dst":        "ghcr.io/example/tool:v1",
			"layers":     []any{tarPath},
			"layer_mode": "0755",
			"output":     outTar,
		})
		require.NoError(t, err)

		headers := readAllLastLayerHeaders(t, outTar)
		byName := make(map[string]*tar.Header, len(headers))
		for _, h := range headers {
			byName[h.Name] = h
		}
		require.Contains(t, byName, "bin")
		assert.Equal(t, int64(0o750), byName["bin"].Mode)
		require.Contains(t, byName, "bin/tool")
		assert.Equal(t, int64(0o755), byName["bin/tool"].Mode)
		require.Contains(t, byName, "bin/abs-link")
		assert.Equal(t, "/lib/tool", byName["bin/abs-link"].Linkname)
		require.Contains(t, byName, "bin/root-link")
		assert.Equal(t, "/", byName["bin/root-link"].Linkname)
		assert.NotContains(t, byName, "bin/escape-link")
	})

	t.Run("layer_mode and absolute symlinks preserved with layer_root", func(t *testing.T) {
		outTar := filepath.Join(tmpDir, "with-root.tar")
		_, err := p.Execute(ctx, map[string]any{
			"operation":  OpAppend,
			"ref":        "scratch",
			"dst":        "ghcr.io/example/tool:v2",
			"layers":     []any{tarPath},
			"layer_root": "/app",
			"layer_mode": "0755",
			"output":     outTar,
		})
		require.NoError(t, err)

		headers := readAllLastLayerHeaders(t, outTar)
		byName := make(map[string]*tar.Header, len(headers))
		for _, h := range headers {
			byName[h.Name] = h
		}
		require.Contains(t, byName, "app/bin")
		assert.Equal(t, int64(0o750), byName["app/bin"].Mode)
		require.Contains(t, byName, "app/bin/tool")
		assert.Equal(t, int64(0o755), byName["app/bin/tool"].Mode)
		require.Contains(t, byName, "app/bin/abs-link")
		assert.Equal(t, "../lib/tool", byName["app/bin/abs-link"].Linkname)
		require.Contains(t, byName, "app/bin/root-link")
		assert.Equal(t, "..", byName["app/bin/root-link"].Linkname)
		require.Contains(t, byName, "app/root-abs-link")
		assert.Equal(t, "lib/tool", byName["app/root-abs-link"].Linkname)
		require.Contains(t, byName, "app/bin/rel-link")
		assert.Equal(t, "../share/data", byName["app/bin/rel-link"].Linkname)
		assert.NotContains(t, byName, "app/bin/escape-link")
	})
}

func readAllLastLayerHeaders(t *testing.T, outputPath string) []*tar.Header {
	t.Helper()
	img, err := tarball.ImageFromPath(outputPath, nil)
	require.NoError(t, err)
	layers, err := img.Layers()
	require.NoError(t, err)
	require.NotEmpty(t, layers)
	rc, err := layers[len(layers)-1].Uncompressed()
	require.NoError(t, err)
	defer func() { _ = rc.Close() }()

	tr := tar.NewReader(rc)
	var headers []*tar.Header
	for {
		hdr, readErr := tr.Next()
		if readErr == io.EOF {
			break
		}
		require.NoError(t, readErr)
		headers = append(headers, hdr)
	}
	return headers
}

func TestValidate_IndexChildValidation(t *testing.T) {
	srv, p := setupRegistry(t)
	host := srv.Listener.Addr().String()

	// Build a corrupt OCI index referencing a non-existent child manifest digest.
	missingChild := v1.Descriptor{
		MediaType: types.OCIManifestSchema1,
		Size:      128,
		Digest:    v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("a", 64)},
	}
	idxManifest := v1.IndexManifest{
		SchemaVersion: 2,
		MediaType:     types.OCIImageIndex,
		Manifests:     []v1.Descriptor{missingChild},
	}
	idxBytes, err := json.Marshal(idxManifest)
	require.NoError(t, err)

	// Serve the index manifest directly while returning 404 for child manifests.
	customSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/":
			w.WriteHeader(http.StatusOK)
		case "/v2/org/bad-index/manifests/v1":
			w.Header().Set("Content-Type", string(types.OCIImageIndex))
			_, _ = w.Write(idxBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer customSrv.Close()
	customHost := strings.TrimPrefix(customSrv.URL, "http://")

	out, err := p.Execute(context.Background(), map[string]any{
		"operation": OpValidate,
		"ref":       customHost + "/org/bad-index:v1",
	})
	require.NoError(t, err)
	data := out.Data.(map[string]any)
	assert.Equal(t, false, data["success"])
	assert.NotEmpty(t, data["error"])
	_ = host
}

func TestAPISandbox_PinnedRootBlocksSwap(t *testing.T) {
	sandboxDir := t.TempDir()
	outsideDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("outside"), 0o600))

	subDir := filepath.Join(sandboxDir, "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "layer.txt"), []byte("ok"), 0o600))

	apiCtx := provider.WithExecutionMode(
		provider.WithOutputDirectory(
			provider.WithWorkingDirectory(runmode.WithMode(context.Background(), runmode.API), sandboxDir),
			sandboxDir,
		),
		provider.CapabilityAction,
	)

	writeTarget, err := resolveLocalTarget(apiCtx, "sub/out.bin", false)
	require.NoError(t, err)
	readTarget, err := resolveLocalTarget(apiCtx, "sub/layer.txt", true)
	require.NoError(t, err)
	dirTarget, err := resolveLocalTarget(apiCtx, "sub", true)
	require.NoError(t, err)

	// Simulate swapping sandbox subdirectory with an escaping symlink while network I/O is in flight.
	require.NoError(t, os.RemoveAll(subDir))
	require.NoError(t, os.Symlink(outsideDir, subDir))

	_, _, err = openWriteTarget(writeTarget)
	require.Error(t, err)

	_, err = openReadTarget(readTarget)
	require.Error(t, err)

	var buf bytes.Buffer
	err = writeTarDirTarget(&buf, dirTarget, "", nil)
	require.Error(t, err)
}

func TestCLISymlinks_ReadWriteAndStat(t *testing.T) {
	srv, p := setupRegistry(t)
	host := srv.Listener.Addr().String()
	ctx := context.Background()

	rootDir := t.TempDir()
	imagesDir := filepath.Join(rootDir, "images")
	workDir := filepath.Join(rootDir, "work")
	require.NoError(t, os.MkdirAll(imagesDir, 0o750))
	require.NoError(t, os.MkdirAll(workDir, 0o750))

	realBin := filepath.Join(imagesDir, "app.bin")
	require.NoError(t, os.WriteFile(realBin, []byte("hello"), 0o600))
	linkBin := filepath.Join(workDir, "app-link.bin")
	require.NoError(t, os.Symlink(filepath.Join("..", "images", "app.bin"), linkBin))

	realTar := filepath.Join(imagesDir, "image.tar")
	_, err := p.Execute(ctx, map[string]any{
		"operation": OpAppend,
		"ref":       "scratch",
		"dst":       host + "/org/symlink-app:v1",
		"layers":    []any{linkBin},
		"output":    realTar,
	})
	require.NoError(t, err)

	linkTar := filepath.Join(workDir, "link.tar")
	require.NoError(t, os.Symlink(filepath.Join("..", "images", "image.tar"), linkTar))

	_, err = p.Execute(ctx, map[string]any{
		"operation": OpPush,
		"ref":       host + "/org/symlink-app:v1",
		"path":      linkTar,
	})
	require.NoError(t, err)

	outTarget := filepath.Join(imagesDir, "pulled-target.tar")
	require.NoError(t, os.WriteFile(outTarget, nil, 0o600))
	outLink := filepath.Join(workDir, "pulled-link.tar")
	require.NoError(t, os.Symlink(filepath.Join("..", "images", "pulled-target.tar"), outLink))

	_, err = p.Execute(ctx, map[string]any{
		"operation": OpPull,
		"ref":       host + "/org/symlink-app:v1",
		"path":      outLink,
	})
	require.NoError(t, err)
	fi, err := os.Stat(outTarget)
	require.NoError(t, err)
	assert.Greater(t, fi.Size(), int64(0))

	realCfg := filepath.Join(imagesDir, "cfg.json")
	require.NoError(t, os.WriteFile(realCfg, []byte(`{"ok":true}`), 0o600))
	linkCfg := filepath.Join(workDir, "cfg-link.json")
	require.NoError(t, os.Symlink(filepath.Join("..", "images", "cfg.json"), linkCfg))

	_, err = p.Execute(ctx, map[string]any{
		"operation":         OpPushArtifact,
		"ref":               host + "/org/symlink-art:v1",
		"artifact_type":     "application/vnd.test",
		"config_media_type": "application/json",
		"config_path":       linkCfg,
		"artifact_layers":   []any{map[string]any{"path": linkBin, "media_type": "text/plain"}},
	})
	require.NoError(t, err)
}
