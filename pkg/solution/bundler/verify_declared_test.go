// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const declaredParent = `
bundle:
  solutions:
    - name: child
      version: 1.0.0
    - name: helper
      source:
        path: children/helper.yaml
spec:
  workflow:
    actions:
      a:
        provider: solution
        inputs:
          source: child
      b:
        provider: solution
        inputs:
          source: helper
`

func helperDigest(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, "children", "helper.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(childDoc), 0o600))
	d, err := PathChildDigest(root, []string{"children/helper.yaml"}, nil)
	require.NoError(t, err)
	return d
}

func TestVerifyBundle_Declared(t *testing.T) {
	baseFiles := map[string]string{
		"children/helper.yaml":                         childDoc,
		childDir + "solution.yaml":                     childDoc,
		childDir + "t.txt":                             "t",
		childDir + ".scafctl/bundle-manifest.json":     `{"version":1,"root":".","files":[{"path":"t.txt"}]}`,
		"templates/unrelated-but-bundled-template.txt": "x",
	}
	baseLock := func(t *testing.T) *LockFile {
		return &LockFile{Version: LockFileVersion, Solutions: map[string]LockSolution{
			"child":  {Name: "child", Version: "1.0.0", Digest: "sha256:a10", VendoredAt: childDir},
			"helper": {Digest: helperDigest(t)},
		}}
	}

	tests := []struct {
		name        string
		mutateFiles func(map[string]string)
		mutateLock  func(*LockFile)
		noLock      bool
		requireLock bool
		wantErrors  []string
		wantWarning string
	}{
		{name: "complete bundle passes"},
		{name: "no lock warns", noLock: true, wantWarning: "no lock available"},
		{name: "no lock fails when required", noLock: true, requireLock: true, wantErrors: []string{"bundle.solutions: no lock for the declared sub-solutions"}},
		{
			name:       "missing lock entry",
			mutateLock: func(l *LockFile) { delete(l.Solutions, "helper") },
			wantErrors: []string{"helper: declared sub-solution has no lock entry"},
		},
		{
			name:        "path child changed",
			mutateFiles: func(f map[string]string) { f["children/helper.yaml"] = childDoc + "# edited\n" },
			wantErrors:  []string{"children/helper.yaml: file-set digest"},
		},
		{
			name:        "vendored document missing",
			mutateFiles: func(f map[string]string) { delete(f, childDir+"solution.yaml") },
			wantErrors:  []string{childDir + "solution.yaml: not found in bundle"},
		},
		{
			name:        "vendored bundle file missing",
			mutateFiles: func(f map[string]string) { delete(f, childDir+"t.txt") },
			wantErrors:  []string{childDir + "t.txt: not found in bundle"},
		},
		{
			name:        "invalid vendored manifest",
			mutateFiles: func(f map[string]string) { f[childDir+".scafctl/bundle-manifest.json"] = "not json" },
			wantErrors:  []string{"invalid bundle manifest"},
		},
		{
			name:        "stray vendored file",
			mutateFiles: func(f map[string]string) { f[".scafctl/vendor/stale@1.0.0/solution.yaml"] = childDoc },
			wantErrors:  []string{".scafctl/vendor/stale@1.0.0/solution.yaml: vendored file not referenced by the lock"},
		},
		{
			name: "lock vendoredAt outside the vendor dir",
			mutateLock: func(l *LockFile) {
				e := l.Solutions["child"]
				e.VendoredAt = "elsewhere/"
				l.Solutions["child"] = e
			},
			wantErrors: []string{`child: lock vendoredAt "elsewhere/" is not under .scafctl/vendor`},
		},
		{
			name:        "path child not bundled",
			mutateFiles: func(f map[string]string) { delete(f, "children/helper.yaml") },
			wantErrors:  []string{"bundle.solutions: "},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := maps.Clone(baseFiles)
			if tt.mutateFiles != nil {
				tt.mutateFiles(files)
			}
			lock := baseLock(t)
			if tt.mutateLock != nil {
				tt.mutateLock(lock)
			}
			var opts []VerifyOption
			if !tt.noLock {
				opts = append(opts, WithVerifyLock(lock))
			}
			if tt.requireLock {
				opts = append(opts, WithVerifyRequireLock())
			}

			res, err := VerifyBundle(t.Context(), parseSolDeps(t, declaredParent), childBundleTar(t, files), logr.Discard(), opts...)
			require.NoError(t, err)

			got := make([]string, 0, len(res.Errors))
			for _, e := range res.Errors {
				got = append(got, e.Path+": "+e.Reason)
			}
			joined := strings.Join(got, "\n")
			if len(tt.wantErrors) == 0 {
				assert.Empty(t, got)
			}
			for _, want := range tt.wantErrors {
				assert.Contains(t, joined, want)
			}
			if tt.wantWarning != "" {
				assert.Contains(t, strings.Join(res.Warnings, "\n"), tt.wantWarning)
			}
		})
	}
}

func TestVerifyBundle_DeclaredWithoutBundle(t *testing.T) {
	res, err := VerifyBundle(t.Context(), parseSolDeps(t, declaredParent), nil, logr.Discard())
	require.NoError(t, err)
	joined := strings.Join(res.Warnings, "\n")
	assert.Contains(t, joined, "declares 2 sub-solution(s) but has no bundle")
	assert.NotContains(t, joined, "catalog dependencies", "declared aliases are not catalog refs")
}

type fakeLockReader struct {
	layers map[string][]byte
	err    error
}

func (f fakeLockReader) FetchWithLayer(context.Context, catalog.Reference, ...string) ([]byte, map[string][]byte, catalog.ArtifactInfo, error) {
	return nil, f.layers, catalog.ArtifactInfo{}, f.err
}

func TestReadArtifactLock(t *testing.T) {
	valid, err := MarshalLockJSON(&LockFile{Version: LockFileVersion, Solutions: map[string]LockSolution{"child": {Digest: "sha256:a"}}})
	require.NoError(t, err)

	tests := []struct {
		name    string
		reader  fakeLockReader
		want    *LockFile
		wantErr string
	}{
		{name: "no lock layer", reader: fakeLockReader{}},
		{name: "lock layer", reader: fakeLockReader{layers: map[string][]byte{catalog.MediaTypeSolutionLock: valid}}, want: &LockFile{Version: LockFileVersion, Solutions: map[string]LockSolution{"child": {Digest: "sha256:a"}}}},
		{name: "invalid lock layer", reader: fakeLockReader{layers: map[string][]byte{catalog.MediaTypeSolutionLock: []byte("{")}}, wantErr: "parsing lock file"},
		{name: "fetch error", reader: fakeLockReader{err: errors.New("boom")}, wantErr: "fetching lock layer: boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ReadArtifactLock(t.Context(), tt.reader, catalog.Reference{Name: "parent"})
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
