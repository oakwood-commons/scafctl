// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package initconfig

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkUpsertJSONC(b *testing.B) {
	seed := []byte(`{
  // Workspace configuration
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "github": {
      "type": "local",
      "command": ["npx", "-y", "@modelcontextprotocol/server-github"],
      "enabled": true,
    } // keep inline note
  }
}
`)
	spec := serverEntrySpec(TargetOpenCode, "scafctl", nil)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := upsertJSONC(seed, true, "scafctl", spec); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRenderSkill(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = RenderSkill("scafctl", "## Extra\n\nCustom guidance.")
	}
}

func BenchmarkInspectConfigs(b *testing.B) {
	workDir := b.TempDir()
	homeDir := b.TempDir()
	vscodeDir := filepath.Join(workDir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0o700); err != nil {
		b.Fatal(err)
	}
	payload := []byte(`{"servers":{"scafctl":{"type":"stdio","command":"scafctl","args":["mcp","serve"]}}}`)
	if err := os.WriteFile(filepath.Join(vscodeDir, "mcp.json"), payload, 0o600); err != nil {
		b.Fatal(err)
	}
	env := Env{WorkDir: workDir, HomeDir: homeDir, GOOS: "linux"}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = InspectConfigs(ctx, env, "scafctl")
	}
}
