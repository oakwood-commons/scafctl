// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fileprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	yaml "gopkg.in/yaml.v3"
)

func TestMergeFormat_IsValidAndResolve(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		rawFormat     any
		path          string
		wantDeclared  MergeFormat
		wantEffective MergeFormat
		wantErr       string
	}{
		{
			name:          "nil defaults to auto -> json for .json",
			rawFormat:     nil,
			path:          "/repo/.vscode/mcp.json",
			wantDeclared:  MergeFormatAuto,
			wantEffective: MergeFormatJSON,
		},
		{
			name:          "empty string defaults to auto -> yaml for .yaml",
			rawFormat:     "",
			path:          "/repo/config.yaml",
			wantDeclared:  MergeFormatAuto,
			wantEffective: MergeFormatYAML,
		},
		{
			name:          "auto -> yaml for .yml uppercase",
			rawFormat:     "auto",
			path:          "/repo/config.YML",
			wantDeclared:  MergeFormatAuto,
			wantEffective: MergeFormatYAML,
		},
		{
			name:          "auto -> json for .JSON uppercase",
			rawFormat:     "auto",
			path:          "/repo/package.JSON",
			wantDeclared:  MergeFormatAuto,
			wantEffective: MergeFormatJSON,
		},
		{
			name:          "auto -> lines for .gitignore",
			rawFormat:     "auto",
			path:          "/repo/.gitignore",
			wantDeclared:  MergeFormatAuto,
			wantEffective: MergeFormatLines,
		},
		{
			name:          "auto -> lines for extensionless file",
			rawFormat:     "auto",
			path:          "/repo/CODEOWNERS",
			wantDeclared:  MergeFormatAuto,
			wantEffective: MergeFormatLines,
		},
		{
			name:          "explicit json overrides non-json extension",
			rawFormat:     "json",
			path:          "/repo/.prettierrc",
			wantDeclared:  MergeFormatJSON,
			wantEffective: MergeFormatJSON,
		},
		{
			name:          "explicit yaml overrides non-yaml extension",
			rawFormat:     "yaml",
			path:          "/repo/config.conf",
			wantDeclared:  MergeFormatYAML,
			wantEffective: MergeFormatYAML,
		},
		{
			name:          "explicit lines overrides .json extension",
			rawFormat:     "lines",
			path:          "/repo/ndjson.json",
			wantDeclared:  MergeFormatLines,
			wantEffective: MergeFormatLines,
		},
		{
			name:      "invalid format string rejected",
			rawFormat: "toml",
			path:      "/repo/Cargo.toml",
			wantErr:   "unsupported merge format",
		},
		{
			name:      "non-string format rejected",
			rawFormat: 42,
			path:      "/repo/config.json",
			wantErr:   "format must be a string",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			declared, effective, err := resolveMergeFormat(tt.rawFormat, tt.path)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.False(t, MergeFormat("toml").IsValid())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantDeclared, declared)
			assert.Equal(t, tt.wantEffective, effective)
			assert.True(t, declared.IsValid())
			assert.True(t, effective.IsValid())
		})
	}
}

