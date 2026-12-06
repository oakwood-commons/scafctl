// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package diff

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/soldiff"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReportFromSolutionDiff(t *testing.T) {
	result := &soldiff.Result{
		PathA: "a.yaml",
		PathB: "b.yaml",
		Changes: []soldiff.Change{
			{Field: "metadata.name", Type: "changed", OldValue: "x", NewValue: "y"},
			{Field: "spec.resolvers.new", Type: "added"},
			{Field: "spec.resolvers.old", Type: "removed"},
		},
	}

	r := reportFromSolutionDiff(result)

	assert.Equal(t, "solution", r.Kind)
	assert.Equal(t, "a.yaml", r.LeftRef)
	assert.Equal(t, "b.yaml", r.RightRef)
	require.Len(t, r.Entries, 3)
	assert.Equal(t, kvx.DiffChangeModified, r.Entries[0].Kind)
	assert.Equal(t, "metadata.name", r.Entries[0].Path)
	assert.Equal(t, "x", r.Entries[0].Before)
	assert.Equal(t, "y", r.Entries[0].After)
	assert.Equal(t, kvx.DiffSummary{Total: 3, Added: 1, Removed: 1, Modified: 1}, r.Summary)
}

func makeIOStreams() (*bytes.Buffer, terminal.IOStreams) {
	out := &bytes.Buffer{}
	return out, terminal.IOStreams{
		In:     os.Stdin,
		Out:    out,
		ErrOut: &bytes.Buffer{},
	}
}

func writeSolution(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	return p
}

const solutionV1 = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-app
  version: 1.0.0
  description: Version one
spec:
  resolvers:
    app_name:
      description: Application name
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "my-app"
`

const solutionV2 = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: test-app
  version: 2.0.0
  description: Version two
spec:
  resolvers:
    app_name:
      description: Application name
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "my-app"
    new_resolver:
      description: A new resolver
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "new"
`

func TestCommandDiffSolution_DefaultReport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fileA := writeSolution(t, dir, "v1.yaml", solutionV1)
	fileB := writeSolution(t, dir, "v2.yaml", solutionV2)

	out, ioStreams := makeIOStreams()
	cmd := CommandDiffSolution(&settings.Run{}, ioStreams, "scafctl")
	cmd.SetArgs([]string{"-f", fileA, "-f", fileB})

	err := cmd.Execute()
	require.NoError(t, err)

	output := out.String()
	assert.Contains(t, output, "Diff (solution):")
	assert.Contains(t, output, "metadata.version")
	assert.Contains(t, output, "metadata.description")
	assert.Contains(t, output, "spec.resolvers.new_resolver")
	assert.Contains(t, output, "Summary:")
}

func TestCommandDiffSolution_JSONOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fileA := writeSolution(t, dir, "v1.yaml", solutionV1)
	fileB := writeSolution(t, dir, "v2.yaml", solutionV2)

	out, ioStreams := makeIOStreams()
	cmd := CommandDiffSolution(&settings.Run{}, ioStreams, "scafctl")
	cmd.SetArgs([]string{"-f", fileA, "-f", fileB, "-o", "json"})

	err := cmd.Execute()
	require.NoError(t, err)

	var result map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &result))
	assert.Contains(t, result, "changes")
	assert.Contains(t, result, "summary")
	summary := result["summary"].(map[string]any)
	assert.Greater(t, summary["total"].(float64), float64(0))
}

func TestCommandDiffSolution_YAMLOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fileA := writeSolution(t, dir, "v1.yaml", solutionV1)
	fileB := writeSolution(t, dir, "v2.yaml", solutionV2)

	out, ioStreams := makeIOStreams()
	cmd := CommandDiffSolution(&settings.Run{}, ioStreams, "scafctl")
	cmd.SetArgs([]string{"-f", fileA, "-f", fileB, "-o", "yaml"})

	err := cmd.Execute()
	require.NoError(t, err)

	output := out.String()
	assert.Contains(t, output, "pathA:")
	assert.Contains(t, output, "changes:")
}

