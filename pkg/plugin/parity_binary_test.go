// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/celprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/gotmplprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/messageprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// parityPluginPackage is the import path of the plugin the smoke test
	// builds. The go command builds a package under testdata when it is named
	// explicitly.
	parityPluginPackage = "github.com/oakwood-commons/scafctl/pkg/plugin/testdata/parityplugin"

	parityBuildTimeout = 5 * time.Minute
)

// buildParityPlugin compiles the plugin that serves the reference providers and
// returns the path of the executable.
func buildParityPlugin(t *testing.T) string {
	t.Helper()

	name := "parityplugin"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	out := filepath.Join(t.TempDir(), name)

	ctx, cancel := context.WithTimeout(context.Background(), parityBuildTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, parityPluginPackage) //nolint:gosec // fixed package path
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "go build %s:\n%s", parityPluginPackage, output)
	return out
}

// TestParity_RealBinary is the one test that runs the plugin form as a real
// process: the SDK's Serve in a separate executable, spoken to over go-plugin's
// own transport. It re-runs a few cases per provider through the same assertions
// as the in-memory suite, so a difference between the two harnesses, or a
// problem only a real process shows, cannot hide behind the in-memory wire.
func TestParity_RealBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real plugin process test in short mode (requires go build)")
	}

	client, err := NewClient(buildParityPlugin(t))
	require.NoError(t, err)
	t.Cleanup(client.Kill)

	names, err := client.GetProviders(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"cel", "file", "go-template", "message", "static"}, names)

	wrap := func(t *testing.T, p provider.Provider) *ProviderWrapper {
		t.Helper()
		w, wErr := NewProviderWrapper(client, p.Descriptor().Name)
		require.NoError(t, wErr)
		return w
	}
	files := map[string]string{"a.txt": "hello"}

	t.Run("static", func(t *testing.T) {
		p := staticprovider.New()
		runParityTable(t, p, wrap(t, p), parityHostModes, []parityCase{
			okCase("nested value", map[string]any{"value": map[string]any{"a": []any{1, "x", true, nil, 2.5}}}),
			okCase("string slice", map[string]any{"value": []string{"a", "b"}}),
			failCase("absent value", map[string]any{}, "missing required input: value"),
		})
	})

	t.Run("cel", func(t *testing.T) {
		p := celprovider.NewCelProvider()
		runParityTable(t, p, wrap(t, p), parityHostModes, []parityCase{
			okCase("list macro", map[string]any{"expression": "[1, 2, 3].map(i, i * 2)"}),
			okCase("dry-run placeholder", map[string]any{"expression": "1 + 2"}).dry(),
			failCase("division by zero", map[string]any{"expression": "1 / 0"}, "division by zero"),
		})
	})

	t.Run("go-template", func(t *testing.T) {
		p := gotmplprovider.NewGoTemplateProvider()
		w := wrap(t, p)
		runParityTable(t, p, w, parityHostModes, []parityCase{
			okCase("data value", map[string]any{"template": "Hello {{.name}}!", "data": map[string]any{"name": "World"}}),
			okCase("render-tree", map[string]any{
				"operation": "render-tree", "data": map[string]any{"x": 1},
				"entries": []any{map[string]any{"path": "a.txt", "content": "v={{.x}}"}},
			}),
			failCase("missing key", map[string]any{"template": "{{.nope}}", "data": map[string]any{"a": 1}}, "map has no entry for key"),
		})

		// The scan context crosses a real process boundary as JSON.
		inputs := map[string]any{
			"template":               "{{ .item.name }} {{ .env }}",
			gotmpl.DepScanContextKey: parityScanContext(false, nil, false, "item"),
		}
		assert.Equal(t, []string{"env"}, parityDependencies(p, inputs))
		assert.Equal(t, parityDependencies(p, inputs), parityDependencies(w, inputs))
	})

	t.Run("file", func(t *testing.T) {
		p := fileprovider.NewFileProvider()
		runParityTable(t, p, wrap(t, p), parityHostModes, []parityCase{
			okCase("read", map[string]any{"operation": "read", "path": "a.txt"}).withFiles(files),
			okCase("write a new file", map[string]any{"operation": "write", "path": "new.txt", "content": "hi"}),
			okCase("dry-run delete", map[string]any{"operation": "delete", "path": "a.txt"}).withFiles(files).dry(),
			failCase("read a missing file", map[string]any{"operation": "read", "path": "nope.txt"}, "file does not exist"),
		})
	})

	t.Run("message", func(t *testing.T) {
		p := messageprovider.NewMessageProvider()
		runParityTable(t, p, wrap(t, p), []parityHostMode{parityModeUnary, parityModeStream}, []parityCase{
			okCase("success", map[string]any{"message": "done", "type": "success"}),
			okCase("standard error destination", map[string]any{"message": "to stderr", "destination": "stderr"}),
			failCase("neither data nor message", map[string]any{}, "either 'data' or 'message'"),
		})
	})

	t.Run("descriptors", func(t *testing.T) {
		for _, p := range []provider.Provider{
			staticprovider.New(), gotmplprovider.NewGoTemplateProvider(), fileprovider.NewFileProvider(),
			messageprovider.NewMessageProvider(), celprovider.NewCelProvider(),
		} {
			assert.Equal(t, parityCanonicalize(t, p.Descriptor()), parityCanonicalize(t, wrap(t, p).Descriptor()), p.Descriptor().Name)
		}
	})

	t.Run("the plugin runs as a separate process", func(t *testing.T) {
		cfg := client.pluginClient.ReattachConfig()
		require.NotNil(t, cfg)
		assert.Positive(t, cfg.Pid)
		assert.NotEqual(t, os.Getpid(), cfg.Pid)
	})
}