func TestFileProvider_Execute_Merge_JSON(t *testing.T) {
	t.Parallel()

	t.Run("creates missing file with indented JSON, unescaped HTML chars, and trailing newline", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, ".vscode", "mcp.json")

		incoming := map[string]any{
			"engines": map[string]any{
				"node": ">=20.0.0",
			},
			"scripts": map[string]any{
				"build": "tsc && vite build",
			},
			"servers": map[string]any{
				"local": map[string]any{
					"type":    "stdio",
					"command": "my-cli",
					"args":    []any{"mcp", "serve"},
				},
			},
		}

		res, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"content":   incoming,
		})
		require.NoError(t, err)
		data := res.Data.(map[string]any)
		assert.Equal(t, true, data["success"])
		assert.Equal(t, target, data["path"])
		assert.Equal(t, "created", data["status"])
		assert.Equal(t, true, data["modified"])
		assert.Equal(t, "json", data["format"])

		raw, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.True(t, strings.HasSuffix(string(raw), "\n"), "merged JSON must end with trailing newline")
		assert.Contains(t, string(raw), "  \"servers\": {\n")
		assert.Contains(t, string(raw), `">=20.0.0"`, "HTML characters must remain unescaped")
		assert.Contains(t, string(raw), `"tsc && vite build"`, "ampersands must remain unescaped")
		assert.NotContains(t, string(raw), `\u003e`)
		assert.NotContains(t, string(raw), `\u0026`)

		// Re-running with identical content skips disk write and reports unchanged.
		res2, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"content":   incoming,
			"backup":    true,
		})
		require.NoError(t, err)
		data2 := res2.Data.(map[string]any)
		assert.Equal(t, "unchanged", data2["status"])
		assert.Equal(t, false, data2["modified"])
		_, hasBackup := data2["backupPath"]
		assert.False(t, hasBackup, "unchanged merge must not create backup")
		_, statErr := os.Stat(target + ".bak")
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("deep-merges nested maps including typed Go maps and slices, preserves untouched keys and 64-bit ints", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, "settings.json")

		existing := `{
  "keepTop": "untouched",
  "largeId": 9007199254740993,
  "scripts": {
    "test": "go test ./..."
  },
  "tags": ["old-a", "old-b"],
  "servers": {
    "existingServer": {
      "command": "node",
      "args": ["server.js"]
    },
    "shared": {
      "keepNested": true,
      "timeout": 10
    }
  }
}
`
		_, seedErr := p.Execute(context.Background(), map[string]any{
			"operation":   "write",
			"path":        target,
			"content":     existing,
			"permissions": "0640",
		})
		require.NoError(t, seedErr)

		callerTags := []string{"new-only"}
		callerMap := map[string]any{
			"tags": callerTags,
			"scripts": map[string]string{
				"lint": "golangci-lint run",
			},
			"servers": map[string]any{
				"newServer": map[string]any{
					"command": "my-cli",
				},
				"shared": map[string]any{
					"timeout": 30,
					"added":   "yes",
				},
			},
		}

		res, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"format":    "json",
			"content":   callerMap,
			"backup":    true,
		})
		require.NoError(t, err)
		data := res.Data.(map[string]any)
		assert.Equal(t, "updated", data["status"])
		assert.Equal(t, true, data["modified"])
		assert.Equal(t, target+".bak", data["backupPath"])

		// Verify caller's input map and slice were not mutated.
		assert.Len(t, callerMap["servers"].(map[string]any), 2)
		assert.Equal(t, []string{"new-only"}, callerTags)

		raw, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Contains(t, string(raw), `"largeId": 9007199254740993`)

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(raw, &parsed))
		assert.Equal(t, "untouched", parsed["keepTop"])
		assert.Equal(t, []any{"new-only"}, parsed["tags"])
		// Nested map[string]string must deep-merge rather than overwriting scripts.test!
		scripts := parsed["scripts"].(map[string]any)
		assert.Equal(t, "go test ./...", scripts["test"])
		assert.Equal(t, "golangci-lint run", scripts["lint"])
		servers := parsed["servers"].(map[string]any)
		assert.Contains(t, servers, "existingServer")
		assert.Contains(t, servers, "newServer")
		shared := servers["shared"].(map[string]any)
		assert.Equal(t, true, shared["keepNested"])
		assert.InEpsilon(t, 30.0, shared["timeout"], 0.001)
		assert.Equal(t, "yes", shared["added"])

		if runtime.GOOS != "windows" {
			info, statErr := os.Stat(target)
			require.NoError(t, statErr)
			assert.Equal(t, os.FileMode(0o640), info.Mode().Perm(), "existing file permissions should be preserved when permissions input is omitted")
		}

		// Also verify top-level typed Go map (map[string]string) is accepted directly.
		resTopTyped, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      filepath.Join(tmpDir, "typed-top.json"),
			"format":    "json",
			"content":   map[string]string{"env": "prod"},
		})
		require.NoError(t, err)
		assert.Equal(t, "created", resTopTyped.Data.(map[string]any)["status"])
	})

	t.Run("accepts JSON string content", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, "config.json")
		require.NoError(t, os.WriteFile(target, []byte(`{"a": 1, "nested": {"x": "keep"}}`), 0o600))

		res, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"content":   `{"b": 2, "nested": {"y": "added"}}`,
		})
		require.NoError(t, err)
		data := res.Data.(map[string]any)
		assert.Equal(t, "updated", data["status"])
		assert.Equal(t, true, data["modified"])

		raw, err := os.ReadFile(target)
		require.NoError(t, err)
		var parsed map[string]any
		require.NoError(t, json.Unmarshal(raw, &parsed))
		assert.Equal(t, map[string]any{"x": "keep", "y": "added"}, parsed["nested"])
	})

	t.Run("fails clearly on invalid existing or incoming JSON without mutating disk", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()

		var typedNilMap map[string]any
		badCases := []struct {
			name        string
			existing    *string
			incoming    any
			errContains string
		}{
			{
				name:        "malformed existing JSON",
				existing:    strPtr("{not valid json"),
				incoming:    map[string]any{"a": 1},
				errContains: "failed to parse existing JSON file",
			},
			{
				name:        "existing JSON array instead of object",
				existing:    strPtr(`[1, 2, 3]`),
				incoming:    map[string]any{"a": 1},
				errContains: "expected a JSON object, got array",
			},
			{
				name:        "existing empty JSON file",
				existing:    strPtr(""),
				incoming:    map[string]any{"a": 1},
				errContains: "empty JSON content",
			},
			{
				name:        "existing JSON with trailing token",
				existing:    strPtr(`{"a": 1} {"b": 2}`),
				incoming:    map[string]any{"c": 3},
				errContains: "unexpected trailing JSON token",
			},
			{
				name:        "malformed incoming JSON string",
				existing:    nil,
				incoming:    `{"broken": `,
				errContains: "invalid incoming JSON content",
			},
			{
				name:        "incoming JSON scalar string",
				existing:    nil,
				incoming:    `"just a string"`,
				errContains: "expected a JSON object, got string",
			},
			{
				name:        "incoming JSON null",
				existing:    nil,
				incoming:    `null`,
				errContains: "expected a JSON object, got null",
			},
			{
				name:        "incoming non-map non-string value",
				existing:    nil,
				incoming:    []any{"a", "b"},
				errContains: "content for json merge must be an object or JSON string",
			},
			{
				name:        "typed nil map rejected as missing content",
				existing:    nil,
				incoming:    typedNilMap,
				errContains: "content is required for merge operation",
			},
			{
				name:        "map[any]any with colliding stringified keys rejected",
				existing:    nil,
				incoming:    map[any]any{1: "num", "1": "str"},
				errContains: "duplicate map key",
			},
		}

		for i, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				target := filepath.Join(tmpDir, fmt.Sprintf("bad-%d.json", i))
				if tc.existing != nil {
					require.NoError(t, os.WriteFile(target, []byte(*tc.existing), 0o600))
				}

				_, err := p.Execute(context.Background(), map[string]any{
					"operation": "merge",
					"path":      target,
					"format":    "json",
					"content":   tc.incoming,
				})
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.errContains)

				if tc.existing != nil {
					after, readErr := os.ReadFile(target)
					require.NoError(t, readErr)
					assert.Equal(t, *tc.existing, string(after), "existing file must remain untouched on failed merge")
				} else {
					_, statErr := os.Stat(target)
					assert.True(t, os.IsNotExist(statErr))
				}
			})
		}
	})
}