func TestCommandDiffSolution_InvalidFormat(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fileA := writeSolution(t, dir, "v1.yaml", solutionV1)
	fileB := writeSolution(t, dir, "v2.yaml", solutionV2)

	_, ioStreams := makeIOStreams()
	cmd := CommandDiffSolution(&settings.Run{}, ioStreams, "scafctl")
	cmd.SetArgs([]string{"-f", fileA, "-f", fileB, "-o", "invalid"})

	err := cmd.Execute()
	require.Error(t, err)
}

func TestCommandDiffSolution_MissingFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fileA := writeSolution(t, dir, "v1.yaml", solutionV1)

	_, ioStreams := makeIOStreams()
	cmd := CommandDiffSolution(&settings.Run{}, ioStreams, "scafctl")
	cmd.SetArgs([]string{"-f", fileA, "-f", "/nonexistent/file.yaml"})

	err := cmd.Execute()
	require.Error(t, err)
}

func TestCommandDiffSolution_IdenticalSolutions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fileA := writeSolution(t, dir, "v1.yaml", solutionV1)
	fileB := writeSolution(t, dir, "v1-copy.yaml", solutionV1)

	out, ioStreams := makeIOStreams()
	cmd := CommandDiffSolution(&settings.Run{}, ioStreams, "scafctl")
	cmd.SetArgs([]string{"-f", fileA, "-f", fileB})

	err := cmd.Execute()
	require.NoError(t, err)

	assert.Contains(t, out.String(), "No differences found.")
}

func TestCommandDiffSolution_WrongArgCount(t *testing.T) {
	t.Parallel()
	_, ioStreams := makeIOStreams()
	cmd := CommandDiffSolution(&settings.Run{}, ioStreams, "scafctl")
	cmd.SetArgs([]string{"-f", "only-one.yaml"})

	err := cmd.Execute()
	require.Error(t, err)
}

// ── Benchmarks ──────────────────────────────────────────────────────

func BenchmarkCommandDiffSolution_Table(b *testing.B) {
	dir := b.TempDir()
	fileA := filepath.Join(dir, "v1.yaml")
	fileB := filepath.Join(dir, "v2.yaml")
	require.NoError(b, os.WriteFile(fileA, []byte(solutionV1), 0o644))
	require.NoError(b, os.WriteFile(fileB, []byte(solutionV2), 0o644))

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out := &bytes.Buffer{}
		ioStreams := terminal.IOStreams{In: os.Stdin, Out: out, ErrOut: out}
		cmd := CommandDiffSolution(&settings.Run{}, ioStreams, "scafctl")
		cmd.SetArgs([]string{"-f", fileA, "-f", fileB})
		_ = cmd.Execute()
	}
}

func BenchmarkCommandDiffSolution_JSON(b *testing.B) {
	dir := b.TempDir()
	fileA := filepath.Join(dir, "v1.yaml")
	fileB := filepath.Join(dir, "v2.yaml")
	require.NoError(b, os.WriteFile(fileA, []byte(solutionV1), 0o644))
	require.NoError(b, os.WriteFile(fileB, []byte(solutionV2), 0o644))

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out := &bytes.Buffer{}
		ioStreams := terminal.IOStreams{In: os.Stdin, Out: out, ErrOut: out}
		cmd := CommandDiffSolution(&settings.Run{}, ioStreams, "scafctl")
		cmd.SetArgs([]string{"-f", fileA, "-f", fileB, "-o", "json"})
		_ = cmd.Execute()
	}
}

// ── resolveDiffSlotOrder tests ──────────────────────────────────────

// newTestDiffFlags builds a FlagSet that mirrors the diff solution command's flags.
func newTestDiffFlags() *pflag.FlagSet {
	fs := pflag.NewFlagSet("solution", pflag.ContinueOnError)
	fs.StringArrayP("file", "f", nil, "")
	fs.StringP("output", "o", "table", "")
	return fs
}

