// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fileprovider

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
)

func BenchmarkFileProvider_Execute_Read(b *testing.B) {
	p := NewFileProvider()

	tmpDir := b.TempDir()
	testFile := filepath.Join(tmpDir, "bench-test.txt")
	if err := os.WriteFile(testFile, []byte("benchmark content"), 0o600); err != nil {
		b.Fatal(err)
	}

	ctx := provider.WithWorkingDirectory(context.Background(), tmpDir)
	inputs := map[string]any{
		"operation": "read",
		"path":      testFile,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.Execute(ctx, inputs)
	}
}

func BenchmarkFileProvider_Execute_Read_Parse(b *testing.B) {
	yamlContent := []byte("name: John\nage: 30\ntags:\n  - a\n  - b\n  - c\n")

	for _, mode := range []string{"json", "yaml", "auto"} {
		b.Run(mode, func(b *testing.B) {
			p := NewFileProvider()
			tmpDir := b.TempDir()
			testFile := filepath.Join(tmpDir, "bench-parse.yaml")
			content := yamlContent
			if mode == "json" {
				content = []byte(`{"name":"John","age":30,"tags":["a","b","c"]}`)
			}
			if err := os.WriteFile(testFile, content, 0o600); err != nil {
				b.Fatal(err)
			}

			ctx := provider.WithWorkingDirectory(context.Background(), tmpDir)
			inputs := map[string]any{
				"operation": "read",
				"path":      testFile,
				"parse":     mode,
			}

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if _, err := p.Execute(ctx, inputs); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkFileProvider_Execute_Exists(b *testing.B) {
	p := NewFileProvider()

	tmpDir := b.TempDir()
	testFile := filepath.Join(tmpDir, "bench-exists.txt")
	if err := os.WriteFile(testFile, []byte("exists"), 0o600); err != nil {
		b.Fatal(err)
	}

	ctx := provider.WithWorkingDirectory(context.Background(), tmpDir)
	inputs := map[string]any{
		"operation": "exists",
		"path":      testFile,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.Execute(ctx, inputs)
	}
}

func BenchmarkFileProvider_Execute_DryRun(b *testing.B) {
	p := NewFileProvider()

	ctx := provider.WithDryRun(context.Background(), true)
	ctx = provider.WithWorkingDirectory(ctx, b.TempDir())
	inputs := map[string]any{
		"operation": "write",
		"path":      "output.txt",
		"content":   "hello world",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.Execute(ctx, inputs)
	}
}

func BenchmarkFileProvider_Execute_Merge(b *testing.B) {
	b.Run("json_unchanged", func(b *testing.B) {
		p := NewFileProvider()
		tmpDir := b.TempDir()
		target := filepath.Join(tmpDir, "mcp.json")
		initial := "{\n  \"servers\": {\n    \"demo\": {\n      \"command\": \"my-cli\",\n      \"type\": \"stdio\"\n    }\n  }\n}\n"
		if err := os.WriteFile(target, []byte(initial), 0o600); err != nil {
			b.Fatal(err)
		}

		ctx := provider.WithWorkingDirectory(context.Background(), tmpDir)
		inputs := map[string]any{
			"operation": "merge",
			"path":      target,
			"format":    "json",
			"content": map[string]any{
				"servers": map[string]any{
					"demo": map[string]any{
						"type":    "stdio",
						"command": "my-cli",
					},
				},
			},
		}

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := p.Execute(ctx, inputs); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("yaml_unchanged", func(b *testing.B) {
		p := NewFileProvider()
		tmpDir := b.TempDir()
		target := filepath.Join(tmpDir, "config.yaml")
		if err := os.WriteFile(target, []byte("app:\n    name: demo\n    port: 8080\n"), 0o600); err != nil {
			b.Fatal(err)
		}

		ctx := provider.WithWorkingDirectory(context.Background(), tmpDir)
		inputs := map[string]any{
			"operation": "merge",
			"path":      target,
			"format":    "yaml",
			"content": map[string]any{
				"app": map[string]any{
					"name": "demo",
					"port": 8080,
				},
			},
		}

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := p.Execute(ctx, inputs); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("lines_unchanged", func(b *testing.B) {
		p := NewFileProvider()
		tmpDir := b.TempDir()
		target := filepath.Join(tmpDir, ".gitignore")
		if err := os.WriteFile(target, []byte("node_modules/\ndist/\nout/\n"), 0o600); err != nil {
			b.Fatal(err)
		}

		ctx := provider.WithWorkingDirectory(context.Background(), tmpDir)
		inputs := map[string]any{
			"operation": "merge",
			"path":      target,
			"format":    "lines",
			"content":   "dist/\nout/\n",
		}

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := p.Execute(ctx, inputs); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("dry_run_update", func(b *testing.B) {
		p := NewFileProvider()
		tmpDir := b.TempDir()
		target := filepath.Join(tmpDir, "settings.json")
		if err := os.WriteFile(target, []byte("{\n  \"existing\": true\n}\n"), 0o600); err != nil {
			b.Fatal(err)
		}

		ctx := provider.WithDryRun(context.Background(), true)
		ctx = provider.WithWorkingDirectory(ctx, tmpDir)
		inputs := map[string]any{
			"operation": "merge",
			"path":      target,
			"content":   map[string]any{"added": "value"},
		}

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := p.Execute(ctx, inputs); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("json_deep_merge_compute", func(b *testing.B) {
		tmpDir := b.TempDir()
		target := filepath.Join(tmpDir, "package.json")
		initial := "{\n  \"name\": \"demo\",\n  \"scripts\": {\n    \"build\": \"go build ./...\"\n  }\n}\n"
		if err := os.WriteFile(target, []byte(initial), 0o600); err != nil {
			b.Fatal(err)
		}
		inputs := map[string]any{
			"operation": "merge",
			"path":      target,
			"format":    "json",
			"content": map[string]any{
				"scripts": map[string]any{
					"lint": "golangci-lint run",
					"test": "go test -race ./...",
				},
				"engines": map[string]any{
					"node": ">=20.0.0",
				},
			},
		}

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := computeMerge(target, inputs); err != nil {
				b.Fatal(err)
			}
		}
	})
}