func TestFileProvider_Execute_Merge_YAML(t *testing.T) {
	t.Parallel()

	t.Run("creates missing YAML file, preserves numeric json.Number, and deep-merges existing YAML", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, "app.yaml")

		// Step 1: create missing file including signed and >MaxInt64 uint64 json.Number values
		res1, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"content": map[string]any{
				"app": map[string]any{
					"name":  "demo",
					"port":  json.Number("8080"),
					"maxId": json.Number("9223372036854775809"),
				},
				"features": []any{"logging"},
			},
		})
		require.NoError(t, err)
		d1 := res1.Data.(map[string]any)
		assert.Equal(t, "created", d1["status"])
		assert.Equal(t, true, d1["modified"])
		assert.Equal(t, "yaml", d1["format"])

		createdYAML, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Contains(t, string(createdYAML), "port: 8080\n", "json.Number must be emitted as unquoted numeric YAML")
		assert.Contains(t, string(createdYAML), "maxId: 9223372036854775809\n", "uint64 json.Number above MaxInt64 must not round to float64")

		// Step 2: re-run identical -> unchanged
		res2, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"content": map[string]any{
				"app": map[string]any{
					"name":  "demo",
					"port":  8080,
					"maxId": uint64(9223372036854775809),
				},
				"features": []any{"logging"},
			},
		})
		require.NoError(t, err)
		d2 := res2.Data.(map[string]any)
		assert.Equal(t, "unchanged", d2["status"])
		assert.Equal(t, false, d2["modified"])

		// Step 3: merge YAML string with anchors/merge-keys adding nested key and replacing array
		res3, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"content":   "defaults: &defs\n  tls: true\napp:\n  <<: *defs\nfeatures:\n  - logging\n  - metrics\n",
		})
		require.NoError(t, err)
		d3 := res3.Data.(map[string]any)
		assert.Equal(t, "updated", d3["status"])
		assert.Equal(t, true, d3["modified"])

		raw, err := os.ReadFile(target)
		require.NoError(t, err)
		var parsed map[string]any
		require.NoError(t, yaml.Unmarshal(raw, &parsed))
		assert.Equal(t, map[string]any{"name": "demo", "port": 8080, "maxId": uint64(9223372036854775809), "tls": true}, parsed["app"])
		assert.Equal(t, []any{"logging", "metrics"}, parsed["features"])
	})

	t.Run("merges into empty, comment-only, or bare document-marker existing YAML files", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()

		for i, placeholder := range []string{"", "# placeholder comment\n", "---\n# placeholder\n"} {
			target := filepath.Join(tmpDir, fmt.Sprintf("empty-%d.yml", i))
			require.NoError(t, os.WriteFile(target, []byte(placeholder), 0o600))

			res, err := p.Execute(context.Background(), map[string]any{
				"operation": "merge",
				"path":      target,
				"content":   map[string]any{"enabled": true},
			})
			require.NoError(t, err)
			data := res.Data.(map[string]any)
			assert.Equal(t, "updated", data["status"])
			assert.Equal(t, true, data["modified"])
			assert.Equal(t, "yaml", data["format"])
		}
	})

	t.Run("fails clearly on invalid existing or incoming YAML", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()

		badCases := []struct {
			name        string
			existing    *string
			incoming    any
			errContains string
		}{
			{
				name:        "malformed existing YAML",
				existing:    strPtr("key: value\n\t- bad: indent"),
				incoming:    map[string]any{"a": 1},
				errContains: "failed to parse existing YAML file",
			},
			{
				name:        "existing YAML sequence",
				existing:    strPtr("- item1\n- item2\n"),
				incoming:    map[string]any{"a": 1},
				errContains: "expected a YAML mapping, got sequence",
			},
			{
				name:        "existing YAML scalar null",
				existing:    strPtr("null\n"),
				incoming:    map[string]any{"a": 1},
				errContains: "expected a YAML mapping, got scalar",
			},
			{
				name:        "existing multi-document YAML",
				existing:    strPtr("a: 1\n---\nb: 2\n"),
				incoming:    map[string]any{"c": 3},
				errContains: "multiple YAML documents are not supported",
			},
			{
				name:        "existing multi-document YAML with empty first doc",
				existing:    strPtr("---\n---\na: 1\n"),
				incoming:    map[string]any{"c": 3},
				errContains: "multiple YAML documents are not supported",
			},
			{
				name:        "empty incoming YAML string",
				existing:    nil,
				incoming:    "   \n",
				errContains: "empty YAML content",
			},
			{
				name:        "incoming YAML sequence string",
				existing:    nil,
				incoming:    "- one\n- two\n",
				errContains: "expected a YAML mapping, got sequence",
			},
			{
				name:        "incoming wrong type",
				existing:    nil,
				incoming:    123,
				errContains: "content for yaml merge must be an object or YAML string",
			},
		}

		for i, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				target := filepath.Join(tmpDir, fmt.Sprintf("bad-%d.yaml", i))
				if tc.existing != nil {
					require.NoError(t, os.WriteFile(target, []byte(*tc.existing), 0o600))
				}

				_, err := p.Execute(context.Background(), map[string]any{
					"operation": "merge",
					"path":      target,
					"format":    "yaml",
					"content":   tc.incoming,
				})
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.errContains)
			})
		}
	})
}

func TestFileProvider_Execute_Merge_Lines(t *testing.T) {
	t.Parallel()

	t.Run("creates missing file with deduplicated lines", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, ".gitignore")

		res, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"content":   "# generated\ndist/\nout/\ndist/\n",
		})
		require.NoError(t, err)
		data := res.Data.(map[string]any)
		assert.Equal(t, "created", data["status"])
		assert.Equal(t, true, data["modified"])
		assert.Equal(t, "lines", data["format"])

		raw, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "# generated\ndist/\nout/\n", string(raw))
	})

	t.Run("preserves existing order, appends missing lines, and handles missing trailing newline", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, ".gitignore")

		require.NoError(t, os.WriteFile(target, []byte("node_modules/\n.env"), 0o600))

		// Re-merging lines already present leaves file completely untouched.
		unchangedRes, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"format":    "lines",
			"content":   ".env\nnode_modules/\n",
		})
		require.NoError(t, err)
		assert.Equal(t, "unchanged", unchangedRes.Data.(map[string]any)["status"])
		assert.Equal(t, false, unchangedRes.Data.(map[string]any)["modified"])

		stillRaw, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "node_modules/\n.env", string(stillRaw))

		// Merging mix of existing + new lines appends only the new lines with newline separator.
		updatedRes, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"format":    "lines",
			"content":   ".env\n# build\ndist/\nout/\ndist/",
		})
		require.NoError(t, err)
		assert.Equal(t, "updated", updatedRes.Data.(map[string]any)["status"])
		assert.Equal(t, true, updatedRes.Data.(map[string]any)["modified"])

		afterRaw, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "node_modules/\n.env\n# build\ndist/\nout/\n", string(afterRaw))
	})

	t.Run("handles CRLF line endings both when unchanged and when appending new lines", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, ".gitignore")
		require.NoError(t, os.WriteFile(target, []byte("dist/\r\n.env\r\n"), 0o600))

		resUnchanged, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"format":    "lines",
			"content":   "dist/\n.env\n",
		})
		require.NoError(t, err)
		assert.Equal(t, "unchanged", resUnchanged.Data.(map[string]any)["status"])
		assert.Equal(t, false, resUnchanged.Data.(map[string]any)["modified"])

		resUpdated, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      target,
			"format":    "lines",
			"content":   "dist/\nout/\ncoverage/\n",
		})
		require.NoError(t, err)
		assert.Equal(t, "updated", resUpdated.Data.(map[string]any)["status"])

		afterCRLF, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "dist/\r\n.env\r\nout/\r\ncoverage/\r\n", string(afterCRLF))
	})

	t.Run("rejects non-string content for lines format", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		_, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      filepath.Join(tmpDir, ".gitignore"),
			"format":    "lines",
			"content":   map[string]any{"a": "b"},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "content for lines merge must be a string")
	})
}