func TestResolveDiffSlotOrder(t *testing.T) {
	fs := newTestDiffFlags()

	tests := []struct {
		name    string
		osArgs  []string
		files   []string
		posArgs []string
		wantA   string
		wantB   string
	}{
		{
			name:   "two -f flags",
			osArgs: []string{"scafctl", "diff", "solution", "-f", "old.yaml", "-f", "new.yaml"},
			files:  []string{"old.yaml", "new.yaml"},
			wantA:  "old.yaml",
			wantB:  "new.yaml",
		},
		{
			name:    "two positional catalog refs",
			osArgs:  []string{"scafctl", "diff", "solution", "my-app@1.0.0", "my-app@2.0.0"},
			posArgs: []string{"my-app@1.0.0", "my-app@2.0.0"},
			wantA:   "my-app@1.0.0",
			wantB:   "my-app@2.0.0",
		},
		{
			// Regression for the polymorphic verb path: the top-level "diff"
			// token must NOT be used as the sentinel; the subcommand token
			// "solution" is. Otherwise startIdx points at "solution" and the
			// first mixed source is mis-parsed.
			name:    "file first then catalog (new path)",
			osArgs:  []string{"scafctl", "diff", "solution", "-f", "modified.yaml", "my-app@1.0.0"},
			files:   []string{"modified.yaml"},
			posArgs: []string{"my-app@1.0.0"},
			wantA:   "modified.yaml",
			wantB:   "my-app@1.0.0",
		},
		{
			name:    "catalog first then file (new path)",
			osArgs:  []string{"scafctl", "diff", "solution", "my-app@1.0.0", "-f", "modified.yaml"},
			files:   []string{"modified.yaml"},
			posArgs: []string{"my-app@1.0.0"},
			wantA:   "my-app@1.0.0",
			wantB:   "modified.yaml",
		},
		{
			name:   "with output flag (new path)",
			osArgs: []string{"scafctl", "diff", "solution", "-f", "a.yaml", "-f", "b.yaml", "-o", "json"},
			files:  []string{"a.yaml", "b.yaml"},
			wantA:  "a.yaml",
			wantB:  "b.yaml",
		},
		{
			// Regression: shorthand -o must be looked up via ShorthandLookup,
			// so its value token is not misread as a positional source.
			name:    "shorthand output flag before mixed file and catalog",
			osArgs:  []string{"scafctl", "diff", "solution", "-o", "json", "-f", "a.yaml", "json"},
			files:   []string{"a.yaml"},
			posArgs: []string{"json"},
			wantA:   "a.yaml",
			wantB:   "json",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sources := resolveDiffSlotOrder(tt.osArgs, fs, tt.files, tt.posArgs)
			require.Len(t, sources, 2)
			assert.Equal(t, tt.wantA, sources[0].Value, "slot A")
			assert.Equal(t, tt.wantB, sources[1].Value, "slot B")
		})
	}
}

func TestCommandDiffSolution_RejectsPositionalFilePaths(t *testing.T) {
	t.Parallel()
	_, ioStreams := makeIOStreams()
	cmd := CommandDiffSolution(&settings.Run{}, ioStreams, "mycli")
	assert.Equal(t, []string{"sol", "s", "solutions"}, cmd.Aliases)
	cmd.SetArgs([]string{"./solution.yaml", "my-app@1.0.0"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "local file paths must use -f/--file flag")

	// Also rejects catalog/remote references passed via -f
	cmd2 := CommandDiffSolution(&settings.Run{}, ioStreams, "mycli")
	cmd2.SetArgs([]string{"-f", "my-app@1.0.0", "-f", "./solution.yaml"})
	err2 := cmd2.Execute()
	require.Error(t, err2)
	assert.Contains(t, err2.Error(), "mycli diff solution my-app@1.0.0")
}