func TestFileProvider_Merge_Security_Bounds_Symlinks_And_Contracts(t *testing.T) {
	t.Parallel()

	t.Run("rejects valid and dangling symlinks without clobbering or following targets", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink permissions vary on Windows")
		}
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		outsideDir := t.TempDir()

		outsideFile := filepath.Join(outsideDir, "secret.json")
		require.NoError(t, os.WriteFile(outsideFile, []byte(`{"secret":"do-not-touch"}`), 0o600))

		validLink := filepath.Join(tmpDir, "linked.json")
		require.NoError(t, os.Symlink(outsideFile, validLink))

		_, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      validLink,
			"content":   map[string]any{"injected": true},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "refusing to merge symlink")

		// Confirm symlink still exists as a symlink and outsideFile is unchanged.
		linfo, lerr := os.Lstat(validLink)
		require.NoError(t, lerr)
		assert.NotZero(t, linfo.Mode()&os.ModeSymlink)
		secretAfter, rerr := os.ReadFile(outsideFile)
		require.NoError(t, rerr)
		assert.Equal(t, `{"secret":"do-not-touch"}`, string(secretAfter))

		// Dangling symlink inside outputDir pointing outside must also be rejected.
		danglingLink := filepath.Join(tmpDir, "dangling.json")
		require.NoError(t, os.Symlink(filepath.Join(outsideDir, "missing.json"), danglingLink))

		outCtx := provider.WithOutputDirectory(context.Background(), tmpDir)
		outCtx = provider.WithExecutionMode(outCtx, provider.CapabilityAction)
		_, err = p.Execute(outCtx, map[string]any{
			"operation": "merge",
			"path":      "dangling.json",
			"content":   map[string]any{"injected": true},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "refusing to merge symlink")
	})

	t.Run("enforces MaxContentBytes on incoming strings, existing files, and YAML alias bombs", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()

		// 1. Oversized incoming string rejected upfront
		hugeStr := strings.Repeat("a", MaxContentBytes+1)
		_, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      filepath.Join(tmpDir, "lines.txt"),
			"format":    "lines",
			"content":   hugeStr,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds maximum size")

		// 2. Oversized existing file rejected before ReadFile
		hugeExisting := filepath.Join(tmpDir, "huge.json")
		f, err := os.OpenFile(hugeExisting, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		require.NoError(t, err)
		require.NoError(t, f.Truncate(int64(MaxContentBytes)+1024))
		require.NoError(t, f.Close())

		_, err = p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      hugeExisting,
			"content":   map[string]any{"a": 1},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds maximum size")

		// 3. YAML alias-expansion bomb (<200 KB raw input expanding >10 MiB via aliases) rejected fast
		blob := strings.Repeat("x", 100_000)
		var b strings.Builder
		b.WriteString("anchor: &big \"" + blob + "\"\ncopies:\n")
		for i := range 120 {
			fmt.Fprintf(&b, "  k%d: *big\n", i)
		}
		_, err = p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      filepath.Join(tmpDir, "bomb.yaml"),
			"format":    "yaml",
			"content":   b.String(),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds maximum size")
	})

	t.Run("WhatIf formats merge message accurately", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		desc := p.Descriptor()

		msgExplicit, err := desc.WhatIf(context.Background(), map[string]any{
			"operation": "merge",
			"path":      ".vscode/mcp.json",
			"format":    "json",
		})
		require.NoError(t, err)
		assert.Equal(t, "Would merge file .vscode/mcp.json (format: json)", msgExplicit)

		msgDefault, err := desc.WhatIf(context.Background(), map[string]any{
			"operation": "merge",
			"path":      ".gitignore",
		})
		require.NoError(t, err)
		assert.Equal(t, "Would merge file .gitignore (format: auto)", msgDefault)
	})

	t.Run("dry-run computes created, updated, and unchanged without touching disk", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		ctx := provider.WithDryRun(context.Background(), true)

		missingDir := filepath.Join(tmpDir, "uncreated-parent")
		missingTarget := filepath.Join(missingDir, "config.json")
		resCreated, err := p.Execute(ctx, map[string]any{
			"operation": "merge",
			"path":      missingTarget,
			"content":   map[string]any{"port": 8080},
			"backup":    true,
		})
		require.NoError(t, err)
		dCreated := resCreated.Data.(map[string]any)
		assert.Equal(t, true, dCreated["_dryRun"])
		assert.Equal(t, "created", dCreated["status"])
		assert.Equal(t, "created", dCreated["_plannedStatus"])
		assert.Equal(t, true, dCreated["modified"])
		assert.Equal(t, true, dCreated["_backup"])
		assert.Contains(t, dCreated["_message"], "Would create")
		_, dirStatErr := os.Stat(missingDir)
		assert.True(t, os.IsNotExist(dirStatErr), "dry-run must not create parent directories")

		existingTarget := filepath.Join(tmpDir, "existing.json")
		initialBytes := []byte("{\n  \"port\": 8080\n}\n")
		require.NoError(t, os.WriteFile(existingTarget, initialBytes, 0o600))
		past := time.Now().Add(-10 * time.Second)
		require.NoError(t, os.Chtimes(existingTarget, past, past))

		resUnchanged, err := p.Execute(ctx, map[string]any{
			"operation": "merge",
			"path":      existingTarget,
			"content":   map[string]any{"port": 8080},
		})
		require.NoError(t, err)
		dUnchanged := resUnchanged.Data.(map[string]any)
		assert.Equal(t, "unchanged", dUnchanged["status"])
		assert.Equal(t, "unchanged", dUnchanged["_plannedStatus"])
		assert.Equal(t, false, dUnchanged["modified"])
		assert.Contains(t, dUnchanged["_message"], "unchanged")

		resUpdated, err := p.Execute(ctx, map[string]any{
			"operation": "merge",
			"path":      existingTarget,
			"content":   map[string]any{"host": "localhost"},
		})
		require.NoError(t, err)
		dUpdated := resUpdated.Data.(map[string]any)
		assert.Equal(t, "updated", dUpdated["status"])
		assert.Equal(t, "updated", dUpdated["_plannedStatus"])
		assert.Equal(t, true, dUpdated["modified"])
		assert.Contains(t, dUpdated["_message"], "Would update")

		afterBytes, err := os.ReadFile(existingTarget)
		require.NoError(t, err)
		assert.Equal(t, string(initialBytes), string(afterBytes), "dry-run must not mutate existing file")
	})

	t.Run("enforces --output-dir and anchor containment across auto, solution, and cwd anchors", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		solDir := t.TempDir()
		cwdDir := t.TempDir()
		outputDir := t.TempDir()

		ctx := provider.WithSolutionDirectory(context.Background(), solDir)
		ctx = provider.WithWorkingDirectory(ctx, cwdDir)
		ctx = provider.WithOutputDirectory(ctx, outputDir)
		ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)

		// Traversal with auto anchor rejected
		_, err := p.Execute(ctx, map[string]any{
			"operation": "merge",
			"path":      "../escape.json",
			"content":   map[string]any{"a": 1},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "output directory")

		// Explicit solution and cwd anchors outside outputDir rejected
		for _, anchor := range []string{"solution", "cwd"} {
			_, err := p.Execute(ctx, map[string]any{
				"operation":  "merge",
				"path":       "config.json",
				"relativeTo": anchor,
				"content":    map[string]any{"a": 1},
			})
			require.Error(t, err, "anchor=%s", anchor)
			assert.Contains(t, err.Error(), "outside output directory")
		}

		// Parent traversal out of solDir rejected even without OutputDirectory
		noOutCtx := provider.WithSolutionDirectory(context.Background(), solDir)
		_, err = p.Execute(noOutCtx, map[string]any{
			"operation":  "merge",
			"path":       "../escape.json",
			"relativeTo": "solution",
			"content":    map[string]any{"a": 1},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "outside solution directory")

		// Relative path inside outputDir succeeds
		res, err := p.Execute(ctx, map[string]any{
			"operation": "merge",
			"path":      "sub/config.json",
			"content":   map[string]any{"ok": true},
		})
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(outputDir, "sub", "config.json"), res.Data.(map[string]any)["path"])
	})

	t.Run("WriteOperations, RunProvider auto-promotion, Executor schema validation, and mycli embedder context", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		require.NoError(t, provider.ValidateDescriptor(p.Descriptor()))
		assert.True(t, p.Descriptor().IsWriteOperation("merge"))

		exec := provider.NewExecutor()
		tmpDir := t.TempDir()

		// Read-only CapabilityFrom and CapabilityTransform block merge via ValidateWriteOperation.
		for _, roMode := range []provider.Capability{provider.CapabilityFrom, provider.CapabilityTransform} {
			roCtx := provider.WithExecutionMode(context.Background(), roMode)
			roCtx = provider.WithWorkingDirectory(roCtx, tmpDir)
			_, err := exec.Execute(roCtx, p, map[string]any{
				"operation": "merge",
				"path":      "blocked.json",
				"content":   map[string]any{"a": 1},
			})
			require.Error(t, err, "mode=%s", roMode)
			assert.Contains(t, err.Error(), "write operation")
		}

		// RunProvider auto-promotes merge to CapabilityAction when Capability is omitted.
		runRes, err := provider.RunProvider(context.Background(), provider.RunOptions{
			Provider: p,
			Inputs: map[string]any{
				"operation": "merge",
				"path":      filepath.Join(tmpDir, "promoted.json"),
				"content":   map[string]any{"promoted": true},
			},
		})
		require.NoError(t, err)
		assert.Equal(t, string(provider.CapabilityAction), runRes.Capability)

		// Executor with non-default embedder binary name ("mycli") in context.
		ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityAction)
		ctx = provider.WithWorkingDirectory(ctx, tmpDir)
		ctx = settings.IntoContext(ctx, &settings.Run{BinaryName: "mycli"})

		execRes, err := exec.Execute(ctx, p, map[string]any{
			"operation": "merge",
			"path":      "mcp.json",
			"content": map[string]any{
				"servers": map[string]any{
					"mycli": map[string]any{"type": "stdio"},
				},
			},
		})
		require.NoError(t, err)
		outData := execRes.Output.Data.(map[string]any)
		assert.Equal(t, "created", outData["status"])
		assert.Equal(t, true, outData["modified"])

		// Invalid content type (integer) is rejected by schema validation.
		_, err = exec.Execute(ctx, p, map[string]any{
			"operation": "merge",
			"path":      "mcp.json",
			"content":   12345,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "input validation failed")
	})

	t.Run("validates options, unsupported write-only flags, missing content, directory target, and explicit permissions on create and update", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()

		// Missing content
		_, err := p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      filepath.Join(tmpDir, "a.json"),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "content is required for merge operation")

		// Directory target
		_, err = p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      tmpDir,
			"content":   map[string]any{"a": 1},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "path is a directory")

		// Explicit onConflict rejected on merge
		_, err = p.Execute(context.Background(), map[string]any{
			"operation":  "merge",
			"path":       filepath.Join(tmpDir, "a.json"),
			"content":    map[string]any{"a": 1},
			"onConflict": "skip",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "onConflict")

		// Explicit dedupe: true rejected on merge, while dedupe: false (schema default) is allowed
		_, err = p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      filepath.Join(tmpDir, "a.json"),
			"content":   map[string]any{"a": 1},
			"dedupe":    true,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "dedupe")

		// Invalid createDirs
		_, err = p.Execute(context.Background(), map[string]any{
			"operation":  "merge",
			"path":       filepath.Join(tmpDir, "a.json"),
			"content":    map[string]any{"a": 1},
			"createDirs": "not-a-bool",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "createDirs must be a boolean")

		// createDirs: false with missing parent directory
		_, err = p.Execute(context.Background(), map[string]any{
			"operation":  "merge",
			"path":       filepath.Join(tmpDir, "missing-dir", "a.json"),
			"content":    map[string]any{"a": 1},
			"createDirs": false,
		})
		require.Error(t, err)

		// Invalid backup
		_, err = p.Execute(context.Background(), map[string]any{
			"operation": "merge",
			"path":      filepath.Join(tmpDir, "a.json"),
			"content":   map[string]any{"a": 1},
			"backup":    "invalid",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "backup must be a boolean")

		// Invalid permissions octal string and > 0o777 special mode bits rejected
		for _, badPerm := range []string{"not-octal", "1755", "04755"} {
			_, err = p.Execute(context.Background(), map[string]any{
				"operation":   "merge",
				"path":        filepath.Join(tmpDir, "a.json"),
				"content":     map[string]any{"a": 1},
				"permissions": badPerm,
			})
			require.Error(t, err, "perm=%s", badPerm)
			assert.Contains(t, err.Error(), "invalid permissions")
		}

		// Explicit permissions applied on create ("0644") AND tightened on update ("0600")
		permTarget := filepath.Join(tmpDir, "perm.json")
		_, err = p.Execute(context.Background(), map[string]any{
			"operation":   "merge",
			"path":        permTarget,
			"content":     map[string]any{"ok": true},
			"permissions": "0644",
			"dedupe":      false,
		})
		require.NoError(t, err)
		if runtime.GOOS != "windows" {
			info, statErr := os.Stat(permTarget)
			require.NoError(t, statErr)
			assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
		}

		_, err = p.Execute(context.Background(), map[string]any{
			"operation":   "merge",
			"path":        permTarget,
			"content":     map[string]any{"tightened": true},
			"permissions": "0600",
		})
		require.NoError(t, err)
		if runtime.GOOS != "windows" {
			info, statErr := os.Stat(permTarget)
			require.NoError(t, statErr)
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		}

		// write operation coerces string-keyed map content via fmt.Sprintf through InputResolver and Execute
		// in both live and dry-run modes, while rejecting nil maps, oversized content, and unsupported types.
		writeMapTarget := filepath.Join(tmpDir, "w.txt")
		rslvrCtx := provider.WithResolverContext(context.Background(), map[string]any{
			"source-file": map[string]any{"a": 1},
		})
		inputResolver := provider.NewInputResolver(rslvrCtx, p.Descriptor().Schema, nil)
		resolvedWriteInputs, err := inputResolver.ResolveInputs(map[string]any{
			"operation": "write",
			"path":      writeMapTarget,
			"content":   map[string]any{"rslvr": "source-file"},
		})
		require.NoError(t, err)
		require.NoError(t, provider.NewSchemaValidator().ValidateInputs(resolvedWriteInputs, p.Descriptor().Schema))

		dryCtx := provider.WithDryRun(context.Background(), true)
		dryOut, err := p.Execute(dryCtx, resolvedWriteInputs)
		require.NoError(t, err)
		dryData, ok := dryOut.Data.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, true, dryData["_dryRun"])
		assert.Contains(t, dryData["_message"], "8 bytes")

		_, err = p.Execute(context.Background(), resolvedWriteInputs)
		require.NoError(t, err)
		writtenMapBytes, readErr := os.ReadFile(writeMapTarget)
		require.NoError(t, readErr)
		assert.Equal(t, "map[a:1]", string(writtenMapBytes))

		typedMapTarget := filepath.Join(tmpDir, "w-typed.txt")
		_, err = p.Execute(context.Background(), map[string]any{
			"operation": "write",
			"path":      typedMapTarget,
			"content":   map[string]string{"k": "v"},
		})
		require.NoError(t, err)
		writtenTypedBytes, readTypedErr := os.ReadFile(typedMapTarget)
		require.NoError(t, readTypedErr)
		assert.Equal(t, "map[k:v]", string(writtenTypedBytes))

		for _, nilMap := range []any{(map[string]any)(nil), (map[string]string)(nil)} {
			_, err = p.Execute(context.Background(), map[string]any{
				"operation": "write",
				"path":      filepath.Join(tmpDir, "nil-map.txt"),
				"content":   nilMap,
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "content is required for write operation")
		}

		_, err = p.Execute(context.Background(), map[string]any{
			"operation": "write",
			"path":      filepath.Join(tmpDir, "oversized.txt"),
			"content":   strings.Repeat("x", MaxContentBytes+1),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds maximum size")

		for _, ctxCase := range []context.Context{context.Background(), dryCtx} {
			_, err = p.Execute(ctxCase, map[string]any{
				"operation": "write",
				"path":      filepath.Join(tmpDir, "bad.txt"),
				"content":   []any{"unsupported"},
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "content must be a string for write operation")
		}
	})

	t.Run("serializes concurrent merges to the same target file and merges deep trees linearly", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		jsonTarget := filepath.Join(tmpDir, "concurrent.json")
		linesTarget := filepath.Join(tmpDir, ".gitignore")

		const workers = 16
		var wg sync.WaitGroup
		wg.Add(workers * 2)
		for i := range workers {
			go func(idx int) {
				defer wg.Done()
				key := fmt.Sprintf("worker_%02d", idx)
				_, execErr := p.Execute(context.Background(), map[string]any{
					"operation": "merge",
					"path":      jsonTarget,
					"format":    "json",
					"content": map[string]any{
						"servers": map[string]any{
							key: map[string]any{"port": 8000 + idx},
						},
					},
				})
				assert.NoError(t, execErr)
			}(i)

			go func(idx int) {
				defer wg.Done()
				line := fmt.Sprintf("build-%02d/\n", idx)
				_, execErr := p.Execute(context.Background(), map[string]any{
					"operation": "merge",
					"path":      linesTarget,
					"format":    "lines",
					"content":   line,
				})
				assert.NoError(t, execErr)
			}(i)
		}
		wg.Wait()

		rawJSON, err := os.ReadFile(jsonTarget)
		require.NoError(t, err)
		var mergedJSON map[string]any
		require.NoError(t, json.Unmarshal(rawJSON, &mergedJSON))
		servers := mergedJSON["servers"].(map[string]any)
		assert.Len(t, servers, workers, "concurrent merges must preserve all worker keys")

		rawLines, err := os.ReadFile(linesTarget)
		require.NoError(t, err)
		for i := range workers {
			assert.Contains(t, string(rawLines), fmt.Sprintf("build-%02d/\n", i))
		}

		p.mergeMu.Lock()
		remainingLocks := len(p.mergeLocks)
		p.mergeMu.Unlock()
		assert.Zero(t, remainingLocks, "per-path lock table must release entries once idle")

		// Deeply nested chain merges linearly without mutating caller maps.
		const depth = 400
		dstRoot := map[string]any{"keep": true}
		srcRoot := map[string]any{"added": true}
		dstCur := dstRoot
		srcCur := srcRoot
		for i := range depth {
			k := fmt.Sprintf("lvl_%d", i)
			nextDst := map[string]any{"d": i}
			nextSrc := map[string]any{"s": i}
			dstCur[k] = nextDst
			srcCur[k] = nextSrc
			dstCur = nextDst
			srcCur = nextSrc
		}
		mergedDeep, err := deepMergeMaps(dstRoot, srcRoot)
		require.NoError(t, err)
		assert.Equal(t, true, mergedDeep["keep"])
		assert.Equal(t, true, mergedDeep["added"])
		_, mutated := dstRoot["added"]
		assert.False(t, mutated, "caller map must not be mutated")
	})

	t.Run("serializes concurrent create merges beneath a symlinked ancestor directory", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("symlink test skipped on Windows")
		}
		p := NewFileProvider()
		tmpDir := t.TempDir()
		realDir := filepath.Join(tmpDir, "real")
		require.NoError(t, os.MkdirAll(realDir, 0o700))
		aliasDir := filepath.Join(tmpDir, "alias")
		require.NoError(t, os.Symlink("real", aliasDir))
		absAliasDir := filepath.Join(t.TempDir(), "abs-alias")
		require.NoError(t, os.Symlink(realDir, absAliasDir))

		aliasTarget := filepath.Join(aliasDir, "new", "config.json")
		absAliasTarget := filepath.Join(absAliasDir, "new", "config.json")
		realTarget := filepath.Join(realDir, "new", "config.json")
		assert.Equal(t, canonicalMergeLockKey(aliasTarget), canonicalMergeLockKey(realTarget),
			"lock key must match for relative symlink ancestor before missing subdirectory is created")
		assert.Equal(t, canonicalMergeLockKey(absAliasTarget), canonicalMergeLockKey(realTarget),
			"lock key must match for absolute symlink ancestor before missing subdirectory is created")

		const workers = 16
		var wg sync.WaitGroup
		wg.Add(workers)
		ctx := provider.WithWorkingDirectory(context.Background(), tmpDir)
		for i := range workers {
			go func(idx int) {
				defer wg.Done()
				switch idx % 3 {
				case 0:
					_, execErr := p.Execute(ctx, map[string]any{
						"operation": "merge",
						"path":      "alias/new/config.json",
						"format":    "json",
						"content": map[string]any{
							"items": map[string]any{fmt.Sprintf("k_%02d", idx): idx},
						},
					})
					assert.NoError(t, execErr)
				case 1:
					_, execErr := p.Execute(ctx, map[string]any{
						"operation": "merge",
						"path":      "real/new/config.json",
						"format":    "json",
						"content": map[string]any{
							"items": map[string]any{fmt.Sprintf("k_%02d", idx): idx},
						},
					})
					assert.NoError(t, execErr)
				default:
					_, execErr := p.Execute(context.Background(), map[string]any{
						"operation": "merge",
						"path":      absAliasTarget,
						"format":    "json",
						"content": map[string]any{
							"items": map[string]any{fmt.Sprintf("k_%02d", idx): idx},
						},
					})
					assert.NoError(t, execErr)
				}
			}(i)
		}
		wg.Wait()

		raw, err := os.ReadFile(realTarget)
		require.NoError(t, err)
		var parsed map[string]any
		require.NoError(t, json.Unmarshal(raw, &parsed))
		assert.Len(t, parsed["items"].(map[string]any), workers, "all concurrent creates across alias and real paths must serialize")
	})

	t.Run("aborts timed-out merge while waiting on target lock without mutating disk", func(t *testing.T) {
		t.Parallel()
		p := NewFileProvider()
		tmpDir := t.TempDir()
		target := filepath.Join(tmpDir, "locked.json")
		require.NoError(t, os.WriteFile(target, []byte("{\n  \"initial\": true\n}\n"), 0o600))

		unlock, err := p.lockMergeTarget(context.Background(), target)
		require.NoError(t, err)

		waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()

		errCh := make(chan error, 1)
		go func() {
			_, execErr := p.Execute(waitCtx, map[string]any{
				"operation": "merge",
				"path":      target,
				"format":    "json",
				"content":   map[string]any{"timedOut": true},
			})
			errCh <- execErr
		}()

		execErr := <-errCh
		require.Error(t, execErr)
		assert.ErrorIs(t, execErr, context.DeadlineExceeded)

		unlock()

		after, readErr := os.ReadFile(target)
		require.NoError(t, readErr)
		assert.Equal(t, "{\n  \"initial\": true\n}\n", string(after), "timed-out waiter must not write after lock release")

		p.mergeMu.Lock()
		remainingLocks := len(p.mergeLocks)
		p.mergeMu.Unlock()
		assert.Zero(t, remainingLocks)
	})

	t.Run("confines parent symlink escape and writes backups from verified bytes inside anchor root", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("symlink test skipped on Windows")
		}
		p := NewFileProvider()
		anchorDir := t.TempDir()
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "secret.json")
		require.NoError(t, os.WriteFile(outsideFile, []byte("{\"secret\":true}\n"), 0o600))

		// Confined os.Root at anchorDir blocks traversal through a symlinked subdirectory pointing outside anchorDir.
		escapeSub := filepath.Join(anchorDir, "sub")
		require.NoError(t, os.Symlink(outsideDir, escapeSub))
		root, err := os.OpenRoot(anchorDir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = root.Close() })

		_, mergeErr := computeMergeInRoot(root, filepath.Join("sub", "secret.json"), filepath.Join(escapeSub, "secret.json"), map[string]any{
			"format":  "json",
			"content": map[string]any{"injected": true},
		})
		require.Error(t, mergeErr)
		writeErr := writeFileAtomicInRoot(root, filepath.Join("sub", "secret.json"), filepath.Join(escapeSub, "secret.json"), []byte("{}\n"), 0o600, nil, nil)
		require.Error(t, writeErr)

		outsideAfter, err := os.ReadFile(outsideFile)
		require.NoError(t, err)
		assert.Equal(t, "{\"secret\":true}\n", string(outsideAfter))

		// Confined backup writes verified bytes into sequential .bak slots without reopening source path.
		confTarget := filepath.Join(anchorDir, "app.json")
		_, err = p.Execute(context.Background(), map[string]any{
			"operation":   "write",
			"path":        confTarget,
			"content":     "{\"v\":1}\n",
			"permissions": "0640",
		})
		require.NoError(t, err)

		ctx := provider.WithWorkingDirectory(context.Background(), anchorDir)
		ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)
		res, err := p.Execute(ctx, map[string]any{
			"operation": "merge",
			"path":      "app.json",
			"backup":    true,
			"content":   map[string]any{"v": 2},
		})
		require.NoError(t, err)
		data := res.Data.(map[string]any)
		bakPath := data["backupPath"].(string)
		bakBytes, err := os.ReadFile(bakPath)
		require.NoError(t, err)
		assert.Equal(t, "{\"v\":1}\n", string(bakBytes))
		bakInfo, err := os.Stat(bakPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o640), bakInfo.Mode().Perm())

		// Rejects target created or removed concurrently between read and atomic rename.
		raceRoot, err := os.OpenRoot(anchorDir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = raceRoot.Close() })

		surprisePath := filepath.Join(anchorDir, "surprise.json")
		require.NoError(t, os.WriteFile(surprisePath, []byte("{\"external\":true}\n"), 0o600))
		createdDuringMergeErr := writeFileAtomicInRoot(raceRoot, "surprise.json", surprisePath, []byte("{\"clobber\":true}\n"), 0o600, nil, nil)
		require.Error(t, createdDuringMergeErr)
		assert.Contains(t, createdDuringMergeErr.Error(), "created concurrently")
		surpriseAfter, err := os.ReadFile(surprisePath)
		require.NoError(t, err)
		assert.Equal(t, "{\"external\":true}\n", string(surpriseAfter), "concurrently created file must not be overwritten")

		// In-place content mutation on the same inode is rejected before rename.
		surpriseInfo, err := os.Lstat(surprisePath)
		require.NoError(t, err)
		inPlaceFile, err := os.OpenFile(surprisePath, os.O_WRONLY|os.O_TRUNC, 0o600)
		require.NoError(t, err)
		_, err = inPlaceFile.WriteString("{\"inPlaceUpdate\":true}\n")
		require.NoError(t, err)
		require.NoError(t, inPlaceFile.Close())

		inPlaceErr := writeFileAtomicInRoot(raceRoot, "surprise.json", surprisePath, []byte("{\"staleMerge\":true}\n"), 0o600, surpriseInfo, []byte("{\"external\":true}\n"))
		require.Error(t, inPlaceErr)
		assert.Contains(t, inPlaceErr.Error(), "changed during merge")
		inPlaceAfter, err := os.ReadFile(surprisePath)
		require.NoError(t, err)
		assert.Equal(t, "{\"inPlaceUpdate\":true}\n", string(inPlaceAfter), "in-place update on same inode must not be overwritten")

		require.NoError(t, os.Remove(surprisePath))
		removedDuringMergeErr := writeFileAtomicInRoot(raceRoot, "surprise.json", surprisePath, []byte("{\"merged\":true}\n"), 0o600, surpriseInfo, []byte("{\"inPlaceUpdate\":true}\n"))
		require.Error(t, removedDuringMergeErr)
		assert.Contains(t, removedDuringMergeErr.Error(), "removed concurrently")

		// Concurrent write/append and merge actions on the same FileProvider serialize via the shared per-target lock.
		sharedLines := filepath.Join(anchorDir, "shared-lines.txt")
		var interleavedWG sync.WaitGroup
		const pairs = 8
		interleavedWG.Add(pairs * 2)
		for i := range pairs {
			go func(idx int) {
				defer interleavedWG.Done()
				_, wErr := p.Execute(context.Background(), map[string]any{
					"operation":  "write",
					"path":       sharedLines,
					"onConflict": "append",
					"dedupe":     true,
					"content":    fmt.Sprintf("append-%02d\n", idx),
				})
				assert.NoError(t, wErr)
			}(i)
			go func(idx int) {
				defer interleavedWG.Done()
				_, mErr := p.Execute(context.Background(), map[string]any{
					"operation": "merge",
					"path":      sharedLines,
					"format":    "lines",
					"content":   fmt.Sprintf("merge-%02d\n", idx),
				})
				assert.NoError(t, mErr)
			}(i)
		}
		interleavedWG.Wait()

		sharedRaw, err := os.ReadFile(sharedLines)
		require.NoError(t, err)
		gotLines := strings.Split(strings.TrimRight(string(sharedRaw), "\n"), "\n")
		for i := range pairs {
			assert.Contains(t, gotLines, fmt.Sprintf("append-%02d", i))
			assert.Contains(t, gotLines, fmt.Sprintf("merge-%02d", i))
		}
	})

	t.Run("allows parent symlink resolving into output-dir with relativeTo solution or cwd while rejecting leaf symlink", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" {
			t.Skip("symlink test skipped on Windows")
		}
		p := NewFileProvider()
		anchorDir := t.TempDir()
		outDir := filepath.Join(anchorDir, "out")
		require.NoError(t, os.MkdirAll(outDir, 0o700))
		require.NoError(t, os.Symlink(outDir, filepath.Join(anchorDir, "alias")))

		for _, relMode := range []string{"solution", "cwd"} {
			ctx := context.Background()
			ctx = provider.WithSolutionDirectory(ctx, anchorDir)
			ctx = provider.WithWorkingDirectory(ctx, anchorDir)
			ctx = provider.WithOutputDirectory(ctx, outDir)
			ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)

			targetRel := fmt.Sprintf("alias/%s-config.json", relMode)

			// Dry-run succeeds via resolved parent symlink into output-dir.
			dryCtx := provider.WithDryRun(ctx, true)
			dryRes, dryErr := p.Execute(dryCtx, map[string]any{
				"operation":  "merge",
				"path":       targetRel,
				"relativeTo": relMode,
				"content":    map[string]any{"mode": relMode},
			})
			require.NoError(t, dryErr)
			assert.Equal(t, "created", dryRes.Data.(map[string]any)["_plannedStatus"])

			// Live merge creates and updates file inside output-dir.
			liveRes, liveErr := p.Execute(ctx, map[string]any{
				"operation":  "merge",
				"path":       targetRel,
				"relativeTo": relMode,
				"content":    map[string]any{"mode": relMode, "step": 1},
			})
			require.NoError(t, liveErr)
			assert.Equal(t, "created", liveRes.Data.(map[string]any)["status"])

			updRes, updErr := p.Execute(ctx, map[string]any{
				"operation":  "merge",
				"path":       targetRel,
				"relativeTo": relMode,
				"backup":     true,
				"content":    map[string]any{"step": 2},
			})
			require.NoError(t, updErr)
			assert.Equal(t, "updated", updRes.Data.(map[string]any)["status"])

			raw, err := os.ReadFile(filepath.Join(outDir, fmt.Sprintf("%s-config.json", relMode)))
			require.NoError(t, err)
			assert.Contains(t, string(raw), fmt.Sprintf("\"mode\": %q", relMode))
			assert.Contains(t, string(raw), "\"step\": 2")

			// Leaf symlink inside outDir accessed via alias is still rejected.
			leafLink := filepath.Join(outDir, fmt.Sprintf("%s-leaf-link.json", relMode))
			require.NoError(t, os.Symlink(filepath.Join(outDir, fmt.Sprintf("%s-config.json", relMode)), leafLink))
			_, symErr := p.Execute(ctx, map[string]any{
				"operation":  "merge",
				"path":       fmt.Sprintf("alias/%s-leaf-link.json", relMode),
				"relativeTo": relMode,
				"content":    map[string]any{"bad": true},
			})
			require.Error(t, symErr)
			assert.Contains(t, symErr.Error(), "symlink")
		}
	})
}

func strPtr(s string) *string {
	return &s
}
